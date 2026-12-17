/// <reference path="../pb_data/types.d.ts" />

// SinsulHardWorker (SHW) - web-console-deployable schema initializer
// (PocketBase v0.40.x goja JSVM).
//
// This hook is the No-SSH alternative to
//   pb_migrations/1765900000_shw_init.js
//   pb_migrations/1765910000_shw_phase3.js
//   pb_migrations/1765920000_shw_flow_cache.js
// It creates the SAME 21 shw_* collections (fields, protected file fields,
// indexes, API rules), adds the hidden shw_user_keys.flow_api_key field and
// locks public signup (users.createRule = null). Upload it through the admin
// UI (/_/ -> Functions) like any other *.pb.js hook; no shell access needed.
//
// Two entrypoints run the SAME idempotent initializer (__shwSchemaEnsure):
//
// 1) onBootstrap  - automatic, on every start / "저장 및 반영" reload.
//    NOTE: the JSVM does NOT expose `onServe` at all. plugins/jsvm/binds.go
//    hooksBinds() has `excludeHooks := []string{"OnServe"}`, so a top-level
//    `onServe(...)` call throws "ReferenceError: onServe is not defined" while
//    the file loads; jsvm.go only prints that to stderr (color.Red, because
//    hooksWatch defaults to true) - nothing reaches the hooks console.
//    The handler calls e.next() FIRST, so the core bootstrap has opened the
//    DB + logger, run the system migrations and loaded the cached
//    collections/settings before any schema work. It is skipped for the
//    `migrate ...` CLI command (so `migrate down` never re-creates
//    collections). pb_migrations/*.js (if also deployed) run later in
//    `serve` and are idempotent too, so they simply see "already exists".
//    Errors are logged, never thrown, so a schema problem cannot block the
//    instance from starting.
//
// 2) POST /api/shw/admin/init-schema  (superusers only)
//    Manual 1-click run from the Functions console ("테스트 요청"); returns
//    JSON { ok, created, existing, updated, failed, total, details }.
//
// Output goes to console.log (Functions -> "출력", source=hooks) AND
// $app.logger().info/error (Logs page, filter: data.component = "shw_schema").
//
// Idempotent: every collection is created only when missing; existing
// collections are never modified (except adding flow_api_key to
// shw_user_keys when it is missing, exactly like the phase3 migration).
// Restarting/reloading the instance any number of times is a no-op after the
// first run.
//
// NOTE (removal): while this hook is enabled, deleted shw_* collections are
// re-created (empty) on the next start. Disable/delete this file first.
//
// IMPORTANT (PocketBase JSVM scoping): handlers are serialized (Function
// source text) and re-compiled in separate executor VMs (binds.go
// hooksBinds/wrapHandlerFunc), so every constant/helper lives INSIDE
// __shwSchemaEnsure - nothing from this file's top level is visible there.

