/// <reference path="../pb_data/types.d.ts" />

// SinsulHardWorker (SHW) Flow Open API v2.3.0 connector + 24/7 cache for
// PocketBase v0.40.x (goja JSVM).
//
// Upstream (Flow Open API v2.3.0):
//   base    : $SHW_FLOW_API_BASE (default https://api.flow.team)
//   auth    : x-flow-api-key: <key>   +   Content-Type: application/json
//   envelope: { "response": { "success": true, "data": ... } }
//             { "response": { "success": false, "error": { "code", "message" } } }
//   dates   : "YYYYMMDDHHmmss" in GMT+09:00 (KST) unless the item says otherwise
//   key     : per-user shw_user_keys.flow_api_key (sealed "enc:v1:" when
//             SHW_KEYS_ENC_KEY is set), server-side fallback $SHW_FLOW_API_KEY.
//             The key is NEVER returned by any route of this file.
//   scopes  : users.read, chats.read, chats.write (or chats.all)
//
// Cron jobs (UTC). Every job holds a shw_watcher_locks lock (no overlap), a
// per-(owner, job) lock (no overlap with on-demand syncs), a run budget, and
// honours shw_flow_sync_state.backoff_until (set on 429 / 5xx / unreachable,
// Retry-After aware):
//   shw_flow_chat_sync      "*/2 * * * *"   rooms -> new messages of changed rooms
//   shw_flow_calendar_sync  "*/10 * * * *"  calendars + events (now-7d .. now+42d)
//   shw_flow_projects_sync  "0 */6 * * *"   projects
//   shw_flow_prune          "30 3 * * *"    events ended > 30 days ago, chats beyond 300/room
//
// Owners synced by the crons: every owner with a saved flow_api_key, plus
// (only when SHW_FLOW_API_KEY is set) every owner that has run an on-demand
// sync at least once (i.e. has shw_flow_sync_state rows).
//
// Routes (all require a "users" auth token):
//   GET  /api/shw/flow/status
//   POST /api/shw/flow/sync
//   GET  /api/shw/flow/projects                 ?refresh=1
//   GET  /api/shw/flow/calendars                ?refresh=1
//   GET  /api/shw/flow/calendar                 ?start=ISO&end=ISO&refresh=1
//   POST /api/shw/flow/calendar/events          { calendarSrno, eventName, eventBody, allDay, start, end, location, public, publicName, repeatEvents, idempotencyKey }
//   GET  /api/shw/flow/chats                    ?refresh=1
//   GET  /api/shw/flow/chats/{roomId}/messages  ?limit=50&refresh=1
//   POST /api/shw/flow/chats/{roomId}/messages  { contents }
//   GET  /api/shw/flow/items                    ?kind=event|project&project=&from=&to=&limit=
//   POST /api/shw/flow/publish                  { projectRef, title, body, attachmentKeys, idempotencyKey }
//
// Short-lived Flow download URLs (url / attachUrl / *Url) are NEVER cached.
//
// IMPORTANT (PocketBase JSVM scoping): every routerAdd/cronAdd handler is
// re-compiled from its source text in an isolated VM, so EVERYTHING lives
// inside __shwFlowEngine. The cron jobs are registered with the engine's own
// source text wrapped as "function () { return (<engine>)({ shwCronJob }) }"
// (cronAdd compiles the handler from its string form), so the four jobs share
// one self-contained engine without any top-level helpers.
//
// Environment variables:
//   SHW_FLOW_API_BASE   - Flow API base URL (default https://api.flow.team)
//   SHW_FLOW_API_KEY    - server-side fallback key (never exported)
//   SHW_KEYS_ENC_KEY    - decrypts "enc:v1:" sealed per-user keys (see shw_sync.pb.js)
//   SHW_S3_BUCKET       - default bucket for publish attachmentKeys (default "shw-archive")

