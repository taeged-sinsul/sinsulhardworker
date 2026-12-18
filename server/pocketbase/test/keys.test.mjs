import test from "node:test"
import assert from "node:assert/strict"
import { jsvm } from "./helpers/jsvm.mjs"

const env = () => ({ SHW_KEYS_ENC_KEY: "k".repeat(32), SHW_FLOW_API_KEY: "server-only" })
const save = (vm, body) => vm.request("PUT", "keys", { body })

test("keys are sealed, only returned to their owner and independently clearable", () => {
    const vm = jsvm("sync", env())
    const keys = { openai: "personal-openai", gemini: "personal-gemini", flow: "personal-flow" }
    const response = save(vm, keys)
    const row = vm.app.findAllRecords("shw_user_keys")[0]
    for (const [name, value] of Object.entries(keys)) {
        assert.match(row.get(name + "_api_key"), /^enc:v1:/)
        assert.ok(!JSON.stringify([row, response, vm.app.logs]).includes(value))
        assert.equal(vm.get("bootstrap").keys[name], value)
        assert.equal(vm.get("bootstrap", { owner: "bob" }).keys[name], "")
    }
    save(vm, { gemini: "", openai: null })
    assert.equal(vm.get("bootstrap").keys.gemini, "")
    assert.equal(vm.get("bootstrap").keys.openai, keys.openai)
    vm.env.SHW_KEYS_ENC_KEY = "z".repeat(32)
    assert.equal(vm.get("bootstrap").keys.openai, "")
})

test("startup migration seals legacy values exactly once", () => {
    const vm = jsvm("sync", env())
    const row = vm.app.seed("shw_user_keys", { owner: "alice", flow_api_key: "legacy" })
    vm.bootstrap()
    const sealed = row.get("flow_api_key")
    assert.match(sealed, /^enc:v1:/)
    vm.bootstrap()
    assert.equal(row.get("flow_api_key"), sealed)
    assert.equal(vm.get("bootstrap").keys.flow, "legacy")
})

test("no silent plaintext fallback or invalid keys", () => {
    const vm = jsvm("sync")
    assert.throws(() => save(vm, { openai: "key" }), { status: 503 })
    vm.env.SHW_KEYS_ENC_KEY = "short"
    assert.throws(() => save(vm, { gemini: "key" }), { status: 500 })
    for (const flow of ["bad\nkey", "x".repeat(513), 42]) {
        assert.throws(() => save(vm, { flow }), { status: 400 })
    }
    assert.equal(vm.app.rows.length, 0)
})
