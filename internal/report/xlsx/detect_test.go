package xlsx

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"
)

// Synthetic "yesterday" content of the standard-layout fixture. Generic
// placeholders only: no real company, person or project names.
var stdOld = []string{"OLD-TODAY-ONE", "OLD-TODAY-TWO", "OLD-NOTE-ONE", "OLD-TOMORROW-ONE", "OLD-ISSUE-ONE", "OLD-ISSUE-NEED", "OLD-MISC-BLOCK"}

const stdGuide = "· 사업명이 목록에 없으면 '기타'를 고르고 비고에 적습니다."

// buildStdTemplate builds the standard layout already filled with a
// previous day's report, as users pick "yesterday's file" as the template.
func buildStdTemplate(t *testing.T) []byte {
	t.Helper()
	f := excelize.NewFile()
	defer f.Close()
	const s = stdSheet
	must(t, f.SetSheetName("Sheet1", s))
	for _, n := range []string{"작성예시", "목록"} {
		_, err := f.NewSheet(n)
		must(t, err)
	}
	dateFmt := "yyyy-mm-dd"
	dateStyle, _ := f.NewStyle(&excelize.Style{CustomNumFmt: &dateFmt, Fill: excelize.Fill{Type: "pattern", Pattern: 1, Color: []string{"FFF2CC"}}})
	wrap, _ := f.NewStyle(&excelize.Style{Alignment: &excelize.Alignment{WrapText: true, Vertical: "center"}, Border: []excelize.Border{{Type: "left", Color: "000000", Style: 1}, {Type: "bottom", Color: "000000", Style: 1}}})
	for col, w := range map[string]float64{"A": 5, "B": 30, "C": 50, "D": 13, "E": 28} {
		must(t, f.SetColWidth(s, col, col, w))
	}
	set := func(cell, v string) { must(t, f.SetCellStr(s, cell, v)) }

	must(t, f.MergeCell(s, "A1", "E1"))
	set("A1", "일일 업무 보고")
	must(t, f.MergeCell(s, "A2", "B2"))
	set("A2", "날짜")
	set("C2", "이름")
	set("D2", "부서")
	set("E2", "근무형태")
	must(t, f.MergeCell(s, "A3", "B3"))
	must(t, f.SetCellInt(s, "A3", 46371))
	must(t, f.SetCellStyle(s, "A3", "B3", dateStyle))
	set("C3", "직원A")
	must(t, f.SetCellFormula(s, "D3", `IFERROR(INDEX(목록!$B$3:$B$4,MATCH(C3,목록!$A$3:$A$4,0)),"")`))
	set("E3", "사무실")

	sections := []struct {
		bar     string
		bar1    int
		headers []string
		n       int
	}{
		{"① 오늘 한 일", 5, []string{"No", "사업명", "한 일 (내용)", "상태", "비고"}, 8},
		{"② 내일 할 일", 16, []string{"No", "사업명", "할 일", "시간", "비고"}, 5},
		{"③ 이슈·요청", 24, []string{"No", "사업명", "내용", "구분", "필요한 것"}, 4},
	}
	for _, sec := range sections {
		bar := fmt.Sprintf("A%d", sec.bar1)
		must(t, f.MergeCell(s, bar, fmt.Sprintf("E%d", sec.bar1)))
		set(bar, sec.bar)
		for i, h := range sec.headers {
			set(cellName(i+1, sec.bar1+1), h)
		}
		for i := 0; i < sec.n; i++ {
			r := sec.bar1 + 2 + i
			must(t, f.SetCellInt(s, fmt.Sprintf("A%d", r), int64(i+1)))
			must(t, f.SetCellStyle(s, fmt.Sprintf("B%d", r), fmt.Sprintf("E%d", r), wrap))
			must(t, f.SetRowHeight(s, r, 26.1))
		}
	}
	// Yesterday's content.
	set("B7", "사업가")
	set("C7", stdOld[0])
	set("D7", "오전")
	set("E7", stdOld[2])
	set("C8", stdOld[1])
	set("C18", stdOld[3])
	set("C26", stdOld[4])
	set("D26", "현장 이슈")
	set("E26", stdOld[5])

	must(t, f.MergeCell(s, "A31", "E31"))
	set("A31", "④ 기타 (전달사항)")
	must(t, f.MergeCell(s, "A32", "E32"))
	must(t, f.SetCellStyle(s, "A32", "E32", wrap))
	set("A32", stdOld[6])
	must(t, f.MergeCell(s, "A34", "E34"))
	set("A34", "작성 방법")
	must(t, f.MergeCell(s, "A35", "E35"))
	set("A35", stdGuide)
	must(t, f.SetPageLayout(s, &excelize.PageLayoutOptions{Size: intPtr(9)}))

	must(t, f.SetCellStr("작성예시", "C7", "예시: 현장 점검 결과 정리"))
	lists := map[string][]string{
		"A": {"이름", "직원A", "직원B"}, "B": {"부서", "부서1", "부서2"}, "C": {"사업명", "사업가", "사업나", "기타"},
		"D": {"상태", "완료", "진행", "지연"}, "E": {"근무", "사무실", "현장"}, "F": {"구분", "현장 이슈", "협의 요청"},
		"G": {"시간", "오전", "오후", "종일"},
	}
	must(t, f.SetCellStr("목록", "A1", "※ 목록이 바뀌면 빈 칸에 이어서 추가합니다."))
	for col, vals := range lists {
		for i, v := range vals {
			must(t, f.SetCellStr("목록", fmt.Sprintf("%s%d", col, i+2), v))
		}
	}
	addDV := func(sqref, src string) {
		dv := excelize.NewDataValidation(true)
		dv.Sqref = sqref
		dv.SetSqrefDropList(src)
		must(t, f.AddDataValidation(s, dv))
	}
	addDV("C3", "목록!$A$3:$A$4")
	addDV("E3", "목록!$E$3:$E$4")
	addDV("B18:B22 B26:B29 B7:B14", "목록!$C$3:$C$20")
	addDV("D11:D14", "목록!$D$3:$D$5")        // status rows of today
	addDV("D18:D22 D7:D10", "목록!$G$3:$G$5") // drifted: time of day on today's first rows
	addDV("D26:D29", "목록!$F$3:$F$4")
	buf, err := f.WriteToBuffer()
	must(t, err)
	return buf.Bytes()
}

