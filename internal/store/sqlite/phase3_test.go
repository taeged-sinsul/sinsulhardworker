package sqlite

import (
	"bytes"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"sinsulhardworker/internal/domain"
)

func TestV4Migration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v3.db")
	db, err := sql.Open("sqlite", path)
	check(t, err)
	_, err = db.Exec(schema + v2 + v3 + `
 ALTER TABLE work_items ADD COLUMN signal_id TEXT NOT NULL DEFAULT '';
 INSERT INTO work_items(kind,title,received_at,due_at,remind_at) VALUES('one_off','existing',1,2,2);
 INSERT INTO settings(id,data) VALUES(1,'{"SyncEnabled":false}');
 CREATE TABLE activity_logs(id TEXT);`)
	check(t, err)
	s := &Store{db: db}
	if s.migrate() == nil || count(t, s, "PRAGMA user_version") != 3 || count(t, s, "SELECT count(*) FROM pragma_table_info('work_items') WHERE name='attachments_json'") != 0 {
		t.Fatal("partial v4 migration")
	}
	_, err = db.Exec("DROP TABLE activity_logs")
	check(t, err)
	check(t, db.Close())
	s, err = Open(path)
	check(t, err)
	defer s.Close()
	check(t, s.migrate())
	v, err := s.Settings()
	check(t, err)
	if count(t, s, "PRAGMA user_version") != 4 || v.SyncEnabled || !v.AutoUploadS3 || v.S3Bucket != "shw-archive" || v.FlowMode != "pocketbase" {
		t.Fatal(v)
	}
	i, err := s.Item(1)
	check(t, err)
	if i.Title != "existing" || i.SignalID != "" || len(i.AttachmentKeys) != 0 {
		t.Fatal(i)
	}
}

func TestSignalMaterialization(t *testing.T) {
	s := memoryStore(t)
	at := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	sig := domain.Signal{ID: "a", DedupeKey: "event", SignalType: "notice", Title: "Notice", PayloadJSON: `{"text":"detail"}`, TargetProject: "target", AttachmentKeys: []string{"doc"}, DeliverAt: at}
	_, err := s.db.Exec("CREATE TRIGGER block BEFORE INSERT ON sync_outbox BEGIN SELECT RAISE(ABORT,'blocked'); END")
	check(t, err)
	if _, _, err := s.UpsertSignalAndMaterialize(sig); err == nil || count(t, s, "SELECT count(*) FROM signals") != 0 || count(t, s, "SELECT count(*) FROM work_items") != 0 {
		t.Fatal("failed insert left data")
	}
	_, err = s.db.Exec("DROP TRIGGER block")
	check(t, err)
	item, ok, err := s.UpsertSignalAndMaterialize(sig)
	check(t, err)
	if !ok || item.Kind != domain.KindSignal || !item.RemindAt.Equal(at) || !item.DueAt.Equal(at) || item.SignalID != "a" || len(item.AttachmentKeys) != 1 {
		t.Fatal(item)
	}
	got, err := s.GetSignal("a")
	check(t, err)
	if got.WorkItemID == "" || got.PayloadJSON != sig.PayloadJSON || got.TargetProject != "target" || got.AttachmentKeys[0] != "doc" {
		t.Fatal(got)
	}
	ops, err := s.PendingOutbox(10)
	check(t, err)
	if len(ops) != 1 || ops[0].EntityUID != got.WorkItemID {
		t.Fatal(ops)
	}
	other := memoryStore(t)
	check(t, other.ApplyRemoteRecord(SyncRecord{EntityUID: ops[0].EntityUID, EntityType: ops[0].EntityType, Revision: 1, PayloadJSON: ops[0].PayloadJSON}))
	if restored, newItem, err := other.UpsertSignalAndMaterialize(sig); err != nil || newItem || restored.ID == 0 || len(restored.AttachmentKeys) != 1 {
		t.Fatal(restored, newItem, err)
	}
	check(t, s.Complete(item.ID, time.Now(), ""))
	sig.ID = "b"
	again, ok, err := s.UpsertSignalAndMaterialize(sig)
	check(t, err)
	if ok || !again.Completed || again.ID != item.ID || count(t, s, "SELECT count(*) FROM work_items") != 1 {
		t.Fatal(again)
	}
	check(t, s.DeleteItem(item.ID))
	if _, ok, err = s.UpsertSignalAndMaterialize(sig); ok || err != nil {
		t.Fatal("rearmed archived work", err)
	}
}

