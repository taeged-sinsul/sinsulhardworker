package ui

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/rodrigocfd/windigo/co"
	"sinsulhardworker/internal/ai"
	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/inputfmt"
	platform "sinsulhardworker/internal/platform/windows"
	"sinsulhardworker/internal/report/dual"
	"sinsulhardworker/internal/report/markdown"
	"sinsulhardworker/internal/report/xlsx"
	"sinsulhardworker/internal/store/sqlite"
)

func buildAIClient(store *sqlite.Store, s domain.AppSettings) (ai.Client, string) {
	for _, provider := range aiProviders {
		if provider.id != s.AIProvider {
			continue
		}
		label := provider.name + " (" + provider.modelLabel() + ")"
		key, err := (platform.Credentials{Store: store}).Load(provider.key)
		defer clear(key)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, label + " · API 키 없음 · 오프라인 초안"
		}
		if err != nil {
			return nil, label + " · API 키 확인 필요 · 오프라인 초안"
		}
		switch provider.id {
		case "openai":
			return &ai.OpenAI{APIKey: string(key), Model: ai.DefaultOpenAIModel}, label
		case "gemini":
			return &ai.Gemini{APIKey: string(key), Model: ai.DefaultGeminiModel}, label
		}
	}
	return nil, "AI 공급사 확인 필요 · 오프라인 초안"
}

type draftResult struct {
	*dual.DualDraft
	status string
}

// Resolve moved templates and always look for journals in the portable reports folder.
func generateDraft(ctx context.Context, store *sqlite.Store, paths domain.PortablePaths, s domain.AppSettings, day time.Time) (*draftResult, error) {
	in := dual.Input{Date: day, Author: s.AuthorName, DayCountMode: markdown.DayCountMode(s.DayCountMode), ColumnDMode: s.CompanyTodayColDMode}
	var err error
	// A synced hire date may be shorthand such as 2024.3.2.
	if hire := strings.TrimSpace(s.HireDate); hire != "" {
		day, ok := inputfmt.NormalizeDate(hire)
		if ok {
			in.HireDate, err = time.Parse(time.DateOnly, day)
		}
		if !ok || err != nil {
			return nil, ko("입사일은 YYYY-MM-DD 형식이어야 합니다. 설정에서 확인해 주세요.")
		}
	}
	if s.PersonalTemplatePath != "" {
		b, err := os.ReadFile(paths.ResolveLocal(s.PersonalTemplatePath))
		if err != nil {
			return nil, step("개인 템플릿을 읽지 못했습니다.", err)
		}
		in.PersonalTemplate = string(b)
	}
	in.CompanyTemplate, err = os.ReadFile(paths.ResolveLocal(s.CompanyTemplatePath))
	if err != nil {
		return nil, step("회사 템플릿을 읽지 못했습니다.", err)
	}
	if len(in.CompanyTemplate) == 0 {
		return nil, ko("회사 템플릿 파일이 비어 있습니다.")
	}
	if err = os.MkdirAll(paths.ReportsDir(), 0755); err != nil {
		return nil, step("보고서 폴더를 확인하지 못했습니다.", err)
	}
	in.JournalRoot = paths.ReportsDir()
	if in.LastReportDate, err = store.LatestReportDate(day.Format(time.DateOnly)); err != nil {
		return nil, step("이전 일지 기록을 확인하지 못했습니다.", err)
	}
	n, err := store.DailyNote(day.Format(time.DateOnly))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, step("메모를 불러오지 못했습니다.", err)
	}
	in.RawNotes = n.RawText
	history, err := store.History(day)
	if err != nil {
		return nil, step("완료 기록을 불러오지 못했습니다.", err)
	}
	// Use only the memo and explicit completions from earlier versions.
	// A reminder by itself says nothing about work done or planned.
	if strings.TrimSpace(in.RawNotes) == "" && len(history) == 0 {
		return nil, ko("선택한 날짜의 메모가 비어 있습니다. 오늘 한 일을 먼저 적어 주세요.")
	}
	for _, j := range history {
		in.Items = append(in.Items, ai.WorkItem{Title: j.Title, Status: "done", Note: j.Note, End: j.At.Format("15:04")})
	}
	g := dual.Generator{FallbackOffline: true}
	client, status := buildAIClient(store, s)
	g.Extractor.Client = client
	d, err := g.Generate(ctx, in)
	if err != nil {
		return nil, step("일지 초안을 만들지 못했습니다.", err)
	}
	d.Template = in.CompanyTemplate
	if client != nil {
		status += " · 개인 일지 " + sourceKO(d.PersonalSource) + " · 회사 보고서 " + sourceKO(d.CompanySource)
	}
	return &draftResult{d, status}, nil
}

