package ui

import (
	"strconv"
	"strings"
	"time"

	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"
	"sinsulhardworker/internal/connector/flow"
)

// The API, month boundaries, selected day, and event rows all use Korean time.
func flowDay(t time.Time) time.Time {
	t = t.In(flowZone)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, flowZone)
}

func shiftFlowMonth(day time.Time, n int) time.Time {
	first := flowMonth(day).AddDate(0, n, 0)
	last := first.AddDate(0, 1, -1)
	return first.AddDate(0, 0, min(day.In(flowZone).Day(), last.Day())-1)
}

// The calendar and the agenda share the same entries, including a row on
// every day of a multi-day event. Never walk an unbounded server date range.
type flowMonthGrid struct {
	day     time.Time
	events  []flow.CalendarEvent
	byDay   [32][]int
	hot     int
	pick    func(time.Time, string)
	matches func(flow.CalendarEvent) bool
}

func (g *flowMonthGrid) populate(events []flow.CalendarEvent) {
	g.events = events
	g.byDay = [32][]int{}
	first := flowMonth(g.day)
	last := first.AddDate(0, 1, -1)
	for i, e := range events {
		start, end := flowDay(e.StartAt), flowDay(e.EndAt)
		if end.Before(start) {
			end = start
		}
		if start.Before(first) {
			start = first
		}
		if end.After(last) {
			end = last
		}
		for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
			g.byDay[d.Day()] = append(g.byDay[d.Day()], i)
		}
	}
}

func (g *flowMonthGrid) weeks() (time.Time, int) {
	m := flowMonth(g.day)
	leading := int(m.Weekday())
	return m.AddDate(0, 0, -leading), (leading + m.AddDate(0, 1, -1).Day() + 6) / 7
}

// Drawing and pointer hit tests use identical pixel divisions at every DPI.
type monthLayout struct {
	bounds                    win.RECT
	header, rowTop, rowHeight int32
	start                     time.Time
	rows                      int
}

func (g *flowMonthGrid) layout(cv canvas, r win.RECT) monthLayout {
	start, weeks := g.weeks()
	return monthLayout{r, cv.px(32), cv.px(27), cv.px(19), start, weeks}
}

func (m monthLayout) cell(i int) win.RECT {
	r := m.bounds
	x := func(c int) int32 { return r.Left + (r.Right-r.Left)*int32(c)/7 }
	y := func(row int) int32 { return r.Top + m.header + (r.Bottom-r.Top-m.header)*int32(row)/int32(m.rows) }
	return win.RECT{Left: x(i % 7), Right: x(i%7 + 1), Top: y(i / 7), Bottom: y(i/7 + 1)}
}

func (m monthLayout) capacity(cell win.RECT) int {
	return max(0, int((cell.Bottom-cell.Top-m.rowTop-1)/max(m.rowHeight, 1)))
}

func (m monthLayout) hit(x, y int32) (int, int) {
	for i := range 7 * m.rows {
		r := m.cell(i)
		if x >= r.Left && x < r.Right && y >= r.Top && y < r.Bottom {
			if y > r.Top+m.rowTop {
				if row := int((y - r.Top - m.rowTop - 1) / max(m.rowHeight, 1)); row < m.capacity(r) {
					return i, row
				}
			}
			return i, -1
		}
	}
	return -1, -1
}

func (g *flowMonthGrid) click(m monthLayout, cell, row int) {
	d := m.start.AddDate(0, 0, cell)
	key := ""
	if d.Month() == g.day.Month() && row >= 0 && row < len(g.byDay[d.Day()]) {
		key = g.events[g.byDay[d.Day()][row]].EventKey
	}
	g.pick(d, key)
}

// One native tab stop for the entire grid. Arrow keys change the day or
// week, PgUp/PgDn switch months, Home returns to today.
var flowMonthProc = editProc(func(w win.HWND, msg co.WM, wp win.WPARAM, lp win.LPARAM) uintptr {
	if hoverApp == nil {
		return w.DefSubclassProc(msg, wp, lp)
	}
	c := hoverApp.byHandle[w]
	if c == nil || c.calendar == nil {
		return w.DefSubclassProc(msg, wp, lp)
	}
	g := c.calendar
	switch msg {
	case co.WM_MOUSEMOVE, co.WM_LBUTTONUP, co.WM_MOUSELEAVE:
		bounds, _ := w.GetClientRect()
		m := g.layout(canvas{dpi: hoverApp.mainDPI()}, bounds)
		cell, row := m.hit(int32(int16(lp)), int32(int16(lp>>16)))
		if msg == co.WM_MOUSELEAVE {
			cell = -1
		}
		if g.hot != cell {
			g.hot = cell
			w.InvalidateRect(nil, false)
		}
		if msg == co.WM_LBUTTONUP && cell >= 0 {
			// The native button emits BN_CLICKED only for a valid release.
			c.click = func() { g.click(m, cell, row) }
			result := w.DefSubclassProc(msg, wp, lp)
			c.click = nil
			return result
		}
	case co.WM_GETDLGCODE:
		return w.DefSubclassProc(msg, wp, lp) | 1 // DLGC_WANTARROWS
	case co.WM_KEYDOWN:
		day := g.day
		switch wp {
		case win.WPARAM(co.VK_LEFT):
			day = day.AddDate(0, 0, -1)
		case win.WPARAM(co.VK_RIGHT):
			day = day.AddDate(0, 0, 1)
		case win.WPARAM(co.VK_UP):
			day = day.AddDate(0, 0, -7)
		case win.WPARAM(co.VK_DOWN):
			day = day.AddDate(0, 0, 7)
		case win.WPARAM(co.VK_PRIOR):
			day = shiftFlowMonth(day, -1)
		case win.WPARAM(co.VK_NEXT):
			day = shiftFlowMonth(day, 1)
		case win.WPARAM(co.VK_HOME):
			day = flowDay(time.Now())
		default:
			return w.DefSubclassProc(msg, wp, lp)
		}
		g.pick(day, "")
		return 0
	}
	return w.DefSubclassProc(msg, wp, lp)
})

