package markdown

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// OvertimeRow is one day of the overtime ledger.
type OvertimeRow struct {
	Date             string // YYYY-MM-DD
	ScheduledEnd     string // HH:MM
	ActualEnd        string // HH:MM (may be past midnight, e.g. 01:10)
	ExcludedMinutes  int
	ConfirmedMinutes int
	Uncertain        bool // excluded from the confirmed sum
	Note             string
}

// MonthCarry is the summary of the previous month kept after a rollover.
type MonthCarry struct {
	Month            string // YYYY-MM
	ConfirmedMinutes int
	LastFile         string // file name of the last journal written that month
}

// OvertimeLedger is the deterministic section 7 state for one month.
type OvertimeLedger struct {
	Month string // YYYY-MM
	Rows  []OvertimeRow
	Carry *MonthCarry
	// PriorMinutes is everything confirmed before Month; nil when the journal
	// keeps no running total.
	PriorMinutes *int
	// Extra holds free-form lines of section 7, such as compensatory leave
	// plans, that must survive from one journal to the next.
	Extra []string
}

// ConfirmedMinutes computes actual-scheduled-excluded, wrapping past midnight.
func ConfirmedMinutes(scheduledEnd, actualEnd string, excluded int) (int, error) {
	s, err := clock(scheduledEnd)
	if err != nil {
		return 0, err
	}
	a, err := clock(actualEnd)
	if err != nil {
		return 0, err
	}
	if a < s {
		a += 24 * 60
	}
	m := a - s - excluded
	if m < 0 {
		m = 0
	}
	return m, nil
}

func clock(s string) (int, error) {
	t, err := time.Parse("15:04", strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("markdown: invalid time %q", s)
	}
	return t.Hour()*60 + t.Minute(), nil
}

// FormatMinutes renders 150 as "2시간 30분".
func FormatMinutes(m int) string { return fmt.Sprintf("%d시간 %d분", m/60, m%60) }

// ConfirmedTotal sums confirmed minutes of certain rows only.
func (l OvertimeLedger) ConfirmedTotal() int {
	t := 0
	for _, r := range l.Rows {
		if !r.Uncertain {
			t += r.ConfirmedMinutes
		}
	}
	return t
}

// UncertainCount returns the number of rows excluded from the sum.
func (l OvertimeLedger) UncertainCount() int {
	n := 0
	for _, r := range l.Rows {
		if r.Uncertain {
			n++
		}
	}
	return n
}

// Upsert inserts or replaces the row for r.Date and keeps rows date-sorted.
// When r.ConfirmedMinutes is zero and both times are known and certain, the
// minutes are computed.
func (l *OvertimeLedger) Upsert(r OvertimeRow) error {
	if _, err := time.Parse(time.DateOnly, r.Date); err != nil {
		return fmt.Errorf("markdown: invalid overtime date %q", r.Date)
	}
	if r.ConfirmedMinutes == 0 && !r.Uncertain && r.ScheduledEnd != "" && r.ActualEnd != "" {
		m, err := ConfirmedMinutes(r.ScheduledEnd, r.ActualEnd, r.ExcludedMinutes)
		if err != nil {
			return err
		}
		r.ConfirmedMinutes = m
	}
	if l.Month == "" {
		l.Month = r.Date[:7]
	}
	for i := range l.Rows {
		if l.Rows[i].Date == r.Date {
			l.Rows[i] = r
			return nil
		}
	}
	l.Rows = append(l.Rows, r)
	sort.SliceStable(l.Rows, func(i, j int) bool { return l.Rows[i].Date < l.Rows[j].Date })
	return nil
}

// Advance derives the ledger for target from a previous journal's ledger.
// Same month: all rows and the existing carry are kept. New month: detail rows
// are reset and the latest earlier month's confirmed total plus prevFile are
// carried. rolled reports whether a month rollover happened.
func (l OvertimeLedger) Advance(target time.Time, prevFile string) (next OvertimeLedger, rolled bool) {
	month := target.Format("2006-01")
	next.Month = month
	next.Extra = append([]string(nil), l.Extra...)
	if l.PriorMinutes != nil {
		n := *l.PriorMinutes
		next.PriorMinutes = &n
	}
	byMonth := map[string][]OvertimeRow{}
	for _, r := range l.Rows {
		if len(r.Date) >= 7 {
			byMonth[r.Date[:7]] = append(byMonth[r.Date[:7]], r)
		}
	}
	next.Rows = append([]OvertimeRow(nil), byMonth[month]...)
	prevMonth := l.Month
	if prevMonth == "" {
		for m := range byMonth {
			if m > prevMonth {
				prevMonth = m
			}
		}
	}
	if prevMonth == "" || prevMonth >= month {
		if l.Carry != nil {
			c := *l.Carry
			next.Carry = &c
		}
		return next, false
	}
	prev := OvertimeLedger{Month: prevMonth, Rows: byMonth[prevMonth]}
	next.Carry = &MonthCarry{Month: prevMonth, ConfirmedMinutes: prev.ConfirmedTotal(), LastFile: prevFile}
	if next.PriorMinutes != nil {
		*next.PriorMinutes += prev.ConfirmedTotal()
	}
	return next, true
}