func (a *app) generate()        { a.startReport(false) }
func (a *app) generateAndSave() { a.startReport(true) }

// startReport uses the same draft, template validation and export path for
// both actions. Quick save only pauses for a decision if data could be lost.
func (a *app) startReport(save bool) {
	if a.keyMissing || a.busy || !a.flush() {
		return
	}
	epoch, provider := a.keyEpoch, a.settings.AIProvider
	s, day := a.settings, a.day
	if a.Isolated {
		s.AIProvider = ""
	}
	if a.tab == reviewTab {
		day = a.draft.Date
	}
	if s.CompanyTemplatePath == "" {
		msg := ko("회사 양식을 선택해 주세요.")
		if a.unsavedCompanyTemplate() {
			// Picked on the settings page but never saved.
			msg = ko(templateUnsavedHint)
		}
		a.warn(msg)
		a.navigate(settingsTab)
		if p := a.pages[settingsTab]; p != nil && a.tab == settingsTab {
			p.selectGroup(1)
		}
		return
	}
	if a.review != nil && a.review.unrecorded != nil {
		// Retry the existing files instead of creating another pair.
		a.navigate(reviewTab)
		if a.tab == reviewTab {
			a.review.retryHistory()
		}
		return
	}
	if a.draft != nil && (a.review == nil || a.review.reviewStep() != 3) && !a.confirm("검토 중인 초안을 새 초안으로 바꿀까요?") {
		return
	}

	// The memo stays editable during the two AI calls. Capture what the
	// user clicked on and never publish a stale or different day's result.
	origin := a.tab
	date := day.Format(time.DateOnly)
	before, err := a.store.DailyNote(date)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		a.warn(step("메모를 불러오지 못했습니다.", err))
		return
	}
	previous := a.review
	var revision int
	if previous != nil {
		revision = previous.revision
	}
	a.busy = true
	a.busyChanged()
	if save {
		a.progress("일지 작성 중…")
	} else {
		a.progress("미리보기 준비 중…")
	}
	a.background(func() func() {
		d, err := generateDraft(a.ctx, a.store, domain.PathsFor(a.DataDir), s, day)
		return func() {
			a.busy = false
			a.busyChanged()
			if a.keyMissing || epoch != a.keyEpoch || provider != a.settings.AIProvider {
				return
			}
			if err != nil {
				a.warn(err)
				return
			}
			if !a.flush() {
				return
			}
			after, err := a.store.DailyNote(date)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				a.warn(step("메모를 다시 확인하지 못했습니다.", err))
				return
			}
			if (origin != reviewTab && a.day.Format(time.DateOnly) != date) ||
				a.settings.CompanyTemplatePath != s.CompanyTemplatePath || a.settings.PersonalTemplatePath != s.PersonalTemplatePath ||
				a.settings.PocketBaseEmail != s.PocketBaseEmail || a.settings.PocketBaseURL != s.PocketBaseURL ||
				previous != a.review || (previous != nil && previous.revision != revision) ||
				before.Revision != after.Revision || before.RawText != after.RawText {
				a.caution(ko("날짜나 내용이 바뀌어 일지 생성을 중단했습니다. 메모를 확인하고 다시 시도해 주세요."))
				return
			}
			a.discard(reviewTab)
			a.review = nil
			a.draft = d.DualDraft
			// A slow provider must not steal a different tab or discard an
			// unsaved form. Build the review in the background in that case.
			if a.tab == origin || a.tab == reviewTab {
				a.navigate(reviewTab)
			} else {
				p := &page{app: a}
				a.pages[reviewTab] = p
				p.reviewPage()
				p.layout()
				if a.tab == 0 {
					a.pages[0].reshow()
				}
			}
			if !save {
				if a.tab == reviewTab {
					a.message(d.status)
				} else {
					a.message("미리보기가 준비되었습니다. 메모 화면에서 [최근 일지]를 누르세요.")
				}
				return
			}
			if msg := quickSaveHold(d.DualDraft); msg != "" {
				if a.tab != reviewTab {
					msg += " 메모 화면에서 [최근 일지]를 누르세요."
				}
				a.caution(ko(msg))
				return
			}
			a.review.export()
		}
	})
}

