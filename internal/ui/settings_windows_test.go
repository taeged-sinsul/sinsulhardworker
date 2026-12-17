package ui

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"
)

// Leaving the settings tab with unsaved edits asks to save, discard or stay,
// and missing template files never make a failed save look successful.
func TestSettingsUnsavedPromptAndMissingTemplates(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	store, settings, dir := setupReport(t)
	// Blank values that the form shows as normalized defaults.
	settings.TrayIcon, settings.UpdateRepository, settings.PocketBaseURL = false, "", ""
	check(t, store.SaveSettings(settings))
	settings, err := store.Settings()
	check(t, err)

	check(t, win.InitCommonControlsEx(co.ICC_LISTVIEW_CLASSES))
	a := &app{store: store, settings: settings, byHandle: map[win.HWND]*control{}, ctx: t.Context(), saved: "저장됨"}
	a.Options = Options{DataDir: filepath.Join(dir, "data"), Isolated: true}
	var answers []co.ID
	var asked []string
	a.dialog = func(text string, _ co.MB) co.ID {
		asked = append(asked, text)
		if len(answers) == 0 {
			t.Fatalf("unexpected question %q", text)
		}
		id := answers[0]
		answers = answers[1:]
		return id
	}
	a.instance, err = win.GetModuleHandle("")
	check(t, err)
	a.main, err = win.CreateWindowEx(0, win.ClassNameStr("STATIC"), "", co.WS_POPUP, win.POINT{}, win.SIZE{Cx: refW, Cy: refH}, 0, 0, a.instance, 0)
	check(t, err)
	defer a.main.DestroyWindow()
	a.setFont()
	defer a.font.DeleteObject()
	defer func() {
		a.workers.Wait()
		a.discard(settingsTab)
		a.discard(linksTab)
		a.freeFonts()
		hoverApp = nil
	}()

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
		if p == nil || a.tab != settingsTab {
			t.Fatal("not on the settings tab", a.tab)
		}
		return p
	}
	// Inputs of the 템플릿 tab: personal, company, filename rule, author, hire date.
	edit := func(i int) *control {
		t.Helper()
		p := page()
		if p.active != 2 {
			t.Fatal("not on the 템플릿 tab", p.active)
		}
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
	click := func(label string) {
		t.Helper()
		p := page()
		for _, c := range p.controls {
			if p.visible(c.group) && c.click != nil && c.text() == label && enabled(c.HWND) {
				c.click()
				settle()
				return
			}
		}
		t.Fatal(label)
	}
	leave := func(want []co.ID) {
		t.Helper()
		answers, asked = want, nil
		a.navigate(linksTab)
		settle()
		if len(answers) != 0 {
			t.Fatal("question not asked", asked)
		}
	}
	saved := func() string {
		t.Helper()
		s, err := store.Settings()
		check(t, err)
		return s.AuthorName
	}
	open := func() {
		t.Helper()
		a.navigateGroup(settingsTab, 2)
		page().selectGroup(1)
	}

	// Untouched normalized defaults are not unsaved changes.
	open()
	if page().hasUnsavedChanges() {
		t.Fatal("untouched form reported as unsaved", page().form())
	}
	leave(nil)
	if a.tab != linksTab || len(asked) != 0 {
		t.Fatal("asked without changes", asked)
	}

	// Cancel stays on the tab with the edit.
	open()
	edit(3).set("변경")
	leave([]co.ID{co.ID_CANCEL})
	if a.tab != settingsTab || edit(3).value() != "변경" || len(asked) != 1 || asked[0] != settingsUnsavedAsk {
		t.Fatal("cancel", a.tab, asked)
	}
	// No discards the edit and leaves.
	leave([]co.ID{co.ID_NO})
	if a.tab != linksTab || a.pages[settingsTab] != nil || saved() != "A" {
		t.Fatal("discard", a.tab, saved())
	}
	open()
	if edit(3).value() != "A" || page().hasUnsavedChanges() {
		t.Fatal("discarded edit still shown", edit(3).value())
	}
	// Yes saves and leaves.
	edit(3).set("새 이름")
	leave([]co.ID{co.ID_YES})
	if a.tab != linksTab || saved() != "새 이름" || a.status != settingsSaved {
		t.Fatal("save on leave", a.tab, saved(), a.status)
	}

	// Yes with a missing company template stays and says so.
	open()
	managedCompany := edit(1).value()
	if filepath.Dir(managedCompany) != filepath.Join(a.DataDir, "templates") {
		t.Fatal("company template not managed", managedCompany)
	}
	edit(1).set(filepath.Join(dir, "없는 회사 양식.xlsx"))
	leave([]co.ID{co.ID_YES})
	if a.tab != settingsTab || page().active != 2 || a.status != companyTemplateMissing {
		t.Fatal("failed save left the tab", a.tab, a.status)
	}
	edit(1).set(managedCompany)

	// A missing personal template: No keeps the form, Yes clears it and saves the rest.
	gone := filepath.Join(dir, "없는 개인 양식.md")
	edit(0).set(gone)
	edit(3).set("세 번째")
	answers, asked = []co.ID{co.ID_NO}, nil
	click("저장")
	if len(asked) != 1 || asked[0] != personalTemplateMissingAsk || edit(0).value() != gone || edit(3).value() != "세 번째" || saved() != "새 이름" {
		t.Fatal("declined clear", asked, saved())
	}
	if a.status != "개인 템플릿을 앱 폴더에 저장하지 못했습니다. 지정한 파일 또는 폴더를 찾을 수 없습니다." {
		t.Fatal(a.status)
	}
	answers, asked = []co.ID{co.ID_YES}, nil
	click("저장")
	current, err := store.Settings()
	check(t, err)
	if len(asked) != 1 || current.PersonalTemplatePath != "" || current.CompanyTemplatePath != managedCompany || current.AuthorName != "세 번째" || a.status != settingsSaved {
		t.Fatal("clear and save", asked, current.PersonalTemplatePath, current.CompanyTemplatePath, a.status)
	}
	if edit(0).value() != "" || page().hasUnsavedChanges() {
		t.Fatal("form not refreshed")
	}

	// [검사] marks a template that still needs [저장].
	click("검사")
	if !strings.HasPrefix(a.status, "템플릿") || strings.HasSuffix(a.status, templateUnsavedSuffix) {
		t.Fatal("saved template marked", a.status)
	}
	b, err := os.ReadFile(managedCompany)
	check(t, err)
	picked := filepath.Join(t.TempDir(), "새 회사 양식.xlsx")
	check(t, os.WriteFile(picked, b, 0600))
	edit(1).set(picked)
	click("검사")
	if !strings.HasSuffix(a.status, " · 저장 전") {
		t.Fatal("unsaved template not marked", a.status)
	}

	// Report generation points at an unsaved company template.
	a.settings.CompanyTemplatePath = ""
	a.generate()
	if a.status != templateUnsavedHint || a.tab != settingsTab {
		t.Fatal("unsaved template hint", a.status)
	}
	edit(1).set("")
	a.generate()
	if !strings.HasPrefix(a.status, "회사 템플릿(.xlsx) 파일을 먼저 선택해 주세요.") {
		t.Fatal("missing template message", a.status)
	}
	a.settings.CompanyTemplatePath = managedCompany
	edit(1).set(managedCompany)

	// A save refused during sync is reported, not silently dropped.
	edit(3).set("동기화 중")
	a.syncBusy = true
	click("저장")
	a.syncBusy = false
	if a.status != settingsSaveBusy || saved() != "세 번째" || !page().hasUnsavedChanges() {
		t.Fatal("busy save", a.status, saved())
	}
	assertKorean(t, a.status)
	edit(3).set("세 번째")
	if page().hasUnsavedChanges() {
		t.Fatal("restored value still unsaved")
	}
}
