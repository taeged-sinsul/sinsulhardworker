package sqlite

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"sinsulhardworker/internal/domain"
)

func TestImportLegacy(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "old", "work.db")
	check(t, os.MkdirAll(filepath.Dir(old), 0700))
	s, err := Open(old)
	check(t, err)
	at := time.Date(2026, 1, 2, 9, 0, 0, 0, time.Local)
	_, err = s.AddItem(domain.WorkItem{Title: "이전 업무", Kind: domain.OneOff, Received: at, Due: at.Add(time.Hour)})
	check(t, err)
	check(t, s.Close())
	before, err := os.ReadFile(old)
	check(t, err)

	dst := filepath.Join(dir, "new", "data", "work.db")
	if ok, err := ImportLegacy(filepath.Join(dir, "missing.db"), dst); ok || err != nil {
		t.Fatal(ok, err)
	}
	ok, err := ImportLegacy(old, dst)
	check(t, err)
	if !ok {
		t.Fatal("expected a copy")
	}
	after, err := os.ReadFile(old)
	check(t, err)
	if string(before) != string(after) {
		t.Fatal("source database was modified")
	}
	entries, err := os.ReadDir(filepath.Dir(dst))
	check(t, err)
	if len(entries) != 1 {
		t.Fatalf("temporary files left: %v", entries)
	}
	n, err := Open(dst)
	check(t, err)
	defer n.Close()
	items, err := n.Today(at)
	check(t, err)
	if len(items) != 1 || items[0].Title != "이전 업무" {
		t.Fatalf("%+v", items)
	}
	if ok, err := ImportLegacy(old, dst); ok || err != nil {
		t.Fatal("existing destination must not be replaced", ok, err)
	}
}
