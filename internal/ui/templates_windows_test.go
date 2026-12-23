package ui

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"
	"sinsulhardworker/internal/domain"
	platform "sinsulhardworker/internal/platform/windows"
	"sinsulhardworker/internal/report/dual"
	"sinsulhardworker/internal/report/xlsx"
	"sinsulhardworker/internal/store/sqlite"
	syncengine "sinsulhardworker/internal/sync"
)

// Templates picked from a download folder keep working after the originals
// are deleted, for inspection, drafting and the dual export.
func TestImportedTemplatesSurviveDeletedOriginals(t *testing.T) {
	store, settings, dir := setupReport(t)
	downloads := t.TempDir()
	company := filepath.Join(downloads, "회사 양식.xlsx")
	check(t, os.Rename(settings.CompanyTemplatePath, company))
	personal := filepath.Join(downloads, "개인 양식.md")
	check(t, os.WriteFile(personal, []byte("# 개인 업무일지\n"), 0600))
	companyBytes, err := os.ReadFile(company)
	check(t, err)
	dataDir := filepath.Join(dir, "data")

	managed, err := importTemplates(dataDir, personal, company)
	check(t, err)
	if managed.changed != [2]bool{true, true} {
		t.Fatal("new copies not reported per kind", managed.changed)
	}
	for i, kind := range []string{syncengine.PersonalTemplate, syncengine.CompanyTemplate} {
		if filepath.Dir(managed.paths[i]) != filepath.Join(dataDir, "templates") || !strings.HasPrefix(filepath.Base(managed.paths[i]), kind+"-") {
			t.Fatal("not a managed copy", managed.paths[i])
		}
	}
	managed.apply(&settings, [2]string{settings.PersonalTemplatePath, settings.CompanyTemplatePath})
	if settings.PersonalTemplatePath != managed.paths[0] || settings.CompanyTemplatePath != managed.paths[1] {
		t.Fatal("settings do not point to the managed copies")
	}
	check(t, store.SaveSettings(settings))
	check(t, os.RemoveAll(downloads))

	if _, err := xlsx.InspectTemplate(settings.CompanyTemplatePath); err != nil {
		t.Fatal("inspect after deleting the original", err)
	}
	now := time.Now()
	id, err := store.AddOneOff("Task", "Details", now, now, false)
	check(t, err)
	check(t, store.Complete(id, now, "Details"))
	d, err := generateDraft(context.Background(), store, domain.PathsFor(dataDir), settings, now)
	check(t, err)
	if !bytes.Equal(d.Template, companyBytes) {
		t.Fatal("draft did not use the managed company template")
	}
	result, err := dual.Export(d.DualDraft, dual.ExportOptions{OutputRootDir: domain.PathsFor(dataDir).ReportsDir(), Measurer: xlsx.GDIMeasurer{}})
	check(t, err)
	for _, p := range []string{result.PersonalPath, result.CompanyPath, result.SidecarPath} {
		if _, err := os.Stat(p); err != nil {
			t.Fatal("export missing", p, err)
		}
	}

	// Saving again with the managed paths is a no-op.
	again, err := importTemplates(dataDir, settings.PersonalTemplatePath, settings.CompanyTemplatePath)
	check(t, err)
	if again.anyChanged() || again.uploads(settings.PersonalTemplatePath, settings.CompanyTemplatePath) != nil || again.paths != managed.paths {
		t.Fatal("re-save copied again", again)
	}
	// A path a pull changed after the form was shown wins over the form.
	pulled := settings
	pulled.CompanyTemplatePath = filepath.Join(dataDir, "templates", "pulled.xlsx")
	again.apply(&pulled, [2]string{settings.PersonalTemplatePath, "form.xlsx"})
	if pulled.CompanyTemplatePath != filepath.Join(dataDir, "templates", "pulled.xlsx") {
		t.Fatal("pull overwritten")
	}
	if _, err := importTemplates(dataDir, filepath.Join(downloads, "gone.md"), ""); err == nil {
		t.Fatal("missing source accepted")
	} else if got := friendlyErrorKO("", err); got != "개인 템플릿을 앱 폴더에 저장하지 못했습니다. 지정한 파일 또는 폴더를 찾을 수 없습니다." {
		t.Fatal(got)
	}
}

