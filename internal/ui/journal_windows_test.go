package ui

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"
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
