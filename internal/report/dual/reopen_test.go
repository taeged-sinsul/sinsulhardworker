package dual

import (
	"bytes"
	"context"
	"os"
	"slices"
	"testing"

	"github.com/xuri/excelize/v2"
	"sinsulhardworker/internal/ai"
)

// Reopening an export and saving it again keeps the report, edits made in
// Excel included, and leaves the first files alone.
func TestReopenExport(t *testing.T) {
	root := t.TempDir()
	d, err := (&Generator{FallbackOffline: true}).Generate(context.Background(), baseInput(t, root))
	must(t, err)
	d.Company = ai.CompanyReport{
		Today:    []ai.ReportRow{{Category: "개발", Project: "프로젝트가", Task: "첫 업무", ColumnD: "오전"}, {Task: "둘째 업무"}},
		Tomorrow: []ai.ReportRow{{Task: "다음 업무"}},
		Issues:   []ai.ReportRow{{Task: "이슈"}},
		Misc:     []string{"기타 한 줄"},
	}
	first, err := Export(d, ExportOptions{OutputRootDir: root})
	must(t, err)
	book, err := os.ReadFile(first.CompanyPath)
	must(t, err)

	again, err := Reopen(Saved{Date: d.Date, Author: d.Author, Personal: d.PersonalMarkdown, Workbook: book})
	must(t, err)
	same := func(a, b ai.CompanyReport) bool {
		return slices.Equal(a.Today, b.Today) && slices.Equal(a.Tomorrow, b.Tomorrow) && slices.Equal(a.Issues, b.Issues) && slices.Equal(a.Misc, b.Misc)
	}
	if !same(again.Company, d.Company) || again.Author != d.Author || !slices.Equal(again.Enums[ai.EnumCategory], d.Enums[ai.EnumCategory]) {
		t.Fatalf("lost on reopening: %+v by %q", again.Company, again.Author)
	}

	// Edit the workbook by hand: a value outside the dropdown, text that looks
	// like a Markdown list, and a cell the app does not manage.
	f, err := excelize.OpenReader(bytes.NewReader(book))
	must(t, err)
	defer f.Close()
	s := again.Mapping.Sheet
	must(t, f.SetCellStr(s, "B7", "목록에 없는 값"))
	must(t, f.SetCellStr(s, "C7", "1. 직접 고친 업무"))
	must(t, f.SetCellStr(s, "H2", "직접 적은 칸"))
	buf, err := f.WriteToBuffer()
	must(t, err)
	edited, err := Reopen(Saved{Date: d.Date, Personal: d.PersonalMarkdown, Workbook: buf.Bytes()})
	must(t, err)
	if row := edited.Company.Today[1]; row.Category != "목록에 없는 값" || row.Task != "1. 직접 고친 업무" {
		t.Fatalf("Excel edits lost: %+v", row)
	}
	edited.Company.Today = append(edited.Company.Today, ai.ReportRow{Task: "추가한 업무"})
	second, err := Export(edited, ExportOptions{OutputRootDir: root})
	must(t, err)
	if second.CompanyPath == first.CompanyPath || !fileMatches(first.CompanyPath, first.CompanySHA256) {
		t.Fatal("the first files changed")
	}
	out, err := excelize.OpenFile(second.CompanyPath)
	must(t, err)
	defer out.Close()
	for cell, want := range map[string]string{"C6": "첫 업무", "B7": "목록에 없는 값", "C7": "1. 직접 고친 업무", "C8": "추가한 업무", "H2": "직접 적은 칸", "A29": "기타 한 줄"} {
		if got, _ := out.GetCellValue(s, cell); got != want {
			t.Fatalf("%s = %q, want %q", cell, got, want)
		}
	}
}

// A private memo line pasted into a reopened report still blocks saving.
func TestReopenChecksPrivacy(t *testing.T) {
	in := baseInput(t, t.TempDir())
	d, err := Reopen(Saved{Date: in.Date, Personal: "# 일지", Workbook: in.CompanyTemplate, RawNotes: in.RawNotes})
	must(t, err)
	d.Company.Today = []ai.ReportRow{{Task: "가계부 정리"}}
	if _, err = Export(d, ExportOptions{OutputRootDir: t.TempDir()}); err != ErrBlocked {
		t.Fatal(err)
	}
}
