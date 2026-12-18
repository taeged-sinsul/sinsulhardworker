package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"
	"sinsulhardworker/internal/domain"
	platform "sinsulhardworker/internal/platform/windows"
)

var tabs = []string{"오늘 / 일지", "반복 루틴", "단발성 업무", "Flow", "연동 · 파일", "이력", "설정"}
var icons = []string{"", "", "", "\ue8bd", "", "", ""}

// extract-taste: calm Windows-native work tool.
//
// Feels: quiet, precise, trustworthy; white cards on a cool grey frame, one
// blue accent, Malgun Gothic text with Segoe Fluent glyphs.
// Rules: one primary action per view; status is a tone (dot, chip, toast),
// never a wall of text; explanations live in ⓘ tooltips; spacing comes from
// cardPad, rowStep and cardGap; semantic colors come in ink/fill/line triples.
// Avoid: modal message boxes for routine feedback, multi-line captions,
// competing primary buttons, decorative color without meaning.

// Palette.
const (
	white        = 0xffffff
	sidebar      = 0xf7f8fa // window frame and footer
	ink          = 0x0f172a // titles
	body         = 0x1e293b // body text and inputs
	labelInk     = 0x334155 // field labels
	muted        = 0x64748b // captions and status
	faint        = 0x94a3b8 // disabled text, separators in text
	line         = 0xe5e8ee // dividers
	cardLine     = 0xe2e6ec
	inputLine    = 0xcbd2dc
	blue         = 0x1d5fbf // the one accent
	blueDark     = 0x174d9c
	blueDisabled = 0xa9c3e2
	pale         = 0xe9f0fb // active navigation
	paleTint     = 0xf4f7fd // pale accent tint, e.g. today's rows
	focusRing    = 0x8fb3ea
	readonlyFill = 0xf8fafc
	hoverFill    = 0xf1f3f6
	pressFill    = 0xe5e8ee
	navHover     = 0xeef0f4

	// Semantic triples: ink for text and dots, fill for surfaces, line for borders.
	okInk    = 0x15803d
	okFill   = 0xf0fdf4
	okLine   = 0xbbe5c8
	warnInk  = 0xb45309
	warnFill = 0xfffbeb
	warnLine = 0xf6d98b
	red      = 0xdc2626
	redFill  = 0xfef2f2
	redLine  = 0xf8c4c4
	infoFill = 0xeff5ff
	infoLine = 0xc3d7f5

	amber = 0xd97706 // dirty markers and upcoming alarms
	green = okInk
)

// tone is the meaning of a piece of feedback.
type tone uint8

const (
	toneNone tone = iota // neutral muted text
	toneInfo
	toneSuccess
	toneWarn
	toneError
	toneBusy
)

// toneStyle is the color triple of a tone.
type toneStyle struct{ ink, fill, line int }

func (t tone) style() toneStyle {
	switch t {
	case toneInfo, toneBusy:
		return toneStyle{blue, infoFill, infoLine}
	case toneSuccess:
		return toneStyle{okInk, okFill, okLine}
	case toneWarn:
		return toneStyle{warnInk, warnFill, warnLine}
	case toneError:
		return toneStyle{red, redFill, redLine}
	default:
		return toneStyle{muted, white, line}
	}
}

// glyph is the Segoe Fluent icon of a tone.
func (t tone) glyph() string {
	switch t {
	case toneSuccess:
		return "\ue73e" // CheckMark
	case toneWarn:
		return "\ue7ba" // Warning
	case toneError:
		return "\uea39" // ErrorBadge
	case toneBusy:
		return "\ue895" // Sync
	default:
		return "\ue946" // Info
	}
}

// fontSpec is a font size in tenths of a point.
type fontSpec struct {
	tenths int
	bold   bool
	glyph  bool
}