// These cases need a human edit or explicit consent before files can be
// saved, especially when automatic S3 archiving is enabled.
func quickSaveHold(d *dual.DualDraft) string {
	if d.Blocking() || len(d.Leaks) > 0 {
		return "회사 보고서에 개인 메모로 보이는 내용이 있습니다. 확인 후 저장해 주세요."
	}
	if d.NeedsDecisionReview() {
		return "완료 여부와 누락된 업무를 확인해 주세요."
	}
	for key, count := range d.Counters {
		if key != "misc" && count.Used > count.Capacity {
			return "회사 양식의 행 수를 넘었습니다. 내용을 줄이거나 검토 후 저장해 주세요."
		}
	}
	for _, rows := range [][]ai.ReportRow{d.Company.Today, d.Company.Tomorrow, d.Company.Issues} {
		for _, row := range rows {
			if strings.TrimSpace(row.Task) != "" {
				return ""
			}
		}
	}
	return "회사 보고서에 업무가 없습니다. 업무 내용을 확인한 뒤 저장해 주세요."
}

type reviewForm struct {
	*page
	revision                                                                                      int
	personalFile, companyFile                                                                     string
	md, list, category, project, column, task, note, misc, findings, open, save, remove, up, down *control
	sections                                                                                      []*control
	table, row                                                                                    int
	columnTitle                                                                                   string // 시간대 or 상태, as the template uses the column
	folder                                                                                        string
	exportID                                                                                      string // the saved export on screen
	loading                                                                                       bool
	modified                                                                                      bool               // edits since publishing, including during a history retry
	savedAt                                                                                       time.Time          // last export, zero before
	unrecorded                                                                                    *dual.ExportResult // published files not yet in history
	exportRoot                                                                                    string             // output root of unrecorded
	findingRows                                                                                   []reviewFinding
}

var sectionNames = []string{"오늘", "내일", "이슈", "기타"}
var sectionKeys = []string{"today", "tomorrow", "issues", "misc"}

// savedPill adds the day once the files are not from today.
func savedPill(at, now time.Time) string {
	if at.Format(time.DateOnly) == now.Format(time.DateOnly) {
		return "파일 2개 저장 · " + at.Format("15:04")
	}
	return at.Format("2006. 1. 2. 15:04") + " 저장"
}

// reviewStep is the active step: 검토 until the report is saved and
// recorded in history, then 저장.
func (f *reviewForm) reviewStep() int {
	if f.savedAt.IsZero() || f.unrecorded != nil || f.modified {
		return 2
	}
	return 3
}

