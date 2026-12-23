package sync

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"sinsulhardworker/internal/connector/flow"
	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/remote/pbclient"
	"sinsulhardworker/internal/store/sqlite"
)

// PBRemote uses a separate authenticated client per session/request. This
// keeps a running stream independent of login attempts and URL changes.
// The clients share the HTTP transport and its connection pool.
type PBRemote struct {
	version, hostname string
	options           []pbclient.Option
}

var _ Remote = (*PBRemote)(nil)

func NewPBRemote(version string, opts ...pbclient.Option) *PBRemote {
	host, _ := os.Hostname()
	return &PBRemote{version: version, hostname: host, options: opts}
}

func (p *PBRemote) client(s Session) *pbclient.Client {
	opts := append([]pbclient.Option{pbclient.WithSession(s.Token, s.UserID)}, p.options...)
	return pbclient.New(s.ServerURL, opts...)
}

func pbError(err error) error {
	if pbclient.IsUnauthorized(err) || errors.Is(err, pbclient.ErrNotAuthenticated) {
		return ErrUnauthorized
	}
	if pbclient.IsConflict(err) {
		return errors.Join(ErrConflict, err)
	}
	return err
}

func (p *PBRemote) Health(ctx context.Context, server string) error {
	r, err := pbclient.New(server, p.options...).Health(ctx)
	if err == nil && !r.OK {
		return errors.New("pbclient: unhealthy server")
	}
	return pbError(err)
}

func (p *PBRemote) AuthWithPassword(ctx context.Context, server, email, password string) (Auth, error) {
	r, err := pbclient.New(server, p.options...).AuthWithPassword(ctx, email, password)
	return Auth{r.Record.ID, r.Token}, pbError(err)
}

func (p *PBRemote) AuthRefresh(ctx context.Context, s Session) (Auth, error) {
	r, err := p.client(s).AuthRefresh(ctx)
	return Auth{r.Record.ID, r.Token}, pbError(err)
}

func (p *PBRemote) Bootstrap(ctx context.Context, s Session) (Bootstrap, error) {
	r, err := p.client(s).BootstrapDevice(ctx, pbclient.BootstrapOptions{DeviceID: s.DeviceID, DeviceName: p.hostname, AppVersion: p.version})
	if err != nil {
		return Bootstrap{}, pbError(err)
	}
	if r.UserID != "" && r.UserID != s.UserID {
		return Bootstrap{}, sqlite.ErrAccountMismatch
	}
	b := Bootstrap{Cursor: r.Cursor, Keys: Keys{OpenAI: r.Keys.OpenAI, Gemini: r.Keys.Gemini, Flow: r.Keys.Flow,
		OpenAISource: r.Keys.OpenAISource, GeminiSource: r.Keys.GeminiSource, FlowSource: r.Keys.FlowSource}}
	for _, t := range r.Templates {
		at, err := pbclient.ParseTime(t.UpdatedAt)
		if err != nil {
			return Bootstrap{}, err
		}
		if t.Collection == "" {
			t.Collection = pbclient.CollectionTemplates
		}
		b.Templates = append(b.Templates, Template{ID: t.ID, Collection: t.Collection, Kind: t.Kind, Name: t.Name, File: t.File, SHA256: t.SHA256, UpdatedAt: at})
	}
	return b, nil
}

func (p *PBRemote) SaveKeys(ctx context.Context, s Session, k KeysUpdate) error {
	_, err := p.client(s).SaveKeys(ctx, pbclient.KeysUpdate{OpenAI: k.OpenAI, Gemini: k.Gemini, Flow: k.Flow})
	return pbError(err)
}