var (
	fontBrand    = fontSpec{tenths: 135, bold: true}
	fontPage     = fontSpec{tenths: 160, bold: true}
	fontSection  = fontSpec{tenths: 105, bold: true}
	fontCard     = fontSection
	fontBody     = fontSpec{tenths: 95}
	fontBodyBold = fontSpec{tenths: 95, bold: true}
	fontCaption  = fontSpec{tenths: 90}
	fontMicro    = fontSpec{tenths: 85}
	fontPopup    = fontSpec{tenths: 110, bold: true}
	fontNav      = fontSpec{tenths: 120, glyph: true}
	fontGlyph    = fontSpec{tenths: 90, glyph: true}
	fontToast    = fontSpec{tenths: 120, glyph: true}
	fontHero     = fontSpec{tenths: 260, glyph: true} // empty-state glyph
)

type fontKey struct {
	fontSpec
	dpi int
}

// fontHeight converts tenths of a point to a LOGFONT height in pixels.
func fontHeight(tenths, dpi int) int32 { return -int32((tenths*dpi + 360) / 720) }

func (a *app) fontFor(f fontSpec, dpi int) win.HFONT {
	key := fontKey{f, dpi}
	if h, ok := a.fonts[key]; ok {
		return h
	}
	lf := win.LOGFONT{Height: fontHeight(f.tenths, dpi), CharSet: co.CHARSET_DEFAULT, Quality: co.QUALITY_CLEARTYPE}
	if f.bold {
		lf.Weight = co.FW_BOLD
	}
	faces := []string{"Malgun Gothic"}
	if f.glyph {
		faces = []string{"Segoe Fluent Icons", "Segoe MDL2 Assets"}
	}
	var font win.HFONT
	for _, face := range faces {
		lf.SetFaceName(face)
		h, err := win.CreateFontIndirect(&lf)
		if err != nil {
			continue
		}
		if f.glyph && !hasFace(h, face) {
			h.DeleteObject()
			continue
		}
		font = h
		break
	}
	if a.fonts == nil {
		a.fonts = map[fontKey]win.HFONT{}
	}
	a.fonts[key] = font
	return font
}

// GDI silently substitutes a different face for a missing icon font.
func hasFace(h win.HFONT, face string) bool {
	dc, err := win.HWND(0).GetDC()
	if err != nil {
		return false
	}
	defer win.HWND(0).ReleaseDC(dc)
	old, err := dc.SelectObjectFont(h)
	if err != nil {
		return false
	}
	defer dc.SelectObjectFont(old)
	actual, err := dc.GetTextFace()
	return err == nil && strings.EqualFold(actual, face)
}

func (a *app) freeFonts() {
	for _, h := range a.fonts {
		if h != 0 {
			h.DeleteObject()
		}
	}
	a.fonts = nil
	a.freeBrushes()
}

func point(dpi int, lp win.LPARAM) (int, int) {
	return int(int16(lp)) * 96 / dpi, int(int16(lp>>16)) * 96 / dpi
}

type canvas struct {
	dc  win.HDC
	dpi int
	app *app
}

func (c canvas) px(n int) int32       { return platform.Scale(int32(n), c.dpi) }
func (c canvas) pxf(tenths int) int32 { return int32((tenths*c.dpi + 480) / 960) }
func (c canvas) rect(x, y, w, h int) win.RECT {
	return win.RECT{Left: c.px(x), Top: c.px(y), Right: c.px(x + w), Bottom: c.px(y + h)}
}
func color(rgb int) win.COLORREF { return win.RGB(byte(rgb>>16), byte(rgb>>8), byte(rgb)) }

func (c canvas) fillPx(r win.RECT, rgb int) {
	brush, err := win.CreateBrushIndirect(&win.LOGBRUSH{Style: co.BRS_SOLID, Color: color(rgb)})
	if err != nil {
		return
	}
	defer brush.DeleteObject()
	c.dc.FillRect(&r, brush)
}
func (c canvas) box(x, y, w, h, rgb int) { c.fillPx(c.rect(x, y, w, h), rgb) }

