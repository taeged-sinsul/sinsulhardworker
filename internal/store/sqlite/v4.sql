CREATE TABLE managed_files (
 id INTEGER PRIMARY KEY AUTOINCREMENT, uid TEXT UNIQUE,
 name TEXT NOT NULL CHECK(length(trim(name))>0), logical_key TEXT NOT NULL CHECK(length(trim(logical_key))>0),
 s3_bucket TEXT NOT NULL, s3_key TEXT NOT NULL, local_path TEXT NOT NULL DEFAULT '',
 sha256 TEXT NOT NULL, version INTEGER NOT NULL CHECK(version>=0), linked_routine_uid TEXT NOT NULL DEFAULT '',
 revision INTEGER NOT NULL DEFAULT 1, updated_at INTEGER NOT NULL, deleted_at TEXT NOT NULL DEFAULT ''
);
CREATE TABLE signals (
 id TEXT PRIMARY KEY, dedupe_key TEXT NOT NULL UNIQUE, signal_type TEXT NOT NULL,
 title TEXT NOT NULL, payload_json TEXT NOT NULL CHECK(json_valid(payload_json)),
 source_url TEXT NOT NULL DEFAULT '', target_project TEXT NOT NULL DEFAULT '',
 attachment_keys TEXT NOT NULL DEFAULT '[]', deliver_at TEXT NOT NULL, status TEXT NOT NULL,
 work_item_id TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL
);
CREATE UNIQUE INDEX signal_alarm ON work_items(signal_id) WHERE signal_id<>'';
CREATE TABLE activity_logs (
 id TEXT PRIMARY KEY, category TEXT NOT NULL, action TEXT NOT NULL, title TEXT NOT NULL,
 detail_json TEXT NOT NULL CHECK(json_valid(detail_json)), status TEXT NOT NULL, created_at TEXT NOT NULL
);
CREATE INDEX activity_recent ON activity_logs(created_at);
PRAGMA user_version=4;
