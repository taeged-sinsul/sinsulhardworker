package ai

import "strings"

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
	keep := func(lines []string) {
		for _, l := range lines {
			t := strings.TrimSpace(l)
			if t == "" || strings.EqualFold(t, cfg.BlockStart) || strings.EqualFold(t, cfg.BlockEnd) {
				continue
			}
			withheld = append(withheld, strings.TrimRight(l, " \t"))
		}
	}

	notes := cfg.Split(in.RawNotes)
	in.RawNotes = notes.Safe
	keep(notes.Private)

	items := make([]WorkItem, 0, len(in.Items))
	for _, it := range in.Items {
		if cfg.IsPrivateLine(it.Title) {
			line := "- " + strings.TrimSpace(it.Title)
			if it.Status != "" {
				line += " (" + it.Status + ")"
			}
			withheld = append(withheld, line)
			for _, n := range strings.Split(strings.ReplaceAll(it.Note, "\r\n", "\n"), "\n") {
				if strings.TrimSpace(n) != "" {
					withheld = append(withheld, "  "+strings.TrimSpace(n))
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

	if in.PreviousJournal != "" {
		prev := cfg.Split(in.PreviousJournal)
		in.PreviousJournal = stripWithheldSection(prev.Safe)
	}
	return in, withheld
}

func indent(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = "  " + strings.TrimSpace(l)
	}
	return out
}

// stripWithheldSection removes an earlier locally appended private section
// so it is not sent back to the provider as part of the previous journal.
func stripWithheldSection(md string) string {
	i := strings.Index(md, WithheldHeading)
	if i < 0 {
		return md
	}
	rest := md[i+len(WithheldHeading):]
	if j := strings.Index(rest, "\n#"); j >= 0 {
		return strings.TrimRight(md[:i], "\n") + "\n" + rest[j+1:]
	}
	return strings.TrimRight(md[:i], "\n") + "\n"
}

// AppendWithheld puts the withheld lines back into the generated journal.
func AppendWithheld(md string, withheld []string) string {
	if len(withheld) == 0 {
		return md
	}
	return strings.TrimRight(md, "\n") + "\n\n" + WithheldHeading + "\n\n" + strings.Join(withheld, "\n") + "\n"
}
