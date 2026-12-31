package dual

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"

	"sinsulhardworker/internal/ai"
	"sinsulhardworker/internal/report/markdown"
	"sinsulhardworker/internal/report/xlsx"
)

// Synthetic fixtures only: generic labels, no real people or companies.

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func template(t *testing.T) []byte {
	t.Helper()
	f := excelize.NewFile()
	defer f.Close()
	const s = "일일업무보고"
	must(t, f.SetSheetName("Sheet1", s))
	_, err := f.NewSheet("목록")
	must(t, err)
	_, err = f.NewSheet("작성요령")
	must(t, err)
	dateFmt := "yyyy-mm-dd"
	ds, _ := f.NewStyle(&excelize.Style{CustomNumFmt: &dateFmt})
	wrap, _ := f.NewStyle(&excelize.Style{Alignment: &excelize.Alignment{WrapText: true}})
	must(t, f.MergeCell(s, "B3", "C3"))
	must(t, f.SetCellStyle(s, "B3", "C3", ds))
	must(t, f.SetCellFormula(s, "D3", `TEXT(B3,"aaa")`))
	must(t, f.SetCellStr(s, "C6", "지난 보고서 내용"))
	must(t, f.SetColWidth(s, "C", "C", 40))
	must(t, f.SetCellStyle(s, "B6", "F26", wrap))
	must(t, f.MergeCell(s, "A29", "F31"))
	for col, vals := range map[string][]string{
		"A": {"작성자", "직원A"}, "B": {"업무구분", "개발", "회의", "문서"}, "C": {"프로젝트", "프로젝트가"},
		"D": {"시간대", "오전", "오후", "종일"}, "E": {"진행상태", "완료", "진행중", "예정"},
	} {
		for i, v := range vals {
			must(t, f.SetCellStr("목록", fmt.Sprintf("%s%d", col, i+1), v))
		}
	}
	for sq, src := range map[string]string{"B6:B13 B16:B20 B23:B26": "목록!$B$2:$B$4", "D6:D13 D16:D20": "목록!$D$2:$D$4", "E6:E13 E16:E20 E23:E26": "목록!$C$2:$C$2"} {
		dv := excelize.NewDataValidation(true)
		dv.Sqref = sq
		dv.SetSqrefDropList(src)
		must(t, f.AddDataValidation(s, dv))
	}
	buf, err := f.WriteToBuffer()
	must(t, err)
	return buf.Bytes()
}

func write(t *testing.T, path, body string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(path), 0o755))
	must(t, os.WriteFile(path, []byte(body), 0o644))
}

const prevJournal = `# 2026-12-15 (화) 업무일지 · Day 15

## 1. 오늘 한 일

- [O] 로그 정리

## 3. 내일 할 일

- [ ] 배포 준비
- [ ] 문서 검토

## 7. 초과근무

- 기준월: 2026-12

| 날짜 | 정규퇴근 | 실제퇴근 | 제외(분) | 인정(분) | 비고 |
| --- | --- | --- | --- | --- | --- |
| 2026-12-15 | 18:00 | 19:30 | 0 | 90 |  |
`

func seedPrevious(t *testing.T, root string) {
	write(t, filepath.Join(root, "261215_업무일지", "2026-12-15.md"), prevJournal)
	write(t, filepath.Join(root, "261215_업무일지", "일일업무보고_작성자_261215.xlsx"), "previous workbook")
	sc := CompanySidecar{Author: "작성자", CompanyFile: "일일업무보고_작성자_261215.xlsx", CompanySHA256: sum([]byte("previous workbook")), Schema: SidecarSchema, Date: "2026-12-15", Report: ai.CompanyReport{
		Tomorrow: []ai.ReportRow{{Task: "배포 준비"}, {Task: "문서 검토"}},
	}}
	b, _ := json.Marshal(sc)
	write(t, filepath.Join(root, "261215_업무일지", "일일업무보고_작성자_261215.json"), string(b))
}

func baseInput(t *testing.T, root string) Input {
	return Input{
		Date:     time.Date(2026, 12, 16, 18, 0, 0, 0, time.Local),
		Author:   "작성자",
		HireDate: time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local),
		RawNotes: "배포 준비 완료\n~ 치과 예약 변경\n---private---\n가계부 정리\n---end---",
		Items: []ai.WorkItem{
			{Title: "배포 준비", Status: "done", Category: "개발", Start: "09:00", End: "11:30"},
			{Title: "[개인] 은행 방문", Status: "done"},
			{Title: "회의 자료 작성", Status: "pending"},
		},
		Overtime:        &markdown.OvertimeRow{ScheduledEnd: "18:00", ActualEnd: "20:00", ExcludedMinutes: 30},
		JournalRoot:     root,
		CompanyTemplate: template(t),
	}
}

