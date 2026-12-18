package sync

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sinsulhardworker/internal/connector/flow"
	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/remote/pbclient"
)

type phaseRemote struct {
	*mock
	objects             map[string][]byte
	uploaded            []S3Object
	downloadsS3         int
	corrupt, logFailure bool
	duringDownload      func()
	signals             []domain.Signal
	ackID, ackStatus    string
	ackErr              error
	logs                []domain.ActivityLog
}

func phaseDevice(t *testing.T) (*Engine, *phaseRemote) {
	t.Helper()
	r := &phaseRemote{mock: server(), objects: map[string][]byte{}}
	e, _, _ := device(t, r.mock)
	e.remote = r
	return e, r
}

func (r *phaseRemote) UploadS3(_ context.Context, s Session, obj S3Object, b []byte) (S3Object, error) {
	if err := r.check(s); err != nil {
		return S3Object{}, err
	}
	if digest(b) != obj.SHA256 {
		return S3Object{}, errors.New("bad upload")
	}
	r.objects[obj.Key] = b
	r.uploaded = append(r.uploaded, obj)
	return obj, nil
}
func (r *phaseRemote) ListS3(_ context.Context, s Session, bucket, prefix string) ([]S3Object, error) {
	if err := r.check(s); err != nil {
		return nil, err
	}
	out := []S3Object{{Bucket: bucket, Key: prefix + ".other", SHA256: "ignored"}}
	if b, ok := r.objects[prefix]; ok {
		out = append(out, S3Object{Bucket: bucket, Key: prefix, SHA256: digest(b)})
	}
	return out, nil
}
func (r *phaseRemote) DownloadS3(_ context.Context, s Session, bucket, key string) ([]byte, error) {
	r.downloadsS3++
	if r.corrupt {
		return []byte("invalid"), nil
	}
	if r.duringDownload != nil {
		r.duringDownload()
	}
	return r.objects[key], r.check(s)
}
func (r *phaseRemote) ListSignals(_ context.Context, s Session) ([]domain.Signal, error) {
	return r.signals, r.check(s)
}
func (r *phaseRemote) AckSignal(_ context.Context, s Session, id, status string) error {
	r.ackID, r.ackStatus = id, status
	if r.ackErr != nil {
		return r.ackErr
	}
	return r.check(s)
}
func (r *phaseRemote) RunWatchers(_ context.Context, s Session) error { return r.check(s) }
func (r *phaseRemote) AppendLog(_ context.Context, s Session, entry domain.ActivityLog) error {
	if r.logFailure {
		return offline
	}
	r.logs = append(r.logs, entry)
	return r.check(s)
}

