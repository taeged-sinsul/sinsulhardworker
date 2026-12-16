package xlsx

import (
	"math"
	"strings"
	"unicode"
)

// TextMeasurer estimates how many rendered lines text occupies in a wrapped
// cell. widthChars is the cell width in Excel character units (the unit of
// column widths), fontSizePt the font size. Wave 2 can plug in a Windows GDI
// implementation; tests and non-Windows builds use EstimateMeasurer.
type TextMeasurer interface {
	Lines(text string, widthChars, fontSizePt float64) int
}

// MeasurerFunc adapts a function to TextMeasurer.
type MeasurerFunc func(text string, widthChars, fontSizePt float64) int

func (f MeasurerFunc) Lines(text string, widthChars, fontSizePt float64) int {
	return f(text, widthChars, fontSizePt)
}

// EstimateMeasurer is a CJK-aware greedy word-wrap estimator. Wide runes
// (Hangul, CJK, full-width forms) count as WideUnits character widths, other
// runes as one. It errs on the side of more lines so text is never clipped.
type EstimateMeasurer struct {
	WideUnits    float64 // default 1.85
	BaseFontPt   float64 // font size the column width unit refers to, default 11
	CellPadChars float64 // horizontal cell padding in chars, default 0.8
}

func isWide(r rune) bool {
	return unicode.Is(unicode.Hangul, r) || unicode.Is(unicode.Han, r) ||
		unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) ||
		(r >= 0xFF01 && r <= 0xFF60) || (r >= 0x3000 && r <= 0x303F)
}

func (m EstimateMeasurer) runeUnits(r rune) float64 {
	wide := m.WideUnits
	if wide == 0 {
		wide = 1.85
	}
	switch {
	case isWide(r):
		return wide
	case r == ' ':
		return 0.6
	case unicode.IsUpper(r) || r == 'm' || r == 'w' || r == 'M' || r == 'W' || r == '@':
		return 1.25
	case r == 'i' || r == 'l' || r == 'j' || r == '.' || r == ',' || r == '\'' || r == '|' || r == '!':
		return 0.5
	}
	return 1
}

// Lines implements TextMeasurer.
func (m EstimateMeasurer) Lines(text string, widthChars, fontSizePt float64) int {
	base := m.BaseFontPt
	if base == 0 {
		base = 11
	}
	pad := m.CellPadChars
	if pad == 0 {
		pad = 0.8
	}
	if fontSizePt <= 0 {
		fontSizePt = base
	}
	avail := (widthChars - pad) * base / fontSizePt
	if avail < 1 {
		avail = 1
	}
	total := 0
	for _, para := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		total += m.paraLines(para, avail)
	}
	if total < 1 {
		total = 1
	}
	return total
}

func (m EstimateMeasurer) paraLines(para string, avail float64) int {
	words := strings.Split(para, " ")
	lines, cur := 1, 0.0
	space := m.runeUnits(' ')
	for i, w := range words {
		wu := 0.0
		for _, r := range w {
			wu += m.runeUnits(r)
		}
		need := wu
		if i > 0 && cur > 0 {
			need += space
		}
		if cur+need <= avail {
			cur += need
			continue
		}
		if cur > 0 {
			lines++
			cur = 0
		}
		if wu <= avail {
			cur = wu
			continue
		}
		// Break an over-long word by runes.
		for _, r := range w {
			u := m.runeUnits(r)
			if cur+u > avail && cur > 0 {
				lines++
				cur = 0
			}
			cur += u
		}
	}
	return lines
}

// rowHeight applies max(minHeightPt, lines*lineHeightPt + paddingPt), capped
// at Excel's 409pt maximum.
func rowHeight(lines int, fontSizePt, minPt float64, o RowHeightOptions) float64 {
	lh := o.LineHeightPt
	if lh == 0 {
		lh = fontSizePt * 1.4
	}
	pad := o.PaddingPt
	if pad == 0 {
		pad = 3
	}
	if o.MinHeightPt > minPt {
		minPt = o.MinHeightPt
	}
	h := math.Max(minPt, float64(lines)*lh+pad)
	return math.Min(409, math.Ceil(h*4)/4)
}
