package pbclient

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFlowStatus(t *testing.T) {
	token := fakeJWT(t, map[string]any{"id": testUserID})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/shw/flow/status" || !requireAuthHeader(t, w, r, token) {
			return
		}
		writeJSON(w, 200, map[string]any{
			"configured": true, "hasUserKey": false, "hasServerFallback": true, "baseUrl": "https://flow.example.invalid",
			"lastCalendarSync": "2026-12-17T01:00:00.000Z", "lastChatSync": "2026-12-17T01:02:00.000Z", "lastProjectsSync": "",
			"hasKey": true, "keySource": "env", "itemsPathConfigured": true,
		})
	}))
	defer srv.Close()
	st, err := newTestClient(t, srv, WithToken(token)).FlowStatus(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !st.Configured || !st.HasKey || st.BaseURL != "https://flow.example.invalid" || st.KeySource != "env" || !st.ItemsPathConfigured || st.PublishPathConfigured {
		t.Fatalf("unexpected %+v", st)
	}
	if st.HasUserKey || !st.HasServerFallback || st.LastCalendarSync != "2026-12-17T01:00:00.000Z" || st.LastChatSync == "" || st.LastProjectsSync != "" {
		t.Fatalf("unexpected v0.3.2 fields %+v", st)
	}
}

// flowRoute guards method, path and auth for a fake Flow route.
func flowRoute(t *testing.T, w http.ResponseWriter, r *http.Request, token, method, path string) bool {
	t.Helper()
	if r.Method != method || r.URL.Path != path {
		t.Errorf("unexpected request %s %s (want %s %s)", r.Method, r.URL.Path, method, path)
		http.NotFound(w, r)
		return false
	}
	return requireAuthHeader(t, w, r, token)
}

func TestFlowSyncNow(t *testing.T) {
	token := fakeJWT(t, map[string]any{"id": testUserID})
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !flowRoute(t, w, r, token, http.MethodPost, "/api/shw/flow/sync") {
			return
		}
		if hits.Add(1) == 1 {
			writeJSON(w, 200, map[string]any{"ok": true, "projects": 3, "calendars": 2, "events": 17, "chatRooms": 5, "messages": 40, "errors": []any{}})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": false, "projects": 3, "calendars": 0, "events": 0, "chatRooms": 5, "messages": 0,
			"errors": []map[string]any{{"job": "calendar", "status": 429, "code": "flow_backoff", "message": "Backing off"}}})
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithToken(token))
	res, err := c.FlowSyncNow(t.Context())
	if err != nil || !res.OK || res.Projects != 3 || res.Calendars != 2 || res.Events != 17 || res.ChatRooms != 5 || res.Messages != 40 || len(res.Errors) != 0 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	res, err = c.FlowSyncNow(t.Context())
	if err != nil || res.OK || len(res.Errors) != 1 || res.Errors[0].Job != "calendar" || res.Errors[0].Status != 429 || res.Errors[0].Code != "flow_backoff" {
		t.Fatalf("partial res=%+v err=%v", res, err)
	}
}

func TestFlowSyncNowNotRetried(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		writeJSON(w, 412, map[string]any{"status": 412, "message": "Flow API key is not configured.", "data": map[string]any{"code": "flow_key_missing"}})
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithToken(fakeJWT(t, map[string]any{"id": testUserID})))
	res, err := c.FlowSyncNow(t.Context())
	if !IsFlowNotConfigured(err) || hits.Load() != 1 || res.Errors == nil {
		t.Fatalf("err=%v hits=%d res=%+v", err, hits.Load(), res)
	}
	if _, err := newTestClient(t, srv).FlowSyncNow(t.Context()); !errors.Is(err, ErrNotAuthenticated) {
		t.Fatalf("want ErrNotAuthenticated, got %v", err)
	}
}

