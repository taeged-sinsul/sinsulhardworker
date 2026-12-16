DROP INDEX pending;
ALTER TABLE work_items RENAME COLUMN received TO received_at;
ALTER TABLE work_items RENAME COLUMN due TO due_at;
ALTER TABLE work_items RENAME COLUMN alarm TO remind_at;
ALTER TABLE work_items ADD COLUMN occurrence_date TEXT;
ALTER TABLE work_items ADD COLUMN snoozed_until INTEGER;
ALTER TABLE work_items ADD COLUMN acknowledged_at INTEGER;
ALTER TABLE work_items ADD COLUMN status TEXT NOT NULL DEFAULT 'pending'
 CHECK(status IN ('pending','snoozed','done','skipped'));
UPDATE work_items SET status=CASE
 WHEN completed_at IS NOT NULL THEN 'done'
 WHEN remind_at<>due_at THEN 'snoozed' ELSE 'pending' END,
 snoozed_until=CASE WHEN completed_at IS NULL AND remind_at<>due_at THEN remind_at END,
 remind_at=due_at;

-- Phase 0 allowed multiple instances per day. Keep them all, assigning
-- the occurrence key to one live instance in preference to an archived one.
WITH ranked AS (
 SELECT id, date(due_at/1000.0,'unixepoch','localtime') AS day,
 row_number() OVER (PARTITION BY workflow_id,date(due_at/1000.0,'unixepoch','localtime')
 ORDER BY deleted_at IS NOT NULL,id) AS n FROM work_items WHERE kind='routine'
)
UPDATE work_items SET occurrence_date=ranked.day FROM ranked WHERE work_items.id=ranked.id AND n=1;
CREATE UNIQUE INDEX occurrence ON work_items(workflow_id,occurrence_date) WHERE workflow_id != '';
CREATE INDEX pending ON work_items(coalesce(snoozed_until,remind_at))
 WHERE deleted_at IS NULL AND status IN ('pending','snoozed') AND acknowledged_at IS NULL;

CREATE TABLE daily_notes (
 date TEXT PRIMARY KEY, raw_text TEXT NOT NULL, revision INTEGER NOT NULL, updated_at INTEGER NOT NULL
);
CREATE TABLE daily_drafts (
 date TEXT PRIMARY KEY, personal_markdown TEXT NOT NULL, company_report_json TEXT NOT NULL,
 status TEXT NOT NULL, updated_at INTEGER NOT NULL
);
-- A rule extends a workflow, sharing its key with Phase 0 and work_items.
CREATE TABLE routine_rules (
 id INTEGER PRIMARY KEY REFERENCES workflows(id),
 weekday_mask INTEGER NOT NULL CHECK(weekday_mask BETWEEN 0 AND 127),
 time_hhmm TEXT NOT NULL, pre_alert_min INTEGER NOT NULL CHECK(pre_alert_min BETWEEN 0 AND 1439),
 category TEXT NOT NULL, checklist TEXT NOT NULL, context_note TEXT NOT NULL, link_or_path TEXT NOT NULL,
 enabled INTEGER NOT NULL, timezone TEXT NOT NULL, revision INTEGER NOT NULL, updated_at INTEGER NOT NULL
);
CREATE TABLE long_term_tasks (
 id INTEGER PRIMARY KEY AUTOINCREMENT, title TEXT NOT NULL CHECK(length(trim(title))>0),
 start_date TEXT NOT NULL, due_date TEXT NOT NULL, current_status TEXT NOT NULL,
 next_action TEXT NOT NULL, follow_up TEXT NOT NULL, state TEXT NOT NULL,
 updated_at INTEGER NOT NULL, deleted_at INTEGER
);
CREATE TABLE overtime_entries (
 id INTEGER PRIMARY KEY AUTOINCREMENT, work_date TEXT NOT NULL, scheduled_end INTEGER, actual_end INTEGER,
 excluded_minutes INTEGER NOT NULL CHECK(excluded_minutes>=0),
 confirmed_minutes INTEGER NOT NULL CHECK(confirmed_minutes>=0),
 uncertain INTEGER NOT NULL, note TEXT NOT NULL, updated_at INTEGER NOT NULL
);
CREATE TABLE report_exports (
 id INTEGER PRIMARY KEY AUTOINCREMENT, work_date TEXT NOT NULL, output_dir TEXT NOT NULL,
 personal_path TEXT NOT NULL, company_path TEXT NOT NULL, personal_sha256 TEXT NOT NULL,
 company_sha256 TEXT NOT NULL, created_at INTEGER NOT NULL
);
CREATE TABLE settings (id INTEGER PRIMARY KEY CHECK(id=1), data TEXT NOT NULL);
CREATE TABLE secrets (name TEXT PRIMARY KEY, dpapi_blob BLOB NOT NULL CHECK(length(dpapi_blob)>0));
PRAGMA user_version=2;