// roundPx draws a 1 px bordered rounded rectangle; radius 0 is square.
func (c canvas) roundPx(r win.RECT, radius int32, border, fill int) {
	pen, err := win.CreatePen(co.PS_SOLID, 1, color(border))
	if err != nil {
		return
	}
	defer pen.DeleteObject()
	brush, err := win.CreateBrushIndirect(&win.LOGBRUSH{Style: co.BRS_SOLID, Color: color(fill)})
	if err != nil {
		return
	}
	defer brush.DeleteObject()
	oldPen, _ := c.dc.SelectObjectPen(pen)
	oldBrush, _ := c.dc.SelectObjectBrush(brush)
	defer c.dc.SelectObjectPen(oldPen)
	defer c.dc.SelectObjectBrush(oldBrush)
	if radius <= 0 {
		c.dc.Rectangle(r)
	} else {
		c.dc.RoundRect(r, win.SIZE{Cx: radius * 2, Cy: radius * 2})
	}
}
func (c canvas) round(x, y, w, h, radius, border, fill int) {
	c.roundPx(c.rect(x, y, w, h), c.px(radius), border, fill)
}
func (c canvas) framePx(r win.RECT, rgb int) {
	c.fillPx(win.RECT{Left: r.Left, Top: r.Top, Right: r.Right, Bottom: r.Top + 1}, rgb)
	c.fillPx(win.RECT{Left: r.Left, Top: r.Bottom - 1, Right: r.Right, Bottom: r.Bottom}, rgb)
	c.fillPx(win.RECT{Left: r.Left, Top: r.Top, Right: r.Left + 1, Bottom: r.Bottom}, rgb)
	c.fillPx(win.RECT{Left: r.Right - 1, Top: r.Top, Right: r.Right, Bottom: r.Bottom}, rgb)
}

func (c canvas) textPx(r win.RECT, f fontSpec, rgb int, s string, flags co.DT) {
	font := c.app.fontFor(f, c.dpi)
	if font == 0 {
		return
	}
	old, err := c.dc.SelectObjectFont(font)
	if err != nil {
		return
	}
	defer c.dc.SelectObjectFont(old)
	c.dc.SetBkMode(co.BKMODE_TRANSPARENT)
	c.dc.SetTextColor(color(rgb))
	if flags&co.DT_WORDBREAK == 0 {
		flags |= co.DT_VCENTER | co.DT_SINGLELINE | co.DT_END_ELLIPSIS
	}
	platform.DrawText(c.dc, s, &r, co.DT_NOPREFIX|flags)
}
func (c canvas) text(x, y, w, h int, f fontSpec, rgb int, s string, flags co.DT) {
	c.textPx(c.rect(x, y, w, h), f, rgb, s, flags)
}

// measure returns the single-line width of s in DIP.
func (c canvas) measure(f fontSpec, s string) int {
	font := c.app.fontFor(f, c.dpi)
	if font == 0 || s == "" {
		return 0
	}
	old, err := c.dc.SelectObjectFont(font)
	if err != nil {
		return 0
	}
	defer c.dc.SelectObjectFont(old)
	size, err := c.dc.GetTextExtentPoint32(s)
	if err != nil {
		return 0
	}
	return (int(size.Cx)*96 + c.dpi - 1) / c.dpi
}

// dot paints an 8 DIP status dot centred on x, y.
func (c canvas) dot(x, y, rgb int) {
	c.roundPx(win.RECT{Left: c.px(x - 4), Top: c.px(y - 4), Right: c.px(x + 4), Bottom: c.px(y + 4)}, c.px(4), rgb, rgb)
}

// pill paints a toned status pill with a dot and returns its width in DIP.
// The pill is as wide as its text, at most r.w, and right-aligned in r when
// right is set.
func (c canvas) pill(r rect, text string, t tone, right bool) int {
	if text == "" {
		return 0
	}
	s := t.style()
	w := min(c.measure(fontCaption, text)+dotTextX+10, r.w)
	x := r.x
	if right {
		x = r.x + r.w - w
	}
	c.round(x, r.y, w, r.h, r.h/2, s.line, s.fill)
	c.dot(x+dotX, r.y+r.h/2, s.ink)
	c.text(x+dotTextX, r.y, w-dotTextX-8, r.h, fontCaption, s.ink, text, 0)
	return w
}

// stepNumbers are the circled step numbers of a stepper.
var stepNumbers = []string{"①", "②", "③", "④", "⑤"}