function __shwFlowEngine(e) {
    const DEFAULT_BASE = "https://api.flow.team"
    const HTTP_TIMEOUT_SEC = 25
    const ENC_PREFIX = "enc:v1:"
    const KST_OFFSET_MIN = 9 * 60
    const GMT_KST = "GMT+09:00"
    const MINUTE_MS = 60 * 1000
    const DAY_MS = 24 * 60 * MINUTE_MS

    const CAL_PAST_DAYS = 7
    const CAL_FUTURE_DAYS = 42
    const CAL_PAGE_SIZE = 100
    const CAL_MAX_PAGES = 20
    const CAL_MAX_DETAILS = 80
    const CHAT_ROOM_PAGE = 100
    const CHAT_ROOM_MAX_PAGES = 3
    const CHAT_MSG_PAGE = 50
    const CHAT_MSG_MAX_PAGES = 3
    const CHAT_ROOMS_PER_RUN = 25
    const CHAT_ROOMS_ON_DEMAND = 10
    const PROJECT_MAX_PAGES = 20
    const PRUNE_EVENT_DAYS = 30
    const PRUNE_CHAT_KEEP = 300
    const PRUNE_BATCH = 200
    const PRUNE_MAX_BATCHES = 100
    const MAX_OWNERS_PER_TICK = 200
    const BACKOFF_BASE_MS = 2 * MINUTE_MS
    const BACKOFF_MAX_MS = 60 * MINUTE_MS
    const BACKOFF_AUTH_MS = 30 * MINUTE_MS

    const JOBS = {
        chat: { lockTtl: 5 * MINUTE_MS, budget: 100 * 1000 },
        calendar: { lockTtl: 15 * MINUTE_MS, budget: 8 * MINUTE_MS },
        projects: { lockTtl: 15 * MINUTE_MS, budget: 8 * MINUTE_MS },
        prune: { lockTtl: 30 * MINUTE_MS, budget: 20 * MINUTE_MS },
    }

    const MAX_BODY_CHARS = 64 * 1024
    const MAX_ATTACHMENTS = 20
    const MAX_CHAT_CHARS = 10000
    const IDEM_RE = /^[A-Za-z0-9][A-Za-z0-9._:\-]{0,127}$/
    const BUCKET_RE = /^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$/
    const REF_RE = /^[A-Za-z0-9._:\-]{1,128}$/
    const URLISH_RE = /url|link|href|path|token/i

    const isCron = !e || !e.request
    const cronJob = isCron && e && typeof e.shwCronJob === "string" ? e.shwCronJob : ""

    // ---------------------------------------------------------------
    // generic helpers
    // ---------------------------------------------------------------
    function isNoRows(err) {
        return String(err).indexOf("no rows in result set") !== -1
    }

    function findOne(collection, filter, params) {
        try {
            return $app.findFirstRecordByFilter(collection, filter, params)
        } catch (err) {
            if (isNoRows(err)) return null
            throw err
        }
    }

    function errText(err) {
        try {
            if (err && err.__flow) return err.message
            if (err && err.message) return String(err.message)
            return String(err)
        } catch (_) {
            return "unknown error"
        }
    }

    function isoOf(record, field) {
        const dt = record.getDateTime(field)
        if (!dt || dt.isZero()) return ""
        // "2006-01-02 15:04:05.000Z" -> "2006-01-02T15:04:05.000Z"
        return dt.string().replace(" ", "T")
    }

    function msOf(record, field) {
        const iso = isoOf(record, field)
        if (!iso) return 0
        const t = Date.parse(iso)
        return isNaN(t) ? 0 : t
    }

    function pbDate(ms) {
        return new Date(ms).toISOString().replace("T", " ")
    }

    function jsonOf(record, field) {
        const raw = record.get(field)
        if (raw === null || raw === undefined) return null
        const s = toString(raw)
        if (!s || s === "null") return null
        try {
            return JSON.parse(s)
        } catch (_) {
            return null
        }
    }

    function utf8Len(s) {
        let n = 0
        for (let i = 0; i < s.length; i++) {
            const c = s.charCodeAt(i)
            if (c < 0x80) n += 1
            else if (c < 0x800) n += 2
            else if (c >= 0xd800 && c <= 0xdbff) {
                n += 4
                i++
            } else n += 3
        }
        return n
    }

    function env(name) {
        return String($os.getenv(name) || "").trim()
    }

    function logInfo(msg) {
        try {
            $app.logger().info("[shw_flow] " + msg, "component", "shw_flow")
        } catch (_) {
            // ignore
        }
    }

    function logWarn(msg) {
        try {
            $app.logger().warn("[shw_flow] " + msg, "component", "shw_flow")
        } catch (_) {
            // ignore
        }
    }

    function getPath(obj, path) {
        let cur = obj
        const parts = path.split(".")
        for (let i = 0; i < parts.length; i++) {
            if (cur === null || cur === undefined || typeof cur !== "object") return undefined
            cur = cur[parts[i]]
        }
        return cur
    }

    function firstOf(obj, names) {
        if (!obj || typeof obj !== "object") return undefined
        for (let i = 0; i < names.length; i++) {
            const v = getPath(obj, names[i])
            if (v !== undefined && v !== null && v !== "") return v
        }
        return undefined
    }

    function str(v, max) {
        if (v === undefined || v === null) return ""
        if (typeof v === "object") {
            const inner = firstOf(v, ["contents", "name", "title", "text", "id"])
            v = inner === undefined || typeof inner === "object" ? "" : inner
        }
        return String(v).substring(0, max)
    }

    function intOf(v) {
        const n = typeof v === "number" ? v : parseInt(String(v === undefined || v === null ? "" : v), 10)
        return isFinite(n) && n > 0 ? Math.floor(n) : 0
    }

    function ynOf(v) {
        if (v === true) return true
        if (v === false || v === undefined || v === null) return false
        const s = String(v).trim().toUpperCase()
        return s === "Y" || s === "TRUE" || s === "1"
    }

    function stripTags(s) {
        return String(s || "").replace(/<[^>]*>/g, " ").replace(/\s+/g, " ").trim()
    }

    // ---------------------------------------------------------------
    // Flow date helpers: "YYYYMMDDHHmmss" (+ "GMT+09:00", default KST) <-> UTC ISO
    // ---------------------------------------------------------------
    function gmtOffsetMin(gmt) {
        const m = /([+-])\s*(\d{1,2})(?::?(\d{2}))?/.exec(String(gmt || ""))
        if (!m) return KST_OFFSET_MIN
        const v = parseInt(m[2], 10) * 60 + parseInt(m[3] || "0", 10)
        if (v > 14 * 60) return KST_OFFSET_MIN
        return m[1] === "-" ? -v : v
    }

    function flowToISO(raw, gmt) {
        if (raw === undefined || raw === null || raw === "") return ""
        if (typeof raw === "number" && isFinite(raw)) {
            const ms = raw < 1e12 ? raw * 1000 : raw
            return new Date(ms).toISOString()
        }
        const s = String(raw).trim()
        if (/^\d{13}$/.test(s)) return new Date(parseInt(s, 10)).toISOString()
        if (/^\d{10}$/.test(s)) return new Date(parseInt(s, 10) * 1000).toISOString()
        const m = /^(\d{4})(\d{2})(\d{2})(?:(\d{2})(\d{2})(\d{2})?)?$/.exec(s)
        if (m) {
            const y = +m[1], mo = +m[2], d = +m[3], h = +(m[4] || 0), mi = +(m[5] || 0), se = +(m[6] || 0)
            if (mo < 1 || mo > 12 || d < 1 || d > 31 || h > 24 || mi > 59 || se > 59) return ""
            const ms = Date.UTC(y, mo - 1, d, h, mi, se) - gmtOffsetMin(gmt) * MINUTE_MS
            return new Date(ms).toISOString()
        }
        const t = Date.parse(s)
        return isNaN(t) ? "" : new Date(t).toISOString()
    }

    function isoToFlow(ms, offMin) {
        const d = new Date(ms + (offMin === undefined ? KST_OFFSET_MIN : offMin) * MINUTE_MS)
        const p = (n, w) => ("0000" + n).slice(-w)
        return p(d.getUTCFullYear(), 4) + p(d.getUTCMonth() + 1, 2) + p(d.getUTCDate(), 2) +
            p(d.getUTCHours(), 2) + p(d.getUTCMinutes(), 2) + p(d.getUTCSeconds(), 2)
    }

    // ---------------------------------------------------------------
    // configuration + keys
    // ---------------------------------------------------------------
    function baseUrl() {
        const raw = (env("SHW_FLOW_API_BASE") || DEFAULT_BASE).replace(/\/+$/, "")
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

    function userKeyOf(owner) {
        try {
            const rec = findOne("shw_user_keys", "owner = {:o}", { o: owner })
            return rec ? openKey(rec.getString("flow_api_key")) : ""
        } catch (_) {
            return ""
        }
    }

    function resolveKey(owner) {
        const userKey = userKeyOf(owner)
        if (userKey) return { key: userKey, source: "user" }
        const envKey = env("SHW_FLOW_API_KEY")
        return { key: envKey, source: envKey ? "env" : "" }
    }

    function contextFor(owner) {
        const base = baseUrl()
        const key = resolveKey(owner)
        if (!base || !key.key || /[\r\n]/.test(key.key)) return null
        return { owner: owner, base: base, key: key.key, source: key.source }
    }

    function requireContext(owner) {
        if (!baseUrl()) {
            throw new ApiError(503, "Flow connector is not configured on the server.", { code: "flow_not_configured" })
        }
        const ctx = contextFor(owner)
        if (!ctx) {
            throw new ApiError(412, "Flow API key is not configured.", { code: "flow_key_missing" })
        }
        return ctx
    }

    // ---------------------------------------------------------------
    // Flow HTTP + v2.3.0 envelope
    // ---------------------------------------------------------------
    function flowErr(status, code, message, retryAfterSec) {
        return { __flow: true, status: status, code: code, message: message, retryAfter: retryAfterSec || 0 }
    }

    function isTransient(err) {
        return !!(err && err.__flow && (err.status === 0 || err.status === 429 || err.status >= 500))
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

    function headerOf(res, name) {
        const h = res && res.headers
        if (!h) return ""
        const want = name.toLowerCase()
        for (const k of Object.keys(h)) {
            if (k.toLowerCase() === want) {
                const v = h[k]
                return Array.isArray(v) ? String(v[0] || "") : String(v || "")
            }
        }
        return ""
    }

    function retryAfterSec(res) {
        const raw = headerOf(res, "Retry-After").trim()
        if (!raw) return 0
        if (/^\d+$/.test(raw)) return parseInt(raw, 10)
        const t = Date.parse(raw)
        return isNaN(t) ? 0 : Math.max(0, Math.ceil((t - Date.now()) / 1000))
    }

    function flowRequest(ctx, method, path, query, body) {
        const qs = []
        if (query) {
            for (const k of Object.keys(query)) {
                const v = query[k]
                if (v === undefined || v === null || v === "") continue
                qs.push(encodeURIComponent(k) + "=" + encodeURIComponent(String(v)))
            }
        }
        const req = {
            url: ctx.base + path + (qs.length ? "?" + qs.join("&") : ""),
            method: method,
            headers: {
                "x-flow-api-key": ctx.key,
                "Content-Type": "application/json",
                Accept: "application/json",
            },
            timeout: HTTP_TIMEOUT_SEC,
        }
        if (body !== undefined) req.body = JSON.stringify(body)
        let res
        try {
            res = $http.send(req)
        } catch (_) {
            throw flowErr(0, "flow_unreachable", "Flow API request failed.", 0)
        }
        const status = res.statusCode
        const json = parseJSON(responseText(res))
        const envlp = json && typeof json === "object" && json.response && typeof json.response === "object" ? json.response : null
        if (status >= 200 && status < 300 && envlp && envlp.success === true) {
            return envlp.data === undefined ? null : envlp.data
        }
        let code = ""
        let message = ""
        if (envlp && envlp.error && typeof envlp.error === "object") {
            code = str(envlp.error.code, 100)
            message = str(envlp.error.message, 500)
        }
        if (status >= 200 && status < 300) {
            throw flowErr(502, code || (envlp ? "flow_failed" : "flow_invalid_envelope"),
                message || (envlp ? "Flow API reported failure." : "Flow API did not return a v2.3.0 response envelope."), 0)
        }
        throw flowErr(status, code || "http_" + status, message || "Flow API returned HTTP " + status + ".", retryAfterSec(res))
    }

    function toApiError(err) {
        if (!err || !err.__flow) return err
        const data = { code: "flow_upstream_error", upstreamStatus: err.status, flowCode: err.code }
        if (err.status === 429) {
            data.code = "flow_rate_limited"
            data.retryAfter = err.retryAfter
            return new ApiError(429, "Flow API rate limit: " + err.message, data)
        }
        if (err.status === 401 || err.status === 403) {
            // never 401: the desktop client would treat it as an expired PocketBase token
            data.code = "flow_auth_failed"
            return new ApiError(502, "Flow API rejected the key: " + err.message, data)
        }
        if (err.status === 404) {
            data.code = "flow_not_found"
            return new ApiError(404, "Flow resource not found: " + err.message, data)
        }
        if (err.status === 0) data.code = "flow_upstream_unreachable"
        return new ApiError(502, "Flow API error: " + err.message, data)
    }

    function listOf(data, names) {
        if (Array.isArray(data)) return data
        if (!data || typeof data !== "object") return []
        for (const n of names.concat(["list", "items", "contents", "records", "data"])) {
            const v = getPath(data, n)
            if (Array.isArray(v)) return v
        }
        return []
    }

    function nextCursorOf(data) {
        if (!data || typeof data !== "object" || Array.isArray(data)) return ""
        const v = firstOf(data, ["nextCursor", "cursor", "next", "lastCursor"])
        return v === undefined || typeof v === "object" || typeof v === "boolean" ? "" : String(v)
    }

    function hasNextOf(data) {
        if (!data || typeof data !== "object" || Array.isArray(data)) return false
        const v = firstOf(data, ["hasNext", "hasMore", "nextYn", "moreYn"])
        return v === true || ynOf(v)
    }

    // ---------------------------------------------------------------
    // locks (shw_watcher_locks, unique lock_key)
    // ---------------------------------------------------------------
    function acquireLock(key, ttlMs) {
        let ok = false
        try {
            $app.runInTransaction((txApp) => {
                const now = Date.now()
                let rec = null
                try {
                    rec = txApp.findFirstRecordByFilter("shw_watcher_locks", "lock_key = {:k}", { k: key })
                } catch (err) {
                    if (!isNoRows(err)) throw err
                    rec = null
                }
                if (rec) {
                    const until = rec.getDateTime("locked_until")
                    const ms = until && !until.isZero() ? Date.parse(until.string().replace(" ", "T")) : 0
                    if (ms > now) return
                } else {
                    rec = new Record(txApp.findCollectionByNameOrId("shw_watcher_locks"))
                    rec.set("lock_key", key)
                }
                rec.set("locked_until", new Date(now + ttlMs).toISOString())
                txApp.save(rec)
                ok = true
            })
        } catch (_) {
            ok = false // e.g. unique constraint race with a concurrent run
        }
        return ok
    }

    function releaseLock(key) {
        try {
            const rec = findOne("shw_watcher_locks", "lock_key = {:k}", { k: key })
            if (rec) {
                rec.set("locked_until", new Date(Date.now() - 1000).toISOString())
                $app.save(rec)
            }
        } catch (_) {
            logWarn("lock release failed: " + key)
        }
    }

    // ---------------------------------------------------------------
    // record helpers
    // ---------------------------------------------------------------
    const DATE_FIELDS = {
        synced_at: 1, start_utc: 1, end_utc: 1, detail_at: 1, seen_at: 1, last_message_at: 1,
        registered_utc: 1, last_ok: 1, backoff_until: 1,
    }

    function normDate(v) {
        if (!v) return ""
        const t = Date.parse(String(v))
        return isNaN(t) ? "" : new Date(t).toISOString()
    }

    function sameValue(rec, name, v) {
        if (DATE_FIELDS[name]) return isoOf(rec, name) === normDate(v)
        if (/_json$/.test(name)) return JSON.stringify(jsonOf(rec, name)) === JSON.stringify(v === undefined ? null : v)
        if (typeof v === "boolean") return rec.getBool(name) === v
        if (typeof v === "number") return rec.getInt(name) === v
        return rec.getString(name) === String(v === undefined || v === null ? "" : v)
    }

    // Upserts one owner-scoped row; writes only when something changed.
    // `touch` fields (e.g. synced_at) are written only together with a change.
    function upsertRow(collection, keyField, keyValue, owner, fields, touch, existing) {
        let rec = existing === undefined
            ? findOne(collection, "owner = {:o} && " + keyField + " = {:k}", { o: owner, k: keyValue })
            : existing
        const created = !rec
        if (created) {
            rec = new Record($app.findCollectionByNameOrId(collection))
            rec.set("owner", owner)
            rec.set(keyField, keyValue)
        }
        let changed = created
        for (const k of Object.keys(fields)) {
            if (created || !sameValue(rec, k, fields[k])) {
                rec.set(k, fields[k] === undefined ? null : fields[k])
                changed = true
            }
        }
        if (changed) {
            for (const k of Object.keys(touch || {})) rec.set(k, touch[k])
            $app.save(rec)
        }
        return { record: rec, created: created, changed: changed }
    }

    function forEachRow(collection, filter, sort, params, fn) {
        const PAGE = 500
        let offset = 0
        for (let guard = 0; guard < 200; guard++) {
            const rows = $app.findRecordsByFilter(collection, filter, sort, PAGE, offset, params)
            for (const r of rows) fn(r)
            if (rows.length < PAGE) return
            offset += PAGE
        }
    }

    function deleteStale(collection, keyField, owner, seen, extraFilter, extraParams) {
        const doomed = []
        const params = Object.assign({ o: owner }, extraParams || {})
        forEachRow(collection, "owner = {:o}" + (extraFilter ? " && " + extraFilter : ""), "id", params, (r) => {
            if (!seen[r.getString(keyField)]) doomed.push(r)
        })
        for (const r of doomed) {
            try {
                $app.delete(r)
            } catch (_) {
                // concurrently removed
            }
        }
        return doomed.length
    }

    function logActivity(owner, action, title, detail, status) {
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
            logWarn("activity log write failed: " + action)
        }
    }

    // ---------------------------------------------------------------
    // sync state + backoff (shw_flow_sync_state)
    // ---------------------------------------------------------------
    function stateOf(owner, job) {
        return findOne("shw_flow_sync_state", "owner = {:o} && job = {:j}", { o: owner, j: job })
    }

    function stateCursor(rec) {
        if (!rec) return {}
        const v = parseJSON(rec.getString("cursor"))
        return v && typeof v === "object" && !Array.isArray(v) ? v : {}
    }

    function backoffRemaining(owner, job) {
        const rec = stateOf(owner, job)
        if (!rec) return 0
        const until = msOf(rec, "backoff_until")
        return until > Date.now() ? until - Date.now() : 0
    }

    function writeState(owner, job, patch) {
        try {
            let rec = stateOf(owner, job)
            if (!rec) {
                rec = new Record($app.findCollectionByNameOrId("shw_flow_sync_state"))
                rec.set("owner", owner)
                rec.set("job", job)
            }
            for (const k of Object.keys(patch)) rec.set(k, patch[k])
            $app.save(rec)
        } catch (err) {
            logWarn("sync state write failed (" + job + "): " + errText(err))
        }
    }

    function markOk(owner, job, extra) {
        const cur = Object.assign({ fails: 0 }, extra || {})
        writeState(owner, job, { last_ok: new Date().toISOString(), last_error: "", backoff_until: "", cursor: JSON.stringify(cur) })
    }

    function markFail(owner, job, err) {
        const rec = stateOf(owner, job)
        const cur = stateCursor(rec)
        const fails = (parseInt(cur.fails, 10) || 0) + 1
        let backoff = 0
        if (isTransient(err)) {
            backoff = err.retryAfter > 0
                ? Math.min(Math.max(err.retryAfter * 1000, MINUTE_MS), BACKOFF_MAX_MS)
                : Math.min(BACKOFF_BASE_MS * Math.pow(2, Math.min(fails - 1, 10)), BACKOFF_MAX_MS)
        } else if (err && err.__flow && (err.status === 401 || err.status === 403)) {
            backoff = BACKOFF_AUTH_MS
        }
        const msg = (err && err.__flow ? "[" + err.status + (err.code ? " " + err.code : "") + "] " : "") + errText(err)
        writeState(owner, job, {
            last_error: msg.substring(0, 2000),
            backoff_until: backoff ? new Date(Date.now() + backoff).toISOString() : "",
            cursor: JSON.stringify(Object.assign(cur, { fails: fails })),
        })
        return backoff
    }

    // ---------------------------------------------------------------
    // normalizers (never keep url / attachUrl / any *Url field)
    // ---------------------------------------------------------------
    function sanitizeAttachments(v) {
        if (!Array.isArray(v)) return []
        const out = []
        for (const a of v.slice(0, 50)) {
            if (!a || typeof a !== "object") continue
            out.push({
                id: str(firstOf(a, ["fileId", "attachId", "fileSrno", "id"]), 128),
                name: str(firstOf(a, ["fileName", "orgFileName", "fileNm", "name"]), 255),
                size: intOf(firstOf(a, ["fileSize", "size"])),
                type: str(firstOf(a, ["contentType", "mimeType", "fileType", "extension"]), 100),
            })
        }
        return out
    }

    function sanitizeAttendees(v) {
        if (!Array.isArray(v)) return []
        const out = []
        for (const a of v.slice(0, 300)) {
            if (!a || typeof a !== "object") {
                if (typeof a === "string") out.push({ id: "", name: a.substring(0, 200), status: "" })
                continue
            }
            out.push({
                id: str(firstOf(a, ["userId", "memberId", "id"]), 128),
                name: str(firstOf(a, ["userName", "memberName", "name"]), 200),
                status: str(firstOf(a, ["attendStatus", "responseStatus", "status", "attendYn"]), 32),
            })
        }
        return out
    }

    function stripUrls(obj) {
        // for hashing only: drop volatile signed URLs so they never cause churn
        if (Array.isArray(obj)) return obj.map(stripUrls)
        if (!obj || typeof obj !== "object") return obj
        const out = {}
        for (const k of Object.keys(obj).sort()) {
            if (URLISH_RE.test(k)) continue
            out[k] = stripUrls(obj[k])
        }
        return out
    }

    function normRoom(it) {
        const lastMsg = firstOf(it, ["lastMessage", "lastMessageContents", "lastContents", "lastMsg"])
        return {
            roomId: str(firstOf(it, ["roomId", "chatRoomId", "roomSrno", "id"]), 128),
            title: str(firstOf(it, ["roomName", "title", "chatRoomName", "name"]), 500),
            roomType: str(firstOf(it, ["roomType", "chatRoomType", "chatType", "type"]), 64),
            projectId: str(firstOf(it, ["projectId", "colaboSrno"]), 128),
            participantCount: intOf(firstOf(it, ["participantCount", "memberCount", "participantsCount", "userCount"])),
            unreadCount: intOf(firstOf(it, ["unreadCount", "unReadCount", "notReadCount"])),
            lastMessage: stripTags(str(lastMsg, 4000)).substring(0, 2000),
            lastMessageAt: flowToISO(firstOf(it, ["lastMessageDateTime", "lastMessageAt", "lastRegisteredDateTime", "lastMessage.registeredDateTime"]), firstOf(it, ["gmtTime"])),
        }
    }

    function normMessage(it) {
        const raw = firstOf(it, ["registeredDateTime", "registerDateTime", "registeredAt", "createdDateTime", "sendDateTime"])
        return {
            messageId: str(firstOf(it, ["messageId", "msgId", "messageSrno", "id"]), 128),
            registerId: str(firstOf(it, ["registerId", "userId", "senderId", "register.userId"]), 128),
            registerName: str(firstOf(it, ["registerName", "userName", "senderName", "register.userName"]), 200),
            contents: str(firstOf(it, ["contents", "content", "message", "text"]), 20000),
            registeredRaw: raw === undefined ? "" : str(raw, 32),
            registeredAt: flowToISO(raw, firstOf(it, ["gmtTime"])),
            attachments: sanitizeAttachments(firstOf(it, ["attachments", "files", "attachFiles", "fileList"])),
        }
    }

    function normCalendar(it) {
        return {
            calendarSrno: str(firstOf(it, ["calendarSrno", "calendarId", "id"]), 64),
            calendarName: str(firstOf(it, ["calendarName", "name", "title"]), 500),
            calendarType: str(firstOf(it, ["calendarType", "type"]), 64),
            calendarRole: str(firstOf(it, ["calendarRole", "role", "authority"]), 64),
            groupKind: str(firstOf(it, ["groupKind", "group", "kind"]), 64),
            color: str(firstOf(it, ["color", "calendarColor"]), 32),
            colaboSrno: str(firstOf(it, ["colaboSrno", "projectId"]), 64),
        }
    }

    function normEvent(it) {
        const gmt = firstOf(it, ["gmtTime", "timezone", "timeZone"])
        const startRaw = firstOf(it, ["eventStartDateTime", "startDateTime", "eventStartTimestamp", "startDttm", "start"])
        const endRaw = firstOf(it, ["eventFinishDateTime", "endDateTime", "finishDateTime", "eventFinishTimestamp", "endDttm", "end"])
        const ev = {
            eventSrno: str(firstOf(it, ["eventSrno", "eventId", "id"]), 64),
            calendarSrno: str(firstOf(it, ["calendarSrno", "calendarId"]), 64),
            repeatSrno: str(firstOf(it, ["repeatSrno", "repeatId"]), 64),
            repeatInstanceId: str(firstOf(it, ["repeatInstanceId", "instanceId", "repeatInstanceSrno"]), 128),
            eventName: str(firstOf(it, ["eventName", "title", "name"]), 1000),
            startRaw: startRaw === undefined ? "" : str(startRaw, 32),
            endRaw: endRaw === undefined ? "" : str(endRaw, 32),
            allDay: ynOf(firstOf(it, ["allDayYn", "allDay"])),
            timezone: str(gmt, 64) || GMT_KST,
            colaboSrno: str(firstOf(it, ["colaboSrno", "projectId"]), 64),
            eventColor: str(firstOf(it, ["eventColor", "color"]), 32),
        }
        ev.start = flowToISO(startRaw, gmt)
        ev.end = flowToISO(endRaw, gmt) || ev.start
        ev.ekey = (ev.eventSrno + "_" + (ev.startRaw || ev.start)).substring(0, 200)
        ev.hash = $security.sha256(JSON.stringify(stripUrls(it)))
        return ev
    }

    function normProject(it) {
        return {
            projectId: str(firstOf(it, ["projectId", "colaboSrno", "projectSrno", "id"]), 128),
            title: str(firstOf(it, ["projectName", "title", "colaboTitle", "name"]), 500),
            projectUrl: str(firstOf(it, ["projectUrl", "webUrl", "url", "link"]), 2048),
        }
    }

    // ---------------------------------------------------------------
    // sync jobs (one owner)
    // ---------------------------------------------------------------
    function syncProjects(ctx) {
        const now = new Date().toISOString()
        const seen = {}
        let cursor = "0"
        let complete = false
        let count = 0
        for (let page = 0; page < PROJECT_MAX_PAGES; page++) {
            const data = flowRequest(ctx, "GET", "/user/projects", { cursor: cursor })
            const list = listOf(data, ["projects", "colabos", "projectList"])
            for (const it of list) {
                const p = normProject(it)
                if (!p.projectId || seen[p.projectId]) continue
                seen[p.projectId] = true
                upsertRow("shw_flow_projects", "project_id", p.projectId, ctx.owner,
                    { title: p.title, project_url: p.projectUrl }, { synced_at: now })
                count++
            }
            const next = nextCursorOf(data)
            if (!list.length || !hasNextOf(data) || !next || next === cursor) {
                complete = true
                break
            }
            cursor = next
        }
        const removed = complete ? deleteStale("shw_flow_projects", "project_id", ctx.owner, seen) : 0
        return { projects: count, removed: removed }
    }

    function syncCalendarList(ctx) {
        const now = new Date().toISOString()
        const data = flowRequest(ctx, "GET", "/user/calendars", null)
        const list = listOf(data, ["calendars", "calendarList"])
        const seen = {}
        let count = 0
        for (const it of list) {
            const c = normCalendar(it)
            if (!c.calendarSrno || seen[c.calendarSrno]) continue
            seen[c.calendarSrno] = true
            upsertRow("shw_flow_calendars", "calendar_srno", c.calendarSrno, ctx.owner, {
                calendar_name: c.calendarName,
                calendar_type: c.calendarType,
                calendar_role: c.calendarRole,
                group_kind: c.groupKind,
                color: c.color,
                colabo_srno: c.colaboSrno,
            }, { synced_at: now })
            count++
        }
        deleteStale("shw_flow_calendars", "calendar_srno", ctx.owner, seen)
        return count
    }

    function fetchEventDetail(ctx, eventSrno) {
        try {
            const data = flowRequest(ctx, "GET", "/user/calendars/events/" + encodeURIComponent(eventSrno), null)
            if (!data || typeof data !== "object") return {}
            const d = data.event && typeof data.event === "object" ? data.event : data.eventInfo && typeof data.eventInfo === "object" ? data.eventInfo : data
            const loc = firstOf(d, ["location", "place", "eventPlace"])
            return {
                body: stripTags(str(firstOf(d, ["eventBody", "contents", "body", "description"]), 40000)).substring(0, 20000),
                location: typeof loc === "object" ? str(firstOf(loc, ["name", "address", "placeName"]), 1000) : str(loc, 1000),
                attendees: sanitizeAttendees(firstOf(d, ["attendees", "attendeeList", "participants", "members"])),
                timezone: str(firstOf(d, ["gmtTime", "timezone", "timeZone"]), 64),
            }
        } catch (err) {
            if (isTransient(err) || (err && err.__flow && (err.status === 401 || err.status === 403))) throw err
            return null // e.g. 404 for a just-deleted event: keep the list data
        }
    }

    function syncCalendarEvents(ctx, deadline) {
        const runStart = Date.now()
        const nowIso = new Date(runStart).toISOString()
        const winStart = runStart - CAL_PAST_DAYS * DAY_MS
        const winEnd = runStart + CAL_FUTURE_DAYS * DAY_MS
        const seen = {}
        const events = []
        let complete = false
        let cursor = ""
        for (let page = 1; page <= CAL_MAX_PAGES; page++) {
            const q = { startDateTime: isoToFlow(winStart), endDateTime: isoToFlow(winEnd), pageSize: CAL_PAGE_SIZE }
            if (cursor) q.cursor = cursor
            else if (page > 1) q.pageNo = page
            const data = flowRequest(ctx, "GET", "/user/calendars/events", q)
            const list = listOf(data, ["events", "eventList", "calendarEvents"])
            let added = 0
            for (const it of list) {
                if (!it || typeof it !== "object") continue
                const ev = normEvent(it)
                if (!ev.eventSrno || !ev.start || seen[ev.ekey]) continue
                seen[ev.ekey] = true
                events.push(ev)
                added++
            }
            const next = nextCursorOf(data)
            // an empty page or a page with nothing new (upstream ignored the page
            // parameter) ends the sweep even if hasNext is still true
            if (!list.length || !added || !hasNextOf(data)) {
                complete = true
                break
            }
            if (next) {
                if (next === cursor) {
                    complete = true
                    break
                }
                cursor = next
            }
        }

        const details = {}
        let detailCalls = 0
        let written = 0
        for (const ev of events) {
            const rec = findOne("shw_flow_calendar", "owner = {:o} && ekey = {:k}", { o: ctx.owner, k: ev.ekey })
            const fresh = rec && rec.getString("list_hash") === ev.hash && !!isoOf(rec, "detail_at")
            if (fresh) continue
            let detail = details[ev.eventSrno]
            if (detail === undefined && detailCalls < CAL_MAX_DETAILS && Date.now() < deadline) {
                detailCalls++
                detail = fetchEventDetail(ctx, ev.eventSrno)
                details[ev.eventSrno] = detail
            }
            const fields = {
                event_srno: ev.eventSrno,
                calendar_srno: ev.calendarSrno,
                repeat_srno: ev.repeatSrno,
                repeat_instance_id: ev.repeatInstanceId,
                event_name: ev.eventName,
                start_utc: ev.start,
                end_utc: ev.end,
                start_raw: ev.startRaw,
                end_raw: ev.endRaw,
                all_day: ev.allDay,
                timezone: ev.timezone,
                colabo_srno: ev.colaboSrno,
                event_color: ev.eventColor,
                // empty hash => detail still missing, retried on the next sweep
                list_hash: detail ? ev.hash : "",
            }
            if (detail) {
                fields.event_body = detail.body
                fields.location = detail.location
                fields.attendees_json = detail.attendees
                if (detail.timezone) fields.timezone = detail.timezone
                fields.detail_at = nowIso
            }
            const r = upsertRow("shw_flow_calendar", "ekey", ev.ekey, ctx.owner, fields, { seen_at: nowIso }, rec)
            if (r.changed) written++
        }

        // remove events that disappeared inside the swept window
        let removed = 0
        if (complete) {
            removed = deleteStale("shw_flow_calendar", "ekey", ctx.owner, seen,
                "start_utc >= {:ws} && start_utc < {:we}", { ws: pbDate(winStart), we: pbDate(winEnd) })
        }
        return { events: events.length, written: written, details: detailCalls, removed: removed, complete: complete }
    }

    function syncCalendar(ctx, deadline) {
        const calendars = syncCalendarList(ctx)
        const ev = syncCalendarEvents(ctx, deadline)
        return { calendars: calendars, events: ev.events, written: ev.written, details: ev.details, removed: ev.removed }
    }

    function insertMessage(owner, roomId, m) {
        const rec = new Record($app.findCollectionByNameOrId("shw_flow_chats"))
        rec.set("owner", owner)
        rec.set("message_id", m.messageId)
        rec.set("room_id", roomId)
        rec.set("register_id", m.registerId)
        rec.set("register_name", m.registerName)
        rec.set("contents", m.contents)
        rec.set("registered_utc", m.registeredAt || new Date().toISOString())
        rec.set("registered_raw", m.registeredRaw)
        rec.set("attachments_json", m.attachments)
        $app.save(rec)
    }

    // Newest-first pages; stops at the first already-cached messageId, after
    // CHAT_MSG_MAX_PAGES pages, or on an empty page (even if hasNext is true).
    function syncRoomMessages(ctx, roomId, maxPages) {
        let cursor = ""
        let inserted = 0
        for (let page = 0; page < maxPages; page++) {
            const q = { size: CHAT_MSG_PAGE }
            if (cursor) q.cursor = cursor
            const data = flowRequest(ctx, "GET", "/user/chats/" + encodeURIComponent(roomId) + "/messages", q)
            const list = listOf(data, ["messages", "messageList", "chats"])
            if (!list.length) break
            let hitKnown = false
            for (const it of list) {
                if (!it || typeof it !== "object") continue
                const m = normMessage(it)
                if (!m.messageId) continue
                if (findOne("shw_flow_chats", "owner = {:o} && message_id = {:m}", { o: ctx.owner, m: m.messageId })) {
                    hitKnown = true
                    continue
                }
                try {
                    insertMessage(ctx.owner, roomId, m)
                    inserted++
                } catch (err) {
                    logWarn("chat message insert failed: " + errText(err))
                }
            }
            const next = nextCursorOf(data)
            if (hitKnown || !hasNextOf(data) || !next || next === cursor) break
            cursor = next
        }
        return inserted
    }

    function syncChats(ctx, opts) {
        const now = new Date().toISOString()
        const rooms = []
        const seen = {}
        let cursor = "0"
        for (let page = 0; page < CHAT_ROOM_MAX_PAGES; page++) {
            const data = flowRequest(ctx, "GET", "/user/chats", { cursor: cursor, size: CHAT_ROOM_PAGE })
            const list = listOf(data, ["chats", "chatRooms", "rooms", "roomList"])
            for (const it of list) {
                if (!it || typeof it !== "object") continue
                const r = normRoom(it)
                if (!r.roomId || seen[r.roomId]) continue
                seen[r.roomId] = true
                rooms.push(r)
            }
            const next = nextCursorOf(data)
            if (!list.length || !hasNextOf(data) || !next || next === cursor) break
            cursor = next
        }

        // which rooms changed since the last message sync?
        const changed = []
        const existing = {}
        for (const r of rooms) {
            const rec = findOne("shw_flow_chat_rooms", "owner = {:o} && room_id = {:r}", { o: ctx.owner, r: r.roomId })
            existing[r.roomId] = rec
            const prev = rec ? isoOf(rec, "last_message_at") : ""
            if (r.lastMessageAt && r.lastMessageAt !== prev) changed.push(r)
        }
        changed.sort((a, b) => (a.lastMessageAt < b.lastMessageAt ? 1 : a.lastMessageAt > b.lastMessageAt ? -1 : 0))
        const fetchNow = {}
        for (let i = 0; i < changed.length && i < opts.maxRooms; i++) fetchNow[changed[i].roomId] = true

        let messages = 0
        let roomsFetched = 0
        for (const r of rooms) {
            const rec = existing[r.roomId]
            let lastAt = rec ? isoOf(rec, "last_message_at") : ""
            if (fetchNow[r.roomId] && Date.now() < opts.deadline) {
                messages += syncRoomMessages(ctx, r.roomId, CHAT_MSG_MAX_PAGES)
                roomsFetched++
                // advance the watermark only after the messages are cached
                lastAt = r.lastMessageAt
            }
            upsertRow("shw_flow_chat_rooms", "room_id", r.roomId, ctx.owner, {
                title: r.title,
                room_type: r.roomType,
                project_id: r.projectId,
                participant_count: r.participantCount,
                unread_count: r.unreadCount,
                last_message: r.lastMessage,
                last_message_at: lastAt,
            }, { synced_at: now }, rec)
        }
        return { chatRooms: rooms.length, roomsFetched: roomsFetched, pending: Math.max(0, changed.length - roomsFetched), messages: messages }
    }

    // Runs one job for one owner. Never throws for Flow/DB errors: returns
    // { ok, job, counts?, error?, skipped? }.
    function runOwnerJob(owner, job, opts) {
        const ctx = contextFor(owner)
        if (!ctx) return { ok: false, job: job, skipped: "not_configured" }
        const wait = backoffRemaining(owner, job)
        if (wait > 0) {
            return { ok: false, job: job, skipped: "backoff", error: { job: job, status: 429, code: "flow_backoff", message: "Backing off after upstream errors (" + Math.ceil(wait / 1000) + "s left)." } }
        }
        const lockKey = "flow:" + job + ":" + owner
        if (!acquireLock(lockKey, JOBS[job].lockTtl)) return { ok: false, job: job, skipped: "busy" }
        try {
            const deadline = opts.deadline || Date.now() + JOBS[job].budget
            let counts
            if (job === "projects") counts = syncProjects(ctx)
            else if (job === "calendar") counts = syncCalendar(ctx, deadline)
            else counts = syncChats(ctx, { deadline: deadline, maxRooms: opts.maxRooms || CHAT_ROOMS_PER_RUN })
            markOk(owner, job)
            return { ok: true, job: job, counts: counts }
        } catch (err) {
            const backoff = markFail(owner, job, err)
            logWarn(job + " sync failed for " + owner + ": " + errText(err) + (backoff ? " (backoff " + Math.round(backoff / 1000) + "s)" : ""))
            return {
                ok: false,
                job: job,
                error: { job: job, status: err && err.__flow ? err.status : 500, code: err && err.__flow ? err.code : "internal", message: errText(err).substring(0, 500) },
                raw: err,
            }
        } finally {
            releaseLock(lockKey)
        }
    }

    // ---------------------------------------------------------------
    // cron
    // ---------------------------------------------------------------
    function enrolledOwners() {
        const owners = {}
        const list = []
        const add = (o) => {
            if (o && !owners[o] && list.length < MAX_OWNERS_PER_TICK) {
                owners[o] = true
                list.push(o)
            }
        }
        try {
            const keys = $app.findRecordsByFilter("shw_user_keys", "flow_api_key != ''", "id", MAX_OWNERS_PER_TICK, 0)
            for (const r of keys) {
                if (openKey(r.getString("flow_api_key"))) add(r.getString("owner"))
            }
        } catch (err) {
            logWarn("owner scan failed: " + errText(err))
        }
        if (env("SHW_FLOW_API_KEY")) {
            try {
                const states = $app.findRecordsByFilter("shw_flow_sync_state", "id != ''", "id", MAX_OWNERS_PER_TICK * 3, 0)
                for (const r of states) add(r.getString("owner"))
            } catch (_) {
                // ignore
            }
        }
        return list
    }

    function pruneAll() {
        const stats = { events: 0, messages: 0 }
        const cut = pbDate(Date.now() - PRUNE_EVENT_DAYS * DAY_MS)
        for (let b = 0; b < PRUNE_MAX_BATCHES; b++) {
            const rows = $app.findRecordsByFilter("shw_flow_calendar", "end_utc != '' && end_utc < {:cut}", "end_utc", PRUNE_BATCH, 0, { cut: cut })
            for (const r of rows) {
                $app.delete(r)
                stats.events++
            }
            if (rows.length < PRUNE_BATCH) break
        }
        const rooms = []
        forEachRow("shw_flow_chat_rooms", "id != ''", "id", {}, (r) => rooms.push([r.getString("owner"), r.getString("room_id")]))
        for (const pair of rooms) {
            for (let b = 0; b < PRUNE_MAX_BATCHES; b++) {
                const rows = $app.findRecordsByFilter("shw_flow_chats", "owner = {:o} && room_id = {:r}",
                    "-registered_utc,-id", PRUNE_BATCH, PRUNE_CHAT_KEEP, { o: pair[0], r: pair[1] })
                for (const r of rows) {
                    $app.delete(r)
                    stats.messages++
                }
                if (rows.length < PRUNE_BATCH) break
            }
        }
        return stats
    }

    function runCron(job) {
        if (!JOBS[job]) return null
        const lockKey = "flow_cron:" + job
        if (!acquireLock(lockKey, JOBS[job].lockTtl)) {
            logInfo(job + " cron skipped: previous run still active")
            return null
        }
        const started = Date.now()
        const summary = { job: job, owners: 0, ok: 0, failed: 0, skipped: 0 }
        try {
            if (job === "prune") {
                summary.pruned = pruneAll()
                logInfo("prune done: events=" + summary.pruned.events + " messages=" + summary.pruned.messages)
                return summary
            }
            if (!baseUrl()) return summary
            const deadline = started + JOBS[job].budget
            for (const owner of enrolledOwners()) {
                if (Date.now() >= deadline) break
                summary.owners++
                const res = runOwnerJob(owner, job, { deadline: deadline })
                if (res.ok) summary.ok++
                else if (res.skipped) summary.skipped++
                else summary.failed++
            }
            if (summary.owners) {
                logInfo(job + " sync: owners=" + summary.owners + " ok=" + summary.ok + " failed=" + summary.failed +
                    " skipped=" + summary.skipped + " ms=" + (Date.now() - started))
            }
            return summary
        } catch (err) {
            logWarn(job + " cron failed: " + errText(err))
            return summary
        } finally {
            releaseLock(lockKey)
        }
    }

    if (isCron) {
        return runCron(cronJob)
    }

    // ---------------------------------------------------------------
    // HTTP routes
    // ---------------------------------------------------------------
    const authRecord = e.auth
    if (!authRecord || !authRecord.id || authRecord.collection().name !== "users") {
        throw new UnauthorizedError("The request requires a valid users auth token.")
    }
    const owner = authRecord.id

    function queryParam(name) {
        const v = e.request.url.query().get(name)
        return typeof v === "string" ? v.trim() : ""
    }

    function wantsRefresh() {
        const v = queryParam("refresh").toLowerCase()
        return v === "1" || v === "true" || v === "yes"
    }

    function readJSONBody(maxBytes) {
        let raw = ""
        try {
            raw = toString(e.request.body, maxBytes + 1)
        } catch (_) {
            throw new BadRequestError("Failed to read the request body.")
        }
        if (utf8Len(raw) > maxBytes) throw new ApiError(413, "Request body is too large.")
        if (!raw.trim()) return {}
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

    function parseISOParam(name, fallbackMs) {
        const v = queryParam(name)
        if (!v) return fallbackMs
        const t = Date.parse(v)
        if (isNaN(t)) throw new BadRequestError("Invalid " + name + ".")
        return t
    }

    // Live refresh for a GET: explicit ?refresh=1, or an empty cache that was
    // never synced. Backoff / busy => silently serve the cache.
    function maybeRefresh(job, cacheEmpty, opts) {
        const explicit = wantsRefresh()
        if (!explicit) {
            if (!cacheEmpty) return
            const st = stateOf(owner, job)
            if (st && isoOf(st, "last_ok")) return
            if (!contextFor(owner)) return
        }
        requireContext(owner)
        const res = runOwnerJob(owner, job, Object.assign({ deadline: Date.now() + 60 * 1000 }, opts || {}))
        if (!res.ok && !res.skipped && res.raw) throw toApiError(res.raw.__flow ? res.raw : flowErr(500, "internal", errText(res.raw), 0))
    }

    function stateIso(job) {
        const st = stateOf(owner, job)
        return st ? isoOf(st, "last_ok") : ""
    }

    function projectDTO(r) {
        return {
            projectId: r.getString("project_id"),
            title: r.getString("title"),
            projectUrl: r.getString("project_url"),
            syncedAt: isoOf(r, "synced_at"),
        }
    }

    function calendarDTO(r) {
        return {
            calendarSrno: r.getString("calendar_srno"),
            calendarName: r.getString("calendar_name"),
            calendarType: r.getString("calendar_type"),
            calendarRole: r.getString("calendar_role"),
            groupKind: r.getString("group_kind"),
            color: r.getString("color"),
            colaboSrno: r.getString("colabo_srno"),
            syncedAt: isoOf(r, "synced_at"),
        }
    }

    function eventDTO(r) {
        const att = jsonOf(r, "attendees_json")
        return {
            ekey: r.getString("ekey"),
            eventSrno: r.getString("event_srno"),
            calendarSrno: r.getString("calendar_srno"),
            repeatSrno: r.getString("repeat_srno"),
            repeatInstanceId: r.getString("repeat_instance_id"),
            eventName: r.getString("event_name"),
            eventBody: r.getString("event_body"),
            start: isoOf(r, "start_utc"),
            end: isoOf(r, "end_utc"),
            startRaw: r.getString("start_raw"),
            endRaw: r.getString("end_raw"),
            allDay: r.getBool("all_day"),
            timezone: r.getString("timezone"),
            location: r.getString("location"),
            attendees: Array.isArray(att) ? att : [],
            colaboSrno: r.getString("colabo_srno"),
            eventColor: r.getString("event_color"),
            detailAt: isoOf(r, "detail_at"),
        }
    }

    function roomDTO(r) {
        return {
            roomId: r.getString("room_id"),
            title: r.getString("title"),
            roomType: r.getString("room_type"),
            projectId: r.getString("project_id"),
            participantCount: r.getInt("participant_count"),
            unreadCount: r.getInt("unread_count"),
            lastMessage: r.getString("last_message"),
            lastMessageAt: isoOf(r, "last_message_at"),
            syncedAt: isoOf(r, "synced_at"),
        }
    }

    function messageDTO(r) {
        const att = jsonOf(r, "attachments_json")
        return {
            messageId: r.getString("message_id"),
            roomId: r.getString("room_id"),
            registerId: r.getString("register_id"),
            registerName: r.getString("register_name"),
            contents: r.getString("contents"),
            registeredAt: isoOf(r, "registered_utc"),
            registeredRaw: r.getString("registered_raw"),
            attachments: Array.isArray(att) ? att : [],
        }
    }

    function listProjects() {
        return $app.findRecordsByFilter("shw_flow_projects", "owner = {:o}", "title,project_id", 2000, 0, { o: owner }).map(projectDTO)
    }

    function listEvents(startMs, endMs, limit) {
        return $app.findRecordsByFilter("shw_flow_calendar", "owner = {:o} && start_utc <= {:e} && end_utc >= {:s}",
            "start_utc,ekey", limit, 0, { o: owner, s: pbDate(startMs), e: pbDate(endMs) }).map(eventDTO)
    }

    function roomIdParam() {
        let id = ""
        try {
            id = String(e.request.pathValue("roomId") || "")
        } catch (_) {
            id = ""
        }
        if (!id) {
            const m = /\/api\/shw\/flow\/chats\/([^\/]+)\/messages\/?$/.exec(e.request.url.path)
            id = m ? decodeURIComponent(m[1]) : ""
        }
        if (!REF_RE.test(id)) throw new BadRequestError("Invalid roomId.")
        return id
    }

    function handleStatus() {
        const base = baseUrl()
        const userKey = userKeyOf(owner)
        const fallback = !!env("SHW_FLOW_API_KEY")
        const configured = !!base && (!!userKey || fallback)
        return e.json(200, {
            configured: configured,
            hasUserKey: !!userKey,
            hasServerFallback: fallback,
            baseUrl: sanitizedHost(base),
            lastCalendarSync: stateIso("calendar"),
            lastChatSync: stateIso("chat"),
            lastProjectsSync: stateIso("projects"),
            // legacy fields (pre-v0.3.2 clients)
            hasKey: !!userKey || fallback,
            keySource: userKey ? "user" : fallback ? "env" : "",
            itemsPathConfigured: configured,
            publishPathConfigured: configured,
        })
    }

    function handleSync() {
        requireContext(owner)
        const out = { ok: true, projects: 0, calendars: 0, events: 0, chatRooms: 0, messages: 0, errors: [] }
        const deadline = Date.now() + 80 * 1000
        const jobs = ["projects", "calendar", "chat"]
        for (const job of jobs) {
            const res = runOwnerJob(owner, job, { deadline: deadline, maxRooms: CHAT_ROOMS_ON_DEMAND })
            if (res.ok) {
                const c = res.counts || {}
                if (job === "projects") out.projects = c.projects || 0
                if (job === "calendar") {
                    out.calendars = c.calendars || 0
                    out.events = c.events || 0
                }
                if (job === "chat") {
                    out.chatRooms = c.chatRooms || 0
                    out.messages = c.messages || 0
                }
            } else {
                out.ok = false
                out.errors.push(res.error || { job: job, status: 409, code: "flow_sync_" + (res.skipped || "failed"), message: "Sync skipped: " + (res.skipped || "failed") + "." })
            }
        }
        return e.json(200, out)
    }

    function handleProjects() {
        const cached = $app.findRecordsByFilter("shw_flow_projects", "owner = {:o}", "id", 1, 0, { o: owner })
        maybeRefresh("projects", !cached.length)
        return e.json(200, { items: listProjects() })
    }

    function handleCalendars() {
        const cached = $app.findRecordsByFilter("shw_flow_calendars", "owner = {:o}", "id", 1, 0, { o: owner })
        maybeRefresh("calendar", !cached.length)
        const rows = $app.findRecordsByFilter("shw_flow_calendars", "owner = {:o}", "calendar_name,calendar_srno", 1000, 0, { o: owner })
        return e.json(200, { items: rows.map(calendarDTO) })
    }

    function handleCalendar() {
        const now = Date.now()
        const startMs = parseISOParam("start", now - CAL_PAST_DAYS * DAY_MS)
        const endMs = parseISOParam("end", now + CAL_FUTURE_DAYS * DAY_MS)
        if (endMs < startMs) throw new BadRequestError("end must not be before start.")
        if (endMs - startMs > 400 * DAY_MS) throw new BadRequestError("The requested range is too large (max 400 days).")
        const cached = $app.findRecordsByFilter("shw_flow_calendar", "owner = {:o}", "id", 1, 0, { o: owner })
        maybeRefresh("calendar", !cached.length)
        return e.json(200, { items: listEvents(startMs, endMs, 3000) })
    }

    function handleCreateEvent() {
        const body = readJSONBody(128 * 1024)
        const calendarSrno = typeof body.calendarSrno === "string" ? body.calendarSrno.trim() : typeof body.calendarSrno === "number" ? String(body.calendarSrno) : ""
        const eventName = typeof body.eventName === "string" ? body.eventName.trim() : ""
        const eventBody = typeof body.eventBody === "string" ? body.eventBody : ""
        const location = typeof body.location === "string" ? body.location.trim() : ""
        const allDay = body.allDay === true
        const idem = typeof body.idempotencyKey === "string" ? body.idempotencyKey.trim() : ""
        if (!REF_RE.test(calendarSrno) || calendarSrno.length > 64) throw new BadRequestError("Invalid calendarSrno.")
        if (!eventName || eventName.length > 500) throw new BadRequestError("Invalid eventName.")
        if (eventBody.length > 20000) throw new BadRequestError("Field 'eventBody' is too long.")
        if (location.length > 1000) throw new BadRequestError("Field 'location' is too long.")
        if (idem && !IDEM_RE.test(idem)) throw new BadRequestError("Invalid idempotencyKey.")
        let startMs = typeof body.start === "string" ? Date.parse(body.start) : NaN
        let endMs = typeof body.end === "string" && body.end ? Date.parse(body.end) : startMs + (allDay ? 0 : 60 * MINUTE_MS)
        if (isNaN(startMs)) throw new BadRequestError("Invalid start.")
        if (isNaN(endMs) || endMs < startMs) throw new BadRequestError("Invalid end.")
        if (endMs - startMs > 366 * DAY_MS) throw new BadRequestError("The event is too long.")
        if (body.repeatEvents !== undefined && body.repeatEvents !== null && typeof body.repeatEvents !== "object") {
            throw new BadRequestError("Invalid repeatEvents.")
        }

        if (idem) {
            const prior = findOne("shw_activity_logs",
                "owner = {:o} && category = 'flow' && action = 'calendar_create' && status = 'ok' && detail_json.idempotencyKey = {:k}",
                { o: owner, k: idem })
            if (prior) {
                const d = jsonOf(prior, "detail_json") || {}
                return e.json(200, { ok: true, eventSrno: d.eventSrno || "", repeatSrno: d.repeatSrno || "", ekey: d.ekey || "", duplicate: true })
            }
        }

        const ctx = requireContext(owner)
        let startRaw = isoToFlow(startMs)
        let endRaw = isoToFlow(endMs)
        if (allDay) {
            startRaw = startRaw.substring(0, 8) + "000000"
            endRaw = endRaw.substring(0, 8) + "235959"
        }
        const payload = {
            calendarSrno: calendarSrno,
            eventName: eventName,
            eventBody: eventBody,
            allDayYn: allDay ? "Y" : "N",
            gmtTime: GMT_KST,
            publicYn: body.public === false ? "N" : "Y",
            publicNameYn: body.publicName === false ? "N" : "Y",
            eventStartTimestamp: startRaw,
            eventFinishTimestamp: endRaw,
        }
        if (location) payload.location = location
        if (body.repeatEvents !== undefined && body.repeatEvents !== null) payload.repeatEvents = body.repeatEvents

        let data
        try {
            data = flowRequest(ctx, "POST", "/user/calendars/events", null, payload)
        } catch (err) {
            logActivity(owner, "calendar_create", eventName, { idempotencyKey: idem, calendarSrno: calendarSrno, status: err.status, code: err.code }, "error")
            throw toApiError(err)
        }
        const d = data && typeof data === "object" ? (data.event && typeof data.event === "object" ? data.event : data) : {}
        const eventSrno = str(firstOf(d, ["eventSrno", "eventId", "id"]) || (typeof data !== "object" ? data : ""), 64)
        const repeatSrno = str(firstOf(d, ["repeatSrno", "repeatId"]), 64)
        let ekey = ""
        if (eventSrno) {
            ekey = (eventSrno + "_" + startRaw).substring(0, 200)
            try {
                const nowIso = new Date().toISOString()
                upsertRow("shw_flow_calendar", "ekey", ekey, owner, {
                    event_srno: eventSrno,
                    calendar_srno: calendarSrno,
                    repeat_srno: repeatSrno,
                    repeat_instance_id: "",
                    event_name: eventName,
                    event_body: stripTags(eventBody).substring(0, 20000),
                    start_utc: flowToISO(startRaw, GMT_KST),
                    end_utc: flowToISO(endRaw, GMT_KST),
                    start_raw: startRaw,
                    end_raw: endRaw,
                    all_day: allDay,
                    timezone: GMT_KST,
                    location: location,
                    attendees_json: [],
                    colabo_srno: "",
                    event_color: "",
                    list_hash: "", // the next sweep re-fetches the canonical detail
                }, { seen_at: nowIso })
            } catch (err) {
                logWarn("created event cache write failed: " + errText(err))
            }
        }
        logActivity(owner, "calendar_create", eventName, {
            idempotencyKey: idem,
            calendarSrno: calendarSrno,
            eventSrno: eventSrno,
            repeatSrno: repeatSrno,
            ekey: ekey,
            start: startRaw,
            end: endRaw,
        }, "ok")
        return e.json(200, { ok: true, eventSrno: eventSrno, repeatSrno: repeatSrno, ekey: ekey, duplicate: false })
    }

    function handleChatRooms() {
        const cached = $app.findRecordsByFilter("shw_flow_chat_rooms", "owner = {:o}", "id", 1, 0, { o: owner })
        maybeRefresh("chat", !cached.length, { maxRooms: CHAT_ROOMS_ON_DEMAND, deadline: Date.now() + 60 * 1000 })
        const rows = $app.findRecordsByFilter("shw_flow_chat_rooms", "owner = {:o}", "-last_message_at,room_id", 1000, 0, { o: owner })
        return e.json(200, { items: rows.map(roomDTO) })
    }

    function handleChatMessages() {
        const roomId = roomIdParam()
        let limit = parseInt(queryParam("limit") || "50", 10)
        if (!isFinite(limit) || limit <= 0) limit = 50
        if (limit > 300) limit = 300
        const params = { o: owner, r: roomId }
        const cached = $app.findRecordsByFilter("shw_flow_chats", "owner = {:o} && room_id = {:r}", "id", 1, 0, params)
        if (wantsRefresh() || !cached.length) {
            const ctx = wantsRefresh() ? requireContext(owner) : contextFor(owner)
            if (ctx && backoffRemaining(owner, "chat") <= 0) {
                try {
                    syncRoomMessages(ctx, roomId, CHAT_MSG_MAX_PAGES)
                } catch (err) {
                    if (err && err.__flow) {
                        markFail(owner, "chat", err)
                        if (wantsRefresh() || !isTransient(err)) throw toApiError(err)
                    } else {
                        throw err
                    }
                }
            }
        }
        const rows = $app.findRecordsByFilter("shw_flow_chats", "owner = {:o} && room_id = {:r}", "-registered_utc,-id", limit, 0, params)
        rows.reverse() // chronological (oldest -> newest) slice of the newest `limit`
        return e.json(200, { items: rows.map(messageDTO) })
    }

    function handleSendMessage() {
        const roomId = roomIdParam()
        const body = readJSONBody(64 * 1024)
        const contents = typeof body.contents === "string" ? body.contents : ""
        if (!contents.trim()) throw new BadRequestError("Field 'contents' is required.")
        if (contents.length > MAX_CHAT_CHARS) throw new BadRequestError("Field 'contents' is too long.")
        const ctx = requireContext(owner)
        let data
        try {
            data = flowRequest(ctx, "POST", "/user/chats/" + encodeURIComponent(roomId) + "/messages", null, { contents: contents })
        } catch (err) {
            logActivity(owner, "chat_send", "chat " + roomId, { roomId: roomId, length: contents.length, status: err.status, code: err.code }, "error")
            throw toApiError(err)
        }
        const d = data && typeof data === "object" ? (data.message && typeof data.message === "object" ? data.message : data) : {}
        const messageId = str(firstOf(d, ["messageId", "msgId", "messageSrno", "id"]) || (typeof data !== "object" && data !== null ? data : ""), 128)
        if (messageId) {
            try {
                const m = normMessage(d)
                m.messageId = messageId
                if (!m.contents) m.contents = contents.substring(0, 20000)
                if (!findOne("shw_flow_chats", "owner = {:o} && message_id = {:m}", { o: owner, m: messageId })) {
                    insertMessage(owner, roomId, m)
                }
            } catch (err) {
                logWarn("sent message cache write failed: " + errText(err))
            }
        }
        logActivity(owner, "chat_send", "chat " + roomId, { roomId: roomId, messageId: messageId, length: contents.length }, "ok")
        return e.json(200, { ok: true, messageId: messageId })
    }

    // Merged cached view (calendar events + projects) for the generic items API.
    function handleItems() {
        const kind = queryParam("kind").toLowerCase()
        const project = queryParam("project")
        let limit = parseInt(queryParam("limit") || "500", 10)
        if (!isFinite(limit) || limit <= 0) limit = 500
        if (limit > 2000) limit = 2000
        const now = Date.now()
        const fromMs = parseISOParam("from", now - CAL_PAST_DAYS * DAY_MS)
        const toMs = parseISOParam("to", now + CAL_FUTURE_DAYS * DAY_MS)
        if (toMs < fromMs) throw new BadRequestError("to must not be before from.")

        const projects = listProjects()
        const titleOf = {}
        for (const p of projects) titleOf[p.projectId] = p.title
        const matchesProject = (id, title) => !project || project === id || project === title

        const items = []
        if (!kind || kind === "event" || kind === "calendar" || kind === "calendar_event") {
            for (const ev of listEvents(fromMs, toMs, 3000)) {
                if (!matchesProject(ev.colaboSrno, titleOf[ev.colaboSrno] || "")) continue
                items.push({
                    id: ev.ekey,
                    kind: "event",
                    project: titleOf[ev.colaboSrno] || ev.colaboSrno,
                    title: ev.eventName,
                    dueAt: ev.start,
                    endsAt: ev.end,
                    url: "",
                    summary: stripTags(ev.eventBody).substring(0, 500),
                })
            }
        }
        if (!kind || kind === "project") {
            for (const p of projects) {
                if (!matchesProject(p.projectId, p.title)) continue
                items.push({ id: p.projectId, kind: "project", project: p.title, title: p.title, dueAt: "", endsAt: "", url: p.projectUrl, summary: "" })
            }
        }
        return e.json(200, { items: items.slice(0, limit) })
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
        const prior = findOne("shw_activity_logs",
            "owner = {:o} && category = 'flow' && action = 'publish' && status = 'ok' && detail_json.idempotencyKey = {:k}",
            { o: owner, k: idem })
        if (prior) {
            const d = jsonOf(prior, "detail_json") || {}
            return e.json(200, { ok: true, externalId: d.externalId || "", url: d.url || "", duplicate: true })
        }

        const ctx = requireContext(owner)
        // projectRef may be a cached project title; resolve it to the Flow project id
        let projectId = projectRef
        if (!REF_RE.test(projectRef)) {
            const byTitle = findOne("shw_flow_projects", "owner = {:o} && title = {:t}", { o: owner, t: projectRef })
            if (!byTitle) throw new BadRequestError("Unknown Flow project: " + projectRef)
            projectId = byTitle.getString("project_id")
        }

        // attachments must be S3 objects owned by the caller (metadata only)
        const defBucket = env("SHW_S3_BUCKET") || "shw-archive"
        const attachments = []
        for (const k of rawKeys) {
            const bucket = k && typeof k === "object" && typeof k.bucket === "string" ? k.bucket : defBucket
            const key = typeof k === "string" ? k : k && typeof k === "object" && typeof k.key === "string" ? k.key : ""
            if (!BUCKET_RE.test(bucket) || !key || key.length > 1024) throw new BadRequestError("Invalid attachment key.")
            const obj = findOne("shw_s3_objects", "owner = {:o} && bucket = {:b} && object_key = {:k}", { o: owner, b: bucket, k: key })
            if (!obj) throw new BadRequestError("Attachment not found: " + key)
            attachments.push({ filename: obj.getString("filename") || key.split("/").pop(), sizeBytes: obj.getInt("size_bytes") })
        }
        // Private S3 objects are not reachable by Flow, so files stay empty and the
        // archived attachments are listed in the post body instead.
        let contents = text
        if (attachments.length) {
            contents += (contents ? "\n\n" : "") + "[Attachments archived in SHW]\n" +
                attachments.map((a) => "- " + a.filename + (a.sizeBytes ? " (" + a.sizeBytes + " bytes)" : "")).join("\n")
        }

        let data
        try {
            data = flowRequest(ctx, "POST", "/user/posts/projects/" + encodeURIComponent(projectId), null, { title: title, contents: contents, files: [] })
        } catch (err) {
            logActivity(owner, "publish", title, { idempotencyKey: idem, projectRef: projectRef, upstreamStatus: err.status, code: err.code }, "error")
            throw toApiError(err)
        }
        const d = data && typeof data === "object" ? (data.post && typeof data.post === "object" ? data.post : data) : {}
        const externalId = str(firstOf(d, ["postId", "postSrno", "id"]) || (typeof data !== "object" && data !== null ? data : ""), 200)
        const url = str(firstOf(d, ["postUrl", "webUrl", "url", "link"]), 2048)
        logActivity(owner, "publish", title, {
            idempotencyKey: idem,
            projectRef: projectRef,
            projectId: projectId,
            externalId: externalId,
            url: url,
            attachmentCount: attachments.length,
        }, "ok")
        return e.json(200, { ok: true, externalId: externalId, url: url, duplicate: false })
    }

    const path = e.request.url.path.replace(/\/+$/, "")
    const method = e.request.method
    if (/^\/api\/shw\/flow\/chats\/[^\/]+\/messages$/.test(path)) {
        if (method === "GET") return handleChatMessages()
        if (method === "POST") return handleSendMessage()
    }
    switch (method + " " + path) {
        case "GET /api/shw/flow/status":
            return handleStatus()
        case "POST /api/shw/flow/sync":
            return handleSync()
        case "GET /api/shw/flow/projects":
            return handleProjects()
        case "GET /api/shw/flow/calendars":
            return handleCalendars()
        case "GET /api/shw/flow/calendar":
            return handleCalendar()
        case "POST /api/shw/flow/calendar/events":
            return handleCreateEvent()
        case "GET /api/shw/flow/chats":
            return handleChatRooms()
        case "GET /api/shw/flow/items":
            return handleItems()
        case "POST /api/shw/flow/publish":
            return handlePublish()
        default:
            throw new NotFoundError("Unknown SHW route.")
    }
}

// cronAdd compiles its handler from the handler's string form, so each job gets
// the complete, self-contained engine source plus its job name.
function __shwFlowCronSource(job) {
    return "function () { return (" + __shwFlowEngine.toString() + ")({ shwCronJob: " + JSON.stringify(job) + " }) }"
}

cronAdd("shw_flow_chat_sync", "*/2 * * * *", __shwFlowCronSource("chat"))
cronAdd("shw_flow_calendar_sync", "*/10 * * * *", __shwFlowCronSource("calendar"))
cronAdd("shw_flow_projects_sync", "0 */6 * * *", __shwFlowCronSource("projects"))
cronAdd("shw_flow_prune", "30 3 * * *", __shwFlowCronSource("prune"))

routerAdd("GET", "/api/shw/flow/status", __shwFlowEngine, $apis.requireAuth("users"))
routerAdd("POST", "/api/shw/flow/sync", __shwFlowEngine, $apis.requireAuth("users"), $apis.bodyLimit(16 * 1024))
routerAdd("GET", "/api/shw/flow/projects", __shwFlowEngine, $apis.requireAuth("users"))
routerAdd("GET", "/api/shw/flow/calendars", __shwFlowEngine, $apis.requireAuth("users"))
routerAdd("GET", "/api/shw/flow/calendar", __shwFlowEngine, $apis.requireAuth("users"))
routerAdd("POST", "/api/shw/flow/calendar/events", __shwFlowEngine, $apis.requireAuth("users"), $apis.bodyLimit(128 * 1024))
routerAdd("GET", "/api/shw/flow/chats", __shwFlowEngine, $apis.requireAuth("users"))
routerAdd("GET", "/api/shw/flow/chats/{roomId}/messages", __shwFlowEngine, $apis.requireAuth("users"))
routerAdd("POST", "/api/shw/flow/chats/{roomId}/messages", __shwFlowEngine, $apis.requireAuth("users"), $apis.bodyLimit(64 * 1024))
routerAdd("GET", "/api/shw/flow/items", __shwFlowEngine, $apis.requireAuth("users"))
routerAdd("POST", "/api/shw/flow/publish", __shwFlowEngine, $apis.requireAuth("users"), $apis.bodyLimit(512 * 1024))
