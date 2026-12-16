package xlsx

import (
	"math"
	"runtime"
	"strings"

	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"
	platform "sinsulhardworker/internal/platform/windows"
)

// GDIMeasurer uses a 96 DPI logical font so the exported workbook does not
// change with the monitor on which the review window happens to be open.
type GDIMeasurer struct{}

func (GDIMeasurer) Lines(text string, widthChars, fontSizePt float64) int {
	fallback := func() int { return (EstimateMeasurer{}).Lines(text, widthChars, fontSizePt) }
	if fontSizePt <= 0 {
		fontSizePt = 11
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	dc, err := win.HWND(0).GetDC()
	if err != nil {
		return fallback()
	}
	defer win.HWND(0).ReleaseDC(dc)
	lf := win.LOGFONT{Height: -int32(math.Round(fontSizePt * 96 / 72)), CharSet: co.CHARSET_DEFAULT}
	lf.SetFaceName("Malgun Gothic")
	font, err := win.CreateFontIndirect(&lf)
	if err != nil {
		return fallback()
	}
	defer font.DeleteObject()
	old, err := dc.SelectObjectFont(font)
	if err != nil {
		return fallback()
	}
	defer dc.SelectObjectFont(old)
	unit, err := dc.GetTextExtentPoint32("0")
	if err != nil || unit.Cy <= 0 {
		return fallback()
	}
	width := max(1, int32(math.Floor(widthChars*float64(unit.Cx)*11/fontSizePt))-5)
	total := 0
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if line == "" {
			total++
			continue
		}
		r := win.RECT{Right: width}
		h := platform.DrawText(dc, line, &r, co.DT_CALCRECT|co.DT_WORDBREAK|co.DT_NOPREFIX|co.DT_EDITCONTROL)
		if h <= 0 || r.Right > width {
			return fallback()
		}
		total += (h + int(unit.Cy) - 1) / int(unit.Cy)
	}
	return max(1, total)
}
