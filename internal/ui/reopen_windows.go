package ui

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"sinsulhardworker/internal/ai"
	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/report/dual"
)

// reopenDraft reads a saved export back into an editable draft. edited tells
// whether the workbook changed after the app wrote it.
func (a *app) reopenDraft(r domain.ReportExportRecord) (d *dual.DualDraft, edited bool, err error) {
	paths := domain.PathsFor(a.DataDir)
	read := func(path, missing string) ([]byte, error) {
		if path == "" {
			return nil, ko(missing)
		}
		b, err := os.ReadFile(paths.ResolveLocal(path))
		if errors.Is(err, os.ErrNotExist) {
			return nil, ko(missing)
		}
		if err != nil {
			return nil, step(reopenFailed, err)
		}
		return b, nil
	}
	workbook, err := read(r.CompanyPath, reopenNoCompany)
	if err != nil {
		return nil, false, err
	}
	personal, err := read(r.PersonalPath, reopenNoPersonal)
	if err != nil {
		return nil, false, err
	}
	day, err := time.ParseInLocation(time.DateOnly, r.WorkDate, time.Local)
	if err != nil {
		return nil, false, step(reopenFailed, err)
	}
	note, err := a.store.DailyNote(r.WorkDate)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, false, step("메모를 불러오지 못했습니다.", err)
	}
	history, err := a.store.History(day)
	if err != nil {
		return nil, false, step("완료 기록을 불러오지 못했습니다.", err)
	}
	in := dual.Saved{Date: day, Author: a.settings.AuthorName, Personal: string(personal), Workbook: workbook,
		ColumnDMode: a.settings.CompanyTodayColDMode, RawNotes: note.RawText}
	for _, j := range history {
		in.Items = append(in.Items, ai.WorkItem{Title: j.Title, Status: "done", Note: j.Note})
	}
	if d, err = dual.Reopen(in); err != nil {
		return nil, false, step(reopenFailed, err)
	}
	hash := sha256.Sum256(workbook)
	return d, r.CompanySHA256 != "" && !strings.EqualFold(hex.EncodeToString(hash[:]), r.CompanySHA256), nil
}

// reopen shows a saved export on the review page, ready to edit and save as
// a new pair of files.
func (a *app) reopen(r domain.ReportExportRecord) {
	if a.keyMissing || a.busy || !a.flush() {
		return
	}
	if f := a.review; f != nil {
		if f.unrecorded != nil || f.modified && f.exportID == r.UID {
			// Unfinished work on these files continues where it was left.
			a.navigate(reviewTab)
			return
		}
	}
	if a.draft != nil && (a.review == nil || a.review.reviewStep() != 3) && !a.confirm("검토 중인 초안을 저장한 일지로 바꿀까요?") {
		return
	}
	d, edited, err := a.reopenDraft(r)
	if err != nil {
		a.warn(err)
		return
	}
	a.discard(reviewTab)
	a.review, a.draft = nil, d
	a.navigate(reviewTab)
	if a.review == nil {
		return
	}
	a.review.exported(dual.ExportResult{ExportID: r.UID, WorkDate: r.WorkDate, GeneratedAt: r.CreatedAt, Dir: filepath.Dir(r.CompanyPath),
		PersonalPath: r.PersonalPath, CompanyPath: r.CompanyPath})
	if edited {
		a.message(reopenedEdited)
	} else {
		a.message(reopened)
	}
}
