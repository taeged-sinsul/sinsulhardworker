package ui

import (
	"fmt"
	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"
	"golang.org/x/sys/windows"
	"time"
	"unsafe"
)

// A login launch may run before Explorer's notification area is ready; the
// initial tray icon is retried for at most about two seconds.
const (
	trayRetries   = 8
	trayRetryWait = 250 * time.Millisecond
)

// retry calls f up to n times, waiting between failed attempts, and returns
// the last error.
func retry(n int, wait time.Duration, f func() error) error {
	err := f()
	for i := 1; i < n && err != nil; i++ {
		time.Sleep(wait)
		err = f()
	}
	return err
}

const (
	trayMessage = co.WM_APP + 1
	showMain    = co.WM_APP + 2
	trayOpen    = 1
	trayExit    = 2
	addIcon     = 0
	modifyIcon  = 1
	deleteIcon  = 2
)

var (
	notify     = windows.NewLazySystemDLL("shell32.dll").NewProc("Shell_NotifyIconW")
	appendMenu = windows.NewLazySystemDLL("user32.dll").NewProc("AppendMenuW")
)

// NOTIFYICONDATAW, using legacy callback semantics without balloon messages.
type iconData struct {
	Size             uint32
	Window           win.HWND
	ID, Flags        uint32
	Message          co.WM
	Icon             win.HICON
	Tip              [128]uint16
	State, StateMask uint32
	Info             [256]uint16
	Timeout          uint32
	Title            [64]uint16
	InfoFlags        uint32
	GUID             windows.GUID
	Balloon          win.HICON
}

func (a *app) tray(op uintptr) error {
	data := iconData{Window: a.main, ID: 1, Flags: 1 | 2 | 4, Message: trayMessage, Icon: a.icon}
	data.Size = uint32(unsafe.Sizeof(data))
	if len(a.pending) > 0 {
		data.Icon = a.badge
	}
	tip, _ := windows.UTF16FromString(fmt.Sprintf("SinsulHardWorker · 알림 %d", len(a.pending)))
	copy(data.Tip[:], tip)
	ok, _, _ := notify.Call(op, uintptr(unsafe.Pointer(&data)))
	if ok == 0 {
		if op == deleteIcon {
			return ko("트레이 아이콘을 숨기지 못했습니다.")
		}
		return ko("트레이 아이콘을 표시하지 못했습니다. 잠시 후 다시 시도해 주세요.")
	}
	a.trayAdded = op != deleteIcon
	return nil
}

func (a *app) menu() {
	m, err := win.CreatePopupMenu()
	if err != nil {
		a.fail(err)
		return
	}
	defer m.DestroyMenu()
	for i, label := range []string{"열기", "종료"} {
		text, _ := windows.UTF16PtrFromString(label)
		ok, _, err := appendMenu.Call(uintptr(m), 0, uintptr(i+1), uintptr(unsafe.Pointer(text)))
		if ok == 0 {
			a.fail(err)
			return
		}
	}
	pos, err := win.GetCursorPos()
	if err != nil {
		a.fail(err)
		return
	}
	a.main.SetForegroundWindow()
	cmd, _ := m.TrackPopupMenu(co.TPM_RETURNCMD|co.TPM_RIGHTBUTTON, int(pos.X), int(pos.Y), a.main)
	a.main.PostMessage(co.WM_NULL, 0, 0)
	a.command(cmd)
}

func (a *app) command(id int) {
	switch id {
	case trayOpen:
		a.open()
	case trayExit:
		a.exit()
	}
}
