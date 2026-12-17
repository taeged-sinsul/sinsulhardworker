package xlsx

import (
	"sort"
	"strconv"
	"strings"

	"github.com/xuri/excelize/v2"
)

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