func (p *page) reviewPage() {
	f := &reviewForm{page: p, row: -1}
	p.review = f
	d := p.draft
	p.cols = []span{{contentL, 620}, {636, contentR}}
	p.yb = 200
	whole := span{contentL, contentR}
	p.with(anchorLeft, whole, func() {
		p.dynamic(248, 22, 340, 34, fontPage, ink, 0, func() string {
			label := "일지 미리보기"
			if f.reviewStep() == 3 {
				label = "일지 저장 완료"
			} else if f.unrecorded != nil {
				label = "이력 기록 대기"
			} else if f.modified {
				label = "일지 수정 중"
			}
			return dayLabel(d.Date) + "  " + label
		})
		p.pillArt(596, 27, 172, false, func() string {
			switch {
			case f.unrecorded != nil:
				return "파일 저장됨 · 이력 대기"
			case f.reviewStep() == 3:
				return savedPill(f.savedAt, time.Now())
			case d.Blocking():
				return reviewBlocking
			case f.modified:
				return "변경 사항 저장 전"
			}
			return "초안 · 저장 전"
		}, func() tone {
			if f.reviewStep() == 3 {
				return toneSuccess
			}
			if f.unrecorded != nil || d.Blocking() || f.modified {
				return toneWarn
			}
			return toneInfo
		})
	})
	p.with(anchorRight, whole, func() {
		p.ghost(776, 22, 108, "메모로 이동", func() { f.commit(); p.switchDay(d.Date); p.navigate(0) })
		p.button(892, 22, 104, "다시 생성", false, p.generate)
		f.save = p.button(1004, 22, 132, "두 파일 저장", true, f.export)
		f.save.busyFn = func() bool { return p.busy }
	})

	// Personal journal.
	p.card(248, 76, 372, 456)
	p.title(268, 90, 180, "개인 일지")

	p.line(249, 122, 370)
	f.md = p.notepad(258, 128, 352, 394, d.PersonalMarkdown)
	f.md.change = func() {
		d.PersonalMarkdown = f.md.text()
		f.markModified()
	}

	// Company report.
	p.card(636, 76, 500, 456)
	p.title(656, 90, 240, "회사 제출용")
	p.toned(836, 90, 280, 22, fontCaption, co.DT_RIGHT, func() string {
		if d.Blocking() {
			return reviewBlocking
		}
		return rowUsage(d.Counters[sectionKeys[f.table]])
	}, func() int {
		if d.Blocking() {
			return red
		}
		if c := d.Counters[sectionKeys[f.table]]; c.Used > c.Capacity {
			return warnInk
		}
		return muted
	})
	f.sections = p.tabBar(656, 116, 460, sectionNames, []int{100, 100, 100, 100}, func(i int) {
		f.commit()
		f.table = i
		f.render(0)
		p.show(p.active)
	})
	p.group = 1
	f.columnTitle = "시간대"
	if d.Mapping.ColumnDMode == "status" {
		f.columnTitle = "상태"
	}
	headers, widths := f.listColumns()
	f.list = p.list(656, 162, 460, 112, headers, widths...)
	f.list.empty = "행이 없습니다. [+ 행 추가]로 추가하세요"
	// Row actions sit under the list they change, above the row's fields.
	p.button(656, 282, 104, "+ 행 추가", false, func() {
		f.commit()
		rows := f.rows()
		*rows = append(*rows, ai.ReportRow{})
		f.markModified()
		f.render(len(*rows) - 1)
		f.task.SetFocus()
	})
	f.up = p.button(768, 282, 52, "위로", false, func() { f.move(-1) })
	f.down = p.button(826, 282, 60, "아래로", false, func() { f.move(1) })
	f.remove = p.danger(894, 282, 84, "행 삭제", func() {
		rows := f.rows()
		if f.row >= 0 {
			*rows = slices.Delete(*rows, f.row, f.row+1)
			f.markModified()
			f.render(max(0, f.row-1))
		}
	})
	p.right(func() {
		p.dynamic(982, 282, 134, fieldH, fontCaption, muted, co.DT_RIGHT, func() string {
			return rowPosition(f.row, len(*f.rows()))
		})
	})
	p.text(656, 324, 460, 20, "업무 내용", fontBody, labelInk)
	f.task = p.edit(656, 346, 460, 44, "").cue(cueTask)
	p.inner(656, 1116, func() {
		vals := d.Enums[ai.EnumColumnD]
		if len(vals) == 0 {
			vals = []string{"오전", "오후", "종일"}
			if d.Mapping.ColumnDMode == "status" {
				vals = []string{"예정", "진행 중", "완료", "보류"}
			}
		}
		p.text(656, 396, 140, 20, "업무 구분", fontBody, labelInk)
		p.text(808, 396, 176, 20, "프로젝트", fontBody, labelInk)
		p.text(996, 396, 120, 20, f.columnTitle, fontBody, labelInk)
		field := func(x, w int, key, cue string) *control {
			if v := d.Enums[key]; len(v) > 0 {
				return p.combo(x, 418, w, append([]string{""}, v...), 0)
			}
			return p.edit(x, 418, w, fieldH, "").cue(cue)
		}
		f.category = field(656, 140, ai.EnumCategory, cueCategory)
		f.project = field(808, 176, ai.EnumProject, cueProject)
		f.column = p.combo(996, 418, 120, append([]string{""}, vals...), 0)
	})
	p.text(656, 458, 460, 20, "비고", fontBody, labelInk)
	f.note = p.edit(656, 480, 460, fieldH, "").cue(cueRowNote)
	p.group = 2
	f.misc = p.edit(656, 162, 460, 354, strings.Join(d.Company.Misc, "\n")).cue(cueMisc)
	// Edits apply as they are typed: no separate apply step.
	for _, c := range []*control{f.category, f.project, f.column, f.task, f.note, f.misc} {
		c.change = f.edited
	}

	// Review results and the saved state.
	p.group = 0
	p.with(anchorFill, whole, func() {
		f.findings = p.list(248, 548, 528, 102, []string{"구분", "양식 및 내용 확인"}, 64, 0)
	})
	f.findings.empty = reviewNoFindings
	f.findings.cellInk = func(row, col int) (int, bool) {
		if col != 0 {
			return 0, false
		}
		return severityInk(f.findingAt(row))
	}
	p.with(anchorRight, whole, func() {
		p.card(792, 548, 344, 102)
		p.dynamic(810, 558, 308, 20, fontCaption, labelInk, 0, func() string {
			if f.personalFile != "" {
				return "개인용    " + f.personalFile
			}
			return "개인 일지"
		})
		p.dynamic(810, 580, 308, 20, fontCaption, labelInk, 0, func() string {
			if f.companyFile != "" {
				return "제출용    " + f.companyFile
			}
			return "회사 제출용"
		})
		p.when(func() bool { return f.reviewStep() == 3 }, func() {
			p.ghost(810, 606, 130, reviewHistory, func() { p.navigate(historyTab) })
		})
		f.open = p.button(960, 606, 158, "보고서 폴더 열기", false, func() { p.folder(f.folder) })
	})
	f.open.EnableWindow(false)
	f.list.change = func() {
		if i := f.list.selectedRow(); !f.loading && i >= 0 && i != f.row {
			f.commit()
			// Finish this notification before rebuilding the ListView.
			f.post(func() {
				if f.app.review == f && f.app.tab == reviewTab && f.table != 3 && f.list.selectedRow() == i {
					f.render(i)
				}
			})
		}
	}
	f.render(0)
}
func (f *reviewForm) rows() *[]ai.ReportRow {
	r := &f.draft.Company
	return []*[]ai.ReportRow{&r.Today, &r.Tomorrow, &r.Issues}[f.table]
}

