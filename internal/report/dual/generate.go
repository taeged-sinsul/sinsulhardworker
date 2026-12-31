// Package dual coordinates the dual-output pipeline: deterministic prep,
// privacy split, the two parallel AI calls (personal Markdown and company
// report), post-checks, and the atomic export of both files.
package dual

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"sinsulhardworker/internal/ai"
	"sinsulhardworker/internal/report/markdown"
	"sinsulhardworker/internal/report/xlsx"
)

// Severity levels of a Warning.
const (
	SeverityInfo  = "info"
	SeverityWarn  = "warn"
	SeverityBlock = "block" // export refuses unless explicitly allowed
)

// Warning is a post-check finding shown to the user before export.
type Warning struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Field    string `json:"field,omitempty"`
	Message  string `json:"message"`
}

// Counter is a slot usage figure such as today 3/8.
type Counter struct {
	Used     int `json:"used"`
	Capacity int `json:"capacity"`
}

func (c Counter) String() string { return fmt.Sprintf("%d/%d", c.Used, c.Capacity) }

// Input is everything one generation needs. Wave 2 fills it from
// internal/domain and settings; this package never imports them.
type Input struct {
	Date         time.Time
	Author       string
	HireDate     time.Time // zero: Day N is omitted
	DayCountMode markdown.DayCountMode
	Holidays     []time.Time

	RawNotes string
	Items    []ai.WorkItem
	LongTerm []markdown.LongTermTask
	Overtime *markdown.OvertimeRow // today's overtime entry, if any

	JournalRoot      string // previous journals + sidecars are searched here
	LastReportDate   string // last recorded report day before Date, if known
	PreviousJournal  string // optional override of the discovered journal text
	PreviousPath     string // file name reference for the override
	PreviousSidecar  *CompanySidecar
	PersonalTemplate string // user's template.md (optional)

	CompanyTemplate []byte // pristine .xlsx template bytes
	Mapping         *xlsx.TemplateMapping
	ColumnDMode     string // overrides Mapping.ColumnDMode when set
	Privacy         *ai.PrivacyConfig
}

// DualDraft is the editable result of Generate.
type DualDraft struct {
	Date            time.Time `json:"date"`
	Author          string    `json:"author"`
	DayNumber       int       `json:"dayNumber"`
	Weekday         string    `json:"weekday"`
	RolloverSummary string    `json:"rolloverSummary,omitempty"`

	PersonalMarkdown string           `json:"personalMarkdown"`
	Company          ai.CompanyReport `json:"company"`

	Overtime        markdown.OvertimeLedger  `json:"overtime"`
	CarryOver       []markdown.ChecklistItem `json:"carryOver,omitempty"`
	CarryCandidates []ai.ReportRow           `json:"carryCandidates,omitempty"`
	Enums           ai.Enums                 `json:"enums"`
	Counters        map[string]Counter       `json:"counters"`
	Leaks           []ai.Leak                `json:"leaks,omitempty"`
	Warnings        []Warning                `json:"warnings,omitempty"`

	PersonalSource      string `json:"personalSource"` // ai | offline
	CompanySource       string `json:"companySource"`  // ai | offline
	PreviousJournalPath string `json:"previousJournalPath,omitempty"`

	Template     []byte               `json:"-"`
	Mapping      xlsx.TemplateMapping `json:"mapping"`
	TemplateInfo *xlsx.TemplateInfo   `json:"templateInfo,omitempty"`

	privacy    ai.PrivacySplit
	hasPrivacy bool
	context    ai.WorkContext
	baseWarn   []Warning // warnings that Recheck does not recompute
	decision   *decisionSnapshot
}

// Counter returns "used/capacity" for a table, e.g. "3/8".
func (d *DualDraft) Counter(table string) string { return d.Counters[table].String() }

// Blocking reports whether a block-severity warning is present.
func (d *DualDraft) Blocking() bool {
	for _, w := range d.Warnings {
		if w.Severity == SeverityBlock {
			return true
		}
	}
	return false
}

