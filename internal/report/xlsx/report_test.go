package xlsx

import (
	"bytes"
	"github.com/xuri/excelize/v2"
	"reflect"
	"sinsulhardworker/internal/domain"
	"testing"
	"time"
)

func TestDailyTemplate(t *testing.T) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	f := excelize.NewFile()
	defer f.Close()
	const sheet = "Sheet1"
	check(f.MergeCell(sheet, "A1", "D1"))
	style, err := f.NewStyle(&excelize.Style{Font: &excelize.Font{Bold: true, Color: "2255AA"}, Border: []excelize.Border{{Type: "bottom", Color: "123456", Style: 2}}})
	check(err)
	check(f.SetCellStyle(sheet, "A3", "D3", style))
	orientation, size, fit := "landscape", 9, 1
	check(f.SetPageLayout(sheet, &excelize.PageLayoutOptions{Orientation: &orientation, Size: &size, FitToWidth: &fit}))
	buf, err := f.WriteToBuffer()
	check(err)
	source := buf.Bytes()
	before, err := excelize.OpenReader(bytes.NewReader(source))
	check(err)
	defer before.Close()
	cells := Daily([]domain.JournalEntry{{At: time.Date(2026, 1, 2, 15, 0, 0, 0, time.Local), Title: "=1+1", Kind: domain.OneOff, Note: "Done"}}, 3)
	cells["A1"] = "Daily"
	var out bytes.Buffer
	check(Clone(bytes.NewReader(source), &out, sheet, cells))
	after, err := excelize.OpenReader(&out)
	check(err)
	defer after.Close()
	for cell, want := range cells {
		v, err := after.GetCellValue(sheet, cell)
		check(err)
		if v != want {
			t.Fatal(cell, v)
		}
	}
	formula, err := after.GetCellFormula(sheet, "C3")
	check(err)
	if formula != "" {
		t.Fatal(formula)
	}
	merges, err := after.GetMergeCells(sheet)
	check(err)
	if len(merges) != 1 || merges[0].GetStartAxis() != "A1" || merges[0].GetEndAxis() != "D1" {
		t.Fatal(merges)
	}
	original, err := before.GetStyle(style)
	check(err)
	id, err := after.GetCellStyle(sheet, "C3")
	check(err)
	actual, err := after.GetStyle(id)
	check(err)
	if !reflect.DeepEqual(original, actual) || len(actual.Border) != 1 || !actual.Font.Bold {
		t.Fatal(actual)
	}
	layout, err := after.GetPageLayout(sheet)
	check(err)
	if *layout.Orientation != orientation || *layout.Size != size || *layout.FitToWidth != fit {
		t.Fatal(layout)
	}
}
