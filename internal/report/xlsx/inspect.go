package xlsx

import (
	"bytes"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/xuri/excelize/v2"
)

// ValidationInfo is one list data validation on the report sheet.
type ValidationInfo struct {
	Sqref    string   `json:"sqref"`
	Type     string   `json:"type"`
	Formula1 string   `json:"formula1"`
	Values   []string `json:"values,omitempty"` // resolved list values
}

// TemplateInfo is the runtime inspection result of a company template.
type TemplateInfo struct {
	Sheets       []string            `json:"sheets"`
	Merges       map[string][]string `json:"merges"`       // sheet -> ["A1:F1", ...]
	FormulaCells map[string]string   `json:"formulaCells"` // report sheet cell -> formula
	Validations  []ValidationInfo    `json:"validations"`
	Lookups      map[string][]string `json:"lookups"` // lookup key -> values from lookup sheet
	Enums        map[string][]string `json:"enums"`   // report field -> allowed values
	Date1904     bool                `json:"date1904"`
	Drift        []string            `json:"drift,omitempty"`

	// Mapping is the resolved mapping (detected sheet, cells and tables) that
	// Patch will use for this workbook; Detected is true when the table
	// layout came from the sheet rather than the mapping's defaults.
	Mapping  TemplateMapping `json:"mapping"`
	Detected bool            `json:"detected"`
}

// MiscRange returns the misc block as "A32:E32" (or the single cell).
func (info *TemplateInfo) MiscRange() string {
	cell := strings.ToUpper(info.Mapping.Misc.Cell)
	if cell == "" {
		return ""
	}
	for _, mr := range info.Merges[info.Mapping.Sheet] {
		if strings.HasPrefix(mr, cell+":") {
			return mr
		}
	}
	return cell
}

// InspectTemplate inspects the template at path using DefaultMapping with
// layout auto-detection.
func InspectTemplate(path string) (*TemplateInfo, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Inspect(data, DefaultMapping())
}

