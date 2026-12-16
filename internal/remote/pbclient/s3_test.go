package pbclient

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestValidateS3Key(t *testing.T) {
	good := []string{"a", "journal/2026/12/note.md", "users/u1/x.bin", "a_b-c/d e.txt"}
	for _, k := range good {
		if err := ValidateS3Key(k); err != nil {
			t.Errorf("ValidateS3Key(%q) = %v, want nil", k, err)
		}
	}
	bad := []string{"", "/abs", "a//b", "a/", "../x", "a/../b", "a/./b", ".hidden", "a/.git/c", `a\b`, "c:/x", "a\x00b", "a\nb", " a", strings.Repeat("a", MaxS3KeyLength+1)}
	for _, k := range bad {
		if err := ValidateS3Key(k); err == nil {
			t.Errorf("ValidateS3Key(%q) = nil, want error", k)
		}
	}
}

func TestUploadS3(t *testing.T) {
	token := fakeJWT(t, map[string]any{"id": testUserID})
	data := []byte("hello bucket")
	sum := sha256.Sum256(data)
	sha := hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/shw/s3/upload" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			return
		}
		if !requireAuthHeader(t, w, r, token) {
			return
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatalf("parse multipart: %v", err)
		}
		want := map[string]string{
			"key": "journal/2026/12/day.md", "bucket": "shw-archive", "category": "journal",
			"entityUid": "ent-1", "filename": "day.md", "sha256": sha, "contentType": "text/markdown",
		}
		for k, v := range want {
			if got := r.FormValue(k); got != v {
				t.Errorf("form %s = %q, want %q", k, got, v)
			}
		}
		f, hdr, err := r.FormFile("file")
		if err != nil {
			t.Fatalf("form file: %v", err)
		}
		defer f.Close()
		got, _ := io.ReadAll(f)
		if string(got) != string(data) || hdr.Filename != "day.md" {
			t.Errorf("file = %q (%s)", got, hdr.Filename)
		}
		writeJSON(w, 200, map[string]any{
			"id": "obj1", "bucket": "shw-archive", "key": r.FormValue("key"), "category": "journal",
			"filename": "day.md", "contentType": "text/markdown", "sizeBytes": len(data), "sha256": sha,
			"entityUid": "ent-1", "updatedAt": "2026-12-16T00:00:00.000Z",
		})
	}))
	defer srv.Close()

	c := newTestClient(t, srv, WithToken(token))
	obj, err := c.UploadS3(t.Context(), S3UploadRequest{
		Bucket: "shw-archive", Key: "journal/2026/12/day.md", Category: S3CategoryJournal,
		EntityUID: "ent-1", Filename: `C:\notes\day.md`, ContentType: "text/markdown", SHA256: strings.ToUpper(sha), Data: data,
	})
	if err != nil {
		t.Fatal(err)
	}
	if obj.ID != "obj1" || obj.SizeBytes != int64(len(data)) || obj.SHA256 != sha || obj.Key != "journal/2026/12/day.md" {
		t.Fatalf("unexpected object %+v", obj)
	}
}

func TestUploadS3RejectsBadInputWithoutRequest(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	c := newTestClient(t, srv, WithToken(fakeJWT(t, map[string]any{"id": testUserID})))

	cases := []S3UploadRequest{
		{Key: "../etc/passwd", Data: []byte("x")},
		{Key: "a/b", Bucket: "Bad_Bucket", Data: []byte("x")},
		{Key: "a/b", Category: "secret", Data: []byte("x")},
		{Key: "a/b", SHA256: "xyz", Data: []byte("x")},
		{Key: "a/b", EntityUID: "bad uid", Data: []byte("x")},
		{Key: "a/b", Data: make([]byte, MaxS3UploadBytes+1)},
	}
	for i, req := range cases {
		if _, err := c.UploadS3(t.Context(), req); err == nil {
			t.Errorf("case %d: expected error", i)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("server was contacted %d times", hits.Load())
	}

	unauth := newTestClient(t, srv)
	if _, err := unauth.UploadS3(t.Context(), S3UploadRequest{Key: "a/b", Data: []byte("x")}); err != ErrNotAuthenticated {
		t.Fatalf("want ErrNotAuthenticated, got %v", err)
	}
}

func TestUploadS3ForbiddenIsNotRetried(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		writeJSON(w, 403, map[string]any{"status": 403, "message": "The object key is owned by another user."})
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithToken(fakeJWT(t, map[string]any{"id": testUserID})))
	_, err := c.UploadS3(t.Context(), S3UploadRequest{Key: "a/b.txt", Data: []byte("x")})
	if !IsForbidden(err) || hits.Load() != 1 {
		t.Fatalf("err=%v hits=%d", err, hits.Load())
	}
}

func TestListS3(t *testing.T) {
	token := fakeJWT(t, map[string]any{"id": testUserID})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/shw/s3/list" || !requireAuthHeader(t, w, r, token) {
			return
		}
		q := r.URL.Query()
		if q.Get("bucket") != "shw-archive" || q.Get("prefix") != "reports/" || q.Get("category") != "report" || q.Get("limit") != "1000" {
			t.Errorf("unexpected query %v", q)
		}
		writeJSON(w, 200, map[string]any{"items": []map[string]any{{"id": "o1", "key": "reports/a.xlsx", "sizeBytes": 3}}})
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithToken(token))
	items, err := c.ListS3(t.Context(), S3ListOptions{Bucket: "shw-archive", Prefix: "reports/", Category: S3CategoryReport, Limit: 5000})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Key != "reports/a.xlsx" || items[0].SizeBytes != 3 {
		t.Fatalf("unexpected items %+v", items)
	}

	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]any{}) }))
	defer empty.Close()
	items, err = newTestClient(t, empty, WithToken(token)).ListS3(t.Context(), S3ListOptions{})
	if err != nil || items == nil || len(items) != 0 {
		t.Fatalf("items=%v err=%v", items, err)
	}
}

