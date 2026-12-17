package flow

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var (
	ErrUnauthorized    = errors.New("Flow unauthorized")
	ErrForbidden       = errors.New("Flow forbidden")
	ErrRateLimited     = errors.New("Flow rate limited")
	errInvalidResponse = errors.New("invalid Flow response")
)

// Credentials is implemented by windows.Credentials. Load returns an owned buffer.
type Credentials interface{ Load(string) ([]byte, error) }

type DirectClient struct {
	BaseURL, ItemsPath, PublishPath string
	Credentials                     Credentials
	HTTP                            *http.Client
}

func (c *DirectClient) endpoint(path string) (string, error) {
	baseURL := strings.TrimSpace(c.BaseURL)
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	base, err := url.Parse(baseURL)
	if err != nil || base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" ||
		(base.Scheme != "https" && !(base.Scheme == "http" && (strings.EqualFold(base.Hostname(), "localhost") || net.ParseIP(base.Hostname()).IsLoopback()))) {
		return "", errors.New("Flow requires HTTPS or loopback HTTP")
	}
	rel, err := url.Parse(path)
	if err != nil || rel.Path == "" || rel.IsAbs() || rel.Host != "" || rel.User != nil || rel.Fragment != "" || strings.Contains(rel.Path, "\\") || strings.HasPrefix(rel.Path, "//") {
		return "", errors.New("invalid Flow endpoint path")
	}
	for _, part := range strings.Split(rel.Path, "/") {
		if part == ".." {
			return "", errors.New("invalid Flow path traversal")
		}
	}
	base.Path = strings.TrimRight(base.Path, "/") + "/" + strings.TrimLeft(rel.Path, "/")
	base.RawPath = ""
	base.RawQuery = rel.RawQuery
	return base.String(), nil
}

func (c *DirectClient) do(ctx context.Context, path string, input any, idempotencyKey string, out any) error {
	target, err := c.endpoint(path)
	if err != nil {
		return err
	}
	method := http.MethodGet
	var body io.Reader
	if input != nil {
		method = http.MethodPost
		b, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return err
	}
	if c.Credentials == nil {
		return errors.New("missing Flow credentials")
	}
	key, err := c.Credentials.Load("flow_api_key")
	defer clear(key)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("missing Flow API key")
	}
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(key)) == 0 {
		return errors.New("missing Flow API key")
	}
	req.Header.Set("x-flow-api-key", string(bytes.TrimSpace(key)))
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	var client http.Client
	if c.HTTP != nil {
		client = *c.HTTP
	}
	if client.Timeout == 0 {
		client.Timeout = 30 * time.Second
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("Flow network request failed")
	}
	defer res.Body.Close()
	const limit = 8 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return err
	}
	if len(data) > limit {
		return errInvalidResponse
	}
	return decodeResponse(res.StatusCode, data, out)
}

// Flow can report an error inside HTTP 200. Never expose response bodies or
// messages in errors, since they can include user data or credentials.
func decodeResponse(status int, data []byte, out any) error {
	var envelope struct {
		Response *struct {
			Success bool
			Code    wireString
			Data    json.RawMessage
			Error   *struct{ Code wireString }
		}
	}
	if json.Unmarshal(data, &envelope) == nil && envelope.Response != nil {
		r := envelope.Response
		code, _ := strconv.Atoi(string(r.Code))
		if !r.Success || code >= 400 || (r.Error != nil && r.Error.Code != "") {
			if status/100 == 2 {
				status = code
			}
			if r.Error != nil {
				switch strings.ToUpper(string(r.Error.Code)) {
				case "401", "UNAUTHORIZED_ERROR", "UNAUTHORIZED", "UNAUTHENTICATED", "INVALID_API_KEY":
					return ErrUnauthorized
				case "403", "FORBIDDEN_ERROR", "FORBIDDEN", "PERMISSION_DENIED", "ACCESS_DENIED":
					return ErrForbidden
				case "429", "TOO_MANY_REQUESTS", "RATE_LIMITED", "RATE_LIMIT_EXCEEDED":
					return ErrRateLimited
				}
			}
			if status < 400 {
				return errors.New("Flow request rejected")
			}
		}
		data = r.Data
	}
	switch status {
	case http.StatusUnauthorized:
		return ErrUnauthorized
	case http.StatusForbidden:
		return ErrForbidden
	case http.StatusTooManyRequests:
		return ErrRateLimited
	}
	if status/100 != 2 {
		return fmt.Errorf("Flow HTTP %d", status)
	}
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) || json.Unmarshal(data, out) != nil {
		return errInvalidResponse
	}
	return nil
}

