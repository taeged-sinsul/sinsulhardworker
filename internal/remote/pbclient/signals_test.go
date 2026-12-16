package pbclient

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestListSignals(t *testing.T) {
	token := fakeJWT(t, map[string]any{"id": testUserID})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/shw/signals" || !requireAuthHeader(t, w, r, token) {
			return
		}
		q := r.URL.Query()
		if q.Get("status") != "pending" || q.Get("limit") != "500" || q.Get("due") != "1" {
			t.Errorf("unexpected query %v", q)
		}
		writeJSON(w, 200, map[string]any{"items": []map[string]any{{
			"id": "sig1", "signalType": "watcher_match", "title": "New notice", "status": "pending",
			"deliverAt": "2026-12-17T00:00:00.000Z", "dedupeKey": "watcher:w1:abc",
			"payload": map[string]any{
				"watcherId": "w1", "sourceUrl": "https://board.example.invalid/p/1", "keywords": []string{"budget"},
				"targetProjectRef": "project-ref", "s3Keys": []map[string]any{{"bucket": "shw-archive", "key": "attachments/2026/12/a_b.pdf", "sizeBytes": 10}},
			},
		}}})
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithToken(token))
	items, err := c.ListSignals(t.Context(), SignalListOptions{Status: SignalPending, Limit: 1000, DueOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].ID != "sig1" {
		t.Fatalf("unexpected %+v", items)
	}
	want := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	if !items[0].DeliverTime().Equal(want) {
		t.Fatalf("deliver time %v", items[0].DeliverTime())
	}
	p, err := items[0].WatcherPayload()
	if err != nil {
		t.Fatal(err)
	}
	if p.WatcherID != "w1" || len(p.S3Keys) != 1 || p.S3Keys[0].Key != "attachments/2026/12/a_b.pdf" || p.Keywords[0] != "budget" {
		t.Fatalf("unexpected payload %+v", p)
	}
	if _, err := (Signal{SignalType: "other"}).WatcherPayload(); err == nil {
		t.Fatal("expected type mismatch error")
	}
	if _, err := c.ListSignals(t.Context(), SignalListOptions{Status: "bogus"}); err == nil {
		t.Fatal("expected invalid status error")
	}
}

func TestAckSignal(t *testing.T) {
	token := fakeJWT(t, map[string]any{"id": testUserID})
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/shw/signals/ack" || !requireAuthHeader(t, w, r, token) {
			return
		}
		hits.Add(1)
		var body map[string]string
		decodeBody(t, r, &body)
		if body["id"] == "sigdone" {
			writeJSON(w, 409, map[string]any{"status": 409, "message": "Cannot move a signal from 'done' to 'delivered'."})
			return
		}
		if body["id"] != "sig1" || body["status"] != "done" {
			t.Errorf("unexpected body %v", body)
		}
		writeJSON(w, 200, map[string]any{"id": "sig1", "status": "done", "signalType": "watcher_match"})
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithToken(token))
	s, err := c.AckSignal(t.Context(), " sig1 ", SignalDone)
	if err != nil || s.Status != SignalDone {
		t.Fatalf("s=%+v err=%v", s, err)
	}
	if _, err := c.AckSignal(t.Context(), "sigdone", SignalDelivered); !IsConflict(err) {
		t.Fatalf("want 409, got %v", err)
	}
	if _, err := c.AckSignal(t.Context(), "sig1", SignalPending); err == nil {
		t.Fatal("pending is not an ack status")
	}
	if _, err := c.AckSignal(t.Context(), "bad id!", SignalDone); err == nil {
		t.Fatal("expected invalid id error")
	}
	if hits.Load() != 2 {
		t.Fatalf("hits=%d", hits.Load())
	}
}

func TestEmitSignal(t *testing.T) {
	token := fakeJWT(t, map[string]any{"id": testUserID})
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/shw/signals/emit" || !requireAuthHeader(t, w, r, token) {
			return
		}
		n := hits.Add(1)
		var body map[string]any
		decodeBody(t, r, &body)
		if body["dedupeKey"] == "retry-me" && n == 1 {
			writeJSON(w, 502, map[string]any{"status": 502, "message": "bad gateway"})
			return
		}
		if body["signalType"] != "report_ready" || body["deliverAt"] != "2026-12-17T00:00:00Z" {
			t.Errorf("unexpected body %v", body)
		}
		writeJSON(w, 200, map[string]any{"signal": map[string]any{"id": "s9", "signalType": "report_ready", "status": "pending", "dedupeKey": body["dedupeKey"]}, "duplicate": n > 2})
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithToken(token))
	kst := time.FixedZone("KST", 9*3600)
	req := EmitSignalRequest{SignalType: "report_ready", Title: "Weekly report", Payload: map[string]int{"week": 51}, DeliverAt: time.Date(2026, 12, 17, 9, 0, 0, 0, kst), DedupeKey: "retry-me"}
	res, err := c.EmitSignal(t.Context(), req)
	if err != nil || res.Signal.ID != "s9" || res.Duplicate {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if hits.Load() != 2 {
		t.Fatalf("dedupe-keyed emit should retry once, hits=%d", hits.Load())
	}
	res, err = c.EmitSignal(t.Context(), req)
	if err != nil || !res.Duplicate {
		t.Fatalf("expected duplicate, res=%+v err=%v", res, err)
	}
	if _, err := c.EmitSignal(t.Context(), EmitSignalRequest{SignalType: "Bad Type"}); err == nil {
		t.Fatal("expected invalid type error")
	}
	if _, err := c.EmitSignal(t.Context(), EmitSignalRequest{SignalType: "x", DedupeKey: "bad key!"}); err == nil {
		t.Fatal("expected invalid dedupe key error")
	}
}

func TestEmitSignalWithoutDedupeIsNotRetried(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		writeJSON(w, 503, map[string]any{"status": 503, "message": "busy"})
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithToken(fakeJWT(t, map[string]any{"id": testUserID})))
	if _, err := c.EmitSignal(t.Context(), EmitSignalRequest{SignalType: "ping"}); StatusCode(err) != 503 || hits.Load() != 1 {
		t.Fatalf("err=%v hits=%d", err, hits.Load())
	}
}

func TestRunWatchers(t *testing.T) {
	token := fakeJWT(t, map[string]any{"id": testUserID})
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/shw/watchers/run" || !requireAuthHeader(t, w, r, token) {
			return
		}
		if hits.Add(1) == 2 {
			writeJSON(w, 409, map[string]any{"status": 409, "message": "A watcher run is already in progress."})
			return
		}
		writeJSON(w, 200, map[string]any{"checked": 2, "discovered": 3, "matched": 1, "signalsCreated": 1, "errors": []map[string]any{{"watcherId": "w2", "name": "Board", "error": "endpoint returned HTTP 500"}}})
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithToken(token))
	res, err := c.RunWatchers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if res.Checked != 2 || res.Discovered != 3 || res.Matched != 1 || res.SignalsCreated != 1 || len(res.Errors) != 1 || res.Errors[0].WatcherID != "w2" {
		t.Fatalf("unexpected %+v", res)
	}
	if _, err := c.RunWatchers(t.Context()); !IsConflict(err) {
		t.Fatalf("want 409, got %v", err)
	}
	if hits.Load() != 2 {
		t.Fatalf("RunWatchers must not retry, hits=%d", hits.Load())
	}
}
