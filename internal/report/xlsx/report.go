package xlsx

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/xuri/excelize/v2"
	"sinsulhardworker/internal/domain"
)

func openWorkbook(r io.Reader) (*excelize.File, error) {
	// The launcher sets the process temp directory to <data>/tmp.
	tmp := os.Getenv("TEMP")
	if tmp == "" {
		tmp = os.TempDir()
	}
	dir := filepath.Join(tmp, "excelize")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	f, err := excelize.OpenReader(r, excelize.Options{TmpDir: dir})
	if err != nil && f != nil {
		f.Close()
		return nil, err
	}
	return f, err
}

// Clone opens a fresh copy of the template. Text is always written literally.
func Clone(template io.Reader, out io.Writer, sheet string, cells map[string]string) error {
	f, err := openWorkbook(template)
	if err != nil {
		return err
	}
	defer f.Close()
	for cell, value := range cells {
		if err = f.SetCellStr(sheet, cell, value); err != nil {
			return fmt.Errorf("%s: %w", cell, err)
		}
	}
	return f.Write(out)
}

func Daily(entries []domain.JournalEntry, firstRow int) map[string]string {
	cells := make(map[string]string)
	for i, e := range entries {
		for j, value := range []string{e.At.Format("15:04"), string(e.Kind), e.Title, e.Note} {
			cells[fmt.Sprintf("%c%d", 'A'+j, firstRow+i)] = value
		}
	}
	return cells
}
