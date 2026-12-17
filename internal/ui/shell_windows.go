package ui

import (
	"context"
	"path/filepath"
	"sinsulhardworker/internal/alarm"
	"sinsulhardworker/internal/report/dual"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"
	"golang.org/x/sys/windows"
	"sinsulhardworker/internal/domain"
	platform "sinsulhardworker/internal/platform/windows"
	"sinsulhardworker/internal/store/sqlite"
	syncengine "sinsulhardworker/internal/sync"
)

type Options struct {
	Engine             *syncengine.Engine
	Remote             *syncengine.PBRemote
	DataDir, UpdateKey string
	Isolated, Hidden   bool
	AfterInit          func() error
}

const (
	wake              = co.WM_APP + 3
	reconcileMain     = co.WM_APP + 4
	saveTimer         = 1
	presentationTimer = 2
	flowTab           = 3
	linksTab          = 4
	historyTab        = 5
	settingsTab       = 6
	reviewTab         = 7
	csDropShadow      = 0x00020000
)

// Default restored window size in DIP, clamped to the monitor work area.
const windowW, windowH = 1180, 740

type app struct {
	syncStatus          domain.SyncStatus
	syncBusy, restoring bool
	Options
	main, popup                   win.HWND
	icon, badge                   win.HICON
	instance                      win.HINSTANCE
	taskbar                       co.WM
	font                          win.HFONT
	fonts                         map[fontKey]win.HFONT
	lineH                         int32
	whiteBrush, greyBrush         win.HBRUSH
	settings                      domain.AppSettings
	store                         *sqlite.Store
	scheduler                     *alarm.Scheduler
	version, status, today, saved string
	day                           time.Time
	tab, nextID, navHot           int
	pages                         [reviewTab + 1]*page
	byHandle                      map[win.HWND]*control
	pending                       []domain.WorkItem
	opened                        int64
	popupIndex                    int
	overdue, trayAdded, locked    bool
	tracking                      bool
	note                          *control
	dirty, loading, busy          bool
	activeUpdate                  *updateRun
	updateStatus                  string
	draft                         *dual.DualDraft
	review                        *reviewForm
	testTitle                     string
	err                           error
	ctx                           context.Context
	cancel                        context.CancelFunc
	workers                       sync.WaitGroup
	queueMu                       sync.Mutex
	queue                         []func()
	wakePosted                    bool
	flowRefreshAt                 time.Time // last SSE-driven Flow reload
	flowRefreshQueued             bool      // a trailing SSE reload is scheduled
	// dialog answers confirm and ask instead of a message box. Tests set it.
	dialog func(text string, buttons co.MB) co.ID
}

// The scheduler plans and dispatches on the window thread. A cancelled timer
// already in the queue is ignored by the scheduler's generation check.
type windowClock struct{ a *app }

func (windowClock) Now() time.Time { return time.Now() }

func (c windowClock) AfterFunc(d time.Duration, fn func()) alarm.Timer {
	return time.AfterFunc(d, func() { c.a.post(func() { fn(); c.a.refresh() }) })
}

func (a *app) post(fn func()) {
	a.queueMu.Lock()
	defer a.queueMu.Unlock()
	if a.ctx.Err() != nil {
		return
	}
	a.queue = append(a.queue, fn)
	if !a.wakePosted {
		a.wakePosted = a.main.PostMessage(wake, 0, 0) == nil
	}
}

func (a *app) drain() {
	a.queueMu.Lock()
	batch := a.queue
	a.queue = nil
	a.wakePosted = false
	a.queueMu.Unlock()
	// Callbacks may post more work on the UI thread.
	for _, fn := range batch {
		fn()
	}
}

func (a *app) background(work func() func()) {
	a.workers.Go(func() {
		done := work()
		if done != nil {
			a.post(done)
		}
	})
}

func Restore(name string) error {
	return postInstance(name, showMain)
}

func RequestReconcile(name string) error {
	return postInstance(name, reconcileMain)
}

func postInstance(name string, msg co.WM) error {
	if w, found := win.FindWindow(win.ClassNameStr(name), ""); found {
		return w.PostMessage(msg, 0, 0)
	}
	return nil
}

type windowProc func(win.HWND, co.WM, win.WPARAM, win.LPARAM) uintptr