func TestGenerateAndExportDual(t *testing.T) {
	root := t.TempDir()
	seedPrevious(t, root)
	in := baseInput(t, root)
	mock := &ai.Mock{Respond: func(r ai.Request) (string, error) {
		if r.SchemaName == "company_daily_report" {
			return `{"today":[{"category":"개 발","project":null,"task":"배포 준비","column_d":"오전","note":""},{"category":"문서","project":null,"task":"문서 검토","column_d":"오후","note":""}],
"tomorrow":[{"category":"회의","project":"프로젝트가","task":"회의 자료 작성","column_d":"종일","note":""}],"issues":[],"misc":["특이사항 없음"]}`, nil
		}
		md := "# 2026-12-16 (수) 업무일지 · Day 16\n\n## 1. 오늘 한 일\n\n- [O] 배포 준비\n\n## 7. 초과근무\n\n- 이번 달 확정 합계: 999분\n"
		return fmt.Sprintf(`{"markdown":%q,"day_number":16,"overtime_month_total_minutes":999}`, md), nil
	}}
	g := &Generator{Extractor: ai.Extractor{Client: mock}}
	d, err := g.Generate(context.Background(), in)
	must(t, err)

	calls := mock.Calls()
	if len(calls) != 2 {
		t.Fatalf("calls = %d", len(calls))
	}
	counts := map[string]int{}
	for _, c := range calls {
		counts[c.SchemaName]++
		private := strings.Contains(c.Prompt, "치과") || strings.Contains(c.Prompt, "가계부") || strings.Contains(c.Prompt, "은행")
		if c.SchemaName == "company_daily_report" && private {
			t.Error("company call received private notes")
		}
		if c.SchemaName == "personal_journal" && (private || !strings.Contains(c.Prompt, "배포 준비 완료") || !strings.Contains(c.Prompt, "회의 자료 작성")) {
			t.Error("personal prompt leaked private content or lost public evidence")
		}
		if c.SchemaName == "company_daily_report" && !strings.Contains(c.Prompt, "문서 검토") {
			t.Error("carry candidates missing from the company call")
		}
	}
	if counts["company_daily_report"] != 1 || counts["personal_journal"] != 1 {
		t.Fatalf("schemas: %v", counts)
	}
	for _, v := range []string{ai.WithheldHeading, "치과 예약 변경", "가계부 정리", "은행 방문"} {
		if !strings.Contains(d.PersonalMarkdown, v) {
			t.Errorf("missing %q", v)
		}
	}
	if strings.Contains(d.PersonalMarkdown, "---private---") || strings.Contains(d.PersonalMarkdown, "---end---") {
		t.Error("raw delimiters in journal")
	}
	if d.DayNumber != 16 || d.Weekday != "수" || d.Counter(xlsx.TableToday) != "2/8" || d.Counter(xlsx.TableTomorrow) != "1/5" {
		t.Fatalf("meta %d %s %v", d.DayNumber, d.Weekday, d.Counters)
	}
	if d.Company.Today[0].Category != "개발" || d.PersonalSource != "ai" || d.CompanySource != "ai" {
		t.Fatalf("%+v", d.Company.Today[0])
	}
	codes := map[string]bool{}
	for _, w := range d.Warnings {
		codes[w.Code] = true
	}
	for _, c := range []string{"overtime_mismatch", "carry_unverified", "enum_normalized"} {
		if !codes[c] {
			t.Errorf("missing warning %s in %+v", c, d.Warnings)
		}
	}
	if codes["privacy_leak"] || d.Blocking() {
		t.Fatalf("unexpected leak %+v", d.Leaks)
	}
	// Ledger: 90 (12-15, carried) + 90 (12-16) = 180; AI's 999 is replaced.
	if d.Overtime.ConfirmedTotal() != 180 || strings.Contains(d.PersonalMarkdown, "999") || !strings.Contains(d.PersonalMarkdown, "이번 달 확정 합계: 180분") {
		t.Fatalf("ledger not enforced:\n%s", d.PersonalMarkdown)
	}
	if len(d.CarryOver) != 2 || d.PreviousJournalPath == "" {
		t.Fatalf("carry over %+v", d.CarryOver)
	}

	// Export both files atomically into their own month folders.
	res, err := Export(d, ExportOptions{OutputRootDir: root})
	must(t, err)
	dir, journals, records := filepath.Join(root, "회사보고서", "2026-12"), filepath.Join(root, "개인일지", "2026-12"), filepath.Join(root, ".shw-records", "2026-12")
	if res.Dir != dir || res.PersonalPath != filepath.Join(journals, "2026-12-16.md") ||
		res.CompanyPath != filepath.Join(dir, "일일업무보고_작성자_261216.xlsx") || res.SidecarPath != filepath.Join(records, "일일업무보고_작성자_261216.json") {
		t.Fatalf("%+v", res)
	}
	for path, want := range map[string]string{res.PersonalPath: res.PersonalSHA256, res.CompanyPath: res.CompanySHA256, res.SidecarPath: res.SidecarSHA256} {
		b, err := os.ReadFile(path)
		must(t, err)
		h := sha256.Sum256(b)
		if hex.EncodeToString(h[:]) != want {
			t.Errorf("hash mismatch for %s", path)
		}
	}
	xb, _ := os.ReadFile(res.CompanyPath)
	f, err := excelize.OpenReader(strings.NewReader(string(xb)))
	must(t, err)
	if v, _ := f.GetCellValue("일일업무보고", "C6"); v != "배포 준비" {
		t.Errorf("C6 = %q", v)
	}
	if v, _ := f.GetCellValue("일일업무보고", "B3"); v != "2026-12-16" {
		t.Errorf("B3 = %q", v)
	}
	if fx, _ := f.GetCellFormula("일일업무보고", "D3"); fx == "" {
		t.Error("formula lost")
	}
	f.Close()
	if _, unref, _ := xlsx.SharedStringStats(xb); unref != 0 || strings.Contains(string(xb), "지난 보고서 내용") {
		t.Errorf("superseded strings remain: %d", unref)
	}

	// A second export never overwrites: all three files share suffix _2.
	res2, err := Export(d, ExportOptions{OutputRootDir: root})
	must(t, err)
	if res2.PersonalPath != filepath.Join(journals, "2026-12-16_2.md") || !strings.HasSuffix(res2.CompanyPath, "_261216_2.xlsx") || !strings.HasSuffix(res2.SidecarPath, "_261216_2.json") {
		t.Fatalf("%+v", res2)
	}
	if _, err := Export(d, ExportOptions{OutputRootDir: root, OnExists: xlsx.OnExistsFail}); !errors.Is(err, xlsx.ErrExists) {
		t.Fatalf("want ErrExists, got %v", err)
	}
	for _, d := range []string{dir, journals, records} {
		if files, _ := os.ReadDir(d); len(files) != 2 {
			t.Fatalf("unexpected files in %s: %d", d, len(files))
		}
	}

	// The next day picks up the exported sidecar as carry-forward candidates.
	next := baseInput(t, root)
	next.Date = time.Date(2026, 12, 17, 18, 0, 0, 0, time.Local)
	next.Overtime = nil
	d2, err := (&Generator{}).Generate(context.Background(), next)
	must(t, err)
	if len(d2.CarryCandidates) != 1 || d2.CarryCandidates[0].Task != "회의 자료 작성" || d2.PersonalSource != "offline" {
		t.Fatalf("%+v", d2.CarryCandidates)
	}
	if d2.Overtime.ConfirmedTotal() != 180 {
		t.Fatalf("ledger not carried from exported journal: %d", d2.Overtime.ConfirmedTotal())
	}
}

