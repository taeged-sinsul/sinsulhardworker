package sqlite

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sinsulhardworker/internal/domain"
)

func memoryStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(":memory:")
	check(t, err)
	t.Cleanup(func() { s.Close() })
	return s
}

func count(t *testing.T, s *Store, q string) int {
	t.Helper()
	var n int
	check(t, s.db.QueryRow(q).Scan(&n))
	return n
}

func TestUpgrade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", path)
	check(t, err)
	_, err = db.Exec(schema)
	check(t, err)
	at := time.Date(2026, 5, 4, 12, 0, 0, 0, time.Local)
	_, err = db.Exec(`INSERT INTO workflows VALUES(1,'daily','daily',NULL);
 INSERT INTO work_items VALUES(1,1,'routine','first',?1,?1,?1,NULL,NULL),
 (2,1,'routine','second',?1,?1,?1,?1,NULL),
 (3,NULL,'one_off','task',?1,?1,?2,NULL,NULL);
 INSERT INTO journal VALUES(2,?1,'done');
 INSERT INTO sync_outbox(entity,entity_id,operation,created_at) VALUES('item',2,'complete',?1)`, at.UnixMilli(), at.Add(time.Hour).UnixMilli())
	check(t, err)
	check(t, db.Close())
	s, err := Open(path)
	check(t, err)
	defer s.Close()
	if count(t, s, "PRAGMA user_version") != 4 || count(t, s, "SELECT count(*) FROM work_items") != 3 || count(t, s, "SELECT count(*) FROM legacy_sync_outbox") != 1 || count(t, s, "SELECT count(*) FROM sync_outbox") != 4 {
		t.Fatal("lost data")
	}
	first, err := s.Item(1)
	check(t, err)
	if first.OccurrenceDate != at.Format(time.DateOnly) {
		t.Fatal(first)
	}
	second, err := s.Item(2)
	check(t, err)
	if !second.Completed || second.Status != domain.Done {
		t.Fatal(second)
	}
	entries, err := s.History(at)
	check(t, err)
	if len(entries) != 1 || entries[0].ItemID != 2 {
		t.Fatal(entries)
	}
	item, err := s.Item(3)
	check(t, err)
	if item.Status != domain.Snoozed || !item.SnoozedUntil.Equal(at.Add(time.Hour)) || !item.DueAt.Equal(at) {
		t.Fatal(item)
	}
}

func TestMigrationRollback(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	check(t, err)
	defer db.Close()
	_, err = db.Exec(schema + "CREATE TABLE secrets(id INTEGER);")
	check(t, err)
	s := &Store{db: db}
	if s.migrate() == nil {
		t.Fatal("migration unexpectedly succeeded")
	}
	if count(t, s, "PRAGMA user_version") != 1 || count(t, s, "SELECT count(*) FROM pragma_table_info('work_items') WHERE name='alarm'") != 1 {
		t.Fatal("partial migration")
	}
	_, err = db.Exec("DROP TABLE secrets")
	check(t, err)
	check(t, s.migrate())
}

func TestRoutineUniqueness(t *testing.T) {
	s := memoryStore(t)
	rule := domain.RoutineRule{Name: "routine", RecurrenceKind: "daily", TimeHHMM: "12:00", Enabled: true, Checklist: []string{"a", "b"}}
	id, err := s.SaveRoutineRule(rule)
	check(t, err)
	rule.ID = id
	rule.Name = "updated"
	_, err = s.SaveRoutineRule(rule)
	check(t, err)
	rules, err := s.RoutineRules()
	check(t, err)
	if len(rules) != 1 || rules[0].Revision != 2 || len(rules[0].Checklist) != 2 || rules[0].Name != "updated" {
		t.Fatal(rules)
	}
	now := time.Now()
	i := domain.WorkItem{Title: "test", WorkflowID: id, Kind: domain.Routine, DueAt: now, ReceivedAt: now}
	for range 3 {
		check(t, s.Materialize(i))
	}
	if count(t, s, "SELECT count(*) FROM sync_outbox WHERE entity_type='work_item'") != 1 {
		t.Fatal("duplicate intent")
	}
	items, err := s.Scheduled()
	check(t, err)
	if len(items) != 1 {
		t.Fatal(items)
	}
	check(t, s.DeleteItem(items[0].ID))
	check(t, s.Materialize(i))
	if count(t, s, "SELECT count(*) FROM work_items") != 1 {
		t.Fatal("resurrected occurrence")
	}
	check(t, s.DeleteRoutineRule(id))
	rules, err = s.RoutineRules()
	check(t, err)
	if len(rules) != 0 {
		t.Fatal(rules)
	}
}