// templateRemote is a logged-in PocketBase stand-in that records uploads.
type templateRemote struct {
	mu      sync.Mutex
	uploads []syncengine.Template
	fail    error
}

func (r *templateRemote) AuthWithPassword(context.Context, string, string, string) (syncengine.Auth, error) {
	return syncengine.Auth{}, syncengine.ErrUnauthorized
}
func (r *templateRemote) AuthRefresh(context.Context, syncengine.Session) (syncengine.Auth, error) {
	return syncengine.Auth{}, syncengine.ErrUnauthorized
}
func (r *templateRemote) Bootstrap(context.Context, syncengine.Session) (syncengine.Bootstrap, error) {
	return syncengine.Bootstrap{}, nil
}
func (r *templateRemote) SaveKeys(context.Context, syncengine.Session, syncengine.KeysUpdate) error {
	return nil
}
func (r *templateRemote) Push(context.Context, syncengine.Session, []sqlite.OutboxOp) (syncengine.PushResult, error) {
	return syncengine.PushResult{}, nil
}
func (r *templateRemote) Pull(context.Context, syncengine.Session, int64, int) (syncengine.Page, error) {
	return syncengine.Page{}, nil
}
func (r *templateRemote) FullSnapshot(context.Context, syncengine.Session) (syncengine.Page, error) {
	return syncengine.Page{}, nil
}
func (r *templateRemote) UploadTemplate(_ context.Context, _ syncengine.Session, t syncengine.Template, _ []byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail != nil {
		return r.fail
	}
	r.uploads = append(r.uploads, t)
	return nil
}
func (r *templateRemote) DownloadProtectedFile(context.Context, syncengine.Session, syncengine.Template) ([]byte, error) {
	return nil, errors.New("unexpected download")
}
func (r *templateRemote) UploadDBSnapshot(context.Context, syncengine.Session, string, string) error {
	return nil
}

func (r *templateRemote) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.uploads)
}

