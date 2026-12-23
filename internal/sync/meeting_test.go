package sync

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestPBMeetingFreshness(t *testing.T) {
	for _, stale := range []bool{true, false} {
		last := time.Now().UTC()
		if stale {
			last = last.Add(-time.Hour)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "GET /api/shw/flow/calendar":
				if r.URL.Query().Get("refresh") != "1" {
					t.Error("cached")
				}
				io.WriteString(w, `{"items":[{"ekey":"1","eventSrno":"3","start":"2026-05-01T00:00:00Z","end":"2026-05-01T01:00:00Z","eventName":"회의"}]}`)
			case "GET /api/shw/flow/status":
				fmt.Fprintf(w, `{"configured":true,"lastCalendarSync":%q}`, last.Format(time.RFC3339))
			default:
				t.Error("unexpected request", r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		remote := NewPBRemote("test")
		s := Session{ServerURL: srv.URL, UserID: "test", Token: "local-test"}
		events, err := remote.FreshFlowCalendarEvents(t.Context(), s, last, last.Add(time.Hour))
		srv.Close()
		if stale {
			if !errors.Is(err, ErrCalendarStale) || len(events) > 0 {
				t.Fatalf("not rejected %v %v", events, err)
			}
		} else if err != nil || len(events) != 1 || events[0].EventSrno != "3" || events[0].EndAt.IsZero() {
			t.Fatalf("%v %v", events, err)
		}
	}
}
