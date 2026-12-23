package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unsafe"

	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"
	"golang.org/x/sys/windows"
	platform "sinsulhardworker/internal/platform/windows"
)

// Leaving the settings tab with unsaved edits asks to save, discard or stay,
// and missing template files never make a failed save look successful.
func TestSettingsUnsavedPromptAndMissingTemplates(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	store, settings, dir := setupReport(t)
	check(t, (platform.Credentials{Store: store}).Save(platform.OpenAIKey, []byte("test-openai")))
	// Blank values that the form shows as normalized defaults.
	settings.UpdateRepository, settings.PocketBaseURL = "", ""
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
	// Inputs of the 템플릿 tab: personal, company, author, hire date.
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
	edit(2).set("변경")
	leave([]co.ID{co.ID_CANCEL})
	if a.tab != settingsTab || edit(2).value() != "변경" || len(asked) != 1 || asked[0] != settingsUnsavedAsk {
		t.Fatal("cancel", a.tab, asked)
	}
	// No discards the edit and leaves.
	leave([]co.ID{co.ID_NO})
	if a.tab != linksTab || a.pages[settingsTab] != nil || saved() != "A" {
		t.Fatal("discard", a.tab, saved())
	}
	open()
	if edit(2).value() != "A" || page().hasUnsavedChanges() {
		t.Fatal("discarded edit still shown", edit(2).value())
	}
	// Yes saves and leaves.
	edit(2).set("새 이름")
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
	// The input shows a short label of the managed copy, the full path is
	// its value, and it is read-only: the buttons beside it change it.
	if shown, _ := edit(1).GetWindowText(); shown != templateLabel(a.DataDir, managedCompany) || !strings.HasPrefix(shown, templateStoredKO+" · ") {
		t.Fatal("company template label", shown)
	}
	if !edit(1).readonly || edit(1).kind != ctlEdit {
		t.Fatal("template input is editable")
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
	edit(2).set("세 번째")
	answers, asked = []co.ID{co.ID_NO}, nil
	click("저장")
	if len(asked) != 1 || asked[0] != personalTemplateMissingAsk || edit(0).value() != gone || edit(2).value() != "세 번째" || saved() != "새 이름" {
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
	if !strings.HasPrefix(a.status, "회사 양식을 선택해 주세요.") {
		t.Fatal("missing template message", a.status)
	}
	a.settings.CompanyTemplatePath = managedCompany
	edit(1).set(managedCompany)

	// A save refused during sync is reported, not silently dropped.
	edit(2).set("동기화 중")
	a.syncBusy = true
	click("저장")
	a.syncBusy = false
	if a.status != settingsSaveBusy || saved() != "세 번째" || !page().hasUnsavedChanges() {
		t.Fatal("busy save", a.status, saved())
	}
	assertKorean(t, a.status)
	edit(2).set("세 번째")
	if page().hasUnsavedChanges() {
		t.Fatal("restored value still unsaved")
	}

	// Live edits mark their sub-tab, make 저장 the primary action and count
	// the changes in the chip. WM_COMMAND does not reach the test window, so
	// the hook is called as mainProc would.
	var subTabs []*control
	var saveButton *control
	for _, c := range page().controls {
		switch {
		case c.kind == ctlTab:
			subTabs = append(subTabs, c)
		case c.click != nil && c.text() == "저장":
			saveButton = c
		}
	}
	if len(subTabs) != 6 || saveButton == nil {
		t.Fatal("sub-tabs or 저장 missing", len(subTabs))
	}
	for i, want := range []string{"일반", "템플릿", "AI", "동기화", "연동", "업데이트"} {
		if subTabs[i].text() != want {
			t.Fatal("sub-tab label", i, subTabs[i].text())
		}
	}
	edited := func(c *control) { t.Helper(); page().onEdit(c) }
	hireDate := edit(3).value()
	edit(2).set("실시간")
	edited(edit(2))
	if !subTabs[1].dirty || subTabs[0].dirty || saveButton.kind != ctlPrimary ||
		page().notice.text() != fmt.Sprintf(settingsDirtyKO, 1) || page().notice.tone != toneWarn {
		t.Fatal("live dirty state", page().notice.text())
	}

	// An invalid value is refused without a question or message box: the
	// input is outlined with an inline caption and the chip turns red.
	edit(3).set("2024/13/40")
	edited(edit(3))
	if page().notice.text() != fmt.Sprintf(settingsDirtyKO, 2) {
		t.Fatal("dirty count", page().notice.text())
	}
	answers, asked = nil, nil
	click("저장")
	// A value in the wrong format is an amber toast; the chip still says
	// the save failed.
	if len(asked) != 0 || !edit(3).invalid || edit(3).invalidText == "" || !strings.HasPrefix(a.status, "입사일은 YYYY-MM-DD") ||
		a.statusTone != toneWarn || page().notice.text() != saveFailedChip || page().notice.tone != toneError || saved() != "세 번째" {
		t.Fatal("inline validation", asked, a.status, page().notice.text())
	}
	// Editing the field clears its mark.
	edit(3).set(hireDate)
	edited(edit(3))
	if edit(3).invalid {
		t.Fatal("invalid mark kept after an edit")
	}

	// Invalid direct Flow addresses focus the input on the other sub-tab.
	p := page()
	p.selectGroup(groupLinks - 1)
	var mode, address *control
	for _, c := range p.controls {
		if c.group != groupLinks {
			continue
		}
		if c.kind == ctlCombo {
			mode = c
		} else if c.kind == ctlEdit && c.secret == nil {
			address = c
		}
	}
	oldMode, oldURL := mode.index(), address.value()
	mode.choose(1)
	mode.change()
	address.set("bogus")
	p.selectGroup(groupTemplate - 1)
	click("저장")
	if p.active != groupLinks || !address.invalid || !strings.HasPrefix(a.status, flowURLInvalid) {
		t.Fatal("invalid field on another tab", p.active, a.status)
	}
	address.set(oldURL)
	mode.choose(oldMode)
	mode.change()
	p.selectGroup(groupTemplate - 1)
	edit(2).set("세 번째")
	edited(edit(2))
	if page().hasUnsavedChanges() || subTabs[1].dirty || saveButton.kind != ctlSecondary {
		t.Fatal("reverted edits still dirty")
	}

	// 일반 offers only the startup and close choices: the tray icon is
	// always shown and minimizing always hides to it.
	p.selectGroup(groupGeneral - 1)
	var checks []string
	for _, c := range p.controls {
		if p.shown(c.item) && c.kind == ctlCheck {
			checks = append(checks, c.text())
		}
	}
	if len(checks) != 2 || checks[0] != startupLabel || checks[1] != "닫을 때 트레이로 보내기" {
		t.Fatal("일반 checkboxes", checks)
	}
	p.selectGroup(groupTemplate - 1)

	// A shorthand hire date validates as typed, saves as YYYY-MM-DD and is
	// shown that way after the save.
	edit(3).set("20240302")
	click("저장")
	current, err = store.Settings()
	check(t, err)
	if current.HireDate != "2024-03-02" || edit(3).value() != "2024-03-02" || a.status != settingsSaved || page().hasUnsavedChanges() {
		t.Fatal("shorthand hire date", current.HireDate, edit(3).value(), a.status)
	}
	if !current.TrayIcon || !current.MinimizeToTray {
		t.Fatal("tray settings not kept on", current.TrayIcon, current.MinimizeToTray)
	}

	// 지우기 empties the optional personal template.
	check(t, a.main.SetWindowSubclass(editCommands, 1, nil))
	tooltip := func(c *control) string {
		buf := make([]uint16, 1024)
		ti := toolInfo{hwnd: a.main, id: uintptr(c.HWND), text: &buf[0]}
		ti.size = uint32(unsafe.Sizeof(ti))
		send(a.tooltip, co.WM_USER+56, uintptr(len(buf)), uintptr(unsafe.Pointer(&ti))) // TTM_GETTEXTW
		return windows.UTF16ToString(buf)
	}
	personalCopy := filepath.Join(dir, "개인 양식.md")
	check(t, os.WriteFile(personalCopy, []byte("# 개인\n"), 0600))
	edit(0).set(personalCopy)
	if !page().hasUnsavedChanges() || page().notice.text() != fmt.Sprintf(settingsDirtyKO, 1) {
		t.Fatal("personal template not marked dirty", page().notice.text())
	}
	if shown, _ := edit(0).GetWindowText(); shown != "개인 양식.md · 저장 전" || edit(0).value() != personalCopy {
		t.Fatal("picked template label", shown)
	}
	if got := tooltip(edit(0)); got != personalCopy {
		t.Fatal("picked template tooltip", got)
	}
	click(clearLabel)
	if edit(0).value() != "" || tooltip(edit(0)) != "" || page().hasUnsavedChanges() || page().notice.text() != "" {
		t.Fatal("personal template not cleared", edit(0).value())
	}
	for _, c := range page().controls {
		if page().shown(c.item) && c.text() == clearLabel && enabled(c.HWND) {
			t.Fatal("clear button still enabled")
		}
	}
}

func TestCompactPreferences(t *testing.T) {
	store, settings, dir := setupReport(t)
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("GEMINI_API_KEY", "")
	settings.SyncEnabled, settings.S3Bucket = false, "legacy.private"
	settings.DayCountMode, settings.CompanyTodayColDMode = "business", "status"
	settings.FlowDefaultProject, settings.UpdateRepository = "default", "owner/fork"
	check(t, store.SaveSettings(settings))
	a := headlessApp(t, store, settings, dir, true)
	a.navigateGroup(settingsTab, groupAI)
	p := a.pages[settingsTab]
	var keys []*control
	for _, c := range p.controls {
		if c.kind == ctlCombo && c.group != groupAI && c.group != groupLinks {
			t.Fatal("unexpected technical selector", c.group)
		}
		if p.shown(c.item) && c.kind == ctlEdit {
			if c.secret == nil {
				t.Fatal("unexpected editable model field")
			}
			keys = append(keys, c)
		}
	}
	if len(keys) != 2 {
		t.Fatal("AI keys", len(keys))
	}
	keys[1].set("test-gemini")
	p.onEdit(keys[1])
	if p.form().AIProvider != "gemini" {
		t.Fatal("first key did not select its service")
	}
	keys[0].set("test-openai")
	p.onEdit(keys[0])
	if p.form().AIProvider != "gemini" || !p.saveForm() {
		t.Fatal("second key changed the selected service or failed to save", a.status)
	}
	saved, err := store.Settings()
	check(t, err)
	if saved.AIProvider != "gemini" || saved.AIModel != "gemini-helium" ||
		saved.SyncEnabled || saved.S3Bucket != settings.S3Bucket || saved.FlowDefaultProject != settings.FlowDefaultProject ||
		saved.DayCountMode != settings.DayCountMode || saved.CompanyTodayColDMode != settings.CompanyTodayColDMode ||
		saved.UpdateRepository != settings.UpdateRepository {
		t.Fatal("saving credentials changed unrelated preferences")
	}
	p = a.pages[settingsTab]
	p.selectGroup(groupSync - 1)
	for _, logged := range []bool{false, true, false} {
		a.syncStatus.LoggedIn = logged
		p.refresh()
		checkControlBounds(t, p)
		edits, checks := 0, 0
		for _, c := range p.controls {
			if !p.shown(c.item) {
				continue
			}
			switch c.kind {
			case ctlEdit:
				edits++
			case ctlCheck:
				checks++
			}
		}
		if (logged && (edits != 0 || checks != 1)) || (!logged && (edits != 3 || checks != 0)) {
			t.Fatal("unexpected account controls", logged, edits, checks)
		}
	}
}
