package sync

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/remote/pbclient"
	"sinsulhardworker/internal/store/sqlite"
)

// archive is a mock server that also keeps uploaded reports.
type archive struct {
	*mock
	objects      map[string][]byte // "category/name"
	broken       bool
	lists, reads int
}

func (a *archive) ListArchive(ctx context.Context, s Session, month time.Time) ([]ArchiveEntry, error) {
	a.lists++
	if a.broken {
		return nil, errors.New("storage is not configured")
	}
	var out []ArchiveEntry
	for key, b := range a.objects {
		category, name := filepath.Split(key)
		out = append(out, ArchiveEntry{name: name, category: filepath.Clean(category), size: int64(len(b)), sha: digest(b), key: key})
	}
	return out, nil
}

func (a *archive) ReadArchive(ctx context.Context, s Session, v ArchiveEntry) ([]byte, error) {
	a.reads++
	return a.objects[v.key], nil
}

const journalKey, reportKey = pbclient.S3CategoryJournal + "/", pbclient.S3CategoryReport + "/"

// otherPC returns a logged-in device whose history has one export per text.
func otherPC(t *testing.T, a *archive, texts ...string) (*Engine, *sqlite.Store) {
	t.Helper()
	first, db, _ := device(t, a.mock)
	login(t, first)
	for i, text := range texts {
		_, err := db.SaveReportExportRecord(domain.ReportExportRecord{
			WorkDate: day, OutputDir: "C:/old", PersonalPath: "C:/old/a.md", CompanyPath: "C:/old/a.xlsx",
			PersonalSHA256: digest([]byte(text)), CompanySHA256: digest([]byte("book " + text)),
			CreatedAt: time.Date(2026, 3, 1, 18, i, 0, 0, time.UTC),
		})
		must(t, err)
	}
	_, err := first.SyncNow(t.Context())
	must(t, err)
	e, fresh, _ := device(t, a.mock)
	e.remote = a
	login(t, e)
	return e, fresh
}

func exports(t *testing.T, db *sqlite.Store, n int) []domain.ReportExportRecord {
	t.Helper()
	rows, err := db.ReportExports(day)
	must(t, err)
	if len(rows) != n {
		t.Fatalf("got %d exports, want %d", len(rows), n)
	}
	return rows
}

func content(t *testing.T, path, want string) {
	t.Helper()
	if b, err := os.ReadFile(path); err != nil || string(b) != want {
		t.Fatalf("%s: %q %v", path, b, err)
	}
}

func TestLoginRestoresSavedReports(t *testing.T) {
	a := &archive{mock: server(), objects: map[string][]byte{
		journalKey + day + ".md": []byte("journal"), reportKey + "report.xlsx": []byte("book journal"),
	}}
	e, db := otherPC(t, a, "journal")
	var seen []ReportProgress
	e.OnReports = func(p ReportProgress) { seen = append(seen, p) }
	if n, err := e.RestoreReports(t.Context()); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if len(seen) != 4 || seen[0] != (ReportProgress{Total: 2}) || seen[3] != (ReportProgress{Done: 2, Total: 2, Restored: 2, Finished: true}) {
		t.Fatal(seen)
	}
	root := domain.PathsFor(e.dataDir).ReportsDir()
	journals, books := domain.ReportDir(root, domain.PersonalFolder, day), domain.ReportDir(root, domain.CompanyFolder, day)
	row := exports(t, db, 1)[0]
	content(t, row.PersonalPath, "journal")
	content(t, row.CompanyPath, "book journal")
	if row.OutputDir != books || filepath.Dir(row.PersonalPath) != journals || filepath.Dir(row.CompanyPath) != books {
		t.Fatal(row.OutputDir)
	}
	for _, dir := range []string{journals, books} {
		if left, _ := os.ReadDir(dir); len(left) != 1 {
			t.Fatal("left temporary files", left)
		}
	}
	if n, _ := db.PendingOutboxCount(); n != 0 {
		t.Fatal("local paths were queued for upload")
	}
	// Nothing to do: no requests and no progress.
	lists, calls := a.lists, len(seen)
	if n, err := e.RestoreReports(t.Context()); err != nil || n != 0 || a.lists != lists || len(seen) != calls {
		t.Fatal(n, err)
	}
	// A full restore drops the local paths. The files are still here.
	_, err := e.RestoreAll(t.Context())
	must(t, err)
	if exports(t, db, 1)[0].PersonalPath != "" {
		t.Fatal("expected unlinked history")
	}
	if n, err := e.RestoreReports(t.Context()); err != nil || n != 2 || a.lists != lists {
		t.Fatal(n, err, a.lists)
	}
}

func TestRestoreReportsKeepsLocalVersions(t *testing.T) {
	a := &archive{mock: server(), objects: map[string][]byte{journalKey + day + ".md": []byte("new")}}
	e, db := otherPC(t, a, "old", "new")
	path := filepath.Join(domain.ReportDir(domain.PathsFor(e.dataDir).ReportsDir(), domain.PersonalFolder, day), day+".md")
	must(t, os.MkdirAll(filepath.Dir(path), 0o755))
	must(t, os.WriteFile(path, []byte("old"), 0o600))
	if n, err := e.RestoreReports(t.Context()); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	rows := exports(t, db, 2)
	content(t, rows[0].PersonalPath, "old")
	content(t, rows[1].PersonalPath, "new")
	if rows[0].PersonalPath != path || filepath.Base(rows[1].PersonalPath) != day+"_2.md" {
		t.Fatal(rows)
	}
	// An edited local journal is newer than the archived export.
	must(t, os.WriteFile(path, []byte("edited"), 0o600))
	must(t, os.Remove(rows[1].PersonalPath))
	reads := a.reads
	if _, err := e.RestoreReports(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := exports(t, db, 2)[1].PersonalPath; got != path || a.reads != reads {
		t.Fatal(got)
	}
	content(t, path, "edited")
}

func TestRestoreReportsWithoutExactVersion(t *testing.T) {
	a := &archive{mock: server(), objects: map[string][]byte{journalKey + day + ".md": []byte("reuploaded")}}
	e, db := otherPC(t, a, "first", "second")
	if n, err := e.RestoreReports(t.Context()); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	rows := exports(t, db, 2)
	content(t, rows[1].PersonalPath, "reuploaded")
	if rows[0].PersonalPath != "" {
		t.Fatal("guessed an older version")
	}
	// Files that were never uploaded are looked up once, not every minute.
	lists := a.lists
	if _, err := e.RestoreReports(t.Context()); err != nil || a.lists != lists {
		t.Fatal(err, a.lists)
	}
}

func TestRestoreReportsStorageFailure(t *testing.T) {
	a := &archive{mock: server(), broken: true}
	e, db := otherPC(t, a, "journal")
	var last ReportProgress
	e.OnReports = func(p ReportProgress) { last = p }
	if _, err := e.RestoreReports(t.Context()); err == nil || !last.Failed || !last.Finished {
		t.Fatal(err, last)
	}
	if s := e.Status(); s.LastError != "" || !s.LoggedIn {
		t.Fatal("storage failure became a sync error", s)
	}
	if _, err := e.RestoreReports(t.Context()); err != nil || a.lists != 1 {
		t.Fatal("no back-off", err, a.lists)
	}
	// The next login tries again at once.
	a.broken, a.objects = false, map[string][]byte{journalKey + day + ".md": []byte("journal")}
	login(t, e)
	if n, err := e.RestoreReports(t.Context()); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	content(t, exports(t, db, 1)[0].PersonalPath, "journal")
}
