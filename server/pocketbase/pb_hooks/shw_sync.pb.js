/// <reference path="../pb_data/types.d.ts" />

// SinsulHardWorker (SHW) sync API for PocketBase v0.40.x (goja JSVM).
//
// Routes:
//   GET  /api/shw/health                 (public)
//   GET  /api/shw/bootstrap              (users auth)  ?deviceId=&deviceName=&appVersion=
//        keys: { openai, gemini, flow, openaiSource, geminiSource, flowSource }
//        keys.flow is ONLY the caller's own saved shw_user_keys.flow_api_key
//        (flowSource "user" | ""); the SHW_FLOW_API_KEY env fallback is never exported.
//   PUT  /api/shw/keys                   (users auth)  { openai?, gemini?, flow? }
//        omitted/null = untouched, "" = clear, non-empty = store sealed with
//        SHW_KEYS_ENC_KEY (503 shw_keys_encryption_required when it is not set,
//        unless SHW_ALLOW_PLAINTEXT_KEYS=1) -> { ok, hasOpenAI, hasGemini, hasFlow, *Source }
//   POST /api/shw/sync/push              (users auth)
//   GET  /api/shw/sync/pull              (users auth)  ?cursor=0&limit=200
//   GET  /api/shw/sync/snapshot/full     (users auth)
//
// IMPORTANT (PocketBase JSVM scoping): every route handler is serialized and
// executed in its own isolated VM program, so it cannot see variables or
// functions declared at the top level of this file. That is why all helpers
// live INSIDE __shwSyncApiHandler and the same handler is registered for every
// authenticated route (it dispatches on method + path).
//
// Optional environment variables (never logged):
//   SHW_OPENAI_API_KEY / SHW_GEMINI_API_KEY - fallback AI keys when the user
//                                             has not saved their own keys.
//   SHW_KEYS_ENC_KEY                        - exactly 32 chars. Required to save
//                                             keys from the app: they are AES-256
//                                             encrypted at rest, and plaintext
//                                             keys left by older versions are
//                                             sealed on the next start.
//   SHW_ALLOW_PLAINTEXT_KEYS                - "1" keeps the old behaviour of
//                                             storing keys unencrypted when
//                                             SHW_KEYS_ENC_KEY is not set.
//   SHW_SNAPSHOT_KEEP                       - DB snapshots kept per device (default 5).

routerAdd("GET", "/api/shw/health", (e) => {
    return e.json(200, {
        ok: true,
        service: "sinsulhardworker",
        version: 1,
        serverTime: new Date().toISOString(),
    })
})