// Some proxies encode identifiers and cursors as JSON numbers. Preserve their
// full precision, and leave opaque string cursors untouched.
type wireString string

func (v *wireString) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && (b[0] == '-' || b[0] >= '0' && b[0] <= '9') {
		*v = wireString(b)
		return nil
	}
	return json.Unmarshal(b, (*string)(v))
}

// The previous UI explicitly supplied /items and /publish. Use those legacy
// endpoints only with custom servers.
func (c *DirectClient) customPath(path string) bool {
	base := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	return path != "" && base != "" && !strings.EqualFold(base, DefaultBaseURL)
}

// FetchItems combines projects with a 30-day calendar window starting a week
// ago. Use FetchCalendarEvents to select a different range.
func (c *DirectClient) FetchItems(ctx context.Context) ([]Item, error) {
	if !c.customPath(c.ItemsPath) {
		projects, err := c.FetchProjects(ctx)
		if err != nil {
			return nil, err
		}
		start := time.Now().In(kst).AddDate(0, 0, -7)
		events, err := c.FetchCalendarEvents(ctx, start, start.AddDate(0, 0, 30))
		if err != nil {
			return nil, err
		}
		items := make([]Item, 0, len(projects)+len(events))
		for _, event := range events {
			items = append(items, Item{
				ID: event.EventKey, Kind: Calendar, Title: event.Title, Summary: event.Body,
				Project: event.ColaboSrno, DueAt: event.StartAt, EndsAt: event.EndAt,
			})
		}
		for _, project := range projects {
			items = append(items, Item{ID: "project:" + project.ProjectID, Kind: ProjectKind, Project: project.ProjectID, Title: project.Title, URL: project.ProjectURL})
		}
		return items, nil
	}
	var raw json.RawMessage
	if err := c.do(ctx, c.ItemsPath, nil, "", &raw); err != nil {
		return nil, err
	}
	// Accept both an array and an items envelope from the configured API.
	if len(raw) > 0 && raw[0] == '{' {
		var page struct {
			Items json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, err
		}
		raw = page.Items
	}
	var items []Item
	if json.Unmarshal(raw, &items) != nil || items == nil {
		return nil, errors.New("missing Flow items")
	}
	for _, ev := range items {
		if ev.ID == "" {
			return nil, errors.New("invalid Flow item")
		}
	}
	return items, nil
}

// Publish forwards the idempotency key to custom proxies. Native posts are
// never retried here because Flow does not guarantee replay protection.
func (c *DirectClient) Publish(ctx context.Context, p PublishRequest) (PublishReceipt, error) {
	var receipt PublishReceipt
	if !validID(p.ProjectRef) || strings.TrimSpace(p.Title) == "" {
		return receipt, errors.New("missing Flow publish fields")
	}
	if !c.customPath(c.PublishPath) {
		if len(p.AttachmentNames) > 0 && len(p.Files) == 0 {
			return receipt, errors.New("Flow post requires attachment contents")
		}
		body := struct {
			Title    string     `json:"title"`
			Contents string     `json:"contents"`
			Files    []PostFile `json:"files,omitempty"`
		}{p.Title, p.Body, p.Files}
		var result struct {
			PostID  wireString
			TinyURL string
		}
		if err := c.do(ctx, "/user/posts/projects/"+url.PathEscape(p.ProjectRef), body, p.IdempotencyKey, &result); err != nil {
			return receipt, err
		}
		if result.PostID == "" {
			return receipt, errors.New("invalid Flow receipt")
		}
		return PublishReceipt{ID: string(result.PostID), URL: result.TinyURL, IdempotencyKey: p.IdempotencyKey}, nil
	}
	if strings.TrimSpace(p.IdempotencyKey) == "" {
		return receipt, errors.New("missing Flow idempotency key")
	}
	endpoint := c.PublishPath
	if strings.Contains(endpoint, "{projectRef}") {
		endpoint = strings.ReplaceAll(endpoint, "{projectRef}", url.PathEscape(p.ProjectRef))
	}
	if p.AttachmentNames == nil {
		p.AttachmentNames = []string{}
	}
	if err := c.do(ctx, endpoint, &p, p.IdempotencyKey, &receipt); err != nil {
		return PublishReceipt{}, err
	}
	if receipt.ID == "" || (receipt.IdempotencyKey != "" && receipt.IdempotencyKey != p.IdempotencyKey) {
		return PublishReceipt{}, errors.New("invalid Flow receipt")
	}
	receipt.IdempotencyKey = p.IdempotencyKey
	return receipt, nil
}

