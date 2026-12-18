import test from "node:test"
import assert from "node:assert/strict"
import { jsvm } from "./helpers/jsvm.mjs"

const ok = data => ({ response: { success: true, data } })
function setup() {
    const vm = jsvm("flow", { SHW_FLOW_API_KEY: "fallback", SHW_FLOW_API_BASE: "https://flow.example.org/api" })
    vm.app.seed("shw_user_keys", { owner: "alice", flow_api_key: "alice-key" })
    return vm
}

test("status hides credentials, owner projects paginate, deduplicate and refresh", () => {
    const vm = setup()
    const status = vm.get("flow/status")
    assert.equal(status.keySource, "user")
    assert.equal(vm.get("flow/status", { owner: "bob" }).keySource, "env")
    assert.equal(JSON.stringify(status).includes("alice-key"), false)
    vm.app.seed("shw_flow_projects", { owner: "bob", project_id: "p", title: "private" })
    vm.app.seed("shw_flow_projects", { owner: "alice", project_id: "old", title: "old" })
    vm.http.reply(ok({ projects: [{ id: "p", title: "one" }], hasNext: true, nextCursor: "2" }))
    vm.http.reply(ok({ projects: [{ id: "p" }, { id: "q", title: "two" }] }))
    const result = vm.get("flow/projects?refresh=1")
    assert.deepEqual(result.items.map(p => p.title), ["one", "two"])
    assert.deepEqual(vm.get("flow/projects"), result)
    assert.equal(vm.get("flow/projects", { owner: "bob" }).items[0].title, "private")
    assert.equal(vm.http.calls.length, 2)
    assert.match(vm.http.calls[1].url, /cursor=2/)
    assert.equal(vm.http.calls[0].headers["x-flow-api-key"], "alice-key")
})

test("cached messages are chronological, room-specific and scoped to owner", () => {
    const vm = setup()
    for (const owner of ["alice", "bob"]) {
        for (const room_id of ["a", "b"]) {
            for (const n of [1, 3, 2]) vm.app.seed("shw_flow_chats", {
                owner, room_id, contents: owner + room_id + n, registered_utc: "2026-04-0" + n,
            })
        }
    }
    const page = vm.get("flow/chats/a/messages?limit=2")
    assert.deepEqual(page.items.map(m => m.contents), ["alicea2", "alicea3"])
    assert.equal(vm.http.calls.length, 0)
    assert.throws(() => vm.get("flow/calendar?start=2026-05-02&end=2026-05-01"), { status: 400 })
})

test("manual sync populates all job states and reports upstream failures", () => {
    const vm = setup()
    for (const data of [{ projects: [{ id: "p" }] }, { calendars: [] }, { events: [] }, { rooms: [] }]) vm.http.reply(ok(data))
    const result = vm.post("flow/sync")
    assert.deepEqual(result.errors, [])
    assert.equal(result.projects, 1)
    assert.equal(vm.app.findAllRecords("shw_flow_sync_state").length, 3)
    assert.ok(vm.get("flow/status").lastProjectsSync)
    vm.http.reply({ invalid: true })
    for (let i = 0; i < 3; i++) vm.http.reply(ok([]))
    const failed = vm.post("flow/sync")
    assert.equal(failed.ok, false)
    assert.equal(failed.errors[0].code, "flow_invalid_envelope")
    assert.equal(vm.get("flow/projects").items[0].projectId, "p")
})

test("cron honors backoff, active locks and enrollment, prune removes stale events", () => {
    const vm = setup()
    vm.http.reply({}, 429, { "Retry-After": ["120"] })
    assert.equal(vm.cron("shw_flow_projects_sync").failed, 1)
    assert.equal(vm.cron("shw_flow_projects_sync").skipped, 1)
    assert.equal(vm.http.calls.length, 1)
    vm.app.seed("shw_watcher_locks", { lock_key: "flow_cron:chat", locked_until: new Date(Date.now() + 60000).toISOString() })
    assert.equal(vm.cron("shw_flow_chat_sync"), null)
    vm.http.reply(ok([]))
    vm.http.reply(ok([]))
    assert.equal(vm.cron("shw_flow_calendar_sync").ok, 1)
    for (const end_utc of ["2000-01-01", "2999-01-01"]) vm.app.seed("shw_flow_calendar", { owner: "alice", end_utc })
    assert.equal(vm.cron("shw_flow_prune").pruned.events, 1)
    assert.equal(vm.app.findAllRecords("shw_flow_calendar")[0].get("end_utc"), "2999-01-01")
})

test("publishing checks attachment ownership and replays the successful result", () => {
    const vm = setup()
    const body = { projectRef: "project1", title: "Release", body: "Ready",
        idempotencyKey: "publish-test-001", attachmentKeys: ["file"] }
    vm.app.seed("shw_s3_objects", { owner: "bob", bucket: "shw-archive", object_key: "file" })
    assert.throws(() => vm.post("flow/publish", body), { status: 400 })
    assert.equal(vm.http.calls.length, 0)
    body.attachmentKeys = []
    vm.http.reply(ok({ postId: "posted" }))
    assert.equal(vm.post("flow/publish", body).duplicate, false)
    const replay = vm.post("flow/publish", body)
    assert.equal(replay.duplicate, true)
    assert.equal(replay.externalId, "posted")
    assert.equal(vm.http.calls.length, 1)
})
