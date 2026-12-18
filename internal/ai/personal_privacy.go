package ai

import (
	"regexp"
	"strings"
)

// WithheldHeading titles the locally appended section that holds the
// private material kept out of the personal AI call.
const WithheldHeading = "## 개인 메모 (AI 미전송)"

// RedactPersonal applies layer 1 to the personal call. Private note lines,
// private items, private item notes and private carry-over lines never reach
// the provider, and private lines in the previous journal are dropped from the
// prompt. It returns the redacted input and today's withheld lines so the
// caller can put them back into the journal locally.
func RedactPersonal(in PersonalInput, cfg PrivacyConfig) (PersonalInput, []string) {
	cfg = cfg.withDefaults()
	var withheld []string
	keep := func(lines []string) { withheld = append(withheld, cfg.WithheldLines(lines)...) }
	notes := cfg.Split(in.RawNotes)
	in.RawNotes = notes.Safe
	keep(notes.Private)

	items := make([]WorkItem, 0, len(in.Items))
	for _, it := range in.Items {
		if cfg.Split(it.Title).Removed > 0 {
			line := "- " + strings.TrimSpace(it.Title)
			if it.Status != "" {
				line += " (" + it.Status + ")"
			}
			withheld = append(withheld, line)
			for _, n := range strings.Split(strings.ReplaceAll(it.Note, "\r\n", "\n"), "\n") {
				if strings.TrimSpace(n) != "" {
					keep([]string{"  " + strings.TrimSpace(n)})
				}
			}
			continue
		}
		if it.Note != "" {
			ns := cfg.Split(it.Note)
			if len(ns.Private) > 0 {
				before := len(withheld)
				keep(ns.Private)
				if len(withheld) > before {
					head := "- " + strings.TrimSpace(it.Title) + " 메모"
					withheld = append(withheld[:before], append([]string{head}, indent(withheld[before:])...)...)
				}
			}
			it.Note = ns.Safe
		}
		items = append(items, it)
	}
	in.Items = items

	carry := make([]string, 0, len(in.CarryOver))
	for _, c := range in.CarryOver {
		if cfg.IsPrivateLine(c) {
			withheld = append(withheld, "- "+strings.TrimSpace(stripListMarker(c))+" (이월)")
			continue
		}
		carry = append(carry, c)
	}
	in.CarryOver = carry

	in.PreviousJournal = SanitizePreviousJournal(in.PreviousJournal, cfg)
	in.OvertimeSection = SanitizePreviousJournal(in.OvertimeSection, cfg)
	if in.Template != "" {
		template := SplitPreviousJournal(in.Template, cfg)
		if template.Removed > 0 || strings.Contains(in.Template, WithheldHeading) {
			in.Template = template.Safe
			keep(template.Private)
		}
	}
	return in, withheld
}

// WithheldLines prepares private material for the local appendix, omitting
// block delimiters even when a legacy renderer added bullets or checkboxes.
func (cfg PrivacyConfig) WithheldLines(lines []string) []string {
	cfg = cfg.withDefaults()
	var out []string
	for _, l := range lines {
		t := stripListMarker(l)
		if t != "" && !strings.EqualFold(t, cfg.BlockStart) && !strings.EqualFold(t, cfg.BlockEnd) {
			out = append(out, strings.TrimRight(l, " \t"))
		}
	}
	return out
}

func indent(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = "  " + strings.TrimSpace(l)
	}
	return out
}

const withheldStart = "<!-- shw:withheld:start -->"
const withheldEnd = "<!-- shw:withheld:end -->"

var overtimeLine = regexp.MustCompile(`^\s*\|\s*\d{4}-\d\d-\d\d\s*\|`)

// SanitizePreviousJournal removes local sections before interpreting any list
// structure. Legacy journals appended the section last, without an end marker,
// so a heading in the private text cannot safely resume public content.
func SanitizePreviousJournal(md string, cfg PrivacyConfig) string {
	return SplitPreviousJournal(md, cfg).Safe
}

// SplitPreviousJournal retains the removed text locally for checking whether
// a company sidecar repeats material withheld from yesterday's personal draft.
func SplitPreviousJournal(md string, cfg PrivacyConfig) PrivacySplit {
	var public, private []string
	hidden, marked := false, false
	for _, line := range strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n") {
		switch stripListMarker(line) {
		case WithheldHeading:
			hidden = true
		case withheldStart:
			hidden, marked = true, true
		case withheldEnd:
			if marked {
				hidden, marked = false, false
			}
		default:
			if hidden {
				private = append(private, line)
				continue
			}
			// A custom template may place the ledger outside section 7.
			if overtimeLine.MatchString(line) {
				cells := strings.Split(line, "|")
				if len(cells) >= 7 {
					private = append(private, strings.Join(cells[6:], "|"))
					line = strings.Join(cells[:6], "|") + "|  |"
				}
			}
			public = append(public, line)
		}
	}
	split := cfg.Split(strings.Join(public, "\n"))
	split.Private = append(split.Private, private...)
	split.Removed = len(split.Private)
	return split
}

// AppendWithheld puts the withheld lines back into the generated journal.
func AppendWithheld(md string, withheld []string) string {
	if len(withheld) == 0 {
		return md
	}
	// Do not let pasted text close its own section.
	body := strings.ReplaceAll(strings.Join(withheld, "\n"), withheldEnd, "&lt;!-- shw:withheld:end --&gt;")
	return strings.TrimRight(md, "\n") + "\n\n" + WithheldHeading + "\n" + withheldStart + "\n\n" + body + "\n" + withheldEnd + "\n"
}