func (a *app) create(name string, proc windowProc, style co.WS, ex co.WS_EX, classStyle co.CS) (win.HWND, error) {
	class, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, err
	}
	cursor, err := win.HINSTANCE(0).LoadCursor(win.CursorResIdc(co.IDC_ARROW))
	if err != nil {
		return 0, err
	}
	atom, err := win.RegisterClassEx(&win.WNDCLASSEX{
		Style: classStyle, HInstance: a.instance, LpszClassName: class, LpfnWndProc: syscall.NewCallback(proc),
		HCursor: cursor, HIcon: a.icon,
	})
	if err != nil {
		return 0, err
	}
	// Both have a null owner so hiding the main window cannot hide the alarm.
	return win.CreateWindowEx(ex, win.ClassNameAtom(atom), "SinsulHardWorker", style, win.POINT{}, win.SIZE{Cx: 1, Cy: 1}, 0, 0, a.instance, 0)
}

func Run(name, version string, s *sqlite.Store, settings domain.AppSettings, options Options) error {
	a := &app{Options: options, store: s, settings: settings, version: version, day: time.Now(), byHandle: map[win.HWND]*control{}, navHot: -1, saved: "저장됨"}
	a.ctx, a.cancel = context.WithCancel(context.Background())
	hoverApp = a
	defer func() { a.cancel(); a.workers.Wait() }()
	if err := win.InitCommonControlsEx(co.ICC_LISTVIEW_CLASSES | co.ICC_STANDARD_CLASSES); err != nil {
		return err
	}
	var err error
	a.instance, err = win.GetModuleHandle("")
	if err != nil {
		return err
	}
	a.icon, err = a.instance.LoadIcon(win.IconResId(101))
	if err != nil {
		return step("프로그램 아이콘을 불러오지 못했습니다.", err)
	}
	a.badge, err = a.instance.LoadIcon(win.IconResId(102))
	if err != nil {
		return step("프로그램 아이콘을 불러오지 못했습니다.", err)
	}
	a.taskbar, err = win.RegisterWindowMessage("TaskbarCreated")
	if err != nil {
		return err
	}
	a.main, err = a.create(name, a.mainProc, co.WS_OVERLAPPEDWINDOW&^co.WS_THICKFRAME|co.WS_CLIPCHILDREN, 0, 0)
	if err != nil {
		return err
	}
	platform.Round(a.main)
	if err = a.place(false); err != nil {
		return err
	}

	a.setFont()
	defer func() { a.font.DeleteObject(); a.freeFonts() }()
	a.whiteBrush, err = win.CreateBrushIndirect(&win.LOGBRUSH{Style: co.BRS_SOLID, Color: color(white)})
	if err != nil {
		return err
	}
	defer a.whiteBrush.DeleteObject()
	a.greyBrush, err = win.CreateBrushIndirect(&win.LOGBRUSH{Style: co.BRS_SOLID, Color: color(readonlyFill)})
	if err != nil {
		return err
	}
	defer a.greyBrush.DeleteObject()
	if settings.TrayIcon || options.Hidden {
		if err = a.tray(addIcon); err != nil {
			return err
		}
	}
	defer func() {
		if a.trayAdded {
			a.tray(deleteIcon)
		}
	}()
	a.popup, err = a.create(name+"Alarm", a.alarmProc, co.WS_POPUP, co.WS_EX_TOPMOST|co.WS_EX_TOOLWINDOW|co.WS_EX_NOACTIVATE, csDropShadow)
	if err != nil {
		return err
	}
	defer a.popup.DestroyWindow()
	// Earlier Windows versions may decline these preferences.
	_ = a.popup.DwmSetWindowAttribute(win.DwmAttrWindowCornerPreference(co.DWMWCP_ROUNDSMALL))
	_ = a.popup.DwmSetWindowAttribute(win.DwmAttrBorderColor(color(0xd1d5db)))

	if err = platform.RegisterSessionNotification(a.main); err != nil {
		return err
	}
	defer platform.UnregisterSessionNotification(a.main)
	a.scheduler = alarm.New(s, windowClock{a}, time.Duration(settings.AlarmEscalateMinutes)*time.Minute, alarm.Callbacks{
		Due: func(e alarm.DueEvent) {
			if a.opened == e.Item.ID {
				a.opened = 0
			}
		},
		Escalation: func(e alarm.EscalationEvent) { a.overdue = true },
		Error:      func(err error) { a.fault(step("알림 일정을 갱신하지 못했습니다.", err)) },
	})
	defer a.scheduler.Stop()
	a.initSync()
	a.reconcile()
	if !options.Hidden {
		a.open()
	}
	if options.AfterInit != nil {
		a.background(func() func() {
			if err := options.AfterInit(); err != nil {
				return func() { a.fault(step("이전 버전 파일을 정리하지 못했습니다.", err)) }
			}
			return nil
		})
	}
	if settings.AutoCheckUpdates && !a.Isolated {
		a.update(domain.NormalizeUpdateRepository(settings.UpdateRepository), false, true)
	}
	var msg win.MSG
	for {
		n, err := win.GetMessage(&msg, 0, 0, 0)
		if err != nil {
			return err
		}
		if n == 0 {
			return a.err
		}
		a.dispatch(&msg)
	}
}

