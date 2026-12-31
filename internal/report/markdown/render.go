package markdown

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ChecklistItem is a parent item with a checkbox; children are plain bullets.
type ChecklistItem struct {
	Text     string   `json:"text"`
	Done     bool     `json:"done"`
	Children []string `json:"children,omitempty"`
	Group    string   `json:"group,omitempty"` // carry group, set by ParseCarryOver
}

// LongTermTask is rendered as a 5.N subsection.
type LongTermTask struct {
	Title, StartDate, DueDate, Status, NextAction, FollowUp string
}

// Section is one numbered journal section ("1".."7", "5.1" ...).
type Section struct {
	Number      string
	Title       string
	Items       []ChecklistItem
	Body        string // free Markdown appended after items
	Subsections []Section
}

// Journal is the structured personal journal.
type Journal struct {
	Date            time.Time
	Weekday         string
	DayNumber       int
	Title           string // default "업무일지"
	RolloverSummary string
	Sections        []Section
}

// Default section titles of the 7-section layout.
var DefaultSectionTitles = [7]string{"오늘 한 일", "진행 중 / 미완료", "내일 할 일", "이슈 및 메모", "장기 과제", "회고", "초과근무"}

// JournalData is the deterministic input for BuildJournal.
type JournalData struct {
	Date            time.Time
	DayNumber       int
	Done            []ChecklistItem
	Pending         []ChecklistItem
	Tomorrow        []ChecklistItem
	Waiting         []ChecklistItem // rendered as a subsection of section 2
	Recurring       []ChecklistItem // rendered as a subsection of section 3
	LongTermItems   []ChecklistItem // carried long-term items, before LongTerm
	Issues          []string
	LongTerm        []LongTermTask
	Reflection      string
	Overtime        OvertimeLedger
	RolloverSummary string // defaults to Overtime.RolloverSummary()
}

// BuildJournal assembles the default 7-section journal without any AI.
func BuildJournal(d JournalData) Journal {
	j := Journal{Date: d.Date, Weekday: KoreanWeekday(d.Date), DayNumber: d.DayNumber, RolloverSummary: d.RolloverSummary}
	if j.RolloverSummary == "" {
		j.RolloverSummary = d.Overtime.RolloverSummary()
	}
	sec := func(i int) Section { return Section{Number: strconv.Itoa(i + 1), Title: DefaultSectionTitles[i]} }
	s := make([]Section, 7)
	for i := range s {
		s[i] = sec(i)
	}
	for _, it := range d.Done {
		it.Done = true
		s[0].Items = append(s[0].Items, it)
	}
	for _, it := range d.Pending {
		it.Done = false
		s[1].Items = append(s[1].Items, it)
	}
	s[2].Items = append(s[2].Items, d.Tomorrow...)
	if len(d.Waiting) > 0 {
		s[1].Subsections = []Section{{Number: "2.1", Title: CarryLabels[CarryWaiting], Items: d.Waiting}}
	}
	if len(d.Recurring) > 0 {
		s[2].Subsections = []Section{{Number: "3.1", Title: CarryLabels[CarryRecurring], Items: d.Recurring}}
	}
	s[4].Items = d.LongTermItems
	s[3].Body = bulletList(d.Issues)
	for i, t := range d.LongTerm {
		var lines []string
		for _, kv := range [][2]string{{"기간", joinNonEmpty(" ~ ", t.StartDate, t.DueDate)}, {"현재 상태", t.Status}, {"다음 액션", t.NextAction}, {"후속 조치", t.FollowUp}} {
			if kv[1] != "" {
				lines = append(lines, kv[0]+": "+kv[1])
			}
		}
		s[4].Subsections = append(s[4].Subsections, Section{Number: fmt.Sprintf("5.%d", i+1), Title: t.Title, Body: bulletList(lines)})
	}
	s[5].Body = strings.TrimSpace(d.Reflection)
	s[6].Body = d.Overtime.Render()
	j.Sections = s
	return j
}

func joinNonEmpty(sep string, parts ...string) string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, sep)
}

func bulletList(lines []string) string {
	var b strings.Builder
	for _, l := range lines {
		if l = strings.TrimSpace(l); l != "" {
			b.WriteString("- " + l + "\n")
		}
	}
	return b.String()
}

