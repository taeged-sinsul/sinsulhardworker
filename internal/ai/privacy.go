package ai

import (
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// PrivacyConfig drives the deterministic local pre-filter (layer 1) and the
// post-generation leak detector (layer 2). Everything is configurable so no
// user- or company-specific vocabulary is hardcoded.
type PrivacyConfig struct {
	// LinePrefixes mark a whole line private when the line starts with one of
	// them after indentation, list bullets and checkboxes are skipped.
	LinePrefixes []string
	// Tags mark a line private when they occur anywhere in it.
	Tags []string
	// BlockStart/BlockEnd delimit explicit private blocks (whole trimmed line).
	BlockStart, BlockEnd string
	// Denylist keywords (case-insensitive substrings) drop the containing line
	// and are always reported as high-severity leaks if they reappear.
	Denylist []string
	// MinTokenRunes is the minimum token length tracked for leaks (default 2).
	MinTokenRunes int
	// NGram is the rune n-gram size used for fuzzy Hangul leak checks
	// (default 3, 0 or negative disables n-gram matching).
	NGram int
	// Stopwords are ignored by the leak detector; nil uses a small default.
	Stopwords []string
}

// DefaultPrivacyConfig returns the documented defaults.
func DefaultPrivacyConfig() PrivacyConfig {
	return PrivacyConfig{
		LinePrefixes:  []string{"~", "[개인]", "#private"},
		Tags:          []string{"#private", "#개인"},
		BlockStart:    "---private---",
		BlockEnd:      "---end---",
		MinTokenRunes: 2,
		NGram:         3,
	}
}

func (c PrivacyConfig) withDefaults() PrivacyConfig {
	d := DefaultPrivacyConfig()
	if c.LinePrefixes == nil {
		c.LinePrefixes = d.LinePrefixes
	}
	if c.Tags == nil {
		c.Tags = d.Tags
	}
	if c.BlockStart == "" {
		c.BlockStart = d.BlockStart
	}
	if c.BlockEnd == "" {
		c.BlockEnd = d.BlockEnd
	}
	if c.MinTokenRunes <= 0 {
		c.MinTokenRunes = d.MinTokenRunes
	}
	if c.NGram == 0 {
		c.NGram = d.NGram
	}
	return c
}

// PrivacySplit is the outcome of layer 1.
type PrivacySplit struct {
	Safe     string   // company-safe text (private lines removed)
	Private  []string // removed lines, verbatim
	Removed  int      // number of removed lines
	cfg      PrivacyConfig
	safeAll  string // safe notes plus safe item texts
	safeNorm string
}

// stripListMarker removes indentation, bullets, ordered markers and checkbox
// markers so prefix checks see the content.
func stripListMarker(line string) string {
	s := strings.TrimSpace(line)
	for {
		changed := false
		for _, b := range []string{"- ", "* ", "+ ", "• "} {
			if strings.HasPrefix(s, b) {
				s, changed = strings.TrimSpace(s[len(b):]), true
			}
		}
		if i := strings.IndexAny(s, ".)"); i > 0 && i <= 3 && isDigits(s[:i]) && len(s) > i+1 && s[i+1] == ' ' {
			s, changed = strings.TrimSpace(s[i+1:]), true
		}
		for _, cb := range []string{"[ ]", "[O]", "[o]", "[x]", "[X]", "[v]", "[V]", "[-]", "[✓]", "[]"} {
			if strings.HasPrefix(s, cb+" ") || s == cb {
				s, changed = strings.TrimSpace(s[len(cb):]), true
			}
		}
		if !changed {
			return s
		}
	}
}

func isDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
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

// IsPrivateLine reports whether a single line (e.g. a work item title) is
// private under the line-level rules (prefixes, tags, denylist).
func (c PrivacyConfig) IsPrivateLine(line string) bool {
	c = c.withDefaults()
	content := stripListMarker(line)
	lower := strings.ToLower(content)
	for _, p := range c.LinePrefixes {
		if p != "" && strings.HasPrefix(lower, strings.ToLower(p)) {
			return true
		}
	}
	if HasPersonalLabel(content) && slices.Contains(c.LinePrefixes, personalLabel) {
		return true
	}
	for _, t := range c.Tags {
		if t != "" && strings.Contains(lower, strings.ToLower(t)) {
			return true
		}
	}
	for _, d := range c.Denylist {
		if d != "" && strings.Contains(lower, strings.ToLower(d)) {
			return true
		}
	}
	return false
}

const personalLabel = "[개인]"

// HasPersonalLabel reports whether [개인] is one of the labels that open a
// line, as in "- [ ] **[대기][개인]** 은행 방문".
func HasPersonalLabel(line string) bool {
	s := stripListMarker(line)
	for {
		s = strings.TrimLeft(s, "* ")
		if strings.HasPrefix(s, personalLabel) {
			return true
		}
		end := strings.IndexByte(s, ']')
		if !strings.HasPrefix(s, "[") || end < 0 {
			return false
		}
		s = s[end+1:]
	}
}

// WithoutPersonalLabel keeps every rule except the [개인] label.
func (c PrivacyConfig) WithoutPersonalLabel() PrivacyConfig {
	c = c.withDefaults()
	c.LinePrefixes = slices.DeleteFunc(slices.Clone(c.LinePrefixes), func(p string) bool { return p == personalLabel })
	return c
}

// Split applies layer 1 to free-form notes. Lines nested (more indented)
// under a private list line are private too, and an unterminated private
// block hides everything after its start marker.
func (c PrivacyConfig) Split(text string) PrivacySplit {
	c = c.withDefaults()
	text = strings.ReplaceAll(text, "\r\n", "\n")
	var safe []string
	res := PrivacySplit{cfg: c}
	depth := 0
	parentIndent := -1
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		content := stripListMarker(line)
		switch {
		case strings.EqualFold(content, c.BlockStart):
			depth++
			res.Private = append(res.Private, line)
			continue
		case strings.EqualFold(content, c.BlockEnd):
			if depth > 0 {
				depth--
			}
			res.Private = append(res.Private, line)
			continue
		case depth > 0:
			res.Private = append(res.Private, line)
			continue
		}
		if trimmed == "" {
			safe = append(safe, line)
			continue
		}
		ind := indentOf(line)
		if parentIndent >= 0 && ind > parentIndent {
			res.Private = append(res.Private, line)
			continue
		}
		parentIndent = -1
		if c.IsPrivateLine(line) {
			res.Private = append(res.Private, line)
			parentIndent = ind
			continue
		}
		safe = append(safe, line)
	}
	res.Removed = len(res.Private)
	res.Safe = collapseBlank(strings.Join(safe, "\n"))
	res.safeAll = res.Safe
	res.safeNorm = strings.ToLower(res.Safe)
	return res
}