// Saving settings on the 템플릿 tab copies the picked files, shows the copies
// in place, stays on the tab and uploads the new copies while logged in.
func TestSettingsSaveUploadsManagedTemplates(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	store, settings, dir := setupReport(t)
	downloads := t.TempDir()
	company := filepath.Join(downloads, "회사 양식.xlsx")
	check(t, os.Rename(settings.CompanyTemplatePath, company))
	personal := filepath.Join(downloads, "개인 양식.md")
	check(t, os.WriteFile(personal, []byte("# 개인 업무일지\n"), 0600))
	dataDir := filepath.Join(dir, "data")
	server := domain.NormalizePocketBaseURL("https://example.test")
	settings.CompanyTemplatePath = ""
	settings.PocketBaseURL, settings.SyncEnabled = server, false
	check(t, store.SaveSettings(settings))
	check(t, store.BindAccount(server, "user@example.test", "account"))
	creds := platform.Credentials{Store: store}
	check(t, creds.Save(syncengine.TokenSecretKey, []byte(rand.Text())))
	remote := &templateRemote{}
	engine := syncengine.NewEngine(store, remote, creds, dataDir)
	settings, err := store.Settings()
	check(t, err)

	// The test binary has no common controls v6 manifest for ICC_STANDARD_CLASSES.
	check(t, win.InitCommonControlsEx(co.ICC_LISTVIEW_CLASSES))
	a := &app{store: store, settings: settings, byHandle: map[win.HWND]*control{}, ctx: t.Context(), saved: "저장됨"}
	a.Options = Options{Engine: engine, DataDir: dataDir, Isolated: true}
	a.syncStatus.LoggedIn = engine.LoggedIn()
	if !a.syncStatus.LoggedIn {
		t.Fatal("engine not logged in")
	}
	a.instance, err = win.GetModuleHandle("")
	check(t, err)
	a.main, err = win.CreateWindowEx(0, win.ClassNameStr("STATIC"), "", co.WS_POPUP, win.POINT{}, win.SIZE{Cx: refW, Cy: refH}, 0, 0, a.instance, 0)
	check(t, err)
	defer a.main.DestroyWindow()
	a.setFont()
	defer a.font.DeleteObject()
	defer func() { a.workers.Wait(); a.discard(settingsTab); a.freeFonts(); hoverApp = nil }()

	settle := func() {
		t.Helper()
		for range 10 {
			a.workers.Wait()
			if len(a.queue) == 0 {
				return
			}
			a.drain()
		}
		t.Fatal("refresh loop")
	}
	page := func() *page {
		t.Helper()
		p := a.pages[settingsTab]
		if p == nil || a.tab != settingsTab || p.active != 2 {
			t.Fatal("left the 템플릿 tab")
		}
		return p
	}
	edit := func(i int) *control {
		t.Helper()
		p := page()
		for _, c := range p.controls {
			if p.visible(c.group) && c.kind == ctlEdit {
				if i == 0 {
					return c
				}
				i--
			}
		}
		t.Fatal("missing input")
		return nil
	}
	save := func() {
		t.Helper()
		p := page()
		for _, c := range p.controls {
			if p.visible(c.group) && c.click != nil && c.text() == "저장" && enabled(c.HWND) {
				c.click()
				settle()
				return
			}
		}
		t.Fatal("저장")
	}
	notice := func() string { return page().notice.text() }

	a.navigateGroup(settingsTab, 2)
	edit(0).set(personal)
	edit(1).set(company)
	save()
	saved, err := store.Settings()
	check(t, err)
	for i, path := range []string{saved.PersonalTemplatePath, saved.CompanyTemplatePath} {
		if filepath.Dir(path) != filepath.Join(dataDir, "templates") {
			t.Fatal("setting does not point to a managed copy", path)
		}
		if got := edit(i).value(); got != path {
			t.Fatal("form not refreshed in place", got)
		}
		// The input shows the short label of the managed copy.
		if shown, _ := edit(i).GetWindowText(); shown != templateLabel(dataDir, path) || !strings.HasPrefix(shown, templateStoredKO+" · ") {
			t.Fatal("managed template label", shown)
		}
	}
	if remote.count() != 2 || remote.uploads[0].Name != syncengine.PersonalTemplate+".md" || remote.uploads[1].Name != syncengine.CompanyTemplate+".xlsx" {
		t.Fatal("templates not uploaded", remote.uploads)
	}
	if notice() != templatesSaved || a.status != templatesSaved {
		t.Fatal("notice", notice(), a.status)
	}
	check(t, os.RemoveAll(downloads))
	if _, err := xlsx.InspectTemplate(saved.CompanyTemplatePath); err != nil {
		t.Fatal(err)
	}

	// Unchanged managed copies neither copy nor upload again.
	save()
	if remote.count() != 2 || notice() != settingsSaved {
		t.Fatal("unchanged templates uploaded again", remote.count(), notice())
	}

	// A failed upload keeps the new local copy and says so in the footer.
	remote.fail = errors.New("upload refused")
	replacement := filepath.Join(t.TempDir(), "새 양식.md")
	check(t, os.WriteFile(replacement, []byte("# 새 양식\n"), 0600))
	edit(0).set(replacement)
	save()
	after, err := store.Settings()
	check(t, err)
	if after.PersonalTemplatePath == saved.PersonalTemplatePath || filepath.Dir(after.PersonalTemplatePath) != filepath.Join(dataDir, "templates") {
		t.Fatal("new local copy not saved", after.PersonalTemplatePath)
	}
	if b, err := os.ReadFile(after.PersonalTemplatePath); err != nil || string(b) != "# 새 양식\n" {
		t.Fatal("local copy lost", err)
	}
	if _, err := os.Stat(saved.PersonalTemplatePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("superseded copy kept", err)
	}
	if notice() != templateUploadFailed || !strings.HasPrefix(a.status, templateUploadContext) {
		t.Fatal("failure notice", notice(), a.status)
	}
	// A failed upload after a local save is a warning, not an error.
	if page().notice.tone != toneWarn || a.statusTone != toneWarn {
		t.Fatal("failure tone", page().notice.tone, a.statusTone)
	}
	assertKorean(t, a.status)

	// An unreadable source aborts the save and keeps the previous settings.
	edit(0).set(filepath.Join(dir, "없는 파일.md"))
	save()
	if current, err := store.Settings(); err != nil || current.PersonalTemplatePath != after.PersonalTemplatePath {
		t.Fatal("save not aborted", err)
	}
	if a.status != "개인 템플릿을 앱 폴더에 저장하지 못했습니다. 지정한 파일 또는 폴더를 찾을 수 없습니다." {
		t.Fatal(a.status)
	}
	// The refused save marks the input inline and turns the chip red.
	if !edit(0).invalid || edit(0).invalidText == "" || page().notice.tone != toneError || notice() != saveFailedChip {
		t.Fatal("inline failure", edit(0).invalid, notice())
	}
	edit(0).set(after.PersonalTemplatePath)

	// With background sync paused and only the company template changed,
	// saving uploads that template alone. The personal copy whose upload
	// failed earlier is not sent again by an unrelated save.
	if a.settings.SyncEnabled {
		t.Fatal("background sync should be paused")
	}
	remote.fail = nil
	b, err := os.ReadFile(after.CompanyTemplatePath)
	check(t, err)
	newCompany := filepath.Join(t.TempDir(), "새 회사 양식.xlsx")
	check(t, os.WriteFile(newCompany, append(b, '\n'), 0600))
	edit(1).set(newCompany)
	before := remote.count()
	save()
	if remote.count() != before+1 || remote.uploads[before].Name != syncengine.CompanyTemplate+".xlsx" {
		t.Fatal("only the changed company template should upload", remote.uploads[before:])
	}
	if notice() != templatesSaved || a.status != templatesSaved || page().notice.tone != toneSuccess {
		t.Fatal("company upload notice", notice(), a.status)
	}
	if edit(0).invalid {
		t.Fatal("stale invalid mark after a successful save")
	}

	// Signed out, a changed template is saved locally and not uploaded.
	a.syncStatus.LoggedIn = false
	local := filepath.Join(t.TempDir(), "로컬 양식.md")
	check(t, os.WriteFile(local, []byte("# 로컬\n"), 0600))
	edit(0).set(local)
	before = remote.count()
	save()
	current, err := store.Settings()
	check(t, err)
	if remote.count() != before || notice() != settingsSaved || a.status != settingsSaved {
		t.Fatal("signed-out save uploaded", remote.count()-before, notice(), a.status)
	}
	if filepath.Dir(current.PersonalTemplatePath) != filepath.Join(dataDir, "templates") {
		t.Fatal("signed-out save not kept locally", current.PersonalTemplatePath)
	}
	a.syncStatus.LoggedIn = true
	a.refreshSync()

	// [템플릿 업로드] on the 동기화 tab retries both saved templates manually.
	p := page()
	p.selectGroup(groupSync - 1)
	if !a.keyMissing {
		t.Fatal("work should still be locked")
	}
	for _, c := range p.controls {
		switch c.text() {
		case "템플릿 업로드", "DB 백업 업로드", "서버에서 전체 복구":
			if enabled(c.HWND) {
				t.Fatal("manual transfer enabled without key", c.text())
			}
		}
	}
	check(t, creds.Save(platform.OpenAIKey, []byte(rand.Text())))
	a.refreshKeyAccess()
	retried := false
	for _, c := range p.controls {
		if p.visible(c.group) && c.click != nil && c.text() == "템플릿 업로드" && enabled(c.HWND) {
			before = remote.count()
			c.click()
			settle()
			retried = true
			break
		}
	}
	if !retried || remote.count() != before+2 || a.status != "템플릿을 서버에 반영했습니다." {
		t.Fatal("manual retry", retried, remote.count()-before, a.status)
	}
	p.selectGroup(groupTemplate - 1)
}
