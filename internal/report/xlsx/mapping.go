package xlsx

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/xuri/excelize/v2"
)

// Report field names bound to template columns.
const (
	FieldCategory = "category"
	FieldProject  = "project"
	FieldTask     = "task"
	FieldColumnD  = "column_d"
	FieldNote     = "note"
)

// Table keys of TemplateMapping.Tables.
const (
	TableToday    = "today"
	TableTomorrow = "tomorrow"
	TableIssues   = "issues"
)

// Column D modes.
const (
	ColumnDTimeOfDay = "time_of_day"
	ColumnDStatus    = "status"
)

// ColumnBinding binds a report field to a column letter.
type ColumnBinding struct {
	Field string `json:"field"`
	Col   string `json:"col"`
}

// TableMapping describes a fixed-capacity table.
type TableMapping struct {
	StartRow int             `json:"startRow"`
	Capacity int             `json:"capacity"`
	IndexCol string          `json:"indexCol,omitempty"` // never written
	Columns  []ColumnBinding `json:"columns"`
}

// BlockMapping is a merged free-text block (e.g. misc).
type BlockMapping struct {
	Cell     string `json:"cell"`     // merged anchor
	Capacity int    `json:"capacity"` // number of blocks (1)
}

// LookupMapping locates an enum list on the lookup sheet by header text
// (Header or any alias, searched in HeaderRow) or by explicit column letter.
type LookupMapping struct {
	Header   string   `json:"header,omitempty"`
	Aliases  []string `json:"aliases,omitempty"`
	Col      string   `json:"col,omitempty"`
	Optional bool     `json:"optional,omitempty"` // a missing list is not reported as drift
}

// RowHeightOptions tune wrapped-row expansion:
// height = max(minHeightPt, lines*lineHeightPt + paddingPt).
type RowHeightOptions struct {
	Disabled     bool    `json:"disabled,omitempty"`
	MinHeightPt  float64 `json:"minHeightPt,omitempty"`  // 0: keep the template row height as minimum
	LineHeightPt float64 `json:"lineHeightPt,omitempty"` // 0: fontSize * 1.4
	PaddingPt    float64 `json:"paddingPt,omitempty"`    // 0: 3pt
}

// TemplateMapping is the JSON-configurable description of a company template.
//
// With Detect "" (auto, the default) the mapping is a starting point: the
// report sheet, header cells, numbered tables, misc block and clear ranges
// are re-detected from the workbook itself (see ResolveMapping), so a
// company template - even yesterday's filled report - works without
// editing JSON. Detect "off" uses the mapping verbatim.
type TemplateMapping struct {
	Version         int                      `json:"version"`
	Detect          string                   `json:"detect,omitempty"`
	Sheet           string                   `json:"sheet"`
	LookupSheet     string                   `json:"lookupSheet"`
	LookupHeaderRow int                      `json:"lookupHeaderRow"`
	DateCell        string                   `json:"dateCell"`
	AuthorCell      string                   `json:"authorCell,omitempty"`
	WorkTypeCell    string                   `json:"workTypeCell,omitempty"` // written only when ReportData.WorkType is set
	FormulaCells    []string                 `json:"formulaCells"`           // never written
	Tables          map[string]TableMapping  `json:"tables"`
	Misc            BlockMapping             `json:"misc"`
	ClearRanges     []string                 `json:"clearRanges,omitempty"` // emptied before writing (besides table slots)
	ColumnDMode     string                   `json:"columnDMode"`
	Lookups         map[string]LookupMapping `json:"lookups"`
	RowHeight       RowHeightOptions         `json:"rowHeight"`
}

// Lookup keys besides the report fields and column-D modes.
const (
	LookupStaff    = "staff"
	LookupWorkType = "work_type"
)

