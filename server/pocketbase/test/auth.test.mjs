import test from "node:test"
import assert from "node:assert/strict"
import { jsvm } from "./helpers/jsvm.mjs"

for (const name of ["sync", "s3", "watchers", "flow"]) {
    test(name + " protects every private route with middleware and an independent users check", () => {
        const vm = jsvm(name)
        assert.ok(vm.routes.size)
        for (const [route, { guards }] of vm.routes) {
            const [method, url] = route.split(" ")
            const path = url.slice("/api/shw/".length).replace("{roomId}", "room")
            if (path === "health") {
                assert.equal(vm.get(path, { owner: null }).ok, true)
                continue
            }
            assert.ok(guards.some(g => g.auth === "users"), route)
            if (method !== "GET") assert.ok(guards.some(g => g.limit > 0), route)
            for (const opts of [{ owner: null }, { collection: "admins" }]) {
                assert.throws(() => vm.request(method, path, opts), { status: 401 }, route)
            }
        }
        assert.equal(vm.app.rows.length, 0)
        assert.equal(vm.http.calls.length, 0)
    })
}

test("schema initialization requires superuser middleware", () => {
    assert.equal(jsvm("schema").routes.get("POST /api/shw/admin/init-schema").guards[0].auth, "superuser")
})

test("bootstrap includes only the authenticated owner's templates and latest snapshot", () => {
    const vm = jsvm("sync")
    for (const owner of ["alice", "bob"]) {
        vm.app.seed("shw_templates", { owner, name: owner })
        vm.app.seed("shw_device_snapshots", { owner, file: owner })
    }
    const result = vm.get("bootstrap?deviceId=pc")
    assert.deepEqual(result.templates.map(t => t.name), ["alice"])
    assert.equal(result.latestSnapshot.file, "alice")
    assert.equal(vm.app.findAllRecords("shw_devices")[0].get("owner"), "alice")
})
