package windows

import (
	"errors"
	"os"
	"unsafe"

	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Startup manages the app-owned Run value. Login startup always launches
// hidden in the tray.
type Startup struct{}

const (
	startupName = "SinsulHardWorker"
	runKey      = `Software\Microsoft\Windows\CurrentVersion\Run`
	approvedKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run`
)

func (Startup) Approved() (bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, approvedKey, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	defer k.Close()
	data, _, err := k.GetBinaryValue(startupName)
	if errors.Is(err, registry.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return approved(data), nil
}

// Command returns the app-owned Run value, empty when missing, and this
// executable's path.
func (Startup) Command() (value, exe string, err error) {
	exe, err = os.Executable()
	if err != nil {
		return "", "", err
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return "", exe, nil
	}
	if err != nil {
		return "", "", err
	}
	defer k.Close()
	value, _, err = k.GetStringValue(startupName)
	if errors.Is(err, registry.ErrNotExist) {
		return "", exe, nil
	}
	if err != nil {
		return "", "", err
	}
	return value, exe, nil
}

func (s Startup) Enabled() (bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer k.Close()
	value, _, err := k.GetStringValue(startupName)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	if err != nil || value == "" {
		return false, err
	}
	return s.Approved()
}

func (Startup) SetEnabled(enabled bool) error {
	key, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	const name = startupName
	if !enabled {
		err = key.DeleteValue(name)
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return key.SetStringValue(name, StartupCommand(exe))
}

func SingleInstance(name string) (release func(), err error) {
	key, err := windows.UTF16PtrFromString(`Local\` + name)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateMutex(nil, false, key)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		windows.CloseHandle(h)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return func() { windows.CloseHandle(h) }, nil
}

func Scale(dip int32, dpi int) int32 { return (dip*int32(dpi) + 48) / 96 }

func WorkArea(w win.HWND) (win.RECT, error) {
	info, err := w.MonitorFromWindow(co.MONITOR_DEFAULTTONEAREST).GetMonitorInfo()
	return info.RcWork, err
}

// ClampWindow keeps a user-positioned window inside the current work area.
func ClampWindow(w win.HWND) error {
	r, err := w.GetWindowRect()
	if err != nil {
		return err
	}
	area, err := WorkArea(w)
	if err != nil {
		return err
	}
	left, right := clampAxis(r.Left, r.Right, area.Left, area.Right)
	top, bottom := clampAxis(r.Top, r.Bottom, area.Top, area.Bottom)
	if left == r.Left && top == r.Top && right == r.Right && bottom == r.Bottom {
		return nil
	}
	return w.SetWindowPos(0, win.POINT{X: left, Y: top}, win.SIZE{Cx: right - left, Cy: bottom - top}, co.SWP_NOACTIVATE|co.SWP_NOZORDER)
}

func Round(w win.HWND) {
	// Earlier Windows versions may decline the preference.
	_ = w.DwmSetWindowAttribute(win.DwmAttrWindowCornerPreference(co.DWMWCP_ROUND))
}

var notificationState = windows.NewLazySystemDLL("shell32.dll").NewProc("SHQueryUserNotificationState")

func Presenting() bool {
	var state uint32
	hr, _, _ := notificationState.Call(uintptr(unsafe.Pointer(&state)))
	// QUNS_BUSY, QUNS_RUNNING_D3D_FULL_SCREEN, QUNS_PRESENTATION_MODE.
	return hr == 0 && (state == 2 || state == 3 || state == 4)
}

// Trim is opt-in. Normal idle operation and measurements never force eviction.
func Trim() error {
	return windows.SetProcessWorkingSetSizeEx(windows.CurrentProcess(), ^uintptr(0), ^uintptr(0), 0)
}

const (
	WM_POWERBROADCAST      = 0x218
	WM_TIMECHANGE          = 0x1E
	WM_WTSSESSION_CHANGE   = 0x2B1
	WTS_SESSION_LOCK       = 7
	WTS_SESSION_UNLOCK     = 8
	PBT_APMRESUMEAUTOMATIC = 0x12
	PBT_APMRESUMESUSPEND   = 7
)

var wts = windows.NewLazySystemDLL("wtsapi32.dll")
var register = wts.NewProc("WTSRegisterSessionNotification")
var unregister = wts.NewProc("WTSUnRegisterSessionNotification")

func RegisterSessionNotification(w win.HWND) error {
	ok, _, err := register.Call(uintptr(w), 0) // NOTIFY_FOR_THIS_SESSION
	if ok == 0 {
		return err
	}
	return nil
}

func UnregisterSessionNotification(w win.HWND) error {
	ok, _, err := unregister.Call(uintptr(w))
	if ok == 0 {
		return err
	}
	return nil
}

func GetWindowPlacement(w win.HWND) (win.WINDOWPLACEMENT, error) { return w.GetWindowPlacement() }

// SetWindowPlacement restores a normal top-level window in workspace coordinates.
func SetWindowPlacement(w win.HWND, p win.WINDOWPLACEMENT) error {
	r := p.RcNormalPosition
	info, err := win.MonitorFromRect(&r, co.MONITOR_DEFAULTTONEAREST).GetMonitorInfo()
	if err != nil {
		return err
	}
	a := info.RcWork
	// Window placement uses workspace coordinates, excluding top/left taskbars.
	a.Right -= a.Left - info.RcMonitor.Left
	a.Bottom -= a.Top - info.RcMonitor.Top
	a.Left, a.Top = info.RcMonitor.Left, info.RcMonitor.Top
	r.Left, r.Right = clampAxis(r.Left, r.Right, a.Left, a.Right)
	r.Top, r.Bottom = clampAxis(r.Top, r.Bottom, a.Top, a.Bottom)
	p.RcNormalPosition = r
	p.Flags = 0
	if p.ShowCmd != co.SW_SHOWMAXIMIZED {
		p.ShowCmd = co.SW_SHOWNORMAL
	}
	return w.SetWindowPlacement(&p)
}

var drawTextW = windows.NewLazySystemDLL("user32.dll").NewProc("DrawTextW")

// DrawText passes UTF-16 code units, not the UTF-8 byte count used by
// Windigo v0.2.7. Both painting and wrapped-row measurement use Korean text.
func DrawText(dc win.HDC, text string, r *win.RECT, flags co.DT) int {
	buf, err := windows.UTF16FromString(text)
	if err != nil {
		return 0
	}
	height, _, _ := drawTextW.Call(uintptr(dc), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)-1), uintptr(unsafe.Pointer(r)), uintptr(flags))
	return int(height)
}

// SessionLocked covers a launch in an already locked session, before the
// first WM_WTSSESSION_CHANGE. WTSINFOEX level 1 stores SessionFlags at +16.
func SessionLocked() bool {
	var ptr unsafe.Pointer
	var n uint32
	ok, _, _ := wts.NewProc("WTSQuerySessionInformationW").Call(0, 0xffffffff, 25, uintptr(unsafe.Pointer(&ptr)), uintptr(unsafe.Pointer(&n)))
	if ok == 0 {
		return false
	}
	defer wts.NewProc("WTSFreeMemory").Call(uintptr(ptr))
	if ptr == nil || n < 20 {
		return false
	}
	data := unsafe.Slice((*uint32)(ptr), 5)
	return data[0] == 1 && data[4] == 0
}
