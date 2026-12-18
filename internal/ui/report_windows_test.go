package ui

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"
	"github.com/xuri/excelize/v2"
	"golang.org/x/sys/windows"
	"sinsulhardworker/internal/ai"
	"sinsulhardworker/internal/domain"
	platform "sinsulhardworker/internal/platform/windows"
	"sinsulhardworker/internal/report/dual"
	"sinsulhardworker/internal/report/xlsx"
	"sinsulhardworker/internal/store/sqlite"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func setupReport(t *testing.T) (*sqlite.Store, domain.AppSettings, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := sqlite.Open(filepath.Join(dir, "work.db"))
	check(t, err)
	t.Cleanup(func() { store.Close() })
	settings := domain.Defaults()
	// The app under test uses <dir>/data, so its reports land here.
	settings.OutputRootDir = domain.PathsFor(filepath.Join(dir, "data")).ReportsDir()
	settings.CompanyTemplatePath = filepath.Join(dir, "sample.xlsx")
	settings.AuthorName = "A"
	f := excelize.NewFile()
	defer f.Close()
	m := xlsx.DefaultMapping()
	check(t, f.SetSheetName("Sheet1", m.Sheet))
	_, err = f.NewSheet(m.LookupSheet)
	check(t, err)
	check(t, f.SetCellFormula(m.Sheet, "D3", `TEXT(B3,"aaa")`))
	check(t, f.SetCellStr(m.LookupSheet, "A1", "시간대"))
	check(t, f.SetCellStr(m.LookupSheet, "A2", "오전"))
	check(t, f.SetCellStr(m.LookupSheet, "A3", "오후"))
	check(t, f.SetCellStr(m.LookupSheet, "A4", "종일"))
	check(t, f.SaveAs(settings.CompanyTemplatePath))
	check(t, store.SaveSettings(settings))
	return store, settings, dir
}

func TestProviderSwitching(t *testing.T) {
	store, settings, _ := setupReport(t)
	creds := platform.Credentials{Store: store}
	check(t, creds.Save("openai_api_key", []byte("first")))
	check(t, creds.Save("gemini_api_key", []byte("second")))
	for _, provider := range []string{"openai", "gemini", "openai"} {
		settings.AIProvider = provider
		check(t, store.SaveSettings(settings))
		var err error
		settings, err = store.Settings()
		check(t, err)
		if settings.AIProvider != provider || settings.AIModel != domain.ModelForProvider(provider) {
			t.Fatal("provider or model not persisted")
		}
		settings.AIModel = ""
		if provider == "gemini" {
			settings.AIModel = "stale-model"
		}
		client, label := buildAIClient(store, settings)
		switch provider {
		case "openai":
			c, ok := client.(*ai.OpenAI)
			if !ok || c.APIKey != "first" || c.Model != "gpt-6.1-terra" || label != "OpenAI (gpt-6.1-terra · 추론 보통)" {
				t.Fatal("incorrect OpenAI client or status")
			}
		case "gemini":
			c, ok := client.(*ai.Gemini)
			if !ok || c.APIKey != "second" || c.Model != "gemini-4-hydrogen" || label != "Gemini (gemini-4-hydrogen · 추론 보통)" {
				t.Fatal("incorrect Gemini client or status")
			}
		}
	}
	check(t, creds.Delete(platform.OpenAIKey))
	if client, status := buildAIClient(store, settings); client != nil || !strings.Contains(status, "API 키 없음") {
		t.Fatal("missing key must not use another provider")
	}
	check(t, store.SaveSecret(platform.OpenAIKey, []byte("invalid ciphertext")))
	if client, status := buildAIClient(store, settings); client != nil || !strings.Contains(status, "키 확인 필요") {
		t.Fatal("unreadable key must be reported")
	}
}

func TestOfflineDraft(t *testing.T) {
	s, settings, dir := setupReport(t)
	now := time.Now()
	id, err := s.AddOneOff("Task", "Details", now, now, false)
	check(t, err)
	check(t, s.Complete(id, now, "Details"))
	d, err := generateDraft(context.Background(), s, domain.PathsFor(filepath.Join(dir, "data")), settings, now)
	check(t, err)
	if !strings.Contains(d.status, "OpenAI") || !strings.Contains(d.status, "API 키 없음") || !strings.Contains(d.status, "오프라인") {
		t.Fatal(d.status)
	}
	if d.PersonalSource != "offline" || len(d.Template) == 0 || !strings.Contains(d.PersonalMarkdown, "Task") || len(d.Company.Today) == 0 {
		t.Fatal("offline inputs lost")
	}
	if (xlsx.GDIMeasurer{}).Lines("한글 한글 한글 한글\nA", 5, 11) < 3 {
		t.Fatal("GDI wrapping")
	}
}

// headlessApp hosts pages on a hidden window owned by the test's thread.
// Questions are cancelled unless the test sets a.dialog.
func headlessApp(t *testing.T, store *sqlite.Store, settings domain.AppSettings, dir string, isolated bool) *app {
	t.Helper()
	runtime.LockOSThread()
	check(t, win.InitCommonControlsEx(co.ICC_LISTVIEW_CLASSES))
	a := &app{store: store, settings: settings, byHandle: map[win.HWND]*control{}, ctx: t.Context(), saved: memoSaved, day: time.Now()}
	a.Options = Options{DataDir: filepath.Join(dir, "data"), Isolated: isolated}
	a.dialog = func(string, co.MB) co.ID { return co.ID_CANCEL }
	var err error
	a.instance, err = win.GetModuleHandle("")
	check(t, err)
	a.main, err = win.CreateWindowEx(0, win.ClassNameStr("STATIC"), "", co.WS_POPUP, win.POINT{}, win.SIZE{Cx: refW, Cy: refH}, 0, 0, a.instance, 0)
	check(t, err)
	a.setFont()
	t.Cleanup(func() { closeHeadless(a) })
	return a
}

