package ui

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"

	"sinsulhardworker/internal/domain"
	platform "sinsulhardworker/internal/platform/windows"
	"sinsulhardworker/internal/store/sqlite"
)

func TestPostBurst(t *testing.T) {
	// Simulate a UI thread with one wake already pending.
	a := &app{ctx: t.Context(), wakePosted: true}
	next := 0
	for i := range 256 {
		a.post(func() {
			if i != next {
				t.Fatalf("callback %d, want %d", i, next)
			}
			next++
		})
	}
	a.drain()
	if next != 256 || len(a.queue) != 0 || a.wakePosted {
		t.Fatal("incomplete drain")
	}
}

// Catch outbound requests from the executable, including a future accidental
// use of the default server in an isolated desktop test.
func trapDesktopHTTP(t *testing.T) {
	t.Helper()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("unexpected external HTTP request during desktop test")
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(proxy.Close)
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "")
}

func TestRetry(t *testing.T) {
	failed := errors.New("explorer not ready")
	for _, tc := range []struct{ fail, calls int }{{0, 1}, {2, 3}, {7, 8}, {20, 8}} {
		calls := 0
		err := retry(trayRetries, 0, func() error {
			calls++
			if calls <= tc.fail {
				return failed
			}
			return nil
		})
		if calls != tc.calls || (err != nil) != (tc.fail >= trayRetries) {
			t.Error(tc, calls, err)
		}
	}
	if total := trayRetries * trayRetryWait; total > 3*time.Second {
		t.Fatal("tray retry too long", total)
	}
}

// trayIconExists reports whether w owns the app's notification area icon.
// An empty modification changes nothing and fails for a missing icon.
func trayIconExists(w win.HWND) bool {
	data := iconData{Window: w, ID: 1}
	data.Size = uint32(unsafe.Sizeof(data))
	ok, _, _ := notify.Call(modifyIcon, uintptr(unsafe.Pointer(&data)))
	return ok != 0
}

// TestDesktopSilentLaunches runs login-style launches with closing set to
// exit. The tray icon is always shown, even for an ordinary launch.
func TestDesktopSilentLaunches(t *testing.T) {
	exe := os.Getenv("SHW_TEST_EXE")
	if exe == "" {
		t.Skip("interactive desktop required")
	}
	trapDesktopHTTP(t)
	dir := t.TempDir()
	store, err := sqlite.Open(filepath.Join(dir, "work.db"))
	check(t, err)
	// Legacy tray choices are ignored: the icon is always shown.
	check(t, store.UpdateSettings(func(v *domain.AppSettings) { v.TrayIcon, v.MinimizeToTray, v.CloseToTray = false, false, false }))
	check(t, (platform.Credentials{Store: store}).Save(platform.OpenAIKey, []byte("isolated-test")))
	check(t, store.Close())
	cls := fmt.Sprintf("SinsulHardWorker-%.8x", sha256.Sum256([]byte(strings.ToLower(dir))))
	cmd := exec.Command(exe, "--data-dir", dir, "--tray")
	check(t, cmd.Start())
	var main, popup win.HWND
	exited := false
	defer func() {
		if exited {
			return
		}
		if main != 0 {
			main.PostMessage(co.WM_COMMAND, trayExit, 0)
		}
		timeout := time.AfterFunc(4*time.Second, func() { cmd.Process.Kill() })
		defer timeout.Stop()
		check(t, cmd.Wait())
	}()
	wait := func(label string, ready func() bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for !ready() {
			if time.Now().After(deadline) {
				t.Fatal(label)
			}
			time.Sleep(40 * time.Millisecond)
		}
	}
	wait("hidden instance", func() bool {
		main, _ = win.FindWindow(win.ClassNameStr(cls), "")
		popup, _ = win.FindWindow(win.ClassNameStr(cls+"Alarm"), "")
		return main != 0 && popup != 0
	})
	launch := func(args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		check(t, exec.CommandContext(ctx, exe, append([]string{"--data-dir", dir}, args...)...).Run())
	}
	// A hidden launch adds the tray icon.
	wait("hidden launch has no tray icon", func() bool { return trayIconExists(main) })
	launch("--tray")
	launch("--hidden")
	launch("--one-off", "Silent", "--received", "00:00", "--due", "00:00")
	// Seeing the due item proves the running instance processed the reconcile.
	wait("missing one-off popup", popup.IsWindowVisible)
	if main.IsWindowVisible() {
		t.Fatal("background launch showed main")
	}
	launch()
	wait("ordinary launch did not restore main", main.IsWindowVisible)
	// Restored, the icon stays and closing exits the app.
	if !trayIconExists(main) {
		t.Error("tray icon removed on restore")
	}
	main.PostMessage(co.WM_CLOSE, 0, 0)
	waitExit := func(c *exec.Cmd) {
		t.Helper()
		timeout := time.AfterFunc(5*time.Second, func() { c.Process.Kill() })
		defer timeout.Stop()
		check(t, c.Wait())
	}
	exited = true
	waitExit(cmd)

	// An ordinary launch shows the main window and the tray icon.
	normal := exec.Command(exe, "--data-dir", dir)
	check(t, normal.Start())
	defer normal.Process.Kill() // after a failed check; harmless once exited
	main = 0
	wait("ordinary launch hid main", func() bool {
		main, _ = win.FindWindow(win.ClassNameStr(cls), "")
		return main != 0 && main.IsWindowVisible()
	})
	wait("ordinary launch has no tray icon", func() bool { return trayIconExists(main) })
	// Minimizing always hides the window to the tray icon.
	check(t, main.PostMessage(co.WM_SYSCOMMAND, 0xf020, 0)) // SC_MINIMIZE
	wait("minimize did not hide to the tray", func() bool { return !main.IsWindowVisible() })
	launch()
	wait("restore after minimize", main.IsWindowVisible)
	main.PostMessage(co.WM_CLOSE, 0, 0)
	waitExit(normal)
}