func intPtr(v int) *int { return &v }

func TestDetectStandardFilledTemplate(t *testing.T) {
	tpl := buildStdTemplate(t)
	info, err := Inspect(tpl, DefaultMapping())
	must(t, err)
	m := info.Mapping
	if !info.Detected || m.Sheet != stdSheet || m.LookupSheet != "목록" || m.LookupHeaderRow != 2 {
		t.Fatalf("sheet %q lookup %q row %d detected %v", m.Sheet, m.LookupSheet, m.LookupHeaderRow, info.Detected)
	}
	if m.DateCell != "A3" || m.AuthorCell != "C3" || m.WorkTypeCell != "E3" || !slices.Contains(m.FormulaCells, "D3") {
		t.Fatalf("header cells date=%s author=%s work=%s formulas=%v", m.DateCell, m.AuthorCell, m.WorkTypeCell, m.FormulaCells)
	}
	wantTables := map[string]string{
		TableToday:    "7/8 A project:B task:C column_d:D note:E",
		TableTomorrow: "18/5 A project:B task:C column_d:D note:E",
		TableIssues:   "26/4 A project:B task:C category:D note:E",
	}
	for name, want := range wantTables {
		if got := describeTable(m.Tables[name]); got != want {
			t.Errorf("table %s = %q, want %q", name, got, want)
		}
	}
	if m.Misc.Cell != "A32" || info.MiscRange() != "A32:E32" {
		t.Fatalf("misc %q / %q", m.Misc.Cell, info.MiscRange())
	}
	if got := strings.Join(m.ClearRanges, " "); got != "B7:E14 B18:E22 B26:E29" {
		t.Fatalf("clear ranges %q", got)
	}
	check := func(field, want string) {
		if got := strings.Join(info.Enums[field], ","); got != want {
			t.Errorf("enum %s = %q, want %q", field, got, want)
		}
	}
	check(FieldProject, "사업가,사업나,기타")
	check(FieldColumnD, "오전,오후,종일")
	check(FieldCategory, "현장 이슈,협의 요청")
	if strings.Join(info.Lookups[LookupStaff], ",") != "직원A,직원B" || strings.Join(info.Lookups[LookupWorkType], ",") != "사무실,현장" {
		t.Fatalf("lookups %v", info.Lookups)
	}
	if len(info.Validations) != 6 || len(info.Drift) != 0 {
		t.Fatalf("validations %d drift %v", len(info.Validations), info.Drift)
	}
	// The status mode reads the live "상태" lookup and flags the time-of-day dropdown.
	sm := DefaultMapping()
	sm.ColumnDMode = ColumnDStatus
	info, err = Inspect(tpl, sm)
	must(t, err)
	if strings.Join(info.Enums[FieldColumnD], ",") != "완료,진행,지연" {
		t.Fatalf("status enum %v (drift %v)", info.Enums[FieldColumnD], info.Drift)
	}
}