func TestLeakBlocksExportUntilEdited(t *testing.T) {
	root := t.TempDir()
	in := baseInput(t, root)
	mock := &ai.Mock{Respond: func(r ai.Request) (string, error) {
		if r.SchemaName == "company_daily_report" {
			return `{"today":[{"category":"개발","project":null,"task":"배포 준비 후 치과 예약 변경","column_d":"오전","note":""}],"tomorrow":[],"issues":[],"misc":[]}`, nil
		}
		return `{"markdown":"# j\n\n## 7. 초과근무\n","day_number":16,"overtime_month_total_minutes":90}`, nil
	}}
	g := &Generator{Extractor: ai.Extractor{Client: mock}}
	d, err := g.Generate(context.Background(), in)
	must(t, err)
	if !d.Blocking() || !strings.Contains(fmt.Sprint(d.Leaks), "치과") {
		t.Fatalf("leak not flagged: %+v", d.Leaks)
	}
	if _, err := Export(d, ExportOptions{OutputRootDir: root}); !errors.Is(err, ErrBlocked) {
		t.Fatalf("want ErrBlocked, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "개인일지")); !os.IsNotExist(err) {
		t.Fatal("blocked export must not create output")
	}
	d.Company.Today[0].Task = "배포 준비"
	g.Recheck(d)
	if d.Blocking() {
		t.Fatalf("still blocking: %+v", d.Warnings)
	}
	if _, err := Export(d, ExportOptions{OutputRootDir: root}); err != nil {
		t.Fatal(err)
	}
}

func TestFallbackOffline(t *testing.T) {
	root := t.TempDir()
	in := baseInput(t, root)
	failing := &ai.Mock{Respond: func(ai.Request) (string, error) { return "", errors.New("provider down") }}
	if _, err := (&Generator{Extractor: ai.Extractor{Client: failing}}).Generate(context.Background(), in); err == nil {
		t.Fatal("expected error without fallback")
	}
	d, err := (&Generator{Extractor: ai.Extractor{Client: failing}, FallbackOffline: true}).Generate(context.Background(), in)
	must(t, err)
	if d.PersonalSource != "offline" || d.CompanySource != "offline" || !strings.Contains(d.PersonalMarkdown, "- [O] 배포 준비") {
		t.Fatalf("%s %s\n%s", d.PersonalSource, d.CompanySource, d.PersonalMarkdown)
	}
	if len(d.Company.Today) != 1 || d.Company.Today[0].ColumnD != "오전" || strings.Contains(fmt.Sprint(d.Company), "은행") {
		t.Fatalf("%+v", d.Company)
	}
}

func TestOfflineMonthRolloverAndTemplate(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "2026-11", "2026-11-27.md"), strings.ReplaceAll(strings.ReplaceAll(prevJournal, "2026-12-15", "2026-11-27"), "2026-12", "2026-11"))
	in := baseInput(t, root)
	in.Date = time.Date(2026, 12, 1, 9, 0, 0, 0, time.Local)
	in.HireDate = time.Date(2026, 11, 2, 0, 0, 0, 0, time.Local)
	in.DayCountMode = markdown.DayCountBusiness
	in.Overtime = nil
	in.PersonalTemplate = "{{heading}}\n{{rollover}}\n\n## 오늘\n{{section:1}}\n\n## 초과근무\n{{overtime}}\n"
	d, err := (&Generator{}).Generate(context.Background(), in)
	must(t, err)
	if d.DayNumber != 22 {
		t.Fatalf("business Day N = %d", d.DayNumber)
	}
	if !strings.Contains(d.RolloverSummary, "2026-11 확정 초과근무 1시간 30분 이월 (참조: 2026-11-27.md)") {
		t.Fatal(d.RolloverSummary)
	}
	if len(d.Overtime.Rows) != 0 || d.Overtime.Carry.ConfirmedMinutes != 90 {
		t.Fatalf("%+v", d.Overtime)
	}
	md := d.PersonalMarkdown
	if !strings.HasPrefix(md, "# 2026-12-01 (화) 업무일지 · Day 22\n월 전환") || !strings.Contains(md, "- 이월: 2026-11 확정 합계 90분") || !strings.Contains(md, "## 오늘\n- [O] 배포 준비") {
		t.Fatalf("custom template output:\n%s", md)
	}
}

