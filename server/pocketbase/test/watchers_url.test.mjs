// node --test server/pocketbase/test
// Runs the watcher URL guard from shw_watchers.pb.js outside PocketBase.
import { test } from "node:test"
import assert from "node:assert/strict"
import { readFileSync } from "node:fs"
import { fileURLToPath } from "node:url"

const src = readFileSync(fileURLToPath(new URL("../pb_hooks/shw_watchers.pb.js", import.meta.url)), "utf8")
const begin = src.indexOf("// BEGIN shw_url_guard")
const end = src.indexOf("// END shw_url_guard")
assert.ok(begin > 0 && end > begin, "shw_url_guard markers missing")
const guard = src.slice(begin, end)

function load(env = {}) {
    const $os = { getenv: (k) => env[k] || "" }
    return new Function("$os", guard + "\nreturn { checkUrl, hostProblem }")($os)
}

test("blocks private and disguised addresses", () => {
    const { checkUrl } = load()
    for (const url of [
        "http://127.0.0.1/", "http://localhost:8090/api", "http://LOCALHOST./", "http://10.1.2.3/",
        "http://169.254.169.254/latest/meta-data/", "http://2130706433/", "http://0x7f000001/",
        "http://0177.0.0.1/", "http://127.1/", "http://0/", "http://[::1]/", "http://[::ffff:127.0.0.1]/",
        "http://127.0.0.1.nip.io/", "http://a.sslip.io/", "http://db.internal/", "http://printer.local/",
        "http://intranet/", "http://example.com:99999/", "http://user@example.com/", "file:///etc/passwd",
        "http://example.com\\@127.0.0.1/", "http://224.0.0.1/",
    ]) {
        assert.throws(() => checkUrl(url), undefined, url)
    }
})

test("allows public hosts", () => {
    const { checkUrl } = load()
    for (const url of ["https://www.g2b.go.kr/board?id=1", "http://8.8.8.8/", "https://example.com:8443/a#b", "https://Example.COM./x"]) {
        assert.equal(checkUrl(url), url)
    }
})

test("SHW_WATCHER_ALLOWED_HOSTS limits hosts", () => {
    const { checkUrl } = load({ SHW_WATCHER_ALLOWED_HOSTS: "example.com, *.go.kr" })
    assert.ok(checkUrl("https://example.com/"))
    assert.ok(checkUrl("https://www.g2b.go.kr/"))
    assert.throws(() => checkUrl("https://go.kr/"))
    assert.throws(() => checkUrl("https://sub.example.com/"))
    assert.throws(() => checkUrl("https://evilgo.kr/"))
    assert.throws(() => checkUrl("https://127.0.0.1/"))
})

test("SHW_WATCHER_ALLOW_PRIVATE keeps the opt-out", () => {
    const { checkUrl } = load({ SHW_WATCHER_ALLOW_PRIVATE: "1" })
    assert.ok(checkUrl("http://10.0.0.5/board"))
    assert.ok(checkUrl("http://nas.local/"))
    assert.throws(() => checkUrl("http://2130706433/"))
})