// Generator runs Generate. A zero Extractor (nil Client) works fully offline.
type Generator struct {
	Extractor ai.Extractor
	// FallbackOffline replaces a failed AI call with the deterministic draft
	// (and a warning) instead of failing the whole generation.
	FallbackOffline bool
}

// Generate prepares both drafts. See the package doc for the stages.
func (g *Generator) Generate(ctx context.Context, in Input) (*DualDraft, error) {
	if in.Date.IsZero() {
		return nil, errors.New("dual: date is required")
	}
	d := &DualDraft{Date: in.Date, Author: in.Author, Weekday: markdown.KoreanWeekday(in.Date), Template: in.CompanyTemplate}
	warn := func(code, sev, field, format string, a ...any) {
		d.baseWarn = append(d.baseWarn, Warning{code, sev, field, fmt.Sprintf(format, a...)})
	}

	// --- deterministic prep ---
	d.Mapping = xlsx.DefaultMapping()
	if in.Mapping != nil {
		d.Mapping = *in.Mapping
	}
	if in.ColumnDMode != "" {
		d.Mapping.ColumnDMode = in.ColumnDMode
	}
	if d.Mapping.ColumnDMode == "" {
		d.Mapping.ColumnDMode = xlsx.ColumnDTimeOfDay
	}
	if err := d.Mapping.Validate(); err != nil {
		return nil, err
	}
	d.Enums = ai.Enums{}
	if len(in.CompanyTemplate) > 0 {
		info, err := xlsx.Inspect(in.CompanyTemplate, d.Mapping)
		if err != nil {
			return nil, err
		}
		d.TemplateInfo = info
		// Slots, enums and export use the layout detected from the workbook.
		d.Mapping = info.Mapping
		for field, vals := range info.Enums {
			d.Enums[field] = vals
		}
		if staff := info.Lookups["staff"]; len(staff) > 0 {
			d.Enums[ai.EnumStaff] = staff
		}
		for _, dr := range info.Drift {
			warn("template_drift", SeverityWarn, "", "%s", dr)
		}
	} else {
		warn("no_template", SeverityWarn, "", "no company template loaded; dropdown values are unchecked")
	}

	if !in.HireDate.IsZero() {
		n, err := markdown.ComputeDayNumber(in.HireDate, in.Date, in.DayCountMode, in.Holidays...)
		if err != nil {
			return nil, err
		}
		d.DayNumber = n
	}

	cfg := ai.DefaultPrivacyConfig()
	if in.Privacy != nil {
		cfg = *in.Privacy
	}
	prevDate := ""
	prevText, prevName, sc := in.PreviousJournal, in.PreviousPath, in.PreviousSidecar
	if in.JournalRoot != "" && (prevText == "" || sc == nil) {
		pair, err := resolvePrevious(in.JournalRoot, in.Author, in.Date)
		if err != nil {
			return nil, err
		}
		if sc == nil {
			sc = pair.sidecar
		}
		if prevText == "" {
			if pair.journal.Path == "" {
				warn("no_previous_journal", SeverityInfo, "", "no earlier journal found; starting a fresh ledger")
			} else {
				b, err := os.ReadFile(pair.journal.Path)
				if err != nil {
					return nil, err
				}
				prevDate = pair.journal.Date.Format(time.DateOnly)
				prevText, prevName, d.PreviousJournalPath = string(b), filepath.Base(pair.journal.Path), pair.journal.Path
			}
		}
	}
	if in.LastReportDate != "" && in.JournalRoot != "" && prevDate < in.LastReportDate {
		warn("previous_missing", SeverityWarn, "", "journal %s is recorded but its file is missing; continued from %s", in.LastReportDate, cmp.Or(prevDate, "-"))
	}
	previous := ai.SplitPreviousJournal(prevText, cfg)
	safePrev := previous.Safe
	d.CarryOver = markdown.ParseCarryOver(safePrev)
	localCarry := personalCarry(prevText, cfg)
	ledger := markdown.OvertimeLedger{Month: in.Date.Format("2006-01")}
	if prevText != "" {
		// Preserve notes in the local ledger, but never interpret a table pasted
		// inside the locally appended private section as overtime.
		localBody, _, _ := strings.Cut(prevText, ai.WithheldHeading)
		ledger, _ = markdown.ParseOvertimeLedger(localBody).Advance(in.Date, filepath.Base(prevName))
	}
	if in.Overtime != nil {
		row := *in.Overtime
		if row.Date == "" {
			row.Date = in.Date.Format(time.DateOnly)
		}
		if err := ledger.Upsert(row); err != nil {
			return nil, err
		}
	}
	d.Overtime = ledger
	d.RolloverSummary = ledger.RolloverSummary()

	wc, split := ai.BuildWorkContext(in.Date.Format(time.DateOnly), in.RawNotes, in.Items, cfg)
	d.privacy, d.hasPrivacy, d.context = split, true, wc
	if sc != nil {
		for _, row := range sc.Report.Tomorrow {
			fields := (ai.CompanyReport{Tomorrow: []ai.ReportRow{row}}).Fields()
			if len(split.DetectLeaks(fields)) == 0 && safeCompanyFields(fields, cfg, previous) {
				d.CarryCandidates = append(d.CarryCandidates, row)
			}
		}
	}
	providerLedger := ledger.ForProvider()

	// --- two parallel AI calls ---
	slots := ai.SlotCapacity{
		Today: d.Mapping.Capacity(xlsx.TableToday), Tomorrow: d.Mapping.Capacity(xlsx.TableTomorrow),
		Issues: d.Mapping.Capacity(xlsx.TableIssues), Misc: d.Mapping.Misc.Capacity,
	}
	companyIn := ai.CompanyInput{Context: wc, CarryCandidates: d.CarryCandidates, Enums: d.Enums, Slots: slots, ColumnDMode: ai.ColumnDMode(d.Mapping.ColumnDMode)}
	var carryText []string
	for _, c := range d.CarryOver {
		carryText = append(carryText, c.Text+" ("+markdown.CarryLabels[c.Group]+")")
	}
	personalIn := ai.PersonalInput{
		Date: in.Date.Format(time.DateOnly), Weekday: d.Weekday, DayNumber: d.DayNumber, RolloverSummary: providerLedger.RolloverSummary(),
		RawNotes: in.RawNotes, Items: in.Items, CarryOver: carryText, PreviousJournal: safePrev, Template: in.PersonalTemplate,
		OvertimeSection: providerLedger.Render(), OvertimeMinutes: ledger.ConfirmedTotal(), Privacy: &cfg,
	}
	offlineJournal := func() string {
		safe, withheld := ai.RedactPersonal(personalIn, cfg)
		local := in
		local.RawNotes, local.Items = safe.RawNotes, safe.Items
		// Long-term fields gain labels and headings when rendered. Apply
		// privacy rules before those prefixes obscure the original markers.
		local.LongTerm = nil
		for _, task := range in.LongTerm {
			fields := []string{task.Title, task.StartDate, task.DueDate, task.Status, task.NextAction, task.FollowUp}
			raw := strings.Join(fields, "\n")
			if cfg.Split(raw).Removed > 0 {
				withheld = append(withheld, cfg.WithheldLines(strings.Split(raw, "\n"))...)
				continue
			}
			local.LongTerm = append(local.LongTerm, task)
		}
		j := markdown.BuildJournal(offlineJournalData(local, d))
		md := markdown.Render(j)
		if in.PersonalTemplate != "" {
			md = markdown.ApplyTemplate(safe.Template, j)
		}
		if in.PersonalTemplate != "" {
			// A template without placeholders still has to receive open work.
			md, _ = markdown.EnsureCarryOver(md, openCarry(local, d))
		}
		return ai.AppendWithheld(md, withheld)
	}

	var (
		wg       sync.WaitGroup
		personal *ai.PersonalResult
		company  *ai.CompanyReport
		pErr     error
		cErr     error
	)
	online := g.Extractor.Client != nil
	wg.Add(2)
	go func() {
		defer wg.Done()
		if online {
			personal, pErr = g.Extractor.Personal(ctx, personalIn)
		}
	}()
	go func() {
		defer wg.Done()
		company, cErr = g.Extractor.Company(ctx, companyIn)
	}()
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	d.PersonalSource, d.CompanySource = "ai", "ai"
	if !online {
		d.PersonalSource, d.CompanySource = "offline", "offline"
		warn("offline", SeverityInfo, "", "no AI provider configured; deterministic drafts generated")
	}
	switch {
	case !online:
		d.PersonalMarkdown = offlineJournal()
	case pErr != nil && g.FallbackOffline:
		d.PersonalMarkdown, d.PersonalSource = offlineJournal(), "offline"
		warn("ai_personal_failed", SeverityWarn, "", "personal draft fell back to offline: %v", pErr)
	case pErr != nil:
		return nil, fmt.Errorf("dual: personal draft: %w", pErr)
	default:
		d.PersonalMarkdown = personal.Markdown
		if err := ledger.VerifyTotal(personal.OvertimeMonthTotalMinutes); err != nil {
			warn("overtime_mismatch", SeverityWarn, "overtime", "%v; section 7 replaced with the deterministic ledger", err)
		}
		if d.DayNumber > 0 && personal.DayNumber != d.DayNumber {
			warn("day_number_mismatch", SeverityWarn, "dayNumber", "AI reported Day %d, computed Day %d", personal.DayNumber, d.DayNumber)
		}
	}
	if online && d.PersonalSource == "ai" {
		d.PersonalMarkdown = enforceLedger(d.PersonalMarkdown, ledger, in.PersonalTemplate != "")
		if d.DayNumber > 0 && !strings.Contains(d.PersonalMarkdown, fmt.Sprintf("Day %d", d.DayNumber)) {
			warn("day_number_missing", SeverityWarn, "dayNumber", "journal text does not mention Day %d", d.DayNumber)
		}
	}
	if d.PersonalSource == "ai" {
		var restored []markdown.ChecklistItem
		d.PersonalMarkdown, restored = ensureCarry(d.PersonalMarkdown, d.CarryOver)
		if len(restored) > 0 {
			warn("carry_restored", SeverityInfo, "", "%d items from the previous journal were missing from the draft and were added", len(restored))
		}
	}
	// Items labelled [개인] never reach the provider, so add them last.
	d.PersonalMarkdown, _ = ensureCarry(d.PersonalMarkdown, localCarry)
	switch {
	case cErr != nil && g.FallbackOffline:
		company, d.CompanySource = ai.OfflineCompany(companyIn), "offline"
		warn("ai_company_failed", SeverityWarn, "", "company draft fell back to offline: %v", cErr)
	case cErr != nil:
		return nil, fmt.Errorf("dual: company draft: %w", cErr)
	}
	if d.CompanySource == "offline" {
		appendMemoRows(company, companyIn)
	}
	d.Company = *company

	g.Recheck(d)
	if err := g.checkCompanyDecision(ctx, d, cfg, previous); err != nil {
		return nil, err
	}
	return d, nil
}

