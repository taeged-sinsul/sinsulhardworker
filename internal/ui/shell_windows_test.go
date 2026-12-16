package ui

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"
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

func TestDesktopSilentLaunches(t *testing.T) {
	exe := os.Getenv("SHW_TEST_EXE")
	if exe == "" {
		t.Skip("interactive desktop required")
	}
	trapDesktopHTTP(t)
	dir := t.TempDir()
	cls := fmt.Sprintf("SinsulHardWorker-%.8x", sha256.Sum256([]byte(strings.ToLower(dir))))
	cmd := exec.Command(exe, "--data-dir", dir, "--tray")
	check(t, cmd.Start())
	var main, popup win.HWND
	defer func() {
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
}