func (a *app) setFont() {
	dpi := a.main.GetDpiForWindow()
	f := win.LOGFONT{Height: fontHeight(fontBody.tenths, dpi), CharSet: co.CHARSET_DEFAULT, Quality: co.QUALITY_CLEARTYPE}
	f.SetFaceName("Malgun Gothic")
	font, err := win.CreateFontIndirect(&f)
	if err != nil {
		a.fail(err)
		return
	}
	a.lineH = fontHeight(fontBody.tenths, dpi) * -5 / 4
	if dc, err := a.main.GetDC(); err == nil {
		if old, err := dc.SelectObjectFont(font); err == nil {
			if tm, err := dc.GetTextMetrics(); err == nil {
				a.lineH = int32(tm.Height)
			}
			dc.SelectObjectFont(old)
		}
		a.main.ReleaseDC(dc)
	}
	old := a.font
	a.font = font
	for h := range a.byHandle {
		send(h, co.WM_SETFONT, uintptr(font), 1)
	}
	if old != 0 {
		old.DeleteObject()
	}
	a.freeFonts()
}

func (a *app) place(alarm bool) error {
	area, err := platform.WorkArea(a.main)
	if err != nil {
		return err
	}
	dpi := a.main.GetDpiForWindow()
	px := func(n int32) int32 { return platform.Scale(n, dpi) }
	w, h := area.Right-area.Left, area.Bottom-area.Top
	size := win.SIZE{Cx: min(w, px(windowW)), Cy: min(h, px(windowH))}
	pos := win.POINT{X: area.Left + (w-size.Cx)/2, Y: area.Top + (h-size.Cy)/2}
	target := a.main
	if alarm {
		target = a.popup
		size = win.SIZE{Cx: min(w, px(popupW)), Cy: min(h, px(popupH))}
		pos = win.POINT{X: max(area.Left, area.Right-size.Cx-px(16)), Y: max(area.Top, area.Bottom-size.Cy-px(16))}
	}
	return target.SetWindowPos(0, pos, size, co.SWP_NOACTIVATE|co.SWP_NOZORDER)
}

func (a *app) fail(err error) {
	if err != nil && a.err == nil {
		a.err = err
		win.PostQuitMessage(1)
	}
}

// message shows Korean text in the status bar.
func (a *app) message(v string) { a.status = v; a.main.InvalidateRect(nil, false) }

// fault reports an error in the status bar in Korean.
func (a *app) fault(err error) {
	if err != nil {
		a.message(friendlyErrorKO("", err))
	}
}

// warn reports an error in the status bar and, when visible, a message box.
func (a *app) warn(err error) {
	if err != nil {
		text := friendlyErrorKO("", err)
		a.message(text)
		if a.main.IsWindowVisible() && !a.main.IsIconic() {
			a.main.MessageBox(text, "SinsulHardWorker", co.MB_ICONWARNING)
		}
	}
}

func (a *app) confirm(v string) bool {
	if a.dialog != nil {
		return a.dialog(v, co.MB_YESNO) == co.ID_YES
	}
	if !a.main.IsWindowVisible() || a.main.IsIconic() {
		return false
	}
	id, _ := a.main.MessageBox(v, "SinsulHardWorker", co.MB_YESNO|co.MB_ICONQUESTION|co.MB_DEFBUTTON2)
	return id == co.ID_YES
}