// Inspect reads sheet names, merges, formulas, list validations and lookup
// enums, and reports drift between the template and the mapping. Nothing is
// hardcoded: every enum comes from the workbook itself.
func Inspect(template []byte, m TemplateMapping) (*TemplateInfo, error) {
	f, err := excelize.OpenReader(bytes.NewReader(template))
	if err != nil {
		return nil, fmt.Errorf("xlsx: open template: %w", err)
	}
	defer f.Close()
	info := &TemplateInfo{Sheets: f.GetSheetList(), Merges: map[string][]string{}, FormulaCells: map[string]string{},
		Lookups: map[string][]string{}, Enums: map[string][]string{}}
	drift := func(format string, a ...any) { info.Drift = append(info.Drift, fmt.Sprintf(format, a...)) }
	if props, err := f.GetWorkbookProps(); err == nil && props.Date1904 != nil {
		info.Date1904 = *props.Date1904
	}
	for _, s := range info.Sheets {
		merges, err := f.GetMergeCells(s)
		if err != nil {
			return nil, err
		}
		for _, mc := range merges {
			info.Merges[s] = append(info.Merges[s], mc.GetStartAxis()+":"+mc.GetEndAxis())
		}
	}
	m, info.Detected, err = resolveMapping(f, m)
	info.Mapping = m
	if err != nil {
		return info, err
	}

	// Formula cells on the report sheet.
	rows, err := f.GetRows(m.Sheet)
	if err != nil {
		return nil, err
	}
	maxRow := len(rows)
	for _, t := range m.Tables {
		if end := t.StartRow + t.Capacity; end > maxRow {
			maxRow = end
		}
	}
	for r := 1; r <= maxRow+5; r++ {
		for c := 1; c <= 30; c++ {
			cell, _ := excelize.CoordinatesToCellName(c, r)
			if fx, _ := f.GetCellFormula(m.Sheet, cell); fx != "" {
				info.FormulaCells[cell] = fx
			}
		}
	}
	for _, c := range m.FormulaCells {
		if _, ok := info.FormulaCells[strings.ToUpper(c)]; !ok {
			drift("protected cell %s has no formula in the template", c)
		}
	}
	for cell := range writableCells(m) {
		if fx, ok := info.FormulaCells[cell]; ok {
			drift("writable slot %s contains formula =%s and will be left untouched", cell, fx)
		}
	}
	if m.DateCell != "" {
		if !isMergeAnchorOrSingle(info.Merges[m.Sheet], m.DateCell) {
			drift("dateCell %s is inside a merged range but is not its anchor", m.DateCell)
		}
	}
	if m.Misc.Cell != "" && !isMergeAnchorOrSingle(info.Merges[m.Sheet], m.Misc.Cell) {
		drift("misc cell %s is inside a merged range but is not its anchor", m.Misc.Cell)
	}

	// Lookup sheet enums.
	if m.LookupSheet != "" {
		if idx, _ := f.GetSheetIndex(m.LookupSheet); idx < 0 {
			drift("lookup sheet %q not found", m.LookupSheet)
		} else {
			for key, lk := range m.Lookups {
				vals, err := readLookup(f, m.LookupSheet, m.LookupHeaderRow, lk)
				if err != nil {
					if !lk.Optional {
						drift("lookup %s: %v", key, err)
					}
					continue
				}
				info.Lookups[key] = vals
			}
		}
	}

	// Data validations on the report sheet (classic and x14 extLst ones).
	// An unreadable list is reported as drift, never fatal.
	dvs, err := f.GetDataValidations(m.Sheet)
	if err != nil {
		drift("validation list: %v", err)
	}
	for _, dv := range dvs {
		if dv == nil {
			continue
		}
		vi := ValidationInfo{Sqref: dv.Sqref, Type: dv.Type, Formula1: cleanListFormula(dv.Formula1)}
		if dv.Type == "list" {
			var lerr error
			if vi.Values, lerr = resolveList(f, m.Sheet, dv.Formula1); lerr != nil {
				drift("validation %s: %v", dv.Sqref, lerr)
			}
		}
		info.Validations = append(info.Validations, vi)
	}

	// Enums per bound field: prefer the live validation list, else the
	// lookup. The first slot is taken in report order (today first).
	fields := map[string]string{} // field -> first slot cell
	for _, name := range orderedTables(m) {
		t := m.Tables[name]
		for _, c := range t.Columns {
			if _, ok := fields[c.Field]; !ok && t.Capacity > 0 {
				fields[c.Field] = fmt.Sprintf("%s%d", c.Col, t.StartRow)
			}
		}
	}
	for field, cell := range fields {
		lookupKey := m.LookupKeyFor(field)
		lookup, hasLookup := info.Lookups[lookupKey]
		var dvVals []string
		var found bool
		for _, v := range info.Validations {
			if v.Type == "list" && sqrefContains(v.Sqref, cell) {
				dvVals, found = v.Values, true
				break
			}
		}
		switch {
		case found && len(dvVals) > 0:
			info.Enums[field] = dvVals
			if hasLookup && !sameSet(dvVals, lookup) {
				drift("validation list for %s (%s) differs from lookup %q", field, cell, lookupKey)
				if field == FieldColumnD && len(lookup) > 0 {
					// The configured column-D mode is explicit user intent.
					info.Enums[field] = lookup
				}
			}
		case hasLookup && len(lookup) > 0:
			info.Enums[field] = lookup
			if _, constrained := m.Lookups[lookupKey]; constrained && field != FieldTask && field != FieldNote {
				drift("no dropdown validation on %s for %s; using lookup %q", cell, field, lookupKey)
			}
		}
	}
	sort.Strings(info.Drift)
	return info, nil
}

