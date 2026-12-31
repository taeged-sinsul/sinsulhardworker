package dual

import (
	"os"
	"testing"

	"sinsulhardworker/internal/domain"
)

// An open workbook stays where it is until a later start.
func TestSplitFoldersWithOpenWorkbook(t *testing.T) {
	root := t.TempDir()
	h := history{oldExport(t, root, baseInput(t, root), 1)}
	old := h[0]
	f, err := os.Open(old.CompanyPath)
	must(t, err)
	if _, err = SplitFolders(root, append(history(nil), h...), h.save); err == nil || h[0] != old {
		t.Fatal("moved an open workbook", err)
	}
	h.intact(t)
	must(t, f.Close())
	if moved, err := SplitFolders(root, append(history(nil), h...), h.save); err != nil || moved != 1 {
		t.Fatal(moved, err)
	}
	h.intact(t)
	if h[0].OutputDir != domain.ReportDir(root, domain.CompanyFolder, old.WorkDate) {
		t.Fatal(h[0].OutputDir)
	}
}
