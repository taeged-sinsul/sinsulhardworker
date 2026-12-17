package pbclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Flow connector limits mirrored from server/pocketbase/pb_hooks/shw_flow.pb.js.
const (
	MaxFlowPublishBodyChars = 64 << 10
	MaxFlowAttachments      = 20
	MaxFlowChatChars        = 10000
	MaxFlowEventNameChars   = 500
	MaxFlowEventBodyChars   = 20000
	MaxFlowLocationChars    = 1000
	MaxFlowChatMessageLimit = 300
	DefaultFlowChatLimit    = 50
	// MaxFlowCalendarRange is the widest window GET /api/shw/flow/calendar accepts.
	MaxFlowCalendarRange = 400 * 24 * time.Hour
)

var (
	idempotencyKeyRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:\-]{0,127}$`)
	flowRefRe        = regexp.MustCompile(`^[A-Za-z0-9._:\-]{1,128}$`)
)

// FlowStatus reports whether the server-side Flow connector is usable.
// The API key itself never leaves the server through this call.
type FlowStatus struct {
	Configured        bool   `json:"configured"`
	HasUserKey        bool   `json:"hasUserKey"`
	HasServerFallback bool   `json:"hasServerFallback"`
	BaseURL           string `json:"baseUrl"` // scheme + host only
	LastCalendarSync  string `json:"lastCalendarSync"`
	LastChatSync      string `json:"lastChatSync"`
	LastProjectsSync  string `json:"lastProjectsSync"`

	// Legacy fields (still served for pre-v0.3.2 callers).
	HasKey                bool   `json:"hasKey"`
	KeySource             string `json:"keySource"` // "user", "env" or ""
	ItemsPathConfigured   bool   `json:"itemsPathConfigured"`
	PublishPathConfigured bool   `json:"publishPathConfigured"`
}

// FlowItem is a normalized, cached Flow calendar event ("event") or project ("project").
type FlowItem struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Project string `json:"project"`
	Title   string `json:"title"`
	DueAt   string `json:"dueAt"`
	EndsAt  string `json:"endsAt"`
	URL     string `json:"url"`
	Summary string `json:"summary"`
}

// FlowItemsOptions filters the merged cached items view.
//
// Path is deprecated and ignored by v0.3.2+ servers (items are served from the
// server-side Flow cache); it is still validated and forwarded for older servers.
type FlowItemsOptions struct {
	Path    string
	Kind    string
	Project string
	From    string
	To      string
	Page    string
	Limit   string
	Cursor  string
	Query   string
}

// FlowPublishRequest is an explicit, user-approved publish.
// IdempotencyKey is required; repeating it returns the original result.
type FlowPublishRequest struct {
	ProjectRef     string   `json:"projectRef"`
	Title          string   `json:"title"`
	Body           string   `json:"body"`
	AttachmentKeys []string `json:"attachmentKeys,omitempty"`
	IdempotencyKey string   `json:"idempotencyKey"`
}

// FlowPublishResult is returned by FlowPublish.
type FlowPublishResult struct {
	OK         bool   `json:"ok"`
	ExternalID string `json:"externalId"`
	URL        string `json:"url"`
	Duplicate  bool   `json:"duplicate"`
}

// FlowSyncError describes one failed or skipped job of an on-demand sync.
type FlowSyncError struct {
	Job     string `json:"job"` // "projects", "calendar" or "chat"
	Status  int    `json:"status"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// FlowSyncResult is returned by FlowSyncNow.
type FlowSyncResult struct {
	OK        bool            `json:"ok"`
	Projects  int             `json:"projects"`
	Calendars int             `json:"calendars"`
	Events    int             `json:"events"`
	ChatRooms int             `json:"chatRooms"`
	Messages  int             `json:"messages"`
	Errors    []FlowSyncError `json:"errors"`
}

// FlowProject is a cached Flow project.
type FlowProject struct {
	ProjectID  string `json:"projectId"`
	Title      string `json:"title"`
	ProjectURL string `json:"projectUrl"`
	SyncedAt   string `json:"syncedAt"`
}