// enforceLedger makes section 7 the deterministic ledger. A custom template
// without a section 7 heading is left as-is.
func enforceLedger(md string, l markdown.OvertimeLedger, custom bool) string {
	// Change only the provider body, even if a local note contains a section 7 heading.
	if body, tail, found := strings.Cut(md, "\n"+ai.WithheldHeading+"\n"); found {
		return strings.TrimRight(enforceLedger(body, l, custom), "\n") + "\n\n" + ai.WithheldHeading + "\n" + tail
	}
	if _, ok := markdown.SectionBody(md, "7"); ok || !custom {
		return markdown.ReplaceSection(md, "7", markdown.DefaultSectionTitles[6], l.Render())
	}
	return md
}

func offlineJournalData(in Input, d *DualDraft) markdown.JournalData {
	jd := markdown.JournalData{Date: in.Date, DayNumber: d.DayNumber, LongTerm: in.LongTerm, Overtime: d.Overtime, RolloverSummary: d.RolloverSummary}
	done := map[string]bool{}
	for _, it := range in.Items {
		ci := markdown.ChecklistItem{Text: it.Title}
		if it.Note != "" {
			ci.Children = strings.Split(strings.TrimSpace(it.Note), "\n")
		}
		switch strings.ToLower(it.Status) {
		case "done":
			jd.Done = append(jd.Done, ci)
			done[normalize(it.Title)] = true
		case "skipped":
		default:
			jd.Pending = append(jd.Pending, ci)
		}
	}
	appendJournalMemo(&jd, in, done)
	finished := map[string]bool{}
	for text := range done {
		finished[markdown.TaskKey(text)] = true
	}
	for _, c := range d.CarryOver {
		if c.Group != markdown.CarryRecurring && finished[markdown.TaskKey(c.Text)] {
			continue
		}
		switch c.Group {
		case markdown.CarryProgress:
			jd.Pending = append(jd.Pending, c)
		case markdown.CarryWaiting:
			jd.Waiting = append(jd.Waiting, c)
		case markdown.CarryLongTerm:
			jd.LongTermItems = append(jd.LongTermItems, c)
		case markdown.CarryRecurring:
			jd.Recurring = append(jd.Recurring, c)
		default:
			jd.Tomorrow = append(jd.Tomorrow, c)
		}
	}
	return jd
}

