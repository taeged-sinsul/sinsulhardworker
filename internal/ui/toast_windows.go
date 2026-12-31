package ui

import (
	"time"

	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"

	platform "sinsulhardworker/internal/platform/windows"
)

// Toasts are short, non-modal feedback shown at the top centre of the content
// area. They never take focus, fade in and out, and replace each other: one
// toast at a time, the newest wins. a.status keeps the last message for the
// footer and for tests, which run without a visible main window and so never
// create a toast.

const (
	toastTimer    = 3
	toastSteps    = 4                     // alpha steps per fade
	toastStep     = 30 * time.Millisecond // 4 x 30 ms = 120 ms fades
	toastSpinStep = 100 * time.Millisecond
	toastTop      = 12 // DIP below the client top
	toastMinW     = 280
	toastMaxW     = 440
	toastPad      = 14
	toastGlyphW   = 28
	toastLines    = 3
	coalesceGap   = time.Second
)

// Toast phases.
const (
	toastHidden = iota
	toastFadeIn
	toastHold
	toastFadeOut
)

// toastHold is how long a toast stays before it fades; 0 stays until clicked
// or replaced.
func toastDuration(t tone) time.Duration {
	switch t {
	case toneSuccess:
		return 3 * time.Second
	case toneInfo, toneNone:
		return 4 * time.Second
	case toneWarn:
		return 6 * time.Second
	default: // error and busy
		return 0
	}
}

// notify records text as the last message and shows it as a toast when the
// main window is visible.
func (a *app) notify(t tone, text string) {
	same := text == a.status && t == a.statusTone && time.Since(a.toastAt) < coalesceGap
	a.status, a.statusTone = text, t
	if a.main != 0 {
		a.main.InvalidateRect(nil, false)
	}
	if text == "" {
		a.hideToast()
		return
	}
	if same && a.toastVisible() && a.toastPhase != toastFadeOut {
		return
	}
	a.showToast(t, text)
}

// message shows Korean information text.
func (a *app) message(v string) { a.notify(toneInfo, v) }

// success shows the result of a completed action.
func (a *app) success(v string) { a.notify(toneSuccess, v) }

// progress shows an operation in flight. It stays until replaced.
func (a *app) progress(v string) { a.notify(toneBusy, v) }

// fault reports a background error in Korean. It does not interrupt.
func (a *app) fault(err error) {
	if err != nil {
		a.notify(toneWarn, friendlyErrorKO("", err))
	}
}

// warn reports an error of a user action in Korean. It stays until
// dismissed, instead of a modal message box.
func (a *app) warn(err error) {
	if err != nil {
		a.notify(toneError, friendlyErrorKO("", err))
	}
}

// caution reports a partial failure, such as a local save whose server
// upload failed, in amber.
func (a *app) caution(err error) {
	if err != nil {
		a.notify(toneWarn, friendlyErrorKO("", err))
	}
}

func (a *app) toastVisible() bool {
	return a.toast != 0 && a.toastPhase != toastHidden && a.toast.IsWindowVisible()
}

// ensureToast creates the toast window. Headless runs, where the main window
// is not visible, never create it.
func (a *app) ensureToast() bool {
	if a.toast != 0 {
		return true
	}
	if a.toastFailed || a.className == "" || a.main == 0 || !a.main.IsWindowVisible() {
		return false
	}
	w, err := a.createOwned(a.className+"Toast", a.toastProc, co.WS_POPUP,
		co.WS_EX_TOOLWINDOW|co.WS_EX_NOACTIVATE|co.WS_EX_LAYERED, csDropShadow, a.main)
	if err != nil {
		a.toastFailed = true
		return false
	}
	a.toast = w
	_ = w.DwmSetWindowAttribute(win.DwmAttrWindowCornerPreference(co.DWMWCP_ROUNDSMALL))
	return true
}

