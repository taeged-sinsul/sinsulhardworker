package ui

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"
	"sinsulhardworker/internal/ai"
	"sinsulhardworker/internal/domain"
	syncengine "sinsulhardworker/internal/sync"
)

// The memo card shows a finished journal for days without a memo.
func TestJournalPageShowsSavedJournal(t *testing.T) {
	store, settings, dir := setupReport(t)
	const written, both = "2026-12-14", "2026-12-15"
	for _, day := range []string{written, both, "2026-12-17"} {
		r := domain.ReportExportRecord{WorkDate: day, PersonalSHA256: "x", CompanySHA256: "y", CreatedAt: time.Now()}
		if day != "2026-12-17" { // synced from another PC, file not here
			r.PersonalPath = filepath.Join(dir, day+".md")
			check(t, os.WriteFile(r.PersonalPath, []byte("# "+day), 0600))
		}
		_, err := store.SaveReportExportRecord(r)
		check(t, err)
	}
	check(t, store.SaveDailyNote(domain.DailyNote{Date: both, RawText: "memo"}))
	a := headlessApp(t, store, settings, dir, true)
	a.navigate(0)
	p := a.pages[0]
	var date, view, toggle *control
	for _, c := range p.controls {
		switch {
		case c.text() == journalView:
			toggle = c
		case c.normalize != nil && c.submit != nil && date == nil:
			date = c
		case c.bare && c != p.note:
			view = c
		}
	}
	open := func(day string, journal, memo bool) {
		t.Helper()
		date.set(day)
		date.submit()
		if a.day.Format(time.DateOnly) != day || date.text() != day {
			t.Fatal("did not open", day, a.day, a.status)
		}
		if p.shown(view.item) != journal || p.shown(p.note.item) != memo {
			t.Fatal(day, "journal", p.shown(view.item), "memo", p.shown(p.note.item))
		}
	}
	open(written, true, false)
	if view.text() != "# "+written {
		t.Fatal(view.text())
	}
	toggle.click()
	if !p.shown(p.note.item) || toggle.text() != journalMemo && toggle.text() != journalView {
		t.Fatal("memo not reachable")
	}
	open(both, false, true)
	toggle.click()
	if !p.shown(view.item) || view.text() != "# "+both {
		t.Fatal("journal not reachable", view.text())
	}
	checkControlBounds(t, p)
	open("2026-12-17", false, true)
	if p.shown(toggle.item) {
		t.Fatal("offered a missing journal")
	}
	date.set("2026-13-40")
	date.submit()
	if a.day.Format(time.DateOnly) != "2026-12-17" || a.status != journalDateBad {
		t.Fatal(a.day, a.status)
	}
}

func TestReportsProgress(t *testing.T) {
	store, settings, dir := setupReport(t)
	a := headlessApp(t, store, settings, dir, true)
	a.navigate(0)
	a.reportsProgress(syncengine.ReportProgress{Total: 9})
	a.reportsProgress(syncengine.ReportProgress{Done: 4, Total: 9, Restored: 4})
	if _, label := a.syncState(); a.statusTone != toneBusy || label != "일지 받는 중 4/9" {
		t.Fatal(a.status, label)
	}
	a.message("other")
	a.reportsProgress(syncengine.ReportProgress{Done: 5, Total: 9, Restored: 5})
	if a.status != "other" {
		t.Fatal("progress hid a newer message")
	}
	a.reportsProgress(syncengine.ReportProgress{Done: 9, Total: 9, Restored: 9, Finished: true})
	if _, label := a.syncState(); a.statusTone != toneSuccess || label == "일지 받는 중 9/9" {
		t.Fatal(a.status, label)
	}
	a.reportsProgress(syncengine.ReportProgress{Total: 2})
	a.reportsProgress(syncengine.ReportProgress{Done: 1, Total: 2, Restored: 1, Finished: true, Failed: true})
	if a.statusTone != toneWarn {
		t.Fatal("interrupted download reported as success", a.status)
	}
}