function __shwSyncApiHandler(e) {
    const API_VERSION = 1
    const MAX_PUSH_CHANGES = 500
    const MAX_PUSH_BODY_BYTES = 5 * 1024 * 1024
    const MAX_PAYLOAD_BYTES = 2 * 1024 * 1024
    const DEFAULT_PULL_LIMIT = 200
    const MAX_PULL_LIMIT = 1000
    const MAX_KEY_LENGTH = 512
    const SNAPSHOT_PAGE = 500
    const ID_RE = /^[A-Za-z0-9][A-Za-z0-9._:\-]{0,127}$/
    const ENTITY_RE = /^[a-z][a-z0-9_]{0,63}$/
    const ENC_PREFIX = "enc:v1:"

    // ---------------------------------------------------------------
    // auth guard (requireAuth("users") middleware runs first; this is a
    // defense-in-depth check so a misconfigured route can never leak data)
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
        // "2006-01-02 15:04:05.000Z" -> RFC3339 "2006-01-02T15:04:05.000Z"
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

    function queryParam(name) {
        const v = e.request.url.query().get(name)
        return typeof v === "string" ? v.trim() : ""
    }

    function normalizeISO(value, field) {
        if (value === undefined || value === null || value === "") {
            return ""
        }
        if (typeof value !== "string") {
            throw new BadRequestError("Invalid " + field + ".")
        }
        const t = new Date(value)
        if (isNaN(t.getTime())) {
            throw new BadRequestError("Invalid " + field + ".")
        }
        return t.toISOString()
    }

    function latestSeq(app) {
        const m = new DynamicModel({ maxSeq: 0 })
        app.db()
            .newQuery("SELECT CAST(COALESCE(MAX([[seq]]), 0) AS INTEGER) AS [[maxSeq]] FROM {{shw_sync_changes}} WHERE [[owner]] = {:owner}")
            .bind({ owner: owner })
            .one(m)
        return m.maxSeq || 0
    }

    function encKey() {
        const k = $os.getenv("SHW_KEYS_ENC_KEY") || ""
        if (k && k.length !== 32) {
            throw new InternalServerError("Server key encryption is misconfigured.")
        }
        return k
    }

    function sealKey(plain) {
        if (!plain) {
            return ""
        }
        const k = encKey()
        if (!k) {
            if (($os.getenv("SHW_ALLOW_PLAINTEXT_KEYS") || "") === "1") {
                return plain
            }
            throw new ApiError(503, "서버에 키 암호화(SHW_KEYS_ENC_KEY)가 설정되지 않아 API 키를 저장하지 않았습니다. 서버 관리자에게 문의하세요.", { code: "shw_keys_encryption_required" })
        }
        return ENC_PREFIX + $security.encrypt(toBytes(plain), k)
    }

    function openKey(stored) {
        if (!stored) {
            return ""
        }
        if (stored.indexOf(ENC_PREFIX) !== 0) {
            return stored
        }
        const k = $os.getenv("SHW_KEYS_ENC_KEY") || ""
        if (k.length !== 32) {
            return ""
        }
        try {
            return $security.decrypt(stored.substring(ENC_PREFIX.length), k)
        } catch (_) {
            return ""
        }
    }

    function resolveKeys(app) {
        const rec = findOne(app, "shw_user_keys", "owner = {:owner}", { owner: owner })
        let openai = rec ? openKey(rec.getString("openai_api_key")) : ""
        let gemini = rec ? openKey(rec.getString("gemini_api_key")) : ""
        let openaiSource = openai ? "user" : ""
        let geminiSource = gemini ? "user" : ""
        if (!openai) {
            openai = $os.getenv("SHW_OPENAI_API_KEY") || ""
            openaiSource = openai ? "env" : ""
        }
        if (!gemini) {
            gemini = $os.getenv("SHW_GEMINI_API_KEY") || ""
            geminiSource = gemini ? "env" : ""
        }
        // Flow: ONLY the owner's own saved key is ever returned to the client.
        // The server-wide SHW_FLOW_API_KEY fallback stays server-side (used by
        // shw_flow.pb.js) and is reported here as a boolean only.
        const flow = rec ? openKey(rec.getString("flow_api_key")) : ""
        return {
            openai: openai,
            gemini: gemini,
            flow: flow,
            openaiSource: openaiSource,
            geminiSource: geminiSource,
            flowSource: flow ? "user" : "",
            flowServerFallback: !!($os.getenv("SHW_FLOW_API_KEY") || ""),
        }
    }

    function templateDTO(r) {
        return {
            id: r.id,
            collection: "shw_templates",
            kind: r.getString("kind"),
            name: r.getString("name"),
            sha256: r.getString("sha256"),
            file: r.getString("file"),
            updatedAt: isoOf(r, "updated_at"),
        }
    }

    function listTemplates(app) {
        return app
            .findRecordsByFilter("shw_templates", "owner = {:owner}", "kind,name", 500, 0, { owner: owner })
            .map(templateDTO)
    }

    function latestSnapshot(app) {
        const list = app.findRecordsByFilter("shw_device_snapshots", "owner = {:owner}", "-created_at,-id", 1, 0, { owner: owner })
        if (!list.length) {
            return null
        }
        const r = list[0]
        return {
            id: r.id,
            collection: "shw_device_snapshots",
            deviceId: r.getString("device_id"),
            sha256: r.getString("sha256"),
            sizeBytes: r.getInt("size_bytes"),
            file: r.getString("file"),
            createdAt: isoOf(r, "created_at"),
        }
    }

    function touchDevice(app, deviceId, deviceName, appVersion) {
        if (!deviceId || !ID_RE.test(deviceId)) {
            return
        }
        let rec = findOne(app, "shw_devices", "owner = {:owner} && device_id = {:device}", { owner: owner, device: deviceId })
        if (!rec) {
            rec = new Record(app.findCollectionByNameOrId("shw_devices"))
            rec.set("owner", owner)
            rec.set("device_id", deviceId)
        }
        if (deviceName) {
            rec.set("name", String(deviceName).substring(0, 200))
        }
        if (appVersion) {
            rec.set("app_version", String(appVersion).substring(0, 64))
        }
        rec.set("last_seen_at", new DateTime())
        app.save(rec)
    }

    function recordDTO(r) {
        return {
            entityType: r.getString("entity_type"),
            uid: r.getString("uid"),
            revision: r.getInt("revision"),
            deletedAt: isoOf(r, "deleted_at"),
            updatedAt: isoOf(r, "updated_at"),
            payload: jsonOf(r, "payload_json"),
        }
    }

    function changeDTO(r) {
        return {
            seq: r.getInt("seq"),
            deviceId: r.getString("device_id"),
            opId: r.getString("op_id"),
            entityType: r.getString("entity_type"),
            uid: r.getString("uid"),
            op: r.getString("op"),
            revision: r.getInt("revision"),
            deletedAt: isoOf(r, "deleted_at"),
            payload: jsonOf(r, "payload_json"),
            createdAt: isoOf(r, "created_at"),
        }
    }

    // ---------------------------------------------------------------
    // route handlers
    // ---------------------------------------------------------------
    function handleBootstrap() {
        const deviceId = queryParam("deviceId")
        if (deviceId) {
            try {
                touchDevice($app, deviceId, queryParam("deviceName"), queryParam("appVersion"))
            } catch (err) {
                $app.logger().warn("[shw] bootstrap device touch failed", "owner", owner)
            }
        }

        const keys = resolveKeys($app)

        return e.json(200, {
            apiVersion: API_VERSION,
            userId: owner,
            email: authRecord.email(),
            cursor: latestSeq($app),
            serverTime: new Date().toISOString(),
            keys: {
                openai: keys.openai,
                gemini: keys.gemini,
                flow: keys.flow, // owner's saved key only (never the env fallback)
                openaiSource: keys.openaiSource,
                geminiSource: keys.geminiSource,
                flowSource: keys.flowSource, // "user" | ""
            },
            templates: listTemplates($app),
            latestSnapshot: latestSnapshot($app),
        })
    }

    function handleSaveKeys() {
        const body = readJSONBody(64 * 1024)
        const updates = {}
        // undefined/null => untouched, "" => clear, non-empty => sealKey() + store
        const fields = { openai: "openai_api_key", gemini: "gemini_api_key", flow: "flow_api_key" }

        for (const k of Object.keys(fields)) {
            const v = body[k]
            if (v === undefined || v === null) {
                continue // nil => leave untouched
            }
            if (typeof v !== "string") {
                throw new BadRequestError("Field '" + k + "' must be a string.")
            }
            const trimmed = v.trim()
            if (trimmed.length > MAX_KEY_LENGTH || /[\r\n\t]/.test(trimmed)) {
                throw new BadRequestError("Field '" + k + "' is invalid.")
            }
            updates[fields[k]] = trimmed // "" explicitly clears the saved key
        }

        if (Object.keys(updates).length) {
            // seal before the transaction so config errors surface as clean API errors
            const sealed = {}
            for (const f of Object.keys(updates)) {
                sealed[f] = sealKey(updates[f])
            }

            $app.runInTransaction((txApp) => {
                let rec = findOne(txApp, "shw_user_keys", "owner = {:owner}", { owner: owner })
                if (!rec) {
                    rec = new Record(txApp.findCollectionByNameOrId("shw_user_keys"))
                    rec.set("owner", owner)
                }
                for (const f of Object.keys(sealed)) {
                    rec.set(f, sealed[f])
                }
                txApp.save(rec)
            })
        }

        const keys = resolveKeys($app)
        return e.json(200, {
            ok: true,
            hasOpenAI: !!keys.openai,
            hasGemini: !!keys.gemini,
            // effective availability: the owner's key or the server fallback
            hasFlow: !!keys.flow || keys.flowServerFallback,
            openaiSource: keys.openaiSource,
            geminiSource: keys.geminiSource,
            flowSource: keys.flowSource ? keys.flowSource : keys.flowServerFallback ? "env" : "",
        })
    }

    function handlePush() {
        const body = readJSONBody(MAX_PUSH_BODY_BYTES)

        const deviceId = typeof body.deviceId === "string" ? body.deviceId.trim() : ""
        if (!ID_RE.test(deviceId)) {
            throw new BadRequestError("Invalid deviceId.")
        }

        const rawChanges = body.changes === undefined || body.changes === null ? [] : body.changes
        if (!Array.isArray(rawChanges)) {
            throw new BadRequestError("Field 'changes' must be an array.")
        }
        if (rawChanges.length > MAX_PUSH_CHANGES) {
            throw new BadRequestError("Too many changes (max " + MAX_PUSH_CHANGES + " per push).")
        }

        // validate everything BEFORE opening the write transaction
        const changes = []
        for (let i = 0; i < rawChanges.length; i++) {
            const c = rawChanges[i]
            const where = "changes[" + i + "]"
            if (c === null || typeof c !== "object" || Array.isArray(c)) {
                throw new BadRequestError(where + " must be an object.")
            }
            const opId = typeof c.opId === "string" ? c.opId : ""
            const entityType = typeof c.entityType === "string" ? c.entityType : ""
            const uid = typeof c.uid === "string" ? c.uid : ""
            const op = c.op === "delete" ? "delete" : c.op === "upsert" ? "upsert" : ""
            if (!ID_RE.test(opId)) throw new BadRequestError(where + ".opId is invalid.")
            if (!ENTITY_RE.test(entityType)) throw new BadRequestError(where + ".entityType is invalid.")
            if (!ID_RE.test(uid)) throw new BadRequestError(where + ".uid is invalid.")
            if (!op) throw new BadRequestError(where + ".op must be 'upsert' or 'delete'.")

            let baseRevision = c.baseRevision === undefined || c.baseRevision === null ? 0 : c.baseRevision
            if (typeof baseRevision !== "number" || !isFinite(baseRevision) || baseRevision < 0 || Math.floor(baseRevision) !== baseRevision) {
                throw new BadRequestError(where + ".baseRevision must be a non-negative integer.")
            }

            const deletedAt = normalizeISO(c.deletedAt, where + ".deletedAt")

            let payloadJSON = null
            if (c.payload !== undefined && c.payload !== null) {
                payloadJSON = JSON.stringify(c.payload)
                if (utf8Len(payloadJSON) > MAX_PAYLOAD_BYTES) {
                    throw new BadRequestError(where + ".payload exceeds " + MAX_PAYLOAD_BYTES + " bytes.")
                }
            }
            if (op === "upsert" && payloadJSON === null) {
                throw new BadRequestError(where + ".payload is required for upsert.")
            }

            changes.push({
                opId: opId,
                entityType: entityType,
                uid: uid,
                op: op,
                baseRevision: baseRevision,
                deletedAt: deletedAt,
                payloadJSON: payloadJSON,
                force: c.force === true,
            })
        }

        const accepted = []
        const results = []
        const conflicts = []
        let cursor = 0

        $app.runInTransaction((txApp) => {
            touchDevice(txApp, deviceId, "", "")

            const recordsCol = txApp.findCollectionByNameOrId("shw_records")
            const changesCol = txApp.findCollectionByNameOrId("shw_sync_changes")
            const opsCol = txApp.findCollectionByNameOrId("shw_sync_ops")

            let seq = latestSeq(txApp)

            for (const c of changes) {
                // 1) idempotency: same (owner, device, opId) already applied
                const dup = findOne(txApp, "shw_sync_ops",
                    "owner = {:owner} && device_id = {:device} && op_id = {:op}",
                    { owner: owner, device: deviceId, op: c.opId })
                if (dup) {
                    const dupSeq = dup.getInt("seq")
                    const dupChange = dupSeq > 0
                        ? findOne(txApp, "shw_sync_changes", "owner = {:owner} && seq = {:seq}", { owner: owner, seq: dupSeq })
                        : null
                    accepted.push(c.opId)
                    results.push({
                        opId: c.opId,
                        entityType: c.entityType,
                        uid: c.uid,
                        revision: dupChange ? dupChange.getInt("revision") : 0,
                        seq: dupSeq,
                        duplicate: true,
                    })
                    continue
                }

                // 2) optimistic concurrency on the entity revision
                let rec = findOne(txApp, "shw_records",
                    "owner = {:owner} && entity_type = {:type} && uid = {:uid}",
                    { owner: owner, type: c.entityType, uid: c.uid })
                const currentRevision = rec ? rec.getInt("revision") : 0

                if (rec && !c.force && c.baseRevision !== currentRevision) {
                    // not journaled in shw_sync_ops => the client may rebase and retry with the same opId
                    conflicts.push({
                        opId: c.opId,
                        entityType: c.entityType,
                        uid: c.uid,
                        reason: "revision_mismatch",
                        baseRevision: c.baseRevision,
                        serverRevision: currentRevision,
                        serverDeletedAt: isoOf(rec, "deleted_at"),
                        serverPayload: jsonOf(rec, "payload_json"),
                    })
                    continue
                }

                // 3) apply
                if (!rec) {
                    rec = new Record(recordsCol)
                    rec.set("owner", owner)
                    rec.set("entity_type", c.entityType)
                    rec.set("uid", c.uid)
                }
                const newRevision = currentRevision + 1
                let deletedAt = ""
                rec.set("revision", newRevision)
                if (c.op === "delete") {
                    deletedAt = c.deletedAt || new Date().toISOString()
                    rec.set("deleted_at", deletedAt)
                    rec.set("payload_json", c.payloadJSON) // tombstone (null unless provided)
                } else {
                    rec.set("deleted_at", "")
                    rec.set("payload_json", c.payloadJSON)
                }
                txApp.save(rec)

                // 4) journal with a per-owner monotonically increasing seq
                seq++

                const ch = new Record(changesCol)
                ch.set("owner", owner)
                ch.set("seq", seq)
                ch.set("device_id", deviceId)
                ch.set("op_id", c.opId)
                ch.set("entity_type", c.entityType)
                ch.set("uid", c.uid)
                ch.set("op", c.op)
                ch.set("revision", newRevision)
                ch.set("deleted_at", deletedAt)
                ch.set("payload_json", c.payloadJSON)
                txApp.save(ch)

                const opRec = new Record(opsCol)
                opRec.set("owner", owner)
                opRec.set("device_id", deviceId)
                opRec.set("op_id", c.opId)
                opRec.set("seq", seq)
                txApp.save(opRec)

                accepted.push(c.opId)
                results.push({
                    opId: c.opId,
                    entityType: c.entityType,
                    uid: c.uid,
                    revision: newRevision,
                    seq: seq,
                    duplicate: false,
                })
            }

            cursor = seq
        })

        return e.json(200, {
            accepted: accepted,
            results: results,
            conflicts: conflicts,
            cursor: cursor,
        })
    }

    function handlePull() {
        let cursor = parseInt(queryParam("cursor") || "0", 10)
        if (!isFinite(cursor) || cursor < 0) {
            cursor = 0
        }
        let limit = parseInt(queryParam("limit") || String(DEFAULT_PULL_LIMIT), 10)
        if (!isFinite(limit) || limit <= 0) {
            limit = DEFAULT_PULL_LIMIT
        }
        if (limit > MAX_PULL_LIMIT) {
            limit = MAX_PULL_LIMIT
        }

        const rows = $app.findRecordsByFilter(
            "shw_sync_changes",
            "owner = {:owner} && seq > {:cursor}",
            "seq",
            limit + 1,
            0,
            { owner: owner, cursor: cursor },
        )

        const hasMore = rows.length > limit
        const page = hasMore ? rows.slice(0, limit) : rows
        const changes = page.map(changeDTO)
        const nextCursor = changes.length ? changes[changes.length - 1].seq : cursor

        return e.json(200, {
            changes: changes,
            nextCursor: nextCursor,
            hasMore: hasMore,
            latestCursor: latestSeq($app),
        })
    }

    function handleFullSnapshot() {
        // read the cursor FIRST: anything committed afterwards is re-delivered by
        // a subsequent pull(cursor), and re-applying is idempotent on the client.
        const cursor = latestSeq($app)

        const records = []
        let offset = 0
        for (;;) {
            const page = $app.findRecordsByFilter(
                "shw_records",
                "owner = {:owner} && deleted_at = ''",
                "entity_type,uid",
                SNAPSHOT_PAGE,
                offset,
                { owner: owner },
            )
            for (const r of page) {
                records.push(recordDTO(r))
            }
            if (page.length < SNAPSHOT_PAGE) {
                break
            }
            offset += SNAPSHOT_PAGE
        }

        return e.json(200, {
            cursor: cursor,
            serverTime: new Date().toISOString(),
            records: records,
            templates: listTemplates($app),
        })
    }

    // ---------------------------------------------------------------
    // dispatch
    // ---------------------------------------------------------------
    const route = e.request.method + " " + e.request.url.path.replace(/\/+$/, "")

    switch (route) {
        case "GET /api/shw/bootstrap":
            return handleBootstrap()
        case "PUT /api/shw/keys":
            return handleSaveKeys()
        case "POST /api/shw/sync/push":
            return handlePush()
        case "GET /api/shw/sync/pull":
            return handlePull()
        case "GET /api/shw/sync/snapshot/full":
            return handleFullSnapshot()
        default:
            throw new NotFoundError("Unknown SHW route.")
    }
}

