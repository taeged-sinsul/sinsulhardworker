package xlsx

import (
	"sort"
	"strings"

	"github.com/xuri/excelize/v2"
)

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
