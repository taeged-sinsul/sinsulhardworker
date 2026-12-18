//go:build windows

package main

import (
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"

	"sinsulhardworker/internal/domain"
	platform "sinsulhardworker/internal/platform/windows"
	"sinsulhardworker/internal/report/xlsx"
	"sinsulhardworker/internal/store/sqlite"
	syncengine "sinsulhardworker/internal/sync"
	"sinsulhardworker/internal/ui"
	"sinsulhardworker/internal/updater"
)

var version = "dev"
var updatePublicKey string // base64 Ed25519 verification key set at release build time

func main() {
	runtime.LockOSThread()
	if err := run(); err != nil {
		win.HWND(0).MessageBox(ui.FriendlyErrorKO("SinsulHardWorker를 시작하지 못했습니다.", err), "SinsulHardWorker", co.MB_ICONERROR)
		os.Exit(1)
	}
}

func run() error {
	tray := flag.Bool("tray", false, "start in tray")
	updated := flag.Bool("updated", false, "finish a signed update")
	root := flag.String("data-dir", "", "isolated application data directory")
	hidden := flag.Bool("hidden", false, "start in tray")
	smoke := flag.Bool("smoke-test", false, "격리된 테스트 환경에서 실행")
	demo := flag.Bool("test-alarm", false, "temporary one-off alarm in eight seconds")
	title := flag.String("one-off", "", "add a one-off task")
	received := flag.String("received", "", "local receipt time today (HH:MM, default now)")
	due := flag.String("due", "", "local due time today (HH:MM)")
	startup := flag.String("startup", "", "explicitly set login startup to on or off")
	template := flag.String("template", "", "daily report template path")
	output := flag.String("output", "", "new daily report path")
	sheet := flag.String("sheet", "Sheet1", "daily report sheet")
	flag.Parse()
	add := *title != "" || *received != "" || *due != ""
	report := *template != "" || *output != ""
	modes := 0
	for _, active := range []bool{add, report, *demo, *startup != ""} {
		if active {
			modes++
		}
	}
	if modes > 1 {
		return errors.New("실행 옵션은 한 번에 하나만 사용할 수 있습니다.")
	}
	isolated := *smoke || *demo || *root != ""
	if *startup != "" && (isolated || (*startup != "on" && *startup != "off")) {
		return errors.New("--startup 옵션은 on 또는 off만 쓸 수 있으며 테스트 환경에서는 사용할 수 없습니다.")
	}
	name := "SinsulHardWorker"
	dir := *root
	var err error
	switch {
	case *demo || (*smoke && *root == ""):
		name += "Test"
		dir, err = os.MkdirTemp("", "shw-test-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
	case isolated:
		dir, err = filepath.Abs(dir)
		if err != nil {
			return err
		}
		name += fmt.Sprintf("-%x", sha256.Sum256([]byte(strings.ToLower(dir))))[:17]
	default:
		base, e := os.UserConfigDir()
		if e != nil {
			return e
		}
		dir = filepath.Join(base, name, "data")
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	release, err := platform.SingleInstance(name)
	// The replaced process still owns the lock until Install returns.
	for n := 0; *updated && !isolated && release == nil && err == nil && n < 100; n++ {
		time.Sleep(100 * time.Millisecond)
		release, err = platform.SingleInstance(name)
	}
	if err != nil {
		return err
	}
	if release == nil && !add && !report && *startup == "" {
		if *tray || *hidden || *demo {
			return nil
		}
		return ui.Restore(name)
	}
	if release != nil {
		defer release()
	}
	if !isolated && release != nil {
		if err = importPhase0(name, dir); err != nil {
			return err
		}
	}
	store, err := sqlite.Open(filepath.Join(dir, "work.db"))
	if err != nil {
		return err
	}
	defer store.Close()
	if report {
		return export(store, *template, *output, *sheet)
	}
	settings, err := store.Settings()
	if err != nil {
		return err
	}
	if settings.OutputRootDir == "" {
		settings.OutputRootDir = filepath.Join(dir, "reports")
	}
	if *startup != "" {
		if err = settings.ApplyStartup(platform.Startup{}, *startup == "on"); err != nil {
			return err
		}
		return store.SaveSettings(settings)
	}
	if !isolated && !add && !settings.StartupInitialized {
		if err = platform.InitializeStartup(&settings, platform.Startup{}); err != nil {
			return err
		}
		if err = store.SaveSettings(settings); err != nil {
			return err
		}
	} else if !isolated && !add {
		// Best effort: a stale entry from an older build only opens the window
		// at login, so a registry failure must not block the launch.
		_ = platform.NormalizeStartup(settings, platform.Startup{})
	}
	if add {
		item, err := domain.NewOneOff(*title, *received, *due, time.Now())
		if err != nil {
			return err
		}
		if _, err = store.AddItem(item); err != nil {
			return err
		}
		if release == nil {
			return ui.RequestReconcile(name)
		}
	}
	if *demo {
		now := time.Now()
		_, err = store.AddItem(domain.WorkItem{Kind: domain.OneOff, Title: "단발성 업무", Received: now, Due: now.Add(8 * time.Second)})
		if err != nil {
			return err
		}
	}
	options := ui.Options{DataDir: dir, Isolated: isolated, UpdateKey: updatePublicKey, Hidden: *tray || *hidden || *demo}
	if isolated {
		options.UpdateKey = ""
	} else {
		options.Remote = syncengine.NewPBRemote(version)
		options.Engine = syncengine.NewEngine(store, options.Remote, platform.Credentials{Store: store}, dir)
		defer options.Engine.Stop()
		exe, e := os.Executable()
		if e != nil {
			return e
		}
		options.AfterInit = func() error {
			var cleanup error
			for range 30 {
				cleanup = updater.CleanupOld(nil, exe)
				if cleanup == nil {
					return nil
				}
				time.Sleep(100 * time.Millisecond)
			}
			return cleanup
		}
	}
	return ui.Run(name, version, store, settings, options)
}

func export(s *sqlite.Store, template, path, sheet string) error {
	entries, err := s.History(time.Now())
	if err != nil {
		return err
	}
	in, err := os.Open(template)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	err = xlsx.Clone(in, out, sheet, xlsx.Daily(entries, 3))
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(path)
	}
	return err
}

// importPhase0 copies a Phase 0 database from LocalAppData on the first
// launch that has no database yet. The old file is left in place.
func importPhase0(name, dir string) error {
	base, err := os.UserCacheDir() // %LocalAppData% on Windows
	if err != nil {
		return nil
	}
	dst := filepath.Join(dir, "work.db")
	for _, src := range []string{filepath.Join(base, name, "data", "work.db"), filepath.Join(base, name, "work.db")} {
		copied, err := sqlite.ImportLegacy(src, dst)
		if err != nil {
			return fmt.Errorf("이전 버전 데이터베이스(%s)를 옮기지 못했습니다. 이 파일의 이름을 바꾸면 새 데이터베이스로 시작합니다: %w", src, err)
		}
		if copied {
			return nil
		}
	}
	return nil
}
