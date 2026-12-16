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
	"strings"
	"time"
)

// Signal statuses (shw_signals.status). Transitions only move forward:
// pending -> delivered|done|dismissed, delivered -> done|dismissed.
const (
	SignalPending   = "pending"
	SignalDelivered = "delivered"
	SignalDone      = "done"
	SignalDismissed = "dismissed"
)

// SignalTypeWatcherMatch is emitted by the server watcher engine.
const SignalTypeWatcherMatch = "watcher_match"

// MaxSignalListLimit bounds GET /api/shw/signals.
const MaxSignalListLimit = 500

var (
	signalTypeRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	dedupeKeyRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:\-]{0,199}$`)
	recordIDRe   = regexp.MustCompile(`^[A-Za-z0-9]{1,64}$`)
)

// Signal is a shw_signals record.
type Signal struct {
	ID         string          `json:"id"`
	SignalType string          `json:"signalType"`
	Title      string          `json:"title"`
	Payload    json.RawMessage `json:"payload"`
	DeliverAt  string          `json:"deliverAt"`
	Status     string          `json:"status"`
	DedupeKey  string          `json:"dedupeKey"`
	CreatedAt  string          `json:"createdAt"`
	UpdatedAt  string          `json:"updatedAt"`
}

// DeliverTime parses DeliverAt (zero time when empty/invalid).
func (s Signal) DeliverTime() time.Time {
	t, _ := ParseTime(s.DeliverAt)
	return t
}

// WatcherMatchPayload is the payload of a "watcher_match" signal.
type WatcherMatchPayload struct {
	WatcherID        string             `json:"watcherId"`
	WatcherName      string             `json:"watcherName"`
	ExternalID       string             `json:"externalId"`
	SourceURL        string             `json:"sourceUrl"`
	Excerpt          string             `json:"excerpt"`
	Keywords         []string           `json:"keywords"`
	TargetProjectRef string             `json:"targetProjectRef"`
	S3Keys           []WatcherS3Archive `json:"s3Keys"`
	DeliverAt        string             `json:"deliverAt"`
	DeliverMode      string             `json:"deliverMode"`
}

// WatcherS3Archive describes an attachment the watcher archived into S3.
type WatcherS3Archive struct {
	Bucket    string `json:"bucket"`
	Key       string `json:"key"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"sizeBytes"`
	Filename  string `json:"filename"`
}

// WatcherPayload decodes the payload of a watcher_match signal.
func (s Signal) WatcherPayload() (WatcherMatchPayload, error) {
	var p WatcherMatchPayload
	if s.SignalType != SignalTypeWatcherMatch {
		return p, fmt.Errorf("pbclient: signal type %q is not %q", s.SignalType, SignalTypeWatcherMatch)
	}
	if len(s.Payload) == 0 || string(s.Payload) == "null" {
		return p, nil
	}
	err := json.Unmarshal(s.Payload, &p)
	return p, err
}

// SignalListOptions filters ListSignals.
type SignalListOptions struct {
	Status string // "" = all
	Limit  int    // <= 0 = server default (100)
	// DueOnly returns only signals whose deliver_at <= now.
	DueOnly bool
}

// EmitSignalRequest creates a signal. DedupeKey makes the call idempotent
// ("" lets the server generate a unique key). DeliverAt zero = now.
type EmitSignalRequest struct {
	SignalType string
	Title      string
	Payload    any
	DeliverAt  time.Time
	DedupeKey  string
}

// EmitSignalResult is returned by EmitSignal.
type EmitSignalResult struct {
	Signal    Signal `json:"signal"`
	Duplicate bool   `json:"duplicate"`
}

// WatcherRunError reports a watcher that failed during RunWatchers.
type WatcherRunError struct {
	WatcherID string `json:"watcherId"`
	Name      string `json:"name"`
	Error     string `json:"error"`
}

// WatcherRunResult is returned by RunWatchers.
type WatcherRunResult struct {
	Checked        int               `json:"checked"`
	Discovered     int               `json:"discovered"`
	Matched        int               `json:"matched"`
	SignalsCreated int               `json:"signalsCreated"`
	Errors         []WatcherRunError `json:"errors"`
}

func validSignalStatus(s string) bool {
	switch s {
	case SignalPending, SignalDelivered, SignalDone, SignalDismissed:
		return true
	}
	return false
}

// ListSignals lists the caller's signals ordered by deliver_at.
func (c *Client) ListSignals(ctx context.Context, opts SignalListOptions) ([]Signal, error) {
	if opts.Status != "" && !validSignalStatus(opts.Status) {
		return nil, fmt.Errorf("pbclient: invalid signal status %q", opts.Status)
	}
	q := url.Values{}
	if opts.Status != "" {
		q.Set("status", opts.Status)
	}
	if opts.Limit > 0 {
		q.Set("limit", strconv.Itoa(min(opts.Limit, MaxSignalListLimit)))
	}
	if opts.DueOnly {
		q.Set("due", "1")
	}
	var out struct {
		Items []Signal `json:"items"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/shw/signals", q, nil, &out, true, true); err != nil {
		return nil, err
	}
	if out.Items == nil {
		out.Items = []Signal{}
	}
	return out.Items, nil
}