func describeTable(t TableMapping) string {
	var cols []string
	for _, c := range t.Columns {
		cols = append(cols, c.Field+":"+c.Col)
	}
	return fmt.Sprintf("%d/%d %s %s", t.StartRow, t.Capacity, t.IndexCol, strings.Join(cols, " "))
}

func TestPatchStandardFilledTemplateClearsYesterday(t *testing.T) {
	tpl := buildStdTemplate(t)
	m := DefaultMapping()
	m.ColumnDMode = ColumnDTimeOfDay
	data := ReportData{
		Date:   time.Date(2026, 12, 17, 9, 0, 0, 0, time.Local),
		Author: "직원B",
		Tables: map[string][]Row{
			TableToday:    {{FieldProject: "사업나", FieldTask: "점검 결과 정리", FieldColumnD: "오후", FieldNote: "새 메모"}},
			TableTomorrow: {{FieldProject: "사업가", FieldTask: "회의 자료 준비", FieldColumnD: "오전"}},
			TableIssues:   {{FieldTask: "장비 수급 지연", FieldCategory: "협의 요청", FieldNote: "담당자 확인"}},
		},
		Misc: []string{"오늘의 전달사항"},
	}
	res, err := Patch(tpl, m, data, PatchOptions{Sanitize: DefaultSanitize()})
	must(t, err)
	if res.Mapping.Sheet != stdSheet {
		t.Fatalf("sheet %q", res.Mapping.Sheet)
	}
	f, err := excelize.OpenReader(bytes.NewReader(res.Data))
	must(t, err)
	defer f.Close()
	tf, err := excelize.OpenReader(bytes.NewReader(tpl))
	must(t, err)
	defer tf.Close()
	s := stdSheet
	raw := func(cell string) string {
		v, _ := f.GetCellValue(s, cell, excelize.Options{RawCellValue: true})
		return v
	}
	want := map[string]string{
		"A3": "46373", "C3": "직원B", "E3": "사무실", "B7": "사업나", "C7": "점검 결과 정리", "D7": "오후", "E7": "새 메모",
		"C8": "", "C18": "회의 자료 준비", "D18": "오전", "C26": "장비 수급 지연", "D26": "협의 요청", "E26": "담당자 확인",
		"A32": "오늘의 전달사항", "A35": stdGuide, "A7": "1", "A14": "8", "A29": "4", "C2": "이름", "A31": "④ 기타 (전달사항)",
	}
	for cell, w := range want {
		if got := raw(cell); got != w {
			t.Errorf("%s = %q, want %q", cell, got, w)
		}
	}
	if v, _ := f.GetCellValue(s, "A3"); v != "2026-12-17" {
		t.Errorf("formatted date %q", v)
	}
	before, _ := tf.GetCellStyle(s, "A3")
	after, _ := f.GetCellStyle(s, "A3")
	if before != after {
		t.Errorf("date style %d -> %d", before, after)
	}
	if fx, _ := f.GetCellFormula(s, "D3"); !strings.HasPrefix(fx, "IFERROR(INDEX(목록!") {
		t.Errorf("department formula lost: %q", fx)
	}
	// Yesterday's text is gone from every part; nothing unreferenced remains.
	if _, unref, err := SharedStringStats(res.Data); err != nil || unref != 0 {
		t.Fatalf("unreferenced shared strings %d (%v)", unref, err)
	}
	for name, b := range entries(t, res.Data) {
		for _, old := range stdOld {
			if bytes.Contains(b, []byte(old)) {
				t.Errorf("%s still contains yesterday's %q", name, old)
			}
		}
	}
	// Structure is preserved.
	for _, sh := range []string{s, "작성예시", "목록"} {
		mb, _ := tf.GetMergeCells(sh)
		ma, _ := f.GetMergeCells(sh)
		if len(mb) != len(ma) {
			t.Errorf("%s merges %d -> %d", sh, len(mb), len(ma))
		}
	}
	dvb, _ := tf.GetDataValidations(s)
	dva, _ := f.GetDataValidations(s)
	if len(dvb) != 6 || len(dva) != len(dvb) {
		t.Errorf("validations %d -> %d", len(dvb), len(dva))
	}
	if w, _ := f.GetColWidth(s, "C"); w != 50 {
		t.Errorf("column C width %v", w)
	}
	if h, _ := f.GetRowHeight(s, 9); h != 26.1 {
		t.Errorf("row 9 height %v", h)
	}
	if v, _ := f.GetCellValue("작성예시", "C7"); !strings.HasPrefix(v, "예시") {
		t.Errorf("example sheet changed: %q", v)
	}
	if lo, err := f.GetPageLayout(s); err != nil || lo.Size == nil || *lo.Size != 9 {
		t.Errorf("A4 page setup lost: %+v %v", lo, err)
	}
	if len(res.Cleared) == 0 || !slices.Contains(res.Cleared, "C8") || !slices.Contains(res.Cleared, "A32") {
		t.Errorf("cleared %v", res.Cleared)
	}
}

