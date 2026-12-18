import test from "node:test"
import assert from "node:assert/strict"
import { jsvm } from "./helpers/jsvm.mjs"

const change = { uid: "task1", opId: "op1", entityType: "work_item", op: "upsert", baseRevision: 0, payload: { title: "first" } }
const push = (vm, changes, owner) => vm.post("sync/push", { deviceId: "pc", changes }, { owner })

test("push, retry, conflict, rebase, paged pull and tombstone snapshot", () => {
    const vm = jsvm("sync")
    const first = push(vm, [change])
    assert.deepEqual(first.accepted, ["op1"])
    assert.equal(first.cursor, 1)
    const retry = push(vm, [change])
    assert.equal(retry.results[0].duplicate, true)
    assert.equal(retry.cursor, 1)
    const edit = { ...change, opId: "op2", payload: { title: "second" } }
    const conflict = push(vm, [edit])
    assert.deepEqual(conflict.accepted, [])
    assert.equal(conflict.conflicts[0].serverRevision, 1)
    assert.deepEqual(conflict.conflicts[0].serverPayload, change.payload)
    assert.equal(push(vm, [{ ...edit, baseRevision: 1 }]).results[0].revision, 2)
    const page = vm.get("sync/pull?limit=1")
    assert.equal(page.hasMore, true)
    assert.equal(page.latestCursor, 2)
    const next = vm.get("sync/pull?cursor=" + page.nextCursor)
    assert.equal(next.hasMore, false)
    assert.deepEqual(next.changes.map(c => c.payload), [edit.payload])
    assert.equal(vm.get("sync/snapshot/full").records[0].revision, 2)
    push(vm, [{ ...edit, opId: "delete", op: "delete", baseRevision: 2 }])
    assert.equal(vm.get("sync/pull?cursor=2").changes[0].op, "delete")
    assert.deepEqual(vm.get("sync/snapshot/full").records, [])
})

test("identical device, UID and operation IDs remain independent by owner", () => {
    const vm = jsvm("sync")
    push(vm, [change])
    assert.equal(vm.get("sync/pull", { owner: "bob" }).latestCursor, 0)
    const second = push(vm, [{ ...change, payload: { title: "bob" } }], "bob")
    assert.equal(second.results[0].duplicate, false)
    assert.equal(second.cursor, 1)
    assert.deepEqual(vm.get("sync/snapshot/full").records.map(r => r.payload), [change.payload])
})

test("invalid changes reject the entire batch, including oversized batches", () => {
    const vm = jsvm("sync")
    for (const invalid of [{ uid: "bad uid" }, { op: "drop" }, { baseRevision: -1 }, { entityType: "Invalid" }]) {
        assert.throws(() => push(vm, [change, { ...change, ...invalid }]), { status: 400 })
    }
    assert.throws(() => push(vm, Array(501).fill(change)), { status: 400 })
    assert.throws(() => vm.post("sync/push", {}, { raw: "{" }), { status: 400 })
    assert.equal(vm.app.rows.length, 0)
})

test("snapshot retention applies per device and owner", () => {
    const vm = jsvm("sync", { SHW_SNAPSHOT_KEEP: "1" })
    for (const [owner, device_id] of [["bob","pc"], ["alice","mobile"], ["alice","pc"], ["alice","pc"]]) {
        vm.afterCreate(vm.app.seed("shw_device_snapshots", { owner, device_id }))
    }
    assert.deepEqual(vm.app.rows.map(r => r.id), ["r000001", "r000002", "r000004"])
})