func TestArchiveDailyExports(t *testing.T) {
	e, r := phaseDevice(t)
	ctx := t.Context()
	dir := t.TempDir()
	md, report := filepath.Join(dir, "notes.md"), filepath.Join(dir, "daily.xlsx")
	result, err := e.ArchiveDailyExports(ctx, day, md, report)
	must(t, err)
	if !result.Skipped {
		t.Fatal(result)
	}
	login(t, e)
	must(t, os.WriteFile(md, []byte("notes"), 0600))
	must(t, os.WriteFile(report, []byte("sheet"), 0600))
	r.expired = true
	result, err = e.ArchiveDailyExports(ctx, day, md, report)
	must(t, err)
	if result.PersonalKey != "users/account/journals/2026/03/2026-03-01.md" || result.CompanyKey != "users/account/reports/2026/03/daily.xlsx" || result.Uploaded != 2 || result.Bucket != "shw-archive" || r.refreshes != 1 {
		t.Fatal(result)
	}
	if len(r.uploaded) != 2 || r.uploaded[0].Category != "journal" || r.uploaded[1].Category != "report" || string(r.objects[result.CompanyKey]) != "sheet" || string(r.objects[result.PersonalKey]) != "notes" {
		t.Fatal(r.uploaded)
	}
	logs, err := e.store.ListActivityLogs(1)
	must(t, err)
	if len(logs) != 1 || len(r.logs) != 1 || logs[0].ID != r.logs[0].ID || logs[0].Status != "ok" || strings.Contains(logs[0].DetailJSON, dir) {
		t.Fatal(logs)
	}
	r.down = true
	result, err = e.ArchiveDailyExports(ctx, day, md, report)
	must(t, err)
	if !result.Skipped || len(r.uploaded) != 2 {
		t.Fatal(result)
	}
	r.down = false
	must(t, e.store.UpdateSettings(func(v *domain.AppSettings) { v.AutoUploadS3 = false }))
	result, err = e.ArchiveDailyExports(ctx, day, md, report)
	must(t, err)
	if !result.Skipped || len(r.uploaded) != 2 {
		t.Fatal(result)
	}
	for _, key := range []string{"../a", "a/../b", "/b", "a:b", "a\\b", "a//b", "bad\nkey"} {
		if validObject("bucket", key) {
			t.Error(key)
		}
	}
}
func TestManagedTransfers(t *testing.T) {
	e, r := phaseDevice(t)
	login(t, e)
	ctx := t.Context()
	dst := filepath.Join(t.TempDir(), "sheet.xlsx")
	must(t, os.WriteFile(dst, []byte("first"), 0600))
	id, err := e.store.SaveManagedFile(domain.ManagedFile{Name: "sheet.xlsx", LogicalKey: "daily", LocalPath: dst})
	must(t, err)
	must(t, e.SyncManagedFileUp(ctx, id))
	must(t, e.SyncManagedFileUp(ctx, id))
	must(t, e.SyncManagedFileDown(ctx, id))
	f, err := e.store.GetManagedFile(id)
	must(t, err)
	if f.S3Bucket != "shw-archive" || f.S3Key != "users/account/managed/daily/sheet.xlsx" || f.Version != 1 || f.SHA256 != digest([]byte("first")) || len(r.uploaded) != 1 || r.downloadsS3 != 1 {
		t.Fatal(f)
	}
	r.objects[f.S3Key] = []byte("second")
	r.corrupt = true
	if err = e.SyncManagedFileDown(ctx, id); err == nil {
		t.Fatal("ignored checksum")
	}
	data, err := os.ReadFile(dst)
	must(t, err)
	if string(data) != "first" {
		t.Fatal("damaged local file")
	}
	r.corrupt = false
	must(t, e.SyncManagedFileDown(ctx, id))
	must(t, e.SyncManagedFileDown(ctx, id))
	data, err = os.ReadFile(dst)
	must(t, err)
	if string(data) != "first" || filepath.Dir(f.LocalPath) != domain.PathsFor(e.dataDir).ManagedDir() {
		t.Fatal("download changed external source", f)
	}
	dst = f.LocalPath
	data, err = os.ReadFile(dst)
	must(t, err)
	if string(data) != "second" || r.downloadsS3 != 3 {
		t.Fatal(string(data), r.downloadsS3)
	}
	must(t, os.WriteFile(dst, []byte("third"), 0600))
	must(t, e.SyncManagedFileUp(ctx, id))
	f, err = e.store.GetManagedFile(id)
	must(t, err)
	if f.Version != 3 || string(r.objects[f.S3Key]) != "third" || len(r.uploaded) != 2 {
		t.Fatal(f)
	}
	f.LocalPath = ""
	_, err = e.store.SaveManagedFile(f)
	must(t, err)
	must(t, e.SyncManagedFileDown(ctx, id))
	f, err = e.store.GetManagedFile(id)
	must(t, err)
	if filepath.Dir(f.LocalPath) != filepath.Join(e.dataDir, "managed") || f.Version != 3 {
		t.Fatal(f)
	}
	r.objects[f.S3Key] = []byte("new remote")
	r.duringDownload = func() { must(t, os.WriteFile(f.LocalPath, []byte("concurrent edit"), 0600)) }
	if err = e.SyncManagedFileDown(ctx, id); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	data, err = os.ReadFile(f.LocalPath)
	must(t, err)
	if string(data) != "concurrent edit" {
		t.Fatal("overwrote concurrent edit")
	}
}
func TestSignalPullAndAck(t *testing.T) {
	e, r := phaseDevice(t)
	login(t, e)
	ctx := t.Context()
	sig := domain.Signal{ID: "id", DedupeKey: "dedupe", Title: "Review", SignalType: "notice", DeliverAt: time.Now().Add(-time.Minute)}
	r.signals = []domain.Signal{sig, sig, {ID: "done", Status: "done"}}
	calls := 0
	e.OnSignals = func() {
		calls++
		items, err := e.store.Pending(time.Now())
		must(t, err)
		if len(items) != 1 || items[0].SignalID != sig.ID || items[0].Kind != domain.KindSignal {
			t.Fatal(items)
		}
	}
	r.ackErr = offline
	for _, want := range []int{1, 0} {
		n, err := e.PullSignals(ctx)
		must(t, err)
		if n != want || calls != 1 || r.ackStatus != "delivered" {
			t.Fatal(n, calls)
		}
		r.ackErr = nil
	}
	got, err := e.store.GetSignal(sig.ID)
	must(t, err)
	if r.ackID != sig.ID || r.ackStatus != "delivered" || got.Status != "delivered" {
		t.Fatal(got)
	}
	r.down = true
	if err = e.AckSignal(ctx, sig.ID, "done"); err == nil {
		t.Fatal("lost failure")
	}
	got, err = e.store.GetSignal(sig.ID)
	must(t, err)
	if got.Status != "done" {
		t.Fatal(got)
	}
	r.down, r.signals, r.ackStatus = false, nil, ""
	_, err = e.PullSignals(ctx)
	must(t, err)
	if r.ackStatus != "done" || r.ackID != sig.ID {
		t.Fatal("missing retry", r.ackStatus)
	}
	r.ackStatus = ""
	_, err = e.SyncNow(ctx)
	must(t, err)
	if r.ackStatus != "" {
		t.Fatal("retried a settled ack")
	}
}

