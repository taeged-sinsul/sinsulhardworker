package ui

import (
	"context"
	"sync"
	"syscall"
	"time"

	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"
	"golang.org/x/sys/windows"

	"sinsulhardworker/internal/alarm"
	"sinsulhardworker/internal/domain"
	platform "sinsulhardworker/internal/platform/windows"
	"sinsulhardworker/internal/report/dual"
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
	layoutDPI                     int // common scale for the main canvas, controls and hit testing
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

	className       string // window class prefix; empty in headless tests
	statusTone      tone   // tone of status, the last message
	brushes         map[int]win.HBRUSH
	tooltip         win.HWND
	tooltipFailed   bool
	settingsSavedAt time.Time // last successful settings save

	// Toast state, see toast_windows.go.
	toast       win.HWND
	toastFailed bool
	toastTone   tone
	toastText   string
	toastAt     time.Time
	toastPhase  int
	toastAlpha  int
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
	// Both have a null owner so hiding the main window cannot hide the alarm.
	return a.createOwned(name, proc, style, ex, classStyle, 0)
}

// createOwned registers a window class and creates its window, owned by
// owner when it is not 0.
func (a *app) createOwned(name string, proc windowProc, style co.WS, ex co.WS_EX, classStyle co.CS, owner win.HWND) (win.HWND, error) {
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
	return win.CreateWindowEx(ex, win.ClassNameAtom(atom), "SinsulHardWorker", style, win.POINT{}, win.SIZE{Cx: 1, Cy: 1}, owner, 0, a.instance, 0)
}

// brush returns a cached solid brush for static backgrounds.
func (a *app) brush(rgb int) win.HBRUSH {
	if b, ok := a.brushes[rgb]; ok {
		return b
	}
	b, err := win.CreateBrushIndirect(&win.LOGBRUSH{Style: co.BRS_SOLID, Color: color(rgb)})
	if err != nil {
		return a.whiteBrush
	}
	if a.brushes == nil {
		a.brushes = map[int]win.HBRUSH{}
	}
	a.brushes[rgb] = b
	return b
}

func (a *app) freeBrushes() {
	for _, b := range a.brushes {
		b.DeleteObject()
	}
	a.brushes = nil
}

func Run(name, version string, s *sqlite.Store, settings domain.AppSettings, options Options) error {
	if options.DataDir != "" {
		// Output folders and name patterns are fixed inside the data folder.
		domain.PathsFor(options.DataDir).ApplySettings(&settings)
	}
	a := &app{Options: options, store: s, settings: settings, version: version, day: time.Now(), byHandle: map[win.HWND]*control{}, navHot: -1, saved: memoSaved, className: name}
	a.ctx, a.cancel = context.WithCancel(context.Background())
	hoverApp = a
	defer func() { a.cancel(); a.workers.Wait() }()
	if err := win.InitCommonControlsEx(co.ICC_LISTVIEW_CLASSES | co.ICC_STANDARD_CLASSES | co.ICC_BAR_CLASSES); err != nil {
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
	// Destroy the owner (and its child controls, tooltip, toast and timers)
	// before releasing any GDI objects still in use by those windows.
	defer func() {
		if a.main.IsWindow() {
			a.main.DestroyWindow()
		}
		hoverApp = nil
		a.freeFonts()
		if a.font != 0 {
			a.font.DeleteObject()
		}
		if a.whiteBrush != 0 {
			a.whiteBrush.DeleteObject()
		}
		if a.greyBrush != 0 {
			a.greyBrush.DeleteObject()
		}
	}()
	platform.Round(a.main)
	if err = a.place(false); err != nil {
		return err
	}

	a.setFont()
	a.whiteBrush, err = win.CreateBrushIndirect(&win.LOGBRUSH{Style: co.BRS_SOLID, Color: color(white)})
	if err != nil {
		return err
	}
	a.greyBrush, err = win.CreateBrushIndirect(&win.LOGBRUSH{Style: co.BRS_SOLID, Color: color(readonlyFill)})
	if err != nil {
		return err
	}
	// A hidden launch always gets a tray icon, even with the icon turned off,
	// so the window can be restored. At login Explorer may still be starting:
	// retry briefly, then show the window instead of staying unreachable.
	var trayErr error
	if options.Hidden {
		trayErr = retry(trayRetries, trayRetryWait, func() error { return a.tray(addIcon) })
	} else if settings.TrayIcon {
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
	// Record exports whose files were saved before a crash or a failed
	// history write.
	a.reconcileExports()
	a.reconcile()
	if !options.Hidden || !a.trayAdded {
		a.open()
		a.warn(trayErr)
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
	dpi := a.fitDPI()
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
	a.font, a.layoutDPI = font, dpi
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

// Feedback (message, success, progress, fault, warn, caution) lives in
// toast_windows.go.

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
			a.untip(c)
			// A ListView without LVS_SHAREIMAGELISTS destroys its current list.
			c.DestroyWindow()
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
	a.dropToast()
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
		if c.kind != ctlEdit || c.bare || !p.shown(c.item) || !enabled(c.HWND) {
			continue
		}
		if r := p.locate(c.item); x >= r.x && x < r.x+r.w && y >= r.y && y < r.y+r.h {
			return c
		}
	}
	return nil
}

// invalidateFrame repaints the input frame, focus ring and inline error
// caption around an edit.
func (a *app) invalidateFrame(c *control) {
	p := a.pages[a.tab]
	if p == nil {
		return
	}
	r := p.locate(c.item)
	px := a.px
	rc := win.RECT{Left: px(r.x) - 3, Top: px(r.y) - 3, Right: px(r.x+r.w) + 3, Bottom: px(r.y+r.h+16) + 3}
	a.main.InvalidateRect(&rc, false)
}
