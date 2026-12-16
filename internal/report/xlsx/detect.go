package xlsx

import (
	"bytes"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"
)

// Detect modes of TemplateMapping.Detect.
const (
	DetectAuto = ""    // default: resolve the sheet and layout from the workbook
	DetectOff  = "off" // use the mapping verbatim
)

// Generic daily-report sheet names tried when the mapped sheet is absent.
var reportSheetNames = []string{"일일보고", "일일업무보고", "업무보고", "일일 보고", "일일 업무 보고", "Daily Report", "DailyReport"}

// Sheet-name hints of lookup / example / guide sheets.
var auxSheetHints = []string{"목록", "예시", "요령", "안내", "가이드", "설명", "list", "lookup", "example", "sample", "guide", "help"}

// Section bar keywords (normalized, matched by substring).
var (
	sectionKeywords = []struct {
		table string
		words []string
	}{
		{TableIssues, []string{"이슈", "요청", "건의", "문제점", "issue"}},
		{TableTomorrow, []string{"내일", "명일", "익일", "tomorrow"}},
		{TableToday, []string{"오늘", "금일", "당일", "today"}},
	}
	miscKeywords = []string{"기타", "전달사항", "특이사항", "misc", "other"}
)

// Column header keywords, checked in this order (normalized substring match).
var columnKeywords = []struct {
	field string
	words []string
}{
	{FieldNote, []string{"비고", "필요", "메모", "참고", "remark", "note", "comment"}},
	{FieldCategory, []string{"구분", "분류", "유형", "카테고리", "category"}},
	{FieldProject, []string{"사업", "프로젝트", "과제", "project"}},
	{FieldColumnD, []string{"시간", "상태", "진행", "진척", "time", "status", "progress"}},
	{FieldTask, []string{"내용", "한일", "할일", "업무", "작업", "task", "work", "todo"}},
}

var indexHeaders = []string{"no", "번호", "순번", "#"}

// Header label kinds (normalized prefix match on short cells).
const (
	labelDate     = "date"
	labelAuthor   = "author"
	labelDept     = "dept"
	labelWorkType = "workType"
)

var headerLabels = []struct {
	kind  string
	words []string
}{
	{labelDate, []string{"작성일", "날짜", "일자", "보고일", "date"}},
	{labelAuthor, []string{"작성자", "성명", "이름", "담당자", "name", "author"}},
	{labelDept, []string{"부서", "소속", "dept", "department"}},
	{labelWorkType, []string{"근무", "worktype"}},
}

// normKey lowercases s and drops spaces, punctuation, symbols and circled
// numbers so labels like "① 오늘 한 일" and "오늘한일" compare equal.
func normKey(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r), unicode.IsPunct(r), unicode.IsSymbol(r), r >= 0x2460 && r <= 0x24FF:
			return -1
		}
		return unicode.ToLower(r)
	}, s)
}

func containsAnyKey(s string, words []string) bool {
	for _, w := range words {
		if strings.Contains(s, normKey(w)) {
			return true
		}
	}
	return false
}

func sectionOf(text string) string {
	k := normKey(text)
	if k == "" || utf8.RuneCountInString(k) > 40 {
		return ""
	}
	for _, s := range sectionKeywords {
		if containsAnyKey(k, s.words) {
			return s.table
		}
	}
	return ""
}

func isMiscBar(text string) bool {
	k := normKey(text)
	return k != "" && utf8.RuneCountInString(k) <= 40 && containsAnyKey(k, miscKeywords)
}

func headerLabelKind(text string) string {
	k := normKey(text)
	if k == "" || utf8.RuneCountInString(k) > 10 {
		return ""
	}
	for _, l := range headerLabels {
		for _, w := range l.words {
			if strings.HasPrefix(k, normKey(w)) {
				return l.kind
			}
		}
	}
	return ""
}

// fieldOf maps a column header text to a report field ("" if unknown,
// "#" for an index column).
func fieldOf(text string) string {
	k := normKey(text)
	if k == "" {
		return ""
	}
	for _, w := range indexHeaders {
		if k == w {
			return "#"
		}
	}
	for _, c := range columnKeywords {
		if containsAnyKey(k, c.words) {
			return c.field
		}
	}
	return ""
}

// grid is a read-only view of one worksheet.
type grid struct {
	f      *excelize.File
	sheet  string
	rows   [][]string
	merges []excelize.MergeCell
	maxCol int
}

