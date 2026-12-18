/// <reference path="../pb_data/types.d.ts" />

// SinsulHardWorker (SHW) generic watcher + signal engine for PocketBase v0.40.x (goja JSVM).
//
// Cron (UTC):  shw_watchers_tick  "*/15 * * * *"
//   Runs every enabled shw_watcher_configs row of kind "http_board" (all owners).
//
// Routes (all require a "users" auth token):
//   POST /api/shw/watchers/run    run the caller's enabled watchers now
//   GET  /api/shw/signals         ?status=pending&limit=100&due=1
//   POST /api/shw/signals/ack     { id, status: "delivered" | "done" | "dismissed" }
//   POST /api/shw/signals/emit    { signalType, title, payload, deliverAt, dedupeKey }
//
// Everything a watcher does (URL, keywords, headers, extraction rules,
// delivery time, target project) is USER DATA stored in shw_watcher_configs;
// nothing site-specific is hardcoded here.
//
// shw_watcher_configs.extra_json (all optional):
//   {
//     "format": "auto" | "json" | "html",
//     "jsonItemsPath": "data.list",                  // dot path to the item array
//     "jsonFields": { "id": "...", "title": "...", "url": "...", "body": "...", "attachments": "..." },
//     "itemRegex": "<a href=\"([^\"]+)\"[^>]*>([\\s\\S]*?)</a>",  // HTML: group 1 = url, group 2 = title
//     "urlGroup": 1, "titleGroup": 2,
//     "linkInclude": "regex the item URL must match",
//     "idRegex": "regex with one capture group applied to the item URL",
//     "fetchDetail": false,                           // fetch each NEW item page (keywords + attachments)
//     "attachmentRegex": "regex with one capture group (attachment URL) for detail pages",
//     "downloadAttachments": true,
//     "maxItems": 50,
//     "baselineFirstRun": false                       // first run only records items, no signals
//   }
//
// IMPORTANT (PocketBase JSVM scoping): handlers run in isolated VM programs,
// so the cron job and every route share ONE self-contained function.
//
// Limits: attachments are downloaded only when Content-Length <= 20 MiB
// (protects the 384 MB instance), at most 5 per item.
//
// Optional environment variables:
//   SHW_S3_BUCKET               - archive bucket (default "shw-archive")
//   SHW_WATCHER_ALLOW_PRIVATE   - "1" allows private/loopback watcher hosts
//   SHW_WATCHER_ALLOWED_HOSTS   - comma list ("example.com,*.go.kr"); when set,
//                                 watchers may fetch only these hosts. Strongly
//                                 recommended: DNS and redirects are unchecked.