// listColumns shows 시간대 (or 상태) except for issues, which have no such column.
func (f *reviewForm) listColumns() ([]string, []int) {
	if f.table == 2 {
		return []string{"구분", "프로젝트", "업무"}, []int{84, 120, 0}
	}
	return []string{"구분", "프로젝트", f.columnTitle, "업무"}, []int{84, 120, 64, 0}
}

// move swaps the edited row with a neighbor. Rows are written to the
// workbook in this order.
func (f *reviewForm) move(by int) {
	f.commit()
	rows, to := *f.rows(), f.row+by
	if f.row < 0 || to < 0 || to >= len(rows) {
		return
	}
	rows[f.row], rows[to] = rows[to], rows[f.row]
	f.markModified()
	f.render(to)
	if to == 0 || to == len(rows)-1 {
		// The pressed button may now be disabled, which would strand the focus.
		f.list.SetFocus()
	}
}

func (f *reviewForm) commit() {
	d := f.draft
	d.PersonalMarkdown = f.md.text()
	if f.table == 3 {
		d.Company.Misc = nil
		if v := f.misc.value(); v != "" {
			d.Company.Misc = []string{v}
		}
		return
	}
	r := ai.ReportRow{Category: f.category.value(), Project: f.project.value(), ColumnD: f.column.value(), Task: f.task.value(), Note: f.note.value()}
	if f.table == 2 {
		r.ColumnD = ""
	}
	rows := f.rows()
	if f.row >= 0 {
		(*rows)[f.row] = r
	} else if r != (ai.ReportRow{}) {
		*rows = append(*rows, r)
		f.row = len(*rows) - 1
	}
}

// Keep savedAt for the re-save prompt even when the current draft has
// diverged from the files. Retrying history only acknowledges those files.
func (f *reviewForm) markModified() {
	f.revision++
	if f.savedAt.IsZero() || f.modified {
		return
	}
	f.modified = true
	f.open.setKind(ctlSecondary)
	f.save.setKind(ctlPrimary)
	f.reshow()
}

// edited commits a field as it changes and refreshes the selected row and
// the review results without moving the caret.
func (f *reviewForm) edited() {
	if f.loading {
		return
	}
	before := f.row
	f.commit()
	f.markModified()
	f.loading = true
	defer func() { f.loading = false }()
	if f.table != 3 {
		rows := *f.rows()
		switch {
		case before < 0 && f.row >= 0:
			// The first input on an empty table added a row.
			f.list.rows(f.cells(rows), f.row)
		case f.row >= 0 && f.row < len(rows):
			for i, v := range f.cells(rows[f.row : f.row+1])[0] {
				f.list.setCell(f.row, i, v)
			}
		}
	}
	f.recheck()
}

// rowUsage explains the used/capacity counter of the open section.
func rowUsage(c dual.Counter) string {
	if c.Used > c.Capacity {
		return fmt.Sprintf(reviewRowsOver, c.Capacity, c.Used-c.Capacity)
	}
	return fmt.Sprintf(reviewRowsUsed, c.Capacity, c.Used)
}

