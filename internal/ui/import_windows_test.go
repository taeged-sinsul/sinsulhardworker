package ui

import (
	"path/filepath"
	"testing"

	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/report/dual"
)

func TestRecordImport(t *testing.T) {
	store, _, dir := setupReport(t)
	path := filepath.Join(domain.PathsFor(dir).ReportsDir(), "2026-12", "2026-12-14.md")
	r := dual.ExportResult{ExportID: "IMPORT", WorkDate: "2026-12-14", Dir: filepath.Dir(path), PersonalPath: path, PersonalSHA256: "x"}
	synced := exportRecord(r)
	synced.OutputDir, synced.PersonalPath = "", ""
	_, err := store.SaveReportExportRecordOnce(t.Context(), synced)
	check(t, err)
	for range 2 {
		check(t, recordImport(t.Context(), store, r))
	}
	rows, err := store.ReportExports(r.WorkDate)
	check(t, err)
	if len(rows) != 1 || rows[0].PersonalPath != path || rows[0].CompanyPath != "" {
		t.Fatalf("%+v", rows)
	}
	if importSummary(3, 1, 2, true) == importSummary(3, 0, 3, true) {
		t.Fatal("partial import reported as complete")
	}
}
