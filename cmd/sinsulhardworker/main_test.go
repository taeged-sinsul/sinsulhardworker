//go:build windows

package main

import (
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"
	"sinsulhardworker/internal/domain"
	platform "sinsulhardworker/internal/platform/windows"
	"sinsulhardworker/internal/store/sqlite"
)

func TestOneOffTimeFlags(t *testing.T) {
	now := time.Date(2026, 10, 12, 8, 15, 0, 0, time.Local)
	for _, tc := range []struct{ received, due, start, end string }{
		{"930", "14.30", "09:30", "14:30"},
		{"９시", "9:5", "09:00", "09:05"},
		{"", "0900", "08:15", "09:00"},
		{"09:00", "9", "09:00", "09:00"},
	} {
		item, err := newOneOff("Task", tc.received, tc.due, now)
		if err != nil || item.ReceivedAt.Format("15:04") != tc.start || item.DueAt.Format("15:04") != tc.end {
			t.Errorf("%+v: got %+v, %v", tc, item, err)
		}
	}
	for _, tc := range []struct{ received, due string }{
		{"930", "929"}, {"", "8"}, {"999", "14"}, {"9", "2400"}, {"9", ""},
	} {
		if _, err := newOneOff("Task", tc.received, tc.due, now); err == nil {
			t.Errorf("accepted --received %q --due %q", tc.received, tc.due)
		}
	}
}

func TestStorageRejectsRedirects(t *testing.T) {
	parent := t.TempDir()
	p := domain.PathsFor(filepath.Join(parent, "data"))
	if err := os.Mkdir(p.DataDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := checkStorage(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(parent, "outside"), 0700); err != nil {
		t.Fatal(err)
	}
	// Junctions work without the privilege required by os.Symlink.
	cmd := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", `data\reports`, "outside")
	cmd.Dir = parent
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("cannot create junction: %v %s", err, output)
	}
	if err := checkStorage(p); err == nil {
		t.Fatal("accepted redirected reports folder")
	}
}

func TestIsolatedCLIExport(t *testing.T) {
	root := t.TempDir()
	paths := domain.PathsFor(filepath.Join(root, "isolated"))
	template := filepath.Join(root, "input.xlsx")
	f := excelize.NewFile()
	if err := f.SaveAs(template); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	originalFlags, originalArgs := flag.CommandLine, os.Args
	defer func() { flag.CommandLine, os.Args = originalFlags, originalArgs }()
	t.Setenv("TEMP", root)
	t.Setenv("TMP", root)
	invoke := func(args ...string) error {
		flag.CommandLine = flag.NewFlagSet("test", flag.ContinueOnError)
		os.Args = append([]string{"test", "--data-dir", paths.DataDir, "--smoke-test", "--template", template}, args...)
		return run()
	}
	// The CLI must respect the same gate as the journal page.
	if err := invoke(); err == nil || err.Error() != "설정에서 AI 키를 등록해 주세요." {
		t.Fatalf("expected missing key error, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(paths.ReportsDir(), "daily.xlsx")); !os.IsNotExist(err) {
		t.Fatal("export created without a key", err)
	}
	store, err := sqlite.Open(paths.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	saveErr := (platform.Credentials{Store: store}).Save(platform.OpenAIKey, []byte("isolated-test"))
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if saveErr != nil {
		t.Fatal(saveErr)
	}
	if err := invoke(); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("TEMP") != paths.TmpDir() || os.Getenv("TMP") != paths.TmpDir() {
		t.Fatal("unconfined temp directory")
	}
	for _, path := range []string{paths.DBPath(), paths.ExcelizeTmpDir(), filepath.Join(paths.ReportsDir(), "daily.xlsx")} {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
	for _, invalid := range []string{"daily.xlsx", "../escape.xlsx", `..\escape.xlsx`, "sub/book.xlsx", "other.txt", "NUL.xlsx", "CON .xlsx", filepath.Join(root, "outside.xlsx")} {
		if err := invoke("--output", invalid); err == nil {
			t.Fatalf("accepted %q", invalid)
		}
	}
	if err := invoke("--output", "named.xlsx"); err != nil {
		t.Fatal(err)
	}
}
