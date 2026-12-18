//go:build windows

package main

import (
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/xuri/excelize/v2"
	"sinsulhardworker/internal/domain"
)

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