func collapseBlank(s string) string {
	lines := strings.Split(s, "\n")
	out := lines[:0]
	blank := false
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			if blank {
				continue
			}
			blank = true
			out = append(out, "")
			continue
		}
		blank = false
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// Leak is one suspected private fragment found in generated company output.
type Leak struct {
	Field    string `json:"field"`
	Token    string `json:"token"`
	Kind     string `json:"kind"`     // denylist | token | ngram
	Severity string `json:"severity"` // high | medium
}

var particles = []string{"에서는", "으로는", "에서", "으로", "에게", "한테", "께서", "까지", "부터", "이랑", "랑", "은", "는", "이", "가", "을", "를", "에", "의", "와", "과", "도", "로", "께", "만"}

var defaultStopwords = []string{
	"the", "and", "for", "with", "from", "this", "that", "todo", "done",
	"오늘", "내일", "어제", "오전", "오후", "종일", "확인", "진행", "완료", "예정", "관련", "업무", "개인", "private", "메모", "일정", "처리", "작업",
}

func tokenize(s string) []string {
	fields := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	return fields
}

func stem(tok string) string {
	for _, p := range particles {
		if strings.HasSuffix(tok, p) && utf8.RuneCountInString(tok)-utf8.RuneCountInString(p) >= 2 {
			return strings.TrimSuffix(tok, p)
		}
	}
	return tok
}

func hasHangul(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Hangul, r) {
			return true
		}
	}
	return false
}

// PrivateTokens returns the distinctive tokens of the removed text: tokens
// that never occur in the safe text, minus stopwords and marker words.
func (s PrivacySplit) PrivateTokens() []string {
	c := s.cfg.withDefaults()
	stop := map[string]bool{}
	sw := c.Stopwords
	if sw == nil {
		sw = defaultStopwords
	}
	for _, w := range sw {
		stop[strings.ToLower(w)] = true
	}
	for _, m := range append(append(append([]string{}, c.LinePrefixes...), c.Tags...), c.BlockStart, c.BlockEnd) {
		for _, t := range tokenize(m) {
			stop[t] = true
		}
	}
	safe := map[string]bool{}
	for _, t := range tokenize(s.safeAll) {
		safe[t], safe[stem(t)] = true, true
	}
	seen := map[string]bool{}
	var out []string
	for _, line := range s.Private {
		for _, t := range tokenize(line) {
			st := stem(t)
			n := utf8.RuneCountInString(st)
			if stop[t] || stop[st] || safe[t] || safe[st] || seen[st] || n < c.MinTokenRunes {
				continue
			}
			if isDigits(st) && n < 4 {
				continue
			}
			if !hasHangul(st) && n < 3 {
				continue
			}
			seen[st] = true
			out = append(out, st)
		}
	}
	sort.Strings(out)
	return out
}

// DetectLeaks is layer 2: it scans generated company fields (name -> text)
// for denylisted keywords, distinctive private tokens and Hangul n-grams of
// private tokens that do not occur anywhere in the safe text.
func (s PrivacySplit) DetectLeaks(fields map[string]string) []Leak {
	c := s.cfg.withDefaults()
	tokens := s.PrivateTokens()
	type gram struct{ g, from string }
	var grams []gram
	if c.NGram > 0 {
		for _, t := range tokens {
			r := []rune(t)
			if !hasHangul(t) || len(r) <= c.NGram {
				continue
			}
			for i := 0; i+c.NGram <= len(r); i++ {
				g := string(r[i : i+c.NGram])
				if !strings.Contains(s.safeNorm, g) {
					grams = append(grams, gram{g, t})
				}
			}
		}
	}
	names := make([]string, 0, len(fields))
	for k := range fields {
		names = append(names, k)
	}
	sort.Strings(names)
	var leaks []Leak
	for _, name := range names {
		text := strings.ToLower(fields[name])
		if strings.TrimSpace(text) == "" {
			continue
		}
		hit := map[string]bool{}
		for _, d := range c.Denylist {
			if d != "" && strings.Contains(text, strings.ToLower(d)) && !hit[d] {
				hit[d] = true
				leaks = append(leaks, Leak{name, d, "denylist", "high"})
			}
		}
		ftoks := map[string]bool{}
		for _, t := range tokenize(text) {
			ftoks[t], ftoks[stem(t)] = true, true
		}
		for _, t := range tokens {
			if ftoks[t] && !hit[t] {
				hit[t] = true
				leaks = append(leaks, Leak{name, t, "token", "high"})
			}
		}
		for _, g := range grams {
			if !hit[g.from] && strings.Contains(text, g.g) {
				hit[g.from] = true
				leaks = append(leaks, Leak{name, g.from, "ngram", "medium"})
			}
		}
	}
	return leaks
}
