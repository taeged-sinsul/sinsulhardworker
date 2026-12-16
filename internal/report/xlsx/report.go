package xlsx

import (
	"fmt"
	"github.com/xuri/excelize/v2"
	"io"
	"sinsulhardworker/internal/domain"
)

// Clone opens a fresh copy of the template. Text is always written literally.
func Clone(template io.Reader, out io.Writer, sheet string, cells map[string]string) error {
	f, err := excelize.OpenReader(template)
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