func TestStatusModeAndEnumMismatch(t *testing.T) {
	in := baseInput(t, t.TempDir())
	in.ColumnDMode = xlsx.ColumnDStatus
	mock := &ai.Mock{Respond: func(r ai.Request) (string, error) {
		if r.SchemaName == "company_daily_report" {
			if !strings.Contains(r.Prompt, "COLUMN_D_MODE\nstatus") || !strings.Contains(r.Prompt, "진행중") {
				t.Error("status mode / status enum not sent")
			}
			return `{"today":[{"category":"없는구분","project":null,"task":"배포 준비","column_d":"완료","note":""}],"tomorrow":[],"issues":[],"misc":[]}`, nil
		}
		return `{"markdown":"# j · Day 16","day_number":16,"overtime_month_total_minutes":90}`, nil
	}}
	d, err := (&Generator{Extractor: ai.Extractor{Client: mock}}).Generate(context.Background(), in)
	must(t, err)
	if d.Company.Today[0].Category != "" || d.Company.Today[0].ColumnD != "완료" {
		t.Fatalf("%+v", d.Company.Today[0])
	}
	var mismatch, drift bool
	for _, w := range d.Warnings {
		mismatch = mismatch || w.Code == "enum_mismatch"
		drift = drift || (w.Code == "template_drift" && strings.Contains(w.Message, "column_d"))
	}
	if !mismatch || !drift {
		t.Fatalf("warnings %+v", d.Warnings)
	}
}

func TestExpandPattern(t *testing.T) {
	date := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	got, err := ExpandPattern("{yyyy}/{yymmdd}_업무일지", date, "a")
	must(t, err)
	if got != filepath.Join("2026", "261216_업무일지") {
		t.Fatal(got)
	}
	got, err = ExpandPattern(DefaultCompanyPattern, date, `이름:"x"`)
	must(t, err)
	if got != "일일업무보고_이름x_261216.xlsx" {
		t.Fatal(got)
	}
	for author, want := range map[string]string{"../..\\..:<>?*|\"\x00\x7f": "일일업무보고_261216.xlsx", " ../외부\\경로..\n": "일일업무보고_외부경로_261216.xlsx"} {
		got, err := ExpandPattern(DefaultCompanyPattern, date, author)
		if err != nil || got != want {
			t.Fatal(got, err)
		}
	}
	if _, err := ExpandPattern("../{yymmdd}", date, ""); err == nil {
		t.Fatal("expected traversal error")
	}
}
