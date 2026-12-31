package markdown

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// Carry groups name the part of a journal an unfinished item belongs to.
const (
	CarryProgress  = "progress"
	CarryNext      = "next"
	CarryWaiting   = "waiting"
	CarryLongTerm  = "longterm"
	CarryRecurring = "recurring"
)

const (
	groupDone   = "done"   // only items explicitly left unchecked carry over
	groupStatus = "status" // a parent such as "업무 상태 및 다음 액션"
)

// CarryGroups lists the groups in display order.
var CarryGroups = []string{CarryProgress, CarryNext, CarryWaiting, CarryLongTerm, CarryRecurring}

// CarryLabels are the Korean group names used for headings and prompts.
var CarryLabels = map[string]string{
	CarryProgress: "진행 중", CarryNext: "예정", CarryWaiting: "대기", CarryLongTerm: "장기 업무 추적", CarryRecurring: "반복 일정",
}

var (
	reAnyHeading = regexp.MustCompile(`^(#{1,6})\s+(.*)$`)
	reNumber     = regexp.MustCompile(`^(\d+)((?:\.\d+)*)[.)]?\s*`)
	reLabel      = regexp.MustCompile(`\[[^\]]*\]`)
)

// headingGroup classifies a heading by its words, because users number and
// name these sections differently from day to day.
func headingGroup(title string) string {
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(title, w) {
				return true
			}
		}
		return false
	}
	switch {
	case has("업무 상태", "다음 액션"):
		return groupStatus
	case has("장기"):
		return CarryLongTerm
	case has("반복"):
		return CarryRecurring
	case has("진행 중", "진행중", "미완료"):
		return CarryProgress
	case has("완료", "오늘 한 일", "오늘의 주요 업무"):
		return groupDone
	case has("대기", "특정 일정", "확인이 필요"):
		return CarryWaiting
	case has("예정", "내일", "다음 주", "이번 주", "차주"):
		return CarryNext
	}
	return ""
}

type carryHeading struct {
	line, level int
	title       string
	group       string
	named       bool // classified by its own words, not inherited
}

// carryHeadings classifies every heading. Subheadings are classified only
// under a status section, so a meeting titled "2차 보고 (예정)" is not a list.
func carryHeadings(lines []string) []carryHeading {
	var out []carryHeading
	parent, parentLevel := "", 0
	for i, l := range lines {
		m := reAnyHeading.FindStringSubmatch(strings.TrimSpace(l))
		if m == nil {
			continue
		}
		h := carryHeading{line: i, level: len(m[1]), title: strings.TrimSpace(reNumber.ReplaceAllString(m[2], ""))}
		switch {
		case h.level == 1:
			parent, parentLevel = "", 0
		case parentLevel == 0 || h.level <= parentLevel:
			parent, parentLevel = headingGroup(h.title), h.level
			h.group, h.named = parent, parent != ""
		case parent == groupStatus:
			h.group = headingGroup(h.title)
			h.named = h.group != ""
			if !h.named && len(out) > 0 && out[len(out)-1].level < h.level {
				h.group = out[len(out)-1].group
			}
		default:
			h.group = parent
			// The app layout nests these two lists under sections 2 and 3.
			for _, g := range []string{CarryWaiting, CarryRecurring} {
				if parent != "" && parent != CarryLongTerm && h.title == CarryLabels[g] {
					h.group, h.named = g, true
				}
			}
		}
		out = append(out, h)
	}
	return out
}

func carryKey(s string) string { return strings.Join(strings.Fields(strings.ToLower(s)), " ") }

func emptyEntry(s string) bool {
	switch strings.Trim(s, "()*. ") {
	case "", "없음", "해당 없음", "-":
		return true
	}
	return false
}

