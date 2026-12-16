package flow

import (
	"crypto/rand"
	"encoding/json"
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
		if r.Header.Get("Authorization") != "Bearer "+key {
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
