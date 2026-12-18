export function fakeOS(env) {
    const files = new Map()
    const dirs = new Set(["/data/buckets/shw-archive"])
    return {
        files, dirs,
        getenv: key => env[key] ?? "",
        stat(path) {
            if (!files.has(path) && !dirs.has(path)) throw Error("file not found")
        },
        mkdirAll: path => dirs.add(path),
        writeFile: (path, bytes) => files.set(path, Buffer.from(bytes)),
        remove: path => files.delete(path),
        rename(from, to) {
            this.stat(from)
            files.set(to, files.get(from))
            files.delete(from)
        },
        openInRoot(root, key) {
            const path = root + "/" + key
            this.stat(path)
            return { bytes: files.get(path), close() {} }
        },
    }
}