func TestSyncNowRetriesTerminalAck(t *testing.T) {
	for _, status := range []int{404, 409} {
		e, r := phaseDevice(t)
		login(t, e)
		ctx := t.Context()
		r.signals = []domain.Signal{{ID: "notice", DedupeKey: "notice", SignalType: "notice", Title: "Review"}}
		_, err := e.PullSignals(ctx)
		must(t, err)
		r.down = true
		if err := e.AckSignal(ctx, "notice", "dismissed"); !errors.Is(err, offline) {
			t.Fatal(err)
		}
		r.down, r.ackStatus = false, ""
		r.ackErr = pbError(&pbclient.APIError{Status: status})
		_, err = e.SyncNow(ctx)
		must(t, err)
		if r.ackStatus != "dismissed" {
			t.Fatal("missing retry", status)
		}
		r.ackStatus = ""
		_, err = e.SyncNow(ctx)
		must(t, err)
		if r.ackStatus != "" {
			t.Fatal("retried settled ack", status)
		}
		_, err = e.PullSignals(ctx)
		must(t, err)
		sig, err := e.store.GetSignal("notice")
		must(t, err)
		if sig.Status != "dismissed" {
			t.Fatal("late delivery overwrote dismissal")
		}
	}
}
func TestLocalActivitySurvivesLogFailures(t *testing.T) {
	e, r := phaseDevice(t)
	entry := domain.ActivityLog{Category: "system", Action: "check", Title: "Ready"}
	must(t, e.RecordActivity(t.Context(), entry))
	login(t, e)
	must(t, e.RecordActivity(t.Context(), entry))
	r.logFailure = true
	must(t, e.RecordActivity(t.Context(), entry))
	logs, err := e.store.ListActivityLogs(10)
	must(t, err)
	if len(logs) != 3 || len(r.logs) != 1 || logs[1].ID != r.logs[0].ID || logs[0].Status != "ok" {
		t.Fatal(logs)
	}
}

type flowRemote struct {
	*mock
	syncs            int
	create           flow.CreateEventRequest
	limit            int
	roomID, contents string
}

func (r *flowRemote) FlowSyncNow(_ context.Context, s Session) error {
	r.syncs++
	return r.check(s)
}

func (r *flowRemote) FlowProjects(_ context.Context, s Session) ([]flow.Project, error) {
	return []flow.Project{{ProjectID: "p"}}, r.check(s)
}

func (r *flowRemote) FlowCalendars(_ context.Context, s Session) ([]flow.CalendarMeta, error) {
	return []flow.CalendarMeta{{CalendarSrno: "c"}}, r.check(s)
}