// ask shows a Yes/No/Cancel question. It returns co.ID_CANCEL when the
// question cannot be shown.
func (a *app) ask(v string) co.ID {
	if a.dialog != nil {
		return a.dialog(v, co.MB_YESNOCANCEL)
	}
	if !a.main.IsWindowVisible() || a.main.IsIconic() {
		return co.ID_CANCEL
	}
	id, _ := a.main.MessageBox(v, "SinsulHardWorker", co.MB_YESNOCANCEL|co.MB_ICONQUESTION)
	return id
}

func (a *app) setSaved(v string) {
	a.saved = v
	if a.tab == 0 {
		a.main.InvalidateRect(nil, false)
	}
}

func (a *app) open() {
	if a.pages[a.tab] == nil {
		a.navigate(a.tab)
	}
	if a.main.IsIconic() {
		a.main.ShowWindow(co.SW_RESTORE)
	} else {
		a.main.ShowWindow(co.SW_SHOW)
	}
	a.main.SetForegroundWindow()
	if !a.settings.TrayIcon && a.trayAdded {
		a.warn(a.tray(deleteIcon))
	}
	a.reconcile()
}

func (a *app) navigate(tab int) { a.navigateGroup(tab, 0) }

func (a *app) navigateGroup(tab, group int) {
	if !a.flush() {
		return
	}
	if tab != a.tab && !a.leaveSettings() {
		return
	}
	if p := a.pages[a.tab]; p != nil {
		for _, c := range p.controls {
			c.ShowWindow(co.SW_HIDE)
		}
	}
	a.tab = tab
	p := a.pages[tab]
	if p == nil {
		p = &page{app: a, active: group}
		a.pages[tab] = p
		[]func(){p.journal, p.routines, p.oneOffs, p.flowPage, p.integrations, p.history, p.preferences, p.reviewPage}[tab]()
	}
	p.layout()
	if p.refresh != nil {
		p.refresh()
	}
	p.show(p.active)
}

func (a *app) discard(tab int) {
	if p := a.pages[tab]; p != nil {
		for _, c := range p.controls {
			delete(a.byHandle, c.HWND)
			c.DestroyWindow()
			if c.imageList != 0 {
				imageListFree.Call(c.imageList)
			}
		}
		a.pages[tab] = nil
	}
}

func (a *app) exit() {
	if !a.flush() {
		return
	}
	if run := a.activeUpdate; run != nil && !run.applying {
		run.cancel()
	}
	win.PostQuitMessage(0)
}

func (a *app) hide() {
	a.flush()
	a.opened = 0
	a.main.ShowWindow(co.SW_HIDE)
	a.refresh()
}

// navAt returns the sidebar entry under a DIP point, or -1.
func navAt(x, y int) int {
	if x < 0 || x >= sidebarW || y < navTop || y >= navTop+len(tabs)*navH {
		return -1
	}
	return (y - navTop) / navH
}

// frameAt returns a framed edit whose frame contains a DIP point.
func (a *app) frameAt(x, y int) *control {
	p := a.pages[a.tab]
	if p == nil {
		return nil
	}
	for _, c := range p.controls {
		if c.kind != ctlEdit || c.bare || !p.visible(c.group) || !enabled(c.HWND) {
			continue
		}
		if r := p.locate(c.item); x >= r.x && x < r.x+r.w && y >= r.y && y < r.y+r.h {
			return c
		}
	}
	return nil
}

// invalidateFrame repaints the input frame around an edit.
func (a *app) invalidateFrame(c *control) {
	p := a.pages[a.tab]
	if p == nil {
		return
	}
	r := p.locate(c.item)
	px := a.px
	rc := win.RECT{Left: px(r.x) - 1, Top: px(r.y) - 1, Right: px(r.x+r.w) + 1, Bottom: px(r.y+r.h) + 1}
	a.main.InvalidateRect(&rc, false)
}

