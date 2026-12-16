/// <reference path="../pb_data/types.d.ts" />

// SinsulHardWorker (SHW) S3 bridge + activity log API for PocketBase v0.40.x (goja JSVM).
//
// Routes (all require a "users" auth token):
//   POST /api/shw/s3/upload     multipart: bucket?, key, category?, entityUid?, filename?,
//                               sha256?, contentType?, file   (file <= 50 MiB)
//   GET  /api/shw/s3/list       ?bucket=&prefix=&category=&limit=200
//   GET  /api/shw/s3/download   ?bucket=&key=
//   POST /api/shw/logs          JSON { category, action, title?, detail?, status? }
//   GET  /api/shw/logs          ?limit=50&category=
//
// Storage model:
//   Objects are written straight into the built-in S3 storage of this
//   PocketBase build at  <pb_data>/buckets/<bucket>/<key>  so they show up in
//   the admin "S3 Storage" console immediately. The desktop client NEVER sees
//   S3 access keys: it only talks to these authenticated routes, and every
//   object is indexed per owner in shw_s3_objects ((bucket, key) belongs to
//   exactly one owner).
//
//   The bucket itself must be created once in the S3 Storage console (private).
//
// IMPORTANT (PocketBase JSVM scoping): each route handler runs in its own
// isolated VM program, so every helper lives INSIDE __shwS3ApiHandler and the
// same handler is registered for every route (it dispatches on method + path).
//
// Optional environment variables:
//   SHW_S3_BUCKET - default bucket (default "shw-archive").