// closeHeadless destroys a headless app; it may run twice.
func closeHeadless(a *app) {
	if a.main == 0 {
		return
	}
	a.workers.Wait()
	a.drain()
	for tab := range a.pages {
		a.discard(tab)
	}
	a.freeFonts()
	a.font.DeleteObject()
	a.main.DestroyWindow()
	a.main = 0
	hoverApp = nil
	runtime.UnlockOSThread()
}

func cellText(c *control, row, col int) string {
	buf := make([]uint16, 256)
	item := win.LVITEM{ISubItem: int32(col)}
	item.SetPszText(buf)
	send(c.HWND, co.LVM_GETITEMTEXT, uintptr(row), uintptr(unsafe.Pointer(&item)))
	return windows.UTF16ToString(buf)
}

func listCount(c *control) int { return int(send(c.HWND, co.LVM_GETITEMCOUNT, 0, 0)) }

func TestJournalAndHistoryText(t *testing.T) {
	now := time.Date(2026, 6, 1, 9, 0, 0, 0, time.Local)
	if memoTitle(now.Add(5*time.Hour), now) != memoToday {
		t.Fatal("today")
	}
	if got := memoTitle(now.AddDate(0, 0, -1), now); got != "메모 · 5월 31일 (일)" {
		t.Fatal(got)
	}
	if savedInk(memoSaving) != muted || savedInk(memoSaved) != okInk || savedInk(memoSaveFailed) != red {
		t.Fatal("save caption tones")
	}
	if historyCount(0) != "" || historyCount(2) != "보고서 2" {
		t.Fatal("report count column")
	}
	entries := []domain.JournalEntry{{At: now, Title: "보고", Note: "완료"}}
	if got := historyNotesText(" 메모\n", entries); got != "메모\n\n완료한 업무\n09:00   보고  ·  완료" {
		t.Fatalf("%q", got)
	}
	if strings.Contains(historyNotesText("메모", nil), "────") || historyNotesText("", nil) != "" {
		t.Fatal("notes view")
	}
	findings := reviewFindings([]dual.Warning{
		{Code: "offline", Severity: dual.SeverityInfo},
		{Code: "privacy_leak", Severity: dual.SeverityBlock, Field: "today[0].task", Message: `"연봉"`},
		{Code: "slot_overflow", Severity: dual.SeverityWarn, Field: "today"},
	})
	if len(findings) != 3 || findings[0].severity != dual.SeverityBlock || findings[2].severity != dual.SeverityInfo {
		t.Fatal("findings order", findings)
	}
	for sev, want := range map[string]int{dual.SeverityBlock: red, dual.SeverityWarn: warnInk, dual.SeverityInfo: muted} {
		if ink, _ := severityInk(sev); ink != want {
			t.Error(sev, ink)
		}
	}
}

// Review findings carry a Korean severity label and keep it out of the text.
func TestReviewFindingsKO(t *testing.T) {
	for _, sev := range []string{dual.SeverityBlock, dual.SeverityWarn, dual.SeverityInfo} {
		assertKorean(t, severityLabel(sev))
	}
	if f := xlsxFinding(xlsx.Warning{Code: "slot_overflow", Table: "today"}); f.severity != dual.SeverityWarn || strings.HasPrefix(f.text, "[") {
		t.Fatal(f)
	}
	if f := xlsxFinding(xlsx.Warning{Code: "formula_protected", Cell: "C6"}); f.severity != dual.SeverityInfo || !strings.Contains(f.text, "C6") {
		t.Fatal(f)
	}
}

// exportDraft prepares an exportable draft for today.
func exportDraft(t *testing.T, store *sqlite.Store, settings domain.AppSettings) *dual.DualDraft {
	t.Helper()
	now := time.Now()
	id, err := store.AddOneOff("Task", "Details", now, now, false)
	check(t, err)
	check(t, store.Complete(id, now, "Details"))
	d, err := generateDraft(context.Background(), store, domain.PathsFor(filepath.Dir(settings.OutputRootDir)), settings, now)
	check(t, err)
	return d.DualDraft
}

// Medium 5: a published export is recorded in history exactly once, even
// when recording first fails or happens again during recovery.
func TestExportRecovery(t *testing.T) {
	store, settings, dir := setupReport(t)
	root := settings.OutputRootDir
	d := exportDraft(t, store, settings)
	result, err := dual.Export(d, dual.ExportOptions{OutputRootDir: root, Measurer: xlsx.GDIMeasurer{}})
	check(t, err)
	today := d.Date.Format(time.DateOnly)

	// History cannot be written: the export stays pending.
	broken, err := sqlite.Open(filepath.Join(dir, "work.db"))
	check(t, err)
	check(t, broken.Close())
	if ok, err := recordExport(t.Context(), broken, root, *result); ok || err == nil {
		t.Fatal("recorded into a closed store")
	}
	recorded, err := recoverExports(t.Context(), broken, root)
	if err == nil || len(recorded) != 0 {
		t.Fatal("recovery without a store", recorded, err)
	}
	if pending, err := dual.RecoverPendingExports(root); err != nil || len(pending) != 1 || pending[0].ExportID != result.ExportID {
		t.Fatal("export not pending", pending, err)
	}

	// Startup recovery records it once and acknowledges the manifest.
	recorded, err = recoverExports(t.Context(), store, root)
	check(t, err)
	if len(recorded) != 1 || recorded[0].ExportID != result.ExportID {
		t.Fatal("not recovered", recorded)
	}
	if pending, err := dual.RecoverPendingExports(root); err != nil || len(pending) != 0 {
		t.Fatal("manifest kept", pending, err)
	}
	// A retry of the same export changes nothing.
	ok, err := recordExport(t.Context(), store, root, *result)
	check(t, err)
	if !ok {
		t.Fatal("idempotent record")
	}
	records, err := store.ReportExports(today)
	check(t, err)
	if len(records) != 1 || records[0].UID != result.ExportID || records[0].PersonalPath != result.PersonalPath || !records[0].CreatedAt.Equal(result.GeneratedAt.Truncate(time.Millisecond)) {
		t.Fatal("history row", records)
	}
	if recorded, err := recoverExports(t.Context(), store, root); err != nil || len(recorded) != 0 {
		t.Fatal("second recovery", recorded, err)
	}
}

