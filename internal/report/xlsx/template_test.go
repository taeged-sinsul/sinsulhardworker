package xlsx

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"
)

// Synthetic fixture only: generic labels, no real company or person data.
const (
	legacySheet = "일일업무보고" // alternative layout: labels left of inputs, rows 6..13 / 16..20 / 23..26
	stdSheet    = "일일보고"   // standard layout: labels above inputs, rows 7..14 / 18..22 / 26..29
)

const (
	oldSecret1 = "OLD-SECRET-TASK-ALPHA"
	oldSecret2 = "이전보고서비밀메모"
	oldAuthor  = "이전작성자"
)

type fixtureOpts struct {
	date1904 bool
	webExt   bool
	noSST    bool
	statusDV bool // column D validation points at the status list
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func buildTemplate(t *testing.T, o fixtureOpts) []byte {
	t.Helper()
	f := excelize.NewFile()
	defer f.Close()
	const s = legacySheet
	must(t, f.SetSheetName("Sheet1", s))
	_, err := f.NewSheet("목록")
	must(t, err)
	_, err = f.NewSheet("작성요령")
	must(t, err)
	if o.date1904 {
		yes := true
		must(t, f.SetWorkbookProps(&excelize.WorkbookPropsOptions{Date1904: &yes}))
	}

	title, _ := f.NewStyle(&excelize.Style{Font: &excelize.Font{Bold: true, Size: 16}, Alignment: &excelize.Alignment{Horizontal: "center"}})
	dateFmt := "yyyy-mm-dd"
	dateStyle, _ := f.NewStyle(&excelize.Style{CustomNumFmt: &dateFmt, Font: &excelize.Font{Color: "1F4E79"}, Border: []excelize.Border{{Type: "bottom", Color: "000000", Style: 1}}})
	wrap, _ := f.NewStyle(&excelize.Style{Alignment: &excelize.Alignment{WrapText: true, Vertical: "top"}, Font: &excelize.Font{Size: 11}})

	must(t, f.SetColWidth(s, "A", "A", 5))
	must(t, f.SetColWidth(s, "B", "B", 12))
	must(t, f.SetColWidth(s, "C", "C", 40))
	must(t, f.SetColWidth(s, "D", "E", 10))
	must(t, f.SetColWidth(s, "F", "F", 20))

	if !o.noSST {
		must(t, f.MergeCell(s, "A1", "F1"))
		must(t, f.SetCellStr(s, "A1", "일일 업무 보고"))
		must(t, f.SetCellStyle(s, "A1", "A1", title))
		must(t, f.SetCellStr(s, "A3", "작성일"))
		must(t, f.SetCellStr(s, "E3", "작성자"))
		must(t, f.SetCellStr(s, "F3", oldAuthor))
		for i, h := range []string{"No", "업무구분", "업무내용", "시간대", "프로젝트", "비고"} {
			for _, r := range []int{5, 15, 22} {
				cell, _ := excelize.CoordinatesToCellName(i+1, r)
				must(t, f.SetCellStr(s, cell, h))
			}
		}
		must(t, f.SetCellStr(s, "A28", "기타"))
	}
	must(t, f.MergeCell(s, "B3", "C3"))
	must(t, f.SetCellInt(s, "B3", 40000))
	must(t, f.SetCellStyle(s, "B3", "C3", dateStyle))
	must(t, f.SetCellFormula(s, "D3", `TEXT(B3,"aaa")`))

	for _, tb := range []struct{ start, n int }{{6, 8}, {16, 5}, {23, 4}} {
		for i := 0; i < tb.n; i++ {
			r := tb.start + i
			must(t, f.SetCellInt(s, fmt.Sprintf("A%d", r), int64(i+1)))
			must(t, f.SetCellStyle(s, fmt.Sprintf("B%d", r), fmt.Sprintf("F%d", r), wrap))
		}
	}
	if !o.noSST {
		must(t, f.SetCellStr(s, "C6", oldSecret1))
		must(t, f.SetCellStr(s, "F7", oldSecret2))
		must(t, f.SetCellStr(s, "C16", oldSecret1)) // same string referenced twice
	}
	must(t, f.MergeCell(s, "A29", "F31"))
	must(t, f.SetCellStyle(s, "A29", "F31", wrap))

	lists := map[string][]string{
		"A": {"작성자", "직원A", "직원B"},
		"B": {"업무구분", "개발", "회의", "문서", "기타"},
		"C": {"프로젝트", "프로젝트가", "프로젝트나"},
		"D": {"시간대", "오전", "오후", "종일"},
		"E": {"진행상태", "완료", "진행중", "예정"},
	}
	if !o.noSST {
		for col, vals := range lists {
			for i, v := range vals {
				must(t, f.SetCellStr("목록", fmt.Sprintf("%s%d", col, i+1), v))
			}
		}
		must(t, f.SetCellStr("작성요령", "A1", "작성 요령: 각 칸에 맞게 입력합니다."))
	}

	addDV := func(sqref, src string) {
		dv := excelize.NewDataValidation(true)
		dv.Sqref = sqref
		dv.SetSqrefDropList(src)
		must(t, f.AddDataValidation(s, dv))
	}
	addDV("B6:B13 B16:B20 B23:B26", "목록!$B$2:$B$5")
	if o.statusDV {
		addDV("D6:D13 D16:D20", "목록!$E$2:$E$4")
	} else {
		addDV("D6:D13 D16:D20", "목록!$D$2:$D$4")
	}
	addDV("E6:E13 E16:E20 E23:E26", "'목록'!$C$2:$C$3")

	buf, err := f.WriteToBuffer()
	must(t, err)
	data := buf.Bytes()
	if o.webExt {
		data = addLeakyParts(t, data)
	}
	return data
}

// addLeakyParts injects a web-extension part, an absPath and doc authors,
// mimicking metadata that Excel adds on real desktops.
func addLeakyParts(t *testing.T, data []byte) []byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	must(t, err)
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	for _, f := range zr.File {
		rc, err := f.Open()
		must(t, err)
		b, err := io.ReadAll(rc)
		rc.Close()
		must(t, err)
		switch f.Name {
		case "[Content_Types].xml":
			b = bytes.Replace(b, []byte("</Types>"), []byte(`<Override PartName="/xl/webextensions/taskpanes.xml" ContentType="application/vnd.ms-office.webextensiontaskpanes+xml"/><Override PartName="/xl/webextensions/webextension1.xml" ContentType="application/vnd.ms-office.webextension+xml"/></Types>`), 1)
		case "_rels/.rels":
			b = bytes.Replace(b, []byte("</Relationships>"), []byte(`<Relationship Id="rIdWx" Type="http://schemas.microsoft.com/office/2011/relationships/webextensiontaskpanes" Target="xl/webextensions/taskpanes.xml"/></Relationships>`), 1)
		case "xl/workbook.xml":
			b = bytes.Replace(b, []byte("<workbookPr"), []byte(`<mc:AlternateContent xmlns:mc="http://schemas.openxmlformats.org/markup-compatibility/2006"><mc:Choice Requires="x15"><x15ac:absPath xmlns:x15ac="http://schemas.microsoft.com/office/spreadsheetml/2010/11/ac" url="C:\Users\someone\Desktop\private-folder\"/></mc:Choice></mc:AlternateContent><workbookPr`), 1)
		case "docProps/core.xml":
			b = bytes.Replace(b, []byte("</cp:coreProperties>"), []byte(`<cp:lastModifiedBy>Desk User</cp:lastModifiedBy></cp:coreProperties>`), 1)
		}
		w, err := zw.Create(f.Name)
		must(t, err)
		_, err = w.Write(b)
		must(t, err)
	}
	for name, body := range map[string]string{
		"xl/webextensions/taskpanes.xml":     `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><wetp:taskpanes xmlns:wetp="http://schemas.microsoft.com/office/webextensions/taskpanes/2010/11"/>`,
		"xl/webextensions/webextension1.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><we:webextension xmlns:we="http://schemas.microsoft.com/office/webextensions/webextension/2010/11" id="{00000000-0000-0000-0000-000000000000}"/>`,
	} {
		w, err := zw.Create(name)
		must(t, err)
		_, err = io.WriteString(w, body)
		must(t, err)
	}
	must(t, zw.Close())
	return out.Bytes()
}

