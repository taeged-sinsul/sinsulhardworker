package xlsx

import (
	"bytes"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/xuri/excelize/v2"
)

// Row is one table row keyed by field name (FieldTask, FieldColumnD, ...).
type Row map[string]string

// ReportData is the content written into the template.
type ReportData struct {
	Date     time.Time
	Author   string // written to AuthorCell when non-empty
	WorkType string // written to WorkTypeCell when non-empty (else the template value is kept)
	Tables   map[string][]Row
	Misc     []string // joined with newlines into the misc block
}

// PatchOptions configure the strict writer.
type PatchOptions struct {
	Measurer       TextMeasurer    // nil: EstimateMeasurer
	Sanitize       SanitizeOptions // metadata stripping in stage 2
	SkipFullCalc   bool            // do not force fullCalcOnLoad (formula refresh)
	KeepStage1Only bool            // debugging: skip stage 2 (NOT privacy-safe)
}

// Warning is a non-fatal finding.
type Warning struct {
	Code    string `json:"code"` // slot_overflow | formula_protected | empty_task
	Table   string `json:"table,omitempty"`
	Cell    string `json:"cell,omitempty"`
	Message string `json:"message"`
}

// PatchResult is the validated output workbook.
type PatchResult struct {
	Data       []byte
	Warnings   []Warning
	Written    map[string]string // cell -> literal value written
	RowHeights map[int]float64   // rows whose height was raised
	DateSerial int
	Compact    CompactStats
	Mapping    TemplateMapping // the resolved mapping actually used
	Cleared    []string        // cells whose previous content was removed
}

// ExcelDateSerial converts a calendar date into an Excel serial for the
// 1900 (default) or 1904 date system.
func ExcelDateSerial(t time.Time, date1904 bool) int {
	d := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	epoch := time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)
	if date1904 {
		epoch = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	return int(d.Sub(epoch).Hours() / 24)
}

var (
	reMdLink   = regexp.MustCompile(`\[([^\]]+)\]\([^)]*\)`)
	reMdBullet = regexp.MustCompile(`^\s*(?:[-*+•]\s+|\d+[.)]\s+|#{1,6}\s+)`)
	reMdCheck  = regexp.MustCompile(`^\s*\[(?:[ OoXxVv✓-])\]\s*`)
)

// CleanText strips Markdown artifacts and XML-invalid control characters so
// cells always receive literal plain text.
func CleanText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = reMdLink.ReplaceAllString(s, "$1")
	for _, tok := range []string{"**", "__", "~~", "`"} {
		s = strings.ReplaceAll(s, tok, "")
	}
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		l = reMdBullet.ReplaceAllString(l, "")
		l = reMdCheck.ReplaceAllString(l, "")
		lines[i] = strings.TrimRight(l, " \t")
	}
	s = strings.TrimSpace(strings.Join(lines, "\n"))
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || r >= 0x20 && r != 0xFFFE && r != 0xFFFF {
			return r
		}
		return -1
	}, s)
}

