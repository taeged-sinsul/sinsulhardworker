/// <reference path="../pb_data/types.d.ts" />

// SinsulHardWorker (SHW) - initial PocketBase schema (PocketBase v0.40.x JSVM).
//
// Idempotent: every collection is created only when it does not exist yet,
// so re-running (or applying on top of a partially created schema) is safe.
//
// Access model:
//   - Every collection is owner-scoped ("owner" relation -> users).
//   - Sync tables (shw_records, shw_sync_changes, shw_sync_ops, shw_devices,
//     shw_signals create) are written ONLY by pb_hooks/shw_sync.pb.js
//     (create/update/delete rules = null => superuser/hook only).
//   - shw_user_keys has ALL rules = null: raw API keys are reachable only
//     through the authenticated /api/shw/* hook routes.
//   - Binary blobs (templates, attachments, DB snapshots) live in
//     protected file fields and are downloaded with a short-lived
//     file token (POST /api/files/token).
migrate((app) => {
    const users = app.findCollectionByNameOrId("users")
    users.createRule = null
    app.save(users)

    const OWNER_READ = "@request.auth.id != '' && owner = @request.auth.id"
    const OWNER_CREATE = "@request.auth.id != '' && @request.auth.collectionName = 'users' && owner = @request.auth.id"
    const OWNER_UPDATE = "@request.auth.id != '' && owner = @request.auth.id && (@request.body.owner:isset = false || @request.body.owner = @request.auth.id)"

    const ID_MAX = 128
    const JSON_MAX = 2 * 1024 * 1024 // 2 MiB per synced payload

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
    const int = (name, required) => ({ name: name, type: "number", required: !!required, onlyInt: true, min: 0 })
    const date = (name) => ({ name: name, type: "date", required: false })
    const json = (name) => ({ name: name, type: "json", required: false, maxSize: JSON_MAX })
    const createdAt = () => ({ name: "created_at", type: "autodate", onCreate: true, onUpdate: false })
    const updatedAt = () => ({ name: "updated_at", type: "autodate", onCreate: true, onUpdate: true })
    const protectedFile = (maxSize) => ({
        name: "file",
        type: "file",
        required: true,
        protected: true,
        maxSelect: 1,
        maxSize: maxSize,
        mimeTypes: [],
        thumbs: [],
    })
    const sha256 = () => text("sha256", 64, false, { pattern: "^([a-f0-9]{64})?$" })

    const definitions = [
        {
            name: "shw_devices",
            listRule: OWNER_READ,
            viewRule: OWNER_READ,
            createRule: null,
            updateRule: null,
            deleteRule: null,
            fields: [
                ownerField(),
                text("device_id", ID_MAX, true),
                text("name", 200, false),
                text("app_version", 64, false),
                date("last_seen_at"),
                createdAt(),
                updatedAt(),
            ],
            indexes: [
                "CREATE UNIQUE INDEX `idx_shw_devices_owner_device` ON `shw_devices` (`owner`, `device_id`)",
            ],
        },
        {
            name: "shw_records",
            listRule: OWNER_READ,
            viewRule: OWNER_READ,
            createRule: null,
            updateRule: null,
            deleteRule: null,
            fields: [
                ownerField(),
                text("entity_type", 64, true),
                text("uid", ID_MAX, true),
                int("revision", false),
                date("deleted_at"),
                json("payload_json"),
                createdAt(),
                updatedAt(),
            ],
            indexes: [
                "CREATE UNIQUE INDEX `idx_shw_records_owner_type_uid` ON `shw_records` (`owner`, `entity_type`, `uid`)",
                "CREATE INDEX `idx_shw_records_owner_deleted` ON `shw_records` (`owner`, `deleted_at`)",
            ],
        },
        {
            name: "shw_user_keys",
            listRule: null,
            viewRule: null,
            createRule: null,
            updateRule: null,
            deleteRule: null,
            fields: [
                ownerField(),
                text("openai_api_key", 2048, false, { hidden: true }),
                text("gemini_api_key", 2048, false, { hidden: true }),
                createdAt(),
                updatedAt(),
            ],
            indexes: [
                "CREATE UNIQUE INDEX `idx_shw_user_keys_owner` ON `shw_user_keys` (`owner`)",
            ],
        },
        {
            name: "shw_templates",
            listRule: OWNER_READ,
            viewRule: OWNER_READ,
            createRule: OWNER_CREATE,
            updateRule: OWNER_UPDATE,
            deleteRule: OWNER_READ,
            fields: [
                ownerField(),
                { name: "kind", type: "select", required: true, maxSelect: 1, values: ["personal_md", "company_xlsx"] },
                text("name", 200, true),
                sha256(),
                protectedFile(20971520), // 20 MiB
                createdAt(),
                updatedAt(),
            ],
            indexes: [
                "CREATE UNIQUE INDEX `idx_shw_templates_owner_kind_name` ON `shw_templates` (`owner`, `kind`, `name`)",
            ],
        },
        {
            name: "shw_attachments",
            listRule: OWNER_READ,
            viewRule: OWNER_READ,
            createRule: OWNER_CREATE,
            updateRule: OWNER_UPDATE,
            deleteRule: OWNER_READ,
            fields: [
                ownerField(),
                text("entity_uid", ID_MAX, true),
                text("filename", 255, false),
                sha256(),
                protectedFile(52428800), // 50 MiB
                createdAt(),
                updatedAt(),
            ],
            indexes: [
                "CREATE INDEX `idx_shw_attachments_owner_entity` ON `shw_attachments` (`owner`, `entity_uid`)",
            ],
        },
        {
            name: "shw_device_snapshots",
            listRule: OWNER_READ,
            viewRule: OWNER_READ,
            createRule: OWNER_CREATE,
            updateRule: null, // snapshots are immutable
            deleteRule: OWNER_READ,
            fields: [
                ownerField(),
                text("device_id", ID_MAX, true),
                sha256(),
                int("size_bytes", false),
                protectedFile(52428800), // 50 MiB
                createdAt(),
            ],
            indexes: [
                "CREATE INDEX `idx_shw_device_snapshots_owner_created` ON `shw_device_snapshots` (`owner`, `created_at`)",
                "CREATE INDEX `idx_shw_device_snapshots_owner_device` ON `shw_device_snapshots` (`owner`, `device_id`)",
            ],
        },
        {
            name: "shw_sync_changes",
            listRule: OWNER_READ,
            viewRule: OWNER_READ,
            createRule: null,
            updateRule: null,
            deleteRule: null,
            fields: [
                ownerField(),
                int("seq", true),
                text("device_id", ID_MAX, false),
                text("op_id", ID_MAX, false),
                text("entity_type", 64, true),
                text("uid", ID_MAX, true),
                { name: "op", type: "select", required: true, maxSelect: 1, values: ["upsert", "delete"] },
                int("revision", false),
                date("deleted_at"),
                json("payload_json"),
                createdAt(),
            ],
            indexes: [
                "CREATE UNIQUE INDEX `idx_shw_sync_changes_owner_seq` ON `shw_sync_changes` (`owner`, `seq`)",
                "CREATE INDEX `idx_shw_sync_changes_owner_entity` ON `shw_sync_changes` (`owner`, `entity_type`, `uid`)",
            ],
        },
        {
            name: "shw_sync_ops",
            listRule: OWNER_READ,
            viewRule: OWNER_READ,
            createRule: null,
            updateRule: null,
            deleteRule: null,
            fields: [
                ownerField(),
                text("device_id", ID_MAX, true),
                text("op_id", ID_MAX, true),
                int("seq", false),
                createdAt(),
            ],
            indexes: [
                "CREATE UNIQUE INDEX `idx_shw_sync_ops_owner_device_op` ON `shw_sync_ops` (`owner`, `device_id`, `op_id`)",
            ],
        },
        {
            name: "shw_signals",
            listRule: OWNER_READ,
            viewRule: OWNER_READ,
            createRule: null,
            // the desktop app may only move the status forward (ack/dismiss)
            updateRule: "@request.auth.id != '' && owner = @request.auth.id && @request.body.owner:isset = false && @request.body.dedupe_key:isset = false && @request.body.signal_type:isset = false",
            deleteRule: OWNER_READ,
            fields: [
                ownerField(),
                text("signal_type", 64, true),
                text("title", 500, false),
                json("payload_json"),
                date("deliver_at"),
                { name: "status", type: "select", required: true, maxSelect: 1, values: ["pending", "delivered", "done", "dismissed"] },
                text("dedupe_key", 200, true),
                createdAt(),
                updatedAt(),
            ],
            indexes: [
                "CREATE UNIQUE INDEX `idx_shw_signals_owner_dedupe` ON `shw_signals` (`owner`, `dedupe_key`)",
                "CREATE INDEX `idx_shw_signals_owner_status_deliver` ON `shw_signals` (`owner`, `status`, `deliver_at`)",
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

        const collection = new Collection(Object.assign({ type: "base", system: false }, def))
        app.save(collection)
    }
}, (app) => {
    const names = [
        "shw_signals",
        "shw_sync_ops",
        "shw_sync_changes",
        "shw_device_snapshots",
        "shw_attachments",
        "shw_templates",
        "shw_user_keys",
        "shw_records",
        "shw_devices",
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
