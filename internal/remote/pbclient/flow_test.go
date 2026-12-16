package pbclient

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestFlowStatus(t *testing.T) {
	token := fakeJWT(t, map[string]any{"id": testUserID})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/shw/flow/status" || !requireAuthHeader(t, w, r, token) {
			return
		}
		writeJSON(w, 200, map[string]any{"configured": true, "baseUrl": "https://flow.example.invalid", "hasKey": true, "keySource": "env", "itemsPathConfigured": true})
	}))
	defer srv.Close()
	st, err := newTestClient(t, srv, WithToken(token)).FlowStatus(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !st.Configured || !st.HasKey || st.BaseURL != "https://flow.example.invalid" || st.KeySource != "env" || !st.ItemsPathConfigured || st.PublishPathConfigured {
		t.Fatalf("unexpected %+v", st)
	}
}

func TestFlowItems(t *testing.T) {
	token := fakeJWT(t, map[string]any{"id": testUserID})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/shw/flow/items" || !requireAuthHeader(t, w, r, token) {
			return
		}
		q := r.URL.Query()
		if q.Get("path") != "/v1/tasks" || q.Get("kind") != "task" || q.Get("from") != "2026-12-01" || q.Has("to") {
			t.Errorf("unexpected query %v", q)
		}
		writeJSON(w, 200, map[string]any{"items": []map[string]any{{"id": "t1", "kind": "task", "project": "Alpha", "title": "Review", "dueAt": "2026-12-18T00:00:00.000Z", "url": "https://flow.example.invalid/t/1"}}})
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithToken(token))
	items, err := c.FlowItems(t.Context(), FlowItemsOptions{Path: "/v1/tasks", Kind: "task", From: "2026-12-01"})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].ID != "t1" || items[0].Project != "Alpha" || items[0].DueAt == "" {
		t.Fatalf("unexpected %+v", items)
	}
	for _, p := range []string{"v1/tasks", "//evil.example.invalid/x", "/a/../b", "/a?x=1", `/a\b`} {
		if _, err := c.FlowItems(t.Context(), FlowItemsOptions{Path: p}); err == nil {
			t.Errorf("path %q should be rejected", p)
		}
	}
}

func TestFlowItemsNotConfigured(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if n == 1 {
			writeJSON(w, 503, map[string]any{"status": 503, "message": "Flow connector is not configured on the server.", "data": map[string]any{"code": "flow_not_configured"}})
			return
		}
		writeJSON(w, 412, map[string]any{"status": 412, "message": "Flow API key is not configured.", "data": map[string]any{"code": "flow_key_missing"}})
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithToken(fakeJWT(t, map[string]any{"id": testUserID})))
	_, err := c.FlowItems(t.Context(), FlowItemsOptions{})
	if !IsFlowNotConfigured(err) {
		t.Fatalf("want not-configured error, got %v", err)
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Data["code"] != "flow_not_configured" {
		t.Fatalf("unexpected error data %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("503 must not be retried for FlowItems, hits=%d", hits.Load())
	}
	if _, err := c.FlowItems(t.Context(), FlowItemsOptions{}); !IsFlowNotConfigured(err) || StatusCode(err) != 412 {
		t.Fatalf("want 412, got %v", err)
	}
}

func TestFlowPublish(t *testing.T) {
	token := fakeJWT(t, map[string]any{"id": testUserID})
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/shw/flow/publish" || !requireAuthHeader(t, w, r, token) {
			return
		}
		hits.Add(1)
		var body map[string]any
		decodeBody(t, r, &body)
		if body["projectRef"] != "project-ref-1" || body["title"] != "Weekly report" || body["idempotencyKey"] != "pub-2026-w51" {
			t.Errorf("unexpected body %v", body)
		}
		keys, _ := body["attachmentKeys"].([]any)
		if len(keys) != 1 || keys[0] != "reports/2026/w51.xlsx" {
			t.Errorf("unexpected attachment keys %v", body["attachmentKeys"])
		}
		writeJSON(w, 200, map[string]any{"ok": true, "externalId": "post-1", "url": "https://flow.example.invalid/p/1", "duplicate": false})
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithToken(token))
	res, err := c.FlowPublish(t.Context(), FlowPublishRequest{
		ProjectRef: " project-ref-1 ", Title: "Weekly report", Body: "Summary", AttachmentKeys: []string{"reports/2026/w51.xlsx"}, IdempotencyKey: "pub-2026-w51",
	})
	if err != nil || !res.OK || res.ExternalID != "post-1" {
		t.Fatalf("res=%+v err=%v", res, err)
	}

	bad := []FlowPublishRequest{
		{Title: "t", IdempotencyKey: "k"},
		{ProjectRef: "p", IdempotencyKey: "k"},
		{ProjectRef: "p", Title: "t"},
		{ProjectRef: "p", Title: "t", IdempotencyKey: "bad key"},
		{ProjectRef: "p", Title: "t", IdempotencyKey: "k", Body: strings.Repeat("x", MaxFlowPublishBodyChars+1)},
		{ProjectRef: "p", Title: "t", IdempotencyKey: "k", AttachmentKeys: []string{"../secret"}},
		{ProjectRef: "p", Title: "t", IdempotencyKey: "k", AttachmentKeys: make([]string, MaxFlowAttachments+1)},
	}
	for i, req := range bad {
		if _, err := c.FlowPublish(t.Context(), req); err == nil {
			t.Errorf("case %d: expected validation error", i)
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("hits=%d", hits.Load())
	}
}

func TestFlowPublishNotRetried(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		writeJSON(w, 502, map[string]any{"status": 502, "message": "Flow API returned HTTP 500.", "data": map[string]any{"code": "flow_upstream_error"}})
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithToken(fakeJWT(t, map[string]any{"id": testUserID})))
	_, err := c.FlowPublish(t.Context(), FlowPublishRequest{ProjectRef: "p", Title: "t", IdempotencyKey: "k1"})
	if StatusCode(err) != 502 || hits.Load() != 1 {
		t.Fatalf("err=%v hits=%d", err, hits.Load())
	}
}
