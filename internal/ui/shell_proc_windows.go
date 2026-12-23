package ui

import (
	"time"
	"unsafe"

	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"
	"golang.org/x/sys/windows"

	platform "sinsulhardworker/internal/platform/windows"
)

func (a *app) mainProc(w win.HWND, msg co.WM, wp win.WPARAM, lp win.LPARAM) uintptr {
	switch msg {
	case co.WM_GETMINMAXINFO:
		if lp == 0 {
			return 0
		}
		// MINMAXINFO holds five POINTs. Keep small monitors usable, while
		// preventing a manual resize from shrinking the type to a few pixels.
		type minMaxInfo struct{ reserved, maxSize, maxPosition, minTrack, maxTrack win.POINT }
		m := *(**minMaxInfo)(unsafe.Pointer(&lp))
		dpi := w.GetDpiForWindow()
		x, y := platform.Scale(1000, dpi), platform.Scale(620, dpi)
		if area, err := platform.WorkArea(w); err == nil {
			x = min(x, area.Right-area.Left)
			y = min(y, area.Bottom-area.Top)
		}
		m.minTrack = win.POINT{X: x, Y: y}
		return 0
	case co.WM_QUERYENDSESSION:
		if a.flush() {
			return 1
		}
		return 0
	case co.WM_CLOSE:
		if a.settings.CloseToTray && a.trayAdded {
			a.hide()
		} else {
			a.exit()
		}
	case co.WM_DESTROY:
		win.PostQuitMessage(0)
	case co.WM_ERASEBKGND:
		return 1
	case co.WM_SIZE:
		if co.SIZE_REQ(wp) == co.SIZE_REQ_MINIMIZED {
			a.dropToast()
			// Minimizing always sends the window to the tray icon, which is
			// always shown, unless the icon could not be added.
			if a.trayAdded {
				a.hide()
			}
		} else {
			if a.font != 0 && a.layoutDPI != a.fitDPI() {
				a.setFont()
			}
			if p := a.pages[a.tab]; p != nil {
				p.layout()
			}
			if a.toastVisible() {
				a.placeToast()
			}
		}
		w.InvalidateRect(nil, false)
	case co.WM_MOVE:
		if a.toastVisible() {
			a.placeToast()
		}
		return w.DefWindowProc(msg, wp, lp)
	case co.WM_DPICHANGED, co.WM_DISPLAYCHANGE, co.WM_WININICHANGE:
		if a.main != 0 {
			if msg == co.WM_DPICHANGED {
				a.setFont()
				if lp != 0 {
					r := *(**win.RECT)(unsafe.Pointer(&lp))
					a.fail(w.SetWindowPos(0, win.POINT{X: r.Left, Y: r.Top}, win.SIZE{Cx: r.Right - r.Left, Cy: r.Bottom - r.Top}, co.SWP_NOACTIVATE|co.SWP_NOZORDER))
				}
			} else if !w.IsZoomed() && !w.IsIconic() {
				a.fail(platform.ClampWindow(w))
			}
			if a.popup != 0 && a.popup.IsWindowVisible() {
				a.fail(a.place(true))
			}
			if a.toastVisible() {
				a.placeToast()
			}
		}
	case platform.WM_POWERBROADCAST:
		if wp == platform.PBT_APMRESUMEAUTOMATIC || wp == platform.PBT_APMRESUMESUSPEND {
			a.reconcile()
			a.pollMeetings()
		}
		return 1
	case platform.WM_WTSSESSION_CHANGE:
		if wp == platform.WTS_SESSION_UNLOCK || wp == platform.WTS_SESSION_LOCK {
			a.locked = wp == platform.WTS_SESSION_LOCK
			if !a.locked {
				a.pollMeetings()
			}
			a.reconcile()
		}
	case platform.WM_TIMECHANGE:
		a.reconcile()
		a.pollMeetings()
	case co.WM_PAINT:
		a.paint(w, a.paintMain)
	case co.WM_CTLCOLOREDIT, co.WM_CTLCOLORSTATIC, co.WM_CTLCOLORBTN:
		dc := win.HDC(wp)
		brush := a.whiteBrush
		c := a.byHandle[win.HWND(lp)]
		dc.SetTextColor(color(body))
		if c != nil && c.kind == ctlStatic {
			// Statics take their semantic tone and background.
			dc.SetTextColor(color(c.tone.style().ink))
			dc.SetBkMode(co.BKMODE_TRANSPARENT)
			if c.bg != 0 && c.bg != white {
				return uintptr(a.brush(c.bg))
			}
			return uintptr(brush)
		}
		if c != nil && c.kind == ctlEdit && (c.bare || c.display != nil) && c.readonly && enabled(c.HWND) {
			// A read-only body inside a card, such as event details, reads
			// as card text rather than a disabled input, and so does a
			// display edit such as a template name.
			dc.SetBkMode(co.BKMODE_OPAQUE)
			dc.SetBkColor(color(white))
		} else if c != nil && c.kind == ctlEdit && msg == co.WM_CTLCOLORSTATIC {
			// Read-only and disabled text boxes.
			brush = a.greyBrush
			dc.SetBkMode(co.BKMODE_OPAQUE)
			dc.SetBkColor(color(readonlyFill))
			if !c.readonly {
				dc.SetTextColor(color(faint))
			}
		} else if msg == co.WM_CTLCOLOREDIT {
			dc.SetBkMode(co.BKMODE_OPAQUE)
			dc.SetBkColor(color(white))
		} else {
			dc.SetBkMode(co.BKMODE_TRANSPARENT)
			dc.SetBkColor(color(white))
		}
		return uintptr(brush)
	case co.WM_DRAWITEM:
		d := *(**win.DRAWITEMSTRUCT)(unsafe.Pointer(&lp))
		if d.CtlType == co.ODT_COMBOBOX {
			a.drawCombo(d)
		} else {
			a.drawButton(d)
		}
		return 1
	case co.WM_MEASUREITEM:
		// Sent while a combo box is created, before it is registered.
		m := *(**measureItem)(unsafe.Pointer(&lp))
		m.height = uint32(a.px(28))
		if m.item == ^uint32(0) {
			m.height = uint32(a.px(fieldH - 6))
		}
		return 1
	case co.WM_NOTIFY:
		hdr := *(**win.NMHDR)(unsafe.Pointer(&lp))
		c := a.byHandle[hdr.HWndFrom]
		switch {
		case c == nil:
		case co.NM(hdr.Code) == co.LVN_ITEMCHANGED && c.change != nil:
			c.change()
		case int32(hdr.Code) == nmCustomDraw && c.kind == ctlList:
			return c.customDraw(a, *(**listDraw)(unsafe.Pointer(&lp)))
		case int32(hdr.Code) == lvnGetEmptyMarkup && c.empty != "":
			m := *(**emptyMarkup)(unsafe.Pointer(&lp))
			text, _ := windows.UTF16FromString(c.empty)
			m.flags = 1 // EMF_CENTERED
			copy(m.markup[:len(m.markup)-1], text)
			return 1
		}
	case co.WM_MOUSEMOVE:
		x, y := point(a.mainDPI(), lp)
		if hot := a.activeNavAt(x, y); hot != a.navHot {
			a.navHot = hot
			rc := win.RECT{Right: a.px(sidebarW), Bottom: a.px(navTop + len(tabs)*navH)}
			w.InvalidateRect(&rc, false)
		}
		if !a.tracking {
			t := win.TRACKMOUSEEVENT{DwFlags: co.TME_LEAVE, HwndTrack: w}
			t.SetCbSize()
			a.tracking = win.TrackMouseEvent(&t) == nil
		}
	case co.WM_MOUSELEAVE:
		a.tracking = false
		if a.navHot != -1 {
			a.navHot = -1
			w.InvalidateRect(nil, false)
		}
	case co.WM_SETCURSOR:
		if win.HWND(wp) == w && a.navHot >= 0 && uint16(lp) == 1 { // HTCLIENT
			setCursor.Call(uintptr(handCursor()))
			return 1
		}
		return w.DefWindowProc(msg, wp, lp)
	case co.WM_LBUTTONDOWN:
		x, y := point(a.mainDPI(), lp)
		if c := a.frameAt(x, y); c != nil {
			c.SetFocus()
		}
	case co.WM_LBUTTONUP:
		x, y := point(a.mainDPI(), lp)
		if i := a.activeNavAt(x, y); i >= 0 {
			a.navigate(i)
		}
	case co.WM_TIMER:
		w.KillTimer(int(wp))
		switch wp {
		case saveTimer:
			a.flush()
		case presentationTimer:
			a.refresh()
		case noticeTimer:
			a.expireNotice(time.Now())
		}
	case wake:
		a.drain()
	case reconcileMain:
		a.reconcile()
		a.triggerSync()
	case showMain:
		a.open()
	case co.WM_COMMAND:
		// Queued clicks from a page that was hidden by key removal cannot
		// start another operation. Tray commands and settings remain live.
		if a.keyMissing && lp != 0 {
			if p := a.pages[settingsTab]; p == nil || !p.ownsControl(a.byHandle[win.HWND(lp)]) {
				return 0
			}
		}
		if lp == 0 {
			a.command(int(wp) & 0xffff)
		} else if c := a.byHandle[win.HWND(lp)]; c != nil {
			code := wp >> 16
			edited := false
			switch {
			case c.kind == ctlEdit && (code == 0x100 || code == 0x200): // EN_SETFOCUS, EN_KILLFOCUS
				a.invalidateFrame(c)
				// A complete date or time takes its canonical form on blur.
				// An invalid one is only marked when the form is submitted.
				if code == 0x200 && c.normalize != nil && !c.setting && !c.formatting && !c.pasting {
					c.committed()
				}
			case code == 0 || (code == 5 && c.kind <= ctlTab): // BN_CLICKED, BN_DOUBLECLICKED
				if c.click != nil {
					c.click()
				}
				edited = c.kind == ctlCheck
			case code == 1 || code == 0x300: // CBN_SELCHANGE, EN_CHANGE
				if c.kind == ctlEdit {
					if c.formatting {
						break // the live formatter below changed the text
					}
					// Any edit clears a failed-validation mark.
					if c.invalid {
						c.invalid, c.invalidText = false, ""
						a.invalidateFrame(c)
					}
					c.liveFormat()
				}
				if c.multiline {
					c.syncScroll(a.lineH, a.mainDPI())
				}
				if c.change != nil {
					c.change()
				}
				edited = c.kind == ctlEdit || c.kind == ctlCombo
			}
			// Live dirty tracking of the settings form.
			if p := a.pages[settingsTab]; edited && a.tab == settingsTab && p != nil && p.onEdit != nil && a.byHandle[c.HWND] == c {
				p.onEdit(c)
			}
		}
	case trayMessage:
		switch co.WM(lp) {
		case co.WM_LBUTTONUP:
			a.open()
		case co.WM_RBUTTONUP:
			a.menu()
		}
	case a.taskbar:
		// Explorer (re)started: add the icon again, also after a failed
		// first attempt at login. A hidden window must stay reachable.
		a.trayAdded = false
		// A repeated broadcast may find the icon already registered.
		if err := a.tray(addIcon); err != nil && a.tray(modifyIcon) != nil {
			if !w.IsWindowVisible() {
				a.open()
			}
			a.caution(err)
		}
	default:
		return w.DefWindowProc(msg, wp, lp)
	}
	return 0
}

func (a *app) alarmProc(w win.HWND, msg co.WM, wp win.WPARAM, lp win.LPARAM) uintptr {
	switch msg {
	case co.WM_MOUSEACTIVATE:
		return 3 // MA_NOACTIVATE, still deliver the click
	case co.WM_CLOSE:
		return 0
	case co.WM_ERASEBKGND:
		return 1
	case co.WM_PAINT:
		a.paint(w, a.paintAlarm)
	case co.WM_LBUTTONUP:
		x, y := point(w.GetDpiForWindow(), lp)
		a.clickNotice(x, y)
	default:
		return w.DefWindowProc(msg, wp, lp)
	}
	return 0
}