// FlowCalendarMeta is a cached Flow calendar.
type FlowCalendarMeta struct {
	CalendarSrno string `json:"calendarSrno"`
	CalendarName string `json:"calendarName"`
	CalendarType string `json:"calendarType"`
	CalendarRole string `json:"calendarRole"`
	GroupKind    string `json:"groupKind"`
	Color        string `json:"color"`
	ColaboSrno   string `json:"colaboSrno"`
	SyncedAt     string `json:"syncedAt"`
}

// FlowAttendee is a sanitized calendar attendee.
type FlowAttendee struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// FlowCalendarEvent is a cached Flow calendar event (one row per repeat instance).
// Start/End are UTC RFC3339 strings; StartRaw/EndRaw keep Flow's
// "YYYYMMDDHHmmss" values in Timezone (default "GMT+09:00").
type FlowCalendarEvent struct {
	EKey             string         `json:"ekey"`
	EventSrno        string         `json:"eventSrno"`
	CalendarSrno     string         `json:"calendarSrno"`
	RepeatSrno       string         `json:"repeatSrno"`
	RepeatInstanceID string         `json:"repeatInstanceId"`
	EventName        string         `json:"eventName"`
	EventBody        string         `json:"eventBody"`
	Start            string         `json:"start"`
	End              string         `json:"end"`
	StartRaw         string         `json:"startRaw"`
	EndRaw           string         `json:"endRaw"`
	AllDay           bool           `json:"allDay"`
	Timezone         string         `json:"timezone"`
	Location         string         `json:"location"`
	Attendees        []FlowAttendee `json:"attendees"`
	ColaboSrno       string         `json:"colaboSrno"`
	EventColor       string         `json:"eventColor"`
	DetailAt         string         `json:"detailAt"`
}

// StartTime parses Start (zero on error).
func (e FlowCalendarEvent) StartTime() time.Time { t, _ := ParseTime(e.Start); return t }

// EndTime parses End (zero on error).
func (e FlowCalendarEvent) EndTime() time.Time { t, _ := ParseTime(e.End); return t }

// FlowCreateEventRequest creates a Flow calendar event. Start/End are converted
// by the server to Flow's KST "YYYYMMDDHHmmss" (gmtTime "GMT+09:00").
// A zero End means Start + 1h (or the same day for AllDay).
type FlowCreateEventRequest struct {
	CalendarSrno string
	EventName    string
	EventBody    string
	AllDay       bool
	Start        time.Time
	End          time.Time
	Location     string
	// Public / PublicName default to true (publicYn / publicNameYn "Y").
	Public     *bool
	PublicName *bool
	// RepeatEvents is forwarded verbatim as Flow's repeatEvents object.
	RepeatEvents json.RawMessage
	// IdempotencyKey (optional) makes retries return the first result.
	IdempotencyKey string
}

// FlowCreateEventResult is returned by FlowCreateCalendarEvent.
type FlowCreateEventResult struct {
	OK         bool   `json:"ok"`
	EventSrno  string `json:"eventSrno"`
	RepeatSrno string `json:"repeatSrno"`
	EKey       string `json:"ekey"`
	Duplicate  bool   `json:"duplicate"`
}

// FlowChatRoom is a cached Flow chat room.
type FlowChatRoom struct {
	RoomID           string `json:"roomId"`
	Title            string `json:"title"`
	RoomType         string `json:"roomType"`
	ProjectID        string `json:"projectId"`
	ParticipantCount int    `json:"participantCount"`
	UnreadCount      int    `json:"unreadCount"`
	LastMessage      string `json:"lastMessage"`
	LastMessageAt    string `json:"lastMessageAt"`
	SyncedAt         string `json:"syncedAt"`
}

// FlowAttachment is attachment metadata. Short-lived download URLs are never cached.
type FlowAttachment struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size"`
	Type string `json:"type"`
}

// FlowChatMessage is a cached Flow chat message.
type FlowChatMessage struct {
	MessageID     string           `json:"messageId"`
	RoomID        string           `json:"roomId"`
	RegisterID    string           `json:"registerId"`
	RegisterName  string           `json:"registerName"`
	Contents      string           `json:"contents"`
	RegisteredAt  string           `json:"registeredAt"`
	RegisteredRaw string           `json:"registeredRaw"`
	Attachments   []FlowAttachment `json:"attachments"`
}

// RegisteredTime parses RegisteredAt (zero on error).
func (m FlowChatMessage) RegisteredTime() time.Time { t, _ := ParseTime(m.RegisteredAt); return t }

