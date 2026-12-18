import test from "node:test"
import assert from "node:assert/strict"
import { jsvm } from "./helpers/jsvm.mjs"

import { createHash } from "node:crypto"

function upload(vm, key, { owner, form, size, content = "report" } = {}) {
    const bytes = Buffer.from(content)
    const file = { size: size ?? bytes.length, originalName: "report.md", reader: { open: () => ({ bytes, close() {} }) } }
    return vm.post("s3/upload", {}, { owner, form: { key, ...form }, files: [file] })
}

test("upload, replacement, owner-scoped list and safe download", () => {
    const vm = jsvm("s3")
    const key = "reports/one.md"
    const first = upload(vm, key)
    assert.equal(first.sha256, createHash("sha256").update("report").digest("hex"))
    assert.equal(upload(vm, key, { content: "second" }).id, first.id)
    assert.equal(vm.get("s3/list?prefix=reports/").items.length, 1)
    assert.equal(vm.get("s3/list?prefix=other").items.length, 0)
    const result = vm.get("s3/download?key=" + key)
    assert.equal(result.bytes.toString(), "second")
    assert.equal(result.headers.get("Cache-Control"), "private, no-store")
    assert.equal(result.headers.get("X-Content-Type-Options"), "nosniff")
    const other = { owner: "bob" }
    assert.deepEqual(vm.get("s3/list", other).items, [])
    assert.throws(() => vm.get("s3/download?key=" + key, other), { status: 404 })
    assert.throws(() => upload(vm, key, other), { status: 403 })
    assert.equal(vm.os.files.size, 1)
})

test("rejects invalid keys, foreign namespaces and malformed metadata", () => {
    const vm = jsvm("s3")
    for (const key of ["", "/absolute", "../up", "x/../y", ".hidden", "a//b", "a\\b", "a:b", "a".repeat(256)]) {
        assert.throws(() => upload(vm, key), { status: 400 })
    }
    assert.throws(() => upload(vm, "users/bob/file"), { status: 403 })
    for (const form of [{ bucket: "../bucket" }, { category: "bad" }, { entityUid: "/" }, { sha256: "bad" }]) {
        assert.throws(() => upload(vm, "file", { form }), { status: 400 })
    }
    assert.equal(vm.os.files.size, 0)
})

test("size, digest and bucket checks fail before commit and clean temporary files", () => {
    const vm = jsvm("s3")
    assert.throws(() => upload(vm, "file", { size: 50 * 1024 * 1024 + 1 }), { status: 413 })
    assert.throws(() => upload(vm, "file", { form: { sha256: "0".repeat(64) } }), { status: 400 })
    assert.throws(() => upload(vm, "file", { form: { bucket: "missing" } }), { status: 412 })
    assert.equal(vm.os.files.size, 0)
    assert.equal(vm.app.rows.length, 0)
    vm.os.files.set("/data/buckets/shw-archive/file", Buffer.from("external"))
    assert.throws(() => upload(vm, "file"), { status: 409 })
})