func TestManagedFileSync(t *testing.T) {
	s, other := memoryStore(t), memoryStore(t)
	rule, err := s.AddWorkflow(domain.Workflow{Title: "Daily", Trigger: "daily"})
	check(t, err)
	id, err := s.SaveManagedFile(domain.ManagedFile{Name: "Sheet", LogicalKey: "daily", LinkedRoutineID: rule, LocalPath: "private", S3Bucket: "archive", S3Key: "sheet.xlsx", Version: 1})
	check(t, err)
	f, err := s.GetManagedFile(id)
	check(t, err)
	f.LocalPath = "private2"
	_, err = s.SaveManagedFile(f)
	check(t, err)
	ops, err := s.PendingOutbox(10)
	check(t, err)
	if len(ops) != 2 || ops[1].EntityType != domain.EntityManagedFile || bytes.Contains(ops[1].PayloadJSON, []byte("private")) || !bytes.Contains(ops[1].PayloadJSON, []byte(ops[0].EntityUID)) {
		t.Fatal(ops)
	}
	_, err = other.AddWorkflow(domain.Workflow{Title: "Other", Trigger: "weekly"})
	check(t, err)
	for _, op := range ops {
		check(t, other.ApplyRemoteRecord(SyncRecord{EntityType: op.EntityType, EntityUID: op.EntityUID, Revision: 1, PayloadJSON: op.PayloadJSON}))
	}
	list, err := other.ListManagedFiles()
	check(t, err)
	if len(list) != 1 || list[0].LocalPath != "" || list[0].LinkedRoutineID == rule || list[0].LinkedRoutineID == 0 {
		t.Fatal(list)
	}
	check(t, s.MarkOutboxAcked([]string{ops[1].OpID}))
	rec := SyncRecord{EntityType: ops[1].EntityType, EntityUID: ops[1].EntityUID, Revision: 2, PayloadJSON: bytes.Replace(ops[1].PayloadJSON, []byte(`"version":1`), []byte(`"version":2,"local_path":"remote"`), 1)}
	check(t, s.ApplyRemoteRecord(rec))
	f, err = s.GetManagedFile(id)
	check(t, err)
	if f.Version != 2 || f.Revision != 2 || f.LocalPath != "private2" {
		t.Fatal(f)
	}
	check(t, s.DeleteManagedFile(id))
	ops, err = s.PendingOutbox(10)
	check(t, err)
	if len(ops) != 2 || ops[1].Op != "delete" || ops[1].BaseRevision != 2 {
		t.Fatal(ops)
	}
	rec.DeletedAt, rec.Revision = ops[1].DeletedAt, 3
	check(t, other.ApplyRemoteRecord(rec))
	if _, err = other.GetManagedFile(list[0].ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
}

func TestSignalAckSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acks.db")
	s, err := Open(path)
	check(t, err)
	sig := domain.Signal{ID: "a", DedupeKey: "a", SignalType: "notice", Title: "Notice", DeliverAt: time.Now()}
	_, _, err = s.UpsertSignalAndMaterialize(sig)
	check(t, err)
	check(t, s.QueueSignalAck("a", "done"))
	check(t, s.Close())
	s, err = Open(path)
	check(t, err)
	defer s.Close()
	check(t, s.ClearSignalAck("a", "dismissed"))
	acks, err := s.PendingSignalAcks()
	check(t, err)
	got, err := s.GetSignal("a")
	check(t, err)
	if len(acks) != 1 || acks[0] != (SignalAck{"a", "done"}) || got.Status != "done" {
		t.Fatal(acks, got)
	}
}

func TestConcurrentSignalDelivery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "signals.db")
	a, err := Open(path)
	check(t, err)
	defer a.Close()
	b, err := Open(path)
	check(t, err)
	defer b.Close()
	type result struct {
		item    domain.WorkItem
		created bool
		err     error
	}
	results := make(chan result, 2)
	sig := domain.Signal{ID: "event", DedupeKey: "event", SignalType: "notice", Title: "Notice", DeliverAt: time.Now()}
	for _, s := range []*Store{a, b} {
		go func() {
			item, created, err := s.UpsertSignalAndMaterialize(sig)
			results <- result{item, created, err}
		}()
	}
	first, second := <-results, <-results
	check(t, first.err)
	check(t, second.err)
	if first.created == second.created || first.item.ID != second.item.ID || count(t, a, "SELECT count(*) FROM sync_outbox") != 1 {
		t.Fatal(first, second)
	}
}

func TestActivityRing(t *testing.T) {
	s := memoryStore(t)
	_, err := s.db.Exec(`WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<?)
 INSERT INTO activity_logs SELECT x,'test','create','old','{}','ok','2000-01-01T00:00:00.000000000Z' FROM n`, activityCapacity)
	check(t, err)
	entry := domain.ActivityLog{ID: "latest", Category: "test", Title: "Latest"}
	check(t, s.AppendActivityLog(entry))
	check(t, s.AppendActivityLog(entry))
	logs, err := s.ListActivityLogs(1)
	check(t, err)
	if len(logs) != 1 || logs[0].Title != "Latest" || logs[0].CreatedAt.IsZero() || count(t, s, "SELECT count(*) FROM activity_logs") != activityCapacity || count(t, s, "SELECT count(*) FROM sync_outbox") != 0 {
		t.Fatal(logs)
	}
}

func TestManagedSnapshotPaths(t *testing.T) {
	s := memoryStore(t)
	id, err := s.SaveManagedFile(domain.ManagedFile{Name: "Book", LogicalKey: "book", LocalPath: "local-only"})
	check(t, err)
	_, err = s.SaveManagedFile(domain.ManagedFile{Name: "Removed", LogicalKey: "removed"})
	check(t, err)
	ops, err := s.PendingOutbox(10)
	check(t, err)
	rec := SyncRecord{EntityType: ops[0].EntityType, EntityUID: ops[0].EntityUID, Revision: 1, PayloadJSON: ops[0].PayloadJSON}
	check(t, s.ReplaceFromSnapshot([]SyncRecord{rec}, 1))
	f, err := s.GetManagedFile(id)
	check(t, err)
	if f.LocalPath != "local-only" || count(t, s, "SELECT count(*) FROM managed_files") != 1 {
		t.Fatal(f)
	}
	check(t, s.AppendActivityLog(domain.ActivityLog{Title: "local-only"}))
	dst := filepath.Join(t.TempDir(), "snapshot.db")
	check(t, s.CreateUploadSnapshot(dst))
	copy, err := Open(dst)
	check(t, err)
	defer copy.Close()
	f, err = copy.GetManagedFile(id)
	check(t, err)
	if f.LocalPath != "" || count(t, copy, "SELECT count(*) FROM activity_logs") != 0 {
		t.Fatal("snapshot contains local data")
	}
}
