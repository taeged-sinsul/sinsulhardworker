package ui

import (
	"context"
	"errors"
	"fmt"
	"time"

	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/report/dual"
	"sinsulhardworker/internal/store/sqlite"
)

// importJournals adds hand-written journals to the reports folder and the
// history, then archives them when automatic S3 upload is on.
func (p *page) importJournals() {
	if p.keyMissing || p.busy {
		return
	}
	source := p.pickFile(historyImport, "", "일지 압축 파일 또는 마크다운 (*.zip;*.md)", "*.zip;*.md")
	if source == "" {
		return
	}
	root := domain.PathsFor(p.DataDir).ReportsDir()
	upload := !p.Isolated && p.settings.AutoUploadS3 && p.Engine != nil && p.Engine.LoggedIn()
	p.busy = true
	p.busyChanged()
	p.progress("지난 일지 가져오는 중…")
	p.background(func() func() {
		ctx, cancel := context.WithTimeout(p.ctx, 10*time.Minute)
		defer cancel()
		res, err := dual.ImportJournals(root, source)
		if res == nil {
			res = &dual.ImportResult{}
		}
		sent := 0
		for _, r := range res.Imported {
			if saveErr := recordImport(ctx, p.store, r); saveErr != nil {
				err = errors.Join(err, saveErr)
				break
			}
		}
		if upload && err == nil {
			for _, r := range res.Imported {
				out, uploadErr := p.Engine.ArchiveDailyExports(ctx, r.WorkDate, r.PersonalPath, "")
				if uploadErr != nil || out.Skipped {
					break // offline or signed out: the rest would fail too
				}
				sent++
			}
		}
		return func() {
			p.busy = false
			p.busyChanged()
			if len(res.Imported) > 0 {
				p.triggerSync()
			}
			if h := p.pages[historyTab]; h != nil && p.tab == historyTab && h.refresh != nil {
				h.refresh()
			}
			if errors.Is(err, dual.ErrNoJournals) {
				p.caution(ko("날짜 이름의 일지가 없습니다. 파일 이름이 2026-01-31.md 형식인지 확인해 주세요."))
				return
			}
			if err != nil {
				p.warn(step("지난 일지를 모두 가져오지 못했습니다.", err))
				return
			}
			msg := importSummary(len(res.Imported), len(res.Skipped), sent, upload)
			if len(res.Skipped) > 0 || upload && sent < len(res.Imported) {
				p.caution(ko(msg))
			} else {
				p.success(msg)
			}
		}
	})
}

// recordImport adds an imported journal to the history once. A row synced from
// another device has no local paths yet, so point it at the imported file.
func recordImport(ctx context.Context, store *sqlite.Store, r dual.ExportResult) error {
	rows, err := store.ReportExports(r.WorkDate)
	if err != nil {
		return err
	}
	for _, v := range rows {
		if v.UID == r.ExportID && v.PersonalPath == "" {
			id := v.ID
			v = exportRecord(r)
			v.ID = id
			_, err = store.SaveReportExportRecord(v)
			return err
		}
	}
	_, err = store.SaveReportExportRecordOnce(ctx, exportRecord(r))
	return err
}

func importSummary(imported, skipped, sent int, upload bool) string {
	msg := fmt.Sprintf(historyImported, imported)
	if skipped > 0 {
		msg += fmt.Sprintf(historySkipped, skipped)
	}
	if upload && sent > 0 {
		msg += fmt.Sprintf(historyArchived, sent)
	}
	if upload && sent < imported {
		msg += fmt.Sprintf(historyUnsent, imported-sent)
	}
	return msg
}