function __shwSchemaEnsure(e) {
    const TAG = "[shw_schema]"
    // Keep public signup closed on every start (the desktop app only uses
    // accounts created by a superuser). Set to false to keep users.createRule
    // exactly as configured in the admin UI.
    const ENFORCE_USERS_CREATE_LOCK = true
    const EXPECTED_TOTAL = 21

    // RequestEvent (routerAdd) has .request; BootstrapEvent does not.
    const isRoute = !!(e && e.request)

    if (!isRoute) {
        // Finish the core bootstrap first (DB, logger, system migrations,
        // cached collections, settings). Its errors must propagate.
        e.next()

        let args = []
        try {
            args = $os.args || []
        } catch (_) {
            args = []
        }
        for (let i = 1; i < args.length; i++) {
            if (String(args[i]) === "migrate") {
                console.log(TAG + " skipped: `migrate` CLI command (the schema is only ensured for serve/reload).")
                return
            }
        }
    }

    const startedAt = Date.now()
    const app = (e && e.app) || $app
    const summary = { created: [], skipped: [], failed: [], updated: [], warnings: [], errors: {} }

    function logInfo(msg, attrs) {
        console.log(msg)
        try {
            const kv = ["component", "shw_schema"]
            for (const k of Object.keys(attrs || {})) {
                kv.push(k, attrs[k])
            }
            app.logger().info(msg, ...kv)
        } catch (_) {
            // logger unavailable - console output is enough
        }
    }

    function logError(msg) {
        console.error(msg)
        try {
            app.logger().error(msg, "component", "shw_schema")
        } catch (_) {
            // ignore
        }
    }

    function fail(name, err) {
        summary.failed.push(name)
        summary.errors[name] = errText(err)
    }

    function errText(err) {
        try {
            if (err && err.message) {
                return String(err.message)
            }
            return String(err)
        } catch (_) {
            return "unknown error"
        }
    }

    function findCollection(nameOrId) {
        try {
            return app.findCollectionByNameOrId(nameOrId)
        } catch (_) {
            return null
        }
    }

    function buildDefinitions(usersId) {
        const OWNER_READ = "@request.auth.id != '' && owner = @request.auth.id"
        const OWNER_CREATE = "@request.auth.id != '' && @request.auth.collectionName = 'users' && owner = @request.auth.id"
        const OWNER_UPDATE = "@request.auth.id != '' && owner = @request.auth.id && (@request.body.owner:isset = false || @request.body.owner = @request.auth.id)"

        const ID_MAX = 128
        const INIT_JSON_MAX = 2 * 1024 * 1024 // 2 MiB per synced payload (1765900000_shw_init.js)
        const PHASE3_JSON_MAX = 1024 * 1024 // 1 MiB (1765910000_shw_phase3.js)
        const FLOW_JSON_SMALL = 64 * 1024 // 1765920000_shw_flow_cache.js
        const FLOW_JSON_MEDIUM = 256 * 1024 // 1765920000_shw_flow_cache.js

        const ownerField = () => ({
            name: "owner",
            type: "relation",
            required: true,
            collectionId: usersId,
            cascadeDelete: true,
            minSelect: 0,
            maxSelect: 1,
        })
        const text = (name, max, required, extra) => Object.assign({ name: name, type: "text", required: !!required, max: max }, extra || {})
        const int = (name, required) => ({ name: name, type: "number", required: !!required, onlyInt: true, min: 0 })
        const num = (name, onlyInt) => ({ name: name, type: "number", required: false, onlyInt: onlyInt !== false, min: 0 })
        const bool = (name) => ({ name: name, type: "bool", required: false })
        const date = (name) => ({ name: name, type: "date", required: false })
        const initJson = (name) => ({ name: name, type: "json", required: false, maxSize: INIT_JSON_MAX })
        const phase3Json = (name) => ({ name: name, type: "json", required: false, maxSize: PHASE3_JSON_MAX })
        const select = (name, values, required) => ({ name: name, type: "select", required: !!required, maxSelect: 1, values: values })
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
        const flowInt = (name) => ({ name: name, type: "number", required: false, onlyInt: true, min: 0 })
        const flowJson = (name, maxSize) => ({ name: name, type: "json", required: false, maxSize: maxSize })
        // owner-readable, hook-written Flow cache collection
        const flowCache = (name, fields, indexes) => ({
            name: name,
            listRule: OWNER_READ,
            viewRule: OWNER_READ,
            createRule: null,
            updateRule: null,
            deleteRule: null,
            fields: [ownerField()].concat(fields),
            indexes: indexes,
        })

        return [
            // ---------------------------------------------------------------
            // 1765900000_shw_init.js (9 collections)
            // ---------------------------------------------------------------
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
                    initJson("payload_json"),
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
                    initJson("payload_json"),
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
                    initJson("payload_json"),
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

            // ---------------------------------------------------------------
            // 1765910000_shw_phase3.js (6 collections)
            // ---------------------------------------------------------------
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
                    phase3Json("detail_json"),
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
                    phase3Json("headers_json"),
                    phase3Json("match_keywords_json"),
                    select("deliver_mode", ["immediate", "next_morning"], false),
                    text("deliver_time_kst", 5, false, { pattern: "^(([01][0-9]|2[0-3]):[0-5][0-9])?$" }),
                    text("target_project_ref", 500, false),
                    phase3Json("extra_json"),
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
                    phase3Json("s3_keys_json"),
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

            // ---------------------------------------------------------------
            // 1765920000_shw_flow_cache.js (6 collections)
            // ---------------------------------------------------------------
            flowCache("shw_flow_projects", [
                text("project_id", 128, true),
                text("title", 500, false),
                text("project_url", 2048, false),
                date("synced_at"),
            ], [
                "CREATE UNIQUE INDEX `idx_shw_flow_projects_owner_project` ON `shw_flow_projects` (`owner`, `project_id`)",
            ]),
            flowCache("shw_flow_calendars", [
                text("calendar_srno", 64, true),
                text("calendar_name", 500, false),
                text("calendar_type", 64, false),
                text("calendar_role", 64, false),
                text("group_kind", 64, false),
                text("color", 32, false),
                text("colabo_srno", 64, false),
                date("synced_at"),
            ], [
                "CREATE UNIQUE INDEX `idx_shw_flow_calendars_owner_srno` ON `shw_flow_calendars` (`owner`, `calendar_srno`)",
            ]),
            flowCache("shw_flow_calendar", [
                text("ekey", 200, true),
                text("event_srno", 64, true),
                text("calendar_srno", 64, false),
                text("repeat_srno", 64, false),
                text("repeat_instance_id", 128, false),
                text("event_name", 1000, false),
                text("event_body", 20000, false),
                date("start_utc"),
                date("end_utc"),
                text("start_raw", 32, false),
                text("end_raw", 32, false),
                bool("all_day"),
                text("timezone", 64, false),
                text("location", 1000, false),
                flowJson("attendees_json", FLOW_JSON_MEDIUM),
                text("colabo_srno", 64, false),
                text("event_color", 32, false),
                text("list_hash", 64, false),
                date("detail_at"),
                date("seen_at"),
            ], [
                "CREATE UNIQUE INDEX `idx_shw_flow_calendar_owner_ekey` ON `shw_flow_calendar` (`owner`, `ekey`)",
                "CREATE INDEX `idx_shw_flow_calendar_owner_start` ON `shw_flow_calendar` (`owner`, `start_utc`)",
                "CREATE INDEX `idx_shw_flow_calendar_end` ON `shw_flow_calendar` (`end_utc`)",
            ]),
            flowCache("shw_flow_chat_rooms", [
                text("room_id", 128, true),
                text("title", 500, false),
                text("room_type", 64, false),
                text("project_id", 128, false),
                flowInt("participant_count"),
                flowInt("unread_count"),
                text("last_message", 2000, false),
                date("last_message_at"),
                date("synced_at"),
            ], [
                "CREATE UNIQUE INDEX `idx_shw_flow_chat_rooms_owner_room` ON `shw_flow_chat_rooms` (`owner`, `room_id`)",
                "CREATE INDEX `idx_shw_flow_chat_rooms_owner_last` ON `shw_flow_chat_rooms` (`owner`, `last_message_at`)",
            ]),
            flowCache("shw_flow_chats", [
                text("message_id", 128, true),
                text("room_id", 128, true),
                text("register_id", 128, false),
                text("register_name", 200, false),
                text("contents", 20000, false),
                date("registered_utc"),
                text("registered_raw", 32, false),
                flowJson("attachments_json", FLOW_JSON_SMALL),
            ], [
                "CREATE UNIQUE INDEX `idx_shw_flow_chats_owner_message` ON `shw_flow_chats` (`owner`, `message_id`)",
                "CREATE INDEX `idx_shw_flow_chats_owner_room_registered` ON `shw_flow_chats` (`owner`, `room_id`, `registered_utc`)",
            ]),
            flowCache("shw_flow_sync_state", [
                text("job", 32, true),
                date("last_ok"),
                text("last_error", 2000, false),
                date("backoff_until"),
                text("cursor", 2000, false),
            ], [
                "CREATE UNIQUE INDEX `idx_shw_flow_sync_state_owner_job` ON `shw_flow_sync_state` (`owner`, `job`)",
            ]),
        ]
    }

    function ensureSchema() {
        const users = findCollection("users")
        if (!users) {
            fail("users", "the 'users' auth collection was not found")
            logError(TAG + " ERROR: the 'users' auth collection was not found; nothing was created.")
            return
        }

        // 1) lock public signup (same as 1765900000_shw_init.js)
        if (ENFORCE_USERS_CREATE_LOCK) {
            const rule = users.createRule
            if (rule !== null && rule !== undefined) {
                try {
                    users.createRule = null
                    app.save(users)
                    summary.updated.push("users.createRule=null")
                    console.log(TAG + " locked public signup: users.createRule -> null (Superusers only)")
                } catch (err) {
                    fail("users.createRule", err)
                    logError(TAG + " ERROR: could not lock users.createRule: " + errText(err))
                }
            }
        }

        // 2) create the 21 shw_* collections (missing ones only)
        const definitions = buildDefinitions(users.id)
        for (let i = 0; i < definitions.length; i++) {
            const def = definitions[i]
            const existing = findCollection(def.name)
            if (existing) {
                summary.skipped.push(def.name)
                // drift report only - existing collections are never altered
                for (let j = 0; j < def.fields.length; j++) {
                    const fieldName = def.fields[j].name
                    let has = null
                    try {
                        has = existing.fields.getByName(fieldName)
                    } catch (_) {
                        has = null
                    }
                    if (!has) {
                        summary.warnings.push(def.name + "." + fieldName + " missing")
                    }
                }
                continue
            }
            try {
                app.save(new Collection(Object.assign({ type: "base", system: false }, def)))
                summary.created.push(def.name)
                console.log(TAG + " created collection " + def.name)
            } catch (err) {
                fail(def.name, err)
                logError(TAG + " ERROR: could not create " + def.name + ": " + errText(err))
            }
        }

        // 3) optional per-user Flow API key (same as 1765910000_shw_phase3.js)
        const keys = findCollection("shw_user_keys")
        if (keys && !keys.fields.getByName("flow_api_key")) {
            try {
                keys.fields.add(new TextField({ name: "flow_api_key", max: 2048, hidden: true, required: false }))
                app.save(keys)
                summary.updated.push("shw_user_keys.flow_api_key")
                console.log(TAG + " added hidden field shw_user_keys.flow_api_key")
            } catch (err) {
                fail("shw_user_keys.flow_api_key", err)
                logError(TAG + " ERROR: could not add shw_user_keys.flow_api_key: " + errText(err))
            }
        }
    }

    const mode = isRoute ? "route" : "bootstrap"
    console.log(TAG + " start (mode=" + mode + ")")

    try {
        ensureSchema()
    } catch (err) {
        fail("unexpected", err)
        logError(TAG + " ERROR: unexpected failure: " + errText(err))
    }

    const total = summary.created.length + summary.skipped.length
    const ok = summary.failed.length === 0 && total === EXPECTED_TOTAL
    let usersCreateRule = "unknown"
    try {
        const u = findCollection("users")
        usersCreateRule = u ? (u.createRule === null || u.createRule === undefined ? null : String(u.createRule)) : "missing"
    } catch (_) {
        // ignore
    }

    logInfo(
        TAG + " done: ok=" + ok +
        " created=" + summary.created.length +
        " existing=" + summary.skipped.length +
        " updated=" + summary.updated.length +
        " failed=" + summary.failed.length +
        " (shw_* collections present: " + total + "/" + EXPECTED_TOTAL + ")" +
        (summary.created.length ? " | created: " + summary.created.join(", ") : "") +
        (summary.updated.length ? " | updated: " + summary.updated.join(", ") : "") +
        (summary.failed.length ? " | FAILED: " + summary.failed.join(", ") : ""),
        {
            mode: mode,
            ok: ok,
            created: summary.created.length,
            existing: summary.skipped.length,
            updated: summary.updated.length,
            failed: summary.failed.length,
            total: total,
        }
    )
    if (summary.warnings.length) {
        console.warn(TAG + " WARN: existing collections differ from the SHW schema (left untouched): " + summary.warnings.join(", "))
    }
    if (ok && !summary.created.length && !summary.updated.length) {
        console.log(TAG + " schema already up to date.")
    }

    if (isRoute) {
        return e.json(ok ? 200 : 500, {
            ok: ok,
            created: summary.created,
            existing: summary.skipped,
            updated: summary.updated,
            failed: summary.failed,
            total: total,
            details: {
                expected: EXPECTED_TOTAL,
                mode: mode,
                usersCreateRule: usersCreateRule,
                errors: summary.errors,
                warnings: summary.warnings,
                durationMs: Date.now() - startedAt,
            },
        })
    }
}

// Automatic: every start / "저장 및 반영" (app.Restart -> new process -> Bootstrap).
onBootstrap(__shwSchemaEnsure)

// Manual: Functions console -> "테스트 요청" -> POST /api/shw/admin/init-schema
routerAdd("POST", "/api/shw/admin/init-schema", __shwSchemaEnsure, $apis.requireSuperuserAuth())