func validID(id string) bool {
	return strings.TrimSpace(id) != "" && id != "." && id != ".." && !strings.ContainsAny(id, "/\\")
}

type pageInfo struct {
	HasNext    bool
	LastCursor wireString
}

// Guard against inconsistent hasNext flags, cyclic cursors and proxies that
// return an unbounded stream of new cursors.
func pages(ctx context.Context, first string, fetch func(string) (pageInfo, error)) error {
	seen := map[string]bool{}
	for cursor := first; !seen[cursor]; {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(seen) >= 1000 {
			return errors.New("Flow pagination limit exceeded")
		}
		seen[cursor] = true
		page, err := fetch(cursor)
		if err != nil {
			return err
		}
		if !page.HasNext || page.LastCursor == "" || page.LastCursor == "-1" {
			return nil
		}
		cursor = string(page.LastCursor)
	}
	return nil
}

func (c *DirectClient) FetchProjects(ctx context.Context) ([]Project, error) {
	var projects []Project
	err := pages(ctx, "0", func(cursor string) (pageInfo, error) {
		var data struct {
			pageInfo
			Projects []struct {
				ProjectID         wireString
				Title, ProjectURL string
			}
		}
		if err := c.do(ctx, "/user/projects?cursor="+url.QueryEscape(cursor), nil, "", &data); err != nil {
			return pageInfo{}, err
		}
		if data.Projects == nil {
			return pageInfo{}, errInvalidResponse
		}
		for _, p := range data.Projects {
			if p.ProjectID == "" {
				return pageInfo{}, errInvalidResponse
			}
			projects = append(projects, Project{ProjectID: string(p.ProjectID), Title: p.Title, ProjectURL: p.ProjectURL})
		}
		return data.pageInfo, nil
	})
	if err != nil {
		return nil, err
	}
	return projects, nil
}

func (c *DirectClient) FetchCalendars(ctx context.Context) ([]CalendarMeta, error) {
	type calendar struct {
		CalendarSrno, ColaboSrno                                wireString
		CalendarName, CalendarType, CalendarRole, CalendarColor string
	}
	var data struct {
		EditableCalendars, ViewOnlyCalendars, ProjectCalendars []calendar
	}
	if err := c.do(ctx, "/user/calendars", nil, "", &data); err != nil {
		return nil, err
	}
	if data.EditableCalendars == nil && data.ViewOnlyCalendars == nil && data.ProjectCalendars == nil {
		return nil, errInvalidResponse
	}
	var calendars []CalendarMeta
	for _, g := range []struct {
		name string
		rows []calendar
	}{
		{"editable", data.EditableCalendars}, {"viewOnly", data.ViewOnlyCalendars}, {"project", data.ProjectCalendars},
	} {
		for _, v := range g.rows {
			if v.CalendarSrno == "" {
				return nil, errInvalidResponse
			}
			calendars = append(calendars, CalendarMeta{
				CalendarSrno: string(v.CalendarSrno), CalendarName: v.CalendarName,
				CalendarRole: v.CalendarRole, CalendarType: v.CalendarType,
				Group: g.name, Color: v.CalendarColor, ColaboSrno: string(v.ColaboSrno),
			})
		}
	}
	return calendars, nil
}

type eventData struct {
	EventSrno, CalendarSrno, RepeatSrno, RepeatInstanceID, ColaboSrno  wireString
	EventName, EventBody, EventStartDateTime, EventFinishDateTime      string
	AllDayYn, GMTTime, Timezone, Location, CalendarColor, CalendarName string
	Attendances                                                        []struct{ AttendanceName, AttendanceInfo string }
}

