/// <reference path="../pb_data/types.d.ts" />

// SinsulHardWorker (SHW) generic Flow REST API connector for PocketBase v0.40.x (goja JSVM).
//
// Routes (all require a "users" auth token):
//   GET  /api/shw/flow/status     -> { configured, baseUrl, hasKey, keySource, itemsPathConfigured, publishPathConfigured }
//   GET  /api/shw/flow/items      ?path=/x/y&kind=&project=&from=&to=&page=&limit=
//   POST /api/shw/flow/publish    { projectRef, title, body, attachmentKeys, idempotencyKey }
//
// Nothing about a specific Flow workspace, project or API vendor is hardcoded:
// the base URL, paths and key all come from the server environment (or the
// caller's hidden shw_user_keys.flow_api_key), and project refs come from the
// request. The API key is never returned to the client.
//
// Environment variables:
//   SHW_FLOW_API_BASE      - e.g. https://flow-api.example.invalid (required)
//   SHW_FLOW_API_KEY       - fallback key when the user has no saved flow_api_key
//   SHW_FLOW_ITEMS_PATH    - default items path (e.g. /v1/items)
//   SHW_FLOW_PUBLISH_PATH  - publish path, may contain {projectRef} (e.g. /v1/projects/{projectRef}/posts)
//   SHW_FLOW_AUTH_HEADER   - header name for the key (default "Authorization")
//   SHW_FLOW_AUTH_SCHEME   - value prefix (default "Bearer"; "none" sends the raw key)
//   SHW_KEYS_ENC_KEY       - decrypts "enc:v1:" sealed per-user keys (see shw_sync.pb.js)
//   SHW_S3_BUCKET          - default bucket for attachmentKeys (default "shw-archive")
//
// IMPORTANT (PocketBase JSVM scoping): every helper lives INSIDE
// __shwFlowApiHandler (handlers run in isolated VM programs).