func entries(t *testing.T, data []byte) map[string][]byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	must(t, err)
	out := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		must(t, err)
		b, err := io.ReadAll(rc)
		rc.Close()
		must(t, err)
		out[f.Name] = b
	}
	return out
}

func rawEntries(t *testing.T, data []byte) map[string][]byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	must(t, err)
	out := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.OpenRaw()
		must(t, err)
		b, err := io.ReadAll(rc)
		must(t, err)
		out[f.Name] = b
	}
	return out
}

func sampleData() ReportData {
	return ReportData{
		Date:   time.Date(2026, 12, 16, 9, 30, 0, 0, time.Local),
		Author: "작성자X",
		Tables: map[string][]Row{
			TableToday: {
				{FieldCategory: "개발", FieldTask: "**API** 응답 `캐시` 적용", FieldColumnD: "오전", FieldProject: "프로젝트가", FieldNote: "- [O] 완료"},
				{FieldCategory: "회의", FieldTask: "=1+1", FieldColumnD: "오후"},
			},
			TableTomorrow: {{FieldCategory: "문서", FieldTask: "설계 문서 [초안](http://example.invalid) 검토", FieldColumnD: "종일"}},
			TableIssues:   {{FieldTask: "빌드 시간 증가", FieldNote: "원인 분석 중"}},
		},
		Misc: []string{"참고 사항 하나", "참고 사항 둘"},
	}
}

