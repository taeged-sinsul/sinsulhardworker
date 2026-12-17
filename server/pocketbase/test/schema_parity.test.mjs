// node --test server/pocketbase/test
// The schema is defined twice: pb_migrations/*.js (CLI deploys) and
// pb_hooks/shw_schema.pb.js (web-console deploys). Both create collections
// only when missing, so a change made in one place silently diverges between
// servers. This test runs both against an in-memory fake app and compares.
import { test } from "node:test"
import assert from "node:assert/strict"
import { readFileSync, readdirSync } from "node:fs"
import { fileURLToPath } from "node:url"
import vm from "node:vm"

const root = fileURLToPath(new URL("..", import.meta.url))
const USERS_ID = "_pb_users_auth_"

function fakeApp() {
    const collections = new Map()
    collections.set("users", { id: USERS_ID, name: "users", createRule: "", fields: fieldList([]) })
    return {
        collections,
        findCollectionByNameOrId(n) {
            const c = collections.get(n)
            if (!c) throw new Error("sql: no rows in result set")
            return c
        },
        save(c) { collections.set(c.name, c) },
        delete(c) { collections.delete(c.name) },
        logger() { return { info() {}, warn() {}, error() {} } },
    }
}

function fieldList(fields) {
    const list = fields.map((f) => ({ ...f }))
    list.getByName = (n) => list.find((f) => f.name === n) || null
    list.add = (f) => { list.push({ ...f }) }
    return list
}

function globals(app) {
    const ups = []
    return {
        ups,
        ctx: {
            migrate: (up) => ups.push(up),
            Collection: function (def) { Object.assign(this, def); this.fields = fieldList(def.fields || []) },
            TextField: function (def) { Object.assign(this, { type: "text" }, def) },
            onBootstrap() {},
            routerAdd() {},
            $apis: { requireSuperuserAuth: () => null },
            $os: { args: ["pocketbase", "serve"], getenv: () => "" },
            $app: app,
            console: { log() {}, warn() {}, error() {} },
        },
    }
}

function normalize(app) {
    const out = {}
    for (const [name, c] of app.collections) {
        if (name === "users") continue
        const fields = {}
        for (const f of c.fields) {
            const { name: fname, ...rest } = f
            fields[fname] = JSON.parse(JSON.stringify(rest))
        }
        out[name] = {
            type: c.type,
            rules: ["listRule", "viewRule", "createRule", "updateRule", "deleteRule"].map((r) => c[r] === undefined ? null : c[r]),
            fields,
            indexes: [...(c.indexes || [])].sort(),
        }
    }
    return out
}

function viaMigrations() {
    const app = fakeApp()
    const g = globals(app)
    const ctx = vm.createContext(g.ctx)
    for (const f of readdirSync(root + "pb_migrations").filter((x) => x.endsWith(".js")).sort()) {
        vm.runInContext(readFileSync(root + "pb_migrations/" + f, "utf8"), ctx, { filename: f })
    }
    for (const up of g.ups) up(app)
    return app
}

function viaHook() {
    const app = fakeApp()
    const g = globals(app)
    const ctx = vm.createContext(g.ctx)
    vm.runInContext(readFileSync(root + "pb_hooks/shw_schema.pb.js", "utf8"), ctx, { filename: "shw_schema.pb.js" })
    let reply
    ctx.__shwSchemaEnsure({ app, request: {}, json: (status, body) => { reply = { status, body } } })
    assert.equal(reply.status, 200, JSON.stringify(reply.body))
    return app
}

test("migrations and shw_schema.pb.js create the same schema", () => {
    const a = viaMigrations()
    const b = viaHook()
    assert.equal(a.collections.get("users").createRule, null, "migrations must lock signup")
    assert.equal(b.collections.get("users").createRule, null, "schema hook must lock signup")
    const ma = normalize(a)
    const mb = normalize(b)
    assert.deepEqual(Object.keys(mb).sort(), Object.keys(ma).sort())
    for (const name of Object.keys(ma)) {
        assert.deepEqual(mb[name], ma[name], name)
    }
})