function __shwS3ApiHandler(e) {
    const MAX_UPLOAD_BYTES = 50 * 1024 * 1024
    const MAX_KEY_LENGTH = 1024
    const MAX_DETAIL_BYTES = 64 * 1024
    const DEFAULT_LIST_LIMIT = 200
    const MAX_LIST_LIMIT = 1000
    const DEFAULT_LOG_LIMIT = 50
    const MAX_LOG_LIMIT = 500
    const BUCKET_RE = /^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$/
    const ID_RE = /^[A-Za-z0-9][A-Za-z0-9._:\-]{0,127}$/
    const SHA_RE = /^[a-f0-9]{64}$/
    const ACTION_RE = /^[a-z][a-z0-9_.:\-]{0,63}$/
    const S3_CATEGORIES = ["journal", "report", "managed_file", "attachment", "other"]
    const LOG_CATEGORIES = ["alarm", "journal", "report", "s3", "sync", "signal", "flow", "system"]
    const LOG_STATUSES = ["ok", "warn", "error"]
    const CONTENT_TYPES = {
        md: "text/markdown; charset=utf-8",
        txt: "text/plain; charset=utf-8",
        csv: "text/csv; charset=utf-8",
        json: "application/json",
        html: "text/html; charset=utf-8",
        pdf: "application/pdf",
        png: "image/png",
        jpg: "image/jpeg",
        jpeg: "image/jpeg",
        gif: "image/gif",
        webp: "image/webp",
        zip: "application/zip",
        xlsx: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
        docx: "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
        pptx: "application/vnd.openxmlformats-officedocument.presentationml.presentation",
        hwp: "application/x-hwp",
        hwpx: "application/hwp+zip",
        db: "application/vnd.sqlite3",
    }

    // ---------------------------------------------------------------
    // auth guard (defense in depth; requireAuth("users") runs first)
    // ---------------------------------------------------------------
    const authRecord = e.auth
    if (!authRecord || !authRecord.id || authRecord.collection().name !== "users") {
        throw new UnauthorizedError("The request requires a valid users auth token.")
    }
    const owner = authRecord.id

    // ---------------------------------------------------------------
    // helpers
    // ---------------------------------------------------------------
    function isNoRows(err) {
        return String(err).indexOf("no rows in result set") !== -1
    }

    function findOne(app, collection, filter, params) {
        try {
            return app.findFirstRecordByFilter(collection, filter, params)
        } catch (err) {
            if (isNoRows(err)) {
                return null
            }
            throw err
        }
    }

    function isoOf(record, field) {
        const dt = record.getDateTime(field)
        if (!dt || dt.isZero()) {
            return ""
        }
        return dt.string().replace(" ", "T")
    }

    function jsonOf(record, field) {
        const raw = record.get(field)
        if (raw === null || raw === undefined) {
            return null
        }
        const str = toString(raw)
        if (!str || str === "null") {
            return null
        }
        try {
            return JSON.parse(str)
        } catch (_) {
            return null
        }
    }

    function utf8Len(str) {
        let n = 0
        for (let i = 0; i < str.length; i++) {
            const c = str.charCodeAt(i)
            if (c < 0x80) {
                n += 1
            } else if (c < 0x800) {
                n += 2
            } else if (c >= 0xd800 && c <= 0xdbff) {
                n += 4
                i++
            } else {
                n += 3
            }
        }
        return n
    }

    function queryParam(name) {
        const v = e.request.url.query().get(name)
        return typeof v === "string" ? v.trim() : ""
    }

    function formParam(name) {
        let v = ""
        try {
            v = e.request.formValue(name)
        } catch (_) {
            v = ""
        }
        return typeof v === "string" ? v.trim() : ""
    }

    function readJSONBody(maxBytes) {
        let raw = ""
        try {
            raw = toString(e.request.body, maxBytes + 1)
        } catch (_) {
            throw new BadRequestError("Failed to read the request body.")
        }
        if (utf8Len(raw) > maxBytes) {
            throw new ApiError(413, "Request body is too large.")
        }
        if (!raw.trim()) {
            return {}
        }
        let parsed
        try {
            parsed = JSON.parse(raw)
        } catch (_) {
            throw new BadRequestError("Invalid JSON body.")
        }
        if (parsed === null || typeof parsed !== "object" || Array.isArray(parsed)) {
            throw new BadRequestError("JSON body must be an object.")
        }
        return parsed
    }

    function parseLimit(raw, def, max) {
        let n = parseInt(raw || String(def), 10)
        if (!isFinite(n) || n <= 0) {
            n = def
        }
        return n > max ? max : n
    }

    function defaultBucket() {
        const b = ($os.getenv("SHW_S3_BUCKET") || "").trim()
        return b || "shw-archive"
    }

    function validateBucket(bucket) {
        if (!BUCKET_RE.test(bucket)) {
            throw new BadRequestError("Invalid bucket name.")
        }
        return bucket
    }

    // Object keys: "a/b/c.ext". Rejects absolute paths, empty segments, any
    // segment starting with "." (covers "." and ".."), backslashes, colons,
    // NUL/control characters and over-long keys => no path traversal.
    function validateKey(key) {
        if (typeof key !== "string" || !key || key.length > MAX_KEY_LENGTH) {
            throw new BadRequestError("Invalid object key.")
        }
        if (/[\\:\u0000-\u001f\u007f]/.test(key)) {
            throw new BadRequestError("Invalid object key.")
        }
        const segs = key.split("/")
        for (const s of segs) {
            if (!s || s.charAt(0) === "." || s.length > 255 || s.trim() !== s) {
                throw new BadRequestError("Invalid object key.")
            }
        }
        // owner namespace: users/<id>/... is reserved for that owner
        if (segs[0] === "users" && (segs.length < 3 || segs[1] !== owner)) {
            throw new ForbiddenError("The key is inside another owner's namespace.")
        }
        return key
    }

    function bucketRoot(bucket) {
        return $app.dataDir() + "/buckets/" + bucket
    }

    function objectPath(bucket, key) {
        return bucketRoot(bucket) + "/" + key
    }

    function pathExists(p) {
        try {
            $os.stat(p)
            return true
        } catch (_) {
            return false
        }
    }

    function safeFilename(name, fallback) {
        let n = String(name || "").replace(/\\/g, "/")
        n = n.substring(n.lastIndexOf("/") + 1)
        n = n.replace(/[\u0000-\u001f\u007f"<>|:*?]/g, "_").trim()
        if (!n || n === "." || n === "..") {
            n = fallback
        }
        return n.substring(0, 255)
    }

    function guessContentType(filename) {
        const dot = filename.lastIndexOf(".")
        const ext = dot >= 0 ? filename.substring(dot + 1).toLowerCase() : ""
        return CONTENT_TYPES[ext] || "application/octet-stream"
    }

    function asByteView(bytes) {
        if (bytes && typeof bytes.length !== "number" && typeof bytes.byteLength === "number") {
            return new Uint8Array(bytes)
        }
        return bytes
    }

    // Pure JS SHA-256 over any indexable byte container (fallback only).
    function sha256Bytes(input) {
        const bytes = asByteView(input)
        const K = [
            0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
            0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
            0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
            0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
            0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
            0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
            0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
            0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
        ]
        const H = [0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19]
        const len = bytes.length
        const total = Math.ceil((len + 9) / 64) * 64
        const bitHi = Math.floor(len / 0x20000000) >>> 0
        const bitLo = (len * 8) >>> 0
        const W = new Array(64)
        const byteAt = (p) => {
            if (p < len) return bytes[p] & 0xff
            if (p === len) return 0x80
            const tail = p - (total - 8)
            if (tail < 0) return 0
            return tail < 4 ? (bitHi >>> (24 - tail * 8)) & 0xff : (bitLo >>> (24 - (tail - 4) * 8)) & 0xff
        }
        for (let off = 0; off < total; off += 64) {
            for (let i = 0; i < 16; i++) {
                const p = off + i * 4
                W[i] = ((byteAt(p) << 24) | (byteAt(p + 1) << 16) | (byteAt(p + 2) << 8) | byteAt(p + 3)) | 0
            }
            for (let i = 16; i < 64; i++) {
                const w15 = W[i - 15]
                const w2 = W[i - 2]
                const s0 = ((w15 >>> 7) | (w15 << 25)) ^ ((w15 >>> 18) | (w15 << 14)) ^ (w15 >>> 3)
                const s1 = ((w2 >>> 17) | (w2 << 15)) ^ ((w2 >>> 19) | (w2 << 13)) ^ (w2 >>> 10)
                W[i] = (W[i - 16] + s0 + W[i - 7] + s1) | 0
            }
            let a = H[0], b = H[1], c = H[2], d = H[3], f = H[4], g = H[5], h = H[6], k = H[7]
            for (let i = 0; i < 64; i++) {
                const S1 = ((f >>> 6) | (f << 26)) ^ ((f >>> 11) | (f << 21)) ^ ((f >>> 25) | (f << 7))
                const ch = (f & g) ^ (~f & h)
                const t1 = (k + S1 + ch + K[i] + W[i]) | 0
                const S0 = ((a >>> 2) | (a << 30)) ^ ((a >>> 13) | (a << 19)) ^ ((a >>> 22) | (a << 10))
                const maj = (a & b) ^ (a & c) ^ (b & c)
                const t2 = (S0 + maj) | 0
                k = h
                h = g
                g = f
                f = (d + t1) | 0
                d = c
                c = b
                b = a
                a = (t1 + t2) | 0
            }
            H[0] = (H[0] + a) | 0
            H[1] = (H[1] + b) | 0
            H[2] = (H[2] + c) | 0
            H[3] = (H[3] + d) | 0
            H[4] = (H[4] + f) | 0
            H[5] = (H[5] + g) | 0
            H[6] = (H[6] + h) | 0
            H[7] = (H[7] + k) | 0
        }
        let out = ""
        for (const v of H) {
            out += ("00000000" + (v >>> 0).toString(16)).slice(-8)
        }
        return out
    }

    // Prefer the native sha256sum (streams from disk, no JS memory); fall back to JS.
    function sha256File(path, bytes) {
        try {
            const mkCmd = $os.exec || $os.cmd
            const out = toString(mkCmd("sha256sum", path).output()).trim()
            const hex = out.split(/\s+/)[0].toLowerCase()
            if (SHA_RE.test(hex)) {
                return hex
            }
        } catch (_) {
            // sha256sum unavailable -> JS fallback
        }
        return sha256Bytes(bytes)
    }

    function removeQuiet(p) {
        try {
            $os.remove(p)
        } catch (_) {
            // ignore
        }
    }

    function logActivity(app, category, action, title, detail, status) {
        try {
            const rec = new Record(app.findCollectionByNameOrId("shw_activity_logs"))
            rec.set("owner", owner)
            rec.set("category", category)
            rec.set("action", action)
            rec.set("title", String(title || "").substring(0, 500))
            rec.set("detail_json", detail === undefined ? null : detail)
            rec.set("status", status || "ok")
            app.save(rec)
            return rec
        } catch (err) {
            $app.logger().warn("[shw] activity log write failed", "category", category, "action", action)
            return null
        }
    }

    function objectDTO(r) {
        return {
            id: r.id,
            bucket: r.getString("bucket"),
            key: r.getString("object_key"),
            category: r.getString("category"),
            filename: r.getString("filename"),
            contentType: r.getString("content_type"),
            sizeBytes: r.getInt("size_bytes"),
            sha256: r.getString("sha256"),
            entityUid: r.getString("entity_uid"),
            createdAt: isoOf(r, "created_at"),
            updatedAt: isoOf(r, "updated_at"),
        }
    }

    function logDTO(r) {
        return {
            id: r.id,
            category: r.getString("category"),
            action: r.getString("action"),
            title: r.getString("title"),
            detail: jsonOf(r, "detail_json"),
            status: r.getString("status"),
            createdAt: isoOf(r, "created_at"),
        }
    }

    // ---------------------------------------------------------------
    // route handlers
    // ---------------------------------------------------------------
    function handleUpload() {
        const bucket = validateBucket(formParam("bucket") || defaultBucket())
        const key = validateKey(formParam("key"))
        const category = formParam("category") || "other"
        if (S3_CATEGORIES.indexOf(category) === -1) {
            throw new BadRequestError("Invalid category.")
        }
        const entityUid = formParam("entityUid")
        if (entityUid && !ID_RE.test(entityUid)) {
            throw new BadRequestError("Invalid entityUid.")
        }
        const clientSha = formParam("sha256").toLowerCase()
        if (clientSha && !SHA_RE.test(clientSha)) {
            throw new BadRequestError("Invalid sha256.")
        }

        let files = []
        try {
            files = e.findUploadedFiles("file") || []
        } catch (_) {
            files = []
        }
        if (files.length !== 1) {
            throw new BadRequestError("Exactly one 'file' part is required.")
        }
        const file = files[0]
        if (file.size > MAX_UPLOAD_BYTES) {
            throw new ApiError(413, "File exceeds " + MAX_UPLOAD_BYTES + " bytes.")
        }

        const filename = safeFilename(formParam("filename") || file.originalName, safeFilename(key, "object.bin"))
        let contentType = formParam("contentType")
        if (!contentType || contentType.length > 255 || /[\r\n]/.test(contentType)) {
            contentType = guessContentType(filename)
        }

        if (!pathExists(bucketRoot(bucket))) {
            throw new ApiError(412, "Bucket '" + bucket + "' does not exist. Create it in the S3 Storage console first.")
        }

        // ownership pre-check (repeated inside the transaction below)
        const foreign = findOne($app, "shw_s3_objects", "bucket = {:b} && object_key = {:k} && owner != {:o}", { b: bucket, k: key, o: owner })
        if (foreign) {
            throw new ForbiddenError("The object key is owned by another user.")
        }
        const dest = objectPath(bucket, key)
        const mine = findOne($app, "shw_s3_objects", "owner = {:o} && bucket = {:b} && object_key = {:k}", { o: owner, b: bucket, k: key })
        if (!mine && pathExists(dest)) {
            throw new ApiError(409, "An untracked object already exists at this key.")
        }

        // read the upload (bounded) and stage it next to the bucket store
        let bytes
        const src = file.reader.open()
        try {
            bytes = toBytes(src, MAX_UPLOAD_BYTES + 1)
        } finally {
            try {
                src.close()
            } catch (_) {
                // ignore
            }
        }
        const size = bytes.length
        if (size > MAX_UPLOAD_BYTES) {
            throw new ApiError(413, "File exceeds " + MAX_UPLOAD_BYTES + " bytes.")
        }

        const tmpDir = $app.dataDir() + "/shw_tmp"
        $os.mkdirAll(tmpDir, 493) // 0755
        const tmp = tmpDir + "/upload-" + $security.randomString(24) + ".part"
        let rec = null
        try {
            $os.writeFile(tmp, bytes, 420) // 0644
            const sha = sha256File(tmp, bytes)
            if (clientSha && clientSha !== sha) {
                throw new BadRequestError("sha256 mismatch.")
            }

            $app.runInTransaction((txApp) => {
                const other = findOne(txApp, "shw_s3_objects", "bucket = {:b} && object_key = {:k} && owner != {:o}", { b: bucket, k: key, o: owner })
                if (other) {
                    throw new ForbiddenError("The object key is owned by another user.")
                }
                rec = findOne(txApp, "shw_s3_objects", "owner = {:o} && bucket = {:b} && object_key = {:k}", { o: owner, b: bucket, k: key })
                if (!rec) {
                    rec = new Record(txApp.findCollectionByNameOrId("shw_s3_objects"))
                    rec.set("owner", owner)
                    rec.set("bucket", bucket)
                    rec.set("object_key", key)
                }
                rec.set("category", category)
                rec.set("filename", filename)
                rec.set("content_type", contentType)
                rec.set("size_bytes", size)
                rec.set("sha256", sha)
                rec.set("entity_uid", entityUid)
                txApp.save(rec)

                // atomic publish into the bucket (same filesystem => rename is atomic)
                const slash = dest.lastIndexOf("/")
                $os.mkdirAll(dest.substring(0, slash), 493)
                $os.rename(tmp, dest)
            })
        } finally {
            removeQuiet(tmp)
        }

        const dto = objectDTO(rec)
        logActivity($app, "s3", "upload", filename, { bucket: bucket, key: key, sizeBytes: size, sha256: dto.sha256, category: category }, "ok")
        return e.json(200, dto)
    }

    function handleList() {
        const bucketRaw = queryParam("bucket")
        const bucket = bucketRaw ? validateBucket(bucketRaw) : ""
        const prefix = queryParam("prefix")
        if (prefix.length > MAX_KEY_LENGTH) {
            throw new BadRequestError("Invalid prefix.")
        }
        const category = queryParam("category")
        if (category && S3_CATEGORIES.indexOf(category) === -1) {
            throw new BadRequestError("Invalid category.")
        }
        const limit = parseLimit(queryParam("limit"), DEFAULT_LIST_LIMIT, MAX_LIST_LIMIT)

        let filter = "owner = {:o}"
        const params = { o: owner }
        if (bucket) {
            filter += " && bucket = {:b}"
            params.b = bucket
        }
        if (category) {
            filter += " && category = {:c}"
            params.c = category
        }
        if (prefix) {
            filter += " && object_key ~ {:p}"
            params.p = prefix + "%"
        }

        const items = []
        const PAGE = 500
        for (let offset = 0, pages = 0; items.length < limit && pages < 20; pages++, offset += PAGE) {
            const rows = $app.findRecordsByFilter("shw_s3_objects", filter, "-updated_at,-id", PAGE, offset, params)
            for (const r of rows) {
                // exact prefix check (LIKE treats "_" / "%" as wildcards)
                if (prefix && r.getString("object_key").indexOf(prefix) !== 0) {
                    continue
                }
                items.push(objectDTO(r))
                if (items.length >= limit) {
                    break
                }
            }
            if (rows.length < PAGE) {
                break
            }
        }
        return e.json(200, { items: items })
    }

    function handleDownload() {
        const bucket = validateBucket(queryParam("bucket") || defaultBucket())
        const key = validateKey(queryParam("key"))
        const rec = findOne($app, "shw_s3_objects", "owner = {:o} && bucket = {:b} && object_key = {:k}", { o: owner, b: bucket, k: key })
        if (!rec) {
            throw new NotFoundError("Object not found.")
        }
        const p = objectPath(bucket, key)
        if (!pathExists(p)) {
            throw new NotFoundError("Object is missing from the bucket store.")
        }
        const filename = safeFilename(rec.getString("filename"), "download.bin")
        const asciiName = filename.replace(/[^\x20-\x7e]/g, "_").replace(/["\\]/g, "_")
        const h = e.response.header()
        h.set("Content-Disposition", "attachment; filename=\"" + asciiName + "\"; filename*=UTF-8''" + encodeURIComponent(filename))
        h.set("X-Content-Type-Options", "nosniff")
        h.set("Cache-Control", "private, no-store")
        const sha = rec.getString("sha256")
        if (sha) {
            h.set("X-SHW-SHA256", sha)
        }
        // my-pocketbase v0.40.6 BindOS has no `$os.open` (only openRoot /
        // openInRoot); os.OpenInRoot(dir, name) opens read-only and also
        // refuses any path that escapes the bucket directory.
        const f = typeof $os.openInRoot === "function" ? $os.openInRoot(bucketRoot(bucket), key) : $os.open(p)
        try {
            return e.stream(200, rec.getString("content_type") || "application/octet-stream", f)
        } finally {
            try {
                f.close()
            } catch (_) {
                // ignore
            }
        }
    }

    function handleAppendLog() {
        const body = readJSONBody(MAX_DETAIL_BYTES + 4096)
        const category = typeof body.category === "string" ? body.category : ""
        if (LOG_CATEGORIES.indexOf(category) === -1) {
            throw new BadRequestError("Invalid category.")
        }
        const action = typeof body.action === "string" ? body.action.trim() : ""
        if (!ACTION_RE.test(action)) {
            throw new BadRequestError("Invalid action.")
        }
        const status = body.status === undefined || body.status === null || body.status === "" ? "ok" : body.status
        if (LOG_STATUSES.indexOf(status) === -1) {
            throw new BadRequestError("Invalid status.")
        }
        if (body.title !== undefined && body.title !== null && typeof body.title !== "string") {
            throw new BadRequestError("Invalid title.")
        }
        let detail = body.detail === undefined ? null : body.detail
        if (detail !== null && utf8Len(JSON.stringify(detail)) > MAX_DETAIL_BYTES) {
            throw new BadRequestError("Field 'detail' is too large.")
        }
        const rec = new Record($app.findCollectionByNameOrId("shw_activity_logs"))
        rec.set("owner", owner)
        rec.set("category", category)
        rec.set("action", action)
        rec.set("title", String(body.title || "").substring(0, 500))
        rec.set("detail_json", detail)
        rec.set("status", status)
        $app.save(rec)
        return e.json(200, logDTO(rec))
    }

    function handleListLogs() {
        const limit = parseLimit(queryParam("limit"), DEFAULT_LOG_LIMIT, MAX_LOG_LIMIT)
        const category = queryParam("category")
        if (category && LOG_CATEGORIES.indexOf(category) === -1) {
            throw new BadRequestError("Invalid category.")
        }
        let filter = "owner = {:o}"
        const params = { o: owner }
        if (category) {
            filter += " && category = {:c}"
            params.c = category
        }
        const rows = $app.findRecordsByFilter("shw_activity_logs", filter, "-created_at,-id", limit, 0, params)
        return e.json(200, { items: rows.map(logDTO) })
    }

    // ---------------------------------------------------------------
    // dispatch
    // ---------------------------------------------------------------
    const route = e.request.method + " " + e.request.url.path.replace(/\/+$/, "")
    switch (route) {
        case "POST /api/shw/s3/upload":
            return handleUpload()
        case "GET /api/shw/s3/list":
            return handleList()
        case "GET /api/shw/s3/download":
            return handleDownload()
        case "POST /api/shw/logs":
            return handleAppendLog()
        case "GET /api/shw/logs":
            return handleListLogs()
        default:
            throw new NotFoundError("Unknown SHW route.")
    }
}

routerAdd("POST", "/api/shw/s3/upload", __shwS3ApiHandler, $apis.requireAuth("users"), $apis.bodyLimit(50 * 1024 * 1024 + 512 * 1024))
routerAdd("GET", "/api/shw/s3/list", __shwS3ApiHandler, $apis.requireAuth("users"))
routerAdd("GET", "/api/shw/s3/download", __shwS3ApiHandler, $apis.requireAuth("users"))
routerAdd("POST", "/api/shw/logs", __shwS3ApiHandler, $apis.requireAuth("users"), $apis.bodyLimit(128 * 1024))
routerAdd("GET", "/api/shw/logs", __shwS3ApiHandler, $apis.requireAuth("users"))