func TestPatchStrictPreservation(t *testing.T) {
	tpl := buildTemplate(t, fixtureOpts{})
	m := DefaultMapping()
	res, err := Patch(tpl, m, sampleData(), PatchOptions{Sanitize: DefaultSanitize()})
	must(t, err)

	f, err := excelize.OpenReader(bytes.NewReader(res.Data))
	must(t, err)
	defer f.Close()
	s := res.Mapping.Sheet
	if s != legacySheet {
		t.Fatalf("resolved sheet %q", s)
	}
	if fx, _ := f.GetCellFormula(s, "D3"); fx != `TEXT(B3,"aaa")` {
		t.Fatalf("formula changed: %q", fx)
	}
	if raw, _ := f.GetCellValue(s, "B3", excelize.Options{RawCellValue: true}); raw != "46372" || res.DateSerial != 46372 {
		t.Fatalf("date serial = %q / %d", raw, res.DateSerial)
	}
	tf, _ := excelize.OpenReader(bytes.NewReader(tpl))
	defer tf.Close()
	before, _ := tf.GetCellStyle(s, "B3")
	after, _ := f.GetCellStyle(s, "B3")
	if before != after {
		t.Fatalf("date style %d -> %d", before, after)
	}
	if typ, _ := f.GetCellType(s, "B3"); typ == excelize.CellTypeSharedString || typ == excelize.CellTypeInlineString {
		t.Fatal("date must be numeric")
	}
	if v, _ := f.GetCellValue(s, "B3"); v != "2026-12-16" {
		t.Fatalf("formatted date %q", v)
	}
	want := map[string]string{
		"C6": "API 응답 캐시 적용", "F6": "완료", "B6": "개발", "D6": "오전", "E6": "프로젝트가",
		"C7": "=1+1", "C16": "설계 문서 초안 검토", "C23": "빌드 시간 증가", "F23": "원인 분석 중",
		"A29": "참고 사항 하나\n참고 사항 둘", "F3": "작성자X", "F7": "", "A6": "1", "A13": "8",
	}
	for cell, w := range want {
		if got, _ := f.GetCellValue(s, cell, excelize.Options{RawCellValue: true}); got != w {
			t.Errorf("%s = %q, want %q", cell, got, w)
		}
	}
	if fx, _ := f.GetCellFormula(s, "C7"); fx != "" {
		t.Fatal("text must never become a formula")
	}
	merges, _ := f.GetMergeCells(s)
	if len(merges) != 3 {
		t.Fatalf("merges = %v", merges)
	}

	// Zero unreferenced shared strings, and no superseded text anywhere.
	total, unref, err := SharedStringStats(res.Data)
	must(t, err)
	if unref != 0 || total == 0 {
		t.Fatalf("shared strings total=%d unreferenced=%d", total, unref)
	}
	sst := string(entries(t, res.Data)["xl/sharedStrings.xml"])
	if !strings.Contains(sst, fmt.Sprintf(`uniqueCount="%d"`, total)) || !strings.Contains(sst, fmt.Sprintf(`count="%d"`, res.Compact.References)) {
		t.Fatalf("bad counts: %s", sst[:200])
	}
	for name, b := range entries(t, res.Data) {
		for _, secret := range []string{oldSecret1, oldSecret2, oldAuthor} {
			if bytes.Contains(b, []byte(secret)) {
				t.Errorf("%s still contains superseded %q", name, secret)
			}
		}
	}
	if res.Compact.Dropped < 3 {
		t.Errorf("expected superseded strings dropped, stats %+v", res.Compact)
	}

	// Untouched parts are byte-for-byte identical (raw compressed bytes).
	orig, out := rawEntries(t, tpl), rawEntries(t, res.Data)
	for _, name := range []string{"xl/styles.xml", "xl/theme/theme1.xml"} {
		if !bytes.Equal(orig[name], out[name]) {
			t.Errorf("%s was modified", name)
		}
	}
	guide, _ := sheetPart(mustZip(t, tpl), "작성요령")
	lookup, _ := sheetPart(mustZip(t, tpl), "목록")
	for _, name := range []string{guide, lookup} {
		oe, ne := entries(t, tpl)[name], entries(t, res.Data)[name]
		if len(oe) == 0 || !bytes.Equal(stripIdx(oe), stripIdx(ne)) {
			t.Errorf("%s structure changed beyond string indices", name)
		}
	}
	if !bytes.Contains(entries(t, res.Data)["xl/workbook.xml"], []byte(`fullCalcOnLoad="1"`)) {
		t.Error("fullCalcOnLoad not set")
	}
	lv, _ := f.GetCellValue("목록", "B3")
	gv, _ := f.GetCellValue("작성요령", "A1")
	if lv != "회의" || !strings.HasPrefix(gv, "작성 요령") {
		t.Errorf("other sheets lost content: %q %q", lv, gv)
	}
}