func TestDetectLegacyLayoutAndClearPrefilled(t *testing.T) {
	tpl := buildTemplate(t, fixtureOpts{})
	m, err := ResolveMapping(tpl, DefaultMapping())
	must(t, err)
	if m.Sheet != legacySheet || m.DateCell != "B3" || m.AuthorCell != "F3" || m.WorkTypeCell != "" || m.Misc.Cell != "A29" || m.LookupHeaderRow != 1 {
		t.Fatalf("%+v", m)
	}
	want := map[string]string{
		TableToday:    "6/8 A category:B task:C column_d:D project:E note:F",
		TableTomorrow: "16/5 A category:B task:C column_d:D project:E note:F",
		TableIssues:   "23/4 A category:B task:C column_d:D project:E note:F",
	}
	for name, w := range want {
		if got := describeTable(m.Tables[name]); got != w {
			t.Errorf("table %s = %q, want %q", name, got, w)
		}
	}
	if got := strings.Join(m.ClearRanges, " "); got != "B6:F13 B16:F20 B23:F26" {
		t.Fatalf("clear ranges %q", got)
	}
	// An unmapped extra column holding old text is still cleared.
	f, err := excelize.OpenReader(bytes.NewReader(tpl))
	must(t, err)
	must(t, f.SetCellStr(legacySheet, "G5", "추가열"))
	must(t, f.SetCellStr(legacySheet, "G8", oldSecret1))
	buf, err := f.WriteToBuffer()
	must(t, err)
	f.Close()
	res, err := Patch(buf.Bytes(), DefaultMapping(), sampleData(), PatchOptions{})
	must(t, err)
	out, err := excelize.OpenReader(bytes.NewReader(res.Data))
	must(t, err)
	defer out.Close()
	if v, _ := out.GetCellValue(legacySheet, "G8"); v != "" {
		t.Fatalf("unmapped column kept old text %q", v)
	}
	if v, _ := out.GetCellValue(legacySheet, "G5"); v != "추가열" {
		t.Fatalf("header row changed: %q", v)
	}
	if bytes.Contains(entries(t, res.Data)["xl/sharedStrings.xml"], []byte(oldSecret1)) {
		t.Fatal("old text left in sharedStrings")
	}
}

func TestDetectOffUsesMappingVerbatim(t *testing.T) {
	tpl := buildTemplate(t, fixtureOpts{})
	m := DefaultMapping()
	m.Detect = DetectOff
	m.Sheet = legacySheet
	got, err := ResolveMapping(tpl, m)
	must(t, err)
	if got.Tables[TableToday].StartRow != 7 || got.DateCell != "A3" {
		t.Fatalf("detection ran with detect=off: %+v", got)
	}
}

func TestPickReportSheetSkipsAuxSheets(t *testing.T) {
	f := excelize.NewFile()
	defer f.Close()
	must(t, f.SetSheetName("Sheet1", "작성예시"))
	for _, n := range []string{"목록", "보고서"} {
		_, err := f.NewSheet(n)
		must(t, err)
	}
	m := DefaultMapping()
	if got := pickReportSheet(f, m); got != "보고서" {
		t.Fatalf("picked %q", got)
	}
}