// Patch writes data into a copy of template with the strict two-stage
// writer and returns the reopen-validated workbook bytes. The template may
// be a previously filled report: the layout is resolved from the workbook
// (see ResolveMapping) and every table slot, clear range and the misc block
// is emptied before today's values are written.
func Patch(template []byte, m TemplateMapping, data ReportData, opts PatchOptions) (*PatchResult, error) {
	f, err := openWorkbook(bytes.NewReader(template))
	if err != nil {
		return nil, fmt.Errorf("xlsx: open template: %w", err)
	}
	defer f.Close()
	if m, _, err = resolveMapping(f, m); err != nil {
		return nil, err
	}
	res := &PatchResult{Written: map[string]string{}, RowHeights: map[int]float64{}, Mapping: m}
	warn := func(w Warning) { res.Warnings = append(res.Warnings, w) }

	// Snapshot protected formulas for post-write verification.
	formulas := map[string]string{}
	for _, c := range m.FormulaCells {
		fx, err := f.GetCellFormula(m.Sheet, c)
		if err != nil {
			return nil, err
		}
		formulas[strings.ToUpper(c)] = fx
	}
	isFormula := func(cell string) bool {
		fx, _ := f.GetCellFormula(m.Sheet, cell)
		return fx != ""
	}
	set := func(cell, value string) error {
		if isFormula(cell) {
			warn(Warning{Code: "formula_protected", Cell: cell, Message: "slot holds a formula and was left untouched"})
			return nil
		}
		if value == "" {
			return f.SetCellValue(m.Sheet, cell, nil)
		}
		res.Written[cell] = value
		return f.SetCellStr(m.Sheet, cell, value)
	}

	// Text that was already in the workbook stays as typed. CleanText is for
	// generated Markdown and would strip a user's own "1. " numbering.
	kept := map[string]bool{}
	clean := func(s string) string {
		if v := strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n")); kept[v] {
			return v
		}
		return CleanText(s)
	}

	// 1. Clear every table slot, clear range and the misc block (superseded
	// text is purged from sharedStrings in stage 2). Formulas are kept.
	for _, cell := range clearCells(m) {
		if isFormula(cell) {
			continue
		}
		v, err := f.GetCellValue(m.Sheet, cell, excelize.Options{RawCellValue: true})
		if err != nil {
			return nil, err
		}
		if v == "" {
			continue
		}
		kept[strings.TrimSpace(strings.ReplaceAll(v, "\r\n", "\n"))] = true
		if err := f.SetCellValue(m.Sheet, cell, nil); err != nil {
			return nil, err
		}
		res.Cleared = append(res.Cleared, cell)
	}

	// 2. Header date as a numeric serial: the cell keeps its date style.
	if m.DateCell != "" && !data.Date.IsZero() {
		props, _ := f.GetWorkbookProps()
		res.DateSerial = ExcelDateSerial(data.Date, props.Date1904 != nil && *props.Date1904)
		if isFormula(m.DateCell) {
			warn(Warning{Code: "formula_protected", Cell: m.DateCell, Message: "date cell holds a formula"})
		} else if err := f.SetCellInt(m.Sheet, m.DateCell, int64(res.DateSerial)); err != nil {
			return nil, err
		}
	}
	if m.AuthorCell != "" && data.Author != "" {
		if err := set(m.AuthorCell, CleanText(data.Author)); err != nil {
			return nil, err
		}
	}
	if m.WorkTypeCell != "" && data.WorkType != "" {
		if err := set(m.WorkTypeCell, CleanText(data.WorkType)); err != nil {
			return nil, err
		}
	}

	// 3. Tables.
	measurer := opts.Measurer
	if measurer == nil {
		measurer = EstimateMeasurer{}
	}
	lay, err := newLayout(f, m.Sheet, m.RowHeight)
	if err != nil {
		return nil, err
	}
	for _, name := range orderedTables(m) {
		t := m.Tables[name]
		rows := data.Tables[name]
		if len(rows) > t.Capacity {
			var dropped []string
			for _, r := range rows[t.Capacity:] {
				dropped = append(dropped, r[FieldTask])
			}
			warn(Warning{Code: "slot_overflow", Table: name, Message: fmt.Sprintf("%d rows exceed capacity %d; dropped: %s", len(rows), t.Capacity, strings.Join(dropped, " / "))})
			rows = rows[:t.Capacity]
		}
		for i, row := range rows {
			rowNum := t.StartRow + i
			for _, c := range t.Columns {
				cell := fmt.Sprintf("%s%d", c.Col, rowNum)
				v := clean(row[c.Field])
				if err := set(cell, v); err != nil {
					return nil, err
				}
				lay.need(cell, v, measurer)
			}
			if strings.TrimSpace(row[FieldTask]) == "" {
				warn(Warning{Code: "empty_task", Table: name, Cell: fmt.Sprintf("%s%d", firstTaskCol(t), rowNum), Message: "row has no task text"})
			}
		}
	}
	if m.Misc.Cell != "" {
		var parts []string
		for _, s := range data.Misc {
			if s = clean(s); s != "" {
				parts = append(parts, s)
			}
		}
		v := strings.Join(parts, "\n")
		if err := set(m.Misc.Cell, v); err != nil {
			return nil, err
		}
		lay.need(m.Misc.Cell, v, measurer)
	}

	// 4. Grow wrapped rows (never shrink below the template height).
	if !m.RowHeight.Disabled {
		if err := lay.apply(res.RowHeights); err != nil {
			return nil, err
		}
	}

	buf, err := f.WriteToBuffer()
	if err != nil {
		return nil, err
	}
	stage1 := buf.Bytes()
	if opts.KeepStage1Only {
		res.Data = stage1
		return res, nil
	}
	out, stats, err := rebuild(template, stage1, m.Sheet, opts.Sanitize, !opts.SkipFullCalc)
	if err != nil {
		return nil, err
	}
	res.Compact = stats
	if err := verify(out, m, res, formulas, template); err != nil {
		return nil, err
	}
	res.Data = out
	return res, nil
}

func firstTaskCol(t TableMapping) string {
	for _, c := range t.Columns {
		if c.Field == FieldTask {
			return c.Col
		}
	}
	if len(t.Columns) > 0 {
		return t.Columns[0].Col
	}
	return "A"
}

// layout tracks merged ranges, widths and heights for row-height growth.
type layout struct {
	f      *excelize.File
	sheet  string
	merges []excelize.MergeCell
	needPt map[int]float64 // row -> needed height
	spans  []spanNeed
	opts   RowHeightOptions
}

type spanNeed struct {
	r1, r2 int
	need   float64
}

func newLayout(f *excelize.File, sheet string, opts RowHeightOptions) (*layout, error) {
	merges, err := f.GetMergeCells(sheet)
	if err != nil {
		return nil, err
	}
	return &layout{f: f, sheet: sheet, merges: merges, needPt: map[int]float64{}, opts: opts}, nil
}

