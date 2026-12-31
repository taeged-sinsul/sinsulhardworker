package ui

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rodrigocfd/windigo/co"
	"github.com/xuri/excelize/v2"
)

// A saved report can be edited again after a restart, from the archive and
// from the journal page, and saving keeps the first files.
func TestReopenSavedReport(t *testing.T) {
	store, settings, dir := setupReport(t)
	a := headlessApp(t, store, settings, dir, true)
	a.draft = exportDraft(t, store, settings)
	day := a.draft.Date
	a.navigate(reviewTab)
	a.review.export()
	date := day.Format(time.DateOnly)
	exports, err := store.ReportExports(date)
	check(t, err)
	if len(exports) != 1 {
		t.Fatal(exports)
	}
	first := exports[0]
	before, err := os.ReadFile(first.CompanyPath)
	check(t, err)

	restart := func() {
		for tab := range a.pages {
			a.discard(tab)
		}
		a.draft, a.review = nil, nil
	}
	press := func(tab int, label string) {
		t.Helper()
		a.navigate(tab)
		for _, c := range a.pages[tab].controls {
			if c.text() == label {
				if !a.pages[tab].shown(c.item) || !enabled(c.HWND) {
					t.Fatal("not available", label)
				}
				c.click()
				return
			}
		}
		t.Fatal("no button", label)
	}
	restart()
	a.day = day
	press(0, journalEdit)
	f := a.review
	if a.tab != reviewTab || f == nil || f.reviewStep() != 3 || f.folder != first.OutputDir || f.companyFile != filepath.Base(first.CompanyPath) || a.status != reopened {
		t.Fatal("journal page did not reopen the report", a.tab, a.status)
	}

	// An edit made in Excel is loaded and announced.
	m := a.draft.Mapping
	restart()
	book, err := excelize.OpenFile(first.CompanyPath)
	check(t, err)
	check(t, book.SetCellStr(m.Sheet, "C7", "엑셀에서 고침"))
	check(t, book.Save())
	check(t, book.Close())
	excel, err := os.ReadFile(first.CompanyPath)
	check(t, err)
	if string(excel) == string(before) {
		t.Fatal("fixture unchanged")
	}
	press(historyTab, historyEdit)
	f = a.review
	if f == nil || f.draft.Company.Today[0].Task != "엑셀에서 고침" || a.status != reopenedEdited {
		t.Fatal("Excel edit not loaded", a.status)
	}

	// Unsaved edits survive opening the same report again.
	f.task.set("앱에서 고침")
	f.task.change()
	press(historyTab, historyEdit)
	if a.review != f || f.task.text() != "앱에서 고침" {
		t.Fatal("unsaved edit lost")
	}
	a.dialog = func(string, co.MB) co.ID { return co.ID_YES }
	f.export()
	exports, err = store.ReportExports(date)
	check(t, err)
	if len(exports) != 2 || exports[1].CompanyPath == first.CompanyPath {
		t.Fatal("not saved as a new file", exports)
	}
	if now, _ := os.ReadFile(first.CompanyPath); string(now) != string(excel) {
		t.Fatal("the first workbook changed")
	}

	// A missing workbook is explained instead of opening an empty report.
	restart()
	check(t, os.Remove(first.CompanyPath))
	a.reopen(first)
	if a.review != nil || a.status != reopenNoCompany {
		t.Fatal(a.status)
	}
}

func TestSavedPill(t *testing.T) {
	at := time.Date(2026, 12, 17, 10, 43, 0, 0, time.Local)
	if got := savedPill(at, at); got != "파일 2개 저장 · 10:43" {
		t.Fatal(got)
	}
	if got := savedPill(at, at.AddDate(0, 0, 14)); got != "2026. 12. 17. 10:43 저장" {
		t.Fatal(got)
	}
}
