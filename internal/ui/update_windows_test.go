package ui

import (
	"context"
	"runtime"
	"strings"
	"testing"

	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"
	"sinsulhardworker/internal/updater"
)

func TestUpdateControlsAndCancellation(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	store, settings, dir := setupReport(t)
	check(t, win.InitCommonControlsEx(co.ICC_LISTVIEW_CLASSES))
	a := &app{ctx: t.Context(), store: store, settings: settings, byHandle: map[win.HWND]*control{}}
	a.DataDir = dir
	var err error
	a.instance, err = win.GetModuleHandle("")
	check(t, err)
	a.main, err = win.CreateWindowEx(0, win.ClassNameStr("STATIC"), "", co.WS_POPUP, win.POINT{}, win.SIZE{Cx: refW, Cy: refH}, 0, 0, a.instance, 0)
	check(t, err)
	defer a.main.DestroyWindow()
	a.setFont()
	defer a.font.DeleteObject()
	defer a.freeFonts()
	defer a.discard(settingsTab)
	button := func(label string) *control {
		t.Helper()
		for _, c := range a.pages[settingsTab].controls {
			if c.click != nil && c.text() == label {
				return c
			}
		}
		t.Fatalf("missing %s", label)
		return nil
	}
	a.navigateGroup(settingsTab, 6)
	ctx, cancel := context.WithCancel(a.ctx)
	defer cancel()
	a.activeUpdate = &updateRun{ctx: ctx, cancel: cancel, install: true}
	a.updateMessage(updateChecking)
	if !enabled(a.main) || enabled(button(updateCheck).HWND) || enabled(button("저장").HWND) || !enabled(button(updateCancel).HWND) {
		t.Fatal("only conflicting controls should be disabled")
	}
	progress := a.updateProgress(a.activeUpdate)
	progress(updater.Progress{Stage: updater.Downloading, BytesDone: 42, BytesTotal: 100})
	a.drain()
	if !strings.Contains(a.status, "42%") || a.status != a.updateStatus {
		t.Fatal(a.status)
	}
	// Rebuilding the form must preserve the active cancel action.
	a.discard(settingsTab)
	a.navigateGroup(settingsTab, 6)
	progress(updater.Progress{Stage: updater.Verifying})
	button(updateCancel).click()
	a.drain()
	if ctx.Err() != context.Canceled || a.status != updateCanceling || enabled(button(updateCancel).HWND) {
		t.Fatal("queued progress overwrote cancellation", a.status)
	}
	a.finishUpdate(a.activeUpdate, false, updater.Manifest{}, ctx.Err())
	if a.status != updateCanceled || !enabled(a.main) || !enabled(button(updateCheck).HWND) || !enabled(button(updateInstall).HWND) || !enabled(button("저장").HWND) {
		t.Fatal("controls not restored", a.status)
	}
	a.settings.CloseToTray, a.trayAdded = true, true
	ctx, cancel = context.WithCancel(a.ctx)
	defer cancel()
	a.activeUpdate = &updateRun{ctx: ctx, cancel: cancel, install: true, applying: true}
	a.updateMessage(updateProgressKO(updater.Progress{Stage: updater.Applying}))
	if enabled(button(updateCancel).HWND) {
		t.Fatal("cancel must be disabled during swap")
	}
	a.finishUpdate(a.activeUpdate, false, updater.Manifest{}, nil)
	var msg win.MSG
	// Process pending window messages before Windows delivers WM_QUIT.
	for win.PeekMessage(&msg, 0, 0, 0, co.PM_REMOVE) {
		if msg.Msg == co.WM_QUIT {
			return
		}
		win.DispatchMessage(&msg)
	}
	t.Fatal("successful swap did not quit with close-to-tray enabled")
}
