CREATE TABLE workflows (
 id INTEGER PRIMARY KEY,
 title TEXT NOT NULL CHECK(length(trim(title))>0),
 trigger TEXT NOT NULL CHECK(trigger IN ('daily','weekly','signal')),
 deleted_at INTEGER
);
CREATE TABLE work_items (
 id INTEGER PRIMARY KEY,
 workflow_id INTEGER REFERENCES workflows(id),
 kind TEXT NOT NULL CHECK(kind IN ('routine','one_off','signal')),
 title TEXT NOT NULL CHECK(length(trim(title))>0),
 received INTEGER NOT NULL,
 due INTEGER NOT NULL CHECK(due>=received),
 alarm INTEGER NOT NULL,
 completed_at INTEGER,
 deleted_at INTEGER,
 CHECK((kind='one_off') = (workflow_id IS NULL))
);
CREATE INDEX pending ON work_items(alarm) WHERE completed_at IS NULL AND deleted_at IS NULL;
CREATE TABLE journal (
 item_id INTEGER PRIMARY KEY REFERENCES work_items(id),
 recorded INTEGER NOT NULL,
 note TEXT NOT NULL
);
CREATE TABLE sync_outbox (
 id INTEGER PRIMARY KEY,
 entity TEXT NOT NULL,
 entity_id INTEGER NOT NULL,
 operation TEXT NOT NULL,
 created_at INTEGER NOT NULL
);
PRAGMA user_version=1;