func (r *flowRemote) FlowCalendarEvents(_ context.Context, s Session, start, end time.Time) ([]flow.CalendarEvent, error) {
	return []flow.CalendarEvent{{EventKey: "e", StartAt: start, EndAt: end}}, r.check(s)
}

func (r *flowRemote) FlowCreateCalendarEvent(_ context.Context, s Session, in flow.CreateEventRequest) (flow.CreateEventResult, error) {
	r.create = in
	return flow.CreateEventResult{EventSrno: "e"}, r.check(s)
}

func (r *flowRemote) FlowChatRooms(_ context.Context, s Session) ([]flow.ChatRoom, error) {
	return []flow.ChatRoom{{RoomID: "r"}}, r.check(s)
}

func (r *flowRemote) FlowChatMessages(_ context.Context, s Session, roomID string, limit int) ([]flow.ChatMessage, error) {
	r.limit = limit
	return []flow.ChatMessage{{RoomID: roomID, MessageID: "m"}}, r.check(s)
}

func (r *flowRemote) FlowSendChatMessage(_ context.Context, s Session, roomID, contents string) (flow.SendMessageResult, error) {
	r.roomID, r.contents = roomID, contents
	return flow.SendMessageResult{MessageID: "sent"}, r.check(s)
}

func TestFlowV2Session(t *testing.T) {
	r := &flowRemote{mock: server()}
	e, _, v := device(t, r.mock)
	ctx := t.Context()
	if err := e.FlowSyncNow(ctx); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
	if _, err := e.FlowChatRooms(ctx); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
	e.remote = r
	if _, err := e.FlowCalendars(ctx); !errors.Is(err, ErrAuthNeeded) {
		t.Fatal(err)
	}
	login(t, e)
	claims := fmt.Sprintf(`{"exp":%d}`, time.Now().Add(time.Hour).Unix())
	token := "header." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".sig"
	r.tokens[token] = true
	v[TokenSecretKey] = []byte(token)
	must(t, e.FlowSyncNow(ctx))
	if r.syncs != 1 || r.refreshes != 1 || string(v[TokenSecretKey]) == token {
		t.Fatal("missing proactive refresh")
	}
	r.expired = true
	projects, err := e.FlowProjects(ctx)
	must(t, err)
	if len(projects) != 1 || projects[0].ProjectID != "p" || r.refreshes != 2 {
		t.Fatal(projects, r.refreshes)
	}
	cal, err := e.FlowCalendars(ctx)
	must(t, err)
	if len(cal) != 1 || cal[0].CalendarSrno != "c" {
		t.Fatal(cal)
	}
	start := time.Now()
	end := start.Add(time.Hour)
	events, err := e.FlowCalendarEvents(ctx, start, end)
	must(t, err)
	if len(events) != 1 || events[0].EventKey != "e" || events[0].StartAt != start || events[0].EndAt != end {
		t.Fatal(events)
	}
	result, err := e.FlowCreateCalendarEvent(ctx, flow.CreateEventRequest{CalendarSrno: "c", Title: "Event", StartAt: start, EndAt: end})
	must(t, err)
	if result.EventSrno != "e" || r.create.CalendarSrno != "c" || r.create.Title != "Event" || r.create.StartAt != start || r.create.EndAt != end {
		t.Fatal(result)
	}
	rooms, err := e.FlowChatRooms(ctx)
	must(t, err)
	if len(rooms) != 1 || rooms[0].RoomID != "r" {
		t.Fatal(rooms)
	}
	msgs, err := e.FlowChatMessages(ctx, "r", 17)
	must(t, err)
	if len(msgs) != 1 || msgs[0].RoomID != "r" || msgs[0].MessageID != "m" || r.limit != 17 {
		t.Fatal(msgs)
	}
	r.expired = true
	sent, err := e.FlowSendChatMessage(ctx, "r", "hello")
	must(t, err)
	if sent.MessageID != "sent" || r.roomID != "r" || r.contents != "hello" || r.refreshes != 3 {
		t.Fatal(sent)
	}
	r.down = true
	if _, err := e.FlowProjects(ctx); !errors.Is(err, offline) {
		t.Fatal(err)
	}
}