// openCarry is the carried work that today's notes did not finish.
func openCarry(in Input, d *DualDraft) []markdown.ChecklistItem {
	jd := offlineJournalData(in, d)
	var out []markdown.ChecklistItem
	for _, items := range [][]markdown.ChecklistItem{jd.Pending, jd.Tomorrow, jd.Waiting, jd.LongTermItems, jd.Recurring} {
		for _, it := range items {
			if it.Group != "" {
				out = append(out, it)
			}
		}
	}
	return out
}

// ensureCarry adds missing items above the locally appended private section.
func ensureCarry(md string, items []markdown.ChecklistItem) (string, []markdown.ChecklistItem) {
	if body, tail, found := strings.Cut(md, "\n"+ai.WithheldHeading+"\n"); found {
		body, added := markdown.EnsureCarryOver(body, items)
		return strings.TrimRight(body, "\n") + "\n\n" + ai.WithheldHeading + "\n" + tail, added
	}
	return markdown.EnsureCarryOver(md, items)
}

// personalCarry returns open items labelled [개인]. They stay out of every AI
// request but must not disappear from the user's own journal. Text hidden by
// other private markers is still left behind.
func personalCarry(previous string, cfg ai.PrivacyConfig) []markdown.ChecklistItem {
	open := cfg.WithoutPersonalLabel()
	var out []markdown.ChecklistItem
	for _, it := range markdown.ParseCarryOver(ai.SanitizePreviousJournal(previous, open)) {
		if ai.HasPersonalLabel(it.Text) && cfg.IsPrivateLine(it.Text) {
			out = append(out, it)
		}
	}
	return out
}