// Heading returns the journal's H1 line.
func (j Journal) Heading() string {
	title := j.Title
	if title == "" {
		title = "업무일지"
	}
	wd := j.Weekday
	if wd == "" {
		wd = KoreanWeekday(j.Date)
	}
	h := fmt.Sprintf("# %s (%s) %s", j.Date.Format(time.DateOnly), wd, title)
	if j.DayNumber > 0 {
		h += fmt.Sprintf(" · Day %d", j.DayNumber)
	}
	return h
}

// RenderItems renders parent-only checkboxes: "- [O]" / "- [ ]".
func RenderItems(items []ChecklistItem) string {
	var b strings.Builder
	for _, it := range items {
		mark := "[ ]"
		if it.Done {
			mark = "[O]"
		}
		fmt.Fprintf(&b, "- %s %s\n", mark, strings.TrimSpace(it.Text))
		for _, c := range it.Children {
			fmt.Fprintf(&b, "  - %s\n", strings.TrimSpace(c))
		}
	}
	return b.String()
}

// RenderBody renders a section's content (items, body, subsections) without
// its own heading.
func (s Section) RenderBody() string {
	var b strings.Builder
	b.WriteString(RenderItems(s.Items))
	if body := strings.TrimSpace(s.Body); body != "" {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(body + "\n")
	}
	for _, sub := range s.Subsections {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "### %s %s\n\n%s", sub.Number, sub.Title, orNone(sub.RenderBody()))
	}
	return b.String()
}

func orNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "- (없음)\n"
	}
	return s
}

// Render produces the full Markdown journal.
func Render(j Journal) string {
	var b strings.Builder
	b.WriteString(j.Heading() + "\n")
	if j.RolloverSummary != "" {
		b.WriteString("\n> " + j.RolloverSummary + "\n")
	}
	for _, s := range j.Sections {
		fmt.Fprintf(&b, "\n## %s. %s\n\n%s", s.Number, s.Title, orNone(s.RenderBody()))
	}
	return b.String()
}

// SectionByNumber finds a top-level section or subsection.
func (j Journal) SectionByNumber(n string) (Section, bool) {
	for _, s := range j.Sections {
		if s.Number == n {
			return s, true
		}
		for _, sub := range s.Subsections {
			if sub.Number == n {
				return sub, true
			}
		}
	}
	return Section{}, false
}

var rePlaceholder = regexp.MustCompile(`\{\{\s*([a-zA-Z_]+)(?:\s*:\s*([0-9.]+))?\s*\}\}`)

// ApplyTemplate fills a user template.md. Supported placeholders:
// {{date}} {{yymmdd}} {{weekday}} {{day}} {{title}} {{heading}} {{rollover}}
// {{overtime}} {{section:N}} {{journal}}. Unknown placeholders and all other
// template text pass through unchanged.
func ApplyTemplate(tmpl string, j Journal) string {
	return rePlaceholder.ReplaceAllStringFunc(tmpl, func(m string) string {
		sm := rePlaceholder.FindStringSubmatch(m)
		switch strings.ToLower(sm[1]) {
		case "date":
			return j.Date.Format(time.DateOnly)
		case "yymmdd":
			return FormatYYMMDD(j.Date)
		case "weekday":
			if j.Weekday != "" {
				return j.Weekday
			}
			return KoreanWeekday(j.Date)
		case "day":
			return strconv.Itoa(j.DayNumber)
		case "title":
			if j.Title != "" {
				return j.Title
			}
			return "업무일지"
		case "heading":
			return j.Heading()
		case "rollover":
			return j.RolloverSummary
		case "journal":
			return Render(j)
		case "overtime":
			sm[2] = "7"
			fallthrough
		case "section":
			if s, ok := j.SectionByNumber(sm[2]); ok {
				return strings.TrimRight(orNone(s.RenderBody()), "\n")
			}
		}
		return m
	})
}

// ---- parsing ----

var reHeading = regexp.MustCompile(`^(#{1,6})\s*(\d+(?:\.\d+)?)[.)]?\s*(.*)$`)

type span struct {
	level      int
	start, end int // line indexes: heading line, exclusive end
}

