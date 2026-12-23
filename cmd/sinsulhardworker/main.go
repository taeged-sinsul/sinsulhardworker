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
	"sinsulhardworker/internal/inputfmt"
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
	received := flag.String("received", "", "local receipt time today (e.g. 9, 930, 09:30, default now)")
	due := flag.String("due", "", "local due time today (e.g. 14, 1430, 14:30)")
	startup := flag.String("startup", "", "explicitly set login startup to on or off")
	template := flag.String("template", "", "daily report template path")
	output := flag.String("output", "", "new .xlsx filename under data/reports")
	sheet := flag.String("sheet", "Sheet1", "daily report sheet")
	flag.Parse()
	add := *title != "" || *received != "" || *due != ""
	report := *template != ""
	if *output != "" && !report {
		return errors.New("--output requires --template")
	}
	if *output == "" {
		*output = "daily.xlsx"
	}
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
	if dir != "" && !*demo {
		dir, err = filepath.Abs(dir)
		if err != nil {
			return err
		}
		name += fmt.Sprintf("-%x", sha256.Sum256([]byte(strings.ToLower(dir))))[:17]
	} else {
		exe, e := os.Executable()
		if e != nil {
			return e
		}
		dir = filepath.Join(filepath.Dir(exe), "data")
	}
	paths := domain.PathsFor(dir)
	if err = checkStorage(paths); err != nil {
		return err
	}
	if err = os.MkdirAll(paths.TmpDir(), 0700); err != nil {
		return err
	}
	if *demo || (*smoke && *root == "") {
		name += "Test"
		dir, err = os.MkdirTemp(paths.TmpDir(), "shw-test-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		paths = domain.PathsFor(dir)
		if err = os.MkdirAll(paths.TmpDir(), 0700); err != nil {
			return err
		}
	}
	if err = os.Setenv("TEMP", paths.TmpDir()); err != nil {
		return err
	}
	if err = os.Setenv("TMP", paths.TmpDir()); err != nil {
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
	store, err := sqlite.Open(paths.DBPath())
	if err != nil {
		return err
	}
	defer store.Close()
	settings, err := store.Settings()
	if err != nil {
		return err
	}
	if (add || report) && !ui.HasAIKey(store, settings) {
		return errors.New("설정에서 AI 키를 등록해 주세요.")
	}
	if report {
		if !domain.IsPortableFilename(*output) || !strings.EqualFold(filepath.Ext(*output), ".xlsx") {
			return errors.New("--output must be a single .xlsx filename")
		}
		if err = os.MkdirAll(paths.ReportsDir(), 0700); err != nil {
			return err
		}
		return export(store, *template, filepath.Join(paths.ReportsDir(), *output), *sheet)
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
		item, err := newOneOff(*title, *received, *due, time.Now())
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
		// --test-alarm has its own disposable database and no network.
		// It must not unlock the user's actual account or portable data.
		if err = (platform.Credentials{Store: store}).Save(platform.OpenAIKey, []byte("isolated-alarm-fixture")); err != nil {
			return err
		}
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
		options.AfterInit = func() error {
			var cleanup error
			for range 30 {
				cleanup = updater.Cleanup(paths.UpdatesTmpDir())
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

func newOneOff(title, received, due string, now time.Time) (domain.WorkItem, error) {
	var ok bool
	if received != "" {
		if received, ok = inputfmt.NormalizeTime(received); !ok {
			return domain.WorkItem{}, errors.New("invalid --received time")
		}
	}
	if due, ok = inputfmt.NormalizeTime(due); !ok {
		return domain.WorkItem{}, errors.New("invalid or missing --due time")
	}
	return domain.NewOneOff(title, received, due, now)
}

// Check parents before children, before SQLite or a dependency writes through
// a pre-existing link. Lstat reports Windows junctions as non-directories.
func checkStorage(p domain.PortablePaths) error {
	for _, path := range []string{p.DataDir, p.TmpDir(), p.ExcelizeTmpDir(), p.UpdatesTmpDir(),
		p.LogsDir(), p.ReportsDir(), p.TemplatesDir(), p.BackupsDir(), p.ManagedDir(), p.AttachmentsDir()} {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("데이터 폴더에 연결 경로나 파일을 사용할 수 없습니다. %s", path)
		}
	}
	for _, suffix := range []string{"", "-journal", "-wal", "-shm"} {
		path := p.DBPath() + suffix
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("데이터베이스 경로에 일반 파일만 사용할 수 있습니다. %s", path)
		}
	}
	return nil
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
