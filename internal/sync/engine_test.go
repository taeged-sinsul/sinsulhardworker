package sync

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/store/sqlite"
)

type vault map[string][]byte

func (v vault) Save(k string, b []byte) error { v[k] = bytes.Clone(b); return nil }
func (v vault) Load(k string) ([]byte, error) {
	if b, ok := v[k]; ok {
		return bytes.Clone(b), nil
	}
	return nil, sql.ErrNoRows
}
func (v vault) Delete(k string) error { delete(v, k); return nil }

var offline = &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("network unreachable")}

type mock struct {
	boot                                                              Bootstrap
	lastKeys                                                          KeysUpdate
	lastName                                                          string
	files                                                             map[string][]byte
	changes                                                           []sqlite.SyncRecord
	tokens                                                            map[string]bool
	down, expired, deny                                               bool
	snapshots, refreshes, uploads, downloads, pushes, pulls, maxBatch int
	dbVerified                                                        bool
}

func server() *mock {
	return &mock{tokens: make(map[string]bool), files: map[string][]byte{}, boot: Bootstrap{Keys: Keys{OpenAI: rand.Text(), Gemini: rand.Text()}}}
}

func (m *mock) issue() Auth {
	token := rand.Text()
	m.tokens[token] = true
	return Auth{"account", token}
}

func (m *mock) check(s Session) error {
	if m.down {
		return offline
	}
	if m.expired || !m.tokens[s.Token] {
		return ErrUnauthorized
	}
	return nil
}

func (m *mock) AuthWithPassword(ctx context.Context, url, email, password string) (Auth, error) {
	if m.down {
		return Auth{}, offline
	}
	if password == "" || url != "https://example.test" {
		return Auth{}, ErrUnauthorized
	}
	return m.issue(), nil
}

func (m *mock) AuthRefresh(ctx context.Context, s Session) (Auth, error) {
	m.refreshes++
	if m.deny {
		return Auth{}, ErrUnauthorized
	}
	m.expired = false
	return m.issue(), nil
}

func (m *mock) Bootstrap(ctx context.Context, s Session) (Bootstrap, error) {
	return m.boot, m.check(s)
}
func (m *mock) SaveKeys(ctx context.Context, s Session, k KeysUpdate) error {
	m.lastKeys = k
	if err := m.check(s); err != nil {
		return err
	}
	if k.OpenAI != nil {
		m.boot.Keys.OpenAI = *k.OpenAI
	}
	if k.Gemini != nil {
		m.boot.Keys.Gemini = *k.Gemini
	}
	if k.Flow != nil {
		m.boot.Keys.Flow = *k.Flow
	}
	return nil
}
func (m *mock) Push(ctx context.Context, s Session, ops []sqlite.OutboxOp) (PushResult, error) {
	if err := m.check(s); err != nil {
		return PushResult{}, err
	}
	m.pushes++
	m.maxBatch = max(m.maxBatch, len(ops))
	result := PushResult{Conflicts: map[string]sqlite.SyncRecord{}}
	for _, op := range ops {
		var current sqlite.SyncRecord
		for _, r := range m.changes {
			if op.EntityUID == r.EntityUID && op.EntityType == r.EntityType {
				current = r
			}
		}
		if current.Revision != op.BaseRevision {
			result.Conflicts[op.OpID] = current
			continue
		}
		m.changes = append(m.changes, sqlite.SyncRecord{EntityType: op.EntityType, EntityUID: op.EntityUID, PayloadJSON: op.PayloadJSON, Revision: op.BaseRevision + 1, DeletedAt: op.DeletedAt})
		result.Accepted = append(result.Accepted, op.OpID)
	}
	return result, nil
}

func (m *mock) Pull(ctx context.Context, s Session, cursor int64, limit int) (Page, error) {
	if err := m.check(s); err != nil {
		return Page{}, err
	}
	m.pulls++
	end := min(len(m.changes), int(cursor)+min(limit, 23))
	return Page{m.changes[cursor:end], int64(end), end < len(m.changes)}, nil
}