func findSection(lines []string, number string) (span, bool) {
	for i, l := range lines {
		m := reHeading.FindStringSubmatch(strings.TrimSpace(l))
		if m == nil || m[2] != number {
			continue
		}
		sp := span{level: len(m[1]), start: i, end: len(lines)}
		for k := i + 1; k < len(lines); k++ {
			t := strings.TrimSpace(lines[k])
			if strings.HasPrefix(t, "#") {
				lvl := len(t) - len(strings.TrimLeft(t, "#"))
				if lvl <= sp.level && lvl > 0 && len(t) > lvl && t[lvl] == ' ' {
					sp.end = k
					break
				}
			}
		}
		return sp, true
	}
	return span{}, false
}

func splitLines(md string) []string {
	return strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
}

// SectionBody returns the content under heading number n (e.g. "3", "5.2").
func SectionBody(md, n string) (string, bool) {
	lines := splitLines(md)
	sp, ok := findSection(lines, n)
	if !ok {
		return "", false
	}
	return strings.Trim(strings.Join(lines[sp.start+1:sp.end], "\n"), "\n"), true
}

// ReplaceSection swaps the body of section n, keeping its heading. A missing
// section is appended as "## n. title".
func ReplaceSection(md, n, title, body string) string {
	lines := splitLines(md)
	sp, ok := findSection(lines, n)
	body = strings.Trim(body, "\n")
	if !ok {
		return strings.TrimRight(md, "\n") + fmt.Sprintf("\n\n## %s. %s\n\n%s\n", n, title, body)
	}
	out := append([]string{}, lines[:sp.start+1]...)
	out = append(out, "", body, "")
	out = append(out, lines[sp.end:]...)
	return strings.TrimRight(strings.Join(out, "\n"), "\n") + "\n"
}

var reCheck = regexp.MustCompile(`^[-*+]\s*\[([ OoXxVv✓-]?)\]\s*(.*)$`)

// ParseChecklist reads parent checkbox items and their indented children.
func ParseChecklist(body string) []ChecklistItem {
	var out []ChecklistItem
	for _, l := range splitLines(body) {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		if m := reCheck.FindStringSubmatch(t); m != nil && indentOf(l) < 2 {
			mark := strings.TrimSpace(m[1])
			out = append(out, ChecklistItem{Text: strings.TrimSpace(m[2]), Done: mark != "" && mark != "-"})
			continue
		}
		if len(out) > 0 && indentOf(l) >= 2 {
			c := strings.TrimSpace(strings.TrimLeft(t, "-*+"))
			if m := reCheck.FindStringSubmatch(t); m != nil {
				c = strings.TrimSpace(m[2])
			}
			if c != "" {
				out[len(out)-1].Children = append(out[len(out)-1].Children, c)
			}
		}
	}
	return out
}

func indentOf(line string) int {
	n := 0
	for _, r := range line {
		switch r {
		case ' ':
			n++
		case '\t':
			n += 4
		default:
			return n
		}
	}
	return n
}

// ParsedJournal is what tomorrow's run needs from a previous journal.
type ParsedJournal struct {
	Done     []ChecklistItem
	Pending  []ChecklistItem
	Tomorrow []ChecklistItem
	Overtime OvertimeLedger
}

// ParseJournal extracts sections 1-3 checklists and the overtime ledger.
func ParseJournal(md string) ParsedJournal {
	var p ParsedJournal
	if b, ok := SectionBody(md, "1"); ok {
		p.Done = ParseChecklist(b)
	}
	if b, ok := SectionBody(md, "2"); ok {
		p.Pending = ParseChecklist(b)
	}
	if b, ok := SectionBody(md, "3"); ok {
		p.Tomorrow = ParseChecklist(b)
	}
	p.Overtime = ParseOvertimeLedger(md)
	return p
}

// CarryOver returns the unfinished items to carry into the next journal:
// unchecked items of sections 1 and 2 followed by section 3 (tomorrow) items,
// de-duplicated by normalized text.
func (p ParsedJournal) CarryOver() []ChecklistItem {
	seen := map[string]bool{}
	var out []ChecklistItem
	add := func(items []ChecklistItem, onlyOpen bool) {
		for _, it := range items {
			key := strings.Join(strings.Fields(strings.ToLower(it.Text)), " ")
			if key == "" || seen[key] || (onlyOpen && it.Done) {
				continue
			}
			seen[key] = true
			it.Done = false
			out = append(out, it)
		}
	}
	add(p.Done, true)
	add(p.Pending, true)
	add(p.Tomorrow, true)
	return out
}
