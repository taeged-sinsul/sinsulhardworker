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

// Palette.
const (
	white        = 0xffffff
	ink          = 0x111827 // titles
	body         = 0x1f2937 // body text and inputs
	labelInk     = 0x374151 // field labels
	muted        = 0x6b7280 // captions and status
	faint        = 0x9ca3af // disabled text
	blue         = 0x1b65b2
	blueDark     = 0x155394
	blueDisabled = 0xa9c3e2
	pale         = 0xe8eff8 // active navigation
	sidebar      = 0xf6f7f9
	line         = 0xe5e7eb // dividers
	cardLine     = 0xe2e6ec
	inputLine    = 0xcbd5e1
	readonlyFill = 0xf8fafc
	hoverFill    = 0xf3f4f6
	pressFill    = 0xe5e7eb
	navHover     = 0xeef0f3
	focusRing    = 0x93b4dc
	red          = 0xdc2626
	redFill      = 0xfef2f2
	amber        = 0xd97706
	green        = 0x15803d
)

// fontSpec is a font size in tenths of a point.
type fontSpec struct {
	tenths int
	bold   bool
	glyph  bool
}

var (
	fontBrand    = fontSpec{tenths: 135, bold: true}
	fontPage     = fontSpec{tenths: 150, bold: true}
	fontCard     = fontSpec{tenths: 100, bold: true}
	fontBody     = fontSpec{tenths: 95}
	fontBodyBold = fontSpec{tenths: 95, bold: true}
	fontCaption  = fontSpec{tenths: 85}
	fontPopup    = fontSpec{tenths: 110, bold: true}
	fontNav      = fontSpec{tenths: 120, glyph: true}
	fontGlyph    = fontSpec{tenths: 90, glyph: true}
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
}

func point(w win.HWND, lp win.LPARAM) (int, int) {
	dpi := w.GetDpiForWindow()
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

// paint renders a window through an off-screen bitmap to avoid flicker.
func (a *app) paint(w win.HWND, alarm bool) {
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
	mem.SetBkMode(co.BKMODE_TRANSPARENT)
	width, height := (int(r.Right)*96+c.dpi-1)/c.dpi, (int(r.Bottom)*96+c.dpi-1)/c.dpi
	c.fillPx(r, white)
	if alarm {
		a.paintAlarm(c, width, height)
	} else {
		a.paintMain(c, width, height)
	}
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
			if !p.visible(d.group) {
				continue
			}
			r := p.locate(d.item)
			switch d.kind {
			case artCard:
				c.round(r.x, r.y, r.w, r.h, 6, cardLine, white)
			case artLine:
				c.box(r.x, r.y, r.w, 1, line)
			case artNote:
				c.text(r.x, r.y, r.w, r.h, d.font, d.fg, d.text, co.DT_WORDBREAK)
			default:
				s := d.text
				if d.textFn != nil {
					s = d.textFn()
				}
				c.text(r.x, r.y, r.w, r.h, d.font, d.fg, s, d.flags)
			}
		}
		focus := win.GetFocus()
		for _, ctl := range p.controls {
			if !p.visible(ctl.group) {
				continue
			}
			r := p.locate(ctl.item)
			switch {
			case ctl.kind == ctlEdit && !ctl.bare:
				border, fill := inputLine, white
				if ctl.readonly || !enabled(ctl.HWND) {
					fill = readonlyFill
				}
				if ctl.HWND == focus && !ctl.readonly {
					border = blue
				}
				c.round(r.x, r.y, r.w, r.h, 5, border, fill)
			case ctl.kind == ctlList:
				c.round(r.x, r.y, r.w, r.h, 0, cardLine, white)
			}
		}
	}
	// Status bar.
	c.box(0, height-footerH, width, footerH, sidebar)
	c.box(0, height-footerH, width, 1, line)
	meta := fmt.Sprintf("알림 %d건   ·   %s   ·   v%s", len(a.pending), a.syncLabel(), strings.TrimPrefix(a.version, "v"))
	status := a.status
	if status == "" {
		status = "준비됨"
	}
	c.text(width-416, height-footerH, 400, footerH, fontCaption, muted, meta, co.DT_RIGHT)
	c.text(16, height-footerH, width-450, footerH, fontCaption, muted, status, 0)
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