// rowPosition names the row that the fields below the list edit.
func rowPosition(row, count int) string {
	if row < 0 || row >= count {
		return ""
	}
	return fmt.Sprintf(reviewRowEditing, count, row+1)
}

func (f *reviewForm) cells(rows []ai.ReportRow) [][]string {
	var cells [][]string
	for _, r := range rows {
		row := []string{r.Category, r.Project, r.ColumnD, r.Task}
		if f.table == 2 {
			row = slices.Delete(row, 2, 3)
		}
		for i, v := range row[:len(row)-1] {
			if strings.TrimSpace(v) == "" {
				row[i] = "–"
			}
		}
		cells = append(cells, row)
	}
	return cells
}

// recheck validates the draft again and updates the counters and findings.
func (f *reviewForm) recheck() {
	d := f.draft
	(&dual.Generator{}).Recheck(d)
	for i, tab := range f.sections {
		tab.selected = i == f.table
		tab.set(sectionNames[i] + "  " + d.Counter(sectionKeys[i]))
	}
	f.showWarnings()
	f.enableRowActions()
	f.main.InvalidateRect(nil, false)
}

func (f *reviewForm) enableRowActions() {
	open := f.table != 3 && f.row >= 0
	f.remove.EnableWindow(open)
	f.up.EnableWindow(open && f.row > 0)
	f.down.EnableWindow(open && f.row < len(*f.rows())-1)
}

// reviewFinding is one row of the 검토 결과 list.
type reviewFinding struct {
	severity, text string
}

// reviewFindings orders review warnings most severe first.
func reviewFindings(warnings []dual.Warning) []reviewFinding {
	var out []reviewFinding
	for _, level := range []string{dual.SeverityBlock, dual.SeverityWarn, dual.SeverityInfo} {
		for _, w := range warnings {
			if w.Severity == level {
				out = append(out, reviewFinding{level, warningTextKO(w)})
			}
		}
	}
	return out
}

// severityLabel names a review severity in the findings list.
func severityLabel(severity string) string {
	switch severity {
	case dual.SeverityBlock:
		return "차단"
	case dual.SeverityWarn:
		return "주의"
	}
	return "참고"
}

// severityInk colors the severity column: red 차단, amber 주의, muted 참고.
func severityInk(severity string) (int, bool) {
	switch severity {
	case dual.SeverityBlock:
		return red, true
	case dual.SeverityWarn:
		return warnInk, true
	case "":
		return 0, false
	}
	return muted, false
}

// findingAt returns the severity shown in a findings row.
func (f *reviewForm) findingAt(row int) string {
	if items := f.findingRows; row >= 0 && row < len(items) {
		return items[row].severity
	}
	return ""
}

// showWarnings lists review findings, most severe first.
func (f *reviewForm) showWarnings() {
	f.setFindings(reviewFindings(f.draft.Warnings))
}

func (f *reviewForm) setFindings(items []reviewFinding) {
	f.findingRows = items
	var cells [][]string
	for _, w := range items {
		cells = append(cells, []string{severityLabel(w.severity), w.text})
	}
	f.findings.rows(cells, -1)
}

func (f *reviewForm) render(index int) {
	f.loading = true
	defer func() { f.loading = false }()
	f.recheck()
	f.row = -1
	f.active = 2
	if f.table == 3 {
		return
	}
	f.active = 1
	d := f.draft
	rows := f.cells(*f.rows())
	var row ai.ReportRow
	if len(rows) > 0 {
		f.row = min(max(index, 0), len(rows)-1)
		row = (*f.rows())[f.row]
	}
	headers, widths := f.listColumns()
	f.relist(f.list, headers, widths)
	f.list.columnTone = []int{muted, muted, muted}[:len(headers)-1]
	f.list.rows(rows, f.row)
	f.enableRowActions()
	set := func(c *control, key, v string) {
		if vals := d.Enums[key]; len(vals) > 0 {
			c.choose(slices.Index(vals, v) + 1)
		} else {
			c.set(v)
		}
	}
	set(f.category, ai.EnumCategory, row.Category)
	set(f.project, ai.EnumProject, row.Project)
	f.task.set(row.Task)
	f.note.set(row.Note)
	f.column.EnableWindow(f.table != 2)
	f.column.choose(0)
	if row.ColumnD != "" {
		for i := 1; i < int(send(f.column.HWND, co.CB_GETCOUNT, 0, 0)); i++ {
			f.column.choose(i)
			if f.column.text() == row.ColumnD {
				break
			}
			f.column.choose(0)
		}
	}
}

