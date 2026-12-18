// Only the subset of PocketBase's query language used by the hooks.
// Reject unsupported filters instead of silently returning all rows.
export class Record {
    constructor(collection, fields = {}) {
        this.type = collection
        this.fields = structuredClone(fields)
        this.id = fields.id
    }
    get(k) { return k === "id" ? this.id : this.fields[k] }
    set(k, value) { this.fields[k] = value }
    getString(k) { return String(this.get(k) ?? "") }
    getInt(k) { return Number(this.get(k) || 0) }
    getBool(k) { return !!this.get(k) }
    getDateTime(k) {
        const v = this.getString(k)
        return { isZero: () => !v, string: () => v.replace("T", " ") }
    }
}

function predicate(expr, params) {
    const m = /^([\w.]+)\s*(!=|<=|>=|=|<|>|~)\s*(?:\{:(\w+)\}|'([^']*)'|(true|false))$/.exec(expr.trim())
    if (!m || (m[3] && !(m[3] in params))) throw Error("Unsupported filter " + expr)
    const [, key, op, param, literal, bool] = m
    const expected = param ? params[param] : literal ?? (bool === "true")
    return row => {
        const [field, child] = key.split(".")
        let v = row.get(field) ?? ""
        if (child) v = v?.[child]
        if (/_utc$|_at$/.test(key)) v = String(v).replace("T", " ")
        switch (op) {
            case "=": return v === expected
            case "!=": return v !== expected
            case "<=": return v <= expected
            case ">=": return v >= expected
            case ">": return v > expected
            case "<": return v < expected
            case "~": return v.startsWith(expected.replace(/%$/, ""))
        }
    }
}

export class FakeApp {
    rows = []
    serial = 0
    logs = []
    dataDir() { return "/data" }
    logger() {
        const log = (...args) => this.logs.push(args)
        return { info: log, warn: log, error: log }
    }
    findCollectionByNameOrId(name) { return { name } }
    seed(name, fields) {
        const row = new Record({ name }, fields)
        this.save(row)
        return row
    }
    save(row) {
        row.id ||= "r" + String(++this.serial).padStart(6, "0")
        if (!this.rows.includes(row)) this.rows.push(row)
    }
    delete(row) { this.rows = this.rows.filter(r => r !== row) }
    findAllRecords(name) { return this.rows.filter(r => r.type.name === name) }
    findFirstRecordByFilter(name, filter, params) {
        const [row] = this.findRecordsByFilter(name, filter, "", 1, 0, params)
        if (!row) throw Error("sql: no rows in result set")
        return row
    }
    findRecordsByFilter(name, filter, sort, limit, offset, params = {}) {
        const checks = filter ? filter.split("&&").map(e => predicate(e, params)) : []
        const rows = this.findAllRecords(name).filter(r => checks.every(test => test(r)))
        if (sort) rows.sort((a, b) => {
            for (const field of sort.split(",")) {
                const key = field.replace(/^-/, "")
                const x = a.get(key), y = b.get(key)
                if (x !== y) return (x < y ? -1 : 1) * (field.startsWith("-") ? -1 : 1)
            }
            return 0
        })
        return rows.slice(offset, limit ? offset + limit : undefined)
    }
    runInTransaction(fn) {
        const backup = this.rows.map(r => new Record(r.type, { ...r.fields, id: r.id }))
        try { return fn(this) }
        catch (err) { this.rows = backup; throw err }
    }
    db() {
        return { newQuery: sql => {
            if (!sql.includes("MAX([[seq]])") || !sql.includes("[[owner]] = {:owner}")) throw Error(sql)
            return { bind: ({ owner }) => ({ one: model => {
                model.maxSeq = Math.max(0, ...this.findAllRecords("shw_sync_changes")
                    .filter(r => r.get("owner") === owner).map(r => r.getInt("seq")))
            } }) }
        } }
    }
}
