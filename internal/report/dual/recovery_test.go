package dual

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sinsulhardworker/internal/report/xlsx"
)

func fixturePending(t *testing.T, root string) (pending, [][]byte) {
	t.Helper()
	sc := CompanySidecar{Schema: SidecarSchema, ExportID: rand.Text(), Date: "2026-12-15", GeneratedAt: time.Now().UTC(), CompanyFile: "report.xlsx", PersonalFile: "2026-12-15.md", CompanySHA256: sum([]byte("book")), PersonalSHA256: sum([]byte("notes"))}
	b, err := json.Marshal(sc)
	must(t, err)
	p := pending{ExportResult: ExportResult{Dir: root, ExportID: sc.ExportID, WorkDate: sc.Date, GeneratedAt: sc.GeneratedAt, PersonalPath: filepath.Join(root, sc.PersonalFile), CompanyPath: filepath.Join(root, sc.CompanyFile), SidecarPath: filepath.Join(root, "report.json"), PersonalSHA256: sc.PersonalSHA256, CompanySHA256: sc.CompanySHA256, SidecarSHA256: sum(b)}, folder: filepath.Join(root, pendingFolder)}
	return p, [][]byte{[]byte("notes"), []byte("book"), b}
}

func TestRecoveryAfterEachStep(t *testing.T) {
	for step := 0; step <= 6; step++ {
		t.Run(fmt.Sprint(step), func(t *testing.T) {
			root := t.TempDir()
			p, files := fixturePending(t, root)
			must(t, p.writeManifest())
			for i := 0; i < min(step, 3); i++ {
				must(t, p.writeStage(i, files[i]))
			}
			for i := 0; i < step-3; i++ {
				must(t, p.publish(i))
			}
			for range 2 {
				got, err := RecoverPendingExports(root)
				must(t, err)
				if step < 3 {
					if len(got) != 0 {
						t.Fatal(got)
					}
					for _, path := range append(p.paths(), p.manifest(), p.stage(0), p.stage(1)) {
						if _, err := os.Stat(path); !os.IsNotExist(err) {
							t.Fatal(path)
						}
					}
				} else if len(got) != 1 || got[0].ExportID != p.ExportID {
					t.Fatal(got)
				}
			}
			for range 2 {
				must(t, CompletePendingExport(root, p.ExportID))
			}
			got, err := RecoverPendingExports(root)
			must(t, err)
			if len(got) != 0 {
				t.Fatal(got)
			}
			if step >= 3 {
				must(t, p.verify())
			}
		})
	}
}
func TestNoClobberAndRollback(t *testing.T) {
	for i := range 3 {
		root := t.TempDir()
		p, files := fixturePending(t, root)
		// A competing writer can even have the same hash.
		path := p.paths()[i]
		write(t, path, string(files[i]))
		if err := publishExport(root, p.ExportResult, files); !errors.Is(err, xlsx.ErrExists) {
			t.Fatal(err)
		}
		if !fileMatches(path, p.hashes()[i]) {
			t.Fatal("lost external file")
		}
		for k, name := range p.paths() {
			if k != i {
				if _, err := os.Stat(name); !os.IsNotExist(err) {
					t.Fatal(name)
				}
			}
		}
	}
}
func TestRecoveryPreservesModifications(t *testing.T) {
	for i := range 3 {
		root := t.TempDir()
		p, files := fixturePending(t, root)
		must(t, publishExport(root, p.ExportResult, files))
		write(t, p.paths()[i], "edited")
		if _, err := RecoverPendingExports(root); err == nil {
			t.Fatal("accepted modified file")
		}
		if err := CompletePendingExport(root, p.ExportID); err == nil {
			t.Fatal("acknowledged damaged export")
		}
		if !fileMatches(p.paths()[i], sum([]byte("edited"))) {
			t.Fatal("lost edited file")
		}
	}
}

func TestRecoveryRejectsCorruptOrEscapingManifest(t *testing.T) {
	root := t.TempDir()
	p, files := fixturePending(t, root)
	must(t, publishExport(root, p.ExportResult, files))
	other, _ := fixturePending(t, root)
	other.PersonalPath = filepath.Join(t.TempDir(), "outside.md")
	write(t, other.PersonalPath, "external")
	must(t, other.writeManifest())
	got, err := RecoverPendingExports(root)
	if err == nil || len(got) != 1 || got[0].ExportID != p.ExportID {
		t.Fatal(got, err)
	}
	if !fileMatches(other.PersonalPath, sum([]byte("external"))) {
		t.Fatal("outside file modified")
	}
	write(t, other.manifest(), "{")
	if _, err = RecoverPendingExports(root); err == nil {
		t.Fatal("accepted corrupt manifest")
	}
	// Crash after removing one stage during acknowledgment.
	must(t, os.Remove(p.stage(2)))
	must(t, CompletePendingExport(root, p.ExportID))
	must(t, p.verify())
}

func TestRecoveryPartialCollision(t *testing.T) {
	root := t.TempDir()
	p, files := fixturePending(t, root)
	must(t, p.writeManifest())
	for i, b := range files {
		must(t, p.writeStage(i, b))
	}
	must(t, p.publish(0))
	write(t, p.CompanyPath, "competing workbook")
	got, err := RecoverPendingExports(root)
	must(t, err)
	if len(got) != 0 || !fileMatches(p.CompanyPath, sum([]byte("competing workbook"))) {
		t.Fatal(got)
	}
	for _, path := range []string{p.PersonalPath, p.SidecarPath, p.manifest()} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("not rolled back: %s", path)
		}
	}
}

func TestMovedPendingExport(t *testing.T) {
	parent := t.TempDir()
	old, current := filepath.Join(parent, "old"), filepath.Join(parent, "moved")
	p, files := fixturePending(t, old)
	must(t, publishExport(old, p.ExportResult, files))
	must(t, os.Rename(old, current))
	got, err := RecoverPendingExports(current)
	must(t, err)
	if len(got) != 1 || got[0].Dir != current || filepath.Dir(got[0].CompanyPath) != current {
		t.Fatal(got)
	}
	must(t, CompletePendingExport(current, p.ExportID))
}

func TestRecoveryAfterExclusiveCopy(t *testing.T) {
	root := t.TempDir()
	p, files := fixturePending(t, root)
	for i, b := range files {
		must(t, p.writeStage(i, b))
	}
	// Simulate a completed, independent FAT copy before the remaining publishes.
	must(t, os.WriteFile(p.PersonalPath, files[0], 0600))
	p.copied[0] = true
	must(t, p.writeManifest())
	got, err := RecoverPendingExports(root)
	must(t, err)
	if len(got) != 1 || got[0].ExportID != p.ExportID {
		t.Fatal(got)
	}
	must(t, CompletePendingExport(root, p.ExportID))
	must(t, p.verify())
}