// exportRecord is the history row of a published export. Its UID is the
// export ID, so recording the same export again changes nothing.
func exportRecord(r dual.ExportResult) domain.ReportExportRecord {
	return domain.ReportExportRecord{UID: r.ExportID, WorkDate: r.WorkDate, OutputDir: r.Dir, PersonalPath: r.PersonalPath, CompanyPath: r.CompanyPath,
		PersonalSHA256: r.PersonalSHA256, CompanySHA256: r.CompanySHA256, CreatedAt: r.GeneratedAt}
}

// recordExport records a published export in history once, then removes
// its pending manifest. recorded reports whether history holds the export;
// a failed cleanup only leaves the manifest for the next recovery.
func recordExport(ctx context.Context, store *sqlite.Store, root string, r dual.ExportResult) (recorded bool, err error) {
	if _, err := store.SaveReportExportRecordOnce(ctx, exportRecord(r)); err != nil {
		return false, err
	}
	return true, dual.CompletePendingExport(root, r.ExportID)
}

// recoverExports records every export that was published but not yet
// recorded, e.g. after a crash between saving the files and the history row.
// It handles every recovered export even when another manifest failed, and
// returns the exports now in history.
func recoverExports(ctx context.Context, store *sqlite.Store, root string) ([]dual.ExportResult, error) {
	results, err := dual.RecoverPendingExports(root)
	errs := []error{err}
	var recorded []dual.ExportResult
	for _, r := range results {
		ok, err := recordExport(ctx, store, root, r)
		if ok {
			recorded = append(recorded, r)
		}
		errs = append(errs, err)
	}
	return recorded, errors.Join(errs...)
}

// reconcileExports recovers pending exports in the background at startup.
func (a *app) reconcileExports() {
	root := domain.PathsFor(a.DataDir).ReportsDir()
	if a.Isolated || a.DataDir == "" || a.store == nil {
		return
	}
	a.background(func() func() {
		ctx, cancel := context.WithTimeout(a.ctx, time.Minute)
		defer cancel()
		recorded, err := recoverExports(ctx, a.store, root)
		return func() { a.recovered(recorded, err) }
	})
}

// recovered reports the outcome of an export recovery.
func (a *app) recovered(recorded []dual.ExportResult, err error) {
	if len(recorded) > 0 {
		a.triggerSync()
		if p := a.pages[historyTab]; p != nil && a.tab == historyTab && p.refresh != nil {
			p.refresh()
		}
		a.success(fmt.Sprintf(exportsRecovered, len(recorded)))
	}
	if err != nil {
		a.fault(step(exportsRecoverFailed, err))
	}
}

// busyChanged repaints buttons that show the busy state of 일지 작성.
func (a *app) busyChanged() {
	for _, p := range a.pages {
		if p == nil {
			continue
		}
		for _, c := range p.controls {
			if c.busyFn != nil {
				c.InvalidateRect(nil, false)
			}
		}
	}
}

// After saving, emphasize opening the folder rather than saving a second copy.
func (f *reviewForm) exported(r dual.ExportResult) {
	f.folder, f.exportID = r.Dir, r.ExportID
	if r.PersonalPath != "" {
		f.personalFile = filepath.Base(r.PersonalPath)
	}
	if r.CompanyPath != "" {
		f.companyFile = filepath.Base(r.CompanyPath)
	}
	f.savedAt = r.GeneratedAt.Local()
	f.open.EnableWindow(true)
	if f.modified {
		f.open.setKind(ctlSecondary)
		f.save.setKind(ctlPrimary)
	} else {
		f.open.setKind(ctlPrimary)
		f.save.setKind(ctlSecondary)
	}
	f.save.set("새 파일로 저장")
	if f.unrecorded != nil {
		// History is still missing: retrying it is the next step.
		f.open.setKind(ctlSecondary)
		f.save.setKind(ctlPrimary)
		f.save.set(exportHistoryRetry)
	}
	f.reshow()
	f.main.InvalidateRect(nil, false)
}

// retryHistory records the retained export again; the files are not written twice.
func (f *reviewForm) retryHistory() {
	r := *f.unrecorded
	recorded, err := recordExport(f.ctx, f.store, f.exportRoot, r)
	if !recorded {
		f.caution(step(exportHistoryPending, err))
		return
	}
	f.unrecorded = nil
	f.triggerSync()
	f.exported(r)
	f.success(exportHistoryDone)
	if err != nil {
		f.fault(step(exportCleanupPending, err))
	}
}