func normalize(s string) string { return strings.Join(strings.Fields(strings.ToLower(s)), " ") }

// Recheck re-runs the company post-checks (enum normalization, slot
// counters, carry-forward evidence, leak detection). Call it after the user
// edits d.Company in the UI.
func (g *Generator) Recheck(d *DualDraft) {
	var w []Warning
	add := func(code, sev, field, format string, a ...any) {
		w = append(w, Warning{code, sev, field, fmt.Sprintf(format, a...)})
	}
	tables := []struct {
		name string
		rows *[]ai.ReportRow
	}{{xlsx.TableToday, &d.Company.Today}, {xlsx.TableTomorrow, &d.Company.Tomorrow}, {xlsx.TableIssues, &d.Company.Issues}}

	// Enum normalization, only for fields the table's template columns bind
	// (e.g. a category dropdown that exists only in the issues table).
	for _, t := range tables {
		bound := map[string]bool{}
		tm, mapped := d.Mapping.Tables[t.name]
		for _, c := range tm.Columns {
			bound[c.Field] = true
		}
		for i := range *t.rows {
			row := &(*t.rows)[i]
			for _, f := range []struct {
				key string
				val *string
			}{{ai.EnumCategory, &row.Category}, {ai.EnumProject, &row.Project}, {ai.EnumColumnD, &row.ColumnD}} {
				enum := d.Enums[f.key]
				if *f.val == "" || len(enum) == 0 || mapped && !bound[f.key] {
					continue
				}
				if fixed, ok := matchEnum(*f.val, enum); ok {
					if fixed != *f.val {
						add("enum_normalized", SeverityInfo, fmt.Sprintf("%s[%d].%s", t.name, i, f.key), "%q normalized to %q", *f.val, fixed)
						*f.val = fixed
					}
					continue
				}
				add("enum_mismatch", SeverityWarn, fmt.Sprintf("%s[%d].%s", t.name, i, f.key), "%q is not in the template dropdown (%s); cleared", *f.val, strings.Join(enum, ", "))
				*f.val = ""
			}
		}
	}

	// Slot counters.
	d.Counters = map[string]Counter{}
	for _, t := range tables {
		c := Counter{Used: len(*t.rows), Capacity: d.Mapping.Capacity(t.name)}
		d.Counters[t.name] = c
		if c.Used > c.Capacity {
			add("slot_overflow", SeverityWarn, t.name, "%s has %d rows but the template holds %d; extra rows will be dropped", t.name, c.Used, c.Capacity)
		}
	}
	d.Counters["misc"] = Counter{Used: len(d.Company.Misc), Capacity: d.Mapping.Misc.Capacity}

	// Carry-forward evidence: yesterday's plan must not be blindly copied.
	evidence := normalize(d.context.Notes)
	for _, it := range d.context.Items {
		evidence += " " + normalize(it.Title+" "+it.Note)
	}
	used := map[string]bool{}
	for _, t := range tables[:2] {
		for i, row := range *t.rows {
			key := normalize(row.Task)
			for _, c := range d.CarryCandidates {
				if normalize(c.Task) != key {
					continue
				}
				used[key] = true
				if t.name == xlsx.TableToday && !hasEvidence(key, evidence) {
					add("carry_unverified", SeverityWarn, fmt.Sprintf("today[%d].task", i), "%q equals yesterday's plan but today's notes show no evidence it was done", row.Task)
				}
			}
		}
	}
	for _, c := range d.CarryCandidates {
		if !used[normalize(c.Task)] && c.Task != "" {
			add("carry_unresolved", SeverityInfo, "carry", "yesterday's planned item %q is not in today's report; confirm it is finished or still planned", c.Task)
		}
	}

	// Privacy leak detection on the company content.
	d.Leaks = nil
	if d.hasPrivacy {
		d.Leaks = d.privacy.DetectLeaks(d.Company.Fields())
		for _, l := range d.Leaks {
			sev := SeverityWarn
			if l.Severity == "high" {
				sev = SeverityBlock
			}
			add("privacy_leak", sev, l.Field, "possible private content %q (%s match) in company report", l.Token, l.Kind)
		}
	}
	d.Warnings = append(append([]Warning(nil), d.baseWarn...), w...)
	d.addDecisionWarnings()
}

func matchEnum(v string, enum []string) (string, bool) {
	t := strings.TrimSpace(v)
	for _, e := range enum {
		if e == t {
			return e, true
		}
	}
	for _, e := range enum {
		if strings.EqualFold(strings.ReplaceAll(e, " ", ""), strings.ReplaceAll(t, " ", "")) {
			return e, true
		}
	}
	var hit []string
	for _, e := range enum {
		if utf8.RuneCountInString(t) >= 2 && (strings.Contains(e, t) || strings.Contains(t, e)) {
			hit = append(hit, e)
		}
	}
	if len(hit) == 1 {
		return hit[0], true
	}
	return "", false
}

func hasEvidence(task, evidence string) bool {
	for _, tok := range strings.Fields(task) {
		if utf8.RuneCountInString(tok) >= 2 && strings.Contains(evidence, tok) {
			return true
		}
	}
	return false
}
