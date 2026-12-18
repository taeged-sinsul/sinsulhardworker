package sqlite

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"sinsulhardworker/internal/domain"
)

func TestV3Migration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v2.db")
	db, err := sql.Open("sqlite", path)
	check(t, err)
	_, err = db.Exec(schema + v2 + `
 INSERT INTO daily_notes VALUES('2026-03-02','kept',7,7000);
 INSERT INTO work_items(kind,title,received_at,due_at,remind_at,deleted_at) VALUES('one_off','archived',1,2,2,1000);
 INSERT INTO sync_outbox VALUES(1,'daily_note','2026-03-02','upsert',7000);
 INSERT INTO secrets VALUES('example',x'0102');
 INSERT INTO settings VALUES(1,'{"OutputRootDir":"private","AuthorName":"owner"}');
 CREATE TABLE sync_versions (id INTEGER);`)
	check(t, err)
	s := &Store{db: db}
	if s.migrate() == nil || count(t, s, "PRAGMA user_version") != 2 || count(t, s, "SELECT count(*) FROM sync_outbox WHERE entity='daily_note'") != 1 {
		t.Fatal("partial migration")
	}
	_, err = db.Exec("DROP TABLE sync_versions")
	check(t, err)
	check(t, db.Close())
	s, err = Open(path)
	check(t, err)
	device, err := s.DeviceID()
	check(t, err)
	check(t, s.Close())
	s, err = Open(path)
	check(t, err)
	defer s.Close()
	v, err := s.Settings()
	check(t, err)
	if device == "" || v.DeviceID != device || !v.SyncEnabled || v.OutputRootDir != filepath.Join(filepath.Dir(path), "reports") || v.PocketBaseURL != domain.DefaultPocketBaseURL || count(t, s, "PRAGMA user_version") != 4 {
		t.Fatal(v)
	}
	n, err := s.DailyNote("2026-03-02")
	check(t, err)
	if n.Revision != 7 || n.RawText != "kept" || count(t, s, "SELECT count(*) FROM secrets") != 1 {
		t.Fatal(n)
	}
	ops, err := s.PendingOutbox(10)
	check(t, err)
	if len(ops) != 3 || ops[0].Op != "delete" || ops[0].DeletedAt == "" || bytes.Contains(ops[2].PayloadJSON, []byte("private")) {
		t.Fatal(ops)
	}
}

func TestTrayAndStartupSettingsStayLocal(t *testing.T) {
	s := memoryStore(t)
	check(t, s.UpdateSettings(func(v *domain.AppSettings) {
		v.TrayIcon, v.MinimizeToTray = false, false
		v.StartWithWindows, v.CloseToTray = true, true
	}))
	if n, err := s.PendingOutboxCount(); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	check(t, s.UpdateSettings(func(v *domain.AppSettings) { v.AuthorName = "writer" }))
	ops, err := s.PendingOutbox(10)
	check(t, err)
	if len(ops) != 1 || ops[0].EntityType != domain.EntityAppSettings {
		t.Fatal(ops)
	}
	var payload map[string]json.RawMessage
	check(t, json.Unmarshal(ops[0].PayloadJSON, &payload))
	for key := range payload {
		switch key {
		case "author_name", "hire_date", "day_count_mode", "company_today_col_d_mode", "ai_provider", "alarm_escalate_minutes":
		default:
			t.Errorf("local setting %q leaked into outbox", key)
		}
	}
	if string(payload["author_name"]) != `"writer"` {
		t.Fatal("shared setting missing from outbox")
	}
}

func TestSyncTransactions(t *testing.T) {
	s := memoryStore(t)
	empty, err := s.IsLocalDataEmpty()
	check(t, err)
	if !empty {
		t.Fatal("fresh database not empty")
	}
	v, err := s.Settings()
	check(t, err)
	v.PersonalTemplatePath = "private"
	v.StartWithWindows = true // non-default, local-only
	v.PocketBaseURL = "test.local/_/"
	check(t, s.SaveSettings(v))
	check(t, s.SaveSecret("example", []byte{1}))
	if n, err := s.PendingOutboxCount(); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	_, err = s.db.Exec("CREATE TRIGGER fail BEFORE INSERT ON sync_outbox BEGIN SELECT RAISE(ABORT,'failed'); END")
	check(t, err)
	v.AuthorName = "change"
	if s.SaveSettings(v) == nil || s.SaveDailyNote(domain.DailyNote{Date: "2026-04-01"}) == nil {
		t.Fatal("outbox failure ignored")
	}
	actual, err := s.Settings()
	check(t, err)
	if actual.AuthorName != "" || actual.PocketBaseURL != "https://test.local" || count(t, s, "SELECT count(*) FROM daily_notes") != 0 {
		t.Fatal(actual)
	}
}

func record(op OutboxOp) SyncRecord {
	return SyncRecord{op.EntityType, op.EntityUID, op.BaseRevision + 1, op.DeletedAt, op.PayloadJSON}
}