func (p *PBRemote) Push(ctx context.Context, s Session, ops []sqlite.OutboxOp) (PushResult, error) {
	req := pbclient.PushRequest{DeviceID: s.DeviceID}
	for _, op := range ops {
		req.Changes = append(req.Changes, pbclient.Change{OpID: op.OpID, EntityType: op.EntityType, UID: op.EntityUID, Op: pbclient.Op(op.Op), BaseRevision: op.BaseRevision, DeletedAt: op.DeletedAt, Payload: op.PayloadJSON})
	}
	r, err := p.client(s).Push(ctx, req)
	if err != nil {
		return PushResult{}, pbError(err)
	}
	out := PushResult{Accepted: r.Accepted, Revisions: map[string]int64{}, Conflicts: map[string]sqlite.SyncRecord{}}
	for _, ack := range r.Results {
		out.Revisions[ack.OpID] = ack.Revision
	}
	for _, c := range r.Conflicts {
		out.Conflicts[c.OpID] = sqlite.SyncRecord{EntityType: c.EntityType, EntityUID: c.UID, Revision: c.ServerRevision, DeletedAt: c.ServerDeletedAt, PayloadJSON: c.ServerPayload}
	}
	return out, nil
}

func (p *PBRemote) Pull(ctx context.Context, s Session, cursor int64, limit int) (Page, error) {
	r, err := p.client(s).Pull(ctx, cursor, limit)
	if err != nil {
		return Page{}, pbError(err)
	}
	if r.LatestCursor < cursor {
		return Page{}, errJournalReset
	}
	page := Page{Cursor: r.NextCursor, HasMore: r.HasMore}
	for _, v := range r.Changes {
		page.Records = append(page.Records, sqlite.SyncRecord{EntityType: v.EntityType, EntityUID: v.UID, Revision: v.Revision, DeletedAt: v.DeletedAt, PayloadJSON: v.Payload})
	}
	return page, nil
}

func (p *PBRemote) FullSnapshot(ctx context.Context, s Session) (Page, error) {
	r, err := p.client(s).FullSnapshot(ctx)
	if err != nil {
		return Page{}, pbError(err)
	}
	page := Page{Cursor: r.Cursor}
	for _, v := range r.Records {
		page.Records = append(page.Records, sqlite.SyncRecord{EntityType: v.EntityType, EntityUID: v.UID, Revision: v.Revision, DeletedAt: v.DeletedAt, PayloadJSON: v.Payload})
	}
	return page, nil
}

func (p *PBRemote) UploadTemplate(ctx context.Context, s Session, t Template, data []byte) error {
	_, err := p.client(s).UploadTemplate(ctx, t.Kind, t.Name, t.SHA256, t.Name, data)
	return pbError(err)
}

func (p *PBRemote) DownloadProtectedFile(ctx context.Context, s Session, t Template) ([]byte, error) {
	data, err := p.client(s).DownloadProtectedFile(ctx, t.Collection, t.ID, t.File)
	return data, pbError(err)
}

func (p *PBRemote) UploadDBSnapshot(ctx context.Context, s Session, path, sha string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	_, err = p.client(s).UploadDBSnapshot(ctx, s.DeviceID, sha, filepath.Base(path), data)
	return pbError(err)
}

const (
	flowCalendarTopic = "shw_flow_calendar/*"
	flowChatsTopic    = "shw_flow_chats/*"
)

func (p *PBRemote) SubscribeRealtime(ctx context.Context, s Session, trigger func(string)) error {
	topics := []string{pbclient.CollectionSyncChanges + "/*", pbclient.CollectionSignals + "/*", flowCalendarTopic, flowChatsTopic}
	return pbError(p.client(s).SubscribeRealtime(ctx, topics, func(event pbclient.RealtimeEvent) { trigger(event.Topic) }))
}

var (
	_ S3Remote     = (*PBRemote)(nil)
	_ LogReader    = (*PBRemote)(nil)
	_ LogRemote    = (*PBRemote)(nil)
	_ SignalRemote = (*PBRemote)(nil)
	_ FlowV2Remote = (*PBRemote)(nil)
	_ FlowRemote   = (*PBRemote)(nil)
)

func object(o pbclient.S3Object) S3Object {
	return S3Object{Bucket: o.Bucket, Key: o.Key, Category: o.Category, Filename: o.Filename, SHA256: o.SHA256}
}

func (p *PBRemote) UploadS3(ctx context.Context, s Session, o S3Object, data []byte) (S3Object, error) {
	v, err := p.client(s).UploadS3(ctx, pbclient.S3UploadRequest{Bucket: o.Bucket, Key: o.Key, Category: o.Category, Filename: o.Filename, SHA256: o.SHA256, Data: data})
	return object(v), pbError(err)
}