// The review page commits edits as they are typed, saves once, asks before
// a second save and retries a failed history record without exporting again.
func TestReviewSaveFlow(t *testing.T) {
	store, settings, dir := setupReport(t)
	root := settings.OutputRootDir
	a := headlessApp(t, store, settings, dir, true)
	a.draft = exportDraft(t, store, settings)
	today := a.draft.Date.Format(time.DateOnly)
	a.navigate(reviewTab)
	f := a.review
	if f == nil || f.reviewStep() != 2 || f.save.kind != ctlPrimary || f.open.kind != ctlSecondary || enabled(f.open.HWND) {
		t.Fatal("initial review state")
	}
	for _, c := range f.page.controls {
		if c.text() == "변경 적용" {
			t.Fatal("manual apply button")
		}
	}

	// Auto-commit: the draft and the selected row follow the field.
	f.task.set("Edited task")
	f.task.change()
	if f.draft.Company.Today[f.row].Task != "Edited task" || cellText(f.list, f.row, 1) != "Edited task" {
		t.Fatal("auto-commit", cellText(f.list, f.row, 1))
	}
	// An overflowing table appears as a 주의 finding.
	for range f.draft.Mapping.Capacity(xlsx.TableToday) {
		f.draft.Company.Today = append(f.draft.Company.Today, ai.ReportRow{Task: "추가"})
	}
	f.render(0)
	found := false
	for i := range listCount(f.findings) {
		if cellText(f.findings, i, 0) == "주의" && strings.Contains(cellText(f.findings, i, 1), "템플릿 행 수") {
			found = true
		}
	}
	if !found {
		t.Fatal("overflow finding")
	}
	f.draft.Company.Today = f.draft.Company.Today[:1]
	f.render(0)

	files := func() int {
		t.Helper()
		list, err := filepath.Glob(filepath.Join(root, "*", "*.md"))
		check(t, err)
		return len(list)
	}
	records := func() int {
		t.Helper()
		list, err := store.ReportExports(today)
		check(t, err)
		return len(list)
	}
	f.export()
	a.workers.Wait()
	a.drain()
	if records() != 1 || files() != 1 || f.reviewStep() != 3 || f.open.kind != ctlPrimary || f.save.kind != ctlSecondary || !enabled(f.open.HWND) {
		t.Fatal("saved state", records(), files(), a.status)
	}
	if pending, _ := dual.RecoverPendingExports(root); len(pending) != 0 {
		t.Fatal("pending after a recorded export")
	}

	// Editing a saved journal reopens review, but still requires confirmation.
	f.md.set("# Revised journal")
	f.md.change()
	if f.reviewStep() != 2 || f.save.kind != ctlPrimary || a.draft.PersonalMarkdown != "# Revised journal" {
		t.Fatal("edited journal still shown as saved")
	}
	// A second save asks first; cancelling writes nothing.
	asked := 0
	a.dialog = func(text string, _ co.MB) co.ID { asked++; return co.ID_CANCEL }
	f.export()
	if asked != 1 || files() != 1 || records() != 1 {
		t.Fatal("second save without confirmation", asked)
	}

	// Confirmed, but history cannot be written: the files stay and the
	// result is retained for a retry.
	broken, err := sqlite.Open(filepath.Join(dir, "work.db"))
	check(t, err)
	check(t, broken.Close())
	a.store = broken
	a.dialog = func(string, co.MB) co.ID { return co.ID_YES }
	f.export()
	if files() != 2 || f.unrecorded == nil || f.save.text() != exportHistoryRetry || f.save.kind != ctlPrimary || f.reviewStep() != 2 || a.statusTone != toneWarn {
		t.Fatal("unrecorded export", files(), f.save.text(), a.status)
	}
	if pending, _ := dual.RecoverPendingExports(root); len(pending) != 1 {
		t.Fatal("unrecorded export not pending")
	}
	// The retry records the same files without asking or exporting again.
	published := *f.unrecorded
	a.store = store
	asked = 0
	a.dialog = func(string, co.MB) co.ID { asked++; return co.ID_YES }
	f.export()
	a.workers.Wait()
	a.drain()
	if asked != 0 || files() != 2 || records() != 2 || f.unrecorded != nil || f.save.text() != "저장" || f.reviewStep() != 3 {
		t.Fatal("history retry", asked, files(), records(), a.status)
	}
	if pending, _ := dual.RecoverPendingExports(root); len(pending) != 0 {
		t.Fatal("pending after the retry")
	}

	// A history retry cannot mark newer edits as exported.
	f.unrecorded = &published
	f.task.set("Newer task")
	f.task.change()
	f.export()
	if f.unrecorded != nil || records() != 2 || files() != 2 || asked != 0 || f.reviewStep() != 2 || f.save.kind != ctlPrimary {
		t.Fatal("newer edits still shown as saved")
	}

	// History lists the day with its report count and both preview views.
	a.navigate(historyTab)
	p := a.pages[historyTab]
	var dates *control
	for _, c := range p.controls {
		if c.kind == ctlList {
			dates = c
			break
		}
	}
	if cellText(dates, 0, 1) != "보고서 2" {
		t.Fatal("report count", cellText(dates, 0, 1))
	}
	var buttons []string
	for _, c := range p.controls {
		if c.kind <= ctlTab {
			buttons = append(buttons, c.text())
			if c.kind == ctlPrimary {
				t.Fatal("history has no primary action", c.text())
			}
		}
	}
	if !slices.Contains(buttons, historyOpenDay) || !slices.Contains(buttons, historyNotes) || !slices.Contains(buttons, historySaved) {
		t.Fatal(buttons)
	}
}