// steps paints a workflow stepper left to right: finished steps green with
// ✓, the active step blue and bold, later steps muted.
func (c canvas) steps(r rect, labels []string, active int) {
	x := r.x
	for i, label := range labels {
		if i > 0 {
			w := c.measure(fontBody, " → ")
			c.text(x, r.y, w, r.h, fontBody, faint, " → ", 0)
			x += w
		}
		s, f, fg := stepNumbers[i%len(stepNumbers)]+" "+label, fontBody, muted
		switch {
		case i+1 < active:
			s, fg = "✓ "+label, okInk
		case i+1 == active:
			f, fg = fontBodyBold, blue
		}
		w := c.measure(f, s) + 2
		c.text(x, r.y, min(w, max(r.x+r.w-x, 0)), r.h, f, fg, s, 0)
		x += w
	}
}

// pairs paints key-value rows, skipping rows without a value.
func (c canvas) pairs(r rect, rows [][2]string) {
	y := r.y
	for _, kv := range rows {
		if strings.TrimSpace(kv[1]) == "" {
			continue
		}
		if y+22 > r.y+r.h {
			return
		}
		c.text(r.x, y, 64, 22, fontCaption, muted, kv[0], 0)
		c.text(r.x+68, y, max(r.w-68, 0), 22, fontBody, body, strings.Join(strings.Fields(kv[1]), " "), 0)
		y += 24
	}
}

// paint renders a window through an off-screen bitmap to avoid flicker.
func (a *app) paint(w win.HWND, draw func(canvas, int, int)) {
	var ps win.PAINTSTRUCT
	dc, err := w.BeginPaint(&ps)
	if err != nil {
		a.fail(err)
		return
	}
	defer w.EndPaint(&ps)
	r, err := w.GetClientRect()
	if err != nil || r.Right <= 0 || r.Bottom <= 0 {
		return
	}
	mem, err := dc.CreateCompatibleDC()
	if err != nil {
		return
	}
	defer mem.DeleteDC()
	bmp, err := dc.CreateCompatibleBitmap(int(r.Right), int(r.Bottom))
	if err != nil {
		return
	}
	defer bmp.DeleteObject()
	old, _ := mem.SelectObjectBmp(bmp)
	defer mem.SelectObjectBmp(old)
	c := canvas{dc: mem, dpi: w.GetDpiForWindow(), app: a}
	if w == a.main {
		c.dpi = a.mainDPI()
	}
	mem.SetBkMode(co.BKMODE_TRANSPARENT)
	width, height := (int(r.Right)*96+c.dpi-1)/c.dpi, (int(r.Bottom)*96+c.dpi-1)/c.dpi
	c.fillPx(r, white)
	draw(c, width, height)
	dc.BitBlt(win.POINT{}, win.SIZE{Cx: r.Right, Cy: r.Bottom}, mem, win.POINT{}, co.ROP_SRCCOPY)
}