func TestFlowProjects(t *testing.T) {
	token := fakeJWT(t, map[string]any{"id": testUserID})
	var refreshes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !flowRoute(t, w, r, token, http.MethodGet, "/api/shw/flow/projects") {
			return
		}
		switch r.URL.Query().Get("refresh") {
		case "1":
			refreshes.Add(1)
		case "":
		default:
			t.Errorf("unexpected refresh %q", r.URL.RawQuery)
		}
		writeJSON(w, 200, map[string]any{"items": []map[string]any{
			{"projectId": "1001", "title": "Alpha", "projectUrl": "https://flow.example.invalid/p/1001", "syncedAt": "2026-12-17T00:00:00.000Z"},
			{"projectId": "1002", "title": "Beta"},
		}})
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithToken(token))
	items, err := c.FlowProjects(t.Context(), false)
	if err != nil || len(items) != 2 || items[0].ProjectID != "1001" || items[0].Title != "Alpha" || items[0].ProjectURL == "" || items[1].SyncedAt != "" {
		t.Fatalf("items=%+v err=%v", items, err)
	}
	if _, err := c.FlowProjects(t.Context(), true); err != nil || refreshes.Load() != 1 {
		t.Fatalf("refresh err=%v refreshes=%d", err, refreshes.Load())
	}
}

func TestFlowProjectsEmptyAndRateLimited(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			writeJSON(w, 200, map[string]any{})
			return
		}
		writeJSON(w, 429, map[string]any{"status": 429, "message": "Flow API rate limit", "data": map[string]any{"code": "flow_rate_limited", "retryAfter": 30}})
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithToken(fakeJWT(t, map[string]any{"id": testUserID})))
	items, err := c.FlowProjects(t.Context(), false)
	if err != nil || items == nil || len(items) != 0 {
		t.Fatalf("items=%v err=%v", items, err)
	}
	_, err = c.FlowProjects(t.Context(), true)
	if !IsFlowRateLimited(err) || hits.Load() != 2 {
		t.Fatalf("want a single non-retried 429, err=%v hits=%d", err, hits.Load())
	}
}

func TestFlowCalendars(t *testing.T) {
	token := fakeJWT(t, map[string]any{"id": testUserID})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !flowRoute(t, w, r, token, http.MethodGet, "/api/shw/flow/calendars") {
			return
		}
		if r.URL.RawQuery != "" {
			t.Errorf("unexpected query %q", r.URL.RawQuery)
		}
		writeJSON(w, 200, map[string]any{"items": []map[string]any{{
			"calendarSrno": "77", "calendarName": "Team", "calendarType": "GROUP", "calendarRole": "OWNER",
			"groupKind": "PROJECT", "color": "#336699", "colaboSrno": "1001", "syncedAt": "2026-12-17T00:00:00.000Z",
		}}})
	}))
	defer srv.Close()
	cals, err := newTestClient(t, srv, WithToken(token)).FlowCalendars(t.Context())
	if err != nil || len(cals) != 1 {
		t.Fatalf("cals=%+v err=%v", cals, err)
	}
	c := cals[0]
	if c.CalendarSrno != "77" || c.CalendarName != "Team" || c.CalendarType != "GROUP" || c.CalendarRole != "OWNER" || c.GroupKind != "PROJECT" || c.Color != "#336699" || c.ColaboSrno != "1001" || c.SyncedAt == "" {
		t.Fatalf("unexpected %+v", c)
	}
}

