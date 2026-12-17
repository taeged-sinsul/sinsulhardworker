package pbclient

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testUserID = "usr0000000000ab"

func fakeJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	enc := base64.RawURLEncoding
	header := enc.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	raw, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	return header + "." + enc.EncodeToString(raw) + ".c2lnbmF0dXJl"
}

func newTestClient(t *testing.T, srv *httptest.Server, opts ...Option) *Client {
	t.Helper()
	base := []Option{WithRetry(3, time.Millisecond, 5*time.Millisecond), WithRealtimeBackoff(5*time.Millisecond, 20*time.Millisecond)}
	return New(srv.URL, append(base, opts...)...)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func requireAuthHeader(t *testing.T, w http.ResponseWriter, r *http.Request, want string) bool {
	t.Helper()
	if got := r.Header.Get("Authorization"); got != want {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"status": 401, "message": "The request requires valid record authorization token.", "data": map[string]any{}})
		return false
	}
	return true
}

func decodeBody(t *testing.T, r *http.Request, dst any) {
	t.Helper()
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("unexpected content type %q", ct)
	}
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		t.Errorf("decode body: %v", err)
	}
}

// -------------------------------------------------------------------

func TestRejectCrossOriginRedirect(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("login forwarded to another origin")
	}))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer source.Close()
	_, err := New(source.URL).AuthWithPassword(t.Context(), "owner", "synthetic")
	if StatusCode(err) != http.StatusTemporaryRedirect {
		t.Fatal(err)
	}
}

