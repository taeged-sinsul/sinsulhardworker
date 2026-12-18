package sqlite

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sinsulhardworker/internal/domain"
)

func TestSaveReportExportRecordOnce(t *testing.T) {
	s := memoryStore(t)
	v := domain.ReportExportRecord{UID: "one-export", WorkDate: "2026-11-19", OutputDir: "private-export-folder", PersonalPath: "one.md", CompanyPath: "two.xlsx", PersonalSHA256: "a", CompanySHA256: "b", CreatedAt: time.Now()}
	ctx := t.Context()
	_, err := s.db.Exec(`CREATE TRIGGER fail_export BEFORE INSERT ON sync_outbox BEGIN SELECT RAISE(ABORT, 'injected'); END`)
	check(t, err)
	if _, err := s.SaveReportExportRecordOnce(ctx, v); err == nil || count(t, s, "SELECT COUNT(*) FROM report_exports") != 0 {
		t.Fatal("outbox failure must roll back history")
	}
	_, err = s.db.Exec("DROP TRIGGER fail_export")
	check(t, err)
	id, err := s.SaveReportExportRecordOnce(ctx, v)
	check(t, err)
	for range 3 {
		got, err := s.SaveReportExportRecordOnce(ctx, v)
		if err != nil || id != got {
			t.Fatalf("retry: %d %v", got, err)
		}
	}
	for _, change := range []func(*domain.ReportExportRecord){
		func(r *domain.ReportExportRecord) { r.PersonalSHA256 = "other" },
		func(r *domain.ReportExportRecord) { r.CompanyPath = "other" },
		func(r *domain.ReportExportRecord) { r.CreatedAt = r.CreatedAt.Add(time.Second) },
		func(r *domain.ReportExportRecord) { r.UID = "" },
	} {
		other := v
		change(&other)
		if _, err := s.SaveReportExportRecordOnce(ctx, other); err == nil {
			t.Fatal("accepted invalid replay")
		}
	}
	path := filepath.Join(t.TempDir(), "upload.db")
	check(t, s.CreateUploadSnapshot(path))
	data, err := os.ReadFile(path)
	check(t, err)
	for _, local := range []string{v.OutputDir, v.PersonalPath, v.CompanyPath} {
		if bytes.Contains(data, []byte(local)) {
			t.Errorf("snapshot contains %q", local)
		}
	}
	rows, err := s.ReportExports(v.WorkDate)
	if err != nil || len(rows) != 1 || rows[0].UID != v.UID || count(t, s, "SELECT COUNT(*) FROM sync_outbox WHERE entity_uid='one-export'") != 1 {
		t.Fatalf("history %v %v", rows, err)
	}
}