function __shwWatchersEngine(e) {
    const LOCK_KEY = "watchers_tick"
    const LOCK_TTL_MS = 10 * 60 * 1000
    const RUN_BUDGET_MS = 8 * 60 * 1000
    const HTTP_TIMEOUT_SEC = 20
    const MAX_ATTACHMENT_BYTES = 20 * 1024 * 1024
    const MAX_ATTACHMENTS_PER_ITEM = 5
    const MAX_KEYWORDS = 100
    const DEFAULT_MAX_ITEMS = 50
    const KST_OFFSET_MS = 9 * 60 * 60 * 1000
    const BUCKET_RE = /^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$/
    const SIGNAL_TYPE_RE = /^[a-z][a-z0-9_]{0,63}$/
    const DEDUPE_RE = /^[A-Za-z0-9][A-Za-z0-9._:\-]{0,199}$/
    const SIGNAL_STATUSES = ["pending", "delivered", "done", "dismissed"]
    const TRANSITIONS = {
        pending: ["delivered", "done", "dismissed"],
        delivered: ["done", "dismissed"],
        done: [],
        dismissed: [],
    }
    const SHA_RE = /^[a-f0-9]{64}$/

    const isCron = !e || !e.request

    // ---------------------------------------------------------------
    // generic helpers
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

    function msOf(record, field) {
        const iso = isoOf(record, field)
        if (!iso) {
            return 0
        }
        const t = Date.parse(iso)
        return isNaN(t) ? 0 : t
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

    function sha256Text(s) {
        return $security.sha256(String(s))
    }

    function bytesView(bytes) {
        if (bytes && typeof bytes.length !== "number" && typeof bytes.byteLength === "number") {
            return new Uint8Array(bytes)
        }
        return bytes
    }

    // Pure JS SHA-256 over an indexable byte container (fallback only).
    function sha256Bytes(input) {
        const bytes = bytesView(input)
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

    function sha256File(path, bytes) {
        try {
            const mkCmd = $os.exec || $os.cmd
            const hex = toString(mkCmd("sha256sum", path).output()).trim().split(/\s+/)[0].toLowerCase()
            if (SHA_RE.test(hex)) {
                return hex
            }
        } catch (_) {
            // sha256sum unavailable -> JS fallback
        }
        return sha256Bytes(bytes)
    }

    function pathExists(p) {
        try {
            $os.stat(p)
            return true
        } catch (_) {
            return false
        }
    }

    function removeQuiet(p) {
        try {
            $os.remove(p)
        } catch (_) {
            // ignore
        }
    }

    function logActivity(app, owner, category, action, title, detail, status) {
        try {
            const rec = new Record(app.findCollectionByNameOrId("shw_activity_logs"))
            rec.set("owner", owner)
            rec.set("category", category)
            rec.set("action", action)
            rec.set("title", String(title || "").substring(0, 500))
            rec.set("detail_json", detail === undefined ? null : detail)
            rec.set("status", status || "ok")
            app.save(rec)
        } catch (_) {
            $app.logger().warn("[shw] activity log write failed", "category", category, "action", action)
        }
    }

    // KST = UTC+9 (no DST). "next_morning" => next KST calendar day at HH:MM KST.
    function computeDeliverAt(mode, timeKst, nowMs) {
        if (mode !== "next_morning") {
            return new Date(nowMs).toISOString()
        }
        let hh = 9
        let mm = 0
        const m = /^([01][0-9]|2[0-3]):([0-5][0-9])$/.exec(String(timeKst || "").trim())
        if (m) {
            hh = parseInt(m[1], 10)
            mm = parseInt(m[2], 10)
        }
        const kst = new Date(nowMs + KST_OFFSET_MS)
        const utcMs = Date.UTC(kst.getUTCFullYear(), kst.getUTCMonth(), kst.getUTCDate() + 1, hh, mm, 0, 0) - KST_OFFSET_MS
        return new Date(utcMs).toISOString()
    }

    function signalDTO(r) {
        return {
            id: r.id,
            signalType: r.getString("signal_type"),
            title: r.getString("title"),
            payload: jsonOf(r, "payload_json"),
            deliverAt: isoOf(r, "deliver_at"),
            status: r.getString("status"),
            dedupeKey: r.getString("dedupe_key"),
            createdAt: isoOf(r, "created_at"),
            updatedAt: isoOf(r, "updated_at"),
        }
    }

    // ---------------------------------------------------------------
    // lock (shw_watcher_locks, unique lock_key)
    // ---------------------------------------------------------------
    function acquireLock(key, ttlMs) {
        let ok = false
        try {
            $app.runInTransaction((txApp) => {
                const now = Date.now()
                let rec = findOne(txApp, "shw_watcher_locks", "lock_key = {:k}", { k: key })
                if (rec) {
                    if (msOf(rec, "locked_until") > now) {
                        return
                    }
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
            const rec = findOne($app, "shw_watcher_locks", "lock_key = {:k}", { k: key })
            if (rec) {
                rec.set("locked_until", new Date(Date.now() - 1000).toISOString())
                $app.save(rec)
            }
        } catch (_) {
            $app.logger().warn("[shw] watcher lock release failed", "lock", key)
        }
    }

    // ---------------------------------------------------------------
    // HTTP helpers
    // ---------------------------------------------------------------
    // BEGIN shw_url_guard (extracted verbatim by server/pocketbase/test)
    // The JSVM cannot resolve DNS or turn off redirects in $http.send, so a
    // public-looking name that resolves to a private address, or a public URL
    // that redirects to one, cannot be detected here. Literal checks below
    // close the address-encoding tricks; SHW_WATCHER_ALLOWED_HOSTS is the real
    // boundary and should be set on any shared server.
    const REBIND_SUFFIXES = ["nip.io", "sslip.io", "xip.io", "localtest.me", "lvh.me", "traefik.me", "vcap.me", "lacolhost.com", "localhost.run", "ngrok.io"]

    function isPrivateV4(p) {
        const a = p[0]
        const b = p[1]
        return a === 0 || a === 10 || a === 127 || a >= 224 ||
            (a === 169 && b === 254) || (a === 172 && b >= 16 && b <= 31) ||
            (a === 192 && b === 168) || (a === 100 && b >= 64 && b <= 127) ||
            (a === 192 && b === 0 && p[2] === 0) || (a === 198 && (b === 18 || b === 19))
    }

    // Returns an error message, or "" when the host may be fetched.
    function hostProblem(host, allowPrivate) {
        let h = String(host || "").toLowerCase()
        if (h.charAt(0) === "[") {
            // IPv6 literals are never needed for a board and have too many
            // aliases for private ranges (mapped, compatible, NAT64, zones).
            return allowPrivate ? "" : "IPv6 address hosts are not allowed"
        }
        h = h.replace(/\.$/, "")
        if (!h || h.length > 253 || !/^[a-z0-9.-]+$/.test(h) || h.indexOf("..") !== -1) {
            return "invalid host name"
        }
        const labels = h.split(".")
        const last = labels[labels.length - 1]
        if (/^(0x[0-9a-f]*|[0-9]+)$/.test(last)) {
            // Numeric host: accept only a canonical dotted quad. Decimal
            // (2130706433), hex (0x7f.1), octal (0177.0.0.1) and short forms
            // (127.1) are other spellings of the same addresses.
            const m = /^(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})$/.exec(h)
            if (!m) return "non-canonical IP address hosts are not allowed"
            const p = [m[1], m[2], m[3], m[4]].map((x) => parseInt(x, 10))
            if (p.some((x) => x > 255)) return "invalid IP address"
            return !allowPrivate && isPrivateV4(p) ? "private/loopback hosts are not allowed" : ""
        }
        if (allowPrivate) return ""
        if (h === "localhost" || /\.(localhost|local|internal|lan|home|corp|intranet|arpa)$/.test(h) || labels.length < 2) {
            return "private/loopback hosts are not allowed"
        }
        for (const suffix of REBIND_SUFFIXES) {
            if (h === suffix || h.endsWith("." + suffix)) return "wildcard DNS hosts are not allowed"
        }
        return ""
    }

    function allowedHosts() {
        return String($os.getenv("SHW_WATCHER_ALLOWED_HOSTS") || "")
            .split(",")
            .map((x) => x.trim().toLowerCase().replace(/\.$/, ""))
            .filter((x) => x !== "")
    }

    // "example.com" matches only that host; "*.example.com" matches its
    // subdomains but not example.com itself.
    function hostAllowed(h, list) {
        h = h.toLowerCase().replace(/\.$/, "")
        for (const pattern of list) {
            if (pattern.indexOf("*.") === 0 ? h.endsWith(pattern.substring(1)) : h === pattern) return true
        }
        return false
    }

    function checkUrl(url) {
        url = String(url || "")
        const m = /^(https?):\/\/([^\/?#@\s\\]+)(?:[\/?#]|$)/i.exec(url)
        if (!m || /[\s\\]/.test(url) || url.length > 2048) {
            throw new Error("invalid URL (only http/https are allowed)")
        }
        const authority = m[2]
        let host = authority
        const port = /^(\[[^\]]*\]|[^:]*)(?::(\d{1,5}))?$/.exec(authority)
        if (!port || (port[2] && (parseInt(port[2], 10) < 1 || parseInt(port[2], 10) > 65535))) {
            throw new Error("invalid URL port")
        }
        host = port[1]
        const allowPrivate = ($os.getenv("SHW_WATCHER_ALLOW_PRIVATE") || "") === "1"
        const problem = hostProblem(host, allowPrivate)
        if (problem) {
            throw new Error(problem)
        }
        const list = allowedHosts()
        if (list.length > 0 && !hostAllowed(host, list)) {
            throw new Error("host is not in SHW_WATCHER_ALLOWED_HOSTS: " + host)
        }
        return url
    }
    // END shw_url_guard

    function originOf(u) {
        const m = /^(https?:\/\/[^\/?#]+)/i.exec(String(u || ""))
        return m ? m[1].toLowerCase() : ""
    }

    function resolveUrl(href, base) {
        href = String(href || "").trim()
        if (!href) return ""
        if (/^https?:\/\//i.test(href)) return href
        if (/^[a-z][a-z0-9+.\-]*:/i.test(href)) return "" // javascript:, mailto:, data: ...
        const m = /^(https?:\/\/[^\/?#]+)([^?#]*)/i.exec(base)
        if (!m) return ""
        if (href.indexOf("//") === 0) return base.split(":")[0] + ":" + href
        if (href.charAt(0) === "/") return m[1] + href
        if (href.charAt(0) === "?") return m[1] + m[2] + href
        if (href.charAt(0) === "#") return ""
        const dir = m[2].substring(0, m[2].lastIndexOf("/") + 1) || "/"
        let path = dir + href
        const out = []
        for (const seg of path.split("/")) {
            if (seg === "..") out.pop()
            else if (seg !== ".") out.push(seg)
        }
        path = out.join("/")
        return m[1] + (path.charAt(0) === "/" ? "" : "/") + path
    }

    function headerValue(headers, name) {
        if (!headers) return ""
        const want = name.toLowerCase()
        for (const k of Object.keys(headers)) {
            if (k.toLowerCase() === want) {
                const v = headers[k]
                if (Array.isArray(v)) return String(v[0] || "")
                if (v && typeof v.length === "number" && typeof v !== "string") return String(v[0] || "")
                return String(v || "")
            }
        }
        return ""
    }

    function bodyText(res) {
        if (res.body !== undefined && res.body !== null) {
            return toString(res.body)
        }
        return typeof res.raw === "string" ? res.raw : ""
    }

    function cleanHeaders(raw) {
        const out = {}
        if (!raw || typeof raw !== "object" || Array.isArray(raw)) return out
        let n = 0
        for (const k of Object.keys(raw)) {
            const v = raw[k]
            if (n >= 20 || !/^[A-Za-z0-9\-]{1,64}$/.test(k) || typeof v !== "string" || /[\r\n]/.test(v) || v.length > 4096) continue
            out[k] = v
            n++
        }
        return out
    }

    function decodeEntities(s) {
        return s
            .replace(/&nbsp;/gi, " ")
            .replace(/&lt;/gi, "<")
            .replace(/&gt;/gi, ">")
            .replace(/&quot;/gi, "\"")
            .replace(/&#39;|&apos;/gi, "'")
            .replace(/&#(\d+);/g, (_, d) => String.fromCharCode(parseInt(d, 10)))
            .replace(/&#x([0-9a-f]+);/gi, (_, h) => String.fromCharCode(parseInt(h, 16)))
            .replace(/&amp;/gi, "&")
    }

    function stripHtml(s) {
        return decodeEntities(String(s || "")
            .replace(/<script[\s\S]*?<\/script>/gi, " ")
            .replace(/<style[\s\S]*?<\/style>/gi, " ")
            .replace(/<[^>]*>/g, " "))
            .replace(/\s+/g, " ")
            .trim()
    }

    function toRegex(src, flags) {
        if (!src || typeof src !== "string" || src.length > 2000) return null
        try {
            return new RegExp(src, flags)
        } catch (_) {
            return null
        }
    }

    function getPath(obj, path) {
        if (!path) return obj
        let cur = obj
        for (const p of String(path).split(".")) {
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

    // ---------------------------------------------------------------
    // extraction
    // ---------------------------------------------------------------
    function extractJsonItems(data, extra, baseUrl) {
        let list = extra.jsonItemsPath ? getPath(data, extra.jsonItemsPath) : undefined
        if (!Array.isArray(list)) {
            const candidates = [data, getPath(data, "items"), getPath(data, "data"), getPath(data, "list"), getPath(data, "results"), getPath(data, "posts"), getPath(data, "articles"), getPath(data, "data.items"), getPath(data, "data.list")]
            list = candidates.find((c) => Array.isArray(c)) || []
        }
        const f = extra.jsonFields && typeof extra.jsonFields === "object" ? extra.jsonFields : {}
        const items = []
        for (const it of list) {
            if (!it || typeof it !== "object") continue
            const title = stripHtml(firstOf(it, f.title ? [f.title] : ["title", "subject", "name", "headline"]) || "")
            const urlRaw = firstOf(it, f.url ? [f.url] : ["url", "link", "href", "permalink"])
            const url = urlRaw ? resolveUrl(String(urlRaw), baseUrl) : ""
            const idRaw = firstOf(it, f.id ? [f.id] : ["id", "uid", "key", "guid", "no"])
            const body = stripHtml(firstOf(it, f.body ? [f.body] : ["summary", "description", "content", "body", "excerpt"]) || "")
            const attRaw = firstOf(it, f.attachments ? [f.attachments] : ["attachments", "files"])
            const attachments = []
            if (Array.isArray(attRaw)) {
                for (const a of attRaw) {
                    const u = typeof a === "string" ? a : a && typeof a === "object" ? firstOf(a, ["url", "href", "link", "downloadUrl"]) : ""
                    const name = a && typeof a === "object" ? firstOf(a, ["name", "filename", "title"]) : ""
                    const abs = u ? resolveUrl(String(u), baseUrl) : ""
                    if (abs) attachments.push({ url: abs, name: name ? String(name) : "" })
                }
            }
            if (!title && !url) continue
            items.push({ idRaw: idRaw === undefined ? "" : String(idRaw), title: title, url: url, excerpt: body.substring(0, 500), attachments: attachments })
        }
        return items
    }

    function extractHtmlItems(html, extra, baseUrl) {
        const re = toRegex(extra.itemRegex, "gi") || /<a\b[^>]*?href\s*=\s*["']([^"'#][^"']*)["'][^>]*>([\s\S]*?)<\/a>/gi
        const urlGroup = parseInt(extra.urlGroup || 1, 10) || 1
        const titleGroup = parseInt(extra.titleGroup || 2, 10) || 2
        const include = toRegex(extra.linkInclude, "i")
        const items = []
        const seen = {}
        let m
        let guard = 0
        while ((m = re.exec(html)) !== null && guard++ < 5000) {
            if (m[0] === "") {
                re.lastIndex++
                continue
            }
            const url = resolveUrl(decodeEntities(m[urlGroup] || ""), baseUrl)
            const title = stripHtml(m[titleGroup] || "")
            if (!url || title.length < 2) continue
            if (include && !include.test(url)) continue
            if (seen[url]) continue
            seen[url] = true
            items.push({ idRaw: "", title: title.substring(0, 500), url: url, excerpt: "", attachments: [] })
        }
        return items
    }

    function extractAttachmentsFromHtml(html, extra, baseUrl) {
        const re = toRegex(extra.attachmentRegex, "gi") || /href\s*=\s*["']([^"']+\.(?:pdf|hwp|hwpx|docx?|xlsx?|pptx?|zip|csv|txt|png|jpe?g)(?:\?[^"']*)?)["']/gi
        const out = []
        const seen = {}
        let m
        let guard = 0
        while ((m = re.exec(html)) !== null && guard++ < 1000) {
            if (m[0] === "") {
                re.lastIndex++
                continue
            }
            const u = resolveUrl(decodeEntities(m[1] || ""), baseUrl)
            if (u && !seen[u]) {
                seen[u] = true
                out.push({ url: u, name: "" })
            }
        }
        return out
    }

    function externalIdOf(item, extra) {
        const idRe = toRegex(extra.idRegex, "")
        if (idRe && item.url) {
            const m = idRe.exec(item.url)
            if (m && m[1]) return String(m[1]).substring(0, 200)
        }
        if (item.idRaw) return item.idRaw.substring(0, 200)
        return "h_" + sha256Text(item.url || item.title).substring(0, 40)
    }

    function keywordsOf(cfg) {
        const raw = jsonOf(cfg, "match_keywords_json")
        const list = Array.isArray(raw) ? raw : raw && Array.isArray(raw.keywords) ? raw.keywords : typeof raw === "string" ? raw.split(",") : []
        const out = []
        for (const k of list) {
            if (typeof k !== "string") continue
            const t = k.trim().toLowerCase()
            if (t && out.length < MAX_KEYWORDS) out.push(t)
        }
        return out
    }

    function matchKeywords(keywords, text) {
        if (!keywords.length) return { matched: true, hits: [] }
        const hay = String(text || "").toLowerCase()
        const hits = keywords.filter((k) => hay.indexOf(k) !== -1)
        return { matched: hits.length > 0, hits: hits }
    }

    // ---------------------------------------------------------------
    // attachment archiving (S3 bucket store)
    // ---------------------------------------------------------------
    function archiveBucket() {
        const b = ($os.getenv("SHW_S3_BUCKET") || "").trim() || "shw-archive"
        return BUCKET_RE.test(b) ? b : ""
    }

    function safeSegment(name) {
        let n = String(name || "").replace(/[\u0000-\u001f\u007f\\\/:*?"<>|%#]/g, "_").replace(/\s+/g, "_").replace(/^\.+/, "")
        if (n.length > 120) {
            const dot = n.lastIndexOf(".")
            const ext = dot > 0 && n.length - dot <= 10 ? n.substring(dot) : ""
            n = n.substring(0, 120 - ext.length) + ext
        }
        return n || "file.bin"
    }

    function nameFromUrl(u) {
        const path = String(u).split(/[?#]/)[0]
        let n = path.substring(path.lastIndexOf("/") + 1)
        try {
            n = decodeURIComponent(n)
        } catch (_) {
            // keep raw
        }
        return n
    }

    function archiveAttachment(owner, att, headers, entityUid, warnings) {
        const bucket = archiveBucket()
        if (!bucket) {
            warnings.push("invalid SHW_S3_BUCKET")
            return null
        }
        const root = $app.dataDir() + "/buckets/" + bucket
        if (!pathExists(root)) {
            warnings.push("bucket '" + bucket + "' does not exist")
            return null
        }
        try {
            checkUrl(att.url)
        } catch (err) {
            warnings.push("attachment skipped: " + String(err.message || err))
            return null
        }

        // 1) size probe: never pull unknown/oversized bodies into a 384 MB instance
        let size = -1
        try {
            const head = $http.send({ url: att.url, method: "HEAD", headers: headers, timeout: HTTP_TIMEOUT_SEC })
            if (head.statusCode >= 200 && head.statusCode < 300) {
                const cl = parseInt(headerValue(head.headers, "Content-Length"), 10)
                size = isFinite(cl) ? cl : -1
            }
        } catch (_) {
            size = -1
        }
        if (size < 0 || size > MAX_ATTACHMENT_BYTES) {
            warnings.push("attachment skipped (size " + (size < 0 ? "unknown" : size) + "): " + att.url)
            return null
        }

        // 2) download
        const res = $http.send({ url: att.url, method: "GET", headers: headers, timeout: HTTP_TIMEOUT_SEC })
        if (res.statusCode < 200 || res.statusCode >= 300 || res.body === undefined || res.body === null) {
            warnings.push("attachment download failed (" + res.statusCode + "): " + att.url)
            return null
        }
        const bytes = res.body
        const len = bytesView(bytes).length
        if (len > MAX_ATTACHMENT_BYTES) {
            warnings.push("attachment exceeded size cap: " + att.url)
            return null
        }

        // 3) atomic write: temp file -> rename into the bucket
        const tmpDir = $app.dataDir() + "/shw_tmp"
        $os.mkdirAll(tmpDir, 493) // 0755
        const tmp = tmpDir + "/watch-" + $security.randomString(24) + ".part"
        try {
            $os.writeFile(tmp, bytes, 420) // 0644
            const sha = sha256File(tmp, bytes)
            const filename = safeSegment(att.name || nameFromUrl(att.url))
            const now = new Date()
            const yyyy = String(now.getUTCFullYear())
            const mm = ("0" + (now.getUTCMonth() + 1)).slice(-2)
            let key = "attachments/" + yyyy + "/" + mm + "/" + sha.substring(0, 16) + "_" + filename

            let result = null
            $app.runInTransaction((txApp) => {
                const foreign = findOne(txApp, "shw_s3_objects", "bucket = {:b} && object_key = {:k} && owner != {:o}", { b: bucket, k: key, o: owner })
                if (foreign) {
                    key = "attachments/" + yyyy + "/" + mm + "/" + owner + "_" + sha.substring(0, 16) + "_" + filename
                }
                let rec = findOne(txApp, "shw_s3_objects", "owner = {:o} && bucket = {:b} && object_key = {:k}", { o: owner, b: bucket, k: key })
                const dest = root + "/" + key
                if (!rec && pathExists(dest)) {
                    throw new Error("untracked object already exists")
                }
                if (!rec) {
                    rec = new Record(txApp.findCollectionByNameOrId("shw_s3_objects"))
                    rec.set("owner", owner)
                    rec.set("bucket", bucket)
                    rec.set("object_key", key)
                }
                rec.set("category", "attachment")
                rec.set("filename", filename)
                rec.set("content_type", (headerValue(res.headers, "Content-Type") || "application/octet-stream").substring(0, 255))
                rec.set("size_bytes", len)
                rec.set("sha256", sha)
                rec.set("entity_uid", String(entityUid || "").substring(0, 128))
                txApp.save(rec)
                $os.mkdirAll(dest.substring(0, dest.lastIndexOf("/")), 493)
                $os.rename(tmp, dest)
                result = { bucket: bucket, key: key, sha256: sha, sizeBytes: len, filename: filename }
            })
            return result
        } catch (err) {
            warnings.push("attachment archive failed: " + String(err.message || err))
            return null
        } finally {
            removeQuiet(tmp)
        }
    }

    // ---------------------------------------------------------------
    // signals
    // ---------------------------------------------------------------
    function createSignal(app, owner, signalType, title, payload, deliverAt, dedupeKey) {
        const existing = findOne(app, "shw_signals", "owner = {:o} && dedupe_key = {:d}", { o: owner, d: dedupeKey })
        if (existing) {
            return { record: existing, duplicate: true }
        }
        const rec = new Record(app.findCollectionByNameOrId("shw_signals"))
        rec.set("owner", owner)
        rec.set("signal_type", signalType)
        rec.set("title", String(title || "").substring(0, 500))
        rec.set("payload_json", payload === undefined ? null : payload)
        rec.set("deliver_at", deliverAt)
        rec.set("status", "pending")
        rec.set("dedupe_key", dedupeKey)
        try {
            app.save(rec)
        } catch (err) {
            // unique (owner, dedupe_key) race => return the winner
            const again = findOne(app, "shw_signals", "owner = {:o} && dedupe_key = {:d}", { o: owner, d: dedupeKey })
            if (again) {
                return { record: again, duplicate: true }
            }
            throw err
        }
        return { record: rec, duplicate: false }
    }

    // ---------------------------------------------------------------
    // watcher run
    // ---------------------------------------------------------------
    function processWatcher(cfg, stats, deadline) {
        const owner = cfg.getString("owner")
        const watcherId = cfg.id
        const name = cfg.getString("name")
        const extraRaw = jsonOf(cfg, "extra_json")
        const extra = extraRaw && typeof extraRaw === "object" && !Array.isArray(extraRaw) ? extraRaw : {}
        const headers = cleanHeaders(jsonOf(cfg, "headers_json"))
        const keywords = keywordsOf(cfg)
        const deliverMode = cfg.getString("deliver_mode") || "immediate"
        const deliverTime = cfg.getString("deliver_time_kst") || "09:00"
        const targetProjectRef = cfg.getString("target_project_ref")
        let maxItems = parseInt(extra.maxItems || DEFAULT_MAX_ITEMS, 10)
        if (!isFinite(maxItems) || maxItems <= 0 || maxItems > 200) maxItems = DEFAULT_MAX_ITEMS
        const baseline = extra.baselineFirstRun === true && msOf(cfg, "last_checked_at") === 0
        const warnings = []

        stats.checked++
        let status = "ok"
        let errorText = ""
        const local = { discovered: 0, matched: 0, signals: 0 }

        try {
            const url = checkUrl(cfg.getString("endpoint_url"))
            const method = (cfg.getString("method") || "GET").toUpperCase() === "POST" ? "POST" : "GET"
            const res = $http.send({ url: url, method: method, headers: headers, timeout: HTTP_TIMEOUT_SEC })
            if (res.statusCode < 200 || res.statusCode >= 300) {
                throw new Error("endpoint returned HTTP " + res.statusCode)
            }
            const text = bodyText(res)
            const ctype = headerValue(res.headers, "Content-Type").toLowerCase()
            let format = extra.format === "json" || extra.format === "html" ? extra.format : "auto"
            if (format === "auto") {
                const t = text.replace(/^﻿/, "").trim()
                format = ctype.indexOf("json") !== -1 || t.charAt(0) === "{" || t.charAt(0) === "[" ? "json" : "html"
            }
            let items
            if (format === "json") {
                let data
                try {
                    data = JSON.parse(text.replace(/^﻿/, ""))
                } catch (_) {
                    throw new Error("endpoint did not return valid JSON")
                }
                items = extractJsonItems(data, extra, url)
            } else {
                items = extractHtmlItems(text, extra, url)
            }
            items = items.slice(0, maxItems)

            for (const item of items) {
                if (Date.now() > deadline) {
                    warnings.push("run budget exhausted; remaining items deferred")
                    break
                }
                const externalId = externalIdOf(item, extra)
                const known = findOne($app, "shw_watcher_items", "owner = {:o} && watcher_id = {:w} && external_id = {:x}", { o: owner, w: watcherId, x: externalId })
                if (known) continue

                stats.discovered++
                local.discovered++

                let detailHtml = ""
                if (extra.fetchDetail === true && item.url && !baseline) {
                    try {
                        checkUrl(item.url)
                        const d = $http.send({ url: item.url, method: "GET", headers: originOf(item.url) === originOf(url) ? headers : {}, timeout: HTTP_TIMEOUT_SEC })
                        if (d.statusCode >= 200 && d.statusCode < 300) {
                            detailHtml = bodyText(d)
                            if (!item.excerpt) item.excerpt = stripHtml(detailHtml).substring(0, 500)
                        }
                    } catch (err) {
                        warnings.push("detail fetch failed: " + String(err.message || err))
                    }
                }

                const match = matchKeywords(keywords, item.title + " " + item.excerpt + (detailHtml ? " " + stripHtml(detailHtml) : ""))
                const contentHash = sha256Text(item.title + "\n" + item.url + "\n" + item.excerpt)
                let s3Keys = []
                let signalId = ""

                if (match.matched && !baseline) {
                    stats.matched++
                    local.matched++

                    let attachments = item.attachments.slice()
                    if (detailHtml) {
                        attachments = attachments.concat(extractAttachmentsFromHtml(detailHtml, extra, item.url))
                    }
                    if (extra.downloadAttachments !== false) {
                        for (const att of attachments.slice(0, MAX_ATTACHMENTS_PER_ITEM)) {
                            // configured headers (cookies/tokens) are only sent back to the endpoint's own origin
                            const saved = archiveAttachment(owner, att, originOf(att.url) === originOf(url) ? headers : {}, externalId, warnings)
                            if (saved) s3Keys.push(saved)
                        }
                    }

                    const deliverAt = computeDeliverAt(deliverMode, deliverTime, Date.now())
                    const dedupeKey = "watcher:" + watcherId + ":" + sha256Text(externalId).substring(0, 40)
                    const payload = {
                        watcherId: watcherId,
                        watcherName: name,
                        externalId: externalId,
                        sourceUrl: item.url,
                        excerpt: item.excerpt,
                        keywords: match.hits,
                        targetProjectRef: targetProjectRef,
                        s3Keys: s3Keys,
                        deliverAt: deliverAt,
                        deliverMode: deliverMode,
                    }
                    const sig = createSignal($app, owner, "watcher_match", item.title, payload, deliverAt, dedupeKey)
                    signalId = sig.record.id
                    if (!sig.duplicate) {
                        stats.signalsCreated++
                        local.signals++
                        logActivity($app, owner, "signal", "watcher_match", item.title, { watcherId: watcherId, signalId: signalId, sourceUrl: item.url, deliverAt: deliverAt, attachments: s3Keys.length }, "ok")
                    }
                } else if (match.matched) {
                    stats.matched++
                    local.matched++
                }

                const rec = new Record($app.findCollectionByNameOrId("shw_watcher_items"))
                rec.set("owner", owner)
                rec.set("watcher_id", watcherId)
                rec.set("external_id", externalId)
                rec.set("title", item.title.substring(0, 500))
                rec.set("source_url", item.url.substring(0, 2048))
                rec.set("content_hash", contentHash)
                rec.set("matched", match.matched)
                rec.set("s3_keys_json", s3Keys.map((s) => s.bucket + "/" + s.key))
                rec.set("signal_id", signalId)
                try {
                    $app.save(rec)
                } catch (_) {
                    // concurrent insert of the same (owner, watcher, external id) - already recorded
                }
            }
            if (warnings.length) status = "warn"
        } catch (err) {
            status = "error"
            errorText = String((err && err.message) || err).substring(0, 2000)
            stats.errors.push({ watcherId: watcherId, name: name, error: errorText })
            logActivity($app, owner, "signal", "watcher_error", name, { watcherId: watcherId, error: errorText }, "error")
        }

        try {
            cfg.set("last_checked_at", new Date().toISOString())
            cfg.set("last_status", status === "ok" ? "ok (" + local.discovered + " new, " + local.signals + " signals)" : status)
            cfg.set("last_error", errorText || warnings.slice(0, 5).join("; ").substring(0, 2000))
            $app.save(cfg)
        } catch (_) {
            $app.logger().warn("[shw] watcher status update failed", "watcher", watcherId)
        }
    }

    function runWatchers(ownerId) {
        const stats = { checked: 0, discovered: 0, matched: 0, signalsCreated: 0, errors: [] }
        if (!acquireLock(LOCK_KEY, LOCK_TTL_MS)) {
            return null
        }
        try {
            const deadline = Date.now() + RUN_BUDGET_MS
            let filter = "enabled = true && kind = 'http_board'"
            const params = {}
            if (ownerId) {
                filter += " && owner = {:o}"
                params.o = ownerId
            }
            const configs = $app.findRecordsByFilter("shw_watcher_configs", filter, "updated_at,id", 200, 0, params)
            for (const cfg of configs) {
                if (Date.now() > deadline) break
                processWatcher(cfg, stats, deadline)
            }
        } finally {
            releaseLock(LOCK_KEY)
        }
        return stats
    }

    // ---------------------------------------------------------------
    // cron entry point
    // ---------------------------------------------------------------
    if (isCron) {
        try {
            const stats = runWatchers("")
            if (stats && (stats.discovered || stats.errors.length)) {
                $app.logger().info("[shw] watchers tick", "checked", stats.checked, "discovered", stats.discovered, "signals", stats.signalsCreated, "errors", stats.errors.length)
            }
        } catch (err) {
            $app.logger().error("[shw] watchers tick failed", "error", String(err))
        }
        return
    }

    // ---------------------------------------------------------------
    // route entry point (users auth)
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

    function handleRun() {
        const stats = runWatchers(owner)
        if (!stats) {
            throw new ApiError(409, "A watcher run is already in progress. Try again shortly.")
        }
        return e.json(200, stats)
    }

    function handleListSignals() {
        const status = queryParam("status")
        if (status && SIGNAL_STATUSES.indexOf(status) === -1) {
            throw new BadRequestError("Invalid status.")
        }
        let limit = parseInt(queryParam("limit") || "100", 10)
        if (!isFinite(limit) || limit <= 0) limit = 100
        if (limit > 500) limit = 500
        let filter = "owner = {:o}"
        const params = { o: owner }
        if (status) {
            filter += " && status = {:s}"
            params.s = status
        }
        if (queryParam("due") === "1") {
            filter += " && deliver_at <= {:now}"
            params.now = new Date().toISOString().replace("T", " ")
        }
        const rows = $app.findRecordsByFilter("shw_signals", filter, "deliver_at,created_at,id", limit, 0, params)
        return e.json(200, { items: rows.map(signalDTO) })
    }

    function handleAck() {
        const body = readJSONBody(16 * 1024)
        const id = typeof body.id === "string" ? body.id.trim() : ""
        const next = typeof body.status === "string" ? body.status : ""
        if (!/^[A-Za-z0-9]{1,64}$/.test(id)) {
            throw new BadRequestError("Invalid id.")
        }
        if (["delivered", "done", "dismissed"].indexOf(next) === -1) {
            throw new BadRequestError("Status must be 'delivered', 'done' or 'dismissed'.")
        }
        const rec = findOne($app, "shw_signals", "id = {:id} && owner = {:o}", { id: id, o: owner })
        if (!rec) {
            throw new NotFoundError("Signal not found.")
        }
        const cur = rec.getString("status") || "pending"
        if (cur !== next) {
            if ((TRANSITIONS[cur] || []).indexOf(next) === -1) {
                throw new ApiError(409, "Cannot move a signal from '" + cur + "' to '" + next + "'.")
            }
            rec.set("status", next)
            $app.save(rec)
            logActivity($app, owner, "signal", "ack_" + next, rec.getString("title"), { signalId: id, from: cur, status: next }, "ok")
        }
        return e.json(200, signalDTO(rec))
    }

    function handleEmit() {
        const body = readJSONBody(256 * 1024)
        const signalType = typeof body.signalType === "string" ? body.signalType.trim() : ""
        if (!SIGNAL_TYPE_RE.test(signalType)) {
            throw new BadRequestError("Invalid signalType.")
        }
        if (body.title !== undefined && body.title !== null && typeof body.title !== "string") {
            throw new BadRequestError("Invalid title.")
        }
        let deliverAt = new Date().toISOString()
        if (body.deliverAt !== undefined && body.deliverAt !== null && body.deliverAt !== "") {
            const t = typeof body.deliverAt === "string" ? Date.parse(body.deliverAt) : NaN
            if (isNaN(t)) {
                throw new BadRequestError("Invalid deliverAt.")
            }
            deliverAt = new Date(t).toISOString()
        }
        let dedupeKey = typeof body.dedupeKey === "string" ? body.dedupeKey.trim() : ""
        if (!dedupeKey) {
            dedupeKey = "emit:" + signalType + ":" + $security.randomString(24)
        }
        if (!DEDUPE_RE.test(dedupeKey)) {
            throw new BadRequestError("Invalid dedupeKey.")
        }
        const payload = body.payload === undefined ? null : body.payload
        if (payload !== null && utf8Len(JSON.stringify(payload)) > 200 * 1024) {
            throw new BadRequestError("Field 'payload' is too large.")
        }
        const sig = createSignal($app, owner, signalType, body.title || "", payload, deliverAt, dedupeKey)
        if (!sig.duplicate) {
            logActivity($app, owner, "signal", "emit", body.title || signalType, { signalId: sig.record.id, signalType: signalType, deliverAt: deliverAt }, "ok")
        }
        return e.json(200, { signal: signalDTO(sig.record), duplicate: sig.duplicate })
    }

    const route = e.request.method + " " + e.request.url.path.replace(/\/+$/, "")
    switch (route) {
        case "POST /api/shw/watchers/run":
            return handleRun()
        case "GET /api/shw/signals":
            return handleListSignals()
        case "POST /api/shw/signals/ack":
            return handleAck()
        case "POST /api/shw/signals/emit":
            return handleEmit()
        default:
            throw new NotFoundError("Unknown SHW route.")
    }
}

onBootstrap((e) => {
    e.next()
    if (!String($os.getenv("SHW_WATCHER_ALLOWED_HOSTS") || "").trim()) {
        $app.logger().warn(
            "[shw] SHW_WATCHER_ALLOWED_HOSTS is not set: any signed-in user can point a watcher at any public host, " +
            "and DNS names or redirects that lead to private addresses cannot be blocked. Set it on shared servers.",
            "component", "shw_watchers",
        )
    }
})

cronAdd("shw_watchers_tick", "*/15 * * * *", __shwWatchersEngine)

routerAdd("POST", "/api/shw/watchers/run", __shwWatchersEngine, $apis.requireAuth("users"), $apis.bodyLimit(16 * 1024))
routerAdd("GET", "/api/shw/signals", __shwWatchersEngine, $apis.requireAuth("users"))
routerAdd("POST", "/api/shw/signals/ack", __shwWatchersEngine, $apis.requireAuth("users"), $apis.bodyLimit(16 * 1024))
routerAdd("POST", "/api/shw/signals/emit", __shwWatchersEngine, $apis.requireAuth("users"), $apis.bodyLimit(256 * 1024))
