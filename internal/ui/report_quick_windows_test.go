package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rodrigocfd/windigo/co"
	"github.com/xuri/excelize/v2"
	"sinsulhardworker/internal/ai"
	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/report/dual"
	"sinsulhardworker/internal/report/xlsx"
)

// Complete the AI / UI handoff and any subsequent activity log worker.
func finishReport(a *app) {
	a.workers.Wait()
	a.drain()
	a.workers.Wait()
	a.drain()
}

func TestQuickSavePairFromMemo(t *testing.T) {
	store, settings, dir := setupReport(t)
	a := headlessApp(t, store, settings, dir, true)
	a.day = time.Date(2026, 12, 15, 17, 0, 0, 0, time.Local)
	date := a.day.Format(time.DateOnly)
	// Dismissed and pending alarms are neither accomplishments nor plans.
	for _, alarm := range []bool{true, false} {
		_, err := store.AddOneOff("예정 알림", "", a.day, a.day.Add(time.Hour), alarm)
		check(t, err)
	}
	a.navigate(0)
	a.note.set("1. 회의록 발송\n2) 현황 정리\n~ 병원 예약")
	a.note.change()
	asked := 0
	a.dialog = func(string, co.MB) co.ID { asked++; return co.ID_CANCEL }
	a.generateAndSave()
	a.generateAndSave() // a queued double click before the worker completes
	finishReport(a)
	records, err := store.ReportExports(date)
	check(t, err)
	if len(records) != 1 || asked != 0 || a.tab != reviewTab || a.review == nil || a.review.reviewStep() != 3 || a.busy {
		t.Fatalf("quick save failed: records=%d asked=%d status=%s", len(records), asked, a.status)
	}
	r := records[0]
	if filepath.Base(r.PersonalPath) != date+".md" || a.review.companyFile != filepath.Base(r.CompanyPath) {
		t.Fatal("incorrect export date or filenames", r)
	}
	md, err := os.ReadFile(r.PersonalPath)
	check(t, err)
	if !strings.Contains(string(md), "회의록 발송") || !strings.Contains(string(md), "병원 예약") || strings.Contains(string(md), "예정 알림") {
		t.Fatalf("personal journal: %s", md)
	}
	book, err := excelize.OpenFile(r.CompanyPath)
	check(t, err)
	defer book.Close()
	m := xlsx.DefaultMapping()
	for address, want := range map[string]string{"C7": "회의록 발송", "C8": "현황 정리", "C9": "", "C18": ""} {
		got, err := book.GetCellValue(m.Sheet, address)
		check(t, err)
		if got != want {
			t.Fatalf("%s = %q, want %q", address, got, want)
		}
	}
	checkControlBounds(t, a.review.page)
	a.navigate(0)
	a.generateAndSave()
	finishReport(a)
	records, err = store.ReportExports(date)
	check(t, err)
	if len(records) != 1 || asked != 1 || a.review.reviewStep() != 2 || a.statusTone == toneBusy {
		t.Fatalf("duplicate quick save: %d records, %d prompts, %s", len(records), asked, a.status)
	}
}

func TestQuickSavePreservesNewerMemoAndManualPreview(t *testing.T) {
	store, settings, dir := setupReport(t)
	a := headlessApp(t, store, settings, dir, true)
	a.navigate(0)
	a.note.set("오전 작업")
	a.note.change()
	a.generateAndSave()
	a.workers.Wait() // result queued but not yet applied
	a.note.set("오전 작업\n오후 작업")
	a.note.change()
	a.drain()
	if a.tab != 0 || a.draft != nil || a.busy || a.statusTone != toneWarn {
		t.Fatal("stale draft published", a.status)
	}
	a.generate()
	finishReport(a)
	if a.tab != reviewTab || a.review.reviewStep() != 2 || len(a.draft.Company.Today) != 2 {
		t.Fatal("manual preview missing", a.status)
	}
	records, err := store.ReportExports(a.day.Format(time.DateOnly))
	check(t, err)
	if len(records) != 0 {
		t.Fatal("preview or stale generation wrote files")
	}
}

func TestQuickSaveNeedsExplicitReview(t *testing.T) {
	store, settings, dir := setupReport(t)
	a := headlessApp(t, store, settings, dir, true)
	a.navigate(0)
	a.note.set(strings.Repeat("업무 내용\n", 9))
	a.note.change()
	a.generateAndSave()
	finishReport(a)
	if a.tab != reviewTab || a.review.reviewStep() != 2 || a.statusTone != toneWarn {
		t.Fatal("overflow must not silently drop rows", a.status)
	}
	records, err := store.ReportExports(a.day.Format(time.DateOnly))
	check(t, err)
	if len(records) != 0 {
		t.Fatal("unsafe quick save")
	}
	for _, d := range []*dual.DualDraft{
		{},
		{Company: ai.CompanyReport{Today: []ai.ReportRow{{Task: "업무"}}}, Leaks: []ai.Leak{{Severity: "medium"}}},
	} {
		if quickSaveHold(d) == "" {
			t.Fatal("empty or potentially private company report bypassed review")
		}
	}
}

func TestQuickSaveNeedsTemplate(t *testing.T) {
	store, settings, dir := setupReport(t)
	settings.CompanyTemplatePath = ""
	a := headlessApp(t, store, settings, dir, true)
	check(t, store.SaveDailyNote(domain.DailyNote{Date: a.day.Format(time.DateOnly), RawText: "회의"}))
	a.navigate(0)
	a.generateAndSave()
	if a.busy || a.tab != settingsTab || a.pages[settingsTab].active != 2 {
		t.Fatal("missing template must open template settings", a.status)
	}
}

func TestQuickSaveDoesNotStealAnotherPage(t *testing.T) {
	store, settings, dir := setupReport(t)
	a := headlessApp(t, store, settings, dir, true)
	date := a.day.Format(time.DateOnly)
	check(t, store.SaveDailyNote(domain.DailyNote{Date: date, RawText: "회의록 공유"}))
	a.navigate(0)
	a.generateAndSave()
	a.navigate(historyTab)
	finishReport(a)
	records, err := store.ReportExports(date)
	check(t, err)
	if a.tab != historyTab || len(records) != 1 || a.review == nil || a.review.reviewStep() != 3 {
		t.Fatal("save interrupted by navigation", a.status)
	}
	a.navigate(reviewTab)
	checkControlBounds(t, a.review.page)
}