// Route native edit notifications from the hidden STATIC parent to the app.
var editCommands = editProc(func(w win.HWND, msg co.WM, wp win.WPARAM, lp win.LPARAM) uintptr {
	if msg == co.WM_COMMAND && hoverApp != nil && w == hoverApp.main {
		return hoverApp.mainProc(w, msg, wp, lp)
	}
	return w.DefSubclassProc(msg, wp, lp)
})

func TestMaskedEditNotifications(t *testing.T) {
	store, settings, dir := setupReport(t)
	a := headlessApp(t, store, settings, dir, true)
	p := &page{app: a}
	a.pages[0] = p
	check(t, a.main.SetWindowSubclass(editCommands, 1, nil))
	date := p.dateEdit(300, 150, 140, "")
	changes := 0
	date.change = func() { changes++ }
	for _, r := range "２０２６０３０２" {
		send(date.HWND, co.WM_CHAR, uintptr(r), 0)
	}
	if start, end := date.selection(); date.text() != "2026-03-02" || changes != 8 || start != 10 || end != 10 {
		t.Fatal(date.text(), changes, start, end)
	}
	send(date.HWND, co.EM_SETSEL, 5, 5)
	send(date.HWND, co.WM_CHAR, 8, 0)
	if start, _ := date.selection(); date.text() != "2020-30-2" || start != 3 || changes != 9 {
		t.Fatal("backspace", date.text(), start, changes)
	}
	for _, tc := range []struct{ text, want string }{
		{"2026-03-02", "2026-3-02"}, {"2026-", "2026"}, {"2026-📆", "2026📆"},
	} {
		date.replace(tc.text, 4)
		send(date.HWND, co.WM_KEYDOWN, uintptr(co.VK_DELETE), 0)
		if date.text() != tc.want {
			t.Errorf("delete in %q: %q", tc.text, date.text())
		}
	}
	alarm := p.timeEdit(300, 200, 100, "")
	// Simulate the native insertion during WM_PASTE without touching the clipboard.
	for _, tc := range []struct{ text, want string }{
		{"930", "09:30"}, {"９시 ５분", "09:05"}, {"12345", "12345"},
	} {
		alarm.pasting = true
		alarm.SetWindowText(tc.text)
		alarm.pasting = false
		if alarm.text() != tc.want {
			t.Errorf("paste %q: %q", tc.text, alarm.text())
		}
	}
	alarm.set("930")
	send(a.main, co.WM_COMMAND, 0x200<<16, uintptr(alarm.HWND)) // EN_KILLFOCUS
	if alarm.text() != "09:30" {
		t.Fatal("blur", alarm.text())
	}
	clicks := 0
	button := p.button(420, 200, 80, "추가", false, func() { clicks++ })
	submitWith(button, alarm)
	button.EnableWindow(false)
	enter := win.MSG{HWnd: alarm.HWND, Msg: co.WM_KEYDOWN, WParam: win.WPARAM(co.VK_RETURN)}
	if !a.shortcut(&enter) || clicks != 0 {
		t.Fatal("disabled submit", clicks)
	}
	button.EnableWindow(true)
	if !a.shortcut(&enter) || clicks != 1 {
		t.Fatal("enabled submit", clicks)
	}
}

// Work and routine forms accept shorthand dates and times, submit on Enter,
// and point at the one invalid field with its own message.
func TestShorthandFormSubmission(t *testing.T) {
	store, settings, dir := setupReport(t)
	a := headlessApp(t, store, settings, dir, true)
	edits := func(p *page) []*control {
		var list []*control
		for _, c := range p.controls {
			if p.shown(c.item) && c.kind == ctlEdit {
				list = append(list, c)
			}
		}
		return list
	}
	enter := func(c *control) bool {
		t.Helper()
		msg := win.MSG{HWnd: c.HWND, Msg: co.WM_KEYDOWN, WParam: win.WPARAM(co.VK_RETURN)}
		return a.shortcut(&msg)
	}

	// 단발성: title, date, alarm, memo, selected memo.
	a.navigate(2)
	in := edits(a.pages[2])
	title, date, alarm := in[0], in[1], in[2]
	if date.format == nil || alarm.format == nil || title.submit == nil || date.submit == nil || alarm.submit == nil {
		t.Fatal("date and time inputs not wired")
	}
	title.set("출장 보고")
	date.set("20261012")
	alarm.set("930")
	if !enter(alarm) {
		t.Fatal("Enter not handled")
	}
	items, err := store.OneOffs()
	check(t, err)
	if len(items) != 1 || items[0].Title != "출장 보고" || !items[0].DueAt.Equal(time.Date(2026, 10, 12, 9, 30, 0, 0, time.Local)) {
		t.Fatal("shorthand work", items)
	}
	if date.text() != "2026-10-12" || title.text() != "" || alarm.text() != "" || a.status != workAdded {
		t.Fatal("form after add", date.text(), title.text(), a.status)
	}
	// A bad time is its own error, marks the alarm field and is amber.
	title.set("다음 업무")
	alarm.set("25:00")
	enter(title)
	if a.status != workTimeInvalid || a.statusTone != toneWarn || !alarm.invalid || date.invalid || title.invalid {
		t.Fatal("time error", a.status, alarm.invalid)
	}
	alarm.set("")
	date.set("2026-02-30")
	enter(date)
	if a.status != workDateInvalid || !date.invalid {
		t.Fatal("date error", a.status)
	}
	if n, _ := store.OneOffs(); len(n) != 1 {
		t.Fatal("invalid work added")
	}
	// Enter in a single-line edit without an action is swallowed; a
	// multi-line memo keeps Enter for new lines.
	if enter(in[3]) {
		t.Fatal("memo Enter swallowed")
	}

	// 빠른 추가 on 오늘: a time error never mentions a date.
	a.navigate(0)
	in = edits(a.pages[0])
	quick, quickAlarm := in[1], in[2]
	quick.set("빠른 업무")
	quickAlarm.set("9시 75분")
	enter(quick)
	if a.status != workTimeInvalid || !quickAlarm.invalid || strings.Contains(a.status, "날짜") {
		t.Fatal("quick add time error", a.status)
	}
	quickAlarm.set("1830")
	enter(quickAlarm)
	if quickAlarm.text() != "" || a.status != workAdded {
		t.Fatal("quick add", a.status)
	}

	// 루틴: separate errors for each field, then a shorthand time saves.
	a.navigate(1)
	p := a.pages[1]
	in = edits(p)
	name, at, pre := in[0], in[1], in[2]
	if at.format == nil || name.submit == nil || pre.submit == nil {
		t.Fatal("routine inputs not wired")
	}
	var kind *control
	for _, c := range p.controls {
		if c.kind == ctlCombo {
			kind = c
		}
	}
	for _, tc := range []struct {
		name, at, pre string
		weekly        bool
		msg           string
		field         *control
	}{
		{"", "09:00", "0", false, routineNameMissing, name},
		{"주간 보고", "930분", "0", false, routineTimeInvalid, at},
		{"주간 보고", "09:00", "2000", false, routinePreInvalid, pre},
		{"주간 보고", "09:00", "0", true, routineNoWeekday, nil},
	} {
		name.set(tc.name)
		at.set(tc.at)
		pre.set(tc.pre)
		kind.choose(map[bool]int{false: 0, true: 1}[tc.weekly])
		enter(name)
		if a.status != tc.msg || (tc.field != nil && !tc.field.invalid) {
			t.Fatal("routine error", tc.msg, a.status)
		}
		for _, c := range []*control{name, at, pre} {
			c.invalid = false
		}
	}
	kind.choose(0)
	name.set("주간 보고")
	at.set("1830")
	pre.set("")
	enter(at)
	rules, err := store.RoutineRules()
	check(t, err)
	if len(rules) != 1 || rules[0].TimeHHMM != "18:30" || rules[0].PreAlertMin != 0 || a.status != routineSaved {
		t.Fatal("shorthand routine", rules, a.status)
	}
}