// AckSignal moves a signal forward to delivered, done or dismissed.
// Re-acking with the current status is a no-op, so the call is retried.
func (c *Client) AckSignal(ctx context.Context, id, status string) (Signal, error) {
	var out Signal
	id = strings.TrimSpace(id)
	if !recordIDRe.MatchString(id) {
		return out, errors.New("pbclient: invalid signal id")
	}
	if status != SignalDelivered && status != SignalDone && status != SignalDismissed {
		return out, fmt.Errorf("pbclient: invalid ack status %q", status)
	}
	body := map[string]string{"id": id, "status": status}
	err := c.doJSON(ctx, http.MethodPost, "/api/shw/signals/ack", nil, body, &out, true, true)
	return out, err
}

// EmitSignal creates a signal (idempotent on DedupeKey; retried only when a DedupeKey is set).
func (c *Client) EmitSignal(ctx context.Context, req EmitSignalRequest) (EmitSignalResult, error) {
	var out EmitSignalResult
	if !signalTypeRe.MatchString(req.SignalType) {
		return out, fmt.Errorf("pbclient: invalid signal type %q", req.SignalType)
	}
	dedupe := strings.TrimSpace(req.DedupeKey)
	if dedupe != "" && !dedupeKeyRe.MatchString(dedupe) {
		return out, errors.New("pbclient: invalid dedupe key")
	}
	body := map[string]any{"signalType": req.SignalType}
	if req.Title != "" {
		body["title"] = req.Title
	}
	if req.Payload != nil {
		body["payload"] = req.Payload
	}
	if !req.DeliverAt.IsZero() {
		body["deliverAt"] = req.DeliverAt.UTC().Format(time.RFC3339Nano)
	}
	if dedupe != "" {
		body["dedupeKey"] = dedupe
	}
	err := c.doJSON(ctx, http.MethodPost, "/api/shw/signals/emit", nil, body, &out, true, dedupe != "")
	return out, err
}

// RunWatchers runs the caller's enabled watchers on the server now.
// A 409 (IsConflict) means another run (e.g. the cron tick) is in progress.
func (c *Client) RunWatchers(ctx context.Context) (WatcherRunResult, error) {
	var out WatcherRunResult
	err := c.doJSON(ctx, http.MethodPost, "/api/shw/watchers/run", nil, map[string]any{}, &out, true, false)
	if out.Errors == nil {
		out.Errors = []WatcherRunError{}
	}
	return out, err
}

// IsConflict reports whether err is a 409.
func IsConflict(err error) bool { return StatusCode(err) == http.StatusConflict }
