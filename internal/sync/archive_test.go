package sync

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestArchiveBrowser(t *testing.T) {
	const stamp = "2026-03-14T02:03:04Z"
	const personal = "users/me/journals/2026/03/2026-03-14.md"
	sum := digest([]byte("abc"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.Method + " " + r.URL.Path {
		case "GET /api/shw/s3/list":
			category := q.Get("category")
			if q.Get("prefix") != "users/me/"+category+"s/2026/03/" || r.Header.Get("Authorization") == "" {
				t.Error("missing archive scope")
			}
			keys := []string{personal, "users/other/journals/2026/03/secret.md", "users/me/journals/2026/03/../bad.md", "users/me/journals/2026/03/bad.exe"}
			if category == "report" {
				keys = []string{"users/me/reports/2026/03/회사.xlsx"}
			}
			io.WriteString(w, `{"items":[`)
			for i, key := range keys {
				if i > 0 {
					io.WriteString(w, ",")
				}
				fmt.Fprintf(w, `{"bucket":"shw-archive","key":%q,"category":%q,"sha256":%q,"sizeBytes":3,"updatedAt":%q}`, key, category, sum, stamp)
			}
			io.WriteString(w, "]}")
		case "GET /api/shw/s3/download":
			if q.Get("key") != personal || q.Get("bucket") != "shw-archive" {
				t.Error("wrong object")
			}
			io.WriteString(w, "abc")
		case "GET /api/collections/shw_device_snapshots/records":
			if q.Get("filter") != "owner = 'me'" {
				t.Error("unscoped backups")
			}
			owner := "other"
			if q.Get("page") == "2" {
				owner = "me"
			}
			fmt.Fprintf(w, `{"totalPages":2,"items":[{"owner":%q,"id":"abc","file":"work.db","sha256":%q,"size_bytes":3,"created_at":%q}]}`, owner, sum, stamp)
		case "POST /api/files/token":
			io.WriteString(w, `{"token":"short"}`)
		case "GET /api/files/shw_device_snapshots/abc/work.db":
			if q.Get("token") != "short" {
				t.Error("missing file token")
			}
			io.WriteString(w, "abc")
		default:
			t.Error("unexpected request", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	remote := NewPBRemote("test")
	s := Session{ServerURL: srv.URL, UserID: "me", Token: "test"}
	files, err := remote.ListArchive(t.Context(), s, time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || len(files) != 2 || files[0].Name() != "2026-03-14.md" || files[1].Name() != "회사.xlsx" {
		t.Fatalf("unexpected list %v %v", files, err)
	}
	backups, err := remote.ListArchive(t.Context(), s, time.Time{})
	if err != nil || len(backups) != 1 || backups[0].Name() == "work.db" {
		t.Fatalf("unexpected backups %v %v", backups, err)
	}
	for _, row := range []ArchiveEntry{files[0], backups[0]} {
		other := s
		other.UserID = "other"
		if _, err := remote.ReadArchive(t.Context(), other, row); !errors.Is(err, ErrAuthNeeded) {
			t.Fatalf("account changed: %v", err)
		}
		data, err := remote.ReadArchive(t.Context(), s, row)
		if err != nil || string(data) != "abc" {
			t.Fatalf("wrong download %q %v", data, err)
		}
		dir := t.TempDir()
		if _, err := row.save(dir, []byte("xyz")); err == nil {
			t.Fatal("accepted changed object")
		}
		name, err := row.save(dir, data)
		if err != nil || name != row.Name() {
			t.Fatalf("save %q %v", name, err)
		}
		copyName, err := row.save(dir, data)
		if err != nil || copyName == name {
			t.Fatalf("collision %q %v", copyName, err)
		}
		if b, err := os.ReadFile(filepath.Join(dir, "downloads", name)); err != nil || string(b) != "abc" {
			t.Fatal("did not preserve original")
		}
		row.name = "../work.db"
		if _, err := row.save(dir, data); err == nil {
			t.Fatal("unsafe filename")
		}
	}
}