// Exercise actual child window rectangles without opening a visible desktop.
func TestPageLayoutOnResize(t *testing.T) {
	store, settings, dir := setupReport(t)
	settings.FlowMode = domain.FlowDirect
	a := headlessApp(t, store, settings, dir, true)
	a.draft = exportDraft(t, store, settings)
	for _, tab := range []int{0, 1, 2, settingsTab, flowTab, reviewTab, historyTab} {
		a.navigate(tab)
		p := a.pages[tab]
		for _, size := range []win.SIZE{{Cx: refW, Cy: refH}, {Cx: 1000, Cy: 580}, {Cx: 1920, Cy: 1009}} {
			check(t, a.main.SetWindowPos(0, win.POINT{}, size, co.SWP_NOMOVE|co.SWP_NOZORDER|co.SWP_NOACTIVATE))
			a.setFont()
			p.layout()
			for group := 1; group <= map[int]int{0: 1, 1: 1, 2: 1, settingsTab: 6, flowTab: 1, reviewTab: 2, historyTab: 1}[tab]; group++ {
				p.show(group)
				checkControlBounds(t, p)
			}
		}
	}
}

func checkControlBounds(t *testing.T, p *page) {
	t.Helper()
	client, err := p.main.GetClientRect()
	check(t, err)
	origin := win.POINT{}
	check(t, p.main.ClientToScreenPt(&origin))
	var boxes []win.RECT
	for _, c := range p.controls {
		if !p.shown(c.item) || c.chip && c.text() == "" {
			continue
		}
		box, err := c.GetWindowRect()
		check(t, err)
		if box.Left < origin.X || box.Top < origin.Y || box.Right > origin.X+client.Right || box.Bottom > origin.Y+client.Bottom-p.px(footerH) {
			t.Fatalf("tab %d group %d client %v: control outside content %v", p.tab, p.active, client, box)
		}
		for _, other := range boxes {
			if max(box.Left, other.Left) < min(box.Right, other.Right) && max(box.Top, other.Top) < min(box.Bottom, other.Bottom) {
				t.Fatalf("tab %d group %d client %v: overlapping controls %v and %v", p.tab, p.active, client, box, other)
			}
		}
		boxes = append(boxes, box)
	}
}