func TestFlowCalendarEvents(t *testing.T) {
	token := fakeJWT(t, map[string]any{"id": testUserID})
	start := time.Date(2026, 12, 14, 0, 0, 0, 0, time.FixedZone("KST", 9*3600))
	end := start.Add(7 * 24 * time.Hour)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !flowRoute(t, w, r, token, http.MethodGet, "/api/shw/flow/calendar") {
			return
		}
		n := hits.Add(1)
		q := r.URL.Query()
		if n == 1 {
			if q.Get("start") != "2026-12-13T15:00:00Z" || q.Get("end") != "2026-12-20T15:00:00Z" || q.Get("refresh") != "1" {
				t.Errorf("unexpected query %v", q)
			}
		} else if r.URL.RawQuery != "" {
			t.Errorf("zero window must send no query, got %q", r.URL.RawQuery)
		}
		writeJSON(w, 200, map[string]any{"items": []map[string]any{{
			"ekey": "5001_20261215100000", "eventSrno": "5001", "calendarSrno": "77", "repeatSrno": "", "eventName": "Standup",
			"eventBody": "Daily", "start": "2026-12-15T01:00:00.000Z", "end": "2026-12-15T01:30:00.000Z",
			"startRaw": "20261215100000", "endRaw": "20261215103000", "allDay": false, "timezone": "GMT+09:00",
			"location": "Room 1", "attendees": []map[string]any{{"id": "u1", "name": "Member One", "status": "Y"}},
			"colaboSrno": "1001", "eventColor": "#ff0000", "detailAt": "2026-12-15T00:00:00.000Z",
		}, {"ekey": "5002_20261216", "eventSrno": "5002", "eventName": "Holiday", "start": "2026-12-15T15:00:00.000Z", "end": "2026-12-16T14:59:59.000Z", "allDay": true}}})
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithToken(token))
	evs, err := c.FlowCalendarEvents(t.Context(), start, end, true)
	if err != nil || len(evs) != 2 {
		t.Fatalf("evs=%+v err=%v", evs, err)
	}
	ev := evs[0]
	if ev.EKey != "5001_20261215100000" || ev.EventSrno != "5001" || ev.StartRaw != "20261215100000" || ev.Timezone != "GMT+09:00" ||
		len(ev.Attendees) != 1 || ev.Attendees[0].Name != "Member One" || ev.Location != "Room 1" || ev.ColaboSrno != "1001" {
		t.Fatalf("unexpected %+v", ev)
	}
	if !ev.StartTime().Equal(time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC)) || !ev.EndTime().Equal(time.Date(2026, 12, 15, 1, 30, 0, 0, time.UTC)) {
		t.Fatalf("times %v %v", ev.StartTime(), ev.EndTime())
	}
	if !evs[1].AllDay || evs[1].Attendees == nil {
		t.Fatalf("unexpected %+v", evs[1])
	}
	if _, err := c.FlowCalendarEvents(t.Context(), time.Time{}, time.Time{}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := c.FlowCalendarEvents(t.Context(), end, start, false); err == nil {
		t.Fatal("end before start must be rejected")
	}
	if _, err := c.FlowCalendarEvents(t.Context(), start, start.Add(MaxFlowCalendarRange+time.Hour), false); err == nil {
		t.Fatal("oversized window must be rejected")
	}
	if hits.Load() != 2 {
		t.Fatalf("hits=%d", hits.Load())
	}
}

func TestFlowCreateCalendarEvent(t *testing.T) {
	token := fakeJWT(t, map[string]any{"id": testUserID})
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !flowRoute(t, w, r, token, http.MethodPost, "/api/shw/flow/calendar/events") {
			return
		}
		hits.Add(1)
		var body map[string]any
		decodeBody(t, r, &body)
		if body["calendarSrno"] != "77" || body["eventName"] != "Review" || body["eventBody"] != "Agenda" || body["allDay"] != false ||
			body["start"] != "2026-12-18T01:00:00Z" || body["end"] != "2026-12-18T02:00:00Z" || body["location"] != "Room 2" ||
			body["public"] != false || body["idempotencyKey"] != "cal-1" {
			t.Errorf("unexpected body %v", body)
		}
		if _, ok := body["publicName"]; ok {
			t.Errorf("nil publicName must be omitted: %v", body)
		}
		rep, _ := body["repeatEvents"].(map[string]any)
		if rep["repeatType"] != "WEEKLY" {
			t.Errorf("repeatEvents = %v", body["repeatEvents"])
		}
		writeJSON(w, 200, map[string]any{"ok": true, "eventSrno": "9001", "repeatSrno": "300", "ekey": "9001_20261218100000", "duplicate": false})
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithToken(token))
	pub := false
	start := time.Date(2026, 12, 18, 10, 0, 0, 0, time.FixedZone("KST", 9*3600))
	res, err := c.FlowCreateCalendarEvent(t.Context(), FlowCreateEventRequest{
		CalendarSrno: " 77 ", EventName: " Review ", EventBody: "Agenda", Start: start, End: start.Add(time.Hour),
		Location: "Room 2", Public: &pub, RepeatEvents: json.RawMessage(`{"repeatType":"WEEKLY"}`), IdempotencyKey: "cal-1",
	})
	if err != nil || !res.OK || res.EventSrno != "9001" || res.RepeatSrno != "300" || res.EKey == "" || res.Duplicate {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	valid := FlowCreateEventRequest{CalendarSrno: "77", EventName: "x", Start: start}
	bad := []func(r *FlowCreateEventRequest){
		func(r *FlowCreateEventRequest) { r.CalendarSrno = "" },
		func(r *FlowCreateEventRequest) { r.CalendarSrno = "a/b" },
		func(r *FlowCreateEventRequest) { r.EventName = " " },
		func(r *FlowCreateEventRequest) { r.EventName = strings.Repeat("x", MaxFlowEventNameChars+1) },
		func(r *FlowCreateEventRequest) { r.EventBody = strings.Repeat("x", MaxFlowEventBodyChars+1) },
		func(r *FlowCreateEventRequest) { r.Location = strings.Repeat("x", MaxFlowLocationChars+1) },
		func(r *FlowCreateEventRequest) { r.Start = time.Time{} },
		func(r *FlowCreateEventRequest) { r.End = start.Add(-time.Minute) },
		func(r *FlowCreateEventRequest) { r.IdempotencyKey = "bad key" },
		func(r *FlowCreateEventRequest) { r.RepeatEvents = json.RawMessage(`{bad`) },
		func(r *FlowCreateEventRequest) { r.RepeatEvents = json.RawMessage(`"daily"`) },
	}
	for i, mut := range bad {
		req := valid
		mut(&req)
		if _, err := c.FlowCreateCalendarEvent(t.Context(), req); err == nil {
			t.Errorf("case %d: expected validation error", i)
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("hits=%d", hits.Load())
	}
}

func TestFlowCreateCalendarEventNotRetried(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		writeJSON(w, 502, map[string]any{"status": 502, "message": "Flow API error", "data": map[string]any{"code": "flow_upstream_error", "flowCode": "E500"}})
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithToken(fakeJWT(t, map[string]any{"id": testUserID})))
	_, err := c.FlowCreateCalendarEvent(t.Context(), FlowCreateEventRequest{CalendarSrno: "77", EventName: "x", Start: time.Now(), AllDay: true})
	var apiErr *APIError
	if StatusCode(err) != 502 || hits.Load() != 1 || !errors.As(err, &apiErr) || apiErr.Data["flowCode"] != "E500" {
		t.Fatalf("err=%v hits=%d", err, hits.Load())
	}
}