func (a *app) paintMain(c canvas, width, height int) {
	// Sidebar.
	c.box(0, 0, sidebarW, height, sidebar)
	c.box(sidebarW-1, 0, 1, height, line)
	if a.icon != 0 {
		size := c.px(22)
		c.dc.DrawIconEx(win.POINT{X: c.px(22), Y: c.px(27)}, a.icon, win.SIZE{Cx: size, Cy: size}, 0, 0, co.DI_NORMAL)
	}
	c.text(52, 22, sidebarW-60, 32, fontBrand, ink, "SinsulHardWorker", 0)
	for i, label := range tabs {
		y := navTop + i*navH
		fg, icon := labelInk, muted
		switch {
		case a.tab == i || (i == 0 && a.tab == reviewTab):
			fg, icon = blue, blue
			c.box(0, y, sidebarW-1, navH, pale)
			c.box(0, y, 3, navH, blue)
		case a.navHot == i:
			c.box(0, y, sidebarW-1, navH, navHover)
		}
		c.text(24, y, 28, navH, fontNav, icon, icons[i], 0)
		c.text(56, y, sidebarW-64, navH, fontBody, fg, label, 0)
	}
	// Page decorations and input frames.
	if p := a.pages[a.tab]; p != nil {
		for _, d := range p.art {
			if !p.shown(d.item) {
				continue
			}
			r := p.locate(d.item)
			switch d.kind {
			case artCard:
				c.round(r.x, r.y, r.w, r.h, 8, cardLine, white)
			case artLine:
				c.box(r.x, r.y, r.w, 1, line)
			case artNote:
				c.text(r.x, r.y, r.w, r.h, d.font, d.fg, d.text, co.DT_WORDBREAK)
			case artBar:
				c.box(r.x, r.y, r.w, r.h, white)
				c.box(r.x, r.y, r.w, 1, line)
			case artPill:
				s, t := d.text, d.tone
				if d.textFn != nil {
					s = d.textFn()
				}
				if d.toneFn != nil {
					t = d.toneFn()
				}
				c.pill(r, s, t, d.flags&co.DT_RIGHT != 0)
			case artSteps:
				c.steps(r, d.labels, d.step())
			case artPairs:
				c.pairs(r, d.pairs())
			default:
				s, fg := d.text, d.fg
				if d.textFn != nil {
					s = d.textFn()
				}
				if d.fgFn != nil {
					fg = d.fgFn()
				}
				c.text(r.x, r.y, r.w, r.h, d.font, fg, s, d.flags)
			}
		}
		focus := win.GetFocus()
		for _, ctl := range p.controls {
			if !p.shown(ctl.item) {
				continue
			}
			r := p.locate(ctl.item)
			switch {
			case ctl.kind == ctlEdit && !ctl.bare:
				border, fill := inputLine, white
				// A display edit, such as a template name, reads as an active
				// value that the buttons beside it change.
				if (ctl.readonly && ctl.display == nil) || !enabled(ctl.HWND) {
					fill = readonlyFill
				}
				focused := ctl.HWND == focus && !ctl.readonly
				switch {
				case ctl.invalid:
					border = red
				case focused:
					border = blue
				}
				if focused {
					// 2 px ring outside the 1 px border.
					ring := focusRing
					if ctl.invalid {
						ring = redLine
					}
					c.roundPx(win.RECT{Left: c.px(r.x) - 2, Top: c.px(r.y) - 2, Right: c.px(r.x+r.w) + 2, Bottom: c.px(r.y+r.h) + 2}, c.px(7), ring, ring)
					c.roundPx(win.RECT{Left: c.px(r.x) - 1, Top: c.px(r.y) - 1, Right: c.px(r.x+r.w) + 1, Bottom: c.px(r.y+r.h) + 1}, c.px(6), ring, ring)
				}
				c.round(r.x, r.y, r.w, r.h, 5, border, fill)
				if ctl.invalid && ctl.invalidText != "" {
					c.text(r.x+2, r.y+r.h+4, r.w-2, 14, fontMicro, red, ctl.invalidText, 0)
				}
			case ctl.kind == ctlList:
				c.round(r.x, r.y, r.w, r.h, 0, cardLine, white)
			case ctl.chip && ctl.text() != "":
				s := ctl.tone.style()
				c.round(r.x, r.y, ctl.chipW, r.h, r.h/2, s.line, s.fill)
				c.dot(r.x+dotX, r.y+r.h/2, s.ink)
				if p.stamp != nil {
					if v := p.stamp(); v != "" {
						c.text(r.x+ctl.chipW+12, r.y, 160, r.h, fontCaption, muted, v, 0)
					}
				}
			}
		}
	}
	a.paintFooter(c, width, height)
}

// paintFooter draws the calm status strip: the last message on the left and
// sync state, alarm count and version on the right.
func (a *app) paintFooter(c canvas, width, height int) {
	top := height - footerH
	mid := top + footerH/2
	c.box(0, top, width, footerH, sidebar)
	c.box(0, top, width, 1, line)
	x := width - 16
	put := func(s string, fg int) {
		w := c.measure(fontMicro, s)
		x -= w
		c.text(x, top, w+2, footerH, fontMicro, fg, s, 0)
	}
	sep := func() { x -= 18; c.text(x, top, 18, footerH, fontMicro, faint, "·", co.DT_CENTER) }
	put("v"+strings.TrimPrefix(a.version, "v"), faint)
	sep()
	put(fmt.Sprintf("알림 %d건", len(a.pending)), muted)
	sep()
	dotColor, label := a.syncState()
	put(label, muted)
	x -= 10
	c.dot(x, mid, dotColor)
	status, t := a.status, a.statusTone
	if status == "" {
		status, t = "준비됨", toneNone
	}
	statusDot, fg := t.style().ink, muted
	switch t {
	case toneNone:
		statusDot = faint
	case toneError, toneWarn:
		fg = t.style().ink
	}
	c.dot(8+dotX, mid, statusDot)
	c.text(8+dotTextX, top, max(x-54, 0), footerH, fontMicro, fg, strings.ReplaceAll(status, "\n", " "), 0)
}