// DefaultMapping is the standard daily report layout: a report sheet with
// date/author/department(formula)/work-type header cells on row 3, three
// numbered tables (8/5/4 rows), a merged misc block, a lookup sheet whose
// headers sit on row 2, and untouched example/guide sheets.
func DefaultMapping() TemplateMapping {
	cols := []ColumnBinding{{FieldProject, "B"}, {FieldTask, "C"}, {FieldColumnD, "D"}, {FieldNote, "E"}}
	return TemplateMapping{
		Version:         2,
		Sheet:           "일일보고",
		LookupSheet:     "목록",
		LookupHeaderRow: 2,
		DateCell:        "A3",
		AuthorCell:      "C3",
		WorkTypeCell:    "E3",
		FormulaCells:    []string{"D3"},
		Tables: map[string]TableMapping{
			TableToday:    {StartRow: 7, Capacity: 8, IndexCol: "A", Columns: cols},
			TableTomorrow: {StartRow: 18, Capacity: 5, IndexCol: "A", Columns: cols},
			TableIssues:   {StartRow: 26, Capacity: 4, IndexCol: "A", Columns: []ColumnBinding{{FieldProject, "B"}, {FieldTask, "C"}, {FieldCategory, "D"}, {FieldNote, "E"}}},
		},
		Misc:        BlockMapping{Cell: "A32", Capacity: 1},
		ColumnDMode: ColumnDTimeOfDay,
		Lookups: map[string]LookupMapping{
			LookupStaff:      {Header: "이름", Aliases: []string{"작성자", "성명", "담당자"}},
			FieldCategory:    {Header: "구분", Aliases: []string{"업무구분", "분류", "유형"}},
			FieldProject:     {Header: "사업명", Aliases: []string{"프로젝트", "사업", "과제"}},
			ColumnDTimeOfDay: {Header: "시간", Aliases: []string{"시간대"}},
			ColumnDStatus:    {Header: "상태", Aliases: []string{"진행상태", "진행 상태"}},
			LookupWorkType:   {Header: "근무", Aliases: []string{"근무형태"}, Optional: true},
		},
	}
}

// ParseMapping overlays JSON onto DefaultMapping and validates the result.
func ParseMapping(data []byte) (TemplateMapping, error) {
	m := DefaultMapping()
	if err := json.Unmarshal(data, &m); err != nil {
		return m, fmt.Errorf("xlsx: mapping: %w", err)
	}
	return m, m.Validate()
}

// Capacity returns the slot capacity of a table (0 if unmapped).
func (m TemplateMapping) Capacity(table string) int { return m.Tables[table].Capacity }

// LookupKeyFor maps a report field to the lookup list that constrains it.
func (m TemplateMapping) LookupKeyFor(field string) string {
	if field == FieldColumnD {
		if m.ColumnDMode == "" {
			return ColumnDTimeOfDay
		}
		return m.ColumnDMode
	}
	return field
}

func validCell(c string) error {
	if _, _, err := excelize.CellNameToCoordinates(c); err != nil {
		return fmt.Errorf("xlsx: mapping: invalid cell %q", c)
	}
	return nil
}

// Validate checks structural consistency (no overlapping writable/protected
// cells, valid references).
func (m TemplateMapping) Validate() error {
	if m.Sheet == "" {
		return fmt.Errorf("xlsx: mapping: sheet is required")
	}
	switch m.Detect {
	case DetectAuto, DetectOff:
	default:
		return fmt.Errorf("xlsx: mapping: unknown detect mode %q", m.Detect)
	}
	for _, rg := range m.ClearRanges {
		if _, _, _, _, ok := parseRange(rg); !ok {
			return fmt.Errorf("xlsx: mapping: invalid clear range %q", rg)
		}
	}
	switch m.ColumnDMode {
	case "", ColumnDTimeOfDay, ColumnDStatus:
	default:
		return fmt.Errorf("xlsx: mapping: unknown columnDMode %q", m.ColumnDMode)
	}
	protected := map[string]bool{}
	for _, c := range m.FormulaCells {
		if err := validCell(c); err != nil {
			return err
		}
		protected[strings.ToUpper(c)] = true
	}
	seen := map[string]string{}
	claim := func(cell, who string) error {
		if err := validCell(cell); err != nil {
			return err
		}
		cell = strings.ToUpper(cell)
		if protected[cell] {
			return fmt.Errorf("xlsx: mapping: %s targets protected formula cell %s", who, cell)
		}
		if prev, ok := seen[cell]; ok {
			return fmt.Errorf("xlsx: mapping: %s and %s both write %s", prev, who, cell)
		}
		seen[cell] = who
		return nil
	}
	if m.DateCell != "" {
		if err := claim(m.DateCell, "dateCell"); err != nil {
			return err
		}
	}
	if m.AuthorCell != "" {
		if err := claim(m.AuthorCell, "authorCell"); err != nil {
			return err
		}
	}
	if m.WorkTypeCell != "" {
		if err := claim(m.WorkTypeCell, "workTypeCell"); err != nil {
			return err
		}
	}
	if m.Misc.Cell != "" {
		if err := claim(m.Misc.Cell, "misc"); err != nil {
			return err
		}
	}
	for name, t := range m.Tables {
		if t.StartRow < 1 || t.Capacity < 0 {
			return fmt.Errorf("xlsx: mapping: table %s has invalid rows", name)
		}
		for _, c := range t.Columns {
			if strings.EqualFold(c.Col, t.IndexCol) {
				return fmt.Errorf("xlsx: mapping: table %s binds index column %s", name, c.Col)
			}
			for r := 0; r < t.Capacity; r++ {
				if err := claim(fmt.Sprintf("%s%d", c.Col, t.StartRow+r), name+"."+c.Field); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