// FlowSendMessageResult is returned by FlowSendChatMessage.
type FlowSendMessageResult struct {
	OK        bool   `json:"ok"`
	MessageID string `json:"messageId"`
}

// IsFlowNotConfigured reports whether err means the Flow connector (base URL
// or key) is not configured on the server (503 / 412).
func IsFlowNotConfigured(err error) bool {
	s := StatusCode(err)
	return s == http.StatusServiceUnavailable || s == http.StatusPreconditionFailed
}

// IsFlowRateLimited reports whether err is an upstream Flow 429.
func IsFlowRateLimited(err error) bool { return StatusCode(err) == http.StatusTooManyRequests }

// FlowStatus calls GET /api/shw/flow/status.
func (c *Client) FlowStatus(ctx context.Context) (FlowStatus, error) {
	var out FlowStatus
	err := c.doJSON(ctx, http.MethodGet, "/api/shw/flow/status", nil, nil, &out, true, true)
	return out, err
}

// FlowItems returns the merged cached items (calendar events + projects).
//
// Not auto-retried: a 503 here means "not configured", not a transient outage.
func (c *Client) FlowItems(ctx context.Context, opts FlowItemsOptions) ([]FlowItem, error) {
	q := url.Values{}
	if p := strings.TrimSpace(opts.Path); p != "" {
		if !strings.HasPrefix(p, "/") || strings.Contains(p, "//") || strings.Contains(p, "..") || strings.ContainsAny(p, "?#\\ \r\n") {
			return nil, errors.New("pbclient: invalid Flow path")
		}
		q.Set("path", p)
	}
	for name, v := range map[string]string{
		"kind": opts.Kind, "project": opts.Project, "from": opts.From, "to": opts.To,
		"page": opts.Page, "limit": opts.Limit, "cursor": opts.Cursor, "q": opts.Query,
	} {
		if v = strings.TrimSpace(v); v != "" {
			q.Set(name, v)
		}
	}
	var out struct {
		Items []FlowItem `json:"items"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/shw/flow/items", q, nil, &out, true, false); err != nil {
		return nil, err
	}
	if out.Items == nil {
		out.Items = []FlowItem{}
	}
	return out.Items, nil
}

// FlowPublish posts to a Flow project (POST /user/posts/projects/{projectId}
// upstream). Never auto-retried (a lost response could otherwise double-post);
// callers may safely retry with the SAME IdempotencyKey.
func (c *Client) FlowPublish(ctx context.Context, req FlowPublishRequest) (FlowPublishResult, error) {
	var out FlowPublishResult
	req.ProjectRef = strings.TrimSpace(req.ProjectRef)
	req.Title = strings.TrimSpace(req.Title)
	req.IdempotencyKey = strings.TrimSpace(req.IdempotencyKey)
	switch {
	case req.ProjectRef == "" || len(req.ProjectRef) > 500 || strings.ContainsAny(req.ProjectRef, "\r\n"):
		return out, errors.New("pbclient: invalid Flow project ref")
	case req.Title == "" || utf8.RuneCountInString(req.Title) > 300:
		return out, errors.New("pbclient: invalid Flow title")
	case utf8.RuneCountInString(req.Body) > MaxFlowPublishBodyChars:
		return out, errors.New("pbclient: Flow body is too long")
	case !idempotencyKeyRe.MatchString(req.IdempotencyKey):
		return out, errors.New("pbclient: a valid idempotency key is required")
	case len(req.AttachmentKeys) > MaxFlowAttachments:
		return out, errors.New("pbclient: too many Flow attachments")
	}
	for _, k := range req.AttachmentKeys {
		if err := ValidateS3Key(k); err != nil {
			return out, err
		}
	}
	err := c.doJSON(ctx, http.MethodPost, "/api/shw/flow/publish", nil, req, &out, true, false)
	return out, err
}

// FlowSyncNow runs an on-demand sync (projects + calendars/events + chat rooms
// and recent messages) for the signed-in user. Partial failures are reported
// in FlowSyncResult.Errors with OK=false; the call itself still succeeds.
func (c *Client) FlowSyncNow(ctx context.Context) (FlowSyncResult, error) {
	var out FlowSyncResult
	err := c.doJSON(ctx, http.MethodPost, "/api/shw/flow/sync", nil, map[string]any{}, &out, true, false)
	if out.Errors == nil {
		out.Errors = []FlowSyncError{}
	}
	return out, err
}

func refreshQuery(refresh bool) url.Values {
	q := url.Values{}
	if refresh {
		q.Set("refresh", "1")
	}
	return q
}

// FlowProjects returns the cached projects (refresh=true syncs from Flow first).
func (c *Client) FlowProjects(ctx context.Context, refresh bool) ([]FlowProject, error) {
	var out struct {
		Items []FlowProject `json:"items"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/shw/flow/projects", refreshQuery(refresh), nil, &out, true, false); err != nil {
		return nil, err
	}
	if out.Items == nil {
		out.Items = []FlowProject{}
	}
	return out.Items, nil
}