// Alarm popup geometry in DIP.
const (
	popupW, popupH       = 380, 156
	popupBtnX, popupBtnY = 21, 104
	popupBtnW, popupStep = 79, 87
	popupBtnH            = 32
	popupPrevX           = 290
	popupNextX           = 346
	popupNavY, popupNavH = 10, 26
)

var popupLabels = []string{"완료", "10분", "30분", "열기"}

func (a *app) popupButtons() ([]string, int, int) {
	if a.testTitle == "" && a.popupIndex < len(a.pending) && a.pending[a.popupIndex].Kind == domain.KindSignal {
		return []string{"완료", "10분", "30분", "열기", "무시"}, 62, 70
	}
	return popupLabels, popupBtnW, popupStep
}
func (a *app) paintAlarm(c canvas, width, height int) {
	title, meta, accent := a.testTitle, "알림 미리보기", blue
	at := time.Now().Format("15:04")
	if title == "" {
		if len(a.pending) == 0 {
			return
		}
		item := a.pending[a.popupIndex]
		title, at = item.Title, item.DueAt.Format("15:04")
		meta = "예정 " + item.DueAt.Format("01-02 15:04")
		if strings.TrimSpace(item.Note) != "" {
			meta += "  ·  " + strings.ReplaceAll(item.Note, "\n", " ")
		}
		now := time.Now()
		switch {
		case a.settings.AlarmEscalateMinutes > 0 && !now.Before(item.DueAt.Add(time.Duration(a.settings.AlarmEscalateMinutes)*time.Minute)):
			accent = red
			meta = "기한이 지났습니다  ·  " + meta
		case now.Before(item.DueAt):
			accent = amber
		}
	}
	c.framePx(c.rect(0, 0, width, height), 0xd1d5db)
	c.box(0, 0, 5, height, accent)
	c.text(21, 12, 220, 22, fontCaption, accent, "업무 알림  ·  "+at, 0)
	if len(a.pending) > 1 && a.testTitle == "" {
		c.text(popupPrevX+22, popupNavY, 34, popupNavH, fontCaption, muted, fmt.Sprintf("%d/%d", a.popupIndex+1, len(a.pending)), co.DT_CENTER)
		c.round(popupPrevX, popupNavY, 22, popupNavH, 4, inputLine, white)
		c.round(popupNextX, popupNavY, 22, popupNavH, 4, inputLine, white)
		c.text(popupPrevX, popupNavY, 22, popupNavH, fontGlyph, body, "", co.DT_CENTER)
		c.text(popupNextX, popupNavY, 22, popupNavH, fontGlyph, body, "", co.DT_CENTER)
	}
	c.text(21, 38, width-37, 28, fontPopup, ink, title, 0)
	c.text(21, 68, width-37, 22, fontCaption, muted, meta, 0)
	labels, popupBtnW, popupStep := a.popupButtons()
	for i, label := range labels {
		x := popupBtnX + i*popupStep
		bg, border, fg := white, inputLine, body
		if i == 0 {
			bg, border, fg = blue, blue, white
		}
		c.round(x, popupBtnY, popupBtnW, popupBtnH, 5, border, bg)
		c.text(x, popupBtnY, popupBtnW, popupBtnH, fontBody, fg, label, co.DT_CENTER)
	}
}

// popupHit returns the action button index under a popup point, or -1.
func (a *app) popupHit(x, y int) int {
	popupLabels, popupBtnW, popupStep := a.popupButtons()
	if y < popupBtnY || y >= popupBtnY+popupBtnH || x < popupBtnX {
		return -1
	}
	i := (x - popupBtnX) / popupStep
	if i >= len(popupLabels) || (x-popupBtnX)%popupStep >= popupBtnW {
		return -1
	}
	return i
}