func TestFlowChatRooms(t *testing.T) {
	token := fakeJWT(t, map[string]any{"id": testUserID})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !flowRoute(t, w, r, token, http.MethodGet, "/api/shw/flow/chats") {
			return
		}
		if r.URL.Query().Get("refresh") != "1" {
			t.Errorf("refresh missing: %q", r.URL.RawQuery)
		}
		writeJSON(w, 200, map[string]any{"items": []map[string]any{
			{"roomId": "r2", "title": "Ops", "roomType": "GROUP", "projectId": "1001", "participantCount": 4, "unreadCount": 2, "lastMessage": "hi", "lastMessageAt": "2026-12-17T02:00:00.000Z"},
			{"roomId": "r1", "title": "Direct", "participantCount": 2, "lastMessageAt": "2026-12-16T02:00:00.000Z"},
		}})
	}))
	defer srv.Close()
	rooms, err := newTestClient(t, srv, WithToken(token)).FlowChatRooms(t.Context(), true)
	if err != nil || len(rooms) != 2 || rooms[0].RoomID != "r2" || rooms[0].UnreadCount != 2 || rooms[0].ParticipantCount != 4 || rooms[0].ProjectID != "1001" || rooms[1].Title != "Direct" {
		t.Fatalf("rooms=%+v err=%v", rooms, err)
	}
}