// TestDesktopReport is opt-in because it drives a visible Windows application.
// Set SHW_TEST_EXE to the absolute path of the release binary.
func TestDesktopReport(t *testing.T) {
	exe := os.Getenv("SHW_TEST_EXE")
	if exe == "" {
		t.Skip("interactive desktop required")
	}
	trapDesktopHTTP(t)
	s, _, dir := setupReport(t)
	// Only direct mode exposes the Flow credential on the settings page.
	check(t, s.UpdateSettings(func(v *domain.AppSettings) { v.FlowMode = domain.FlowDirect }))
	cmd := exec.Command(exe, "--data-dir", dir)
	check(t, cmd.Start())
	var main win.HWND
	defer func() {
		if main != 0 {
			main.PostMessage(co.WM_COMMAND, trayExit, 0)
		}
		timeout := time.AfterFunc(4*time.Second, func() { cmd.Process.Kill() })
		defer timeout.Stop()
		check(t, cmd.Wait())
	}()
	wait := func(label string, fn func() bool) {
		t.Helper()
		until := time.Now().Add(10 * time.Second)
		for !fn() {
			if time.Now().After(until) {
				t.Fatal(label)
			}
			time.Sleep(40 * time.Millisecond)
		}
	}
	cls := fmt.Sprintf("SinsulHardWorker-%x", sha256.Sum256([]byte(strings.ToLower(dir))))[:len("SinsulHardWorker")+17]
	wait("window", func() bool {
		main, _ = win.FindWindow(win.ClassNameStr(cls), "")
		return main != 0 && main.IsWindowVisible()
	})
	controls := func(class string) []win.HWND {
		var list []win.HWND
		for _, w := range main.EnumChildWindows() {
			name, _ := w.GetClassName()
			if strings.EqualFold(name, class) && w.IsWindowVisible() {
				list = append(list, w)
			}
		}
		return list
	}
	button := func(title string) win.HWND {
		t.Helper()
		var target win.HWND
		wait(title, func() bool {
			for _, w := range controls("Button") {
				txt, _ := w.GetWindowText()
				if txt == title {
					target = w
					return true
				}
			}
			return false
		})
		return target
	}
	click := func(title string) {
		t.Helper()
		check(t, button(title).PostMessage(co.BM_CLICK, 0, 0))
		time.Sleep(120 * time.Millisecond)
	}
	write := func(i int, v string) {
		t.Helper()
		edits := controls("Edit")
		if i >= len(edits) {
			t.Fatalf("edit %d of %d", i, len(edits))
		}
		buf, err := windows.UTF16PtrFromString(v)
		check(t, err)
		send(edits[i], co.EM_SETSEL, 0, ^uintptr(0))
		send(edits[i], co.EM_REPLACESEL, 1, uintptr(unsafe.Pointer(buf)))
	}
	tab := func(index int) {
		client, err := main.GetClientRect()
		check(t, err)
		dpi := min(main.GetDpiForWindow(), int(client.Right)*96/refW, int(client.Bottom)*96/(refH-20))
		check(t, main.PostMessage(co.WM_LBUTTONUP, 0, win.LPARAM(((navTop+index*navH+navH/2)*dpi/96)<<16|80*dpi/96)))
		time.Sleep(150 * time.Millisecond)
	}
	checkLayout := func() {
		t.Helper()
		bounds, err := main.GetWindowRect()
		check(t, err)
		var boxes []win.RECT
		for _, w := range append(append(append(controls("Button"), controls("Edit")...), controls("ComboBox")...), controls("SysListView32")...) {
			box, err := w.GetWindowRect()
			check(t, err)
			if box.Left < bounds.Left || box.Right > bounds.Right || box.Top < bounds.Top || box.Bottom > bounds.Bottom {
				t.Fatal("control outside window", box)
			}
			for _, other := range boxes {
				if max(box.Left, other.Left) < min(box.Right, other.Right) && max(box.Top, other.Top) < min(box.Bottom, other.Bottom) {
					t.Fatal("overlapping controls", box, other)
				}
			}
			boxes = append(boxes, box)
		}
		client, err := main.GetClientRect()
		check(t, err)
		t.Logf("controls clear, window %dx%d, client %dx%d", bounds.Right-bounds.Left, bounds.Bottom-bounds.Top, client.Right, client.Bottom)
	}
	shownButton := func(title string) bool {
		for _, w := range controls("Button") {
			if txt, _ := w.GetWindowText(); txt == title {
				return true
			}
		}
		return false
	}
	// Isolated Flow shows only the connection gate and its 설정 열기 button.
	checkFlow := func() {
		t.Helper()
		tab(flowTab)
		button(flowOpenSettings)
		if len(controls("SysListView32")) != 0 || len(controls("Edit")) != 0 {
			t.Fatal("Flow content shown without a connection")
		}
		for _, name := range []string{"캘린더", "채팅", "프로젝트", "일정 등록", "전송", "게시", "\ue72c"} {
			if shownButton(name) {
				t.Fatal("external action shown in isolated Flow", name)
			}
		}
		checkLayout()
	}
	hasStatus := func(want string) bool {
		for _, w := range controls("Static") {
			if got, _ := w.GetWindowText(); got == want {
				return true
			}
		}
		return false
	}
	today := time.Now().Format(time.DateOnly)
	write(0, "1. Test\r\n2. Test")
	wait("autosave", func() bool { n, err := s.DailyNote(today); return err == nil && n.RawText == "1. Test\n2. Test" })
	write(1, "Task")
	click("추가")
	wait("one-off", func() bool {
		items, _ := s.OneOffs()
		return len(items) == 1 && items[0].WorkflowID == 0 && !items[0].AcknowledgedAt.IsZero()
	})
	click("완료")
	wait("completion", func() bool { entries, _ := s.History(time.Now()); return len(entries) == 1 })
	click("일지 작성")
	button("다시 생성")
	write(0, "# Test export")
	write(3, "Edited task")
	click("저장")
	var record domain.ReportExportRecord
	wait("dual export", func() bool {
		records, _ := s.ReportExports(today)
		if len(records) != 1 {
			return false
		}
		record = records[0]
		return true
	})
	b, err := os.ReadFile(record.PersonalPath)
	check(t, err)
	if string(b) != "# Test export" {
		t.Fatal("edited markdown missing")
	}
	_, err = os.Stat(strings.TrimSuffix(record.CompanyPath, ".xlsx") + ".json")
	check(t, err)
	f, err := excelize.OpenFile(record.CompanyPath)
	check(t, err)
	defer f.Close()
	dm := xlsx.DefaultMapping()
	task, err := f.GetCellValue(dm.Sheet, fmt.Sprintf("C%d", dm.Tables[xlsx.TableToday].StartRow))
	check(t, err)
	if task != "Edited task" {
		t.Fatalf("edited cell = %q", task)
	}
	// The saved state offers the folder and the history entry.
	button(reviewHistory)
	if shownButton(exportHistoryRetry) {
		t.Fatal("history not recorded")
	}
	checkLayout()
	tab(1)
	button("+ 새 루틴")
	write(0, "Routine")
	click("사용")
	click("저장")
	wait("disabled routine", func() bool { rules, _ := s.RoutineRules(); return len(rules) == 1 && !rules[0].Enabled })
	write(0, "Updated routine")
	click("저장")
	wait("updated routine", func() bool {
		rules, _ := s.RoutineRules()
		return len(rules) == 1 && rules[0].Name == "Updated routine"
	})
	tab(2)
	button("업무 추가")
	write(0, "Second task")
	write(3, "Details")
	click("업무 추가")
	wait("task notes", func() bool { items, _ := s.OneOffs(); return len(items) == 2 && items[0].Note == "Details" })
	tab(linksTab)
	button("AI 초안 작성")
	checkLayout()
	for _, name := range []string{"워처 실행", "첨부파일 저장", "Flow 게시"} {
		if enabled(button(name)) {
			t.Fatal("online action enabled", name)
		}
	}
	write(0, "회의")
	write(2, "안건을 검토합니다.")
	click("AI 초안 작성")
	wait("offline assist", func() bool {
		var buf [1024]uint16
		send(controls("Edit")[2], co.WM_GETTEXT, uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])))
		return strings.Contains(windows.UTF16ToString(buf[:]), "후속 조치")
	})
	click("관리 파일 (S3)")
	checkLayout()
	write(0, "테스트 문서")
	write(1, record.CompanyPath)
	write(2, "files/test.xlsx")
	click("저장")
	wait("managed file", func() bool {
		files, err := s.ListManagedFiles()
		return err == nil && len(files) == 1 && files[0].LocalPath == record.CompanyPath
	})
	click("활동 로그")
	checkLayout()
	click("새로고침")
	checkFlow()
	tab(historyTab)
	button("폴더 열기")
	button(historyOpenDay)
	click(historySaved)
	checkLayout()
	tab(settingsTab)
	click("템플릿")
	button("검사")
	click("AI")
	edits, combos := controls("Edit"), controls("ComboBox")
	if len(edits) != 3 || len(combos) != 1 {
		t.Fatal("AI fields")
	}
	style, err := edits[0].Style()
	check(t, err)
	if style&co.WS(co.ES_READONLY) == 0 {
		t.Fatal("model field is editable")
	}
	selectProvider := func(i int) {
		t.Helper()
		combo := controls("ComboBox")[0]
		id, err := combo.GetDlgCtrlID()
		check(t, err)
		send(combo, co.CB_SETCURSEL, uintptr(i), 0)
		send(main, co.WM_COMMAND, uintptr(co.CBN_SELCHANGE)<<16|uintptr(id), uintptr(combo))
		var buf [128]uint16
		send(controls("Edit")[0], co.WM_GETTEXT, uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])))
		if got := windows.UTF16ToString(buf[:]); got != aiProviders[i].modelLabel() {
			t.Fatalf("provider %d displayed %q", i, got)
		}
	}
	write(1, "synthetic-openai")
	write(2, "synthetic-gemini")
	selectProvider(1)
	click("동기화")
	checkSyncTab := func() {
		t.Helper()
		edits := controls("Edit")
		if len(edits) != 4 {
			t.Fatal("sync fields")
		}
		style, err := edits[2].Style()
		check(t, err)
		if style&co.WS(co.ES_PASSWORD) == 0 {
			t.Fatal("unmasked password")
		}
		for _, name := range []string{"로그인 및 동기화", "연결 확인", "로그아웃", "지금 동기화", "템플릿 업로드", "DB 백업 업로드", "서버에서 전체 복구"} {
			if enabled(button(name)) {
				t.Fatal("network action enabled in isolated mode")
			}
		}
		checkLayout()
	}
	checkSyncTab()
	click("연동")
	checkLayout()
	style, err = controls("Edit")[2].Style()
	check(t, err)
	if style&co.WS(co.ES_PASSWORD) == 0 {
		t.Fatal("unmasked Flow key")
	}
	write(2, "synthetic-flow")
	click("저장") // Avoid leaving a dirty form during the navigation checks.
	wait("saved credentials", func() bool { return hasStatus(settingsSaved) })
	check(t, main.PostMessage(co.WM_SYSCOMMAND, 0xf030, 0))
	wait("maximize", main.IsZoomed)
	time.Sleep(200 * time.Millisecond)
	checkLayout()
	checkFlow()
	tab(settingsTab)
	click("동기화")
	checkSyncTab()
	tab(linksTab)
	checkLayout()
	click("관리 파일 (S3)")
	checkLayout()
	click("시그널 · Flow")
	checkLayout()
	tab(settingsTab)
	check(t, main.PostMessage(co.WM_SYSCOMMAND, 0xf120, 0))
	wait("restore", func() bool { return !main.IsZoomed() })
	// Test an exact target client area independently of the taskbar height.
	if main.GetDpiForWindow() == 96 {
		outer, err := main.GetWindowRect()
		check(t, err)
		client, err := main.GetClientRect()
		check(t, err)
		size := win.SIZE{Cx: outer.Right - outer.Left, Cy: outer.Bottom - outer.Top}
		resize := func(sz win.SIZE) {
			check(t, main.SetWindowPos(0, win.POINT{}, sz, co.SWP_NOACTIVATE|co.SWP_NOZORDER|co.SWP_NOMOVE|co.SWP_NOSENDCHANGING))
			time.Sleep(150 * time.Millisecond)
		}
		resize(win.SIZE{Cx: size.Cx + 1920 - client.Right, Cy: size.Cy + 1009 - client.Bottom})
		checkLayout()
		if r, _ := main.GetClientRect(); r.Right != 1920 || r.Bottom != 1009 {
			t.Fatal("target size", r)
		}
		checkFlow()
		tab(settingsTab)
		click("연동")
		checkLayout()
		tab(linksTab)
		checkLayout()
		click("관리 파일 (S3)")
		checkLayout()
		click("활동 로그")
		checkLayout()
		tab(settingsTab)
		resize(size)
	}
	click("업데이트")
	button("업데이트 확인")
	click("일반")
	// Close to tray is off by default; this click turns it on.
	click("닫을 때 트레이로 보내기")
	// Simulate a pull committed while the form still shows old values.
	check(t, os.WriteFile(filepath.Join(dir, "synced.md"), []byte("# Synced"), 0600))
	check(t, s.UpdateSettings(func(v *domain.AppSettings) {
		v.AuthorName, v.HireDate = "synced", "2020-01-02"
		v.PersonalTemplatePath = filepath.Join(dir, "synced.md")
	}))
	click("저장")
	wait("settings", func() bool {
		settings, err := s.Settings()
		return err == nil && settings.CloseToTray && settings.StartHiddenInTray && !settings.StartupInitialized &&
			settings.AuthorName == "synced" && settings.HireDate == "2020-01-02" &&
			settings.PersonalTemplatePath == filepath.Join(dir, "synced.md") &&
			settings.AIProvider == "gemini" && settings.AIModel == "gemini-4-hydrogen"
	})
	flowKey, err := (platform.Credentials{Store: s}).Load("flow_api_key")
	check(t, err)
	if string(flowKey) != "synthetic-flow" {
		t.Fatal("incorrect saved Flow key")
	}
	clear(flowKey)
	// Switch twice after saving, leaving both password fields empty.
	for _, i := range []int{0, 1} {
		click("AI")
		if int(send(controls("ComboBox")[0], co.CB_GETCURSEL, 0, 0)) != 1-i {
			t.Fatal("saved provider not selected")
		}
		selectProvider(i)
		click("저장")
		option := aiProviders[i]
		wait("saved provider switch", func() bool {
			settings, err := s.Settings()
			return err == nil && settings.AIProvider == option.id
		})
		key, err := (platform.Credentials{Store: s}).Load(option.key)
		check(t, err)
		if string(key) != "synthetic-"+option.id {
			t.Fatal("saved key changed during provider switch")
		}
		clear(key)
	}
	// Verify the freshly rebuilt tab, including a saved notice in the footer.
	for _, tc := range []struct{ tab, action string }{{"일반", "닫을 때 트레이로 보내기"}, {"템플릿", "검사"}, {"AI", "지우기"}, {"동기화", "연결 확인"}, {"업데이트", "업데이트 확인"}, {"연동", "지우기"}} {
		click(tc.tab)
		old := button("저장")
		click("저장")
		wait("settings reload", func() bool { return old != button("저장") && hasStatus(settingsSaved) })
		button(tc.action)
		checkLayout()
		if tc.tab == "AI" && len(controls("Edit")) != 3 {
			t.Fatal("lost AI tab")
		}
	}
	keyField := controls("Edit")[2]
	if send(keyField, co.WM_GETTEXTLENGTH, 0, 0) != 0 || send(keyField, co.EM_GETPASSWORDCHAR, 0, 0) != '●' || !hasStatus("● 저장됨 (14자)") {
		t.Fatal("missing or editable stored key preview")
	}
	click("지우기")
	if !hasStatus("● 삭제 예정") {
		t.Fatal("deletion not staged")
	}
	click("취소")
	if !hasStatus("● 저장됨 (14자)") || hasStatus(settingsSaved) {
		t.Fatal("cancel did not restore saved state")
	}
	write(2, "교체-테스트")
	click("저장")
	checkKey := func(want string) {
		t.Helper()
		b, err := (platform.Credentials{Store: s}).Load(platform.FlowToken)
		defer clear(b)
		check(t, err)
		if string(b) != want {
			t.Fatal("unexpected Flow credential")
		}
	}
	checkKey("교체-테스트")
	if !hasStatus("● 저장됨 (6자)") {
		t.Fatal("stored length is not rune count")
	}
	click("지우기")
	checkKey("교체-테스트")
	click("저장")
	// The page rebuilds after the save; wait for the refreshed key preview.
	wait("explicit deletion", func() bool { return hasStatus("○ 미등록") })
	if _, err := s.Secret(platform.FlowToken); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("explicit deletion failed", err)
	}
	// Signals share the silent popup but provide a separate dismiss action.
	for _, status := range []string{"done", "dismissed"} {
		sig := domain.Signal{ID: status, DedupeKey: status, Title: "새 공지", SignalType: "watcher_match", DeliverAt: time.Now().Add(-time.Second)}
		_, _, err := s.UpsertSignalAndMaterialize(sig)
		check(t, err)
		check(t, main.PostMessage(co.WM_TIMECHANGE, 0, 0))
		var popup win.HWND
		wait("signal popup", func() bool {
			popup, _ = win.FindWindow(win.ClassNameStr(cls+"Alarm"), "")
			return popup != 0 && popup.IsWindowVisible()
		})
		dpi := popup.GetDpiForWindow()
		x := popupBtnX + 31
		if status == "dismissed" {
			x += 4 * 70
		}
		check(t, popup.PostMessage(co.WM_LBUTTONUP, 0, win.LPARAM(((120*dpi/96)<<16)|(x*dpi/96))))
		wait("signal result", func() bool {
			stored, err := s.GetSignal(sig.ID)
			return err == nil && stored.Status == status && !popup.IsWindowVisible()
		})
	}
	// A wall-clock change and a resume both replan independent alarms.
	for j, delay := range []time.Duration{10 * time.Minute, 30 * time.Minute} {
		now := time.Now().Add(-time.Second)
		id, err := s.AddOneOff("Alarm", "", now, now, true)
		check(t, err)
		if j == 0 {
			check(t, main.PostMessage(co.WM_TIMECHANGE, 0, 0))
		} else {
			check(t, main.PostMessage(co.WM_POWERBROADCAST, 0x12, 0))
		}
		var popup win.HWND
		wait("alarm after reconciliation", func() bool {
			popup, _ = win.FindWindow(win.ClassNameStr(cls+"Alarm"), "")
			return popup != 0 && popup.IsWindowVisible()
		})
		dpi := popup.GetDpiForWindow()
		start := time.Now()
		x, y := popupBtnX+(j+1)*popupStep+popupBtnW/2, popupBtnY+popupBtnH/2
		check(t, popup.PostMessage(co.WM_LBUTTONUP, 0, win.LPARAM(((y*dpi/96)<<16)|(x*dpi/96))))
		wait("snooze duration", func() bool {
			i, err := s.Item(id)
			return err == nil && i.Status == domain.Snoozed && i.SnoozedUntil.Sub(start) >= delay-time.Second && i.SnoozedUntil.Sub(start) < delay+3*time.Second
		})
	}
	wait("backup", func() bool { files, _ := filepath.Glob(filepath.Join(dir, "backups", "*.db")); return len(files) == 1 })
}