func mustZip(t *testing.T, b []byte) *zipPkg {
	p, err := openZip(b)
	must(t, err)
	return p
}

// stripIdx blanks shared-string index values so structure can be compared.
func stripIdx(b []byte) []byte {
	refs, _ := sheetStringRefs(b)
	var out bytes.Buffer
	last := int64(0)
	for _, r := range refs {
		out.Write(b[last:r.start])
		out.WriteString("#")
		last = r.end
	}
	out.Write(b[last:])
	return out.Bytes()
}

func TestStage1AloneLeaksSupersededStrings(t *testing.T) {
	tpl := buildTemplate(t, fixtureOpts{})
	res, err := Patch(tpl, DefaultMapping(), sampleData(), PatchOptions{KeepStage1Only: true})
	must(t, err)
	_, unref, err := SharedStringStats(res.Data)
	must(t, err)
	if unref == 0 || !bytes.Contains(entries(t, res.Data)["xl/sharedStrings.xml"], []byte(oldSecret2)) {
		t.Fatal("expected the stage-1 excelize output to keep superseded strings (the Phase 0 leak)")
	}
}

func TestPatchDate1904AndNoSharedStringsTemplate(t *testing.T) {
	tpl := buildTemplate(t, fixtureOpts{date1904: true, noSST: true})
	if _, ok := entries(t, tpl)["xl/sharedStrings.xml"]; ok {
		t.Skip("excelize wrote a sharedStrings part for an empty table")
	}
	m := DefaultMapping()
	m.LookupSheet = ""
	res, err := Patch(tpl, m, sampleData(), PatchOptions{})
	must(t, err)
	if res.DateSerial != ExcelDateSerial(sampleData().Date, true) || res.DateSerial != 46372-1462 {
		t.Fatalf("1904 serial %d", res.DateSerial)
	}
	f, err := excelize.OpenReader(bytes.NewReader(res.Data))
	must(t, err)
	defer f.Close()
	if v, _ := f.GetCellValue(legacySheet, "C6"); v != "API 응답 캐시 적용" {
		t.Fatalf("C6 = %q", v)
	}
	if v, _ := f.GetCellValue(legacySheet, "B3"); v != "2026-12-16" {
		t.Fatalf("formatted 1904 date %q", v)
	}
}

