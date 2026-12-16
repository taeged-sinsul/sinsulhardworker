package pbclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
)

// Activity log categories accepted by shw_activity_logs.
const (
	LogCategoryAlarm   = "alarm"
	LogCategoryJournal = "journal"
	LogCategoryReport  = "report"
	LogCategoryS3      = "s3"
	LogCategorySync    = "sync"
	LogCategorySignal  = "signal"
	LogCategoryFlow    = "flow"
	LogCategorySystem  = "system"
)

// Activity log statuses.
const (
	LogStatusOK    = "ok"
	LogStatusWarn  = "warn"
	LogStatusError = "error"
)

const (
	// MaxLogDetailBytes is the largest JSON detail accepted by POST /api/shw/logs.
	MaxLogDetailBytes = 64 << 10
	// MaxLogListLimit bounds GET /api/shw/logs.
	MaxLogListLimit = 500
)

var logActionRe = regexp.MustCompile(`^[a-z][a-z0-9_.:\-]{0,63}$`)

// ActivityLog is a shw_activity_logs entry (written only by server hooks).
type ActivityLog struct {
	ID        string          `json:"id"`
	Category  string          `json:"category"`
	Action    string          `json:"action"`
	Title     string          `json:"title"`
	Detail    json.RawMessage `json:"detail"`
	Status    string          `json:"status"`
	CreatedAt string          `json:"createdAt"`
}

// LogEntry is appended with AppendLog. Status "" means "ok"; Detail is any
// JSON-encodable value (nil omits it).
type LogEntry struct {
	Category string `json:"category"`
	Action   string `json:"action"`
	Title    string `json:"title,omitempty"`
	Detail   any    `json:"detail,omitempty"`
	Status   string `json:"status,omitempty"`
}

func validLogCategory(c string) bool {
	switch c {
	case LogCategoryAlarm, LogCategoryJournal, LogCategoryReport, LogCategoryS3,
		LogCategorySync, LogCategorySignal, LogCategoryFlow, LogCategorySystem:
		return true
	}
	return false
}

// AppendLog records a key desktop event (alarm done, dual export, sync error, ...).
// Not retried: a retry after a lost response would duplicate the entry.
func (c *Client) AppendLog(ctx context.Context, entry LogEntry) (ActivityLog, error) {
	var out ActivityLog
	if !validLogCategory(entry.Category) {
		return out, fmt.Errorf("pbclient: invalid log category %q", entry.Category)
	}
	if !logActionRe.MatchString(entry.Action) {
		return out, fmt.Errorf("pbclient: invalid log action %q", entry.Action)
	}
	switch entry.Status {
	case "", LogStatusOK, LogStatusWarn, LogStatusError:
	default:
		return out, fmt.Errorf("pbclient: invalid log status %q", entry.Status)
	}
	if entry.Detail != nil {
		raw, err := json.Marshal(entry.Detail)
		if err != nil {
			return out, fmt.Errorf("pbclient: encode log detail: %w", err)
		}
		if len(raw) > MaxLogDetailBytes {
			return out, errors.New("pbclient: log detail is too large")
		}
	}
	err := c.doJSON(ctx, http.MethodPost, "/api/shw/logs", nil, entry, &out, true, false)
	return out, err
}

// ListLogs returns the caller's newest activity logs (category "" = all; limit <= 0 = server default 50).
func (c *Client) ListLogs(ctx context.Context, category string, limit int) ([]ActivityLog, error) {
	if category != "" && !validLogCategory(category) {
		return nil, fmt.Errorf("pbclient: invalid log category %q", category)
	}
	q := url.Values{}
	if category != "" {
		q.Set("category", category)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(min(limit, MaxLogListLimit)))
	}
	var out struct {
		Items []ActivityLog `json:"items"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/shw/logs", q, nil, &out, true, true); err != nil {
		return nil, err
	}
	if out.Items == nil {
		out.Items = []ActivityLog{}
	}
	return out.Items, nil
}