func (a *app) showToast(t tone, text string) {
	if !a.main.IsWindowVisible() || a.main.IsIconic() || !a.ensureToast() {
		return
	}
	a.toastTone, a.toastText, a.toastAt = t, text, time.Now()
	_ = a.toast.DwmSetWindowAttribute(win.DwmAttrBorderColor(color(t.style().line)))
	a.placeToast()
	a.toast.InvalidateRect(nil, false)
	switch a.toastPhase {
	case toastHold:
		// Replace in place without another fade.
		a.holdToast()
		return
	case toastFadeIn:
		return
	case toastFadeOut:
		// Fade back in from the current alpha.
		a.toastPhase = toastFadeIn
		return
	}
	a.toastPhase, a.toastAlpha = toastFadeIn, 0
	_ = a.toast.SetLayeredWindowAttributes(0, 0, co.LWA_ALPHA)
	a.toast.ShowWindow(co.SW_SHOWNOACTIVATE)
	a.toast.SetTimer(toastTimer, int(toastStep/time.Millisecond))
}

// holdToast starts the auto-hide countdown of the current tone.
func (a *app) holdToast() {
	a.toastPhase = toastHold
	a.toast.KillTimer(toastTimer)
	if d := toastDuration(a.toastTone); d > 0 {
		a.toast.SetTimer(toastTimer, int(d/time.Millisecond))
	} else if a.toastTone == toneBusy {
		a.toast.SetTimer(toastTimer, int(toastSpinStep/time.Millisecond))
	}
}

// hideToast fades the toast out.
func (a *app) hideToast() {
	if !a.toastVisible() || a.toastPhase == toastFadeOut {
		return
	}
	a.toastPhase = toastFadeOut
	a.toast.SetTimer(toastTimer, int(toastStep/time.Millisecond))
}

// dropToast hides the toast at once, e.g. when the main window hides.
func (a *app) dropToast() {
	if a.toast == 0 {
		return
	}
	a.toast.KillTimer(toastTimer)
	a.toastPhase, a.toastAlpha = toastHidden, 0
	a.toast.ShowWindow(co.SW_HIDE)
}

func (a *app) toastTick() {
	switch a.toastPhase {
	case toastFadeIn:
		a.toastAlpha = min(a.toastAlpha+1, toastSteps)
		_ = a.toast.SetLayeredWindowAttributes(0, byte(255*a.toastAlpha/toastSteps), co.LWA_ALPHA)
		if a.toastAlpha == toastSteps {
			a.holdToast()
		}
	case toastHold:
		if a.toastTone == toneBusy {
			a.toastSpin = (a.toastSpin + 1) % len(spinnerDots)
			a.toast.InvalidateRect(nil, false)
			return
		}
		a.hideToast()
	case toastFadeOut:
		a.toastAlpha = max(a.toastAlpha-1, 0)
		_ = a.toast.SetLayeredWindowAttributes(0, byte(255*a.toastAlpha/toastSteps), co.LWA_ALPHA)
		if a.toastAlpha == 0 {
			a.dropToast()
		}
	default:
		a.toast.KillTimer(toastTimer)
	}
}

// toastSize measures the toast for its text in DIP: 280 to 440 wide and up
// to three wrapped lines tall.
func (a *app) toastSize() (int, int) {
	dpi := a.main.GetDpiForWindow()
	dc, err := a.toast.GetDC()
	if err != nil {
		return toastMinW, 44
	}
	defer a.toast.ReleaseDC(dc)
	font := a.fontFor(fontBody, dpi)
	if font == 0 {
		return toastMinW, 44
	}
	old, err := dc.SelectObjectFont(font)
	if err != nil {
		return toastMinW, 44
	}
	defer dc.SelectObjectFont(old)
	chrome := toastPad*2 + toastGlyphW
	one := platform.DrawText(dc, "가", &win.RECT{Right: 1000, Bottom: 1000}, co.DT_CALCRECT|co.DT_SINGLELINE|co.DT_NOPREFIX)
	line := one * 96 / dpi
	single := win.RECT{Right: platform.Scale(4000, dpi), Bottom: platform.Scale(200, dpi)}
	platform.DrawText(dc, a.toastText, &single, co.DT_CALCRECT|co.DT_SINGLELINE|co.DT_NOPREFIX)
	w := min(max(int(single.Right)*96/dpi+chrome+2, toastMinW), toastMaxW)
	wrapped := win.RECT{Right: platform.Scale(int32(w-chrome), dpi), Bottom: platform.Scale(1000, dpi)}
	h := platform.DrawText(dc, a.toastText, &wrapped, co.DT_CALCRECT|co.DT_WORDBREAK|co.DT_NOPREFIX) * 96 / dpi
	h = min(h, line*toastLines)
	return w, max(h+toastPad*2-4, 44)
}

