CREATE TABLE sync_state (key TEXT PRIMARY KEY, value TEXT NOT NULL);
INSERT INTO sync_state VALUES ('device_id',lower(hex(randomblob(16)))),('pull_cursor','0'),
 ('last_sync_at',''),('last_sync_error',''),('user_id',''),('server_url',''),('hydrated','0');

-- v2 intents had no payload or stable identifier. Keep the historical log
-- intact and seed the new queue from complete, current rows in dependency order.
ALTER TABLE sync_outbox RENAME TO legacy_sync_outbox;
CREATE TABLE sync_outbox (
 op_id TEXT PRIMARY KEY, entity_type TEXT NOT NULL, entity_uid TEXT NOT NULL,
 op TEXT NOT NULL CHECK(op IN ('upsert','delete')), base_revision INTEGER NOT NULL DEFAULT 0,
 deleted_at TEXT NOT NULL DEFAULT '', payload_json TEXT NOT NULL CHECK(json_valid(payload_json)),
 created_at TEXT NOT NULL, sent_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX outbox_entity ON sync_outbox(entity_type,entity_uid);
CREATE INDEX unsent ON sync_outbox(entity_type,entity_uid) WHERE sent_at='';

-- Separate the last server revision from optimistic local revisions. Retain
-- tombstones here even for remote records that never existed on this device.
CREATE TABLE sync_versions (
 entity_type TEXT NOT NULL, entity_uid TEXT NOT NULL,
 revision INTEGER NOT NULL, deleted_at TEXT NOT NULL,
 PRIMARY KEY(entity_type,entity_uid)
);
CREATE TABLE daily_note_conflicts (
 date TEXT NOT NULL, raw_text TEXT NOT NULL, revision INTEGER NOT NULL,
 saved_at TEXT NOT NULL, UNIQUE(date,revision,raw_text)
);

DROP INDEX pending;
ALTER TABLE work_items RENAME COLUMN deleted_at TO archived_ms;
ALTER TABLE long_term_tasks RENAME COLUMN deleted_at TO archived_ms;
ALTER TABLE workflows ADD COLUMN uid TEXT;
CREATE UNIQUE INDEX workflows_uid ON workflows(uid);
ALTER TABLE work_items ADD COLUMN uid TEXT;
CREATE UNIQUE INDEX work_items_uid ON work_items(uid);
ALTER TABLE long_term_tasks ADD COLUMN uid TEXT;
CREATE UNIQUE INDEX long_term_tasks_uid ON long_term_tasks(uid);
ALTER TABLE overtime_entries ADD COLUMN uid TEXT;
CREATE UNIQUE INDEX overtime_entries_uid ON overtime_entries(uid);
ALTER TABLE report_exports ADD COLUMN uid TEXT;
CREATE UNIQUE INDEX report_exports_uid ON report_exports(uid);
ALTER TABLE work_items ADD COLUMN revision INTEGER NOT NULL DEFAULT 1;
ALTER TABLE long_term_tasks ADD COLUMN revision INTEGER NOT NULL DEFAULT 1;
ALTER TABLE overtime_entries ADD COLUMN revision INTEGER NOT NULL DEFAULT 1;
ALTER TABLE report_exports ADD COLUMN revision INTEGER NOT NULL DEFAULT 1;
ALTER TABLE daily_drafts ADD COLUMN revision INTEGER NOT NULL DEFAULT 1;
ALTER TABLE settings ADD COLUMN revision INTEGER NOT NULL DEFAULT 1;
-- A rename keeps the occurrence identity. A changed schedule creates a new one.
ALTER TABLE routine_rules ADD COLUMN schedule_uid TEXT NOT NULL DEFAULT '';
ALTER TABLE routine_rules ADD COLUMN deleted_at TEXT NOT NULL DEFAULT '';
ALTER TABLE work_items ADD COLUMN deleted_at TEXT NOT NULL DEFAULT '';
ALTER TABLE long_term_tasks ADD COLUMN deleted_at TEXT NOT NULL DEFAULT '';
ALTER TABLE overtime_entries ADD COLUMN deleted_at TEXT NOT NULL DEFAULT '';
ALTER TABLE report_exports ADD COLUMN deleted_at TEXT NOT NULL DEFAULT '';
ALTER TABLE daily_drafts ADD COLUMN deleted_at TEXT NOT NULL DEFAULT '';
ALTER TABLE daily_notes ADD COLUMN deleted_at TEXT NOT NULL DEFAULT '';
ALTER TABLE settings ADD COLUMN deleted_at TEXT NOT NULL DEFAULT '';
UPDATE work_items SET deleted_at=strftime('%Y-%m-%dT%H:%M:%fZ',archived_ms/1000.0,'unixepoch') WHERE archived_ms IS NOT NULL;
ALTER TABLE work_items DROP COLUMN archived_ms;
UPDATE long_term_tasks SET deleted_at=strftime('%Y-%m-%dT%H:%M:%fZ',archived_ms/1000.0,'unixepoch') WHERE archived_ms IS NOT NULL;
ALTER TABLE long_term_tasks DROP COLUMN archived_ms;
UPDATE routine_rules SET deleted_at=strftime('%Y-%m-%dT%H:%M:%fZ',w.deleted_at/1000.0,'unixepoch')
 FROM workflows w WHERE w.id=routine_rules.id AND w.deleted_at IS NOT NULL;
CREATE INDEX pending ON work_items(coalesce(snoozed_until,remind_at))
 WHERE deleted_at='' AND status IN ('pending','snoozed') AND acknowledged_at IS NULL;
PRAGMA user_version=3;