function __shwFlowApiHandler(e) {
    const HTTP_TIMEOUT_SEC = 30
    const MAX_ITEMS = 500
    const MAX_BODY_CHARS = 64 * 1024
    const MAX_ATTACHMENTS = 20
    const ENC_PREFIX = "enc:v1:"
    const IDEM_RE = /^[A-Za-z0-9][A-Za-z0-9._:\-]{0,127}$/
    const BUCKET_RE = /^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$/
    const PATH_RE = /^\/[A-Za-z0-9\-._~%!$&'()*+,;=:@\/{}]*$/
    const PASS_QUERY = ["kind", "project", "from", "to", "page", "limit", "cursor", "q"]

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

    function env(name) {
        return String($os.getenv(name) || "").trim()
    }

    function baseUrl() {
        const raw = env("SHW_FLOW_API_BASE").replace(/\/+$/, "")
        if (!raw) return ""
        const m = /^(https?):\/\/([^\/?#@\s]+)(\/[^?#\s]*)?$/i.exec(raw)
        return m ? m[1].toLowerCase() + "://" + m[2] + (m[3] || "") : ""
    }

    function sanitizedHost(base) {
        const m = /^(https?:\/\/[^\/?#]+)/i.exec(base)
        return m ? m[1] : ""
    }

    function openKey(stored) {
        if (!stored) return ""
        if (stored.indexOf(ENC_PREFIX) !== 0) return stored
        const k = env("SHW_KEYS_ENC_KEY")
        if (k.length !== 32) return ""
        try {
            return $security.decrypt(stored.substring(ENC_PREFIX.length), k)
        } catch (_) {
            return ""
        }
    }

    function resolveKey() {
        let userKey = ""
        try {
            const rec = findOne($app, "shw_user_keys", "owner = {:o}", { o: owner })
            userKey = rec ? openKey(rec.getString("flow_api_key")) : ""
        } catch (_) {
            userKey = ""
        }
        if (userKey) return { key: userKey, source: "user" }
        const envKey = env("SHW_FLOW_API_KEY")
        return { key: envKey, source: envKey ? "env" : "" }
    }

    function requireConfig() {
        const base = baseUrl()
        if (!base) {
            throw new ApiError(503, "Flow connector is not configured on the server.", { code: "flow_not_configured" })
        }
        const key = resolveKey()
        if (!key.key) {
            throw new ApiError(412, "Flow API key is not configured.", { code: "flow_key_missing" })
        }
        return { base: base, key: key.key }
    }

    function authHeaders(key) {
        const name = env("SHW_FLOW_AUTH_HEADER") || "Authorization"
        const scheme = env("SHW_FLOW_AUTH_SCHEME")
        const h = { Accept: "application/json" }
        if (!/^[A-Za-z0-9\-]{1,64}$/.test(name) || /[\r\n]/.test(key)) {
            throw new ApiError(500, "Flow connector auth header is misconfigured.")
        }
        h[name] = scheme.toLowerCase() === "none" ? key : (scheme || "Bearer") + " " + key
        return h
    }

    function checkPath(p) {
        if (!p || p.length > 512 || !PATH_RE.test(p) || p.indexOf("//") !== -1 || /(^|\/)\.\.?(\/|$)/.test(p)) {
            throw new BadRequestError("Invalid Flow API path.")
        }
        return p
    }

    function responseText(res) {
        if (res.body !== undefined && res.body !== null) return toString(res.body)
        return typeof res.raw === "string" ? res.raw : ""
    }

    function parseJSON(text) {
        try {
            return JSON.parse(String(text || "").replace(/^﻿/, ""))
        } catch (_) {
            return null
        }
    }

    function getPath(obj, path) {
        let cur = obj
        for (const p of path.split(".")) {
            if (cur === null || cur === undefined || typeof cur !== "object") return undefined
            cur = cur[p]
        }
        return cur
    }

    function firstOf(obj, names) {
        for (const n of names) {
            const v = getPath(obj, n)
            if (v !== undefined && v !== null && v !== "") return v
        }
        return undefined
    }

    function str(v, max) {
        if (v === undefined || v === null) return ""
        if (typeof v === "object") {
            const inner = firstOf(v, ["name", "title", "id"])
            v = inner === undefined ? "" : inner
        }
        return String(v).substring(0, max)
    }

    function isoOrEmpty(v) {
        if (v === undefined || v === null || v === "") return ""
        if (typeof v === "number") {
            const ms = v < 1e12 ? v * 1000 : v
            return new Date(ms).toISOString()
        }
        const t = Date.parse(String(v))
        return isNaN(t) ? String(v).substring(0, 64) : new Date(t).toISOString()
    }

    function stripTags(s) {
        return String(s || "").replace(/<[^>]*>/g, " ").replace(/\s+/g, " ").trim()
    }

    function normalizeItems(data) {
        let list = Array.isArray(data) ? data : null
        if (!list && data && typeof data === "object") {
            for (const p of ["items", "data", "results", "list", "records", "tasks", "events", "data.items", "data.list", "response.items"]) {
                const v = getPath(data, p)
                if (Array.isArray(v)) {
                    list = v
                    break
                }
            }
        }
        const out = []
        for (const it of list || []) {
            if (!it || typeof it !== "object") continue
            out.push({
                id: str(firstOf(it, ["id", "uid", "key", "itemId", "taskId", "eventId", "postId"]), 200),
                kind: str(firstOf(it, ["kind", "type", "category", "itemType"]), 64),
                project: str(firstOf(it, ["project", "projectName", "project_name", "projectRef", "projectId", "project.name"]), 200),
                title: str(firstOf(it, ["title", "name", "subject", "summary"]), 500),
                dueAt: isoOrEmpty(firstOf(it, ["dueAt", "due_at", "due", "deadline", "dueDate", "startAt", "start_at", "start"])),
                endsAt: isoOrEmpty(firstOf(it, ["endsAt", "ends_at", "endAt", "end_at", "end", "endDate"])),
                url: str(firstOf(it, ["url", "link", "href", "webUrl", "permalink"]), 2048),
                summary: stripTags(str(firstOf(it, ["summary", "description", "content", "body", "memo"]), 4000)).substring(0, 500),
            })
            if (out.length >= MAX_ITEMS) break
        }
        return out
    }

    function logActivity(action, title, detail, status) {
        try {
            const rec = new Record($app.findCollectionByNameOrId("shw_activity_logs"))
            rec.set("owner", owner)
            rec.set("category", "flow")
            rec.set("action", action)
            rec.set("title", String(title || "").substring(0, 500))
            rec.set("detail_json", detail === undefined ? null : detail)
            rec.set("status", status || "ok")
            $app.save(rec)
        } catch (_) {
            $app.logger().warn("[shw] flow activity log write failed", "action", action)
        }
    }

    // ---------------------------------------------------------------
    // route handlers
    // ---------------------------------------------------------------
    function handleStatus() {
        const base = baseUrl()
        const key = resolveKey()
        return e.json(200, {
            configured: !!base && !!key.key,
            baseUrl: sanitizedHost(base),
            hasKey: !!key.key,
            keySource: key.source,
            itemsPathConfigured: !!env("SHW_FLOW_ITEMS_PATH"),
            publishPathConfigured: !!env("SHW_FLOW_PUBLISH_PATH"),
        })
    }

    function handleItems() {
        const cfg = requireConfig()
        const path = checkPath(queryParam("path") || env("SHW_FLOW_ITEMS_PATH") || (() => {
            throw new ApiError(412, "No Flow items path configured (set SHW_FLOW_ITEMS_PATH or pass ?path=).", { code: "flow_items_path_missing" })
        })())
        const qs = []
        for (const name of PASS_QUERY) {
            const v = queryParam(name)
            if (v && v.length <= 200) qs.push(encodeURIComponent(name) + "=" + encodeURIComponent(v))
        }
        const url = cfg.base + path + (qs.length ? (path.indexOf("?") === -1 ? "?" : "&") + qs.join("&") : "")
        let res
        try {
            res = $http.send({ url: url, method: "GET", headers: authHeaders(cfg.key), timeout: HTTP_TIMEOUT_SEC })
        } catch (_) {
            throw new ApiError(502, "Flow API request failed.", { code: "flow_upstream_unreachable" })
        }
        if (res.statusCode < 200 || res.statusCode >= 300) {
            throw new ApiError(502, "Flow API returned HTTP " + res.statusCode + ".", { code: "flow_upstream_error", upstreamStatus: res.statusCode })
        }
        const data = parseJSON(responseText(res))
        if (data === null) {
            throw new ApiError(502, "Flow API did not return JSON.", { code: "flow_upstream_invalid" })
        }
        return e.json(200, { items: normalizeItems(data) })
    }

    function handlePublish() {
        const body = readJSONBody(MAX_BODY_CHARS * 4 + 16 * 1024)
        const projectRef = typeof body.projectRef === "string" ? body.projectRef.trim() : ""
        const title = typeof body.title === "string" ? body.title.trim() : ""
        const text = typeof body.body === "string" ? body.body : ""
        const idem = typeof body.idempotencyKey === "string" ? body.idempotencyKey.trim() : ""
        if (!projectRef || projectRef.length > 500 || /[\r\n]/.test(projectRef)) throw new BadRequestError("Invalid projectRef.")
        if (!title || title.length > 300) throw new BadRequestError("Invalid title.")
        if (text.length > MAX_BODY_CHARS) throw new BadRequestError("Field 'body' is too long.")
        if (!IDEM_RE.test(idem)) throw new BadRequestError("Invalid idempotencyKey.")
        const rawKeys = body.attachmentKeys === undefined || body.attachmentKeys === null ? [] : body.attachmentKeys
        if (!Array.isArray(rawKeys) || rawKeys.length > MAX_ATTACHMENTS) throw new BadRequestError("Invalid attachmentKeys.")

        // idempotency: a previous successful publish with the same key wins
        const prior = findOne($app, "shw_activity_logs",
            "owner = {:o} && category = 'flow' && action = 'publish' && status = 'ok' && detail_json.idempotencyKey = {:k}",
            { o: owner, k: idem })
        if (prior) {
            const d = jsonOf(prior, "detail_json") || {}
            return e.json(200, { ok: true, externalId: d.externalId || "", url: d.url || "", duplicate: true })
        }

        const cfg = requireConfig()
        const publishPath = env("SHW_FLOW_PUBLISH_PATH")
        if (!publishPath) {
            throw new ApiError(412, "No Flow publish path configured (set SHW_FLOW_PUBLISH_PATH).", { code: "flow_publish_path_missing" })
        }
        const path = checkPath(publishPath.split("{projectRef}").join(encodeURIComponent(projectRef)))

        // attachments must be S3 objects owned by the caller (metadata only, never bytes or S3 keys)
        const defBucket = env("SHW_S3_BUCKET") || "shw-archive"
        const attachments = []
        for (const k of rawKeys) {
            const bucket = k && typeof k === "object" && typeof k.bucket === "string" ? k.bucket : defBucket
            const key = typeof k === "string" ? k : k && typeof k === "object" && typeof k.key === "string" ? k.key : ""
            if (!BUCKET_RE.test(bucket) || !key || key.length > 1024) throw new BadRequestError("Invalid attachment key.")
            const obj = findOne($app, "shw_s3_objects", "owner = {:o} && bucket = {:b} && object_key = {:k}", { o: owner, b: bucket, k: key })
            if (!obj) throw new BadRequestError("Attachment not found: " + key)
            attachments.push({
                bucket: bucket,
                key: key,
                filename: obj.getString("filename"),
                contentType: obj.getString("content_type"),
                sizeBytes: obj.getInt("size_bytes"),
                sha256: obj.getString("sha256"),
            })
        }

        const headers = authHeaders(cfg.key)
        headers["Content-Type"] = "application/json"
        headers["Idempotency-Key"] = idem
        let res
        try {
            res = $http.send({
                url: cfg.base + path,
                method: "POST",
                headers: headers,
                body: JSON.stringify({ projectRef: projectRef, title: title, body: text, attachments: attachments, idempotencyKey: idem }),
                timeout: HTTP_TIMEOUT_SEC,
            })
        } catch (_) {
            logActivity("publish", title, { idempotencyKey: idem, projectRef: projectRef, error: "unreachable" }, "error")
            throw new ApiError(502, "Flow API request failed.", { code: "flow_upstream_unreachable" })
        }
        if (res.statusCode < 200 || res.statusCode >= 300) {
            logActivity("publish", title, { idempotencyKey: idem, projectRef: projectRef, upstreamStatus: res.statusCode }, "error")
            throw new ApiError(502, "Flow API returned HTTP " + res.statusCode + ".", { code: "flow_upstream_error", upstreamStatus: res.statusCode })
        }
        const data = parseJSON(responseText(res)) || {}
        const externalId = str(firstOf(data, ["externalId", "id", "postId", "itemId", "data.id", "result.id"]), 200)
        const url = str(firstOf(data, ["url", "link", "webUrl", "permalink", "data.url", "result.url"]), 2048)
        logActivity("publish", title, {
            idempotencyKey: idem,
            projectRef: projectRef,
            externalId: externalId,
            url: url,
            attachmentCount: attachments.length,
        }, "ok")
        return e.json(200, { ok: true, externalId: externalId, url: url, duplicate: false })
    }

    const route = e.request.method + " " + e.request.url.path.replace(/\/+$/, "")
    switch (route) {
        case "GET /api/shw/flow/status":
            return handleStatus()
        case "GET /api/shw/flow/items":
            return handleItems()
        case "POST /api/shw/flow/publish":
            return handlePublish()
        default:
            throw new NotFoundError("Unknown SHW route.")
    }
}

routerAdd("GET", "/api/shw/flow/status", __shwFlowApiHandler, $apis.requireAuth("users"))
routerAdd("GET", "/api/shw/flow/items", __shwFlowApiHandler, $apis.requireAuth("users"))
routerAdd("POST", "/api/shw/flow/publish", __shwFlowApiHandler, $apis.requireAuth("users"), $apis.bodyLimit(512 * 1024))
