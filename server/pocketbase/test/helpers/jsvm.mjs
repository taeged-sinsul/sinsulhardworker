import { readFileSync } from "node:fs"
import { runInNewContext } from "node:vm"
import { randomBytes, createHash, createCipheriv, createDecipheriv } from "node:crypto"
import { FakeApp, Record } from "./fake_app.mjs"
import { fakeHTTP } from "./fake_http.mjs"
import { fakeOS } from "./fake_os.mjs"

class ApiError extends Error {
    constructor(status, message, data) {
        super(message)
        Object.assign(this, { status, data })
    }
}
const errorClass = status => class extends ApiError {
    constructor(message) { super(status, message) }
}

// Test binding only. Exercise sealing, corruption and key rotation without
// depending on the wire format used by a particular PocketBase build.
const security = {
    sha256: text => createHash("sha256").update(text).digest("hex"),
    randomString: n => randomBytes(n).toString("hex").slice(0, n),
    encrypt(bytes, key) {
        const nonce = randomBytes(12)
        const c = createCipheriv("aes-256-gcm", key, nonce)
        return Buffer.concat([nonce, c.update(bytes), c.final(), c.getAuthTag()]).toString("base64")
    },
    decrypt(text, key) {
        const bytes = Buffer.from(text, "base64")
        const c = createDecipheriv("aes-256-gcm", key, bytes.subarray(0, 12))
        c.setAuthTag(bytes.subarray(-16))
        return Buffer.concat([c.update(bytes.subarray(12, -16)), c.final()]).toString()
    },
}

function toBytes(value, limit) {
    const raw = value?.bytes ?? value
    const bytes = Buffer.isBuffer(raw) ? raw : Buffer.from(typeof raw === "string" ? raw : JSON.stringify(raw))
    return bytes.subarray(0, limit)
}

export function jsvm(name, env = {}) {
    const app = new FakeApp(), http = fakeHTTP(), os = fakeOS(env)
    const routes = new Map(), jobs = new Map(), created = new Map(), boot = []
    const source = new URL("../../pb_hooks/shw_" + name + ".pb.js", import.meta.url)
    const bindings = {
        $app: app, $http: http, $os: os, $security: security,
        Record, ApiError, toBytes, toString: (v, limit) => toBytes(v, limit).toString(),
        DynamicModel: class { constructor(obj) { Object.assign(this, obj) } },
        DateTime: class { toString() { return new Date().toISOString() } },
        BadRequestError: errorClass(400), UnauthorizedError: errorClass(401),
        ForbiddenError: errorClass(403), NotFoundError: errorClass(404),
        InternalServerError: errorClass(500),
    }
    runInNewContext(readFileSync(source, "utf8"), {
        ...bindings,
        $apis: { requireAuth: auth => ({ auth }), requireSuperuserAuth: () => ({ auth: "superuser" }), bodyLimit: limit => ({ limit }) },
        routerAdd: (method, path, fn, ...guards) => routes.set(method + " " + path, { fn, guards }),
        cronAdd: (id, schedule, fn) => jobs.set(id, fn),
        onBootstrap: fn => boot.push(fn),
        onRecordAfterCreateSuccess: (fn, table) => created.set(table, fn),
    }, { filename: source.pathname })

    // PocketBase recompiles callbacks independently without module closures.
    function invoke(fn, event) {
        return runInNewContext("(" + fn.toString() + ")(event)", { ...bindings, event },
            { filename: source.pathname, timeout: 5000 })
    }
    function request(method, path, opts = {}) {
        const { owner = "alice", collection = "users", body = {}, form = {}, files = [] } = opts
        const url = new URL("/api/shw/" + path, "https://local.test")
        const route = routes.get(method + " " + url.pathname.replace(/chats\/[^/]+\/messages$/, "chats/{roomId}/messages"))
        if (!route) throw Error("Unregistered route " + path)
        const headers = new Map()
        const auth = owner ? { id: owner, collection: () => ({ name: collection }), email: () => owner + "@example.test" } : null
        // Invoke the inner handler even for unauthenticated users to test
        // defense in depth. Middleware registrations are checked separately.
        return invoke(route.fn, {
            auth, app,
            request: {
                method, url: { path: url.pathname, query: () => url.searchParams },
                pathValue: () => url.pathname.split("/").at(-2),
                body: opts.raw ?? JSON.stringify(body), formValue: key => form[key] ?? "",
            },
            response: { header: () => headers },
            findUploadedFiles: () => files,
            json: (status, data) => {
                if (status !== 200) throw new ApiError(status, data.message, data)
                return structuredClone(data)
            },
            stream: (status, type, file) => ({ status, type, headers, bytes: file.bytes }),
        })
    }
    return {
        app, env, http, os, routes, jobs, request,
        get: (path, opts) => request("GET", path, opts),
        post: (path, body, opts) => request("POST", path, { ...opts, body }),
        cron: id => invoke(jobs.get(id)),
        bootstrap: () => boot.forEach(fn => invoke(fn, { next() {}, app })),
        afterCreate: record => invoke(created.get(record.type.name), { next() {}, app, record }),
    }
}