// RolloverSummary is the one-line month-rollover note (empty without carry).
func (l OvertimeLedger) RolloverSummary() string {
	if l.Carry == nil {
		return ""
	}
	s := fmt.Sprintf("월 전환: %s 확정 초과근무 %s 이월", l.Carry.Month, FormatMinutes(l.Carry.ConfirmedMinutes))
	if l.Carry.LastFile != "" {
		s += " (참조: " + l.Carry.LastFile + ")"
	}
	return s
}

// OvertimeMismatch reports an AI total that disagrees with Go math.
type OvertimeMismatch struct {
	Reported, Expected int
}

func (e *OvertimeMismatch) Error() string {
	return fmt.Sprintf("overtime total mismatch: AI reported %d min, ledger confirms %d min", e.Reported, e.Expected)
}

// VerifyTotal checks an AI-reported month total against the ledger.
func (l OvertimeLedger) VerifyTotal(reported int) error {
	if want := l.ConfirmedTotal(); reported != want {
		return &OvertimeMismatch{Reported: reported, Expected: want}
	}
	return nil
}

// ForProvider returns an independent copy without free-form notes or local
// filenames. Only valid clock values are retained from a parsed journal.
func (l OvertimeLedger) ForProvider() OvertimeLedger {
	l.Rows = append([]OvertimeRow(nil), l.Rows...)
	l.Extra = nil
	for i := range l.Rows {
		r := &l.Rows[i]
		r.Note = ""
		if _, err := clock(r.ScheduledEnd); err != nil {
			r.ScheduledEnd = ""
		}
		if _, err := clock(r.ActualEnd); err != nil {
			r.ActualEnd = ""
		}
	}
	if l.Carry != nil {
		c := *l.Carry
		c.LastFile = ""
		l.Carry = &c
	}
	return l
}

// Render returns the section 7 body (without heading).
func (l OvertimeLedger) Render() string {
	var b strings.Builder
	fmt.Fprintf(&b, "- 기준월: %s\n", l.Month)
	if c := l.Carry; c != nil {
		fmt.Fprintf(&b, "- 이월: %s 확정 합계 %d분 (%s)", c.Month, c.ConfirmedMinutes, FormatMinutes(c.ConfirmedMinutes))
		if c.LastFile != "" {
			fmt.Fprintf(&b, " · 참조: %s", c.LastFile)
		}
		b.WriteString("\n")
	}
	b.WriteString("\n| 날짜 | 정규퇴근 | 실제퇴근 | 제외(분) | 인정(분) | 비고 |\n| --- | --- | --- | --- | --- | --- |\n")
	for _, r := range l.Rows {
		conf := strconv.Itoa(r.ConfirmedMinutes)
		note := r.Note
		if r.Uncertain {
			conf += "?"
			if !strings.Contains(note, "미확정") {
				note = strings.TrimSpace("미확정 " + note)
			}
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %d | %s | %s |\n", r.Date, r.ScheduledEnd, r.ActualEnd, r.ExcludedMinutes, conf, escapeCell(note))
	}
	total := l.ConfirmedTotal()
	fmt.Fprintf(&b, "\n- 이번 달 확정 합계: %d분 (%s)", total, FormatMinutes(total))
	if n := l.UncertainCount(); n > 0 {
		fmt.Fprintf(&b, " · 미확정 %d건 제외", n)
	}
	b.WriteString("\n")
	if l.PriorMinutes != nil {
		all := *l.PriorMinutes + total
		fmt.Fprintf(&b, "- 전체 확정 누적: %d분 (%s)\n", all, FormatMinutes(all))
	}
	if len(l.Extra) > 0 {
		b.WriteString("\n" + strings.Join(l.Extra, "\n") + "\n")
	}
	return b.String()
}

func escapeCell(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "|", "/"), "\n", " ")
}

var (
	reMonthLine = regexp.MustCompile(`(?:기준월|기록 대상 월)[\s*]*[:：][\s*]*(\d{4}-\d{2})`)
	reCarryLine = regexp.MustCompile(`이월\s*[:：]\s*(\d{4}-\d{2})\D*?(\d+)\s*분(?:.*?참조\s*[:：]\s*(\S+))?`)
	reRowDate   = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	reLeadInt   = regexp.MustCompile(`^\d+`)
	reExcluded  = regexp.MustCompile(`^(\d+)\s*분?$`)
	reHours     = regexp.MustCompile(`(\d+)\s*시간(?:\s*(\d+)\s*분)?`)
	reMonth     = regexp.MustCompile(`\d{4}-\d{2}`)
	reField     = regexp.MustCompile(`^-\s*\**([^:：*]+?)\**\s*[:：]\**\s*(.*)$`)
)

