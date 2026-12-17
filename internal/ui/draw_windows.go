package ui

import (
	"syscall"
	"unsafe"

	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"
	"golang.org/x/sys/windows"
)

// Hover tracking for owner-drawn buttons uses one shared subclass procedure.
var (
	hoverApp  *app
	hoverProc = syscall.NewCallback(func(w win.HWND, msg co.WM, wp win.WPARAM, lp win.LPARAM, id, ref uintptr) uintptr {
		if a := hoverApp; a != nil {
			if c := a.byHandle[w]; c != nil {
				switch msg {
				case co.WM_MOUSEMOVE:
					if !c.hot {
						c.hot = true
						t := win.TRACKMOUSEEVENT{DwFlags: co.TME_LEAVE, HwndTrack: w}
						t.SetCbSize()
						win.TrackMouseEvent(&t)
						w.InvalidateRect(nil, false)
					}
				case co.WM_MOUSELEAVE:
					c.hot = false
					w.InvalidateRect(nil, false)
				case co.WM_SETCURSOR:
					if enabled(w) {
						setCursor.Call(uintptr(handCursor()))
						return 1
					}
				}
			}
		}
		return w.DefSubclassProc(msg, wp, lp)
	})
	setCursor = windows.NewLazySystemDLL("user32.dll").NewProc("SetCursor")
	isEnabled = windows.NewLazySystemDLL("user32.dll").NewProc("IsWindowEnabled")
	hand      win.HCURSOR
)

func enabled(w win.HWND) bool {
	ok, _, _ := isEnabled.Call(uintptr(w))
	return ok != 0
}

func handCursor() win.HCURSOR {
	if hand == 0 {
		hand, _ = win.HINSTANCE(0).LoadCursor(win.CursorResIdc(co.IDC_HAND))
	}
	return hand
}

func (p *page) hover(c *control) {
	hoverApp = p.app
	c.SetWindowSubclass(hoverProc, 1, nil)
}

// drawButton paints every owner-drawn button and tab.
func (a *app) drawButton(d *win.DRAWITEMSTRUCT) {
	c := a.byHandle[d.HwndItem]
	if c == nil {
		return
	}
	cv := canvas{dc: d.Hdc, dpi: a.main.GetDpiForWindow(), app: a}
	r := d.RcItem
	pressed := d.ItemState&co.ODS_SELECTED != 0
	disabled := d.ItemState&co.ODS_DISABLED != 0
	cv.fillPx(r, white)
	text := c.text()
	font := fontBody
	if c.icon {
		font = fontGlyph
	}
	switch c.kind {
	case ctlTab:
		fg := muted
		if c.hot && !c.selected {
			fg = ink
			cv.roundPx(win.RECT{Left: r.Left, Top: r.Top + cv.px(3), Right: r.Right, Bottom: r.Bottom - cv.px(5)}, cv.px(5), hoverFill, hoverFill)
		}
		if c.selected {
			fg, font = blue, fontBodyBold
			cv.fillPx(win.RECT{Left: r.Left, Top: r.Bottom - cv.pxf(25), Right: r.Right, Bottom: r.Bottom}, blue)
		}
		inner := r
		inner.Bottom -= cv.px(2)
		cv.textPx(inner, font, fg, text, co.DT_CENTER)
		return
	case ctlPrimary:
		bg := blue
		if pressed || c.hot {
			bg = blueDark
		}
		if disabled {
			bg = blueDisabled
		}
		cv.roundPx(r, cv.px(5), bg, bg)
		cv.textPx(r, font, white, text, co.DT_CENTER)
	case ctlDanger:
		bg, border, fg := white, red, red
		if c.hot || pressed {
			bg = redFill
		}
		if disabled {
			border, fg = line, faint
		}
		cv.roundPx(r, cv.px(5), border, bg)
		cv.textPx(r, font, fg, text, co.DT_CENTER)
	default:
		bg, border, fg := white, inputLine, body
		if c.hot {
			bg = hoverFill
		}
		if pressed {
			bg = pressFill
		}
		if disabled {
			bg, border, fg = white, line, faint
		}
		cv.roundPx(r, cv.px(5), border, bg)
		cv.textPx(r, font, fg, text, co.DT_CENTER)
	}
	if d.ItemState&co.ODS_FOCUS != 0 && d.ItemState&co.ODS(0x200) == 0 { // ODS_NOFOCUSRECT
		in := cv.px(3)
		cv.framePx(win.RECT{Left: r.Left + in, Top: r.Top + in, Right: r.Right - in, Bottom: r.Bottom - in}, focusRing)
	}
}

// MEASUREITEMSTRUCT.
type measureItem struct {
	ctlType, ctlID, item, width, height uint32
	data                                uintptr
}

// drawCombo paints owner-drawn combo box text vertically centred.
func (a *app) drawCombo(d *win.DRAWITEMSTRUCT) {
	cv := canvas{dc: d.Hdc, dpi: a.main.GetDpiForWindow(), app: a}
	r := d.RcItem
	edit := d.ItemState&co.ODS(0x1000) != 0 // ODS_COMBOBOXEDIT
	disabled := d.ItemState&co.ODS_DISABLED != 0
	bg, fg := white, body
	switch {
	case disabled:
		bg, fg = readonlyFill, faint
	case !edit && d.ItemState&co.ODS_SELECTED != 0:
		bg, fg = pale, ink
	}
	cv.fillPx(r, bg)
	if d.ItemID == ^uint32(0) {
		return
	}
	n := int(send(d.HwndItem, co.CB_GETLBTEXTLEN, uintptr(d.ItemID), 0))
	if n <= 0 {
		return
	}
	buf := make([]uint16, n+1)
	send(d.HwndItem, co.CB_GETLBTEXT, uintptr(d.ItemID), uintptr(unsafe.Pointer(&buf[0])))
	pad := cv.px(10)
	if edit {
		pad = cv.px(6)
	}
	r.Left += pad
	r.Right -= cv.px(4)
	cv.textPx(r, fontBody, fg, windows.UTF16ToString(buf), 0)
}