func (p *PBRemote) ListS3(ctx context.Context, s Session, bucket, prefix string) ([]S3Object, error) {
	rows, err := p.client(s).ListS3(ctx, pbclient.S3ListOptions{Bucket: bucket, Prefix: prefix})
	var out []S3Object
	for _, v := range rows {
		out = append(out, object(v))
	}
	return out, pbError(err)
}

func (p *PBRemote) DownloadS3(ctx context.Context, s Session, bucket, key string) ([]byte, error) {
	r, err := p.client(s).DownloadS3(ctx, bucket, key)
	if err == nil && r.SHA256 != "" && digest(r.Data) != r.SHA256 {
		return nil, errors.New("S3 checksum mismatch")
	}
	return r.Data, pbError(err)
}

func (p *PBRemote) AppendLog(ctx context.Context, s Session, l domain.ActivityLog) error {
	entry := pbclient.LogEntry{Category: l.Category, Action: l.Action, Title: l.Title, Status: l.Status}
	if l.DetailJSON != "" {
		entry.Detail = json.RawMessage(l.DetailJSON)
	}
	// The server assigns a separate row ID. Preserve the local ID for
	// deduplication when this PC reads its own activity back.
	var detail map[string]json.RawMessage
	if l.ID != "" && json.Unmarshal([]byte(l.DetailJSON), &detail) == nil && detail != nil {
		detail["clientLogId"], _ = json.Marshal(l.ID)
		entry.Detail = detail
	}
	_, err := p.client(s).AppendLog(ctx, entry)
	return pbError(err)
}

func (p *PBRemote) ListLogs(ctx context.Context, s Session, limit int) ([]domain.ActivityLog, error) {
	rows, err := p.client(s).ListLogs(ctx, "", limit)
	if err != nil {
		return nil, pbError(err)
	}
	var out []domain.ActivityLog
	for _, v := range rows {
		at, err := pbclient.ParseTime(v.CreatedAt)
		if err != nil {
			return nil, err
		}
		var origin struct {
			ClientLogID string `json:"clientLogId"`
		}
		if json.Unmarshal(v.Detail, &origin) == nil && origin.ClientLogID != "" {
			v.ID = origin.ClientLogID
		}
		out = append(out, domain.ActivityLog{ID: v.ID, Category: v.Category, Action: v.Action, Title: v.Title, Status: v.Status, DetailJSON: string(v.Detail), CreatedAt: at})
	}
	return out, nil
}

func (p *PBRemote) ListSignals(ctx context.Context, s Session) ([]domain.Signal, error) {
	rows, err := p.client(s).ListSignals(ctx, pbclient.SignalListOptions{Status: pbclient.SignalPending, Limit: pbclient.MaxSignalListLimit})
	if err != nil {
		return nil, pbError(err)
	}
	var out []domain.Signal
	for _, v := range rows {
		created, _ := pbclient.ParseTime(v.CreatedAt)
		sig := domain.Signal{ID: v.ID, DedupeKey: v.DedupeKey, Title: v.Title, SignalType: v.SignalType, Status: v.Status, CreatedAt: created, DeliverAt: v.DeliverTime(), PayloadJSON: string(v.Payload)}
		if sig.DedupeKey == "" {
			sig.DedupeKey = v.ID
		}
		var payload pbclient.WatcherMatchPayload
		if json.Unmarshal(v.Payload, &payload) == nil {
			sig.SourceURL, sig.TargetProject = payload.SourceURL, payload.TargetProjectRef
			for _, a := range payload.S3Keys {
				if a.Key != "" {
					sig.AttachmentKeys = append(sig.AttachmentKeys, a.Key)
				}
			}
		}
		out = append(out, sig)
	}
	return out, nil
}

func (p *PBRemote) AckSignal(ctx context.Context, s Session, id, status string) error {
	_, err := p.client(s).AckSignal(ctx, id, status)
	return pbError(err)
}

func (p *PBRemote) RunWatchers(ctx context.Context, s Session) error {
	result, err := p.client(s).RunWatchers(ctx)
	if err == nil && len(result.Errors) > 0 {
		return errors.New("watcher run partially failed")
	}
	return pbError(err)
}