func readGrid(f *excelize.File, sheet string) (*grid, error) {
	rows, err := f.GetRows(sheet)
	if err != nil {
		return nil, err
	}
	merges, err := f.GetMergeCells(sheet)
	if err != nil {
		return nil, err
	}
	g := &grid{f: f, sheet: sheet, rows: rows, merges: merges}
	for _, r := range rows {
		if len(r) > g.maxCol {
			g.maxCol = len(r)
		}
	}
	return g, nil
}

func (g *grid) text(col, row int) string {
	if row < 1 || row > len(g.rows) || col < 1 || col > len(g.rows[row-1]) {
		return ""
	}
	return strings.TrimSpace(g.rows[row-1][col-1])
}

func (g *grid) formula(col, row int) string {
	cell, err := excelize.CoordinatesToCellName(col, row)
	if err != nil {
		return ""
	}
	fx, _ := g.f.GetCellFormula(g.sheet, cell)
	return fx
}

func (g *grid) filled(col, row int) bool { return g.text(col, row) != "" || g.formula(col, row) != "" }

// span returns the merged range containing (col,row), or the cell itself.
func (g *grid) span(col, row int) (c1, r1, c2, r2 int) {
	cell, _ := excelize.CoordinatesToCellName(col, row)
	for _, mc := range g.merges {
		if sqrefContains(mc.GetStartAxis()+":"+mc.GetEndAxis(), cell) {
			c1, r1, _ = excelize.CellNameToCoordinates(mc.GetStartAxis())
			c2, r2, _ = excelize.CellNameToCoordinates(mc.GetEndAxis())
			return
		}
	}
	return col, row, col, row
}

func (g *grid) isMergeMember(col, row int) bool {
	c1, r1, _, _ := g.span(col, row)
	return c1 != col || r1 != row
}

// firstText returns the first non-empty cell text of a row.
func (g *grid) firstText(row int) (string, int) {
	if row < 1 || row > len(g.rows) {
		return "", 0
	}
	for i, v := range g.rows[row-1] {
		if v = strings.TrimSpace(v); v != "" {
			return v, i + 1
		}
	}
	return "", 0
}

func cellName(col, row int) string {
	c, _ := excelize.CoordinatesToCellName(col, row)
	return c
}

func colName(col int) string {
	c, _ := excelize.ColumnNumberToName(col)
	return c
}

type rowRun struct{ start, end int } // inclusive, 1-based

func indexValue(s string) (int, bool) {
	s = strings.TrimSuffix(strings.TrimSpace(s), ".")
	n, err := strconv.Atoi(s)
	return n, err == nil
}

// indexRuns finds runs of rows numbered 1, 2, 3, ... in one column.
func indexRuns(g *grid, col int) []rowRun {
	var runs []rowRun
	for r := 1; r <= len(g.rows); {
		if n, ok := indexValue(g.text(col, r)); ok && n == 1 {
			e := r
			for {
				v, ok := indexValue(g.text(col, e+1))
				if !ok || v != e+2-r {
					break
				}
				e++
			}
			if e > r {
				runs = append(runs, rowRun{r, e})
			}
			r = e + 1
			continue
		}
		r++
	}
	return runs
}

