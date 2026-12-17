/// <reference path="../pb_data/types.d.ts" />

// SinsulHardWorker (SHW) - v0.3.2 Flow cache schema (PocketBase v0.40.x JSVM).
//
// Adds 6 owner-scoped, hook-written cache collections used by the 24/7 Flow
// sync crons in pb_hooks/shw_flow.pb.js:
//   shw_flow_projects    - Flow projects            unique (owner, project_id)
//   shw_flow_calendars   - Flow calendar metadata   unique (owner, calendar_srno)
//   shw_flow_calendar    - Flow calendar events     unique (owner, ekey)  ekey = eventSrno + "_" + startRaw
//   shw_flow_chat_rooms  - Flow chat rooms          unique (owner, room_id)
//   shw_flow_chats       - Flow chat messages       unique (owner, message_id), index (owner, room_id, registered_utc)
//   shw_flow_sync_state  - per (owner, job) sync bookkeeping / 429-5xx backoff
//
// API rules: list/view = owner only; create/update/delete = null (hooks only).
// Short-lived Flow download URLs (url / attachUrl) are NEVER stored.
//
// Idempotent in BOTH directions:
//   up   - creates only the collections that are missing.
//   down - deletes only the collections that still exist.
// pb_hooks/shw_schema.pb.js creates the SAME collections (web-console install).
migrate((app) => {
    const users = app.findCollectionByNameOrId("users")

    const OWNER_READ = "@request.auth.id != '' && owner = @request.auth.id"
    const JSON_SMALL = 64 * 1024
    const JSON_MEDIUM = 256 * 1024

    const ownerField = () => ({
        name: "owner",
        type: "relation",
        required: true,
        collectionId: users.id,
        cascadeDelete: true,
        minSelect: 0,
        maxSelect: 1,
    })
    const text = (name, max, required) => ({ name: name, type: "text", required: !!required, max: max })
    const int = (name) => ({ name: name, type: "number", required: false, onlyInt: true, min: 0 })
    const bool = (name) => ({ name: name, type: "bool", required: false })
    const date = (name) => ({ name: name, type: "date", required: false })
    const json = (name, maxSize) => ({ name: name, type: "json", required: false, maxSize: maxSize })
    const cache = (name, fields, indexes) => ({
        name: name,
        listRule: OWNER_READ,
        viewRule: OWNER_READ,
        createRule: null,
        updateRule: null,
        deleteRule: null,
        fields: [ownerField()].concat(fields),
        indexes: indexes,
    })

    const definitions = [
        cache("shw_flow_projects", [
            text("project_id", 128, true),
            text("title", 500, false),
            text("project_url", 2048, false),
            date("synced_at"),
        ], [
            "CREATE UNIQUE INDEX `idx_shw_flow_projects_owner_project` ON `shw_flow_projects` (`owner`, `project_id`)",
        ]),
        cache("shw_flow_calendars", [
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
        cache("shw_flow_calendar", [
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
            json("attendees_json", JSON_MEDIUM),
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
        cache("shw_flow_chat_rooms", [
            text("room_id", 128, true),
            text("title", 500, false),
            text("room_type", 64, false),
            text("project_id", 128, false),
            int("participant_count"),
            int("unread_count"),
            text("last_message", 2000, false),
            date("last_message_at"),
            date("synced_at"),
        ], [
            "CREATE UNIQUE INDEX `idx_shw_flow_chat_rooms_owner_room` ON `shw_flow_chat_rooms` (`owner`, `room_id`)",
            "CREATE INDEX `idx_shw_flow_chat_rooms_owner_last` ON `shw_flow_chat_rooms` (`owner`, `last_message_at`)",
        ]),
        cache("shw_flow_chats", [
            text("message_id", 128, true),
            text("room_id", 128, true),
            text("register_id", 128, false),
            text("register_name", 200, false),
            text("contents", 20000, false),
            date("registered_utc"),
            text("registered_raw", 32, false),
            json("attachments_json", JSON_SMALL),
        ], [
            "CREATE UNIQUE INDEX `idx_shw_flow_chats_owner_message` ON `shw_flow_chats` (`owner`, `message_id`)",
            "CREATE INDEX `idx_shw_flow_chats_owner_room_registered` ON `shw_flow_chats` (`owner`, `room_id`, `registered_utc`)",
        ]),
        cache("shw_flow_sync_state", [
            text("job", 32, true),
            date("last_ok"),
            text("last_error", 2000, false),
            date("backoff_until"),
            text("cursor", 2000, false),
        ], [
            "CREATE UNIQUE INDEX `idx_shw_flow_sync_state_owner_job` ON `shw_flow_sync_state` (`owner`, `job`)",
        ]),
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
}, (app) => {
    const names = [
        "shw_flow_sync_state",
        "shw_flow_chats",
        "shw_flow_chat_rooms",
        "shw_flow_calendar",
        "shw_flow_calendars",
        "shw_flow_projects",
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