func flowError(err error) error {
	if pbclient.IsFlowRateLimited(err) {
		return errors.Join(flow.ErrRateLimited, err)
	}
	if pbclient.IsFlowNotConfigured(err) {
		return errors.Join(ErrFlowNotConfigured, err)
	}
	return pbError(err)
}

func (p *PBRemote) FlowStatus(ctx context.Context, s Session) (FlowStatus, error) {
	v, err := p.client(s).FlowStatus(ctx)
	return FlowStatus{Configured: v.Configured, HasKey: v.HasKey, BaseURL: v.BaseURL, KeySource: v.KeySource, ItemsPathConfigured: v.ItemsPathConfigured, PublishPathConfigured: v.PublishPathConfigured}, flowError(err)
}

func (p *PBRemote) FlowItems(ctx context.Context, s Session, project string) ([]flow.Item, error) {
	rows, err := p.client(s).FlowItems(ctx, pbclient.FlowItemsOptions{Project: project})
	if err != nil {
		return nil, flowError(err)
	}
	var out []flow.Item
	for _, v := range rows {
		out = append(out, flow.Item{ID: v.ID, Kind: flow.NormalizeKind(v.Kind), Project: v.Project, Title: v.Title, Summary: v.Summary, URL: v.URL, DueAt: flow.ParseTime(v.DueAt), EndsAt: flow.ParseTime(v.EndsAt)})
	}
	return out, nil
}

func (p *PBRemote) FlowPublish(ctx context.Context, s Session, in flow.PublishRequest) (flow.PublishReceipt, error) {
	v, err := p.client(s).FlowPublish(ctx, pbclient.FlowPublishRequest{ProjectRef: in.ProjectRef, Title: in.Title, Body: in.Body, AttachmentKeys: in.AttachmentNames, IdempotencyKey: in.IdempotencyKey})
	if err == nil && !v.OK {
		return flow.PublishReceipt{}, errors.New("invalid Flow receipt")
	}
	return flow.PublishReceipt{ID: v.ExternalID, URL: v.URL, Duplicate: v.Duplicate, IdempotencyKey: in.IdempotencyKey}, flowError(err)
}

func (p *PBRemote) FlowSyncNow(ctx context.Context, s Session) error {
	v, err := p.client(s).FlowSyncNow(ctx)
	if err != nil {
		return flowError(err)
	}
	for _, failure := range v.Errors {
		// These statuses come from Flow, not the PocketBase session.
		switch {
		case failure.Status == 401 || failure.Code == "UNAUTHORIZED_ERROR":
			return flow.ErrUnauthorized
		case failure.Status == 403 || failure.Code == "FORBIDDEN_ERROR":
			return flow.ErrForbidden
		case failure.Status == 429 || failure.Code == "flow_rate_limited":
			return flow.ErrRateLimited
		}
	}
	if !v.OK || len(v.Errors) > 0 {
		return errors.New("Flow sync incomplete")
	}
	return nil
}

func (p *PBRemote) FlowProjects(ctx context.Context, s Session) ([]flow.Project, error) {
	rows, err := p.client(s).FlowProjects(ctx, false)
	out := make([]flow.Project, 0, len(rows))
	for _, v := range rows {
		out = append(out, flow.Project{ProjectID: v.ProjectID, Title: v.Title, ProjectURL: v.ProjectURL})
	}
	return out, flowError(err)
}

func (p *PBRemote) FlowCalendars(ctx context.Context, s Session) ([]flow.CalendarMeta, error) {
	rows, err := p.client(s).FlowCalendars(ctx)
	out := make([]flow.CalendarMeta, 0, len(rows))
	for _, v := range rows {
		out = append(out, flow.CalendarMeta{CalendarSrno: v.CalendarSrno, CalendarName: v.CalendarName, CalendarType: v.CalendarType, CalendarRole: v.CalendarRole, Group: v.GroupKind, Color: v.Color, ColaboSrno: v.ColaboSrno})
	}
	return out, flowError(err)
}

func (p *PBRemote) FlowCalendarEvents(ctx context.Context, s Session, start, end time.Time) ([]flow.CalendarEvent, error) {
	return p.calendarEvents(ctx, s, start, end, false)
}