func TestExcelDateSerial(t *testing.T) {
	if s := ExcelDateSerial(time.Date(1900, 3, 1, 0, 0, 0, 0, time.UTC), false); s != 61 {
		t.Fatal(s)
	}
	if s := ExcelDateSerial(time.Date(1904, 1, 2, 0, 0, 0, 0, time.UTC), true); s != 1 {
		t.Fatal(s)
	}
}

func TestRowHeightExpansion(t *testing.T) {
	tpl := buildTemplate(t, fixtureOpts{})
	m := DefaultMapping()
	data := ReportData{Date: time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC), Tables: map[string][]Row{
		TableToday: {
			{FieldTask: strings.Repeat("긴 업무 설명 문장입니다 ", 12)},
			{FieldTask: "짧음"},
		},
	}, Misc: []string{strings.Repeat("기타 메모 줄\n", 9)}}
	res, err := Patch(tpl, m, data, PatchOptions{})
	must(t, err)
	f, err := excelize.OpenReader(bytes.NewReader(res.Data))
	must(t, err)
	defer f.Close()
	h6, _ := f.GetRowHeight(legacySheet, 6)
	h7, _ := f.GetRowHeight(legacySheet, 7)
	h31, _ := f.GetRowHeight(legacySheet, 31)
	if h6 <= 30 || h7 != 15 {
		t.Fatalf("row heights 6=%v 7=%v", h6, h7)
	}
	if h31 <= 15 || res.RowHeights[31] == 0 {
		t.Fatalf("misc block not expanded: %v %v", h31, res.RowHeights)
	}

	// Injected measurer (e.g. Windows GDI in Wave 2).
	m.RowHeight = RowHeightOptions{LineHeightPt: 20, PaddingPt: 4}
	res, err = Patch(tpl, m, ReportData{Tables: map[string][]Row{TableToday: {{FieldTask: "x"}}}},
		PatchOptions{Measurer: MeasurerFunc(func(string, float64, float64) int { return 5 })})
	must(t, err)
	if res.RowHeights[6] != 104 {
		t.Fatalf("injected measurer height = %v", res.RowHeights[6])
	}
}

func TestSlotOverflowWarning(t *testing.T) {
	tpl := buildTemplate(t, fixtureOpts{})
	var rows []Row
	for i := 1; i <= 10; i++ {
		rows = append(rows, Row{FieldTask: fmt.Sprintf("업무 %d", i)})
	}
	res, err := Patch(tpl, DefaultMapping(), ReportData{Tables: map[string][]Row{TableToday: rows}}, PatchOptions{})
	must(t, err)
	var ov *Warning
	for i := range res.Warnings {
		if res.Warnings[i].Code == "slot_overflow" {
			ov = &res.Warnings[i]
		}
	}
	if ov == nil || ov.Table != TableToday || !strings.Contains(ov.Message, "업무 9 / 업무 10") {
		t.Fatalf("warnings %+v", res.Warnings)
	}
	f, _ := excelize.OpenReader(bytes.NewReader(res.Data))
	defer f.Close()
	if v, _ := f.GetCellValue("일일업무보고", "C13"); v != "업무 8" {
		t.Fatalf("C13 = %q", v)
	}
	if v, _ := f.GetCellValue("일일업무보고", "C14"); v != "" {
		t.Fatalf("overflow leaked into C14: %q", v)
	}
}

