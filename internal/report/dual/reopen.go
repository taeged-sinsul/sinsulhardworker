package dual

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"sinsulhardworker/internal/ai"
	"sinsulhardworker/internal/report/markdown"
	"sinsulhardworker/internal/report/xlsx"
)

// Saved is one exported pair, read from disk for another round of editing.
type Saved struct {
	Date        time.Time
	Author      string // used when the workbook names no author
	Personal    string
	Workbook    []byte
	ColumnDMode string
	RawNotes    string // the day's memo, for the privacy check
	Items       []ai.WorkItem
}

// Reopen turns a saved pair back into an editable draft without calling the
// AI. The workbook is the only source of the company report and also the
// template of the next export, so edits made in Excel are kept.
func Reopen(in Saved) (*DualDraft, error) {
	m := xlsx.DefaultMapping()
	if in.ColumnDMode != "" {
		m.ColumnDMode = in.ColumnDMode
	}
	info, err := xlsx.Inspect(in.Workbook, m)
	if err != nil {
		return nil, err
	}
	data, err := xlsx.ReadReport(in.Workbook, info.Mapping)
	if err != nil {
		return nil, fmt.Errorf("dual: read company report: %w", err)
	}
	d := &DualDraft{
		Date: in.Date, Author: data.Author, Weekday: markdown.KoreanWeekday(in.Date), PersonalMarkdown: in.Personal,
		Template: in.Workbook, Mapping: info.Mapping, TemplateInfo: info, Enums: ai.Enums{},
	}
	if strings.TrimSpace(d.Author) == "" {
		d.Author = in.Author
	}
	for field, values := range info.Enums {
		d.Enums[field] = slices.Clone(values)
	}
	rows := func(name string) (out []ai.ReportRow) {
		for _, r := range data.Tables[name] {
			row := ai.ReportRow{Category: r[xlsx.FieldCategory], Project: r[xlsx.FieldProject], Task: r[xlsx.FieldTask], ColumnD: r[xlsx.FieldColumnD], Note: r[xlsx.FieldNote]}
			// Recheck clears values missing from the dropdown. The user saved
			// or typed these, so offer them as well.
			for key, v := range map[string]string{ai.EnumCategory: row.Category, ai.EnumProject: row.Project, ai.EnumColumnD: row.ColumnD} {
				if enum := d.Enums[key]; v != "" && len(enum) > 0 && !slices.Contains(enum, v) {
					d.Enums[key] = append(enum, v)
				}
			}
			out = append(out, row)
		}
		return out
	}
	d.Company = ai.CompanyReport{Today: rows(xlsx.TableToday), Tomorrow: rows(xlsx.TableTomorrow), Issues: rows(xlsx.TableIssues), Misc: data.Misc}

	cfg := ai.DefaultPrivacyConfig()
	if strings.TrimSpace(in.RawNotes) != "" || len(in.Items) > 0 {
		_, d.privacy = ai.BuildWorkContext(in.Date.Format(time.DateOnly), in.RawNotes, in.Items, cfg)
	} else {
		// Without the memo, the journal's own private section is the reference.
		d.privacy = ai.SplitPreviousJournal(in.Personal, cfg)
	}
	d.hasPrivacy = true
	(&Generator{}).Recheck(d)
	return d, nil
}