func TestDownloadS3(t *testing.T) {
	token := fakeJWT(t, map[string]any{"id": testUserID})
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/shw/s3/download" || !requireAuthHeader(t, w, r, token) {
			return
		}
		if hits.Add(1) == 1 {
			writeJSON(w, 503, map[string]any{"status": 503, "message": "busy"})
			return
		}
		if r.URL.Query().Get("key") != "reports/2026/w51.xlsx" || r.URL.Query().Get("bucket") != "" {
			t.Errorf("unexpected query %v", r.URL.Query())
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="w51.xlsx"; filename*=UTF-8''w51.xlsx`)
		w.Header().Set("X-SHW-SHA256", strings.Repeat("a", 64))
		_, _ = w.Write([]byte("PK\x03\x04data"))
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithToken(token))
	dl, err := c.DownloadS3(t.Context(), "", "reports/2026/w51.xlsx")
	if err != nil {
		t.Fatal(err)
	}
	if string(dl.Data) != "PK\x03\x04data" || dl.Filename != "w51.xlsx" || dl.ContentType != "application/octet-stream" || dl.SHA256 != strings.Repeat("a", 64) {
		t.Fatalf("unexpected download %+v", dl)
	}
	if hits.Load() != 2 {
		t.Fatalf("expected one retry, hits=%d", hits.Load())
	}
	if _, err := c.DownloadS3(t.Context(), "", "a/../../b"); err == nil {
		t.Fatal("expected traversal key to be rejected")
	}
}

func TestDownloadS3NotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 404, map[string]any{"status": 404, "message": "Object not found."})
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithToken(fakeJWT(t, map[string]any{"id": testUserID})))
	if _, err := c.DownloadS3(t.Context(), "shw-archive", "x/y"); !IsNotFound(err) {
		t.Fatalf("want 404, got %v", err)
	}
}

func TestAppendAndListLogs(t *testing.T) {
	token := fakeJWT(t, map[string]any{"id": testUserID})
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !requireAuthHeader(t, w, r, token) {
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /api/shw/logs":
			posts.Add(1)
			var body map[string]any
			decodeBody(t, r, &body)
			if body["category"] != "alarm" || body["action"] != "done" || body["title"] != "Standup" {
				t.Errorf("unexpected body %v", body)
			}
			if d, _ := body["detail"].(map[string]any); d["routineUid"] != "r1" {
				t.Errorf("unexpected detail %v", body["detail"])
			}
			if _, ok := body["status"]; ok {
				t.Errorf("empty status should be omitted")
			}
			writeJSON(w, 200, map[string]any{"id": "log1", "category": "alarm", "action": "done", "title": "Standup", "detail": map[string]any{"routineUid": "r1"}, "status": "ok", "createdAt": "2026-12-16T00:00:00.000Z"})
		case "GET /api/shw/logs":
			if r.URL.Query().Get("category") != "sync" || r.URL.Query().Get("limit") != "500" {
				t.Errorf("unexpected query %v", r.URL.Query())
			}
			writeJSON(w, 200, map[string]any{"items": []map[string]any{{"id": "log2", "category": "sync", "action": "error", "status": "error", "detail": nil}}})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithToken(token))

	lg, err := c.AppendLog(t.Context(), LogEntry{Category: LogCategoryAlarm, Action: "done", Title: "Standup", Detail: map[string]string{"routineUid": "r1"}})
	if err != nil {
		t.Fatal(err)
	}
	if lg.ID != "log1" || lg.Status != LogStatusOK || !strings.Contains(string(lg.Detail), "r1") {
		t.Fatalf("unexpected log %+v", lg)
	}
	logs, err := c.ListLogs(t.Context(), LogCategorySync, 9999)
	if err != nil || len(logs) != 1 || logs[0].Status != LogStatusError {
		t.Fatalf("logs=%+v err=%v", logs, err)
	}

	for _, bad := range []LogEntry{
		{Category: "nope", Action: "x"},
		{Category: LogCategorySync, Action: "Bad Action"},
		{Category: LogCategorySync, Action: "x", Status: "fatal"},
		{Category: LogCategorySync, Action: "x", Detail: strings.Repeat("a", MaxLogDetailBytes)},
	} {
		if _, err := c.AppendLog(t.Context(), bad); err == nil {
			t.Errorf("expected error for %+v", bad.Action)
		}
	}
	if _, err := c.ListLogs(t.Context(), "nope", 0); err == nil {
		t.Error("expected invalid category error")
	}
	if posts.Load() != 1 {
		t.Fatalf("posts=%d", posts.Load())
	}
}

func TestAppendLogNotRetried(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		writeJSON(w, 503, map[string]any{"status": 503, "message": "busy"})
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithToken(fakeJWT(t, map[string]any{"id": testUserID})))
	if _, err := c.AppendLog(t.Context(), LogEntry{Category: LogCategorySystem, Action: "boot"}); StatusCode(err) != 503 {
		t.Fatalf("err=%v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("AppendLog retried: hits=%d", hits.Load())
	}
}