// FlowCalendars returns the cached calendar list.
func (c *Client) FlowCalendars(ctx context.Context) ([]FlowCalendarMeta, error) {
	var out struct {
		Items []FlowCalendarMeta `json:"items"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/shw/flow/calendars", nil, nil, &out, true, false); err != nil {
		return nil, err
	}
	if out.Items == nil {
		out.Items = []FlowCalendarMeta{}
	}
	return out.Items, nil
}

// FlowCalendarEvents returns cached events overlapping [start, end], sorted by
// start. Zero start/end use the server defaults (now-7d / now+42d).
func (c *Client) FlowCalendarEvents(ctx context.Context, start, end time.Time, refresh bool) ([]FlowCalendarEvent, error) {
	if !start.IsZero() && !end.IsZero() {
		if end.Before(start) {
			return nil, errors.New("pbclient: Flow calendar end is before start")
		}
		if end.Sub(start) > MaxFlowCalendarRange {
			return nil, errors.New("pbclient: Flow calendar range is too large")
		}
	}
	q := refreshQuery(refresh)
	if !start.IsZero() {
		q.Set("start", start.UTC().Format(time.RFC3339))
	}
	if !end.IsZero() {
		q.Set("end", end.UTC().Format(time.RFC3339))
	}
	var out struct {
		Items []FlowCalendarEvent `json:"items"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/shw/flow/calendar", q, nil, &out, true, false); err != nil {
		return nil, err
	}
	if out.Items == nil {
		out.Items = []FlowCalendarEvent{}
	}
	for i := range out.Items {
		if out.Items[i].Attendees == nil {
			out.Items[i].Attendees = []FlowAttendee{}
		}
	}
	return out.Items, nil
}

// FlowCreateCalendarEvent creates a real Flow calendar event. Never auto-retried;
// set IdempotencyKey to make manual retries safe.
func (c *Client) FlowCreateCalendarEvent(ctx context.Context, req FlowCreateEventRequest) (FlowCreateEventResult, error) {
	var out FlowCreateEventResult
	req.CalendarSrno = strings.TrimSpace(req.CalendarSrno)
	req.EventName = strings.TrimSpace(req.EventName)
	req.Location = strings.TrimSpace(req.Location)
	req.IdempotencyKey = strings.TrimSpace(req.IdempotencyKey)
	switch {
	case len(req.CalendarSrno) > 64 || !flowRefRe.MatchString(req.CalendarSrno):
		return out, errors.New("pbclient: invalid Flow calendar id")
	case req.EventName == "" || utf8.RuneCountInString(req.EventName) > MaxFlowEventNameChars:
		return out, errors.New("pbclient: invalid Flow event name")
	case utf8.RuneCountInString(req.EventBody) > MaxFlowEventBodyChars:
		return out, errors.New("pbclient: Flow event body is too long")
	case utf8.RuneCountInString(req.Location) > MaxFlowLocationChars:
		return out, errors.New("pbclient: Flow event location is too long")
	case req.Start.IsZero():
		return out, errors.New("pbclient: Flow event start is required")
	case !req.End.IsZero() && req.End.Before(req.Start):
		return out, errors.New("pbclient: Flow event end is before start")
	case req.IdempotencyKey != "" && !idempotencyKeyRe.MatchString(req.IdempotencyKey):
		return out, errors.New("pbclient: invalid idempotency key")
	}
	if len(req.RepeatEvents) > 0 {
		var probe any
		if err := json.Unmarshal(req.RepeatEvents, &probe); err != nil {
			return out, errors.New("pbclient: Flow repeatEvents must be valid JSON")
		}
		if _, ok := probe.(map[string]any); !ok && probe != nil {
			if _, ok := probe.([]any); !ok {
				return out, errors.New("pbclient: Flow repeatEvents must be a JSON object or array")
			}
		}
	}
	body := struct {
		CalendarSrno   string          `json:"calendarSrno"`
		EventName      string          `json:"eventName"`
		EventBody      string          `json:"eventBody"`
		AllDay         bool            `json:"allDay"`
		Start          string          `json:"start"`
		End            string          `json:"end,omitempty"`
		Location       string          `json:"location,omitempty"`
		Public         *bool           `json:"public,omitempty"`
		PublicName     *bool           `json:"publicName,omitempty"`
		RepeatEvents   json.RawMessage `json:"repeatEvents,omitempty"`
		IdempotencyKey string          `json:"idempotencyKey,omitempty"`
	}{
		CalendarSrno:   req.CalendarSrno,
		EventName:      req.EventName,
		EventBody:      req.EventBody,
		AllDay:         req.AllDay,
		Start:          req.Start.UTC().Format(time.RFC3339),
		Location:       req.Location,
		Public:         req.Public,
		PublicName:     req.PublicName,
		RepeatEvents:   req.RepeatEvents,
		IdempotencyKey: req.IdempotencyKey,
	}
	if !req.End.IsZero() {
		body.End = req.End.UTC().Format(time.RFC3339)
	}
	err := c.doJSON(ctx, http.MethodPost, "/api/shw/flow/calendar/events", nil, body, &out, true, false)
	return out, err
}

