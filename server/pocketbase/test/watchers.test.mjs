import test from "node:test"
import assert from "node:assert/strict"
import { jsvm } from "./helpers/jsvm.mjs"

function seed(vm, extra = {}) {
    return vm.app.seed("shw_watcher_configs", {
        owner: "alice", enabled: true, kind: "http_board", name: "board",
        endpoint_url: "https://board.example.org/list",
        headers_json: { Authorization: "secret", Cookie: "session", Bad: "a\nb" },
        match_keywords_json: ["release"],
        extra_json: { fetchDetail: true, format: "json", ...extra },
    })
}

for (const [url, same] of [
    ["/detail", true], ["https://other.example.org/detail", false],
    ["http://board.example.org/detail", false], ["https://board.example.org:444/detail", false],
]) {
    test("detail credentials limited to endpoint origin " + url, () => {
        const vm = jsvm("watchers")
        seed(vm)
        const feed = [{ id: "news", title: "announcement", url }]
        vm.http.reply(feed)
        vm.http.reply("<article>Release!</article>")
        const stats = vm.post("watchers/run")
        assert.deepEqual(stats.errors, [])
        assert.equal(stats.signalsCreated, 1)
        const [list, detail] = vm.http.calls
        assert.deepEqual(list.headers, { Authorization: "secret", Cookie: "session" })
        assert.deepEqual(detail.headers, same ? list.headers : {})
        vm.http.reply(feed)
        assert.equal(vm.post("watchers/run").discovered, 0)
        assert.equal(vm.http.calls.length, 3)
        assert.equal(vm.get("signals").items.length, 1)
    })
}

test("baseline and allowlist prevent detail fetches and unwanted signals", () => {
    const vm = jsvm("watchers", { SHW_WATCHER_ALLOWED_HOSTS: "board.example.org" })
    const cfg = seed(vm, { baselineFirstRun: true })
    vm.http.reply([{ id: "1", title: "release", url: "/item" }])
    vm.cron("shw_watchers_tick")
    assert.equal(vm.http.calls.length, 1)
    assert.equal(vm.app.findAllRecords("shw_watcher_items").length, 1)
    assert.equal(vm.get("signals").items.length, 0)
    cfg.set("endpoint_url", "https://other.example.org/")
    assert.equal(vm.post("watchers/run").errors.length, 1)
    assert.equal(vm.http.calls.length, 1)
    assert.equal(vm.post("watchers/run", {}, { owner: "bob" }).checked, 0)
})

test("signal deduplication, owner isolation and terminal transitions", () => {
    const vm = jsvm("watchers")
    const body = { signalType: "notice", title: "notice", dedupeKey: "same" }
    const { signal } = vm.post("signals/emit", body)
    assert.equal(vm.post("signals/emit", body).duplicate, true)
    assert.equal(vm.post("signals/emit", body, { owner: "bob" }).duplicate, false)
    const ack = { id: signal.id, status: "delivered" }
    assert.throws(() => vm.post("signals/ack", ack, { owner: "bob" }), { status: 404 })
    assert.equal(vm.post("signals/ack", ack).status, "delivered")
    assert.equal(vm.post("signals/ack", { ...ack, status: "done" }).status, "done")
    assert.throws(() => vm.post("signals/ack", ack), { status: 409 })
    assert.deepEqual(vm.get("signals?status=pending").items, [])
})

test("attachment probes and downloads stay credential-free on another origin", () => {
    const vm = jsvm("watchers")
    seed(vm, { fetchDetail: false })
    vm.http.reply([{ id: "1", title: "release", attachments: [
        "https://files.example.org/ok.pdf", "https://files.example.org/large.pdf",
    ] }])
    vm.http.reply("", 200, { "Content-Length": ["3"] })
    vm.http.reply("pdf")
    vm.http.reply("", 200, { "Content-Length": ["999999999"] })
    const result = vm.post("watchers/run")
    assert.deepEqual(result.errors, [])
    assert.deepEqual(vm.http.calls.map(c => c.method), ["GET", "HEAD", "GET", "HEAD"])
    for (const call of vm.http.calls.slice(1)) assert.deepEqual(call.headers, {})
    assert.equal(vm.os.files.size, 1)
    assert.equal(vm.app.findAllRecords("shw_s3_objects")[0].get("owner"), "alice")
})