func (f *reviewForm) export() {
	if f.keyMissing || f.busy {
		return
	}
	if f.unrecorded != nil {
		f.retryHistory()
		return
	}
	again := func(folder string) bool {
		switch f.choose(question{instruction: exportAgainTitle, content: exportAgainBody, yes: exportAgainYes, no: exportAgainNo, fallback: exportAgainAsk}) {
		case co.ID_YES:
			return true
		case co.ID_NO:
			f.page.folder(folder)
		}
		return false
	}
	if !f.savedAt.IsZero() && !again(f.folder) {
		return
	}
	f.commit()
	f.render(f.row)
	d, s := f.draft, f.settings
	// Reports always go to <data>/reports with the fixed folder and file names.
	root := domain.PathsFor(f.DataDir).ReportsDir()
	for k, count := range d.Counters {
		if k != "misc" && count.Used > count.Capacity && !f.confirm("템플릿 행 수를 넘는 행이 있습니다. 넘는 행을 빼고 저장할까요?") {
			return
		}
	}
	// Record exports an earlier run published but never recorded.
	f.recovered(recoverExports(f.ctx, f.store, root))
	opts := dual.ExportOptions{OutputRootDir: root, Measurer: xlsx.GDIMeasurer{}}
	if f.savedAt.IsZero() {
		// Also catch a previous session's files and freshly regenerated drafts.
		opts.OnExists = xlsx.OnExistsFail
	}
	result, err := dual.Export(d, opts)
	if errors.Is(err, xlsx.ErrExists) && opts.OnExists == xlsx.OnExistsFail {
		if !again(domain.ReportDir(root, domain.CompanyFolder, d.Date.Format(time.DateOnly))) {
			f.message("기존 파일을 유지했습니다. 새 초안은 아직 저장되지 않았습니다.")
			return
		}
		opts.OnExists = xlsx.OnExistsSuffix
		result, err = dual.Export(d, opts)
	}
	if err != nil {
		f.warn(step("일지를 저장하지 못했습니다.", err))
		return
	}
	f.modified = false
	recorded, err := recordExport(f.ctx, f.store, root, *result)
	if !recorded {
		// The files exist; keep the result so 이력 다시 기록 records the same
		// export instead of writing another one.
		f.unrecorded, f.exportRoot = result, root
		f.exported(*result)
		f.caution(step(exportHistoryPending, err))
		return
	}
	f.exported(*result)
	f.triggerSync()
	if p := f.pages[historyTab]; f.tab == historyTab && p != nil && p.refresh != nil {
		p.refresh()
	}
	f.success("일지 두 개를 저장했습니다.")
	if err != nil {
		f.fault(step(exportCleanupPending, err))
	}
	workDate := d.Date.Format(time.DateOnly)
	f.background(func() func() {
		ctx, cancel := context.WithTimeout(f.ctx, 2*time.Minute)
		defer cancel()
		log := domain.ActivityLog{Category: "report", Action: "save", Title: workDate, Status: "ok"}
		var err error
		if f.Engine == nil {
			err = f.store.AppendActivityLog(log)
		} else if s.AutoUploadS3 && f.Engine.LoggedIn() {
			res, problem := f.Engine.ArchiveDailyExports(ctx, workDate, result.PersonalPath, result.CompanyPath)
			return func() {
				if problem != nil || res.Skipped {
					f.caution(ko(exportUploadHeld))
				} else {
					f.success(exportUploaded)
				}
			}
		} else {
			err = f.Engine.RecordActivity(ctx, log)
		}
		if err != nil {
			return func() { f.fault(step("활동 로그를 저장하지 못했습니다.", err)) }
		}
		return nil
	})
	if len(result.XlsxWarnings) > 0 {
		items := reviewFindings(f.draft.Warnings)
		for _, w := range result.XlsxWarnings {
			items = append(items, xlsxFinding(w))
		}
		f.setFindings(items)
	}
}

// xlsxFinding turns a workbook warning into a findings row.
func xlsxFinding(w xlsx.Warning) reviewFinding {
	text := xlsxWarningKO(w)
	severity := dual.SeverityInfo
	if strings.HasPrefix(text, "[경고]") {
		severity = dual.SeverityWarn
	}
	if _, rest, ok := strings.Cut(text, "] "); ok {
		text = rest
	}
	return reviewFinding{severity, text}
}
