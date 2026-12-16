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
// (searched in HeaderRow) or by explicit column letter.
type LookupMapping struct {
	Header string `json:"header,omitempty"`
	Col    string `json:"col,omitempty"`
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
type TemplateMapping struct {
	Version         int                      `json:"version"`
	Sheet           string                   `json:"sheet"`
	LookupSheet     string                   `json:"lookupSheet"`
	LookupHeaderRow int                      `json:"lookupHeaderRow"`
	DateCell        string                   `json:"dateCell"`
	AuthorCell      string                   `json:"authorCell,omitempty"`
	FormulaCells    []string                 `json:"formulaCells"`
	Tables          map[string]TableMapping  `json:"tables"`
	Misc            BlockMapping             `json:"misc"`
	ColumnDMode     string                   `json:"columnDMode"`
	Lookups         map[string]LookupMapping `json:"lookups"`
	RowHeight       RowHeightOptions         `json:"rowHeight"`
}

// DefaultMapping is the generic 3-sheet daily report layout: report sheet,
// lookup sheet and an untouched guide sheet.
func DefaultMapping() TemplateMapping {
	cols := []ColumnBinding{{FieldCategory, "B"}, {FieldTask, "C"}, {FieldColumnD, "D"}, {FieldProject, "E"}, {FieldNote, "F"}}
	return TemplateMapping{
		Version:         1,
		Sheet:           "일일업무보고",
		LookupSheet:     "목록",
		LookupHeaderRow: 1,
		DateCell:        "B3",
		AuthorCell:      "F3",
		FormulaCells:    []string{"D3"},
		Tables: map[string]TableMapping{
			TableToday:    {StartRow: 6, Capacity: 8, IndexCol: "A", Columns: cols},
			TableTomorrow: {StartRow: 16, Capacity: 5, IndexCol: "A", Columns: cols},
			TableIssues:   {StartRow: 23, Capacity: 4, IndexCol: "A", Columns: []ColumnBinding{{FieldCategory, "B"}, {FieldTask, "C"}, {FieldProject, "E"}, {FieldNote, "F"}}},
		},
		Misc:        BlockMapping{Cell: "A29", Capacity: 1},
		ColumnDMode: ColumnDTimeOfDay,
		Lookups: map[string]LookupMapping{
			"staff":          {Header: "작성자"},
			FieldCategory:    {Header: "업무구분"},
			FieldProject:     {Header: "프로젝트"},
			ColumnDTimeOfDay: {Header: "시간대"},
			ColumnDStatus:    {Header: "진행상태"},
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