func (l *layout) need(cell, text string, ms TextMeasurer) {
	if text == "" {
		return
	}
	c1, r1, _ := excelize.CellNameToCoordinates(cell)
	c2, r2 := c1, r1
	for _, mc := range l.merges {
		if sqrefContains(mc.GetStartAxis()+":"+mc.GetEndAxis(), cell) {
			c1, r1, _ = excelize.CellNameToCoordinates(mc.GetStartAxis())
			c2, r2, _ = excelize.CellNameToCoordinates(mc.GetEndAxis())
			break
		}
	}
	width := 0.0
	for c := c1; c <= c2; c++ {
		name, _ := excelize.ColumnNumberToName(c)
		w, _ := l.f.GetColWidth(l.sheet, name)
		width += w
	}
	font, wrap := 11.0, false
	if id, err := l.f.GetCellStyle(l.sheet, cell); err == nil {
		if st, err := l.f.GetStyle(id); err == nil && st != nil {
			if st.Font != nil && st.Font.Size > 0 {
				font = st.Font.Size
			}
			wrap = st.Alignment != nil && st.Alignment.WrapText
		}
	}
	lines := 1
	if wrap {
		lines = ms.Lines(text, width, font)
	} else if n := strings.Count(text, "\n") + 1; n > 1 {
		lines = n
	}
	if lines <= 1 && l.opts.MinHeightPt == 0 {
		return // the template height already fits one line
	}
	h := rowHeight(lines, font, 0, l.opts)
	if r1 == r2 {
		if h > l.needPt[r1] {
			l.needPt[r1] = h
		}
		return
	}
	l.spans = append(l.spans, spanNeed{r1, r2, h})
}

func (l *layout) apply(raised map[int]float64) error {
	recompute := func(row int, need float64) error {
		cur, err := l.f.GetRowHeight(l.sheet, row)
		if err != nil {
			return err
		}
		target := maxf(need, l.opts.MinHeightPt)
		if target > cur+0.01 {
			if err := l.f.SetRowHeight(l.sheet, row, target); err != nil {
				return err
			}
			raised[row] = target
		}
		return nil
	}
	for row, need := range l.needPt {
		if err := recompute(row, need); err != nil {
			return err
		}
	}
	for _, s := range l.spans {
		total := 0.0
		for r := s.r1; r <= s.r2; r++ {
			h, err := l.f.GetRowHeight(l.sheet, r)
			if err != nil {
				return err
			}
			total += h
		}
		if s.need > total+0.01 {
			last, _ := l.f.GetRowHeight(l.sheet, s.r2)
			if err := recompute(s.r2, last+(s.need-total)); err != nil {
				return err
			}
		}
	}
	return nil
}

func maxf(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

// verify reopens the final workbook and checks every invariant.
func verify(out []byte, m TemplateMapping, res *PatchResult, formulas map[string]string, template []byte) error {
	f, err := openWorkbook(bytes.NewReader(out))
	if err != nil {
		return fmt.Errorf("xlsx: reopen validation: %w", err)
	}
	defer f.Close()
	for cell, want := range formulas {
		got, err := f.GetCellFormula(m.Sheet, cell)
		if err != nil || got != want {
			return fmt.Errorf("xlsx: reopen validation: formula %s changed (%q -> %q)", cell, want, got)
		}
	}
	for cell, want := range res.Written {
		got, err := f.GetCellValue(m.Sheet, cell, excelize.Options{RawCellValue: true})
		if err != nil || got != want {
			return fmt.Errorf("xlsx: reopen validation: %s = %q, want %q", cell, got, want)
		}
	}
	for _, cell := range res.Cleared {
		if _, written := res.Written[cell]; written {
			continue
		}
		if got, _ := f.GetCellValue(m.Sheet, cell, excelize.Options{RawCellValue: true}); got != "" {
			return fmt.Errorf("xlsx: reopen validation: cleared cell %s still holds %q", cell, got)
		}
	}
	if res.DateSerial != 0 {
		got, _ := f.GetCellValue(m.Sheet, m.DateCell, excelize.Options{RawCellValue: true})
		if got != strconv.Itoa(res.DateSerial) {
			return fmt.Errorf("xlsx: reopen validation: date serial %q, want %d", got, res.DateSerial)
		}
		tf, err := openWorkbook(bytes.NewReader(template))
		if err == nil {
			defer tf.Close()
			before, _ := tf.GetCellStyle(m.Sheet, m.DateCell)
			after, _ := f.GetCellStyle(m.Sheet, m.DateCell)
			if before != after {
				return fmt.Errorf("xlsx: reopen validation: date style %d -> %d", before, after)
			}
		}
	}
	if _, unref, err := SharedStringStats(out); err != nil {
		return fmt.Errorf("xlsx: reopen validation: %w", err)
	} else if unref != 0 {
		return fmt.Errorf("xlsx: reopen validation: %d unreferenced shared strings remain", unref)
	}
	return nil
}
