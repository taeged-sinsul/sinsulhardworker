package ui

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/rodrigocfd/windigo/co"
	"sinsulhardworker/internal/ai"
	"sinsulhardworker/internal/domain"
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

func generateDraft(ctx context.Context, store *sqlite.Store, s domain.AppSettings, day time.Time) (*draftResult, error) {
	in := dual.Input{Date: day, Author: s.AuthorName, DayCountMode: markdown.DayCountMode(s.DayCountMode), ColumnDMode: s.CompanyTodayColDMode}
	var err error
	if s.HireDate != "" {
		in.HireDate, err = time.Parse(time.DateOnly, s.HireDate)
		if err != nil {
			return nil, ko("입사일은 YYYY-MM-DD 형식이어야 합니다. 설정에서 확인해 주세요.")
		}
	}
	if s.PersonalTemplatePath != "" {
		b, err := os.ReadFile(s.PersonalTemplatePath)
		if err != nil {
			return nil, step("개인 템플릿을 읽지 못했습니다.", err)
		}
		in.PersonalTemplate = string(b)
	}
	in.CompanyTemplate, err = os.ReadFile(s.CompanyTemplatePath)
	if err != nil {
		return nil, step("회사 템플릿을 읽지 못했습니다.", err)
	}
	if len(in.CompanyTemplate) == 0 {
		return nil, ko("회사 템플릿 파일이 비어 있습니다.")
	}
	if _, err = os.Stat(s.OutputRootDir); err == nil {
		in.JournalRoot = s.OutputRootDir
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, step("출력 폴더를 확인하지 못했습니다.", err)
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
	for _, j := range history {
		in.Items = append(in.Items, ai.WorkItem{Title: j.Title, Status: "done", Note: j.Note, End: j.At.Format("15:04")})
	}
	items, err := store.Today(day)
	if err != nil {
		return nil, step("오늘 업무를 불러오지 못했습니다.", err)
	}
	for _, i := range items {
		if !i.Completed && i.Status != domain.Skipped {
			in.Items = append(in.Items, ai.WorkItem{Title: i.Title, Status: string(i.Status), Note: i.Note, Start: i.ReceivedAt.Format("15:04")})
		}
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

func (a *app) generate() {
	if a.busy || !a.flush() {
		return
	}
	s, day := a.settings, a.day
	if a.Isolated {
		s.AIProvider = ""
	}
	if a.tab == reviewTab {
		day = a.draft.Date
	}
	if s.CompanyTemplatePath == "" {
		msg := ko("회사 템플릿(.xlsx) 파일을 먼저 선택해 주세요. 설정 → 템플릿에서 선택한 뒤 저장하면 됩니다.")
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
	if a.draft != nil && a.review.folder == "" && !a.confirm("검토 중인 초안을 새 초안으로 바꿀까요?") {
		return
	}
	a.busy = true
	a.message("일지 작성 중…")
	a.background(func() func() {
		d, err := generateDraft(a.ctx, a.store, s, day)
		return func() {
			a.busy = false
			if err != nil {
				a.warn(err)
				return
			}
			if !a.flush() {
				return
			}
			a.discard(reviewTab)
			a.draft = d.DualDraft
			a.message(d.status)
			a.navigate(reviewTab)
		}
	})
}

type reviewForm struct {
	*page
	md, list, category, project, column, task, note, misc, warnings, open *control
	sections                                                              []*control
	table, row                                                            int
	folder                                                                string
	loading                                                               bool
}

var sectionNames = []string{"오늘", "내일", "이슈", "기타"}
var sectionKeys = []string{"today", "tomorrow", "issues", "misc"}

func (p *page) reviewPage() {
	f := &reviewForm{page: p, row: -1}
	p.review = f
	d := p.draft
	p.cols = []span{{contentL, 620}, {636, contentR}}
	p.yb = 200
	whole := span{contentL, contentR}
	p.heading(248, 22, 560, dayLabel(d.Date)+"  일지 검토")
	p.with(anchorRight, whole, func() {
		p.button(904, 22, 112, "다시 생성", false, p.generate)
		p.button(1024, 22, 112, "저장", true, f.export)
	})

	// Personal journal.
	p.card(248, 76, 372, 456)
	p.title(268, 90, 240, "개인 일지 (.md)")
	p.text(470, 90, 130, 22, "Markdown", fontCaption, muted).flags = co.DT_RIGHT
	p.line(249, 122, 370)
	f.md = p.notepad(258, 128, 352, 394, d.PersonalMarkdown)

	// Company report.
	p.card(636, 76, 500, 456)
	p.title(656, 90, 300, "회사 보고서 (.xlsx)")
	p.dynamic(900, 90, 216, 22, fontCaption, muted, co.DT_RIGHT, func() string {
		if d.Blocking() {
			return "저장 전 확인 필요"
		}
		return "행 수 = 사용 / 템플릿 칸"
	})
	f.sections = p.tabBar(656, 116, 460, sectionNames, []int{100, 100, 100, 100}, func(i int) {
		f.commit()
		f.table = i
		f.render(0)
		p.show(p.active)
	})
	p.group = 1
	f.list = p.list(656, 162, 460, 116, []string{"구분", "업무"}, 92, 0)
	f.list.empty = "행이 없습니다. [+ 행 추가]로 추가하세요"
	p.prop(func() {
		p.text(656, 288, 222, 20, "업무 구분", fontBody, labelInk)
		p.text(894, 288, 222, 20, "프로젝트", fontBody, labelInk)
		field := func(x int, key string) *control {
			if v := d.Enums[key]; len(v) > 0 {
				return p.combo(x, 310, 222, append([]string{""}, v...), 0)
			}
			return p.edit(x, 310, 222, fieldH, "")
		}
		f.category = field(656, ai.EnumCategory)
		f.project = field(894, ai.EnumProject)
		p.text(656, 354, 300, 20, "업무 내용", fontBody, labelInk)
		p.text(970, 354, 146, 20, "시간대 / 상태", fontBody, labelInk)
		f.task = p.edit(656, 376, 300, 54, "")
		vals := d.Enums[ai.EnumColumnD]
		if len(vals) == 0 {
			vals = []string{"오전", "오후", "종일"}
			if d.Mapping.ColumnDMode == "status" {
				vals = []string{"예정", "진행 중", "완료", "보류"}
			}
		}
		f.column = p.combo(970, 376, 146, append([]string{""}, vals...), 0)
		p.label(656, 440, 40, "비고")
		f.note = p.edit(700, 440, 416, fieldH, "")
	})
	p.button(656, 484, 104, "+ 행 추가", false, func() {
		f.commit()
		rows := f.rows()
		*rows = append(*rows, ai.ReportRow{})
		f.render(len(*rows) - 1)
	})
	p.danger(768, 484, 84, "행 삭제", func() {
		rows := f.rows()
		if f.row >= 0 {
			*rows = slices.Delete(*rows, f.row, f.row+1)
			f.render(max(0, f.row-1))
		}
	})
	p.right(func() {
		p.button(1012, 484, 104, "변경 적용", false, func() { f.commit(); f.render(f.row) })
	})
	p.group = 2
	f.misc = p.edit(656, 162, 460, 354, strings.Join(d.Company.Misc, "\n"))

	// Review results and navigation.
	p.group = 0
	p.with(anchorFill, whole, func() {
		f.warnings = p.edit(248, 546, 640, 114, "", co.ES_READONLY)
	})
	p.with(anchorRight, whole, func() {
		p.button(904, 626, 112, "일지로 이동", false, func() { f.commit(); p.navigate(0) })
		f.open = p.button(1024, 626, 112, "폴더 열기", false, func() { p.folder(f.folder) })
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

// showWarnings lists review findings, most severe first.
func (f *reviewForm) showWarnings() {
	d := f.draft
	var lines []string
	for _, level := range []string{dual.SeverityBlock, dual.SeverityWarn, dual.SeverityInfo} {
		for _, w := range d.Warnings {
			if w.Severity == level {
				lines = append(lines, warningKO(w))
			}
		}
	}
	if len(lines) == 0 {
		lines = []string{"검토 결과: 확인할 항목이 없습니다."}
	}
	f.warnings.set(strings.Join(lines, "\n"))
}

func (f *reviewForm) render(index int) {
	f.loading = true
	defer func() { f.loading = false }()
	d := f.draft
	(&dual.Generator{}).Recheck(d)
	for i, tab := range f.sections {
		tab.selected = i == f.table
		tab.set(sectionNames[i] + "  " + d.Counter(sectionKeys[i]))
	}
	f.showWarnings()
	f.row = -1
	f.active = 2
	f.main.InvalidateRect(nil, false)
	if f.table == 3 {
		return
	}
	f.active = 1
	var rows [][]string
	for _, r := range *f.rows() {
		rows = append(rows, []string{r.Category, r.Task})
	}
	var row ai.ReportRow
	if len(rows) > 0 {
		f.row = min(max(index, 0), len(rows)-1)
		row = (*f.rows())[f.row]
	}
	f.list.rows(rows, f.row)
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
func (f *reviewForm) export() {
	if f.busy {
		return
	}
	f.commit()
	f.render(f.row)
	d, s := f.draft, f.settings
	for k, count := range d.Counters {
		if k != "misc" && count.Used > count.Capacity && !f.confirm("템플릿 행 수를 넘는 행이 있습니다. 넘는 행을 빼고 저장할까요?") {
			return
		}
	}
	result, err := dual.Export(d, dual.ExportOptions{OutputRootDir: s.OutputRootDir, FolderPattern: s.OutputFolderPattern, CompanyPattern: s.CompanyFilenamePattern, Measurer: xlsx.GDIMeasurer{}})
	if err != nil {
		f.warn(step("일지를 저장하지 못했습니다.", err))
		return
	}
	f.folder = result.Dir
	f.open.EnableWindow(true)
	_, err = f.store.SaveReportExportRecord(domain.ReportExportRecord{WorkDate: d.Date.Format(time.DateOnly), OutputDir: result.Dir, PersonalPath: result.PersonalPath, CompanyPath: result.CompanyPath, PersonalSHA256: result.PersonalSHA256, CompanySHA256: result.CompanySHA256})
	if err != nil {
		f.warn(step("파일은 저장했지만 이력에 기록하지 못했습니다.", err))
		return
	}
	f.triggerSync()
	f.message("일지를 저장했습니다  ·  " + result.Dir)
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
					f.message("로컬 저장 완료 (S3 업로드 보류)")
				} else {
					f.message("로컬 저장 및 S3 업로드 완료")
				}
			}
		} else {
			err = f.Engine.RecordActivity(ctx, log)
		}
		if err != nil {
			return func() { f.message(friendlyErrorKO("활동 로그를 저장하지 못했습니다.", err)) }
		}
		return nil
	})
	if len(result.XlsxWarnings) > 0 {
		var lines []string
		for _, w := range result.XlsxWarnings {
			lines = append(lines, xlsxWarningKO(w))
		}
		f.warnings.set(strings.Join(lines, "\n"))
	}
}