func (a *app) mainProc(w win.HWND, msg co.WM, wp win.WPARAM, lp win.LPARAM) uintptr {
	switch msg {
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
			if a.settings.MinimizeToTray && a.trayAdded {
				a.hide()
			}
		} else if p := a.pages[a.tab]; p != nil {
			p.layout()
		}
		w.InvalidateRect(nil, false)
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
		}
	case platform.WM_POWERBROADCAST:
		if wp == platform.PBT_APMRESUMEAUTOMATIC || wp == platform.PBT_APMRESUMESUSPEND {
			a.reconcile()
		}
		return 1
	case platform.WM_WTSSESSION_CHANGE:
		if wp == platform.WTS_SESSION_UNLOCK || wp == platform.WTS_SESSION_LOCK {
			a.locked = wp == platform.WTS_SESSION_LOCK
			a.reconcile()
		}
	case platform.WM_TIMECHANGE:
		a.reconcile()
	case co.WM_PAINT:
		a.paint(w, false)
	case co.WM_CTLCOLOREDIT, co.WM_CTLCOLORSTATIC, co.WM_CTLCOLORBTN:
		dc := win.HDC(wp)
		brush := a.whiteBrush
		c := a.byHandle[win.HWND(lp)]
		dc.SetTextColor(color(body))
		if c != nil && c.kind == ctlStatic {
			dc.SetTextColor(color(blue))
		}
		if c != nil && c.kind == ctlEdit && msg == co.WM_CTLCOLORSTATIC {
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
			return c.customDraw(*(**listDraw)(unsafe.Pointer(&lp)))
		case int32(hdr.Code) == lvnGetEmptyMarkup && c.empty != "":
			m := *(**emptyMarkup)(unsafe.Pointer(&lp))
			text, _ := windows.UTF16FromString(c.empty)
			m.flags = 1 // EMF_CENTERED
			copy(m.markup[:len(m.markup)-1], text)
			return 1
		}
	case co.WM_MOUSEMOVE:
		x, y := point(w, lp)
		if hot := navAt(x, y); hot != a.navHot {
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
		x, y := point(w, lp)
		if c := a.frameAt(x, y); c != nil {
			c.SetFocus()
		}
	case co.WM_LBUTTONUP:
		x, y := point(w, lp)
		if i := navAt(x, y); i >= 0 {
			a.navigate(i)
		}
	case co.WM_TIMER:
		w.KillTimer(int(wp))
		switch wp {
		case saveTimer:
			a.flush()
		case presentationTimer:
			a.refresh()
		}
	case wake:
		a.drain()
	case reconcileMain:
		a.reconcile()
		a.triggerSync()
	case showMain:
		a.open()
	case co.WM_COMMAND:
		if lp == 0 {
			a.command(int(wp) & 0xffff)
		} else if c := a.byHandle[win.HWND(lp)]; c != nil {
			code := wp >> 16
			switch {
			case c.kind == ctlEdit && (code == 0x100 || code == 0x200): // EN_SETFOCUS, EN_KILLFOCUS
				a.invalidateFrame(c)
			case code == 0 || (code == 5 && c.kind <= ctlTab): // BN_CLICKED, BN_DOUBLECLICKED
				if c.click != nil {
					c.click()
				}
			case code == 1 || code == 0x300: // CBN_SELCHANGE, EN_CHANGE
				if c.multiline {
					c.syncScroll(a.lineH)
				}
				if c.change != nil {
					c.change()
				}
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
		if a.trayAdded {
			a.trayAdded = false
			if err := a.tray(addIcon); err != nil {
				a.open()
				a.warn(err)
			}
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
		a.paint(w, true)
	case co.WM_LBUTTONUP:
		x, y := point(w, lp)
		if y >= popupNavY && y < popupNavY+popupNavH && len(a.pending) > 1 && a.testTitle == "" {
			step := 0
			switch {
			case x >= popupPrevX && x < popupPrevX+22:
				step = -1
			case x >= popupNextX && x < popupNextX+22:
				step = 1
			}
			if step != 0 {
				a.popupIndex = (a.popupIndex + len(a.pending) + step) % len(a.pending)
				w.InvalidateRect(nil, false)
			}
		}
		if i := a.popupHit(x, y); i >= 0 && (len(a.pending) > 0 || a.testTitle != "") {
			a.action(i)
		}
	default:
		return w.DefWindowProc(msg, wp, lp)
	}
	return 0
}

func (a *app) action(index int) {
	if a.restoring {
		return
	}
	if a.testTitle != "" {
		a.testTitle = ""
		a.refresh()
		return
	}
	item := a.pending[a.popupIndex]
	switch index {
	case 0:
		a.complete(item)
	case 1, 2:
		a.mutated(a.store.Snooze(item.ID, time.Now().Add([]time.Duration{0, 10, 30}[index]*time.Minute)))
	case 4:
		a.dismiss(item)
	case 3:
		a.opened = item.ID
		a.popup.ShowWindow(co.SW_HIDE)
		day := time.Now()
		if item.ReceivedAt.After(day) {
			day = item.ReceivedAt
		}
		a.switchDay(day)
		a.navigate(0)
		a.open()
	}
}

func (a *app) complete(i domain.WorkItem) {
	err := a.store.Complete(i.ID, time.Now(), i.Note)
	a.mutated(err)
	if err == nil && i.Kind == domain.KindSignal {
		a.finishSignal(i, "done")
	}
}

func (a *app) dismiss(i domain.WorkItem) {
	if i.Kind != domain.KindSignal {
		return
	}
	err := a.store.Skip(i.ID)
	a.mutated(err)
	if err == nil {
		a.finishSignal(i, "dismissed")
	}
}

func (a *app) finishSignal(i domain.WorkItem, status string) {
	a.background(func() func() {
		ctx, cancel := context.WithTimeout(a.ctx, 30*time.Second)
		defer cancel()
		log := domain.ActivityLog{Category: "signal", Action: status, Title: i.Title, Status: "ok"}
		var err error
		if a.Engine != nil {
			err = a.Engine.AckSignal(ctx, i.SignalID, status)
			if err != nil {
				log.Status = "warn"
			}
			if logErr := a.Engine.RecordActivity(ctx, log); err == nil {
				err = logErr
			}
		} else {
			err = a.store.SetSignalStatus(i.SignalID, status)
			if err == nil {
				err = a.store.AppendActivityLog(log)
			}
		}
		return func() {
			if err != nil {
				a.message(friendlyErrorKO("시그널 처리 결과를 기록하지 못했습니다.", err))
			}
			if a.tab == linksTab {
				a.pages[linksTab].refresh()
			}
		}
	})
}

func (a *app) mutated(err error) {
	if err != nil {
		a.fault(step("업무를 저장하지 못했습니다.", err))
		return
	}
	a.opened = 0
	a.reconcile()
	a.triggerSync()
}

func (a *app) reconcile() {
	if a.scheduler == nil {
		return
	}
	if err := a.scheduler.Reconcile(time.Now()); err != nil {
		a.fault(step("알림 일정을 갱신하지 못했습니다.", err))
	}
	a.refresh()
}

func (a *app) refresh() {
	now := time.Now()
	if date := now.Format(time.DateOnly); date != a.today {
		if a.day.Format(time.DateOnly) == a.today {
			a.switchDay(now)
		}
		a.today = date
		a.background(func() func() {
			err := a.store.BackupDaily(filepath.Join(a.DataDir, "backups"), 7)
			return func() {
				if err != nil {
					a.fault(step("로컬 백업을 만들지 못했습니다.", err))
				}
			}
		})
	}
	items, err := a.store.Pending(now)
	if err != nil {
		a.fault(step("알림 목록을 불러오지 못했습니다.", err))
		return
	}
	// Keep an opened item selected in Today without masking other alarms.
	if a.opened != 0 {
		for j, i := range items {
			if i.ID == a.opened {
				items = append(items[:j], items[j+1:]...)
				break
			}
		}
	}
	a.popupIndex = 0
	a.pending = items
	a.overdue = false
	for _, i := range items {
		if a.settings.AlarmEscalateMinutes > 0 && !now.Before(i.DueAt.Add(time.Duration(a.settings.AlarmEscalateMinutes)*time.Minute)) {
			a.overdue = true
		}
	}
	if a.trayAdded {
		if err = a.tray(modifyIcon); err != nil {
			a.fault(err)
		}
	}
	if p := a.pages[a.tab]; p != nil && p.refresh != nil && (a.tab == 0 || a.tab == 2 || a.tab == historyTab || a.tab == linksTab) {
		p.refresh()
	}
	a.main.InvalidateRect(nil, false)
	a.main.KillTimer(presentationTimer)

	if (a.testTitle == "" && len(items) == 0) || a.locked {
		a.popup.ShowWindow(co.SW_HIDE)
		return
	}
	if platform.Presenting() {
		a.popup.ShowWindow(co.SW_HIDE)
		a.main.SetTimer(presentationTimer, 30000)
		return
	}
	a.popup.InvalidateRect(nil, false)
	if !a.popup.IsWindowVisible() {
		a.fail(a.place(true))
		a.popup.ShowWindow(co.SW_SHOWNOACTIVATE)
	}
}