func TestRemoteRoundTrip(t *testing.T) {
	a, b := memoryStore(t), memoryStore(t)
	day := "2026-03-01"
	now := time.Now()
	rule := domain.RoutineRule{Name: "review", RecurrenceKind: "daily", TimeHHMM: "13:00", Enabled: true}
	id, err := a.SaveRoutineRule(rule)
	check(t, err)
	check(t, a.Materialize(domain.WorkItem{Title: "review", Kind: domain.Routine, WorkflowID: id, ReceivedAt: now, DueAt: now}))
	one, err := a.AddOneOff("task", "memo", now, now, true)
	check(t, err)
	check(t, a.Complete(one, now, "finished"))
	check(t, a.SaveDailyNote(domain.DailyNote{Date: day, RawText: "note"}))
	check(t, a.SaveDailyDraft(domain.DailyDraft{Date: day, PersonalMarkdown: "draft"}))
	task, err := a.SaveLongTermTask(domain.LongTermTask{Title: "task"})
	check(t, err)
	ot, err := a.SaveOvertimeEntry(domain.OvertimeEntry{WorkDate: day, Note: "extra"})
	check(t, err)
	report, err := a.SaveReportExportRecord(domain.ReportExportRecord{WorkDate: day, CompanySHA256: "hash", OutputDir: "private"})
	check(t, err)
	check(t, a.UpdateSettings(func(v *domain.AppSettings) { v.AuthorName = "writer"; v.OutputRootDir = "private" }))
	transfer := func() {
		ops, err := a.PendingOutbox(100)
		check(t, err)
		var ids []string
		for _, op := range ops {
			if bytes.Contains(op.PayloadJSON, []byte("private")) {
				t.Fatal("path leaked")
			}
			ids = append(ids, op.OpID)
			check(t, b.ApplyRemoteRecord(record(op)))
			check(t, b.ApplyRemoteRecord(record(op)))
		}
		check(t, a.MarkOutboxAcked(ids))
		if n, err := b.PendingOutboxCount(); err != nil || n != 0 {
			t.Fatal("echo", n, err)
		}
	}
	transfer()
	if empty, err := b.IsLocalDataEmpty(); err != nil || empty {
		t.Fatal(empty, err)
	}
	items, err := b.OneOffs()
	check(t, err)
	history, err := b.History(now)
	check(t, err)
	rules, err := b.RoutineRules()
	check(t, err)
	v, err := b.Settings()
	check(t, err)
	if len(items) != 1 || items[0].Note != "memo" || !items[0].Completed || len(history) != 1 || history[0].Note != "finished" || len(rules) != 1 || !rules[0].Enabled || v.AuthorName != "writer" {
		t.Fatal(items, history, rules, v)
	}
	check(t, a.DeleteRoutineRule(id))
	check(t, a.DeleteItem(one))
	check(t, a.DeleteDailyNote(day))
	check(t, a.DeleteDailyDraft(day))
	check(t, a.DeleteLongTermTask(task))
	check(t, a.DeleteOvertimeEntry(ot))
	check(t, a.DeleteReportExportRecord(report))
	transfer()
	for _, spec := range specs {
		if spec.table != "settings" && count(t, b, "SELECT count(*) FROM "+spec.table+" WHERE deleted_at=''") != 0 {
			t.Fatal(spec.table)
		}
	}
	if _, err = b.DailyNote(day); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
}

func TestRestoreAndConflict(t *testing.T) {
	s := memoryStore(t)
	day := "2026-03-05"
	check(t, s.UpdateSettings(func(v *domain.AppSettings) { v.OutputRootDir = "local"; v.CloseToTray = true }))
	check(t, s.SaveSecret("sample", []byte{2}))
	check(t, s.SaveDailyNote(domain.DailyNote{Date: day, RawText: "unsynced"}))
	r := SyncRecord{domain.EntityDailyNote, day, 4, "", []byte(`{"raw_text":"remote","updated_at":10}`)}
	check(t, s.ApplyRemoteRecord(r))
	if count(t, s, "SELECT count(*) FROM daily_note_conflicts WHERE raw_text='unsynced'") != 1 {
		t.Fatal("no backup")
	}
	check(t, s.SetSyncCursor(3))
	if s.ReplaceFromSnapshot([]SyncRecord{r, {}}, 99) == nil {
		t.Fatal("invalid snapshot accepted")
	}
	cursor, err := s.SyncCursor()
	check(t, err)
	if cursor != 3 || count(t, s, "SELECT count(*) FROM sync_outbox") != 1 {
		t.Fatal("partial restore")
	}
	check(t, s.ReplaceFromSnapshot([]SyncRecord{r}, 9))
	v, err := s.Settings()
	check(t, err)
	note, err := s.DailyNote(day)
	check(t, err)
	cursor, err = s.SyncCursor()
	check(t, err)
	if cursor != 9 || !v.CloseToTray || v.OutputRootDir != "local" || note.RawText != "remote" || count(t, s, "SELECT count(*) FROM secrets") != 1 || count(t, s, "SELECT count(*) FROM sync_outbox") != 0 {
		t.Fatal(v, note, cursor)
	}
	r.Revision = 5
	r.DeletedAt = timestamp()
	check(t, s.ApplyRemoteRecord(r))
	r.Revision = 4
	r.DeletedAt = ""
	check(t, s.ApplyRemoteRecord(r))
	if _, err = s.DailyNote(day); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("stale resurrection")
	}
}