// FlowChatRooms returns the cached chat rooms, newest activity first.
func (c *Client) FlowChatRooms(ctx context.Context, refresh bool) ([]FlowChatRoom, error) {
	var out struct {
		Items []FlowChatRoom `json:"items"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/shw/flow/chats", refreshQuery(refresh), nil, &out, true, false); err != nil {
		return nil, err
	}
	if out.Items == nil {
		out.Items = []FlowChatRoom{}
	}
	return out.Items, nil
}

func chatMessagesPath(roomID string) (string, error) {
	roomID = strings.TrimSpace(roomID)
	if !flowRefRe.MatchString(roomID) {
		return "", errors.New("pbclient: invalid Flow chat room id")
	}
	return "/api/shw/flow/chats/" + url.PathEscape(roomID) + "/messages", nil
}

// FlowChatMessages returns the newest `limit` cached messages of a room in
// chronological order (oldest first). limit <= 0 uses 50 (max 300).
// refresh=true (or an empty cache) fetches new messages from Flow first.
func (c *Client) FlowChatMessages(ctx context.Context, roomID string, limit int, refresh bool) ([]FlowChatMessage, error) {
	path, err := chatMessagesPath(roomID)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = DefaultFlowChatLimit
	}
	if limit > MaxFlowChatMessageLimit {
		limit = MaxFlowChatMessageLimit
	}
	q := refreshQuery(refresh)
	q.Set("limit", strconv.Itoa(limit))
	var out struct {
		Items []FlowChatMessage `json:"items"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, q, nil, &out, true, false); err != nil {
		return nil, err
	}
	if out.Items == nil {
		out.Items = []FlowChatMessage{}
	}
	for i := range out.Items {
		if out.Items[i].Attachments == nil {
			out.Items[i].Attachments = []FlowAttachment{}
		}
	}
	return out.Items, nil
}

// FlowSendChatMessage sends a chat message (requires the chats.write or
// chats.all scope on the Flow key). Never auto-retried.
func (c *Client) FlowSendChatMessage(ctx context.Context, roomID, contents string) (FlowSendMessageResult, error) {
	var out FlowSendMessageResult
	path, err := chatMessagesPath(roomID)
	if err != nil {
		return out, err
	}
	if strings.TrimSpace(contents) == "" {
		return out, errors.New("pbclient: Flow chat message is empty")
	}
	if utf8.RuneCountInString(contents) > MaxFlowChatChars {
		return out, errors.New("pbclient: Flow chat message is too long")
	}
	err = c.doJSON(ctx, http.MethodPost, path, nil, map[string]string{"contents": contents}, &out, true, false)
	return out, err
}
