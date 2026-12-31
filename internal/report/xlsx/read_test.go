package xlsx

import (
	"testing"
)

func TestReadReportStandardLayout(t *testing.T) {
	book := buildStdTemplate(t)
	info, err := Inspect(book, DefaultMapping())
	must(t, err)
	d, err := ReadReport(book, info.Mapping)
	must(t, err)
	if len(d.Tables[TableToday]) != 2 || len(d.Tables[TableTomorrow]) != 1 || len(d.Tables[TableIssues]) != 1 || d.Author != "직원A" {
		t.Fatalf("%+v", d)
	}
	row, issue := d.Tables[TableToday][0], d.Tables[TableIssues][0]
	if row[FieldProject] != "사업가" || row[FieldTask] != stdOld[0] || row[FieldColumnD] != "오전" || row[FieldNote] != stdOld[2] ||
		issue[FieldCategory] != "현장 이슈" || issue[FieldNote] != stdOld[5] || len(d.Misc) != 1 || d.Misc[0] != stdOld[6] {
		t.Fatalf("%+v", d)
	}
}