func TestProviderModelSettings(t *testing.T) {
	s := memoryStore(t)
	v, err := s.Settings()
	check(t, err)
	if v.AIProvider != "openai" || v.AIModel != "gpt-6.1-terra" {
		t.Fatal("incorrect AI defaults")
	}
	_, err = s.db.Exec(`INSERT INTO settings(id,data) VALUES(1,'{"AIProvider":"gemini","AIModel":"gemini-4-hydrogen"}')`)
	check(t, err)
	v, err = s.Settings()
	check(t, err)
	if v.AIProvider != "gemini" || v.AIModel != "gemini-helium" {
		t.Fatal("legacy model not resolved")
	}
	v.AIProvider = "openai"
	check(t, s.SaveSettings(v))
	if count(t, s, `SELECT count(*) FROM settings WHERE json_extract(data,'$.AIProvider')='openai' AND json_extract(data,'$.AIModel')='gpt-6.1-terra'`) != 1 {
		t.Fatal("stored model out of sync")
	}
	v.AIProvider = "unknown"
	if s.SaveSettings(v) == nil {
		t.Fatal("accepted unknown provider")
	}
}

func TestUpdateRepositoryDefault(t *testing.T) {
	s := memoryStore(t)
	repo := func() string {
		t.Helper()
		v, err := s.Settings()
		check(t, err)
		return v.UpdateRepository
	}
	if got := repo(); got != domain.DefaultUpdateRepository {
		t.Fatal("fresh store:", got)
	}
	// Builds before the default persisted an empty repository.
	_, err := s.db.Exec(`INSERT INTO settings(id,data) VALUES(1,'{"AIProvider":"openai","UpdateRepository":""}')
 ON CONFLICT(id) DO UPDATE SET data=excluded.data`)
	check(t, err)
	if got := repo(); got != domain.DefaultUpdateRepository {
		t.Fatal("legacy empty value:", got)
	}
	v, err := s.Settings()
	check(t, err)
	v.UpdateRepository = "  "
	check(t, s.SaveSettings(v))
	if count(t, s, `SELECT count(*) FROM settings WHERE json_extract(data,'$.UpdateRepository')='`+domain.DefaultUpdateRepository+`'`) != 1 {
		t.Fatal("blank repository stored")
	}
	v.UpdateRepository = "owner/fork"
	check(t, s.SaveSettings(v))
	if got := repo(); got != "owner/fork" {
		t.Fatal("custom value lost:", got)
	}
}

func TestSettingsPullKeepsUpdateRepository(t *testing.T) {
	a, b := memoryStore(t), memoryStore(t)
	check(t, b.UpdateSettings(func(v *domain.AppSettings) { v.UpdateRepository = "owner/fork" }))
	check(t, a.UpdateSettings(func(v *domain.AppSettings) { v.AuthorName = "writer"; v.UpdateRepository = "" }))
	ops, err := a.PendingOutbox(100)
	check(t, err)
	for _, op := range ops {
		if bytes.Contains(op.PayloadJSON, []byte("UpdateRepository")) || bytes.Contains(op.PayloadJSON, []byte("update_repository")) {
			t.Fatal("update repository synced")
		}
		check(t, b.ApplyRemoteRecord(record(op)))
	}
	v, err := b.Settings()
	check(t, err)
	if v.AuthorName != "writer" || v.UpdateRepository != "owner/fork" {
		t.Fatal(v.AuthorName, v.UpdateRepository)
	}
	// A deleted remote record resets shared fields only.
	for _, op := range ops {
		r := record(op)
		r.Revision++
		r.DeletedAt = time.Now().UTC().Format(time.RFC3339Nano)
		check(t, b.ApplyRemoteRecord(r))
	}
	if v, err = b.Settings(); err != nil || v.UpdateRepository != "owner/fork" {
		t.Fatal(v.UpdateRepository, err)
	}
}

func TestAlwaysOnTraySettings(t *testing.T) {
	s := memoryStore(t)
	_, err := s.db.Exec(`INSERT OR REPLACE INTO settings(id,data) VALUES(1,'{"TrayIcon":false,"MinimizeToTray":false}')`)
	check(t, err)
	v, err := s.Settings()
	check(t, err)
	if !v.TrayIcon || !v.MinimizeToTray || v.StartWithWindows || v.CloseToTray {
		t.Fatalf("legacy settings: %+v", v)
	}

	v.TrayIcon, v.MinimizeToTray = false, false
	check(t, s.SaveSettings(v))
	// Check the stored JSON directly so read-time normalization cannot hide a bad write.
	var data []byte
	check(t, s.db.QueryRow("SELECT data FROM settings WHERE id=1").Scan(&data))
	var stored domain.AppSettings
	check(t, json.Unmarshal(data, &stored))
	if !stored.TrayIcon || !stored.MinimizeToTray || stored.StartWithWindows || stored.CloseToTray {
		t.Fatalf("persisted settings: %s", data)
	}
}

