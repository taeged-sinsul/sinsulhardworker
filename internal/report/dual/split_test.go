package dual

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/report/xlsx"
)

// oldExport writes one export the way v0.4.4 did: three files, one folder.
func oldExport(t *testing.T, root string, in Input, n int) domain.ReportExportRecord {
	t.Helper()
	d, err := (&Generator{}).Generate(t.Context(), in)
	must(t, err)
	r, err := Export(d, ExportOptions{OutputRootDir: root, Now: func() time.Time { return in.Date.Add(time.Duration(n) * time.Minute) }})
	must(t, err)
	must(t, CompletePendingExport(root, r.ExportID))
	dir := filepath.Join(root, in.Date.Format("060102")+"_업무일지")
	must(t, os.MkdirAll(dir, 0o755))
	for _, p := range []*string{&r.PersonalPath, &r.CompanyPath, &r.SidecarPath} {
		to := filepath.Join(dir, filepath.Base(*p))
		must(t, os.Rename(*p, to))
		*p = to
	}
	return domain.ReportExportRecord{ID: int64(n), UID: r.ExportID, WorkDate: r.WorkDate, OutputDir: dir, PersonalPath: r.PersonalPath, CompanyPath: r.CompanyPath,
		PersonalSHA256: r.PersonalSHA256, CompanySHA256: r.CompanySHA256, CreatedAt: r.GeneratedAt}
}

type history []domain.ReportExportRecord

func (h history) save(rows []domain.ReportExportRecord) error {
	for _, r := range rows {
		for i := range h {
			if h[i].ID == r.ID {
				h[i] = r
			}
		}
	}
	return nil
}

func (h history) intact(t *testing.T) {
	t.Helper()
	for _, r := range h {
		if !fileMatches(r.PersonalPath, r.PersonalSHA256) || r.CompanySHA256 != "" && !fileMatches(r.CompanyPath, r.CompanySHA256) {
			t.Fatalf("history lost a file: %+v", r)
		}
	}
}

func TestSplitFolders(t *testing.T) {
	root := t.TempDir()
	in := baseInput(t, root)
	pair := oldExport(t, root, in, 1)
	// The same day was also imported by hand into the old month folder.
	imported := filepath.Join(root, "2026-12", "2026-12-16.md")
	write(t, imported, "imported")
	write(t, filepath.Join(root, "2026-12", "notes.txt"), "mine")
	h := history{{ID: 7, WorkDate: "2026-12-16", OutputDir: filepath.Dir(imported), PersonalPath: imported, PersonalSHA256: sum([]byte("imported")), CreatedAt: in.Date.Add(time.Hour)}, pair}

	before, err := resolvePrevious(root, in.Author, in.Date.AddDate(0, 0, 1))
	must(t, err)
	moved, err := SplitFolders(root, append(history(nil), h...), h.save)
	must(t, err)
	h.intact(t)
	journals, books := domain.ReportDir(root, domain.PersonalFolder, "2026-12-16"), domain.ReportDir(root, domain.CompanyFolder, "2026-12-16")
	if moved != 2 || h[1].PersonalPath != filepath.Join(journals, "2026-12-16.md") || filepath.Dir(h[1].CompanyPath) != books || h[1].OutputDir != books ||
		h[0].PersonalPath != filepath.Join(journals, "2026-12-16_2.md") || h[0].OutputDir != journals {
		t.Fatalf("%d %+v", moved, h)
	}
	// The next journal still continues from the same pair.
	after, err := resolvePrevious(root, in.Author, in.Date.AddDate(0, 0, 1))
	must(t, err)
	if before.sidecar == nil || after.sidecar == nil || after.sidecar.ExportID != before.sidecar.ExportID || after.journal.Path != h[1].PersonalPath {
		t.Fatalf("pair lost: %+v", after)
	}
	if _, err := os.Stat(filepath.Dir(pair.CompanyPath)); !os.IsNotExist(err) {
		t.Fatal("empty old folder left")
	}
	if b, _ := os.ReadFile(filepath.Join(root, "2026-12", "notes.txt")); string(b) != "mine" {
		t.Fatal("touched a file of the user")
	}
	if moved, err = SplitFolders(root, append(history(nil), h...), h.save); err != nil || moved != 0 {
		t.Fatal("not idempotent", moved, err)
	}
	// A later export shares the folders without a clash.
	next := in
	d, err := (&Generator{}).Generate(t.Context(), next)
	must(t, err)
	r, err := Export(d, ExportOptions{OutputRootDir: root})
	must(t, err)
	if filepath.Base(r.PersonalPath) != "2026-12-16_3.md" {
		t.Fatal(r.PersonalPath)
	}
}

func TestSplitFoldersKeepsFilesOnFailure(t *testing.T) {
	root := t.TempDir()
	h := history{oldExport(t, root, baseInput(t, root), 1)}
	old := h[0]
	first := true
	_, err := SplitFolders(root, append(history(nil), h...), func(rows []domain.ReportExportRecord) error {
		if first {
			first = false
			return errors.New("disk full")
		}
		return h.save(rows)
	})
	h.intact(t)
	if err == nil || h[0] != old {
		t.Fatal(err, h)
	}
	if _, err := os.Stat(filepath.Join(domain.ReportDir(root, domain.CompanyFolder, old.WorkDate), filepath.Base(old.CompanyPath))); !os.IsNotExist(err) {
		t.Fatal("second name left behind")
	}

	// Interrupted after history was saved: the old names are cleaned up.
	target := filepath.Join(domain.ReportDir(root, domain.CompanyFolder, old.WorkDate), filepath.Base(old.CompanyPath))
	must(t, os.MkdirAll(filepath.Dir(target), 0o755))
	must(t, os.Link(old.CompanyPath, target))
	h[0].CompanyPath = target
	_, err = SplitFolders(root, append(history(nil), h...), h.save)
	must(t, err)
	h.intact(t)
	if _, err := os.Stat(old.CompanyPath); !os.IsNotExist(err) {
		t.Fatal("old name left behind")
	}
}

// A workbook corrected in Excel must not hide its day from the next journal.
func TestCarryAfterExcelEdit(t *testing.T) {
	root := t.TempDir()
	in := baseInput(t, root)
	d, err := (&Generator{}).Generate(t.Context(), in)
	must(t, err)
	r, err := Export(d, ExportOptions{OutputRootDir: root, OnExists: xlsx.OnExistsFail})
	must(t, err)
	write(t, r.CompanyPath, "edited in Excel")
	p, err := resolvePrevious(root, in.Author, in.Date.AddDate(0, 0, 1))
	must(t, err)
	if p.journal.Path != r.PersonalPath {
		t.Fatalf("%+v", p)
	}
}