// ParseCarryOver returns every unfinished item of a journal with its group.
// It reads both the app layout and hand-written journals whose lists sit
// under headings such as "5.2. 현재 진행 중" or "5.5. 장기 업무 추적 목록".
func ParseCarryOver(md string) []ChecklistItem {
	lines := splitLines(md)
	heads := carryHeadings(lines)
	at := map[string]int{}
	var out []ChecklistItem
	add := func(group string, items []ChecklistItem) {
		for _, it := range items {
			key := carryKey(it.Text)
			if key == "" || it.Done || emptyEntry(it.Text) {
				continue
			}
			it.Group = group
			// The same work can be listed both as waiting and long-term. Keep
			// both lists, but never repeat an item within one.
			if i, ok := at[group+"\x00"+key]; ok {
				if len(out[i].Children) == 0 {
					out[i].Children = it.Children
				}
				continue
			}
			at[group+"\x00"+key] = len(out)
			out = append(out, it)
		}
	}
	status := false
	for _, h := range heads {
		status = status || h.group == groupStatus
	}
	for i, h := range heads {
		end := len(lines)
		if i+1 < len(heads) {
			end = heads[i+1].line
		}
		body := strings.Join(lines[h.line+1:end], "\n")
		group := h.group
		if group == "" && h.level > 1 && !status {
			// Unknown wording in the app layout: fall back to its numbers.
			if m := reHeading.FindStringSubmatch(strings.TrimSpace(lines[h.line])); m != nil {
				group = map[string]string{"1": groupDone, "2": CarryProgress, "3": CarryNext}[m[2]]
			}
			if group != "" {
				if group == groupDone {
					group = CarryProgress
				}
				add(group, ParseChecklist(body))
			}
			continue
		}
		switch group {
		case "":
		case groupDone, groupStatus:
			add(CarryProgress, ParseChecklist(body))
		default:
			items := parseList(body)
			if group == CarryLongTerm && !h.named && len(items) > 0 {
				// "### 5.1 과제" with plain bullets describes one task.
				task := ChecklistItem{Text: h.title}
				open := true
				for _, it := range items {
					if it.boxed {
						open = false
					}
					task.Children = append(append(task.Children, it.Text), it.Children...)
				}
				if open {
					add(group, []ChecklistItem{task})
					continue
				}
			}
			for _, it := range items {
				add(group, []ChecklistItem{it.ChecklistItem})
			}
		}
	}
	return out
}

type listItem struct {
	ChecklistItem
	boxed bool
}

// parseList is ParseChecklist that also accepts plain top-level bullets.
func parseList(body string) []listItem {
	var out []listItem
	for _, l := range splitLines(body) {
		t := strings.TrimSpace(l)
		if indentOf(l) >= 2 {
			if len(out) > 0 {
				child := ParseChecklist("- [ ] x\n" + l)[0].Children
				out[len(out)-1].Children = append(out[len(out)-1].Children, child...)
			}
			continue
		}
		if items := ParseChecklist(t); len(items) == 1 {
			out = append(out, listItem{items[0], true})
		} else if text, ok := strings.CutPrefix(t, "- "); ok {
			out = append(out, listItem{ChecklistItem{Text: strings.TrimSpace(text)}, false})
		}
	}
	return out
}

// carryCore drops labels, dates in labels and emphasis from a title.
func carryCore(s string) string {
	s = strings.NewReplacer("*", " ", "`", " ", "'", " ", "\"", " ", "‘", " ", "’", " ", "[O]", " ", "[ ]", " ").Replace(s)
	if core := strings.TrimSpace(reLabel.ReplaceAllString(s, " ")); core != "" {
		s = core
	}
	return carryKey(strings.TrimLeft(strings.TrimSpace(s), "-+• "))
}

// TaskKey identifies the same work across a memo and a journal: labels,
// emphasis and a closing "완료" do not matter.
func TaskKey(s string) string { return strings.TrimSuffix(carryCore(s), " 완료") }

// mentions reports whether a list line describes the same work as core. An AI
// draft may shorten a title or move its label, so most words are enough.
func mentions(line, core string) bool {
	if line == "" {
		return false
	}
	if line == core || strings.Contains(line, core) {
		return true
	}
	total, hit := 0, 0
	for _, w := range strings.Fields(core) {
		if utf8.RuneCountInString(w) < 2 {
			continue
		}
		total++
		if strings.Contains(line, w) {
			hit++
		}
	}
	return total >= 3 && hit*10 >= total*7
}

