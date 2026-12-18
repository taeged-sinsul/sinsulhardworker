package xlsx

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCopyExclusiveWithoutHardLinks(t *testing.T) {
	dir := t.TempDir()
	stage, dst := filepath.Join(dir, "stage"), filepath.Join(dir, "book.xlsx")
	if err := os.WriteFile(stage, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	copyInfo, err := copyExclusive(stage, dst)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(dst); err != nil || !os.SameFile(info, copyInfo) {
		t.Fatal("missing rollback identity", err)
	}
	if err := os.WriteFile(stage, []byte("second"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := copyExclusive(stage, dst); !errors.Is(err, os.ErrExist) {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(dst); err != nil || string(data) != "first" {
		t.Fatal("overwrote existing report", err)
	}
}