func sortedTables(m TemplateMapping) []string {
	var names []string
	for n := range m.Tables {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// orderedTables lists table names in report order (today, tomorrow,
// issues), then any custom tables alphabetically.
func orderedTables(m TemplateMapping) []string {
	var names []string
	for _, n := range []string{TableToday, TableTomorrow, TableIssues} {
		if _, ok := m.Tables[n]; ok {
			names = append(names, n)
		}
	}
	for _, n := range sortedTables(m) {
		if n != TableToday && n != TableTomorrow && n != TableIssues {
			names = append(names, n)
		}
	}
	return names
}

func writableCells(m TemplateMapping) map[string]bool {
	out := map[string]bool{}
	for _, t := range m.Tables {
		for _, c := range t.Columns {
			for r := 0; r < t.Capacity; r++ {
				out[strings.ToUpper(fmt.Sprintf("%s%d", c.Col, t.StartRow+r))] = true
			}
		}
	}
	for _, c := range []string{m.DateCell, m.AuthorCell, m.WorkTypeCell, m.Misc.Cell} {
		if c != "" {
			out[strings.ToUpper(c)] = true
		}
	}
	return out
}

func readLookup(f *excelize.File, sheet string, headerRow int, lk LookupMapping) ([]string, error) {
	if headerRow < 1 {
		headerRow = 1
	}
	col := lk.Col
	if col == "" {
		rows, err := f.GetRows(sheet)
		if err != nil {
			return nil, err
		}
		if len(rows) < headerRow {
			return nil, fmt.Errorf("header row %d missing", headerRow)
		}
		for i, h := range rows[headerRow-1] {
			if matchesLookup(h, lk) {
				col, _ = excelize.ColumnNumberToName(i + 1)
				break
			}
		}
		if col == "" {
			return nil, fmt.Errorf("header %q not found", lk.Header)
		}
	}
	var vals []string
	for r := headerRow + 1; ; r++ {
		v, err := f.GetCellValue(sheet, fmt.Sprintf("%s%d", col, r))
		if err != nil {
			return nil, err
		}
		if v = strings.TrimSpace(v); v == "" {
			break
		}
		vals = append(vals, v)
	}
	return vals, nil
}

// resolveList turns a list validation formula into values: an inline
// "a,b,c" list, a (possibly quoted) sheet range, or a defined name.
func resolveList(f *excelize.File, sheet, formula string) ([]string, error) {
	fx := cleanListFormula(formula)
	if strings.HasPrefix(fx, `"`) && strings.HasSuffix(fx, `"`) && len(fx) >= 2 {
		var out []string
		for _, p := range strings.Split(strings.ReplaceAll(fx[1:len(fx)-1], `""`, `"`), ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
		return out, nil
	}
	if !strings.Contains(fx, "!") && !strings.Contains(fx, ":") {
		for _, dn := range f.GetDefinedName() {
			if strings.EqualFold(dn.Name, fx) {
				fx = strings.TrimPrefix(dn.RefersTo, "=")
				break
			}
		}
	}
	target := sheet
	if i := strings.LastIndex(fx, "!"); i >= 0 {
		target = strings.Trim(fx[:i], "'")
		target = strings.ReplaceAll(target, "''", "'")
		fx = fx[i+1:]
	}
	if !sheetExists(f, target) {
		return nil, fmt.Errorf("list source sheet %q not found", target)
	}
	fx = strings.ReplaceAll(fx, "$", "")
	parts := strings.Split(fx, ":")
	if len(parts) == 1 {
		parts = append(parts, parts[0])
	}
	// Whole-column references ("C:C") span the used rows of the source.
	if c1, e1 := excelize.ColumnNameToNumber(parts[0]); e1 == nil {
		if c2, e2 := excelize.ColumnNameToNumber(parts[1]); e2 == nil {
			rows, err := f.GetRows(target)
			if err != nil {
				return nil, err
			}
			parts = []string{cellName(c1, 1), cellName(c2, max(len(rows), 1))}
		}
	}
	c1, r1, err := excelize.CellNameToCoordinates(parts[0])
	if err != nil {
		return nil, fmt.Errorf("unsupported list source %q", formula)
	}
	c2, r2, err := excelize.CellNameToCoordinates(parts[1])
	if err != nil {
		return nil, fmt.Errorf("unsupported list source %q", formula)
	}
	var out []string
	for r := r1; r <= r2; r++ {
		for c := c1; c <= c2; c++ {
			cell, _ := excelize.CoordinatesToCellName(c, r)
			v, err := f.GetCellValue(target, cell)
			if err != nil {
				return nil, err
			}
			if v = strings.TrimSpace(v); v != "" {
				out = append(out, v)
			}
		}
	}
	return out, nil
}

func sqrefContains(sqref, cell string) bool {
	col, row, err := excelize.CellNameToCoordinates(cell)
	if err != nil {
		return false
	}
	for _, part := range strings.Fields(sqref) {
		ends := strings.Split(strings.ReplaceAll(part, "$", ""), ":")
		c1, r1, err1 := excelize.CellNameToCoordinates(ends[0])
		c2, r2 := c1, r1
		var err2 error
		if len(ends) > 1 {
			c2, r2, err2 = excelize.CellNameToCoordinates(ends[1])
		}
		if err1 == nil && err2 == nil && col >= c1 && col <= c2 && row >= r1 && row <= r2 {
			return true
		}
	}
	return false
}

func isMergeAnchorOrSingle(merges []string, cell string) bool {
	cell = strings.ToUpper(cell)
	for _, m := range merges {
		if sqrefContains(m, cell) {
			return strings.HasPrefix(m, cell+":")
		}
	}
	return true
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	set := map[string]int{}
	for _, x := range a {
		set[x]++
	}
	for _, x := range b {
		if set[x]--; set[x] < 0 {
			return false
		}
	}
	return true
}