func TestLocalSettingsAndSecrets(t *testing.T) {
	s := memoryStore(t)
	v, err := s.Settings()
	check(t, err)
	defaults := domain.Defaults()
	defaults.DeviceID = v.DeviceID
	if v.DeviceID == "" || v != defaults || v.StartWithWindows || v.CloseToTray || !v.MinimizeToTray || !v.TrayIcon || !v.StartHiddenInTray || v.StartupInitialized ||
		!v.AutoCheckUpdates || v.AlarmEscalateMinutes != 10 || v.CompanyTodayColDMode != "time_of_day" {
		t.Fatal(v)
	}
	// Explicit opt-ins survive a round trip over the new defaults.
	v.StartWithWindows, v.CloseToTray = true, true
	v.StartupInitialized = true
	check(t, s.SaveSettings(v))
	saved, err := s.Settings()
	check(t, err)
	if saved != v {
		t.Fatal(saved)
	}
	check(t, s.ResetSettings())
	for _, provider := range []string{"openai", "gemini", "flow", "pocketbase"} {
		b := []byte{0, 1, 2}
		check(t, s.SaveSecret(provider, b))
		got, err := s.Secret(provider)
		check(t, err)
		if !bytes.Equal(got, b) {
			t.Fatal("blob changed")
		}
		check(t, s.DeleteSecret(provider))
		if _, err = s.Secret(provider); !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
	}
	if count(t, s, "SELECT count(*) FROM sync_outbox") != 0 {
		t.Fatal("local data queued")
	}
}

func TestRecords(t *testing.T) {
	s := memoryStore(t)
	const date = "2026-02-03"
	for _, text := range []string{"initial", "edited"} {
		check(t, s.SaveDailyNote(domain.DailyNote{Date: date, RawText: text}))
	}
	n, err := s.DailyNote(date)
	check(t, err)
	if n.RawText != "edited" || n.Revision != 2 {
		t.Fatal(n)
	}
	check(t, s.DeleteDailyNote(date))
	check(t, s.SaveDailyDraft(domain.DailyDraft{Date: date, CompanyReportJSON: "{}"}))
	draft, err := s.DailyDraft(date)
	check(t, err)
	if draft.CompanyReportJSON != "{}" {
		t.Fatal(draft)
	}
	check(t, s.DeleteDailyDraft(date))
	task, err := s.SaveLongTermTask(domain.LongTermTask{Title: "task"})
	check(t, err)
	_, err = s.SaveLongTermTask(domain.LongTermTask{ID: task, Title: "edited"})
	check(t, err)
	tasks, err := s.LongTermTasks()
	check(t, err)
	if len(tasks) != 1 || tasks[0].Title != "edited" {
		t.Fatal(tasks)
	}
	check(t, s.DeleteLongTermTask(task))
	overtime, err := s.SaveOvertimeEntry(domain.OvertimeEntry{WorkDate: date, Uncertain: true})
	check(t, err)
	entries, err := s.OvertimeEntries(date)
	check(t, err)
	if len(entries) != 1 || !entries[0].Uncertain || !entries[0].ActualEnd.IsZero() {
		t.Fatal(entries)
	}
	check(t, s.DeleteOvertimeEntry(overtime))
	export, err := s.SaveReportExportRecord(domain.ReportExportRecord{WorkDate: date, CompanySHA256: "abc"})
	check(t, err)
	reports, err := s.ReportExports(date)
	check(t, err)
	if len(reports) != 1 || reports[0].CompanySHA256 != "abc" {
		t.Fatal(reports)
	}
	check(t, s.DeleteReportExportRecord(export))
}

func TestBackupCleansAbandonedUploads(t *testing.T) {
	dir := t.TempDir()
	active, cleanup, err := NewUploadDir(dir)
	check(t, err)
	defer cleanup()
	stale := filepath.Join(dir, ".upload-abandoned")
	check(t, os.Mkdir(stale, 0700))
	check(t, os.WriteFile(filepath.Join(stale, "work.db.local"), []byte("private"), 0600))
	check(t, memoryStore(t).BackupDaily(dir, 7))
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatal("stale upload remains")
	}
	if _, err := os.Stat(active); err != nil {
		t.Fatal("active upload removed")
	}
}

func TestBackupRotation(t *testing.T) {
	s := memoryStore(t)
	dir := filepath.Join(t.TempDir(), "snap's")
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 9 {
		at := start.AddDate(0, 0, i)
		check(t, s.SaveDailyNote(domain.DailyNote{Date: at.Format(time.DateOnly)}))
		for range 2 {
			check(t, s.backupAt(dir, 0, at))
		}
	}
	files, err := os.ReadDir(dir)
	check(t, err)
	if len(files) != 7 || files[0].Name() != "work-2026-01-03.db" {
		t.Fatal(files)
	}
	restored, err := Open(filepath.Join(dir, files[6].Name()))
	check(t, err)
	defer restored.Close()
	if count(t, restored, "SELECT count(*) FROM daily_notes") != 9 {
		t.Fatal("incomplete backup")
	}
}