func (v eventData) event() (CalendarEvent, error) {
	parse := func(s string) time.Time {
		if len(s) == len(flowTimeLayout) && v.GMTTime != "" {
			if t, err := time.Parse(flowTimeLayout+"GMT-07:00", s+v.GMTTime); err == nil {
				return t
			}
		}
		return ParseTime(s)
	}
	e := CalendarEvent{
		EventSrno: string(v.EventSrno), CalendarSrno: string(v.CalendarSrno), RepeatSrno: string(v.RepeatSrno), RepeatInstanceID: string(v.RepeatInstanceID),
		Title: v.EventName, Body: v.EventBody, StartRaw: v.EventStartDateTime, EndRaw: v.EventFinishDateTime,
		StartAt: parse(v.EventStartDateTime), EndAt: parse(v.EventFinishDateTime), AllDay: v.AllDayYn == "Y",
		Timezone: v.Timezone, Location: v.Location, Color: v.CalendarColor, ColaboSrno: string(v.ColaboSrno), CalendarName: v.CalendarName,
	}
	if e.EventSrno == "" || e.StartAt.IsZero() || e.EndAt.IsZero() {
		return CalendarEvent{}, errInvalidResponse
	}
	if e.Timezone == "" {
		e.Timezone = v.GMTTime
	}
	if e.Timezone == "" {
		e.Timezone = "GMT+09:00"
	}
	e.EventKey = e.EventSrno
	if e.RepeatInstanceID != "" {
		e.EventKey += ":" + e.RepeatInstanceID
	} else if e.RepeatSrno != "" {
		e.EventKey += ":" + e.StartRaw
	}
	for _, a := range v.Attendances {
		name := a.AttendanceName
		if name == "" {
			name = a.AttendanceInfo
		}
		if name != "" {
			e.Attendees = append(e.Attendees, name)
		}
	}
	return e, nil
}

func (c *DirectClient) FetchCalendarEvents(ctx context.Context, start, end time.Time) ([]CalendarEvent, error) {
	if start.IsZero() || !end.After(start) {
		return nil, errors.New("invalid Flow date range")
	}
	q := url.Values{"startDateTime": {start.In(kst).Format(flowTimeLayout)}, "endDateTime": {end.In(kst).Format(flowTimeLayout)}, "pageSize": {"100"}}
	var events []CalendarEvent
	err := pages(ctx, "0", func(cursor string) (pageInfo, error) {
		q.Set("cursor", cursor)
		var data struct {
			pageInfo
			Events []eventData
		}
		if err := c.do(ctx, "/user/calendars/events?"+q.Encode(), nil, "", &data); err != nil {
			return pageInfo{}, err
		}
		if data.Events == nil {
			return pageInfo{}, errInvalidResponse
		}
		for _, row := range data.Events {
			event, err := row.event()
			if err != nil {
				return pageInfo{}, err
			}
			events = append(events, event)
		}
		return data.pageInfo, nil
	})
	if err != nil {
		return nil, err
	}
	return events, nil
}

// FetchCalendarEvent loads details on demand. Keep the original instance times
// so a recurring event in a different time zone is addressed unambiguously.
func (c *DirectClient) FetchCalendarEvent(ctx context.Context, eventSrno, startRaw, endRaw string) (CalendarEvent, error) {
	if !validID(eventSrno) {
		return CalendarEvent{}, errors.New("invalid Flow event ID")
	}
	path := "/user/calendars/events/" + url.PathEscape(eventSrno)
	if startRaw != "" || endRaw != "" {
		path += "?" + url.Values{"eventStartDateTime": {startRaw}, "eventFinishDateTime": {endRaw}}.Encode()
	}
	var data struct {
		eventData
		Event *eventData
	}
	if err := c.do(ctx, path, nil, "", &data); err != nil {
		return CalendarEvent{}, err
	}
	if data.Event != nil {
		return data.Event.event()
	}
	return data.eventData.event()
}

func yn(v bool) string {
	if v {
		return "Y"
	}
	return "N"
}

func (c *DirectClient) CreateCalendarEvent(ctx context.Context, in CreateEventRequest) (CreateEventResult, error) {
	if !validID(in.CalendarSrno) || strings.TrimSpace(in.Title) == "" || in.StartAt.IsZero() || !in.EndAt.After(in.StartAt) {
		return CreateEventResult{}, errors.New("invalid Flow event")
	}
	body := map[string]any{
		"calendarSrno": in.CalendarSrno, "eventName": in.Title, "allDayYn": yn(in.AllDay), "gmtTime": "GMT+09:00",
		"publicYn": yn(in.Public), "publicNameYn": yn(in.PublicName),
		"eventStartTimestamp": in.StartAt.In(kst).Format(flowTimeLayout), "eventFinishTimestamp": in.EndAt.In(kst).Format(flowTimeLayout),
	}
	if in.Body != "" {
		body["eventBody"] = in.Body
	}
	if in.Location != "" {
		body["location"] = in.Location
	}
	if len(in.RepeatEvents) > 0 {
		body["repeatEvents"] = in.RepeatEvents
	}
	var data struct{ EventSrno, RepeatSrno wireString }
	if err := c.do(ctx, "/user/calendars/events", body, "", &data); err != nil {
		return CreateEventResult{}, err
	}
	if data.EventSrno == "" {
		return CreateEventResult{}, errInvalidResponse
	}
	return CreateEventResult{EventSrno: string(data.EventSrno), RepeatSrno: string(data.RepeatSrno)}, nil
}