func flowWeekdayInk(day time.Weekday) int {
	switch day {
	case time.Sunday:
		return red
	case time.Saturday:
		return blue
	}
	return labelInk
}

// The entire month is a single control. Buffer repaints so moving across
// dates never flashes a blank grid between the background and the events.
func (g *flowMonthGrid) paint(cv canvas, bounds win.RECT, state co.ODS) {
	w, h := bounds.Right-bounds.Left, bounds.Bottom-bounds.Top
	if w <= 0 || h <= 0 {
		return
	}
	dc, err := cv.dc.CreateCompatibleDC()
	if err != nil {
		g.draw(cv, bounds, state)
		return
	}
	defer dc.DeleteDC()
	bmp, err := cv.dc.CreateCompatibleBitmap(int(w), int(h))
	if err != nil {
		g.draw(cv, bounds, state)
		return
	}
	defer bmp.DeleteObject()
	old, err := dc.SelectObjectBmp(bmp)
	if err != nil {
		g.draw(cv, bounds, state)
		return
	}
	defer dc.SelectObjectBmp(old)
	g.draw(canvas{dc: dc, dpi: cv.dpi, app: cv.app}, win.RECT{Right: w, Bottom: h}, state)
	cv.dc.BitBlt(win.POINT{X: bounds.Left, Y: bounds.Top}, win.SIZE{Cx: w, Cy: h}, dc, win.POINT{}, co.ROP_SRCCOPY)
}

func (g *flowMonthGrid) draw(cv canvas, bounds win.RECT, state co.ODS) {
	m := g.layout(cv, bounds)
	cv.fillPx(bounds, cardLine)
	pad := cv.px(4)
	for i, label := range []string{"일", "월", "화", "수", "목", "금", "토"} {
		r := m.cell(i)
		r.Bottom, r.Top = r.Top-1, bounds.Top+1
		r.Left++
		r.Right--
		cv.fillPx(r, readonlyFill)
		cv.textPx(r, fontBodyBold, flowWeekdayInk(time.Weekday(i)), label, co.DT_CENTER)
	}
	today := flowDay(time.Now())
	for i := range 7 * m.rows {
		day := m.start.AddDate(0, 0, i)
		r := m.cell(i)
		slots := m.capacity(r)
		r.Top++
		r.Left++
		if i%7 == 6 {
			r.Right--
		}
		if i/7 == m.rows-1 {
			r.Bottom--
		}
		inMonth := day.Month() == g.day.Month()
		fg, bg := flowWeekdayInk(day.Weekday()), white
		if !inMonth {
			fg, bg = faint, readonlyFill
		}
		if g.hot == i {
			bg = hoverFill
		}
		selected := day.Equal(g.day)
		if selected {
			bg = paleTint
		}
		cv.fillPx(r, bg)
		if selected {
			cv.framePx(r, blue)
			if state&co.ODS_FOCUS != 0 {
				cv.framePx(win.RECT{Left: r.Left + 1, Top: r.Top + 1, Right: r.Right - 1, Bottom: r.Bottom - 1}, focusRing)
			}
		}
		n := win.RECT{Left: r.Left + pad, Right: r.Left + pad + cv.px(23), Top: r.Top + cv.px(2), Bottom: r.Top + cv.px(24)}
		if day.Equal(today) {
			cv.roundPx(n, cv.px(11), blue, blue)
			fg = white
		} else if selected {
			fg = blue
		}
		cv.textPx(n, fontBodyBold, fg, strconv.Itoa(day.Day()), co.DT_CENTER)
		if !inMonth {
			continue
		}
		indices := g.byDay[day.Day()]
		if extra := len(indices) - slots; extra > 0 {
			n.Left, n.Right = n.Right+1, r.Right-pad
			cv.textPx(n, fontMicro, muted, "+"+strconv.Itoa(extra), co.DT_RIGHT)
		}
		for j, idx := range indices[:min(slots, len(indices))] {
			e := g.events[idx]
			band := r
			band.Top += m.rowTop + int32(j)*m.rowHeight
			band.Bottom = band.Top + m.rowHeight - cv.px(2)
			band.Left += pad
			band.Right -= pad
			fill, accent, txt := infoFill, blue, blueDark
			if e.AllDay {
				fill, accent, txt = okFill, okInk, okInk
			}
			if g.matches(e) {
				fill, accent, txt = warnFill, amber, warnInk
			}
			cv.roundPx(band, cv.px(3), fill, fill)
			edge := band
			edge.Right = edge.Left + cv.px(3)
			cv.fillPx(edge, accent)
			band.Left += cv.px(5)
			band.Right -= cv.px(1)
			cv.textPx(band, fontMicro, txt, strings.Join(strings.Fields(e.Title), " "), 0)
		}
	}
}