// durationMinutes reads "2시간 30분", "45분" or a plain minute count.
func durationMinutes(s string) (int, bool) {
	if m := reHours.FindStringSubmatch(s); m != nil {
		h, _ := strconv.Atoi(m[1])
		n, _ := strconv.Atoi(m[2])
		return h*60 + n, true
	}
	v := reLeadInt.FindString(s)
	n, err := strconv.Atoi(v)
	return n, err == nil
}

// ParseOvertimeLedger reads section 7 of a journal (or the whole text when no
// section 7 heading exists). Missing sections yield an empty ledger.
func ParseOvertimeLedger(md string) OvertimeLedger {
	body, ok := SectionBody(md, "7")
	if !ok {
		body = md
	}
	var l OvertimeLedger
	var all *int
	for _, raw := range splitLines(body) {
		line := strings.TrimSpace(raw)
		if m := reMonthLine.FindStringSubmatch(line); m != nil && l.Month == "" {
			l.Month = m[1]
			continue
		}
		if m := reCarryLine.FindStringSubmatch(line); m != nil {
			n, _ := strconv.Atoi(m[2])
			l.Carry = &MonthCarry{Month: m[1], ConfirmedMinutes: n, LastFile: strings.TrimRight(m[3], ")")}
			continue
		}
		if !strings.HasPrefix(line, "|") {
			if ok && !l.field(line, &all) {
				l.Extra = append(l.Extra, strings.TrimRight(raw, " \t"))
			}
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		if len(cells) < 5 || !reRowDate.MatchString(cells[0]) {
			continue
		}
		r := OvertimeRow{Date: cells[0], ScheduledEnd: cells[1], ActualEnd: cells[2]}
		if len(cells) > 5 {
			r.Note = cells[5]
		}
		if m := reExcluded.FindStringSubmatch(cells[3]); m != nil {
			r.ExcludedMinutes, _ = strconv.Atoi(m[1])
		} else if !emptyEntry(cells[3]) {
			// A hand-written break column explains rather than counts.
			r.Note = strings.TrimSpace("휴게: " + cells[3] + " / " + r.Note)
		}
		conf := cells[4]
		r.Uncertain = conf == "" || strings.ContainsAny(conf, "?？") || strings.Contains(r.Note, "미확정") ||
			strings.Contains(r.ScheduledEnd, "?") || strings.Contains(r.ActualEnd, "?")
		if v, ok := durationMinutes(conf); ok {
			r.ConfirmedMinutes = v
		} else {
			r.Uncertain = true
		}
		l.Rows = append(l.Rows, r)
	}
	if l.Month == "" && len(l.Rows) > 0 {
		l.Month = l.Rows[len(l.Rows)-1].Date[:7]
	}
	if all != nil {
		month := OvertimeLedger{Rows: l.Rows}
		if n := *all - month.ConfirmedTotal(); n >= 0 {
			l.PriorMinutes = &n
		}
	}
	if l.Carry != nil && l.Carry.Month == "" {
		if t, err := time.Parse("2006-01", l.Month); err == nil {
			l.Carry.Month = t.AddDate(0, -1, 0).Format("2006-01")
		} else {
			l.Carry = nil
		}
	}
	l.Extra = trimExtra(l.Extra)
	return l
}

// field consumes a line that Render writes again from the ledger. It reports
// false for lines that must be kept as they are.
func (l *OvertimeLedger) field(line string, all **int) bool {
	if line == "---" || strings.HasPrefix(line, ">") || line == "- (없음)" {
		return true
	}
	if strings.HasPrefix(line, "#") {
		return strings.Contains(line, "평일 연장근무")
	}
	m := reField.FindStringSubmatch(line)
	if m == nil {
		return false
	}
	value := strings.TrimSpace(m[2])
	switch strings.TrimSpace(m[1]) {
	case "기준월", "기록 대상 월", "이번 달 확정 합계", "당월 확정 누적":
		return true
	case "전월 확정 누적":
		if n, ok := durationMinutes(reMonth.ReplaceAllString(value, "")); ok && l.Carry == nil {
			l.Carry = &MonthCarry{ConfirmedMinutes: n}
			if at := reMonth.FindStringIndex(value); at != nil && at[0] == 0 {
				l.Carry.Month = value[:at[1]]
			} else if h := reHours.FindStringIndex(value); h == nil || h[0] != 0 {
				l.Carry = nil
			}
		}
		return true
	case "전월 상세 참조":
		if f := strings.Fields(strings.ReplaceAll(value, "`", " ")); len(f) > 0 && strings.HasSuffix(f[0], ".md") && l.Carry != nil {
			l.Carry.LastFile = f[0]
		}
		return true
	case "전체 확정 누적":
		if n, ok := durationMinutes(value); ok {
			*all = &n
		}
		return true
	case "미확정 내역":
		return emptyEntry(value)
	}
	return false
}

func trimExtra(lines []string) []string {
	var out []string
	for _, l := range lines {
		if strings.TrimSpace(l) == "" && (len(out) == 0 || out[len(out)-1] == "") {
			continue
		}
		out = append(out, l)
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}
