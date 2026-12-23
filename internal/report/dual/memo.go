package dual

import (
	"regexp"
	"strings"

	"sinsulhardworker/internal/ai"
	"sinsulhardworker/internal/report/markdown"
)

// A memo alone must be enough to produce both files when there is no API
// key. Only call this on the filtered notes, never the original private text.
type memoEntry struct {
	section string
	text    string
	period  string
}

var memoBullet = regexp.MustCompile(`^(?:[-*+•]|[0-9]{1,3}[.)])\s+`)

func memoEntries(safe string, tracked []ai.WorkItem) []memoEntry {
	done := map[string]bool{}
	for _, item := range tracked {
		if item.Done() {
			done[normalize(item.Title)] = true
		}
	}
	var entries []memoEntry
	section, period := "today", ""
	for _, line := range strings.Split(safe, "\n") {
		text := memoBullet.ReplaceAllString(strings.TrimSpace(line), "")
		// Standalone headings change subsequent rows. An inline label only
		// changes the current row, so free-form notes need no special syntax.
		next, when := section, period
		label, rest, labeled := strings.Cut(text, ":")
		switch strings.Trim(strings.TrimSpace(label), "[]# ") {
		case "오늘", "오늘 한 일", "금일 업무":
			next, when = "today", ""
		case "오전", "오전 업무":
			next, when = "today", "morning"
		case "오후", "오후 업무":
			next, when = "today", "afternoon"
		case "내일", "내일 할 일", "내일 업무", "익일 업무":
			next, when = "tomorrow", ""
		case "이슈", "특이사항":
			next, when = "issues", ""
		default:
			label = ""
		}
		if label != "" {
			if !labeled || strings.TrimSpace(rest) == "" {
				section, period = next, when
				continue
			}
			text = strings.TrimSpace(rest)
		}
		switch {
		case strings.HasPrefix(text, "[ ] "):
			next, when, text = "tomorrow", "", strings.TrimSpace(text[4:])
		case strings.HasPrefix(text, "[x] "), strings.HasPrefix(text, "[X] "), strings.HasPrefix(text, "[O] "):
			next, text = "today", strings.TrimSpace(text[4:])
		case strings.HasPrefix(text, "내일 "):
			next, when = "tomorrow", ""
		}
		if text == "" || next == "today" && (done[normalize(text)] || done[normalize(strings.TrimSuffix(text, " 완료"))]) {
			continue
		}
		entries = append(entries, memoEntry{next, text, when})
	}
	return entries
}

func appendMemoRows(report *ai.CompanyReport, in ai.CompanyInput) {
	for _, entry := range memoEntries(in.Context.Notes, in.Context.Items) {
		row := ai.ReportRow{Task: entry.text}
		if in.ColumnDMode == ai.ColumnDTimeOfDay && entry.period != "" {
			row.ColumnD = ai.PickEnum(in.Enums[ai.EnumColumnD], entry.period)
		}
		switch entry.section {
		case "tomorrow":
			report.Tomorrow = append(report.Tomorrow, row)
		case "issues":
			report.Issues = append(report.Issues, row)
		default:
			report.Today = append(report.Today, row)
		}
	}
}

func appendJournalMemo(jd *markdown.JournalData, in Input, done map[string]bool) {
	for _, entry := range memoEntries(in.RawNotes, in.Items) {
		item := markdown.ChecklistItem{Text: entry.text}
		switch entry.section {
		case "tomorrow":
			jd.Tomorrow = append(jd.Tomorrow, item)
		case "issues":
			jd.Issues = append(jd.Issues, entry.text)
			continue
		default:
			if entry.period == "morning" {
				item.Text = "오전 · " + entry.text
			} else if entry.period == "afternoon" {
				item.Text = "오후 · " + entry.text
			}
			jd.Done = append(jd.Done, item)
		}
		// Do not also insert this item through yesterday's carry-over.
		done[normalize(entry.text)] = true
	}
}