func TestInspectTemplate(t *testing.T) {
	tpl := buildTemplate(t, fixtureOpts{})
	path := filepath.Join(t.TempDir(), "template.xlsx")
	must(t, os.WriteFile(path, tpl, 0o600))
	info, err := InspectTemplate(path)
	must(t, err)
	if strings.Join(info.Sheets, ",") != "일일업무보고,목록,작성요령" {
		t.Fatal(info.Sheets)
	}
	if info.FormulaCells["D3"] != `TEXT(B3,"aaa")` || len(info.Merges["일일업무보고"]) != 3 {
		t.Fatalf("%+v", info)
	}
	check := func(field, want string) {
		if got := strings.Join(info.Enums[field], ","); got != want {
			t.Errorf("enum %s = %q, want %q", field, got, want)
		}
	}
	check(FieldCategory, "개발,회의,문서,기타")
	check(FieldColumnD, "오전,오후,종일")
	check(FieldProject, "프로젝트가,프로젝트나")
	if strings.Join(info.Lookups["staff"], ",") != "직원A,직원B" || len(info.Lookups[ColumnDStatus]) != 3 {
		t.Fatalf("lookups %+v", info.Lookups)
	}
	if len(info.Drift) != 0 {
		t.Fatalf("unexpected drift %v", info.Drift)
	}

	// Mode switch to status while the sheet's dropdown still lists times of day.
	m := DefaultMapping()
	m.ColumnDMode = ColumnDStatus
	info, err = Inspect(tpl, m)
	must(t, err)
	if !strings.Contains(strings.Join(info.Drift, "\n"), "column_d") {
		t.Fatalf("expected column_d drift, got %v", info.Drift)
	}
	// A template whose dropdown already points at the status list matches.
	info, err = Inspect(buildTemplate(t, fixtureOpts{statusDV: true}), m)
	must(t, err)
	if strings.Join(info.Enums[FieldColumnD], ",") != "완료,진행중,예정" || len(info.Drift) != 0 {
		t.Fatalf("%v %v", info.Enums, info.Drift)
	}
	// Renamed lookup header and missing sheet are reported, never guessed.
	m = DefaultMapping()
	m.Lookups[FieldProject] = LookupMapping{Header: "과제명"}
	m.FormulaCells = []string{"D3", "F2"}
	info, err = Inspect(tpl, m)
	must(t, err)
	drift := strings.Join(info.Drift, "\n")
	if !strings.Contains(drift, `"과제명" not found`) || !strings.Contains(drift, "F2 has no formula") {
		t.Fatalf("drift %v", info.Drift)
	}
	// A missing mapped sheet falls back to a generic report sheet name...
	m.Sheet = "없는시트"
	info, err = Inspect(tpl, m)
	must(t, err)
	if info.Mapping.Sheet != legacySheet || !info.Detected {
		t.Fatalf("fallback sheet %q detected=%v", info.Mapping.Sheet, info.Detected)
	}
	// ...but with detection off it is an error, never a guess.
	m.Detect = DetectOff
	if _, err := Inspect(tpl, m); err == nil {
		t.Fatal("expected missing sheet error")
	}
}