func (m *mock) FullSnapshot(ctx context.Context, s Session) (Page, error) {
	if err := m.check(s); err != nil {
		return Page{}, err
	}
	m.snapshots++
	p := Page{Cursor: int64(len(m.changes))}
	seen := map[[2]string]bool{}
	for i := len(m.changes) - 1; i >= 0; i-- {
		r := m.changes[i]
		k := [2]string{r.EntityType, r.EntityUID}
		if !seen[k] && r.DeletedAt == "" {
			p.Records = append(p.Records, r)
		}
		seen[k] = true
	}
	return p, nil
}
func (m *mock) UploadTemplate(ctx context.Context, s Session, t Template, b []byte) error {
	if err := m.check(s); err != nil {
		return err
	}
	if t.SHA256 != digest(b) {
		return errors.New("invalid hash")
	}
	m.uploads++
	m.lastName = t.Name
	m.addTemplate(t.Kind, b)
	return nil
}
func (m *mock) addTemplate(kind string, data []byte) {
	m.files[kind] = data
	m.boot.Templates = append(m.boot.Templates, Template{Kind: kind, Name: "../untrusted", SHA256: digest(data), UpdatedAt: time.Date(2099, 1, 1, 0, 0, len(m.boot.Templates), 0, time.UTC)})
}
func (m *mock) DownloadProtectedFile(ctx context.Context, s Session, t Template) ([]byte, error) {
	m.downloads++
	return m.files[t.Kind], m.check(s)
}
func (m *mock) UploadDBSnapshot(ctx context.Context, s Session, path, hash string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if digest(b) != hash {
		return errors.New("bad snapshot digest")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	defer db.Close()
	var secrets, notes int
	if err = db.QueryRow("SELECT (SELECT count(*) FROM secrets),(SELECT count(*) FROM daily_notes)").Scan(&secrets, &notes); err != nil {
		return err
	}
	m.dbVerified = secrets == 0 && notes == 1
	return m.check(s)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func device(t *testing.T, m *mock) (*Engine, *sqlite.Store, vault) {
	t.Helper()
	db, err := sqlite.Open(":memory:")
	must(t, err)
	v := vault{}
	e := NewEngine(db, m, v, t.TempDir())
	t.Cleanup(func() { e.Stop(); db.Close() })
	return e, db, v
}
func login(t *testing.T, e *Engine) LoginResult {
	t.Helper()
	result, err := e.LoginAndSync(t.Context(), "example.test/_/", "me@example.test", rand.Text())
	must(t, err)
	return result
}

const day = "2026-03-01"

func TestRefreshBeforeExpiryPersistsToken(t *testing.T) {
	m := server()
	e, _, v := device(t, m)
	login(t, e)
	for _, ttl := range []time.Duration{48 * time.Hour, 23 * time.Hour} {
		claims := fmt.Sprintf(`{"exp":%d}`, time.Now().Add(ttl).Unix())
		token := "header." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".sig"
		m.tokens[token] = true // still accepted, so a 401 cannot trigger refresh
		v[TokenSecretKey] = []byte(token)
		_, err := e.SyncNow(t.Context())
		must(t, err)
		saved := string(v[TokenSecretKey])
		if ttl > 24*time.Hour {
			if m.refreshes != 0 || saved != token {
				t.Fatal("refreshed too early")
			}
		} else if m.refreshes != 1 || saved == token || !m.tokens[saved] {
			t.Fatal("valid near-expiry token was not rotated and persisted")
		}
	}
}

func TestFreshPCServerSettingsWin(t *testing.T) {
	m := server()
	a, first, _ := device(t, m)
	login(t, a)
	must(t, first.UpdateSettings(func(v *domain.AppSettings) {
		v.AuthorName, v.HireDate = "owner", "2021-02-03"
	}))
	_, err := a.SyncNow(t.Context())
	must(t, err)
	b, second, _ := device(t, m)
	must(t, second.UpdateSettings(func(v *domain.AppSettings) {
		v.DayCountMode, v.OutputRootDir = "business", "local"
		v.AuthorName = "before login"
	}))
	if b.Status().PendingCount == 0 {
		t.Fatal("expected pre-login change")
	}
	if !login(t, b).Restored {
		t.Fatal("expected initial snapshot")
	}
	_, err = b.SyncNow(t.Context())
	must(t, err)
	v, err := second.Settings()
	must(t, err)
	if v.AuthorName != "owner" || v.HireDate != "2021-02-03" || v.OutputRootDir != "local" || b.Status().PendingCount != 0 || len(m.changes) != 1 {
		t.Fatal("pre-login settings won or were pushed")
	}
	must(t, second.UpdateSettings(func(v *domain.AppSettings) { v.AuthorName = "later edit" }))
	login(t, b)
	if b.Status().PendingCount != 1 {
		t.Fatal("re-login lost an intentional edit")
	}
}

func TestPartialKeysPreserveOtherDeviceAndFallback(t *testing.T) {
	m := server()
	e, _, v := device(t, m)
	login(t, e)
	fallback := string(v[GeminiKey])
	otherPC := rand.Text()
	m.boot.Keys.Gemini = otherPC
	key := rand.Text()
	must(t, e.PushKeys(t.Context(), &key, nil))
	if m.lastKeys.Gemini != nil || m.boot.Keys.Gemini != otherPC || m.boot.Keys.OpenAI != key || otherPC == fallback {
		t.Fatal("OpenAI-only save included or replaced Gemini")
	}
	must(t, e.PushKeys(t.Context(), new(string), nil))
	if m.boot.Keys.OpenAI != "" || m.boot.Keys.Gemini != otherPC {
		t.Fatal("partial clear failed")
	}
}

func TestOversizedEntryDoesNotBlockSync(t *testing.T) {
	m := server()
	e, db, _ := device(t, m)
	login(t, e)
	must(t, db.SaveDailyNote(domain.DailyNote{Date: day, RawText: strings.Repeat("가", 700000)}))
	must(t, db.SaveDailyNote(domain.DailyNote{Date: "2026-03-02", RawText: "valid"}))
	r, err := e.SyncNow(t.Context())
	if !errors.Is(err, ErrPayloadTooLarge) || e.Status().LastError != ErrPayloadTooLarge.Error() || r.Pushed != 1 || r.Pulled != 1 || len(m.changes) != 1 || m.changes[0].EntityUID == day || e.Status().PendingCount != 1 {
		t.Fatal(r, err, e.Status())
	}
	must(t, db.SaveDailyNote(domain.DailyNote{Date: day, RawText: "shortened"}))
	r, err = e.SyncNow(t.Context())
	must(t, err)
	if r.Pushed != 1 || r.Conflicts != 0 || e.Status().PendingCount != 0 || len(m.changes) != 2 || m.changes[1].Revision != 1 {
		t.Fatal(r, e.Status())
	}
}

func TestLoginRejectsInsecureServer(t *testing.T) {
	e, _, v := device(t, server())
	_, err := e.LoginAndSync(t.Context(), "http://example.test", "me", "password")
	if !errors.Is(err, domain.ErrPocketBaseHTTPS) || len(v) != 0 {
		t.Fatal(err)
	}
}

func TestLoginHydratesFreshDevice(t *testing.T) {
	m := server()
	m.changes = []sqlite.SyncRecord{{EntityType: domain.EntityDailyNote, EntityUID: day, Revision: 3, PayloadJSON: []byte(`{"raw_text":"restored"}`)}}
	m.addTemplate(PersonalTemplate, []byte("personal"))
	m.addTemplate(CompanyTemplate, []byte("company"))
	e, db, v := device(t, m)
	result := login(t, e)
	if !result.Restored || result.Restore.Records != 1 || result.Restore.Keys != 2 || result.Restore.Templates != 2 || m.pushes != 0 {
		t.Fatal(result)
	}
	settings, err := db.Settings()
	must(t, err)
	if settings.PocketBaseURL != "https://example.test" || settings.PocketBaseEmail != "me@example.test" || settings.LastSyncAt == "" {
		t.Fatal(settings)
	}
	for kind, path := range map[string]string{PersonalTemplate: settings.PersonalTemplatePath, CompanyTemplate: settings.CompanyTemplatePath} {
		data, err := os.ReadFile(path)
		must(t, err)
		if filepath.Dir(path) != filepath.Join(e.dataDir, "templates") || !bytes.Equal(data, m.files[kind]) {
			t.Fatal(path)
		}
	}
	if string(v[OpenAIKey]) != m.boot.Keys.OpenAI || string(v[GeminiKey]) != m.boot.Keys.Gemini || len(v[TokenSecretKey]) == 0 {
		t.Fatal("missing credentials")
	}
	n, err := db.DailyNote(day)
	must(t, err)
	if n.RawText != "restored" {
		t.Fatal(n)
	}
	login(t, e)
	if m.downloads != 2 || m.snapshots != 1 {
		t.Fatal("duplicate bootstrap transfer")
	}
	m.addTemplate(PersonalTemplate, []byte("new"))
	login(t, e)
	if m.downloads != 3 {
		t.Fatal("newer template skipped")
	}
}

func TestOfflineEditsConverge(t *testing.T) {
	m := server()
	a, da, _ := device(t, m)
	b, db, _ := device(t, m)
	login(t, a)
	login(t, b)
	m.down = true
	must(t, da.SaveDailyNote(domain.DailyNote{Date: day, RawText: "first"}))
	if _, err := a.SyncNow(t.Context()); !errors.Is(err, offline) {
		t.Fatal(err)
	}
	if a.Status().LastError != ErrOffline.Error() {
		t.Fatal(a.Status())
	}
	must(t, da.SaveDailyNote(domain.DailyNote{Date: day, RawText: "second"}))
	for range 201 {
		_, err := da.SaveLongTermTask(domain.LongTermTask{Title: "offline"})
		must(t, err)
	}
	if n, err := da.PendingOutboxCount(); err != nil || n != 203 {
		t.Fatal(n, err)
	}
	m.down = false
	summary, err := a.SyncNow(t.Context())
	must(t, err)
	if summary.Pushed != 203 || m.maxBatch > 200 || m.pushes < 2 || m.pulls < 2 {
		t.Fatal(summary)
	}
	_, err = b.SyncNow(t.Context())
	must(t, err)
	tasks, err := db.LongTermTasks()
	must(t, err)
	n, err := db.DailyNote(day)
	must(t, err)
	if len(tasks) != 201 || n.RawText != "second" {
		t.Fatal(len(tasks), n)
	}
	must(t, db.SaveDailyNote(domain.DailyNote{Date: day, RawText: "from b"}))
	must(t, da.SaveDailyNote(domain.DailyNote{Date: day, RawText: "from a"}))
	_, err = a.SyncNow(t.Context())
	must(t, err)
	summary, err = b.SyncNow(t.Context())
	must(t, err)
	if summary.Conflicts != 1 {
		t.Fatal(summary)
	}
	_, err = a.SyncNow(t.Context())
	must(t, err)
	for _, store := range []*sqlite.Store{da, db} {
		note, err := store.DailyNote(day)
		must(t, err)
		if note.RawText != "from b" {
			t.Fatal(note)
		}
		if n, err := store.PendingOutboxCount(); err != nil || n != 0 {
			t.Fatal(n, err)
		}
	}
	must(t, db.DeleteDailyNote(day))
	_, err = b.SyncNow(t.Context())
	must(t, err)
	_, err = a.SyncNow(t.Context())
	must(t, err)
	if _, err = da.DailyNote(day); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
}

func TestAuthAndNetworkResilience(t *testing.T) {
	m := server()
	e, db, v := device(t, m)
	if _, err := e.SyncNow(t.Context()); !errors.Is(err, ErrAuthNeeded) {
		t.Fatal(err)
	}
	login(t, e)
	old := string(v[TokenSecretKey])
	m.expired = true
	_, err := e.SyncNow(t.Context())
	must(t, err)
	if m.refreshes != 1 || string(v[TokenSecretKey]) == old {
		t.Fatal("session not refreshed")
	}
	v[TokenSecretKey] = []byte(rand.Text() + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"exp":1}`)) + "." + rand.Text())
	_, err = e.SyncNow(t.Context())
	must(t, err)
	if m.refreshes != 2 {
		t.Fatal("expired session was not refreshed")
	}
	m.expired, m.deny = true, true
	if _, err = e.SyncNow(t.Context()); !errors.Is(err, ErrAuthNeeded) {
		t.Fatal(err)
	}
	must(t, db.SaveDailyNote(domain.DailyNote{Date: day, RawText: "offline"}))
	if e.Status().LoggedIn || e.Status().PendingCount != 1 {
		t.Fatal(e.Status())
	}
	must(t, db.UpdateSettings(func(v *domain.AppSettings) { v.PocketBaseURL = "different.test" }))
	if _, err = e.SyncNow(t.Context()); !errors.Is(err, ErrAuthNeeded) || m.refreshes != 3 {
		t.Fatal("session used on another server")
	}
}

func TestUploadsAndRestore(t *testing.T) {
	m := server()
	e, db, v := device(t, m)
	login(t, e)
	dir := t.TempDir()
	md, xlsx := filepath.Join(dir, "template.md"), filepath.Join(dir, "template.xlsx")
	must(t, os.WriteFile(md, []byte("personal"), 0600))
	must(t, os.WriteFile(xlsx, []byte("sheet"), 0600))
	for range 2 {
		must(t, e.UploadLocalTemplates(t.Context(), md, xlsx))
	}
	if m.uploads != 2 {
		t.Fatal("duplicate uploads")
	}
	k := Keys{OpenAI: rand.Text(), Gemini: rand.Text()}
	must(t, e.PushKeys(t.Context(), &k.OpenAI, &k.Gemini))
	must(t, db.SaveDailyNote(domain.DailyNote{Date: day, RawText: "saved"}))
	_, err := e.SyncNow(t.Context())
	must(t, err)
	must(t, db.SaveSecret("example", []byte{1}))
	must(t, e.UploadDBBackup(t.Context(), dir))
	if !m.dbVerified {
		t.Fatal("snapshot contains credentials or missing data")
	}
	must(t, db.SaveDailyNote(domain.DailyNote{Date: day, RawText: "unsynced"}))
	summary, err := e.RestoreAll(t.Context())
	must(t, err)
	n, err := db.DailyNote(day)
	must(t, err)
	if summary.Records != 1 || summary.Templates != 2 || n.RawText != "saved" || string(v[OpenAIKey]) != k.OpenAI || e.Status().PendingCount != 0 {
		t.Fatal(summary, n)
	}
	m.files[CompanyTemplate] = []byte("corrupt")
	if _, err = e.RestoreAll(t.Context()); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatal(err)
	}
}

func TestBackgroundStatus(t *testing.T) {
	m := server()
	e, db, _ := device(t, m)
	login(t, e)
	must(t, db.SaveDailyNote(domain.DailyNote{Date: day, RawText: "pending"}))
	done := make(chan domain.SyncStatus, 1)
	e.OnStatus = func(status domain.SyncStatus) {
		if !status.Syncing {
			e.Stop()
			done <- status
		}
	}
	e.Start(t.Context())
	for range 10 {
		e.Trigger()
	}
	select {
	case status := <-done:
		if !status.Connected || !status.LoggedIn || status.PendingCount != 0 || m.pushes != 1 {
			t.Fatal(status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no background status")
	}
}

func TestMaterializationCannotUndoCompletion(t *testing.T) {
	m := server()
	a, da, _ := device(t, m)
	b, db, _ := device(t, m)
	rule := domain.RoutineRule{Name: "review", RecurrenceKind: "daily", TimeHHMM: "09:00", Enabled: true}
	id, err := da.SaveRoutineRule(rule)
	must(t, err)
	rule.ID = id
	login(t, a)
	login(t, b)
	rules, err := db.RoutineRules()
	must(t, err)
	at := time.Date(2026, 3, 1, 9, 0, 0, 0, time.Local)
	item := domain.WorkItem{Title: rule.Name, Kind: domain.Routine, WorkflowID: id, ReceivedAt: at, DueAt: at}
	must(t, da.Materialize(item))
	items, err := da.Scheduled()
	must(t, err)
	must(t, da.Complete(items[0].ID, at, "done"))
	_, err = a.SyncNow(t.Context())
	must(t, err)
	item.WorkflowID = rules[0].ID
	must(t, db.Materialize(item))
	_, err = b.SyncNow(t.Context())
	must(t, err)
	items, err = db.Today(at)
	must(t, err)
	if len(items) != 1 || !items[0].Completed {
		t.Fatal(items)
	}
}

func TestFlowKeyHydrationAndSources(t *testing.T) {
	m := server()
	m.boot.Keys.Flow = rand.Text()
	m.boot.Keys.FlowSource = "user"
	m.boot.Keys.GeminiSource = "env"
	e, _, v := device(t, m)
	result := login(t, e)
	if !result.Restored || result.Restore.Keys != 3 || string(v[FlowKey]) != m.boot.Keys.Flow || string(v[OpenAIKey]) != m.boot.Keys.OpenAI || string(v[GeminiKey]) != m.boot.Keys.Gemini {
		t.Fatal("fresh login did not restore three keys")
	}
	if got := e.KeySources(); got != (KeySources{OpenAI: "user", Gemini: "env", Flow: "user"}) {
		t.Fatal(got)
	}
	local := rand.Text()
	v[FlowKey] = []byte(local)
	for _, tc := range []struct{ source, key string }{{"", ""}, {"env", ""}, {"env", rand.Text()}} {
		m.boot.Keys.FlowSource, m.boot.Keys.Flow = tc.source, tc.key
		restore, err := e.RestoreAll(t.Context())
		must(t, err)
		if restore.Keys != 2 || string(v[FlowKey]) != local || e.KeySources().Flow != tc.source {
			t.Fatal("missing or environment key replaced local Flow credential")
		}
	}
	m.boot.Keys.FlowSource, m.boot.Keys.Flow = "", rand.Text()
	login(t, e)
	if string(v[FlowKey]) != m.boot.Keys.Flow || e.KeySources().Flow != "user" {
		t.Fatal("source-less user credential not restored")
	}
	must(t, e.Logout())
	if e.KeySources() != (KeySources{}) {
		t.Fatal("key sources survived logout")
	}
}

func TestThreeProviderPartialKeyUpdates(t *testing.T) {
	m := server()
	m.boot.Keys.Flow = rand.Text()
	e, _, _ := device(t, m)
	login(t, e)
	ctx := t.Context()
	want := m.boot.Keys
	openAI, gemini, flowKey := rand.Text(), rand.Text(), rand.Text()
	for _, update := range []KeysUpdate{
		{Flow: &flowKey}, {OpenAI: &openAI}, {Gemini: &gemini}, {Flow: new(string)}, {OpenAI: new(string), Gemini: new(string)},
		{OpenAI: &openAI, Gemini: &gemini, Flow: &flowKey},
	} {
		if update.Flow != nil {
			want.Flow = *update.Flow
		}
		if update.OpenAI != nil {
			want.OpenAI = *update.OpenAI
		}
		if update.Gemini != nil {
			want.Gemini = *update.Gemini
		}
		m.expired = true
		must(t, e.PushKeysUpdate(ctx, update))
		if m.lastKeys != update || m.boot.Keys != want {
			t.Fatal("partial key update changed untouched providers")
		}
		src := e.KeySources()
		if (src.Flow == "user") != (want.Flow != "") || (src.OpenAI == "user") != (want.OpenAI != "") || (src.Gemini == "user") != (want.Gemini != "") {
			t.Fatal(src)
		}
	}
	m.down = true
	must(t, e.PushKeysUpdate(ctx, KeysUpdate{}))
	if err := e.PushKeysUpdate(ctx, KeysUpdate{Flow: new(string)}); !errors.Is(err, offline) || e.KeySources().Flow != "user" {
		t.Fatal("failed update changed key source")
	}
}