routerAdd("GET", "/api/shw/bootstrap", __shwSyncApiHandler, $apis.requireAuth("users"))
routerAdd("PUT", "/api/shw/keys", __shwSyncApiHandler, $apis.requireAuth("users"), $apis.bodyLimit(64 * 1024))
routerAdd("POST", "/api/shw/sync/push", __shwSyncApiHandler, $apis.requireAuth("users"), $apis.bodyLimit(5 * 1024 * 1024))
routerAdd("GET", "/api/shw/sync/pull", __shwSyncApiHandler, $apis.requireAuth("users"))
routerAdd("GET", "/api/shw/sync/snapshot/full", __shwSyncApiHandler, $apis.requireAuth("users"))

// Seal plaintext keys saved before SHW_KEYS_ENC_KEY was configured, and warn
// when keys cannot be saved encrypted.
onBootstrap((e) => {
    e.next()
    const ENC_PREFIX = "enc:v1:"
    const FIELDS = ["openai_api_key", "gemini_api_key", "flow_api_key"]
    const k = $os.getenv("SHW_KEYS_ENC_KEY") || ""
    if (k.length !== 32) {
        const plaintext = ($os.getenv("SHW_ALLOW_PLAINTEXT_KEYS") || "") === "1"
        $app.logger().warn(
            k ? "[shw] SHW_KEYS_ENC_KEY must be exactly 32 characters; saving API keys is refused."
                : plaintext ? "[shw] SHW_KEYS_ENC_KEY is not set; API keys are stored unencrypted (SHW_ALLOW_PLAINTEXT_KEYS=1)."
                    : "[shw] SHW_KEYS_ENC_KEY is not set; saving API keys from the app is refused.",
            "component", "shw_sync",
        )
        return
    }
    let records = []
    try {
        records = $app.findAllRecords("shw_user_keys")
    } catch (_) {
        return // collection not created yet
    }
    let sealed = 0
    for (const rec of records) {
        let changed = false
        for (const f of FIELDS) {
            const v = rec.getString(f)
            if (v && v.indexOf(ENC_PREFIX) !== 0) {
                rec.set(f, ENC_PREFIX + $security.encrypt(toBytes(v), k))
                changed = true
            }
        }
        if (changed) {
            try {
                $app.save(rec)
                sealed++
            } catch (err) {
                $app.logger().error("[shw] sealing stored API keys failed", "component", "shw_sync", "record", rec.id)
            }
        }
    }
    if (sealed > 0) {
        $app.logger().info("[shw] sealed plaintext API keys", "component", "shw_sync", "records", sealed)
    }
})

// Keep only the newest N DB snapshots per (owner, device) to bound storage.
onRecordAfterCreateSuccess((e) => {
    e.next()

    let keep = parseInt($os.getenv("SHW_SNAPSHOT_KEEP") || "5", 10)
    if (!isFinite(keep) || keep < 1) {
        keep = 5
    }

    try {
        const stale = e.app.findRecordsByFilter(
            "shw_device_snapshots",
            "owner = {:owner} && device_id = {:device}",
            "-created_at,-id",
            200,
            keep,
            { owner: e.record.getString("owner"), device: e.record.getString("device_id") },
        )
        for (const r of stale) {
            e.app.delete(r)
        }
    } catch (err) {
        e.app.logger().warn("[shw] snapshot pruning failed", "collection", "shw_device_snapshots")
    }
}, "shw_device_snapshots")
