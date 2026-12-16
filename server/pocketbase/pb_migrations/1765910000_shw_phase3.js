/// <reference path="../pb_data/types.d.ts" />

// SinsulHardWorker (SHW) - Phase 2.5 / Phase 3 schema (PocketBase v0.40.x JSVM).
//
// Adds:
//   shw_activity_logs    - tamper-evident activity log (hook-written, owner-readable)
//   shw_s3_objects       - metadata index of files stored in the built-in S3 buckets
//   shw_watcher_configs  - user-configured generic watchers (owner CRUD)
//   shw_watcher_items    - discovered watcher items, dedupe per (owner, watcher, external id)
//   shw_watcher_locks    - cron/manual run locks (hook-only)
//   shw_managed_files    - logical file registry backed by S3 objects (owner CRUD)
//   shw_user_keys.flow_api_key (hidden) - optional per-user Flow API key
//
// Idempotent in BOTH directions:
//   up   - creates only the collections/fields that are missing.
//   down - deletes only the collections/fields that still exist.
// Files already written into <pb_data>/buckets/... are never touched by down.
migrate((app) => {
    const users = app.findCollectionByNameOrId("users")

    const OWNER_READ = "@request.auth.id != '' && owner = @request.auth.id"
    const OWNER_CREATE = "@request.auth.id != '' && @request.auth.collectionName = 'users' && owner = @request.auth.id"
    const OWNER_UPDATE = "@request.auth.id != '' && owner = @request.auth.id && (@request.body.owner:isset = false || @request.body.owner = @request.auth.id)"

    const ID_MAX = 128
    const JSON_MAX = 1024 * 1024 // 1 MiB

    const ownerField = () => ({
        name: "owner",
        type: "relation",
        required: true,
        collectionId: users.id,
        cascadeDelete: true,
        minSelect: 0,
        maxSelect: 1,
    })
    const text = (name, max, required, extra) => Object.assign({ name: name, type: "text", required: !!required, max: max }, extra || {})
    const num = (name, onlyInt) => ({ name: name, type: "number", required: false, onlyInt: onlyInt !== false, min: 0 })
    const bool = (name) => ({ name: name, type: "bool", required: false })
    const date = (name) => ({ name: name, type: "date", required: false })
    const json = (name) => ({ name: name, type: "json", required: false, maxSize: JSON_MAX })
    const select = (name, values, required) => ({ name: name, type: "select", required: !!required, maxSelect: 1, values: values })
    const createdAt = () => ({ name: "created_at", type: "autodate", onCreate: true, onUpdate: false })
    const updatedAt = () => ({ name: "updated_at", type: "autodate", onCreate: true, onUpdate: true })
    const sha256 = () => text("sha256", 64, false, { pattern: "^([a-f0-9]{64})?$" })

    const definitions = [
        {
            name: "shw_activity_logs",
            listRule: OWNER_READ,
            viewRule: OWNER_READ,
            createRule: null,
            updateRule: null,
            deleteRule: null,
            fields: [
                ownerField(),
                select("category", ["alarm", "journal", "report", "s3", "sync", "signal", "flow", "system"], true),
                text("action", 64, true),
                text("title", 500, false),
                json("detail_json"),
                select("status", ["ok", "warn", "error"], true),
                createdAt(),
            ],
            indexes: [
                "CREATE INDEX `idx_shw_activity_logs_owner_created` ON `shw_activity_logs` (`owner`, `created_at`)",
                "CREATE INDEX `idx_shw_activity_logs_owner_category` ON `shw_activity_logs` (`owner`, `category`, `action`)",
            ],
        },
        {
            name: "shw_s3_objects",
            listRule: OWNER_READ,
            viewRule: OWNER_READ,
            createRule: null,
            updateRule: null,
            deleteRule: null,
            fields: [
                ownerField(),
                text("bucket", 63, true),
                text("object_key", 1024, true),
                select("category", ["journal", "report", "managed_file", "attachment", "other"], true),
                text("filename", 255, false),
                text("content_type", 255, false),
                num("size_bytes"),
                sha256(),
                text("entity_uid", ID_MAX, false),
                createdAt(),
                updatedAt(),
            ],
            indexes: [
                "CREATE UNIQUE INDEX `idx_shw_s3_objects_owner_bucket_key` ON `shw_s3_objects` (`owner`, `bucket`, `object_key`)",
                "CREATE INDEX `idx_shw_s3_objects_bucket_key` ON `shw_s3_objects` (`bucket`, `object_key`)",
                "CREATE INDEX `idx_shw_s3_objects_owner_category` ON `shw_s3_objects` (`owner`, `category`)",
            ],
        },
        {
            name: "shw_watcher_configs",
            listRule: OWNER_READ,
            viewRule: OWNER_READ,
            createRule: OWNER_CREATE,
            updateRule: OWNER_UPDATE,
            deleteRule: OWNER_READ,
            fields: [
                ownerField(),
                text("name", 200, true),
                select("kind", ["http_board", "flow_calendar", "flow_tasks"], true),
                bool("enabled"),
                text("endpoint_url", 2048, false),
                text("method", 10, false),
                json("headers_json"),
                json("match_keywords_json"),
                select("deliver_mode", ["immediate", "next_morning"], false),
                text("deliver_time_kst", 5, false, { pattern: "^(([01][0-9]|2[0-3]):[0-5][0-9])?$" }),
                text("target_project_ref", 500, false),
                json("extra_json"),
                date("last_checked_at"),
                text("last_status", 64, false),
                text("last_error", 2000, false),
                createdAt(),
                updatedAt(),
            ],
            indexes: [
                "CREATE INDEX `idx_shw_watcher_configs_owner_enabled` ON `shw_watcher_configs` (`owner`, `enabled`, `kind`)",
            ],
        },
        {
            name: "shw_watcher_items",
            listRule: OWNER_READ,
            viewRule: OWNER_READ,
            createRule: null,
            updateRule: null,
            deleteRule: OWNER_READ,
            fields: [
                ownerField(),
                text("watcher_id", ID_MAX, true),
                text("external_id", 200, true),
                text("title", 500, false),
                text("source_url", 2048, false),
                text("content_hash", 64, false),
                bool("matched"),
                json("s3_keys_json"),
                text("signal_id", ID_MAX, false),
                { name: "discovered_at", type: "autodate", onCreate: true, onUpdate: false },
            ],
            indexes: [
                "CREATE UNIQUE INDEX `idx_shw_watcher_items_owner_watcher_ext` ON `shw_watcher_items` (`owner`, `watcher_id`, `external_id`)",
            ],
        },
        {
            name: "shw_watcher_locks",
            listRule: null,
            viewRule: null,
            createRule: null,
            updateRule: null,
            deleteRule: null,
            fields: [
                text("lock_key", 128, true),
                date("locked_until"),
                updatedAt(),
            ],
            indexes: [
                "CREATE UNIQUE INDEX `idx_shw_watcher_locks_key` ON `shw_watcher_locks` (`lock_key`)",
            ],
        },
        {
            name: "shw_managed_files",
            listRule: OWNER_READ,
            viewRule: OWNER_READ,
            createRule: OWNER_CREATE,
            updateRule: OWNER_UPDATE,
            deleteRule: OWNER_READ,
            fields: [
                ownerField(),
                text("name", 255, true),
                text("logical_key", 255, true),
                text("s3_bucket", 63, false),
                text("s3_key", 1024, false),
                text("local_hint", 1024, false),
                sha256(),
                num("version"),
                text("linked_routine_uid", ID_MAX, false),
                createdAt(),
                updatedAt(),
            ],
            indexes: [
                "CREATE UNIQUE INDEX `idx_shw_managed_files_owner_logical` ON `shw_managed_files` (`owner`, `logical_key`)",
            ],
        },
    ]

    for (const def of definitions) {
        let exists = false
        try {
            app.findCollectionByNameOrId(def.name)
            exists = true
        } catch (_) {
            exists = false
        }
        if (exists) {
            continue
        }
        app.save(new Collection(Object.assign({ type: "base", system: false }, def)))
    }

    // optional per-user Flow API key (hidden, superuser/hook only like the AI keys)
    let keys = null
    try {
        keys = app.findCollectionByNameOrId("shw_user_keys")
    } catch (_) {
        keys = null
    }
    if (keys && !keys.fields.getByName("flow_api_key")) {
        keys.fields.add(new TextField({ name: "flow_api_key", max: 2048, hidden: true, required: false }))
        app.save(keys)
    }
}, (app) => {
    let keys = null
    try {
        keys = app.findCollectionByNameOrId("shw_user_keys")
    } catch (_) {
        keys = null
    }
    if (keys && keys.fields.getByName("flow_api_key")) {
        keys.fields.removeByName("flow_api_key")
        app.save(keys)
    }

    const names = [
        "shw_managed_files",
        "shw_watcher_locks",
        "shw_watcher_items",
        "shw_watcher_configs",
        "shw_s3_objects",
        "shw_activity_logs",
    ]
    for (const name of names) {
        let collection = null
        try {
            collection = app.findCollectionByNameOrId(name)
        } catch (_) {
            collection = null
        }
        if (collection) {
            app.delete(collection)
        }
    }
})
