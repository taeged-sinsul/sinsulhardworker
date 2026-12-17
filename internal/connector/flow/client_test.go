package flow

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type credential string

func (c credential) Load(name string) ([]byte, error) {
	if name != "flow_api_key" {
		return nil, fmt.Errorf("wrong credential name")
	}
	return []byte(c), nil
}

func TestDirectClient(t *testing.T) {
	key := rand.Text()
	posts := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-flow-api-key") != key || r.Header.Get("Authorization") != "" {
			t.Error("wrong credential")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/list":
			fmt.Fprint(w, `{"items":[{"id":"ev","kind":"calendar","ends_at":"2026-05-03T10:00:00Z","title":"Meeting"}]}`)
		case "GET /api/calendar":
			fmt.Fprint(w, `[{"id":"ev","kind":"calendar","dueAt":"","endsAt":"2026-05-03T10:00:00Z","title":"Meeting"}]`)
		case "POST /api/target/send":
			var p struct {
				ProjectRef     string   `json:"projectRef"`
				IdempotencyKey string   `json:"idempotencyKey"`
				Attachments    []string `json:"attachments"`
			}
			if err := json.NewDecoder(r.Body).Decode(&p); err != nil || p.ProjectRef != "target" || len(p.Attachments) != 1 || p.Attachments[0] != "doc" {
				t.Error("bad publish request", err)
			}
			id := r.Header.Get("Idempotency-Key")
			if id == "" || id != p.IdempotencyKey {
				t.Error("missing key")
			}
			_, exists := posts[id]
			if !exists {
				posts[id] = rand.Text()
			}
			if exists {
				fmt.Fprintf(w, `{"externalId":%q,"duplicate":true,"idempotencyKey":%q}`, posts[id], id)
			} else {
				fmt.Fprintf(w, `{"id":%q}`, posts[id])
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := DirectClient{BaseURL: srv.URL + "/api/", ItemsPath: "/list", PublishPath: "{projectRef}/send", Credentials: credential(key)}
	list, err := c.FetchItems(t.Context())
	if err != nil || len(list) != 1 || list[0].Kind != Calendar {
		t.Fatal(list, err)
	}
	ev := list[0]
	c.ItemsPath = "calendar"
	events, err := c.FetchItems(t.Context())
	if err != nil || len(events) != 1 || events[0] != ev {
		t.Fatal(events, err)
	}
	sig := CalendarEventToSignal(ev, "team")
	if sig.DedupeKey != "flow:cal:ev:2026-05-03T10:00:00Z" || sig.SignalType != "meeting_minutes" || !sig.DeliverAt.Equal(ev.EndsAt) || !strings.Contains(sig.PayloadJSON, "team") || sig.ID != CalendarEventToSignal(ev, "changed").ID {
		t.Fatal(sig)
	}
	ev.EndsAt = ev.EndsAt.Add(time.Hour)
	if sig.ID == CalendarEventToSignal(ev, "team").ID {
		t.Fatal("rescheduled event suppressed")
	}
	p := PublishRequest{ProjectRef: "target", Title: "Review", Body: "draft", AttachmentNames: []string{"doc"}, IdempotencyKey: rand.Text()}
	a, err := c.Publish(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.Publish(t.Context(), p)
	if err != nil || a.ID != b.ID || !b.Duplicate || b.IdempotencyKey != p.IdempotencyKey {
		t.Fatal(a, b, err)
	}
}

func TestMixedFlowItems(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"items":[
			{"id":"a","kind":"announcement","dueAt":"someday","projectRef":"team"},
			{"id":"b","kind":"calendar","endsAt":"bad date","due_at":"2026-05-03"},
			{"id":"c","kind":" TASK ","dueAt":1700000000,"endsAt":1700000000123},
			{"id":"d","type":"event","ends_at":"2026-05-03 10:00:00.000Z"}
		]}`)
	}))
	defer srv.Close()
	c := DirectClient{BaseURL: srv.URL, ItemsPath: "/items", Credentials: credential(rand.Text())}
	items, err := c.FetchItems(t.Context())
	if err != nil || len(items) != 4 || items[0].Kind != Post || !items[0].DueAt.IsZero() || items[0].Project != "team" ||
		!items[1].EndsAt.IsZero() || items[1].DueAt.Format(time.DateOnly) != "2026-05-03" ||
		items[2].Kind != Task || items[2].DueAt.Unix() != 1700000000 || items[2].EndsAt.UnixMilli() != 1700000000123 ||
		items[3].Kind != Calendar || items[3].EndsAt.Hour() != 10 {
		t.Fatal(items, err)
	}
}

func TestFlowErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "/leak", http.StatusTemporaryRedirect)
		case "/leak":
			t.Error("followed redirect")
		case "/bad":
			fmt.Fprint(w, `{"items":[{"kind":"calendar"}]}`)
		case "/invalid":
			fmt.Fprint(w, "{")
		default:
			http.Error(w, "private response", http.StatusUnauthorized)
		}
	}))
	defer srv.Close()
	c := DirectClient{BaseURL: srv.URL, Credentials: credential(rand.Text())}
	for _, path := range []string{"/redirect", "/bad", "/invalid", "/denied", "//example.invalid/list", "https://example.invalid/list", "../bad"} {
		c.ItemsPath = path
		if _, err := c.FetchItems(t.Context()); err == nil || strings.Contains(err.Error(), "private response") {
			t.Fatal(path, err)
		}
	}
	c.BaseURL = "http://example.invalid"
	if _, err := c.endpoint("items"); err == nil {
		t.Fatal("accepted insecure base")
	}
	if _, err := c.Publish(t.Context(), PublishRequest{}); err == nil {
		t.Fatal("empty publish")
	}
}

func testFlowClient(t *testing.T, handler http.HandlerFunc) *DirectClient {
	t.Helper()
	key := rand.Text()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-flow-api-key") != key || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected Flow headers")
		}
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	return &DirectClient{BaseURL: srv.URL, Credentials: credential(key)}
}

func success(w http.ResponseWriter, data string) {
	fmt.Fprintf(w, `{"response":{"success":true,"code":200,"message":"ok","data":%s,"error":null}}`, data)
}

func TestFlowEnvelopeErrors(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   error
	}{
		{401, "private response", ErrUnauthorized},
		{403, "", ErrForbidden},
		{429, "", ErrRateLimited},
		{200, `{"response":{"success":false,"error":{"code":"UNAUTHENTICATED"}}}`, ErrUnauthorized},
		{200, `{"response":{"success":false,"error":{"code":"UNAUTHORIZED_ERROR"}}}`, ErrUnauthorized},
		{200, `{"response":{"success":false,"error":{"code":"FORBIDDEN_ERROR"}}}`, ErrForbidden},
		{200, `{"response":{"success":false,"error":{"code":"PERMISSION_DENIED"}}}`, ErrForbidden},
		{200, `{"response":{"success":false,"error":{"code":"RATE_LIMITED"}}}`, ErrRateLimited},
		{200, `{"response":{"success":false,"code":401,"message":"private","error":{"code":"BAD_KEY","message":"private"}}}`, ErrUnauthorized},
		{200, `{"response":{"success":false,"code":"403","error":{"message":"private"}}}`, ErrForbidden},
		{200, `{"response":{"success":false,"code":200,"error":{"code":"RATE_LIMIT_EXCEEDED","message":"private"}}}`, ErrRateLimited},
		{400, `{"response":{"success":false,"code":400,"error":{"code":"INVALID_API_KEY"}}}`, ErrUnauthorized},
		{200, `{"response":{"success":false,"data":{"projects":[]},"error":{"code":"OTHER","message":"private"}}}`, nil},
		{200, `{"response":{"success":true,"data":null}}`, errInvalidResponse},
	} {
		c := testFlowClient(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.status); fmt.Fprint(w, tc.body) })
		if _, err := c.FetchProjects(t.Context()); err == nil || strings.Contains(err.Error(), "private") || tc.want != nil && !errors.Is(err, tc.want) {
			t.Errorf("HTTP %d got %v, want %v", tc.status, err, tc.want)
		}
	}
}

func TestFlowProjectsAndItems(t *testing.T) {
	base := DirectClient{ItemsPath: "/items", PublishPath: "/publish"}
	if u, err := base.endpoint("/user/projects"); err != nil || u != "https://api.flow.team/user/projects" || base.customPath(base.ItemsPath) || base.customPath(base.PublishPath) {
		t.Fatal(u, err)
	}
	c := testFlowClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/projects":
			switch r.URL.Query().Get("cursor") {
			case "0":
				success(w, `{"projects":[{"projectId":9007199254740993,"title":"First","projectUrl":"https://example.test/a"}],"hasNext":true,"lastCursor":8}`)
			case "8":
				success(w, `{"projects":[{"projectId":"002","title":"Second"}],"hasNext":true,"lastCursor":-1}`)
			default:
				t.Error("unexpected cursor")
				http.NotFound(w, r)
			}
		case "/user/calendars/events":
			success(w, `{"events":[{"eventSrno":"event","eventName":"Review","eventBody":"Notes","colaboSrno":"002","eventStartDateTime":"20260601090000","eventFinishDateTime":"20260601100000"}]}`)
		default:
			t.Error("unexpected path")
			http.NotFound(w, r)
		}
	})
	items, err := c.FetchItems(t.Context())
	if err != nil || len(items) != 3 || items[0].Kind != Calendar || items[0].ID != "event" ||
		items[0].Summary != "Notes" || items[0].Project != "002" || items[0].DueAt.UTC().Hour() != 0 || items[0].EndsAt.UTC().Hour() != 1 ||
		items[1].Kind != ProjectKind || items[1].Project != "9007199254740993" || items[1].URL != "https://example.test/a" || items[2].Title != "Second" {
		t.Fatal(items, err)
	}
}

func TestFlowCalendar(t *testing.T) {
	start := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	if !ParseTime("20260601090000").Equal(start) || !ParseTime("20260231090000").IsZero() {
		t.Fatal("bad compact timestamp")
	}
	const event = `{"eventSrno":"101","calendarSrno":7,"repeatSrno":"5","repeatInstanceId":"A","eventName":"Review","eventBody":"Notes","eventStartDateTime":"20260601090000","eventFinishDateTime":"20260601100000","allDayYn":"Y","gmtTime":"GMT+09:00","timezone":"Asia/Seoul","calendarName":"Work","calendarColor":"00AA00","colaboSrno":12}`
	c := testFlowClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.Method + " " + r.URL.Path {
		case "GET /user/calendars":
			success(w, `{"editableCalendars":[{"calendarSrno":7,"calendarName":"Work","calendarRole":"OWNER","calendarType":"PERSONAL","calendarColor":"00AA00"}],"viewOnlyCalendars":[{"calendarSrno":"8"}],"projectCalendars":[{"calendarSrno":"9","colaboSrno":"12"}]}`)
		case "GET /user/calendars/events":
			if q.Get("startDateTime") != "20260601090000" || q.Get("endDateTime") != "20260601100000" || q.Get("pageSize") != "100" {
				t.Error(q)
			}
			switch q.Get("cursor") {
			case "0":
				success(w, `{"events":[`+event+`],"hasNext":true,"lastCursor":1}`)
			case "1":
				success(w, `{"events":[`+strings.Replace(event, `"A"`, `"B"`, 1)+`],"hasNext":true,"lastCursor":-1}`)
			default:
				t.Error(q)
				http.NotFound(w, r)
			}
		case "GET /user/calendars/events/101":
			if q.Get("eventStartDateTime") != "20260601090000" || q.Get("eventFinishDateTime") != "20260601100000" {
				t.Error(q)
			}
			success(w, `{"event":`+strings.TrimSuffix(event, "}")+`,"location":"Room","attendances":[{"attendanceName":"Organizer"},{"attendanceInfo":"guest"}]}}`)
		case "POST /user/calendars/events":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil ||
				body["calendarSrno"] != "7" || body["eventName"] != "Review" || body["eventBody"] != "Notes" || body["location"] != "Room" ||
				body["allDayYn"] != "N" || body["publicYn"] != "Y" || body["publicNameYn"] != "N" || body["gmtTime"] != "GMT+09:00" ||
				body["eventStartTimestamp"] != "20260601090000" || body["eventFinishTimestamp"] != "20260601100000" || body["repeatEvents"] == nil {
				t.Error(body, err)
			}
			success(w, `{"eventSrno":101,"repeatSrno":"5"}`)
		default:
			t.Error(r.URL.Path)
			http.NotFound(w, r)
		}
	})
	ctx := t.Context()
	cal, err := c.FetchCalendars(ctx)
	if err != nil || len(cal) != 3 || cal[0].Group != "editable" || cal[0].CalendarRole != "OWNER" || cal[0].Color != "00AA00" || cal[1].Group != "viewOnly" || cal[2].Group != "project" || cal[2].ColaboSrno != "12" {
		t.Fatal(cal, err)
	}
	events, err := c.FetchCalendarEvents(ctx, start, end)
	if err != nil || len(events) != 2 || events[0].EventKey == events[1].EventKey {
		t.Fatal(events, err)
	}
	e := events[0]
	if !e.AllDay || e.CalendarSrno != "7" || !e.StartAt.Equal(start) || !e.EndAt.Equal(end) || e.Color != "00AA00" || e.Timezone != "Asia/Seoul" || e.RepeatInstanceID != "A" || e.ColaboSrno != "12" {
		t.Fatal(e)
	}
	detail, err := c.FetchCalendarEvent(ctx, e.EventSrno, e.StartRaw, e.EndRaw)
	if err != nil || detail.Location != "Room" || strings.Join(detail.Attendees, ",") != "Organizer,guest" {
		t.Fatal(detail, err)
	}
	result, err := c.CreateCalendarEvent(ctx, CreateEventRequest{CalendarSrno: "7", Title: "Review", Body: "Notes", Location: "Room", StartAt: start, EndAt: end, Public: true, RepeatEvents: []RepeatEvent{{RepeatType: "DAILY", RepeatPeriod: "1"}}})
	if err != nil || result.EventSrno != "101" || result.RepeatSrno != "5" {
		t.Fatal(result, err)
	}
}

func TestFlowChat(t *testing.T) {
	c := testFlowClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.Method + " " + r.URL.Path {
		case "GET /user/chats":
			if q.Get("cursor") != "0" || q.Get("size") != "100" {
				t.Error(q)
			}
			success(w, `{"chatRooms":[{"roomId":"1","title":"Updates","type":"3","projectId":2,"participantCount":4,"unreadCount":1,"lastMessage":"Hi","lastMessageDateTime":"20260601120000"}],"hasNext":true,"lastCursor":-1}`)
		case "GET /user/chats/1/messages":
			if !q.Has("cursor") {
				t.Error("missing first cursor")
			}
			switch q.Get("cursor") {
			case "":
				if q.Get("size") != "50" {
					t.Error(q)
				}
				success(w, `{"messages":[{"messageId":"003","registerId":"guest","registerName":"Guest","contents":"Hi","registeredDateTime":"20260601120000","attachments":[{"attachId":5,"fileName":"doc","fileSize":10}]}],"lastCursor":"a&b+?","hasNext":true}`)
			case "a&b+?":
				success(w, `{"messages":[{"messageId":"002"}],"hasNext":true,"lastCursor":"older"}`)
			case "older":
				success(w, `{"messages":[],"hasNext":true,"lastCursor":null}`)
			default:
				t.Error(q)
				http.NotFound(w, r)
			}
		case "POST /user/chats/1/messages":
			var b map[string]string
			if err := json.NewDecoder(r.Body).Decode(&b); err != nil || len(b) != 1 || b["contents"] != "hello" {
				t.Error(b, err)
			}
			success(w, `{"messageId":4}`)
		default:
			t.Error(r.URL.Path)
			http.NotFound(w, r)
		}
	})
	ctx := t.Context()
	rooms, err := c.FetchChatRooms(ctx)
	if err != nil || len(rooms) != 1 || rooms[0].ProjectID != "2" || rooms[0].ParticipantCount != 4 || rooms[0].UnreadCount != 1 || rooms[0].LastMessageAt.UTC().Hour() != 3 {
		t.Fatal(rooms, err)
	}
	msgs, err := c.FetchChatMessages(ctx, "1", 100)
	if err != nil || len(msgs) != 2 || msgs[0].MessageID != "003" || msgs[0].RoomID != "1" || msgs[0].RegisterID != "guest" ||
		msgs[0].RegisterName != "Guest" || msgs[0].Contents != "Hi" || !msgs[0].RegisteredAt.Equal(rooms[0].LastMessageAt) ||
		len(msgs[0].Attachments) != 1 || msgs[0].Attachments[0] != (ChatAttachment{"5", "doc", 10}) || msgs[1].MessageID != "002" {
		t.Fatal(msgs, err)
	}
	sent, err := c.SendChatMessage(ctx, "1", "hello")
	if err != nil || sent.MessageID != "4" {
		t.Fatal(sent, err)
	}
	if _, err := c.SendChatMessage(ctx, "../1", "hello"); err == nil {
		t.Fatal("accepted invalid room")
	}
}

func TestChatCursorCycleAndLimit(t *testing.T) {
	c := testFlowClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("size") {
		case "1":
			fmt.Fprint(w, `{"messages":[{"messageId":"1"},{"messageId":"2"}],"hasNext":true,"lastCursor":"unused"}`)
		case "2":
			success(w, `{"messages":[],"hasNext":true,"lastCursor":"same"}`)
		default:
			t.Error("bad limit")
			http.NotFound(w, r)
		}
	})
	if rows, err := c.FetchChatMessages(t.Context(), "room", 1); err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	if rows, err := c.FetchChatMessages(t.Context(), "room", 2); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
}

func TestFlowNativePublish(t *testing.T) {
	c := testFlowClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/user/posts/projects/p" {
			t.Error(r.Method, r.URL.Path)
		}
		var body struct {
			Title, Contents string
			Files           []PostFile
		}
		d := json.NewDecoder(r.Body)
		d.DisallowUnknownFields()
		if err := d.Decode(&body); err != nil || body.Title != "Topic" || body.Contents != "Notes" || len(body.Files) != 1 || body.Files[0].FileName != "note.txt" || string(body.Files[0].FileContents) != "text" {
			t.Error(body, err)
		}
		success(w, `{"projectId":"p","postId":45,"tinyUrl":"https://example.test/post"}`)
	})
	in := PublishRequest{ProjectRef: "p", Title: "Topic", Body: "Notes", Files: []PostFile{{"note.txt", []byte("text")}}, IdempotencyKey: rand.Text()}
	receipt, err := c.Publish(t.Context(), in)
	if err != nil || receipt.ID != "45" || receipt.URL != "https://example.test/post" || receipt.IdempotencyKey != in.IdempotencyKey {
		t.Fatal(receipt, err)
	}
}
