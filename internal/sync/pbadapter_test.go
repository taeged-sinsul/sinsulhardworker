package sync

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"sinsulhardworker/internal/connector/flow"
	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/remote/pbclient"
	"sinsulhardworker/internal/store/sqlite"
)

func TestPBRemotePartialKeyWireFormat(t *testing.T) {
	key := rand.Text()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if r.Method != http.MethodPut || r.URL.Path != "/api/shw/keys" || json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 1 || body["openai"] != key {
			t.Error("expected only the OpenAI field")
		}
		io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()
	remote := NewPBRemote("0.2.0")
	must(t, remote.SaveKeys(t.Context(), Session{ServerURL: srv.URL, UserID: "owner", Token: rand.Text()}, KeysUpdate{OpenAI: &key}))
}

func TestPBRemoteEngine(t *testing.T) {
	ctx := t.Context()
	token, password, fileToken := rand.Text(), rand.Text(), rand.Text()
	keys := pbclient.AIKeys{OpenAI: rand.Text(), Gemini: rand.Text(), Flow: rand.Text(), FlowSource: "user"}
	md, sheet := "# 개인 일지", "통합 문서"
	var down, expired, reset atomic.Bool
	var pushes atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/shw/health", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"ok":true}`) })
	mux.HandleFunc("POST /api/collections/users/auth-with-password", func(w http.ResponseWriter, r *http.Request) {
		var login map[string]string
		if json.NewDecoder(r.Body).Decode(&login) != nil || login["password"] != password || login["identity"] != "me@example.test" {
			t.Error("credentials")
			w.WriteHeader(400)
			return
		}
		json.NewEncoder(w).Encode(pbclient.AuthResult{Token: token, Record: pbclient.AuthRecord{ID: "owner"}})
	})
	mux.HandleFunc("GET /api/shw/bootstrap", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Header.Get("Authorization") != token || q.Get("deviceId") == "" || q.Get("deviceName") == "" || q.Get("appVersion") != "0.2.0" {
			t.Error("missing session or device")
		}
		json.NewEncoder(w).Encode(pbclient.BootstrapResponse{UserID: "owner", Cursor: 8, Keys: keys, Templates: []pbclient.TemplateMeta{
			{ID: "a", Kind: PersonalTemplate, File: "a.md", SHA256: digest([]byte(md))},
			{ID: "b", Kind: CompanyTemplate, File: "b.xlsx", SHA256: digest([]byte(sheet))},
		}})
	})
	mux.HandleFunc("POST /api/files/token", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"token": fileToken})
	})
	mux.HandleFunc("GET /api/files/shw_templates/{id}/{name}", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("token") != fileToken {
			t.Error("missing file token")
		}
		io.WriteString(w, map[string]string{"a.md": md, "b.xlsx": sheet}[r.PathValue("name")])
	})
	mux.HandleFunc("GET /api/shw/sync/snapshot/full", func(w http.ResponseWriter, r *http.Request) {
		if reset.Load() {
			io.WriteString(w, `{"cursor":1,"records":[{"entityType":"daily_note","uid":"2026-03-01","revision":1,"payload":{"raw_text":"reset"}}]}`)
			return
		}
		io.WriteString(w, `{"cursor":8,"records":[{"entityType":"daily_note","uid":"2026-03-01","revision":2,"payload":{"raw_text":"initial"}}]}`)
	})
	mux.HandleFunc("POST /api/shw/sync/push", func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			w.WriteHeader(503)
			return
		}
		var data pbclient.PushRequest
		if json.NewDecoder(r.Body).Decode(&data) != nil || len(data.Changes) != 1 || data.DeviceID == "" {
			t.Error("bad batch")
			w.WriteHeader(400)
			return
		}
		c := data.Changes[0]
		if c.UID != day || c.Op != pbclient.OpUpsert || c.EntityType != domain.EntityDailyNote || c.OpID == "" {
			t.Error("bad change")
		}
		if pushes.Add(1) == 1 {
			if c.BaseRevision != 2 {
				t.Error("initial base")
			}
			fmt.Fprintf(w, `{"conflicts":[{"opId":%q,"entityType":"daily_note","uid":"2026-03-01","serverRevision":3,"serverPayload":{"raw_text":"conflict"}}]}`, c.OpID)
			return
		}
		if c.BaseRevision != 3 {
			t.Error("rebase")
		}
		fmt.Fprintf(w, `{"accepted":[%q],"results":[{"opId":%q,"revision":4,"seq":10}],"cursor":10}`, c.OpID, c.OpID)
	})
	mux.HandleFunc("GET /api/shw/sync/pull", func(w http.ResponseWriter, r *http.Request) {
		if expired.Load() {
			w.WriteHeader(401)
			return
		}
		if reset.Load() {
			io.WriteString(w, `{"latestCursor":1,"nextCursor":10}`)
			return
		}
		if r.URL.Query().Get("cursor") != "8" {
			t.Error("skipped journal")
		}
		io.WriteString(w, `{"latestCursor":10,"nextCursor":10,"changes":[{"seq":9,"entityType":"daily_note","uid":"2026-03-02","revision":1,"payload":{"raw_text":"other"}},{"seq":10,"entityType":"daily_note","uid":"2026-03-01","revision":4,"payload":{"raw_text":"edited"}}]}`)
	})
	mux.HandleFunc("POST /api/collections/users/auth-refresh", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) })
	replacement := Keys{OpenAI: rand.Text(), Gemini: rand.Text()}
	var uploads atomic.Int32
	mux.HandleFunc("PUT /api/shw/keys", func(w http.ResponseWriter, r *http.Request) {
		var body pbclient.AIKeys
		if r.Header.Get("Authorization") != token || json.NewDecoder(r.Body).Decode(&body) != nil || body.OpenAI != replacement.OpenAI || body.Gemini != replacement.Gemini {
			t.Error("incorrect key update")
		}
		uploads.Add(1)
		io.WriteString(w, `{"ok":true}`)
	})
	mux.HandleFunc("GET /api/collections/shw_templates/records", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"items":[]}`) })
	mux.HandleFunc("POST /api/collections/{collection}/records", func(w http.ResponseWriter, r *http.Request) {
		f, _, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		defer f.Close()
		data, err := io.ReadAll(f)
		if err != nil || r.FormValue("sha256") != digest(data) || r.FormValue("owner") != "owner" || r.Header.Get("Authorization") != token {
			t.Error("bad upload")
		}
		switch r.PathValue("collection") {
		case pbclient.CollectionTemplates:
			if string(data) != "updated" || r.FormValue("kind") != PersonalTemplate {
				t.Error("wrong template")
			}
		case pbclient.CollectionDeviceSnapshots:
			if len(data) < 16 || string(data[:15]) != "SQLite format 3" || r.FormValue("device_id") == "" {
				t.Error("wrong snapshot")
			}
		default:
			t.Error("wrong collection")
		}
		uploads.Add(1)
		io.WriteString(w, `{"id":"uploaded"}`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	remote := NewPBRemote("0.2.0", pbclient.WithRetry(0, 0, 0))
	must(t, remote.Health(ctx, srv.URL))
	dir := t.TempDir()
	db, err := sqlite.Open(filepath.Join(dir, "work.db"))
	must(t, err)
	defer db.Close()
	secrets := vault{}
	engine := NewEngine(db, remote, secrets, dir)
	result, err := engine.LoginAndSync(ctx, srv.URL, "me@example.test", password)
	must(t, err)
	if !result.Restored || result.Restore.Cursor != 8 || string(secrets[TokenSecretKey]) != token || string(secrets[OpenAIKey]) != keys.OpenAI || string(secrets[GeminiKey]) != keys.Gemini || string(secrets[FlowKey]) != keys.Flow || engine.KeySources().Flow != "user" {
		t.Fatal("bootstrap incomplete")
	}
	v, err := db.Settings()
	must(t, err)
	for path, want := range map[string]string{v.PersonalTemplatePath: md, v.CompanyTemplatePath: sheet} {
		b, err := os.ReadFile(path)
		must(t, err)
		if string(b) != want {
			t.Fatal("template content")
		}
	}
	checkNote := func(date, want string) {
		t.Helper()
		n, err := db.DailyNote(date)
		must(t, err)
		if n.RawText != want {
			t.Fatal(n)
		}
	}
	checkNote(day, "initial")
	must(t, engine.PushKeys(ctx, &replacement.OpenAI, &replacement.Gemini))
	changed := filepath.Join(dir, "changed.md")
	must(t, os.WriteFile(changed, []byte("updated"), 0600))
	must(t, engine.UploadLocalTemplates(ctx, changed, v.CompanyTemplatePath))
	must(t, engine.UploadDBBackup(ctx, dir))
	if uploads.Load() != 3 {
		t.Fatal("missing uploads")
	}
	down.Store(true)
	must(t, db.SaveDailyNote(domain.DailyNote{Date: day, RawText: "edited"}))
	if _, err = engine.SyncNow(ctx); pbclient.StatusCode(err) != 503 || engine.Status().PendingCount != 1 || engine.Status().LastError == ErrOffline.Error() {
		t.Fatal(err)
	}
	down.Store(false)
	summary, err := engine.SyncNow(ctx)
	must(t, err)
	if summary.Pushed != 1 || summary.Conflicts != 1 || summary.Pulled != 2 || engine.Status().PendingCount != 0 {
		t.Fatal(summary)
	}
	checkNote(day, "edited")
	checkNote("2026-03-02", "other")
	reset.Store(true)
	summary, err = engine.SyncNow(ctx)
	must(t, err)
	if summary.Cursor != 1 {
		t.Fatal(summary)
	}
	checkNote(day, "reset")
	expired.Store(true)
	s, err := engine.session()
	must(t, err)
	if _, err = remote.Pull(ctx, s, 1, 20); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
	if _, err = engine.SyncNow(ctx); !errors.Is(err, ErrAuthNeeded) || len(secrets[TokenSecretKey]) != 0 {
		t.Fatal("expired session retained")
	}
}

func TestPBRealtimePull(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	token := rand.Text()
	var connections atomic.Int32
	pulls := make(chan struct{}, 10)
	signal := make(chan struct{})
	var ready atomic.Bool
	received := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/shw/sync/pull":
			io.WriteString(w, `{"nextCursor":0,"latestCursor":0}`)
			pulls <- struct{}{}
		case "GET /api/shw/signals":
			if ready.Load() {
				io.WriteString(w, `{"items":[{"id":"alert","title":"신호","signalType":"watcher_match"}]}`)
			} else {
				io.WriteString(w, `{"items":[]}`)
			}
		case "POST /api/shw/signals/ack":
			io.WriteString(w, "{}")
		case "GET /api/realtime":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "event: PB_CONNECT\ndata: {\"clientId\":\"client\"}\n\n")
			w.(http.Flusher).Flush()
			if connections.Add(1) == 1 {
				return
			}
			select {
			case <-signal:
			case <-r.Context().Done():
				return
			}
			fmt.Fprint(w, "event: shw_flow_calendar/*\ndata: {}\n\nevent: shw_flow_chats/*\ndata: {}\n\n")
			fmt.Fprint(w, "event: shw_signals/*\ndata: {}\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		case "POST /api/realtime":
			var v struct{ Subscriptions []string }
			if json.NewDecoder(r.Body).Decode(&v) != nil || !slices.Equal(v.Subscriptions, []string{"shw_sync_changes/*", "shw_signals/*", "shw_flow_calendar/*", "shw_flow_chats/*"}) || r.Header.Get("Authorization") != token {
				t.Error("bad subscription")
			}
			w.WriteHeader(204)
		default:
			t.Error("unexpected request")
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	db, err := sqlite.Open(":memory:")
	must(t, err)
	defer db.Close()
	must(t, db.BindAccount(srv.URL, "me@example.test", "owner"))
	must(t, db.RecordSyncResult(""))
	secrets := vault{TokenSecretKey: []byte(token)}
	e := NewEngine(db, NewPBRemote("test", pbclient.WithRealtimeBackoff(50*time.Millisecond, 100*time.Millisecond)), secrets, t.TempDir())
	updated := make(chan struct{}, 2)
	e.OnFlowUpdated = func() { updated <- struct{}{} }
	e.OnSignals = func() { received <- struct{}{} }
	e.Start(ctx)
	defer e.Stop()
	waitPull := func() {
		t.Helper()
		select {
		case <-pulls:
		case <-ctx.Done():
			t.Fatal("missed pull")
		}
	}
	waitPull()
	waitPull()
	if connections.Load() < 2 {
		t.Fatal("not reconnected")
	}
	ready.Store(true)
	close(signal)
	for range 2 {
		select {
		case <-updated:
		case <-ctx.Done():
			t.Fatal("missed Flow update")
		}
	}
	select {
	case <-received:
	case <-ctx.Done():
		t.Fatal("missed realtime signal")
	}
	must(t, e.Logout())
	if e.LoggedIn() {
		t.Fatal("logout")
	}
}

func TestPBPhase3Engine(t *testing.T) {
	ctx := t.Context()
	token, project := rand.Text(), rand.Text()
	var uploads, logs atomic.Int32
	var echoedID atomic.Value
	echoedID.Store("")
	data := []byte("original")
	var ack, published atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != token {
			t.Error("session")
			w.WriteHeader(401)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /api/shw/s3/upload":
			file, _, err := r.FormFile("file")
			if err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			defer file.Close()
			b, _ := io.ReadAll(file)
			if digest(b) != r.FormValue("sha256") || r.FormValue("bucket") != "shw-archive" {
				t.Error("upload metadata")
			}
			switch r.FormValue("category") {
			case "journal":
				if string(b) != "journal" {
					t.Error("journal")
				}
			case "report":
				if string(b) != "report" {
					t.Error("report")
				}
			case "managed_file":
				if string(b) != "edited" {
					t.Error("managed")
				}
			default:
				t.Error("category")
			}
			uploads.Add(1)
			json.NewEncoder(w).Encode(pbclient.S3Object{Key: r.FormValue("key"), Bucket: r.FormValue("bucket"), SHA256: digest(b)})
		case "GET /api/shw/s3/list":
			fmt.Fprintf(w, `{"items":[{"bucket":"shw-archive","key":"files/test.xlsx","sha256":%q}]}`, digest(data))
		case "GET /api/shw/s3/download":
			w.Write(data)
		case "GET /api/shw/signals":
			fmt.Fprintf(w, `{"items":[{"id":"signal1","title":"공지","signalType":"watcher_match","dedupeKey":"unique","payload":{"excerpt":"내용","targetProjectRef":%q,"s3Keys":[{"key":"files/test.xlsx"}]}}]}`, project)
		case "POST /api/shw/signals/ack":
			var in map[string]string
			json.NewDecoder(r.Body).Decode(&in)
			ack.Store(in["id"] == "signal1" && in["status"] == "done")
			io.WriteString(w, "{}")
		case "POST /api/shw/watchers/run":
			io.WriteString(w, "{}")
		case "POST /api/shw/logs":
			var entry struct{ Detail struct{ ClientLogID string } }
			if json.NewDecoder(r.Body).Decode(&entry) != nil || entry.Detail.ClientLogID == "" {
				t.Error("missing log correlation")
			}
			echoedID.Store(entry.Detail.ClientLogID)
			logs.Add(1)
			io.WriteString(w, "{}")
		case "GET /api/shw/logs":
			fmt.Fprintf(w, `{"items":[{"id":"entry","category":"signal","action":"done","status":"ok","createdAt":"2026-01-01T00:00:00Z"},{"id":"echo","category":"s3","action":"archive","status":"ok","detail":{"clientLogId":%q}}]}`, echoedID.Load())
		case "GET /api/shw/flow/status":
			io.WriteString(w, `{"configured":true}`)
		case "GET /api/shw/flow/items":
			if r.URL.Query().Get("project") != project {
				t.Error("filter")
			}
			io.WriteString(w, `{"items":[{"kind":"calendar","id":"event","endsAt":"2026-01-01T00:00:00Z"}]}`)
		case "POST /api/shw/flow/publish":
			var in pbclient.FlowPublishRequest
			json.NewDecoder(r.Body).Decode(&in)
			published.Store(in.ProjectRef == project && in.Body == "본문" && len(in.AttachmentKeys) == 1)
			io.WriteString(w, `{"ok":true,"externalId":"post"}`)
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	db, err := sqlite.Open(filepath.Join(dir, "work.db"))
	must(t, err)
	defer db.Close()
	must(t, db.BindAccount(srv.URL, "me@example.test", "owner"))
	e := NewEngine(db, NewPBRemote("test"), vault{TokenSecretKey: []byte(token)}, dir)
	md, xl := filepath.Join(dir, "journal.md"), filepath.Join(dir, "report.xlsx")
	must(t, os.WriteFile(md, []byte("journal"), 0600))
	must(t, os.WriteFile(xl, []byte("report"), 0600))
	res, err := e.ArchiveDailyExports(ctx, day, md, xl)
	must(t, err)
	if res.Uploaded != 2 || logs.Load() != 1 {
		t.Fatal(res)
	}
	id, err := db.SaveManagedFile(domain.ManagedFile{Name: "문서", LogicalKey: rand.Text(), S3Key: "files/test.xlsx"})
	must(t, err)
	must(t, e.SyncManagedFileDown(ctx, id))
	f, err := db.GetManagedFile(id)
	must(t, err)
	b, err := os.ReadFile(f.LocalPath)
	must(t, err)
	if string(b) != string(data) {
		t.Fatal("download")
	}
	must(t, os.WriteFile(f.LocalPath, []byte("edited"), 0600))
	must(t, e.SyncManagedFileUp(ctx, id))
	must(t, e.RunWatchers(ctx))
	n, err := e.PullSignals(ctx)
	must(t, err)
	items, err := db.Scheduled()
	must(t, err)
	if n != 1 || len(items) != 1 || items[0].Kind != domain.KindSignal {
		t.Fatal(items)
	}
	must(t, e.AckSignal(ctx, items[0].SignalID, "done"))
	sig, err := db.GetSignal("signal1")
	must(t, err)
	if sig.Status != "done" || sig.TargetProject != project || !ack.Load() {
		t.Fatal(sig)
	}
	must(t, e.PullLogs(ctx))
	must(t, e.PullLogs(ctx))
	entries, err := db.ListActivityLogs(10)
	must(t, err)
	if len(entries) != 2 || uploads.Load() != 3 {
		t.Fatal(entries)
	}
	status, err := e.FlowStatus(ctx)
	must(t, err)
	events, err := e.FlowItems(ctx, project)
	must(t, err)
	if !status.Configured || len(events) != 1 || events[0].EndsAt.IsZero() {
		t.Fatal(events)
	}
	receipt, err := e.FlowPublish(ctx, flow.PublishRequest{ProjectRef: project, Title: "공지", Body: "본문", AttachmentNames: sig.AttachmentKeys, IdempotencyKey: rand.Text()})
	must(t, err)
	if !published.Load() || receipt.ID != "post" {
		t.Fatal(receipt)
	}
}

func TestPBIntegrationErrors(t *testing.T) {
	for _, test := range []struct {
		status int
		want   error
	}{{401, ErrUnauthorized}, {409, ErrConflict}, {412, ErrFlowNotConfigured}, {503, ErrFlowNotConfigured}} {
		raw := &pbclient.APIError{Status: test.status}
		if !errors.Is(flowError(raw), test.want) {
			t.Errorf("status %d did not map to %v", test.status, test.want)
		}
		if errors.Is(pbError(raw), ErrFlowNotConfigured) {
			t.Fatal("non-Flow request misclassified")
		}
		if test.status == 409 && pbclient.StatusCode(pbError(raw)) != 409 {
			t.Fatal("lost endpoint details")
		}
	}
}

func TestPBFlowV2(t *testing.T) {
	key, token := rand.Text(), rand.Text()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != token {
			t.Error("missing session")
		}
		var body map[string]any
		if r.Method != "GET" {
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
		}
		switch r.Method + " " + r.URL.Path {
		case "PUT /api/shw/keys":
			if len(body) != 1 || body["flow"] != key {
				t.Error("expected only Flow key")
			}
			io.WriteString(w, `{"ok":true}`)
		case "POST /api/shw/flow/sync":
			io.WriteString(w, `{"ok":true}`)
		case "GET /api/shw/flow/projects":
			io.WriteString(w, `{"items":[{"projectId":"p","title":"업무"}]}`)
		case "GET /api/shw/flow/calendars":
			io.WriteString(w, `{"items":[{"calendarSrno":"c","calendarName":"일정"}]}`)
		case "GET /api/shw/flow/calendar":
			if r.URL.Query().Get("start") == "" || r.URL.Query().Get("refresh") != "" {
				t.Error("bad cached range")
			}
			io.WriteString(w, `{"items":[{"ekey":"e","calendarSrno":"c","start":"2026-05-01T00:00:00Z","eventName":"회의","attendees":[{"name":"참석자"}]}]}`)
		case "POST /api/shw/flow/calendar/events":
			if body["eventName"] != "회의" || body["calendarSrno"] != "c" || body["start"] != "2026-05-01T00:00:00Z" || body["idempotencyKey"] != "cal-key-1" {
				t.Error("bad event")
			}
			io.WriteString(w, `{"ok":true,"eventSrno":"e"}`)
		case "GET /api/shw/flow/chats":
			io.WriteString(w, `{"items":[{"roomId":"r","unreadCount":3}]}`)
		case "GET /api/shw/flow/chats/r/messages":
			if r.URL.Query().Get("limit") != "37" {
				t.Error("limit")
			}
			io.WriteString(w, `{"items":[{"roomId":"r","contents":"안녕","attachments":[{"name":"자료"}]}]}`)
		case "POST /api/shw/flow/chats/r/messages":
			if body["contents"] != "안녕" {
				t.Error("body")
			}
			io.WriteString(w, `{"ok":true,"messageId":"m"}`)
		default:
			t.Error("unexpected request")
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	p := NewPBRemote("test")
	s := Session{ServerURL: srv.URL, UserID: "owner", Token: token}
	ctx := t.Context()
	must(t, p.SaveKeys(ctx, s, KeysUpdate{Flow: &key}))
	must(t, p.FlowSyncNow(ctx, s))
	projects, err := p.FlowProjects(ctx, s)
	must(t, err)
	calendars, err := p.FlowCalendars(ctx, s)
	must(t, err)
	if projects[0].ProjectID != "p" || calendars[0].CalendarName != "일정" {
		t.Fatal("metadata")
	}
	start := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	events, err := p.FlowCalendarEvents(ctx, s, start, start.AddDate(0, 1, 0))
	must(t, err)
	if events[0].Attendees[0] != "참석자" || !events[0].StartAt.Equal(start) {
		t.Fatal("event")
	}
	created, err := p.FlowCreateCalendarEvent(ctx, s, flow.CreateEventRequest{CalendarSrno: "c", Title: "회의", StartAt: start, IdempotencyKey: "cal-key-1"})
	must(t, err)
	rooms, err := p.FlowChatRooms(ctx, s)
	must(t, err)
	msgs, err := p.FlowChatMessages(ctx, s, rooms[0].RoomID, 37)
	must(t, err)
	sent, err := p.FlowSendChatMessage(ctx, s, "r", msgs[0].Contents)
	must(t, err)
	if created.EventSrno != "e" || rooms[0].UnreadCount != 3 || msgs[0].Attachments[0].FileName != "자료" || sent.MessageID != "m" {
		t.Fatal("Flow response")
	}
	if !errors.Is(flowError(&pbclient.APIError{Status: 429}), flow.ErrRateLimited) {
		t.Fatal("rate limit")
	}
}