func TestSanitizeStripsLeakyMetadata(t *testing.T) {
	tpl := buildTemplate(t, fixtureOpts{webExt: true})
	if _, err := excelize.OpenReader(bytes.NewReader(tpl)); err != nil {
		t.Fatal(err)
	}
	res, err := Patch(tpl, DefaultMapping(), sampleData(), PatchOptions{Sanitize: DefaultSanitize()})
	must(t, err)
	e := entries(t, res.Data)
	for name, b := range e {
		if strings.HasPrefix(name, "xl/webextensions/") {
			t.Errorf("web extension part kept: %s", name)
		}
		for _, leak := range []string{"private-folder", "absPath", "Desk User", "webextension"} {
			if bytes.Contains(b, []byte(leak)) {
				t.Errorf("%s still contains %q", name, leak)
			}
		}
	}
	if _, err := excelize.OpenReader(bytes.NewReader(res.Data)); err != nil {
		t.Fatal(err)
	}
	// Without sanitize the metadata survives untouched.
	res, err = Patch(tpl, DefaultMapping(), sampleData(), PatchOptions{})
	must(t, err)
	if _, ok := entries(t, res.Data)["xl/webextensions/taskpanes.xml"]; !ok {
		t.Fatal("parts should be preserved when sanitize is off")
	}
}

func TestWriteNewNeverOverwrites(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "report.xlsx")
	got, err := WriteNew(p, []byte("one"), "")
	must(t, err)
	if got != p {
		t.Fatal(got)
	}
	got, err = WriteNew(p, []byte("two"), OnExistsSuffix)
	must(t, err)
	if got != filepath.Join(dir, "report_2.xlsx") {
		t.Fatal(got)
	}
	if _, err = WriteNew(p, []byte("three"), OnExistsFail); !errors.Is(err, ErrExists) {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "one" {
		t.Fatalf("original overwritten: %q", b)
	}
	left, _ := filepath.Glob(filepath.Join(dir, ".~*"))
	if len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
}

func TestCleanText(t *testing.T) {
	cases := map[string]string{
		"**굵게** `코드`":            "굵게 코드",
		"- [ ] 할 일\n- [O] 완료":    "할 일\n완료",
		"## 제목":                  "제목",
		"[링크](http://x.invalid)": "링크",
		"a\x00b\x07c":            "abc",
		"=SUM(A1)":               "=SUM(A1)",
	}
	for in, want := range cases {
		if got := CleanText(in); got != want {
			t.Errorf("CleanText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMappingValidation(t *testing.T) {
	if err := DefaultMapping().Validate(); err != nil {
		t.Fatal(err)
	}
	m := DefaultMapping()
	m.FormulaCells = []string{"C7"}
	if err := m.Validate(); err == nil {
		t.Fatal("expected protected-cell conflict")
	}
	m = DefaultMapping()
	m.Misc.Cell = "A3"
	if err := m.Validate(); err == nil {
		t.Fatal("expected overlap error")
	}
	m = DefaultMapping()
	m.ClearRanges = []string{"B7:"}
	if err := m.Validate(); err == nil {
		t.Fatal("expected bad clear range error")
	}
	m = DefaultMapping()
	m.Detect = "guess"
	if err := m.Validate(); err == nil {
		t.Fatal("expected bad detect mode error")
	}
	m, err := ParseMapping([]byte(`{"columnDMode":"status","tables":{"today":{"startRow":6,"capacity":6,"indexCol":"A","columns":[{"field":"task","col":"C"}]}}}`))
	must(t, err)
	if m.ColumnDMode != ColumnDStatus || m.Capacity(TableToday) != 6 || m.Capacity(TableTomorrow) != 5 || m.LookupKeyFor(FieldColumnD) != ColumnDStatus {
		t.Fatalf("%+v", m)
	}
	if _, err := ParseMapping([]byte(`{"columnDMode":"weather"}`)); err == nil {
		t.Fatal("expected bad mode error")
	}
}

func TestEstimateMeasurer(t *testing.T) {
	ms := EstimateMeasurer{}
	if n := ms.Lines("short", 40, 11); n != 1 {
		t.Fatal(n)
	}
	if n := ms.Lines(strings.Repeat("가", 40), 40, 11); n != 2 {
		t.Fatalf("40 Hangul in 40 chars = %d lines", n)
	}
	if n := ms.Lines("a\nb\nc", 40, 11); n != 3 {
		t.Fatal(n)
	}
	if n := ms.Lines(strings.Repeat("x", 30), 20, 22); n < 3 {
		t.Fatalf("bigger font must wrap more: %d", n)
	}
}
