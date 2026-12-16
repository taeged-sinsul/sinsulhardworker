// Package flow provides a configurable REST connector independent of PocketBase.
package flow

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"sinsulhardworker/internal/domain"
)

const (
	Task     = "task"
	Calendar = "calendar"
	Post     = "post"
)

type Item struct {
	ID      string    `json:"id"`
	Kind    string    `json:"kind"`
	Project string    `json:"project"`
	Title   string    `json:"title"`
	Summary string    `json:"summary"`
	DueAt   time.Time `json:"dueAt,omitzero"`
	EndsAt  time.Time `json:"endsAt,omitzero"`
	URL     string    `json:"url"`
}

func NormalizeKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case Task:
		return Task
	case Calendar, "event", "schedule":
		return Calendar
	default:
		return Post
	}
}

// ParseTime accepts upstream dates and Unix seconds or milliseconds. An
// unrecognized optional date leaves the item usable without a deadline.
func ParseTime(value string) time.Time {
	value = strings.TrimSpace(value)
	if n, err := strconv.ParseInt(value, 10, 64); err == nil {
		if n >= 1e12 {
			return time.UnixMilli(n).UTC()
		}
		return time.Unix(n, 0).UTC()
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05Z07:00", time.DateTime, "2006-01-02T15:04:05", time.DateOnly} {
		if t, err := time.Parse(layout, value); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func (i *Item) UnmarshalJSON(data []byte) error {
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	// Match the hook's upstream aliases. Keep numeric IDs and timestamps
	// intact, and ignore unexpected shapes in optional fields.
	first := func(keys ...string) string {
		for _, key := range keys {
			raw := wire[key]
			if len(raw) == 0 {
				continue
			}
			if raw[0] == '-' || (raw[0] >= '0' && raw[0] <= '9') {
				return string(raw)
			}
			var s string
			if json.Unmarshal(raw, &s) == nil && s != "" {
				return s
			}
		}
		return ""
	}
	*i = Item{
		ID:      first("id", "uid", "key", "itemId", "taskId", "eventId", "postId"),
		Kind:    NormalizeKind(first("kind", "type", "category", "itemType")),
		Project: first("project", "projectName", "project_name", "projectRef", "projectId"),
		Title:   first("title", "name", "subject", "summary"),
		Summary: first("summary", "description", "content", "body", "memo"),
		URL:     first("url", "link", "href", "webUrl", "permalink"),
		DueAt:   ParseTime(first("dueAt", "due_at", "due", "deadline", "dueDate", "startAt", "start_at", "start")),
		EndsAt:  ParseTime(first("endsAt", "ends_at", "endAt", "end_at", "end", "endDate")),
	}
	return nil
}

type PublishRequest struct {
	ProjectRef      string   `json:"projectRef"`
	Title           string   `json:"title"`
	Body            string   `json:"body"`
	AttachmentNames []string `json:"attachments"`
	IdempotencyKey  string   `json:"idempotencyKey"`
}

type PublishReceipt struct {
	ID             string `json:"externalId"`
	URL            string `json:"url"`
	IdempotencyKey string `json:"idempotencyKey"`
	Duplicate      bool   `json:"duplicate"`
}

func (r *PublishReceipt) UnmarshalJSON(data []byte) error {
	type plain PublishReceipt
	var wire struct {
		plain
		LegacyID string `json:"id"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*r = PublishReceipt(wire.plain)
	if r.ID == "" {
		r.ID = wire.LegacyID
	}
	return nil
}

func CalendarEventToSignal(ev Item, recipientsNote string) domain.Signal {
	key := "flow:cal:" + ev.ID + ":" + ev.EndsAt.UTC().Format(time.RFC3339Nano)
	data, _ := json.Marshal(map[string]any{"event": ev, "recipients_note": recipientsNote})
	return domain.Signal{ID: fmt.Sprintf("%x", sha256.Sum256([]byte(key))), DedupeKey: key, SignalType: "meeting_minutes", Title: "회의록 작성 — " + ev.Title, PayloadJSON: string(data), SourceURL: ev.URL, TargetProject: ev.Project, DeliverAt: ev.EndsAt, Status: "pending"}
}