func (p *PBRemote) calendarEvents(ctx context.Context, s Session, start, end time.Time, refresh bool) ([]flow.CalendarEvent, error) {
	rows, err := p.client(s).FlowCalendarEvents(ctx, start, end, refresh)
	out := make([]flow.CalendarEvent, 0, len(rows))
	for _, v := range rows {
		event := flow.CalendarEvent{
			EventKey: v.EKey, EventSrno: v.EventSrno, CalendarSrno: v.CalendarSrno, RepeatSrno: v.RepeatSrno, RepeatInstanceID: v.RepeatInstanceID,
			Title: v.EventName, Body: v.EventBody, StartAt: v.StartTime(), EndAt: v.EndTime(), StartRaw: v.StartRaw, EndRaw: v.EndRaw,
			AllDay: v.AllDay, Timezone: v.Timezone, Location: v.Location, ColaboSrno: v.ColaboSrno, Color: v.EventColor,
		}
		for _, a := range v.Attendees {
			if name := cmp.Or(a.Name, a.ID); name != "" {
				event.Attendees = append(event.Attendees, name)
			}
		}
		out = append(out, event)
	}
	return out, flowError(err)
}

func (p *PBRemote) FlowCreateCalendarEvent(ctx context.Context, s Session, in flow.CreateEventRequest) (flow.CreateEventResult, error) {
	req := pbclient.FlowCreateEventRequest{CalendarSrno: in.CalendarSrno, EventName: in.Title, EventBody: in.Body, Location: in.Location,
		Start: in.StartAt, End: in.EndAt, AllDay: in.AllDay, Public: &in.Public, PublicName: &in.PublicName, IdempotencyKey: in.IdempotencyKey}
	if len(in.RepeatEvents) > 0 {
		data, err := json.Marshal(in.RepeatEvents)
		if err != nil {
			return flow.CreateEventResult{}, err
		}
		req.RepeatEvents = data
	}
	v, err := p.client(s).FlowCreateCalendarEvent(ctx, req)
	if err == nil && !v.OK {
		err = errors.New("invalid Flow event receipt")
	}
	return flow.CreateEventResult{EventSrno: v.EventSrno, RepeatSrno: v.RepeatSrno}, flowError(err)
}

func (p *PBRemote) FlowChatRooms(ctx context.Context, s Session) ([]flow.ChatRoom, error) {
	rows, err := p.client(s).FlowChatRooms(ctx, false)
	out := make([]flow.ChatRoom, 0, len(rows))
	for _, v := range rows {
		at, _ := pbclient.ParseTime(v.LastMessageAt)
		out = append(out, flow.ChatRoom{RoomID: v.RoomID, Title: v.Title, Type: v.RoomType, ProjectID: v.ProjectID,
			ParticipantCount: v.ParticipantCount, UnreadCount: v.UnreadCount, LastMessage: v.LastMessage, LastMessageAt: at})
	}
	return out, flowError(err)
}

func (p *PBRemote) FlowChatMessages(ctx context.Context, s Session, roomID string, limit int) ([]flow.ChatMessage, error) {
	rows, err := p.client(s).FlowChatMessages(ctx, roomID, limit, false)
	out := make([]flow.ChatMessage, 0, len(rows))
	for _, v := range rows {
		msg := flow.ChatMessage{MessageID: v.MessageID, RoomID: v.RoomID, RegisterID: v.RegisterID, RegisterName: v.RegisterName, Contents: v.Contents, RegisteredAt: v.RegisteredTime()}
		for _, a := range v.Attachments {
			msg.Attachments = append(msg.Attachments, flow.ChatAttachment{AttachID: a.ID, FileName: a.Name, FileSize: a.Size})
		}
		out = append(out, msg)
	}
	return out, flowError(err)
}

func (p *PBRemote) FlowSendChatMessage(ctx context.Context, s Session, roomID, contents string) (flow.SendMessageResult, error) {
	v, err := p.client(s).FlowSendChatMessage(ctx, roomID, contents)
	if err == nil && !v.OK {
		err = errors.New("invalid Flow message receipt")
	}
	return flow.SendMessageResult{MessageID: v.MessageID}, flowError(err)
}
