package sqlite

import (
	"os"
	"path/filepath"
	"testing"

	"sinsulhardworker/internal/domain"
)

func TestPortableReopen(t *testing.T) {
	root := t.TempDir()
	old := domain.PathsFor(filepath.Join(root, "original"))
	current := domain.PathsFor(filepath.Join(root, "moved"))
	if current.ResolveLocal(filepath.Join(root, "legacy", "data", "reports")) != current.ReportsDir() {
		t.Fatal("legacy report root did not move")
	}
	check(t, os.MkdirAll(old.DataDir, 0700))
	s, err := Open(old.DBPath())
	check(t, err)
	if count(t, s, "PRAGMA temp_store") != 2 {
		t.Fatal("expected memory temp store")
	}
	check(t, s.UpdateSettings(func(v *domain.AppSettings) {
		v.OutputRootDir = root
		v.CompanyFilenamePattern = "../bad"
		v.PersonalTemplatePath = filepath.Join(old.TemplatesDir(), "journal.md")
		v.CompanyTemplatePath = filepath.Join(root, "legacy", "data", "templates", "company.xlsx")
	}))
	id, err := s.SaveManagedFile(domain.ManagedFile{Name: "Book", LogicalKey: "book", LocalPath: filepath.Join(old.ManagedDir(), "book.xlsx")})
	check(t, err)
	report := domain.ReportExportRecord{UID: "export", WorkDate: "2026-12-01", OutputDir: old.ReportsDir(), PersonalPath: filepath.Join(old.ReportsDir(), "personal.md"), CompanyPath: filepath.Join(old.ReportsDir(), "company.xlsx")}
	_, err = s.SaveReportExportRecordOnce(t.Context(), report)
	check(t, err)
	check(t, s.Close())
	check(t, os.Rename(old.DataDir, current.DataDir))
	s, err = Open(current.DBPath())
	check(t, err)
	defer s.Close()
	v, err := s.Settings()
	check(t, err)
	if v.OutputRootDir != current.ReportsDir() || v.CompanyFilenamePattern != domain.CompanyFilenamePattern || v.PersonalTemplatePath != filepath.Join(current.TemplatesDir(), "journal.md") || v.CompanyTemplatePath != filepath.Join(current.TemplatesDir(), "company.xlsx") {
		t.Fatal(v)
	}
	managed, err := s.GetManagedFile(id)
	check(t, err)
	if managed.LocalPath != filepath.Join(current.ManagedDir(), "book.xlsx") {
		t.Fatal(managed)
	}
	rows, err := s.ReportExports(report.WorkDate)
	check(t, err)
	if len(rows) != 1 || rows[0].OutputDir != current.ReportsDir() || rows[0].CompanyPath != filepath.Join(current.ReportsDir(), "company.xlsx") {
		t.Fatal(rows)
	}
	_, err = s.SaveReportExportRecordOnce(t.Context(), rows[0])
	check(t, err)
}
