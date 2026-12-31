package xlsx

import (
	"bytes"
	"fmt"
	"strings"
)

// ReadReport reads the rows of a filled report back, including anything typed
// directly in Excel. m must be the mapping resolved from the same workbook
// (TemplateInfo.Mapping). Empty rows are skipped.
func ReadReport(workbook []byte, m TemplateMapping) (*ReportData, error) {
	f, err := openWorkbook(bytes.NewReader(workbook))
	if err != nil {
		return nil, fmt.Errorf("xlsx: open report: %w", err)
	}
	defer f.Close()
	var problem error
	read := func(cell string) string {
		if cell == "" {
			return ""
		}
		v, err := f.GetCellValue(m.Sheet, cell)
		if err != nil && problem == nil {
			problem = err
		}
		return strings.TrimSpace(strings.ReplaceAll(v, "\r\n", "\n"))
	}
	data := &ReportData{Author: read(m.AuthorCell), Tables: map[string][]Row{}}
	for name, t := range m.Tables {
		for i := range t.Capacity {
			row, filled := Row{}, false
			for _, c := range t.Columns {
				v := read(fmt.Sprintf("%s%d", c.Col, t.StartRow+i))
				row[c.Field] = v
				filled = filled || v != ""
			}
			if filled {
				data.Tables[name] = append(data.Tables[name], row)
			}
		}
	}
	if v := read(m.Misc.Cell); v != "" {
		data.Misc = []string{v}
	}
	return data, problem
}