func TestFlowChatMessages(t *testing.T) {
	token := fakeJWT(t, map[string]any{"id": testUserID})
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !flowRoute(t, w, r, token, http.MethodGet, "/api/shw/flow/chats/room:42/messages") {
			return
		}
		n := hits.Add(1)
		q := r.URL.Query()
		wantLimit := map[int32]string{1: "50", 2: "300", 3: "20"}[n]
		if q.Get("limit") != wantLimit || (n == 3) != (q.Get("refresh") == "1") {
			t.Errorf("call %d: unexpected query %v", n, q)
		}
		writeJSON(w, 200, map[string]any{"items": []map[string]any{
			{"messageId": "m1", "roomId": "room:42", "registerId": "u1", "registerName": "Member One", "contents": "first", "registeredAt": "2026-12-17T01:00:00.000Z", "registeredRaw": "20261217100000",
				"attachments": []map[string]any{{"id": "f1", "name": "a.pdf", "size": 1234, "type": "application/pdf"}}},
			{"messageId": "m2", "roomId": "room:42", "contents": "second", "registeredAt": "2026-12-17T01:05:00.000Z"},
		}})
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithToken(token))
	msgs, err := c.FlowChatMessages(t.Context(), "room:42", 0, false)
	if err != nil || len(msgs) != 2 || msgs[0].MessageID != "m1" || len(msgs[0].Attachments) != 1 || msgs[0].Attachments[0].Size != 1234 ||
		msgs[1].Attachments == nil || !msgs[0].RegisteredTime().Before(msgs[1].RegisteredTime()) {
		t.Fatalf("msgs=%+v err=%v", msgs, err)
	}
	if _, err := c.FlowChatMessages(t.Context(), "room:42", 10000, false); err != nil {
		t.Fatal(err)
	}
	if _, err := c.FlowChatMessages(t.Context(), " room:42 ", 20, true); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", "a/b", "../x", "room 1", strings.Repeat("r", 129)} {
		if _, err := c.FlowChatMessages(t.Context(), id, 10, false); err == nil {
			t.Errorf("room id %q should be rejected", id)
		}
	}
	if hits.Load() != 3 {
		t.Fatalf("hits=%d", hits.Load())
	}
}

func TestFlowSendChatMessage(t *testing.T) {
	token := fakeJWT(t, map[string]any{"id": testUserID})
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !flowRoute(t, w, r, token, http.MethodPost, "/api/shw/flow/chats/r1/messages") {
			return
		}
		if hits.Add(1) > 1 {
			writeJSON(w, 502, map[string]any{"status": 502, "message": "Flow API rejected the key", "data": map[string]any{"code": "flow_auth_failed"}})
			return
		}
		var body map[string]any
		decodeBody(t, r, &body)
		if len(body) != 1 || body["contents"] != "hello team" {
			t.Errorf("unexpected body %v", body)
		}
		writeJSON(w, 200, map[string]any{"ok": true, "messageId": "m-100"})
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithToken(token))
	res, err := c.FlowSendChatMessage(t.Context(), "r1", "hello team")
	if err != nil || !res.OK || res.MessageID != "m-100" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if _, err := c.FlowSendChatMessage(t.Context(), "r1", "again"); StatusCode(err) != 502 || hits.Load() != 2 {
		t.Fatalf("send must not be retried: err=%v hits=%d", err, hits.Load())
	}
	for _, tc := range []struct{ room, text string }{{"r1", " "}, {"r1", strings.Repeat("x", MaxFlowChatChars+1)}, {"bad/room", "x"}} {
		if _, err := c.FlowSendChatMessage(t.Context(), tc.room, tc.text); err == nil {
			t.Errorf("%q/%d chars should be rejected", tc.room, len(tc.text))
		}
	}
	if hits.Load() != 2 {
		t.Fatalf("hits=%d", hits.Load())
	}
}

func TestFlowItemsMergedCache(t *testing.T) {
	token := fakeJWT(t, map[string]any{"id": testUserID})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !flowRoute(t, w, r, token, http.MethodGet, "/api/shw/flow/items") {
			return
		}
		if r.URL.Query().Get("project") != "Alpha" || r.URL.Query().Has("path") {
			t.Errorf("unexpected query %q", r.URL.RawQuery)
		}
		writeJSON(w, 200, map[string]any{"items": []map[string]any{
			{"id": "5001_20261215100000", "kind": "event", "project": "Alpha", "title": "Standup", "dueAt": "2026-12-15T01:00:00.000Z", "endsAt": "2026-12-15T01:30:00.000Z"},
			{"id": "1001", "kind": "project", "project": "Alpha", "title": "Alpha", "url": "https://flow.example.invalid/p/1001"},
		}})
	}))
	defer srv.Close()
	items, err := newTestClient(t, srv, WithToken(token)).FlowItems(t.Context(), FlowItemsOptions{Project: "Alpha"})
	if err != nil || len(items) != 2 || items[0].Kind != "event" || items[1].Kind != "project" || items[0].EndsAt == "" {
		t.Fatalf("items=%+v err=%v", items, err)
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