func TestNormalizeBaseURL(t *testing.T) {
	cases := []struct {
		in, want string
		wantErr  bool
	}{
		{in: "pb-2.example.invalid/_", want: "https://pb-2.example.invalid"},
		{in: "pb-2.example.invalid/_/", want: "https://pb-2.example.invalid"},
		{in: "  https://PB-2.Example.invalid/  ", want: "https://pb-2.example.invalid"},
		{in: "https://pb-2.example.invalid/api/", want: "https://pb-2.example.invalid"},
		{in: "http://127.0.0.1:8090/_/#/collections", want: "http://127.0.0.1:8090"},
		{in: "http://localhost:8090", want: "http://localhost:8090"},
		{in: "http://[::1]:8090", want: "http://[::1]:8090"},
		{in: "http://localhost.example.invalid", wantErr: true},
		{in: "http://192.168.1.1", wantErr: true},
		{in: "http://[2001:db8::1]", wantErr: true},
		{in: "https://example.invalid/pb/_/?x=1", want: "https://example.invalid/pb"},
		{in: "https://user:pw@example.invalid", want: "https://example.invalid"},
		{in: "", wantErr: true},
		{in: "ftp://example.invalid", wantErr: true},
		{in: "https://", wantErr: true},
	}
	for _, tc := range cases {
		got, err := NormalizeBaseURL(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("NormalizeBaseURL(%q) = %q, want error", tc.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("NormalizeBaseURL(%q) error: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("NormalizeBaseURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	c := New("pb-2.example.invalid/_")
	if c.BaseURL() != "https://pb-2.example.invalid" || c.BaseURLError() != nil {
		t.Fatalf("New() base = %q err = %v", c.BaseURL(), c.BaseURLError())
	}
	if c.httpClient.Timeout != DefaultTimeout {
		t.Fatalf("default timeout = %v", c.httpClient.Timeout)
	}

	bad := New("")
	if _, err := bad.Health(context.Background()); err == nil {
		t.Fatal("expected invalid base URL error")
	}
}

func TestTokenHelpers(t *testing.T) {
	exp := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	tok := fakeJWT(t, map[string]any{"id": testUserID, "type": "auth", "exp": exp.Unix()})

	c := New("https://example.invalid", WithToken(tok))
	if c.Token() != tok || c.UserID() != testUserID {
		t.Fatalf("WithToken: token=%q user=%q", c.Token(), c.UserID())
	}
	if !c.TokenExpiry().Equal(exp) {
		t.Fatalf("TokenExpiry = %v, want %v", c.TokenExpiry(), exp)
	}
	c.SetToken("")
	if c.Token() != "" || c.UserID() != "" || !c.TokenExpiry().IsZero() {
		t.Fatal("SetToken(\"\") did not clear state")
	}
	c.SetToken("not-a-jwt")
	if c.UserID() != "" {
		t.Fatal("non-JWT token must not yield a user id")
	}
}

func TestAuthWithPasswordAndRefresh(t *testing.T) {
	tok1 := fakeJWT(t, map[string]any{"id": testUserID, "n": 1})
	tok2 := fakeJWT(t, map[string]any{"id": testUserID, "n": 2})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /api/collections/users/auth-with-password":
			var body map[string]string
			decodeBody(t, r, &body)
			if body["identity"] != "me@example.invalid" || body["password"] != "pw-123" {
				writeJSON(w, 400, map[string]any{"status": 400, "message": "Failed to authenticate.", "data": map[string]any{}})
				return
			}
			writeJSON(w, 200, map[string]any{"token": tok1, "record": map[string]any{"id": testUserID, "collectionName": "users", "email": "me@example.invalid", "verified": true}})
		case "POST /api/collections/users/auth-refresh":
			if !requireAuthHeader(t, w, r, tok1) {
				return
			}
			writeJSON(w, 200, map[string]any{"token": tok2, "record": map[string]any{"id": testUserID, "collectionName": "users"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := newTestClient(t, srv)
	ctx := context.Background()

	if _, err := c.AuthWithPassword(ctx, "me@example.invalid", "wrong"); StatusCode(err) != 400 {
		t.Fatalf("expected 400 APIError, got %v", err)
	} else {
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Message != "Failed to authenticate." {
			t.Fatalf("unexpected error: %#v", err)
		}
		if strings.Contains(err.Error(), "wrong") {
			t.Fatal("error message leaked the password")
		}
	}

	res, err := c.AuthWithPassword(ctx, " me@example.invalid ", "pw-123")
	if err != nil {
		t.Fatal(err)
	}
	if res.Token != tok1 || c.Token() != tok1 || c.UserID() != testUserID || res.Record.Email != "me@example.invalid" {
		t.Fatalf("unexpected auth result %+v", res)
	}

	res, err = c.AuthRefresh(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Token != tok2 || c.Token() != tok2 {
		t.Fatalf("refresh did not rotate token")
	}

	// tok2 is not accepted by the fake refresh endpoint -> 401 clears the token
	if _, err := c.AuthRefresh(ctx); !IsUnauthorized(err) {
		t.Fatalf("expected 401, got %v", err)
	}
	if c.Token() != "" {
		t.Fatal("401 refresh must clear the token")
	}
	if _, err := c.AuthRefresh(ctx); !errors.Is(err, ErrNotAuthenticated) {
		t.Fatalf("expected ErrNotAuthenticated, got %v", err)
	}
}

func TestHealthBootstrapKeys(t *testing.T) {
	tok := fakeJWT(t, map[string]any{"id": testUserID})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/shw/health":
			if r.Header.Get("Authorization") != tok {
				// health is public; any header is fine but we sent the token
				t.Errorf("health: unexpected auth header %q", r.Header.Get("Authorization"))
			}
			writeJSON(w, 200, map[string]any{"ok": true, "service": "sinsulhardworker", "version": 1, "serverTime": "2026-12-16T00:00:00.000Z"})
		case "GET /api/shw/bootstrap":
			if !requireAuthHeader(t, w, r, tok) {
				return
			}
			q := r.URL.Query()
			if q.Get("deviceId") != "" && (q.Get("deviceId") != "dev-1" || q.Get("deviceName") != "Office PC" || q.Get("appVersion") != "2.0.0") {
				t.Errorf("bootstrap query = %v", q)
			}
			writeJSON(w, 200, map[string]any{
				"apiVersion": 1, "userId": testUserID, "email": "me@example.invalid", "cursor": 42,
				"serverTime": "2026-12-16T00:00:00.000Z",
				"keys":       map[string]any{"openai": "sk-test-openai", "gemini": "", "openaiSource": "user", "flow": "flow-test-key", "flowSource": "user"},
				"templates": []map[string]any{{
					"id": "tpl1", "collection": "shw_templates", "kind": "company_xlsx", "name": "Weekly",
					"sha256": strings.Repeat("a", 64), "file": "weekly_x1.xlsx", "updatedAt": "2026-12-15T09:00:00.000Z",
				}},
				"latestSnapshot": map[string]any{"id": "snap1", "deviceId": "dev-1", "sha256": strings.Repeat("b", 64), "sizeBytes": 4096, "file": "db_x.sqlite", "createdAt": "2026-12-15T10:00:00.000Z"},
			})
		case "PUT /api/shw/keys":
			if !requireAuthHeader(t, w, r, tok) {
				return
			}
			var body map[string]any
			decodeBody(t, r, &body)
			if _, ok := body["gemini"]; ok {
				t.Errorf("nil gemini must be omitted, body=%v", body)
			}
			if flow, ok := body["flow"]; ok {
				// explicit "" clears the saved Flow key
				if flow != "" || body["openai"] != nil {
					t.Errorf("unexpected flow update body=%v", body)
				}
				writeJSON(w, 200, map[string]any{"ok": true, "hasOpenAI": true, "hasGemini": false, "hasFlow": true, "openaiSource": "user", "flowSource": "env"})
				return
			}
			if body["openai"] != "sk-new" {
				t.Errorf("openai = %v", body["openai"])
			}
			writeJSON(w, 200, map[string]any{"ok": true, "hasOpenAI": true, "hasGemini": false, "hasFlow": true, "openaiSource": "user", "flowSource": "user"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := newTestClient(t, srv, WithToken(tok))
	ctx := context.Background()

	h, err := c.Health(ctx)
	if err != nil || !h.OK || h.Service != "sinsulhardworker" || h.Version != 1 {
		t.Fatalf("health = %+v, %v", h, err)
	}

	b, err := c.Bootstrap(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if b.UserID != testUserID || b.Cursor != 42 || b.Keys.OpenAI != "sk-test-openai" || b.Keys.OpenAISource != "user" ||
		b.Keys.Flow != "flow-test-key" || b.Keys.FlowSource != "user" ||
		len(b.Templates) != 1 || b.Templates[0].Kind != TemplateKindCompanyXLSX ||
		b.LatestSnapshot == nil || b.LatestSnapshot.SizeBytes != 4096 {
		t.Fatalf("bootstrap = %+v", b)
	}
	var keys BootstrapKeys = b.Keys
	if keys.GeminiSource != "" || keys.Gemini != "" {
		t.Fatalf("keys = %+v", keys)
	}

	if _, err := c.BootstrapDevice(ctx, BootstrapOptions{DeviceID: "dev-1", DeviceName: "Office PC", AppVersion: "2.0.0"}); err != nil {
		t.Fatal(err)
	}

	key := "sk-new"
	ks, err := c.SaveKeys(ctx, KeysUpdate{OpenAI: &key})
	if err != nil || !ks.OK || !ks.HasOpenAI || ks.HasGemini || !ks.HasFlow || ks.FlowSource != "user" {
		t.Fatalf("SaveKeys = %+v, %v", ks, err)
	}

	empty := ""
	ks, err = c.SaveKeys(ctx, KeysUpdate{Flow: &empty})
	if err != nil || !ks.OK || !ks.HasFlow || ks.FlowSource != "env" {
		t.Fatalf("SaveKeys(flow clear) = %+v, %v", ks, err)
	}
	raw, err := json.Marshal(KeysUpdate{Gemini: &key})
	if err != nil || string(raw) != `{"gemini":"sk-new"}` {
		t.Fatalf("nil Flow must be omitted: %s %v", raw, err)
	}

	unauth := newTestClient(t, srv)
	if _, err := unauth.Bootstrap(ctx); !errors.Is(err, ErrNotAuthenticated) {
		t.Fatalf("expected ErrNotAuthenticated, got %v", err)
	}
}

func TestPushPullFullSnapshot(t *testing.T) {
	tok := fakeJWT(t, map[string]any{"id": testUserID})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !requireAuthHeader(t, w, r, tok) {
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /api/shw/sync/push":
			var req PushRequest
			decodeBody(t, r, &req)
			if req.DeviceID != "dev-1" || len(req.Changes) != 2 {
				t.Errorf("push req = %+v", req)
			}
			c0 := req.Changes[0]
			if c0.OpID != "op-1" || c0.Op != OpUpsert || c0.BaseRevision != 3 || string(c0.Payload) != `{"title":"보고서","done":false}` {
				t.Errorf("change[0] = %+v payload=%s", c0, c0.Payload)
			}
			if req.Changes[1].Op != OpDelete || req.Changes[1].DeletedAt == "" || len(req.Changes[1].Payload) != 0 {
				t.Errorf("change[1] = %+v", req.Changes[1])
			}
			writeJSON(w, 200, map[string]any{
				"accepted":  []string{"op-1"},
				"results":   []map[string]any{{"opId": "op-1", "entityType": "work_item", "uid": "w1", "revision": 4, "seq": 101, "duplicate": false}},
				"conflicts": []map[string]any{{"opId": "op-2", "entityType": "daily_note", "uid": "n1", "reason": "revision_mismatch", "baseRevision": 1, "serverRevision": 2, "serverDeletedAt": "", "serverPayload": map[string]any{"text": "server"}}},
				"cursor":    101,
			})
		case "GET /api/shw/sync/pull":
			q := r.URL.Query()
			if q.Get("cursor") != "100" || q.Get("limit") != "1000" {
				t.Errorf("pull query = %v", q)
			}
			writeJSON(w, 200, map[string]any{
				"changes": []map[string]any{{
					"seq": 101, "deviceId": "dev-2", "opId": "op-9", "entityType": "work_item", "uid": "w1", "op": "upsert",
					"revision": 4, "deletedAt": "", "payload": map[string]any{"title": "x"}, "createdAt": "2026-12-16T01:02:03.000Z",
				}},
				"nextCursor": 101, "hasMore": true, "latestCursor": 150,
			})
		case "GET /api/shw/sync/snapshot/full":
			writeJSON(w, 200, map[string]any{
				"cursor":     150,
				"serverTime": "2026-12-16T00:00:00.000Z",
				"records":    []map[string]any{{"entityType": "app_settings", "uid": "settings", "revision": 7, "deletedAt": "", "updatedAt": "2026-12-16T00:00:00.000Z", "payload": map[string]any{"theme": "dark"}}},
				"templates":  []map[string]any{},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := newTestClient(t, srv, WithToken(tok))
	ctx := context.Background()

	pr, err := c.Push(ctx, PushRequest{DeviceID: "dev-1", Changes: []Change{
		{OpID: "op-1", EntityType: "work_item", UID: "w1", Op: OpUpsert, BaseRevision: 3, Payload: json.RawMessage(`{"title":"보고서","done":false}`)},
		{OpID: "op-2", EntityType: "daily_note", UID: "n1", Op: OpDelete, BaseRevision: 1, DeletedAt: "2026-12-16T00:00:00Z"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(pr.Accepted) != 1 || pr.Results[0].Revision != 4 || pr.Results[0].Seq != 101 || pr.Cursor != 101 ||
		len(pr.Conflicts) != 1 || pr.Conflicts[0].ServerRevision != 2 || string(pr.Conflicts[0].ServerPayload) != `{"text":"server"}` {
		t.Fatalf("push response = %+v", pr)
	}

	pl, err := c.Pull(ctx, 100, 5000) // clamped to MaxPullLimit
	if err != nil {
		t.Fatal(err)
	}
	if len(pl.Changes) != 1 || pl.Changes[0].Seq != 101 || pl.Changes[0].Op != OpUpsert || !pl.HasMore || pl.NextCursor != 101 || pl.LatestCursor != 150 {
		t.Fatalf("pull = %+v", pl)
	}
	if ts, err := ParseTime(pl.Changes[0].CreatedAt); err != nil || ts.Second() != 3 {
		t.Fatalf("ParseTime = %v, %v", ts, err)
	}

	fs, err := c.FullSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if fs.Cursor != 150 || len(fs.Records) != 1 || fs.Records[0].UID != "settings" || string(fs.Records[0].Payload) != `{"theme":"dark"}` {
		t.Fatalf("full snapshot = %+v", fs)
	}

	// client-side guards
	if _, err := c.Push(ctx, PushRequest{}); err == nil {
		t.Fatal("expected missing device id error")
	}
	if _, err := c.Push(ctx, PushRequest{DeviceID: "d", Changes: make([]Change, MaxPushChanges+1)}); err == nil {
		t.Fatal("expected too many changes error")
	}
	big := json.RawMessage(`"` + strings.Repeat("x", MaxPushBodyBytes) + `"`)
	if _, err := c.Push(ctx, PushRequest{DeviceID: "d", Changes: []Change{{OpID: "o", EntityType: "work_item", UID: "u", Op: OpUpsert, Payload: big}}}); err == nil {
		t.Fatal("expected body too large error")
	}
}

func TestRetryBackoff(t *testing.T) {
	tok := fakeJWT(t, map[string]any{"id": testUserID})
	var pullCalls, uploadCalls, limitedCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/shw/sync/pull":
			switch pullCalls.Add(1) {
			case 1:
				w.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(w, "<html>bad gateway</html>")
			case 2:
				w.WriteHeader(524)
			default:
				writeJSON(w, 200, map[string]any{"changes": []any{}, "nextCursor": 0, "hasMore": false, "latestCursor": 0})
			}
		case "GET /api/shw/health":
			limitedCalls.Add(1)
			w.Header().Set("Retry-After", "0")
			writeJSON(w, 429, map[string]any{"status": 429, "message": "Too Many Requests.", "data": map[string]any{}})
		case "GET /api/collections/shw_device_snapshots/records", "POST /api/collections/shw_device_snapshots/records":
			uploadCalls.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := newTestClient(t, srv, WithToken(tok))
	ctx := context.Background()

	if _, err := c.Pull(ctx, 0, 0); err != nil {
		t.Fatalf("pull should succeed after 502+524 retries: %v", err)
	}
	if n := pullCalls.Load(); n != 3 {
		t.Fatalf("pull calls = %d, want 3", n)
	}

	_, err := c.Health(ctx)
	if StatusCode(err) != 429 {
		t.Fatalf("expected final 429, got %v", err)
	}
	if n := limitedCalls.Load(); n != 4 { // 1 + 3 retries
		t.Fatalf("429 calls = %d, want 4", n)
	}

	if _, err := c.UploadDBSnapshot(ctx, "dev-1", "", "snap.db", []byte("SQLite format 3\x00")); StatusCode(err) != 502 {
		t.Fatalf("expected 502, got %v", err)
	}
	if n := uploadCalls.Load(); n != 1 {
		t.Fatalf("uploads must not be retried, calls = %d", n)
	}

	// cancellation stops the backoff loop
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.Pull(cctx, 0, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// retries disabled
	pullCalls.Store(0)
	noRetry := newTestClient(t, srv, WithToken(tok), WithRetry(0, 0, 0))
	if _, err := noRetry.Pull(ctx, 0, 0); StatusCode(err) != 502 || pullCalls.Load() != 1 {
		t.Fatalf("no-retry: err=%v calls=%d", err, pullCalls.Load())
	}
}

func TestBackoffSchedule(t *testing.T) {
	c := New("https://example.invalid", WithRetry(5, 100*time.Millisecond, time.Second))
	want := []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond, time.Second, time.Second}
	for i, w := range want {
		if got := c.backoff(i, nil); got != w {
			t.Errorf("backoff(%d) = %v, want %v", i, got, w)
		}
	}
	resp := &http.Response{Header: http.Header{"Retry-After": []string{"60"}}}
	if got := c.backoff(0, resp); got != time.Second {
		t.Errorf("Retry-After must be capped by max delay, got %v", got)
	}
}

func parseMultipart(t *testing.T, r *http.Request) (map[string]string, string, []byte) {
	t.Helper()
	mt, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/form-data" {
		t.Fatalf("content type %q: %v", r.Header.Get("Content-Type"), err)
	}
	mr := multipart.NewReader(r.Body, params["boundary"])
	fields := map[string]string{}
	var filename string
	var data []byte
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(p)
		if p.FormName() == "file" {
			filename = p.FileName()
			data = b
		} else {
			fields[p.FormName()] = string(b)
		}
	}
	return fields, filename, data
}

func TestUploadTemplateUpsert(t *testing.T) {
	tok := fakeJWT(t, map[string]any{"id": testUserID})
	sha := strings.Repeat("c", 64)
	var mu sync.Mutex
	existing := map[string]string{} // name -> id
	var posts, patches int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !requireAuthHeader(t, w, r, tok) {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		const base = "/api/collections/shw_templates/records"
		switch {
		case r.Method == http.MethodGet && r.URL.Path == base:
			filter := r.URL.Query().Get("filter")
			if !strings.Contains(filter, "owner = '"+testUserID+"'") || !strings.Contains(filter, "kind = 'personal_md'") {
				t.Errorf("filter = %q", filter)
			}
			items := []map[string]any{}
			for name, id := range existing {
				if strings.Contains(filter, "name = "+filterQuote(name)) {
					items = append(items, map[string]any{"id": id})
				}
			}
			writeJSON(w, 200, map[string]any{"page": 1, "perPage": 1, "items": items})
		case r.Method == http.MethodPost && r.URL.Path == base:
			posts++
			fields, filename, data := parseMultipart(t, r)
			if fields["owner"] != testUserID || fields["kind"] != "personal_md" || fields["sha256"] != sha || filename != "daily.md" || string(data) != "# 템플릿" {
				t.Errorf("create fields=%v filename=%q data=%q", fields, filename, data)
			}
			existing[fields["name"]] = "tplnew"
			writeJSON(w, 200, map[string]any{"id": "tplnew", "collectionName": "shw_templates", "kind": fields["kind"], "name": fields["name"], "sha256": fields["sha256"], "file": "daily_abc123.md", "updated_at": "2026-12-16 01:02:03.000Z"})
		case r.Method == http.MethodPatch && r.URL.Path == base+"/tplnew":
			patches++
			fields, _, data := parseMultipart(t, r)
			if _, ok := fields["owner"]; ok {
				t.Error("update must not send owner")
			}
			if string(data) != "# v2" {
				t.Errorf("patch data = %q", data)
			}
			writeJSON(w, 200, map[string]any{"id": "tplnew", "kind": fields["kind"], "name": fields["name"], "sha256": fields["sha256"], "file": "daily_def456.md", "updated_at": "2026-12-16 02:00:00.000Z"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := newTestClient(t, srv, WithToken(tok))
	ctx := context.Background()

	m, err := c.UploadTemplate(ctx, TemplateKindPersonalMarkdown, "Daily 'note'", sha, `C:\tmp\daily.md`, []byte("# 템플릿"))
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != "tplnew" || m.File != "daily_abc123.md" || m.UpdatedAt != "2026-12-16T01:02:03.000Z" || m.Collection != CollectionTemplates {
		t.Fatalf("create meta = %+v", m)
	}

	m, err = c.UploadTemplate(ctx, TemplateKindPersonalMarkdown, "Daily 'note'", strings.ToUpper(sha), "daily.md", []byte("# v2"))
	if err != nil {
		t.Fatal(err)
	}
	if m.File != "daily_def456.md" || posts != 1 || patches != 1 {
		t.Fatalf("upsert: meta=%+v posts=%d patches=%d", m, posts, patches)
	}

	if _, err := c.UploadTemplate(ctx, "evil", "x", sha, "x", []byte("x")); err == nil {
		t.Fatal("invalid kind must fail")
	}
	if _, err := c.UploadTemplate(ctx, TemplateKindCompanyXLSX, "x", "nothex", "x", []byte("x")); err == nil {
		t.Fatal("invalid sha must fail")
	}
	if _, err := New(srv.URL).UploadTemplate(ctx, TemplateKindCompanyXLSX, "x", sha, "x", []byte("x")); !errors.Is(err, ErrNotAuthenticated) {
		t.Fatalf("expected ErrNotAuthenticated, got %v", err)
	}
}

func TestUploadDBSnapshotAndDownloadProtectedFile(t *testing.T) {
	tok := fakeJWT(t, map[string]any{"id": testUserID})
	const fileToken = "file-token-xyz"
	snapshot := []byte("SQLite format 3\x00 payload")
	var tokenCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/collections/shw_device_snapshots/records":
			if !requireAuthHeader(t, w, r, tok) {
				return
			}
			fields, filename, data := parseMultipart(t, r)
			if fields["owner"] != testUserID || fields["device_id"] != "dev-1" || fields["size_bytes"] != fmt.Sprint(len(snapshot)) || filename != "shw.db" || string(data) != string(snapshot) {
				t.Errorf("snapshot upload fields=%v filename=%q", fields, filename)
			}
			writeJSON(w, 200, map[string]any{"id": "snap1", "device_id": "dev-1", "sha256": fields["sha256"], "size_bytes": len(data), "file": "shw_q1w2e3.db", "created_at": "2026-12-16 03:04:05.000Z"})
		case r.Method == http.MethodPost && r.URL.Path == "/api/files/token":
			if !requireAuthHeader(t, w, r, tok) {
				return
			}
			if tokenCalls.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable) // transient, retried
				return
			}
			writeJSON(w, 200, map[string]string{"token": fileToken})
		case r.Method == http.MethodGet && r.URL.Path == "/api/files/shw_device_snapshots/snap1/shw_q1w2e3.db":
			if r.URL.Query().Get("token") != fileToken {
				writeJSON(w, 404, map[string]any{"status": 404, "message": "The requested resource wasn't found.", "data": map[string]any{}})
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(snapshot)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := newTestClient(t, srv, WithToken(tok))
	ctx := context.Background()

	meta, err := c.UploadDBSnapshot(ctx, "dev-1", strings.Repeat("d", 64), "shw.db", snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if meta.ID != "snap1" || meta.File != "shw_q1w2e3.db" || meta.SizeBytes != int64(len(snapshot)) || meta.CreatedAt != "2026-12-16T03:04:05.000Z" {
		t.Fatalf("snapshot meta = %+v", meta)
	}

	data, err := c.DownloadProtectedFile(ctx, CollectionDeviceSnapshots, meta.ID, meta.File)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(snapshot) {
		t.Fatalf("downloaded %q", data)
	}

	_, err = c.DownloadProtectedFile(ctx, CollectionDeviceSnapshots, "missing", "x.db")
	if !IsNotFound(err) {
		t.Fatalf("expected 404, got %v", err)
	}
	if strings.Contains(err.Error(), fileToken) {
		t.Fatal("error leaked the file token")
	}
}

func TestSubscribeRealtime(t *testing.T) {
	tok := fakeJWT(t, map[string]any{"id": testUserID})

	var connects atomic.Int32
	subscribed := make(chan []string, 4)
	var mu sync.Mutex
	clients := map[string]chan struct{}{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/realtime":
			n := connects.Add(1)
			clientID := fmt.Sprintf("client-%d", n)
			ready := make(chan struct{})
			mu.Lock()
			clients[clientID] = ready
			mu.Unlock()

			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			fmt.Fprintf(w, "id:%s\nevent:PB_CONNECT\ndata:{\"clientId\":\"%s\"}\n\n", clientID, clientID)
			flusher.Flush()

			select {
			case <-ready:
			case <-r.Context().Done():
				return
			case <-time.After(5 * time.Second):
				t.Error("subscription was never submitted")
				return
			}

			fmt.Fprint(w, ": keep-alive comment\n\n")
			fmt.Fprintf(w, "id:%s\nevent:shw_sync_changes/*\ndata:{\"action\":\"create\",\n", clientID)
			fmt.Fprintf(w, "data:\"record\":{\"id\":\"rec%d\",\"seq\":%d}}\n\n", n, n)
			flusher.Flush()

			if n == 1 {
				return // drop the first connection to exercise reconnect
			}
			<-r.Context().Done()
		case "POST /api/realtime":
			if !requireAuthHeader(t, w, r, tok) {
				return
			}
			var body struct {
				ClientID      string   `json:"clientId"`
				Subscriptions []string `json:"subscriptions"`
			}
			decodeBody(t, r, &body)
			mu.Lock()
			ready := clients[body.ClientID]
			mu.Unlock()
			if ready == nil {
				writeJSON(w, 404, map[string]any{"status": 404, "message": "Missing or invalid client id.", "data": map[string]any{}})
				return
			}
			subscribed <- body.Subscriptions
			w.WriteHeader(http.StatusNoContent)
			close(ready)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := newTestClient(t, srv, WithToken(tok))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	events := make(chan RealtimeEvent, 16)
	done := make(chan error, 1)
	go func() {
		done <- c.SubscribeRealtime(ctx, []string{"shw_sync_changes/*", " ", "shw_signals/*"}, func(ev RealtimeEvent) {
			events <- ev
		})
	}()

	var got []RealtimeEvent
	for len(got) < 4 {
		select {
		case ev := <-events:
			got = append(got, ev)
		case <-ctx.Done():
			t.Fatalf("timeout; got %d events: %+v", len(got), got)
		}
	}
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("SubscribeRealtime returned %v on clean cancel", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SubscribeRealtime did not return after cancel")
	}

	if got[0].Topic != "PB_CONNECT" || got[0].ClientID != "client-1" {
		t.Fatalf("event[0] = %+v", got[0])
	}
	if got[1].Topic != "shw_sync_changes/*" || got[1].Action != "create" || got[1].ID != "client-1" {
		t.Fatalf("event[1] = %+v", got[1])
	}
	var rec struct {
		ID  string `json:"id"`
		Seq int    `json:"seq"`
	}
	if err := json.Unmarshal(got[1].Record, &rec); err != nil || rec.ID != "rec1" || rec.Seq != 1 {
		t.Fatalf("event[1] record = %s (%v)", got[1].Record, err)
	}
	if got[2].Topic != "PB_CONNECT" || got[2].ClientID != "client-2" {
		t.Fatalf("reconnect event = %+v", got[2])
	}
	if got[3].Topic != "shw_sync_changes/*" || !strings.Contains(string(got[3].Record), "rec2") {
		t.Fatalf("event[3] = %+v", got[3])
	}

	subs := <-subscribed
	if len(subs) != 2 || subs[0] != "shw_sync_changes/*" || subs[1] != "shw_signals/*" {
		t.Fatalf("subscriptions = %v", subs)
	}
}

func TestSubscribeRealtimeFatalErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "event:PB_CONNECT\ndata:{\"clientId\":\"c1\"}\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		case http.MethodPost:
			writeJSON(w, 403, map[string]any{"status": 403, "message": "The current and the previous request authorization don't match.", "data": map[string]any{}})
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	noop := func(RealtimeEvent) {}
	if err := newTestClient(t, srv).SubscribeRealtime(ctx, []string{"x/*"}, noop); !errors.Is(err, ErrNotAuthenticated) {
		t.Fatalf("expected ErrNotAuthenticated, got %v", err)
	}
	c := newTestClient(t, srv, WithToken(fakeJWT(t, map[string]any{"id": testUserID})))
	if err := c.SubscribeRealtime(ctx, nil, noop); err == nil {
		t.Fatal("expected error for empty topics")
	}
	if err := c.SubscribeRealtime(ctx, []string{"x/*"}, noop); !IsForbidden(err) {
		t.Fatalf("expected 403, got %v", err)
	}
}

func TestReadSSEEvent(t *testing.T) {
	stream := ":comment\n\nid: 7\r\nevent: topic/a\r\ndata: {\"a\":1}\r\n\r\ndata:plain\n\nevent:partial\ndata:x"
	r := bufio.NewReader(strings.NewReader(stream))

	ev, err := readSSEEvent(r)
	if err != nil || ev == nil || ev.ID != "7" || ev.Topic != "topic/a" || string(ev.Data) != `{"a":1}` {
		t.Fatalf("event 1 = %+v, %v", ev, err)
	}
	ev, err = readSSEEvent(r)
	if err != nil || ev == nil || ev.Topic != "message" || string(ev.Data) != "plain" {
		t.Fatalf("event 2 = %+v, %v", ev, err)
	}
	if _, err = readSSEEvent(r); !errors.Is(err, io.EOF) {
		t.Fatalf("partial trailing event must yield EOF, got %v", err)
	}
}

func TestParseTime(t *testing.T) {
	for _, s := range []string{"2026-12-16T01:02:03.000Z", "2026-12-16 01:02:03.000Z", "2026-12-16T10:02:03+09:00"} {
		ts, err := ParseTime(s)
		if err != nil || !ts.Equal(time.Date(2026, 12, 16, 1, 2, 3, 0, time.UTC)) {
			t.Errorf("ParseTime(%q) = %v, %v", s, ts, err)
		}
	}
	if ts, err := ParseTime(""); err != nil || !ts.IsZero() {
		t.Errorf("empty = %v, %v", ts, err)
	}
	if _, err := ParseTime("yesterday"); err == nil {
		t.Error("expected parse error")
	}
}