func (c *DirectClient) FetchChatRooms(ctx context.Context) ([]ChatRoom, error) {
	var rooms []ChatRoom
	err := pages(ctx, "0", func(cursor string) (pageInfo, error) {
		var data struct {
			pageInfo
			ChatRooms []struct {
				RoomID, Type, ProjectID                 wireString
				Title, LastMessage, LastMessageDateTime string
				ParticipantCount, UnreadCount           int
			}
		}
		if err := c.do(ctx, "/user/chats?cursor="+url.QueryEscape(cursor)+"&size=100", nil, "", &data); err != nil {
			return pageInfo{}, err
		}
		if data.ChatRooms == nil {
			return pageInfo{}, errInvalidResponse
		}
		for _, r := range data.ChatRooms {
			if r.RoomID == "" {
				return pageInfo{}, errInvalidResponse
			}
			rooms = append(rooms, ChatRoom{
				RoomID: string(r.RoomID), Title: r.Title, Type: string(r.Type), ProjectID: string(r.ProjectID),
				ParticipantCount: r.ParticipantCount, UnreadCount: r.UnreadCount, LastMessage: r.LastMessage, LastMessageAt: ParseTime(r.LastMessageDateTime),
			})
		}
		return data.pageInfo, nil
	})
	if err != nil {
		return nil, err
	}
	return rooms, nil
}

func (c *DirectClient) FetchChatMessages(ctx context.Context, roomID string, limit int) ([]ChatMessage, error) {
	if !validID(roomID) {
		return nil, errors.New("invalid Flow room ID")
	}
	if limit <= 0 {
		limit = 50
	}
	path := "/user/chats/" + url.PathEscape(roomID) + "/messages"
	var messages []ChatMessage
	err := pages(ctx, "", func(cursor string) (pageInfo, error) {
		q := url.Values{"cursor": {cursor}, "size": {strconv.Itoa(min(50, limit-len(messages)))}}
		var data struct {
			pageInfo
			Messages []struct {
				MessageID, RegisterID                      wireString
				RegisterName, Contents, RegisteredDateTime string
				Attachments                                []struct {
					AttachID wireString
					FileName string
					FileSize int64
				}
			}
		}
		if err := c.do(ctx, path+"?"+q.Encode(), nil, "", &data); err != nil {
			return pageInfo{}, err
		}
		if data.Messages == nil {
			return pageInfo{}, errInvalidResponse
		}
		for _, m := range data.Messages {
			if m.MessageID == "" {
				return pageInfo{}, errInvalidResponse
			}
			msg := ChatMessage{
				MessageID: string(m.MessageID), RoomID: roomID, RegisterID: string(m.RegisterID),
				RegisterName: m.RegisterName, Contents: m.Contents, RegisteredAt: ParseTime(m.RegisteredDateTime),
			}
			for _, a := range m.Attachments {
				msg.Attachments = append(msg.Attachments, ChatAttachment{AttachID: string(a.AttachID), FileName: a.FileName, FileSize: a.FileSize})
			}
			messages = append(messages, msg)
			if len(messages) == limit {
				return pageInfo{}, nil
			}
		}
		return data.pageInfo, nil
	})
	if err != nil {
		return nil, err
	}
	return messages, nil
}

func (c *DirectClient) SendChatMessage(ctx context.Context, roomID, contents string) (SendMessageResult, error) {
	if !validID(roomID) || strings.TrimSpace(contents) == "" {
		return SendMessageResult{}, errors.New("invalid Flow message")
	}
	var result struct{ MessageID wireString }
	if err := c.do(ctx, "/user/chats/"+url.PathEscape(roomID)+"/messages", map[string]string{"contents": contents}, "", &result); err != nil {
		return SendMessageResult{}, err
	}
	if result.MessageID == "" {
		return SendMessageResult{}, errInvalidResponse
	}
	return SendMessageResult{MessageID: string(result.MessageID)}, nil
}