func TestExportTime(t *testing.T) {
	at := time.Date(2026, 12, 31, 10, 43, 49, 0, time.Local)
	r := domain.ReportExportRecord{WorkDate: "2026-12-17", CompanySHA256: "x", CreatedAt: at}
	if got := exportTime(r); got != "2026. 12. 31. (목) 10:43" {
		t.Fatal("the saving day must be shown, not only the time", got)
	}
	placeholder := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	r = domain.ReportExportRecord{WorkDate: "2026-12-17", CreatedAt: placeholder}
	if got := exportTime(r); got != historyImportedAt {
		t.Fatal("placeholder time shown for an imported journal", got)
	}
}

// Fields below the company list share its left and right edges at any width.
func TestCompanyFieldsAlignWithList(t *testing.T) {
	store, settings, dir := setupReport(t)
	a := headlessApp(t, store, settings, dir, true)
	a.draft = exportDraft(t, store, settings)
	a.navigate(reviewTab)
	f := a.review
	for _, size := range []win.SIZE{{Cx: refW, Cy: refH}, {Cx: 1404, Cy: 761}, {Cx: 1920, Cy: 1009}} {
		check(t, a.main.SetWindowPos(0, win.POINT{}, size, co.SWP_NOMOVE|co.SWP_NOZORDER|co.SWP_NOACTIVATE))
		a.setFont()
		f.layout()
		list, first, last := f.locate(f.list.item), f.locate(f.category.item), f.locate(f.column.item)
		if first.x != list.x || last.x+last.w != list.x+list.w {
			t.Fatal(size, "list", list, "first", first, "last", last)
		}
	}
	f.table = 0
	f.draft.Company.Today = nil
	f.render(0)
	if enabled(f.remove.HWND) || rowPosition(f.row, 0) != "" {
		t.Fatal("deleting offered without a row")
	}
}

func TestMoveCompanyRows(t *testing.T) {
	store, settings, dir := setupReport(t)
	a := headlessApp(t, store, settings, dir, true)
	a.draft = exportDraft(t, store, settings)
	a.draft.Company.Today = []ai.ReportRow{{Task: "가", ColumnD: "오전"}, {Task: "나", ColumnD: "오후"}, {Task: "다"}}
	a.navigate(reviewTab)
	f := a.review
	order := func(want string) {
		t.Helper()
		var draft, list string
		for i, r := range f.draft.Company.Today {
			draft += r.Task
			list += cellText(f.list, i, 3)
		}
		if draft != want || list != want {
			t.Fatal("order", draft, list, want)
		}
		if f.list.selectedRow() != f.row || f.task.text() != f.draft.Company.Today[f.row].Task {
			t.Fatal("selection left the moved row", f.row, f.task.text())
		}
		if enabled(f.up.HWND) != (f.row > 0) || enabled(f.down.HWND) != (f.row < 2) {
			t.Fatal("move buttons at row", f.row)
		}
	}
	order("가나다")
	if cellText(f.list, 0, 2) != "오전" || cellText(f.list, 1, 2) != "오후" || cellText(f.list, 2, 2) != "–" {
		t.Fatal("time of day missing from the list")
	}
	f.move(-1) // already first
	order("가나다")
	f.move(1)
	order("나가다")
	f.move(1)
	order("나다가")
	f.move(1) // already last
	order("나다가")
	f.move(-1)
	order("나가다")

	// The saved workbook keeps the new order, and moving again needs a new save.
	f.export()
	a.workers.Wait()
	a.drain()
	records, err := store.ReportExports(a.draft.Date.Format(time.DateOnly))
	check(t, err)
	if len(records) != 1 {
		t.Fatal(a.status)
	}
	saved, _, err := a.reopenDraft(records[0])
	check(t, err)
	if rows := saved.Company.Today; len(rows) != 3 || rows[0].Task != "나" || rows[0].ColumnD != "오후" || rows[1].Task != "가" || rows[1].ColumnD != "오전" || rows[2].Task != "다" {
		t.Fatal("workbook order", rows)
	}
	f.move(1)
	if !f.modified {
		t.Fatal("moving a row of a saved report must ask for a new save")
	}

	// Issues have no time of day; the column goes and comes back.
	f.commit()
	f.table = 2
	f.draft.Company.Issues = []ai.ReportRow{{Task: "이슈"}}
	f.render(0)
	if f.list.ncols != 3 || cellText(f.list, 0, 2) != "이슈" || enabled(f.up.HWND) || enabled(f.down.HWND) {
		t.Fatal("issue columns", f.list.ncols)
	}
	f.table = 0
	f.render(0)
	order("나다가")
}