// placeToast centres the toast at the top of the content area.
func (a *app) placeToast() {
	if a.toast == 0 {
		return
	}
	area, _ := a.main.GetClientRect()
	dpi := a.main.GetDpiForWindow()
	width := int(area.Right) * 96 / dpi
	w, h := a.toastSize()
	left := int(a.px(sidebarW)) * 96 / dpi
	if width-left < w+24 {
		left = 0
	}
	x := left + (width-left-w)/2
	pt := win.POINT{X: platform.Scale(int32(x), dpi), Y: platform.Scale(toastTop, dpi)}
	if err := a.main.ClientToScreenPt(&pt); err != nil {
		return
	}
	_ = a.toast.SetWindowPos(0, pt, win.SIZE{Cx: platform.Scale(int32(w), dpi), Cy: platform.Scale(int32(h), dpi)},
		co.SWP_NOACTIVATE|co.SWP_NOZORDER|co.SWP_NOOWNERZORDER)
}

// spinnerDots are the eight dot centres of a spinner, clockwise from the top.
var spinnerDots = [...][2]int{{0, -7}, {5, -5}, {7, 0}, {5, 5}, {0, 7}, {-5, 5}, {-7, 0}, {-5, -5}}

// spinner draws a ring of dots whose dark head moves one dot per frame.
func (c canvas) spinner(x, y, frame int) {
	shades := [...]int{blue, 0x5b8fdc, 0x86aee6, 0xa9c5ee}
	for i, d := range spinnerDots {
		age := (frame - i + len(spinnerDots)) % len(spinnerDots)
		shade := shades[min(age, len(shades)-1)]
		c.round(x+d[0]-2, y+d[1]-2, 4, 4, 4, shade, shade)
	}
}

func (a *app) paintToast(c canvas, width, height int) {
	s := a.toastTone.style()
	c.framePx(c.rect(0, 0, width, height), s.line)
	c.box(0, 0, 3, height, s.ink)
	if a.toastTone == toneBusy {
		c.spinner(toastPad+(toastGlyphW-6)/2, toastPad+8, a.toastSpin)
	} else {
		c.text(toastPad, toastPad-4, toastGlyphW-6, 24, fontToast, s.ink, a.toastTone.glyph(), co.DT_CENTER)
	}
	x := toastPad + toastGlyphW
	c.text(x, toastPad-2, width-x-toastPad, height-toastPad*2+4, fontBody, ink, a.toastText, co.DT_WORDBREAK|co.DT_END_ELLIPSIS)
}

func (a *app) toastProc(w win.HWND, msg co.WM, wp win.WPARAM, lp win.LPARAM) uintptr {
	switch msg {
	case co.WM_CLOSE:
		a.dropToast()
	case co.WM_MOUSEACTIVATE:
		return 3 // MA_NOACTIVATE
	case co.WM_ERASEBKGND:
		return 1
	case co.WM_PAINT:
		a.paint(w, a.paintToast)
	case co.WM_TIMER:
		if wp == toastTimer {
			a.toastTick()
		}
	case co.WM_LBUTTONUP:
		a.hideToast()
	case co.WM_SETCURSOR:
		setCursor.Call(uintptr(handCursor()))
		return 1
	default:
		return w.DefWindowProc(msg, wp, lp)
	}
	return 0
}