// EnsureCarryOver inserts items the journal no longer mentions under the
// matching heading and returns the inserted ones. An item that appears
// anywhere, including as finished work, is left to the draft. Long-term and
// recurring items must stay in their own list unless they were finished.
func EnsureCarryOver(md string, items []ChecklistItem) (string, []ChecklistItem) {
	if len(items) == 0 {
		return md, nil
	}
	lines := splitLines(md)
	heads := carryHeadings(lines)
	type entry struct {
		text, group string
		done        bool
	}
	var have []entry
	group, next := "", 0
	for i, l := range lines {
		if next < len(heads) && heads[next].line == i {
			h := heads[next]
			group = h.group
			next++
			if group == CarryLongTerm && !h.named {
				have = append(have, entry{carryCore(h.title), group, false})
			}
			continue
		}
		t := strings.TrimSpace(l)
		if indentOf(l) >= 2 || !strings.HasPrefix(t, "- ") && !strings.HasPrefix(t, "* ") {
			continue
		}
		checked := false
		if c := ParseChecklist(t); len(c) == 1 {
			checked, t = c[0].Done, c[0].Text
		}
		have = append(have, entry{carryCore(t), group, checked || group == groupDone && !strings.HasPrefix(strings.TrimSpace(l), "- [ ]")})
	}
	var missing []ChecklistItem
	for _, it := range items {
		core := carryCore(it.Text)
		own := it.Group == CarryLongTerm || it.Group == CarryRecurring
		found := false
		for _, e := range have {
			if own && e.group != it.Group && !(e.done && it.Group == CarryLongTerm) {
				continue
			}
			if mentions(e.text, core) {
				found = true
				break
			}
		}
		if !found {
			missing = append(missing, it)
		}
	}
	if len(missing) == 0 {
		return md, nil
	}
	byGroup := map[string][]ChecklistItem{}
	for _, it := range missing {
		byGroup[it.Group] = append(byGroup[it.Group], it)
	}
	// Insert from the end so earlier line numbers stay valid.
	var rest []string
	for i := len(heads) - 1; i >= 0; i-- {
		h := heads[i]
		if !h.named || len(byGroup[h.group]) == 0 {
			continue
		}
		first := true
		for _, prior := range heads[:i] {
			first = first && !(prior.named && prior.group == h.group)
		}
		if !first {
			continue
		}
		end := len(lines)
		for _, k := range heads[i+1:] {
			if k.level <= h.level || h.group != CarryLongTerm {
				end = k.line
				break
			}
		}
		body := lines[h.line+1 : end]
		for len(body) > 0 && (strings.TrimSpace(body[len(body)-1]) == "" || strings.TrimSpace(body[len(body)-1]) == "---") {
			body = body[:len(body)-1]
		}
		tail := append([]string(nil), lines[h.line+1+len(body):]...)
		var kept []string
		for _, l := range body {
			if t, ok := strings.CutPrefix(strings.TrimSpace(l), "-"); ok && indentOf(l) < 2 && emptyEntry(strings.TrimPrefix(strings.TrimSpace(t), "[ ]")) {
				continue
			}
			kept = append(kept, l)
		}
		out := append([]string(nil), lines[:h.line+1]...)
		out = append(out, kept...)
		if len(kept) == 0 || strings.TrimSpace(kept[len(kept)-1]) != "" && indentOf(kept[len(kept)-1]) < 2 && !strings.HasPrefix(strings.TrimSpace(kept[len(kept)-1]), "- ") {
			out = append(out, "")
		}
		out = append(out, strings.Split(strings.TrimRight(RenderItems(byGroup[h.group]), "\n"), "\n")...)
		if len(tail) == 0 || strings.TrimSpace(tail[0]) != "" {
			out = append(out, "")
		}
		lines = append(out, tail...)
		delete(byGroup, h.group)
	}
	for _, g := range CarryGroups {
		if len(byGroup[g]) > 0 {
			rest = append(rest, "### "+CarryLabels[g]+"\n\n"+strings.TrimRight(RenderItems(byGroup[g]), "\n"))
		}
	}
	md = strings.TrimRight(strings.Join(lines, "\n"), "\n") + "\n"
	if len(rest) > 0 {
		md += "\n## 이어진 업무 상태\n\n" + strings.Join(rest, "\n\n") + "\n"
	}
	return md, missing
}