// validationRuns derives table row ranges from multi-row list validations.
func validationRuns(dvs []*excelize.DataValidation) []rowRun {
	var spans []rowRun
	for _, dv := range dvs {
		if dv == nil || dv.Type != "list" {
			continue
		}
		for _, part := range strings.Fields(dv.Sqref) {
			_, r1, _, r2, ok := parseRange(part)
			if ok && r2 > r1 {
				spans = append(spans, rowRun{r1, r2})
			}
		}
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	var out []rowRun
	for _, s := range spans {
		if n := len(out); n > 0 && s.start <= out[n-1].end+1 {
			if s.end > out[n-1].end {
				out[n-1].end = s.end
			}
			continue
		}
		out = append(out, s)
	}
	return out
}

func parseRange(ref string) (c1, r1, c2, r2 int, ok bool) {
	ends := strings.Split(strings.ReplaceAll(ref, "$", ""), ":")
	var err error
	if c1, r1, err = excelize.CellNameToCoordinates(ends[0]); err != nil {
		return 0, 0, 0, 0, false
	}
	c2, r2 = c1, r1
	if len(ends) > 1 {
		if c2, r2, err = excelize.CellNameToCoordinates(ends[1]); err != nil {
			return 0, 0, 0, 0, false
		}
	}
	return c1, r1, c2, r2, true
}

func sheetExists(f *excelize.File, name string) bool {
	if name == "" {
		return false
	}
	idx, _ := f.GetSheetIndex(name)
	return idx >= 0
}

func isAuxSheet(name string) bool {
	return containsAnyKey(normKey(name), auxSheetHints)
}

// pickReportSheet resolves the report sheet: the mapped name, a generic
// daily-report name, a sheet named like a report, then the best visible
// sheet that is not a lookup/example/guide sheet.
func pickReportSheet(f *excelize.File, m TemplateMapping) string {
	if sheetExists(f, m.Sheet) {
		return m.Sheet
	}
	sheets := f.GetSheetList()
	for _, cand := range reportSheetNames {
		for _, s := range sheets {
			if normKey(s) == normKey(cand) {
				return s
			}
		}
	}
	var visible []string
	for _, s := range sheets {
		if v, err := f.GetSheetVisible(s); err == nil && v {
			visible = append(visible, s)
		}
	}
	if len(visible) == 0 {
		visible = sheets
	}
	best, bestScore := "", -1
	for _, s := range visible {
		if s == m.LookupSheet {
			continue
		}
		score := 0
		if !isAuxSheet(s) {
			score += 4
		}
		if containsAnyKey(normKey(s), []string{"보고", "report", "일지"}) {
			score += 2
		}
		if g, err := readGrid(f, s); err == nil && len(indexRuns(g, 1)) > 0 {
			score++
		}
		if score > bestScore {
			best, bestScore = s, score
		}
	}
	if best == "" && len(sheets) > 0 {
		best = sheets[0]
	}
	return best
}

// listSourceSheet returns the sheet a list validation formula points at.
func listSourceSheet(formula string) string {
	fx := cleanListFormula(formula)
	if i := strings.LastIndex(fx, "!"); i >= 0 {
		return strings.ReplaceAll(strings.Trim(fx[:i], "'"), "''", "'")
	}
	return ""
}

func cleanListFormula(formula string) string {
	fx := strings.TrimSpace(formula)
	fx = strings.TrimSuffix(strings.TrimPrefix(fx, "<xm:f>"), "</xm:f>")
	return strings.TrimPrefix(strings.TrimSpace(fx), "=")
}

// pickLookupSheet keeps the mapped lookup sheet when present, else uses the
// sheet most referenced by the report sheet's dropdowns, else a sheet named
// like a list.
func pickLookupSheet(f *excelize.File, m TemplateMapping, dvs []*excelize.DataValidation) string {
	if m.LookupSheet == "" || sheetExists(f, m.LookupSheet) {
		return m.LookupSheet
	}
	count := map[string]int{}
	best := ""
	for _, dv := range dvs {
		if dv == nil || dv.Type != "list" {
			continue
		}
		if s := listSourceSheet(dv.Formula1); s != "" && s != m.Sheet && sheetExists(f, s) {
			count[s]++
			if count[s] > count[best] {
				best = s
			}
		}
	}
	if best != "" {
		return best
	}
	for _, s := range f.GetSheetList() {
		if s != m.Sheet && containsAnyKey(normKey(s), []string{"목록", "리스트", "list", "lookup", "코드"}) {
			return s
		}
	}
	return m.LookupSheet
}

func lookupNames(lk LookupMapping) []string {
	return append([]string{lk.Header}, lk.Aliases...)
}

func matchesLookup(text string, lk LookupMapping) bool {
	k := normKey(text)
	if k == "" {
		return false
	}
	for _, n := range lookupNames(lk) {
		if n != "" && k == normKey(n) {
			return true
		}
	}
	return false
}

// detectLookupHeaderRow picks the row (1..10) of the lookup sheet holding
// the most lookup headers; 0 if none matches.
func detectLookupHeaderRow(f *excelize.File, m TemplateMapping) int {
	if !sheetExists(f, m.LookupSheet) {
		return 0
	}
	rows, err := f.GetRows(m.LookupSheet)
	if err != nil {
		return 0
	}
	best, bestN := 0, 0
	for r := 0; r < len(rows) && r < 10; r++ {
		n := 0
		for _, v := range rows[r] {
			for _, lk := range m.Lookups {
				if lk.Col == "" && matchesLookup(v, lk) {
					n++
					break
				}
			}
		}
		if n > bestN {
			best, bestN = r+1, n
		}
	}
	return best
}

// fieldForLookupKey maps a lookup key to the report field it constrains.
func fieldForLookupKey(key string) string {
	switch key {
	case ColumnDTimeOfDay, ColumnDStatus:
		return FieldColumnD
	case FieldCategory, FieldProject:
		return key
	}
	return ""
}

// validationField infers the field of a dropdown column from the header of
// the list it points at (e.g. 목록!$C$3:$C$42 under "사업명" -> project).
func validationField(f *excelize.File, m TemplateMapping, dv *excelize.DataValidation) string {
	fx := cleanListFormula(dv.Formula1)
	sheet := listSourceSheet(dv.Formula1)
	if i := strings.LastIndex(fx, "!"); i >= 0 {
		fx = fx[i+1:]
	}
	if sheet == "" || !sheetExists(f, sheet) {
		return ""
	}
	c1, r1, _, _, ok := parseRange(fx)
	if !ok {
		return ""
	}
	var headers []string
	if r1 > 1 {
		h, _ := f.GetCellValue(sheet, cellName(c1, r1-1))
		headers = append(headers, h)
	}
	if sheet == m.LookupSheet && m.LookupHeaderRow > 0 && m.LookupHeaderRow != r1-1 {
		h, _ := f.GetCellValue(sheet, cellName(c1, m.LookupHeaderRow))
		headers = append(headers, h)
	}
	keys := make([]string, 0, len(m.Lookups))
	for k := range m.Lookups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, h := range headers {
		for _, k := range keys {
			if matchesLookup(h, m.Lookups[k]) {
				if fld := fieldForLookupKey(k); fld != "" {
					return fld
				}
			}
		}
		if fld := fieldOf(h); fld != "" && fld != "#" {
			return fld
		}
	}
	return ""
}

func listValidationAt(dvs []*excelize.DataValidation, cell string) *excelize.DataValidation {
	for _, dv := range dvs {
		if dv != nil && dv.Type == "list" && sqrefContains(dv.Sqref, cell) {
			return dv
		}
	}
	return nil
}

// isDateStyle reports whether a cell style uses a date number format.
func isDateStyle(f *excelize.File, sheet, cell string) bool {
	id, err := f.GetCellStyle(sheet, cell)
	if err != nil || id == 0 {
		return false
	}
	st, err := f.GetStyle(id)
	if err != nil || st == nil {
		return false
	}
	if st.CustomNumFmt != nil {
		fm := strings.ToLower(*st.CustomNumFmt)
		var b strings.Builder
		quoted := false
		for _, r := range fm {
			if r == '"' {
				quoted = !quoted
				continue
			}
			if !quoted {
				b.WriteRune(r)
			}
		}
		fm = b.String()
		return strings.Contains(fm, "y") || strings.Contains(fm, "d") && strings.Contains(fm, "m")
	}
	n := st.NumFmt
	return n >= 14 && n <= 17 || n == 22 || n >= 27 && n <= 36 || n >= 50 && n <= 58
}

// ResolveMapping adapts m to the workbook: it resolves the report and lookup
// sheets and, unless m.Detect is "off", detects the header cells, the
// numbered tables, the misc block and the ranges cleared before writing.
func ResolveMapping(template []byte, m TemplateMapping) (TemplateMapping, error) {
	f, err := excelize.OpenReader(bytes.NewReader(template))
	if err != nil {
		return m, fmt.Errorf("xlsx: open template: %w", err)
	}
	defer f.Close()
	rm, _, err := resolveMapping(f, m)
	return rm, err
}

// resolveMapping returns the resolved mapping and whether a table layout
// was detected from the sheet (false: the mapping's layout is used).
func resolveMapping(f *excelize.File, m TemplateMapping) (TemplateMapping, bool, error) {
	if m.Detect == DetectOff {
		if !sheetExists(f, m.Sheet) {
			return m, false, fmt.Errorf("xlsx: report sheet %q not found (sheets: %s)", m.Sheet, strings.Join(f.GetSheetList(), ", "))
		}
		return m, false, m.Validate()
	}
	sheet := pickReportSheet(f, m)
	if sheet == "" {
		return m, false, fmt.Errorf("xlsx: report sheet %q not found (sheets: %s)", m.Sheet, strings.Join(f.GetSheetList(), ", "))
	}
	m.Sheet = sheet
	g, err := readGrid(f, sheet)
	if err != nil {
		return m, false, err
	}
	dvs, _ := f.GetDataValidations(sheet) // unreadable validations only weaken detection
	m.LookupSheet = pickLookupSheet(f, m, dvs)
	if row := detectLookupHeaderRow(f, m); row > 0 {
		m.LookupHeaderRow = row
	}
	detected := detectLayout(f, g, dvs, &m)
	return m, detected, m.Validate()
}

// detectLayout rewrites the tables, header cells, misc block and clear
// ranges of m from the sheet. It returns false (leaving m untouched) when
// no numbered or dropdown-backed table is found.
func detectLayout(f *excelize.File, g *grid, dvs []*excelize.DataValidation, m *TemplateMapping) bool {
	indexCol := 0
	var runs []rowRun
	for c := 1; c <= 3 && runs == nil; c++ {
		if r := indexRuns(g, c); len(r) > 0 {
			indexCol, runs = c, r
		}
	}
	if runs == nil {
		runs = validationRuns(dvs)
	}
	if len(runs) == 0 {
		return false
	}

	// Assign runs to tables: section bars first, then document order.
	keys := make([]string, len(runs))
	used := map[string]bool{}
	for i, run := range runs {
		floor := 0
		if i > 0 {
			floor = runs[i-1].end
		}
		for r := run.start - 1; r > floor && r >= run.start-3; r-- {
			t, _ := g.firstText(r)
			if k := sectionOf(t); k != "" {
				if !used[k] {
					keys[i], used[k] = k, true
				}
				break
			}
		}
	}
	for i := range runs {
		if keys[i] != "" {
			continue
		}
		for _, k := range []string{TableToday, TableTomorrow, TableIssues} {
			if !used[k] {
				keys[i], used[k] = k, true
				break
			}
		}
	}

	defaults := m.Tables
	tables := map[string]TableMapping{}
	var clear []string
	lastEnd := 0
	for i, run := range runs {
		key := keys[i]
		if key == "" {
			continue
		}
		cols, clearCols := detectColumns(f, g, dvs, m, run, indexCol, defaults[key].Columns)
		if len(cols) == 0 {
			continue
		}
		t := TableMapping{StartRow: run.start, Capacity: run.end - run.start + 1, Columns: cols}
		if indexCol > 0 {
			t.IndexCol = colName(indexCol)
		}
		tables[key] = t
		clear = append(clear, clearRanges(clearCols, run)...)
		if run.end > lastEnd {
			lastEnd = run.end
		}
	}
	if len(tables) == 0 {
		return false
	}
	firstStart := runs[0].start
	for _, t := range tables {
		if t.StartRow < firstStart {
			firstStart = t.StartRow
		}
	}

	// Header region: rows above the first table's column-header row.
	headerEnd := firstStart - 2
	if headerEnd < 1 {
		headerEnd = firstStart - 1
	}
	cells := detectHeaderCells(f, g, headerEnd)
	plausible := func(cell string) bool {
		c, r, err := excelize.CellNameToCoordinates(cell)
		return err == nil && r <= headerEnd && !g.isMergeMember(c, r) && g.formula(c, r) == "" && headerLabelKind(g.text(c, r)) == ""
	}
	pick := func(kind, fallback string) string {
		if c, ok := cells[kind]; ok {
			return c
		}
		if fallback != "" && plausible(fallback) {
			return fallback
		}
		return ""
	}
	date := pick(labelDate, "")
	if date == "" {
		date = dateStyledCell(f, g, headerEnd)
	}
	if date == "" {
		date = pick("", m.DateCell)
	}
	author := pick(labelAuthor, m.AuthorCell)
	work := pick(labelWorkType, m.WorkTypeCell)
	if author == date {
		author = ""
	}
	if work == date || work == author {
		work = ""
	}

	// Header formulas (e.g. a department lookup) are protected.
	formulas := map[string]bool{}
	var formulaCells []string
	addFormula := func(cell string) {
		cell = strings.ToUpper(cell)
		if !formulas[cell] {
			formulas[cell] = true
			formulaCells = append(formulaCells, cell)
		}
	}
	for r := 1; r <= headerEnd; r++ {
		for c := 1; c <= g.maxCol+1; c++ {
			if g.formula(c, r) != "" {
				addFormula(cellName(c, r))
			}
		}
	}
	for _, kind := range []string{labelDate, labelAuthor, labelWorkType} {
		if c, ok := cells[kind]; ok && formulas[strings.ToUpper(c)] {
			switch kind {
			case labelDate:
				date = ""
			case labelAuthor:
				author = ""
			case labelWorkType:
				work = ""
			}
		}
	}

	misc := detectMisc(g, lastEnd)

	next := *m
	next.Tables = tables
	next.DateCell, next.AuthorCell, next.WorkTypeCell = date, author, work
	next.Misc = BlockMapping{Cell: misc, Capacity: 0}
	if misc != "" {
		next.Misc.Capacity = 1
	}
	next.ClearRanges = clear
	writable := writableCells(next)
	for _, c := range m.FormulaCells {
		if !writable[strings.ToUpper(c)] {
			addFormula(c)
		}
	}
	next.FormulaCells = formulaCells
	*m = next
	return true
}

// detectColumns binds the columns of one table. The column-header row
// directly above the run names the fields; dropdown sources and the
// mapping's defaults fill the gaps. clearCols lists every non-index column
// whose old content is cleared before writing.
func detectColumns(f *excelize.File, g *grid, dvs []*excelize.DataValidation, m *TemplateMapping, run rowRun, indexCol int, defaults []ColumnBinding) (cols []ColumnBinding, clearCols []int) {
	assigned := map[string]bool{}
	taken := map[int]bool{}
	bind := func(col int, field string) {
		if field == "" || field == "#" || assigned[field] || taken[col] {
			return
		}
		assigned[field], taken[col] = true, true
		cols = append(cols, ColumnBinding{Field: field, Col: colName(col)})
	}
	hr := run.start - 1
	headers := map[int]string{}
	if hr >= 1 && hr <= len(g.rows) {
		for c := 1; c <= len(g.rows[hr-1]); c++ {
			if c == indexCol || g.isMergeMember(c, hr) {
				continue
			}
			if t := g.text(c, hr); t != "" {
				if _, isNum := indexValue(t); !isNum {
					headers[c] = t
				}
			}
		}
	}
	maxCol := g.maxCol
	if len(headers) >= 2 {
		var hcols []int
		for c := range headers {
			hcols = append(hcols, c)
		}
		sort.Ints(hcols)
		for _, c := range hcols {
			fld := fieldOf(headers[c])
			if fld == "#" {
				continue
			}
			clearCols = append(clearCols, c)
			bind(c, fld)
		}
		for _, c := range hcols {
			if !taken[c] && fieldOf(headers[c]) != "#" {
				if dv := listValidationAt(dvs, cellName(c, run.start)); dv != nil {
					bind(c, validationField(f, *m, dv))
				}
			}
		}
	} else {
		if maxCol < 6 {
			maxCol = 6
		}
		for c := 1; c <= maxCol; c++ {
			if c == indexCol {
				continue
			}
			if dv := listValidationAt(dvs, cellName(c, run.start)); dv != nil {
				bind(c, validationField(f, *m, dv))
			}
		}
		for _, d := range defaults {
			c, err := excelize.ColumnNameToNumber(d.Col)
			if err == nil && c != indexCol {
				bind(c, d.Field)
			}
		}
		for _, b := range cols {
			c, _ := excelize.ColumnNameToNumber(b.Col)
			clearCols = append(clearCols, c)
		}
		sort.Ints(clearCols)
	}
	sort.Slice(cols, func(i, j int) bool {
		a, _ := excelize.ColumnNameToNumber(cols[i].Col)
		b, _ := excelize.ColumnNameToNumber(cols[j].Col)
		return a < b
	})
	return cols, clearCols
}

// clearRanges turns sorted column numbers into "B7:E14"-style ranges.
func clearRanges(cols []int, run rowRun) []string {
	var out []string
	for i := 0; i < len(cols); {
		j := i
		for j+1 < len(cols) && cols[j+1] == cols[j]+1 {
			j++
		}
		out = append(out, cellName(cols[i], run.start)+":"+cellName(cols[j], run.end))
		i = j + 1
	}
	return out
}

// detectHeaderCells finds labelled header inputs (date, author, department,
// work type). The input is the cell right of the label, or the cell below it
// when labels are stacked in a row above their inputs.
func detectHeaderCells(f *excelize.File, g *grid, headerEnd int) map[string]string {
	type label struct {
		kind         string
		row          int
		right, below [2]int
		dir          string
	}
	var labels []*label
	seen := map[string]bool{}
	for r := 1; r <= headerEnd; r++ {
		if t, _ := g.firstText(r); sectionOf(t) != "" {
			continue
		}
		if r > len(g.rows) {
			break
		}
		for c := 1; c <= len(g.rows[r-1]); c++ {
			kind := headerLabelKind(g.text(c, r))
			if kind == "" || seen[kind] || g.isMergeMember(c, r) {
				continue
			}
			seen[kind] = true
			_, _, c2, r2 := g.span(c, r)
			l := &label{kind: kind, row: r, right: [2]int{c2 + 1, r}}
			bc, br, _, _ := g.span(c, r2+1)
			l.below = [2]int{bc, br}
			rt := g.text(l.right[0], r)
			switch {
			case rt != "" && headerLabelKind(rt) != "":
				l.dir = "below"
			case g.filled(l.right[0], r):
				l.dir = "right"
			}
			labels = append(labels, l)
		}
	}
	rowDir := map[int]string{}
	for _, l := range labels {
		if l.dir == "below" {
			rowDir[l.row] = "below"
		}
	}
	out := map[string]string{}
	for _, l := range labels {
		if l.dir == "" {
			switch {
			case rowDir[l.row] == "below":
				l.dir = "below"
			case g.filled(l.below[0], l.below[1]) && headerLabelKind(g.text(l.below[0], l.below[1])) == "" && l.below[1] <= headerEnd:
				l.dir = "below"
			default:
				l.dir = "right"
			}
		}
		at := l.right
		if l.dir == "below" {
			at = l.below
		}
		if at[1] > headerEnd || at[1] < 1 {
			continue
		}
		out[l.kind] = cellName(at[0], at[1])
	}
	return out
}

// dateStyledCell returns the first header cell formatted as a date.
func dateStyledCell(f *excelize.File, g *grid, headerEnd int) string {
	for r := 1; r <= headerEnd; r++ {
		for c := 1; c <= g.maxCol+1; c++ {
			if g.isMergeMember(c, r) || headerLabelKind(g.text(c, r)) != "" || g.formula(c, r) != "" {
				continue
			}
			if isDateStyle(f, g.sheet, cellName(c, r)) {
				return cellName(c, r)
			}
		}
	}
	return ""
}

// detectMisc finds the free-text block below the last table: the cell under
// a "기타" bar, else the first empty multi-cell merge.
func detectMisc(g *grid, after int) string {
	for r := after + 1; r <= len(g.rows); r++ {
		t, c := g.firstText(r)
		if t == "" || c > 2 || !isMiscBar(t) {
			continue
		}
		ac, ar, _, _ := g.span(c, r+1)
		if g.formula(ac, ar) == "" {
			return cellName(ac, ar)
		}
		break
	}
	type cand struct{ c, r int }
	var best *cand
	for _, mc := range g.merges {
		c1, r1, _ := excelize.CellNameToCoordinates(mc.GetStartAxis())
		c2, r2, _ := excelize.CellNameToCoordinates(mc.GetEndAxis())
		if r1 <= after || g.text(c1, r1) != "" || g.formula(c1, r1) != "" || (r2 == r1 && c2-c1 < 2) {
			continue
		}
		if best == nil || r1 < best.r || r1 == best.r && c1 < best.c {
			best = &cand{c1, r1}
		}
	}
	if best != nil {
		return cellName(best.c, best.r)
	}
	return ""
}

// clearCells lists every cell emptied before writing: table slots, the
// detected clear ranges and the misc block.
func clearCells(m TemplateMapping) []string {
	set := writableCells(m)
	for _, c := range []string{m.DateCell, m.AuthorCell, m.WorkTypeCell} {
		delete(set, strings.ToUpper(c))
	}
	for _, rg := range m.ClearRanges {
		c1, r1, c2, r2, ok := parseRange(rg)
		if !ok {
			continue
		}
		for r := r1; r <= r2; r++ {
			for c := c1; c <= c2; c++ {
				set[cellName(c, r)] = true
			}
		}
	}
	out := make([]string, 0, len(set))
	for c := range set {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}
