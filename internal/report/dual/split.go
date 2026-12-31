package dual

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/report/xlsx"
)

// Until v0.4.4 both files of a day shared one folder of the reports root.
var reOldFolder = regexp.MustCompile(`^(\d{6}_.*|\d{4}-\d{2})$`)

type fileMove struct{ from, to string }

func sameFile(a, b string) bool {
	x, err := os.Lstat(a)
	if err != nil {
		return false
	}
	y, err := os.Lstat(b)
	return err == nil && os.SameFile(x, y)
}

// SplitFolders moves recorded reports from the folders of older versions to
// the separate journal and company folders. save must store the new paths of
// the given rows.
//
// A file gets its new name first, then its rows are saved, and only then the
// old name goes away, so an interruption never loses a file or its history.
// Files that are open elsewhere, or that no row mentions, stay where they are
// and keep working. The next start tries again.
func SplitFolders(root string, rows []domain.ReportExportRecord, save func([]domain.ReportExportRecord) error) (moved int, err error) {
	root, err = filepath.Abs(root)
	if err != nil {
		return 0, err
	}
	tops, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var old []string
	for _, e := range tops {
		if e.IsDir() && reOldFolder.MatchString(e.Name()) {
			old = append(old, filepath.Join(root, e.Name()))
		}
	}
	if len(old) == 0 {
		return 0, nil
	}
	// An unacknowledged export still refers to its files by path.
	if waiting, _ := filepath.Glob(filepath.Join(root, pendingFolder, "*.pending")); len(waiting) > 0 {
		return 0, nil
	}
	pendingMu.Lock()
	defer pendingMu.Unlock()

	movable := func(path string) bool {
		info, err := os.Lstat(path)
		return path != "" && err == nil && info.Mode().IsRegular() && slices.Contains(old, filepath.Dir(path))
	}
	target := func(kind, date, path string) string {
		return filepath.Join(domain.ReportDir(root, kind, date), filepath.Base(path))
	}
	free := func(m fileMove) bool {
		_, err := os.Lstat(m.to)
		return errors.Is(err, os.ErrNotExist) || sameFile(m.from, m.to)
	}
	sidecar := func(r domain.ReportExportRecord) string {
		path := strings.TrimSuffix(r.CompanyPath, filepath.Ext(r.CompanyPath)) + ".json"
		b, err := os.ReadFile(path)
		var sc CompanySidecar
		if !movable(path) || err != nil || json.Unmarshal(b, &sc) != nil || sc.Schema != SidecarSchema || sc.Date != r.WorkDate {
			return ""
		}
		return path
	}

	// The newest pair of a day keeps its names, which its sidecar refers to.
	order := make([]int, len(rows))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		x, y := sidecar(rows[a]) != "", sidecar(rows[b]) != ""
		if x != y {
			if x {
				return -1
			}
			return 1
		}
		return rows[b].CreatedAt.Compare(rows[a].CreatedAt)
	})
	var failures []error
	for _, i := range order {
		r := rows[i]
		if len(r.WorkDate) != len("2006-01-02") {
			continue
		}
		var moves []fileMove
		// Only a dated name is found again as a journal.
		if movable(r.PersonalPath) && strings.HasPrefix(filepath.Base(r.PersonalPath), r.WorkDate) {
			moves = append(moves, fileMove{r.PersonalPath, target(domain.PersonalFolder, r.WorkDate, r.PersonalPath)})
		}
		if movable(r.CompanyPath) {
			moves = append(moves, fileMove{r.CompanyPath, target(domain.CompanyFolder, r.WorkDate, r.CompanyPath)})
		}
		if len(moves) == 0 {
			continue
		}
		for k := range moves {
			base := moves[k].to
			for n := 2; !free(moves[k]) && n < 1000; n++ {
				moves[k].to = xlsx.Candidate(base, n)
			}
		}
		if path := sidecar(r); path != "" {
			if m := (fileMove{path, target(domain.RecordFolder, r.WorkDate, path)}); free(m) {
				moves = append(moves, m)
			}
		}
		if err := moveFiles(root, moves, rows, save); err != nil {
			failures = append(failures, fmt.Errorf("move %s: %w", r.WorkDate, err))
			continue
		}
		moved++
	}
	// Finish removals that an interruption left behind, then drop empty folders.
	for _, dir := range old {
		files, _ := os.ReadDir(dir)
		for _, f := range files {
			path := filepath.Join(dir, f.Name())
			for _, r := range rows {
				if path != r.PersonalPath && path != r.CompanyPath && (sameFile(path, r.PersonalPath) || sameFile(path, r.CompanyPath)) ||
					r.CompanyPath != "" && sameFile(path, filepath.Join(domain.ReportDir(root, domain.RecordFolder, r.WorkDate), f.Name())) {
					_ = os.Remove(path)
					break
				}
			}
		}
		_ = os.Remove(dir) // fails while anything is left
	}
	return moved, errors.Join(failures...)
}

func moveFiles(root string, moves []fileMove, rows []domain.ReportExportRecord, save func([]domain.ReportExportRecord) error) error {
	var linked []fileMove
	undo := func(err error) error {
		for _, m := range linked {
			if _, lost := os.Lstat(m.from); errors.Is(lost, os.ErrNotExist) {
				if problem := os.Link(m.to, m.from); problem != nil {
					err = errors.Join(err, problem)
					continue // the new name is the only one left
				}
			}
			if sameFile(m.from, m.to) {
				err = errors.Join(err, removeIfExists(m.to))
			}
		}
		return err
	}
	for _, m := range moves {
		if err := checkPath(root, m.to); err != nil {
			return undo(err)
		}
		if err := os.MkdirAll(filepath.Dir(m.to), 0o755); err != nil {
			return undo(err)
		}
		if !sameFile(m.from, m.to) {
			if err := os.Link(m.from, m.to); err != nil {
				return undo(err)
			}
		}
		linked = append(linked, m)
	}
	var before, after []domain.ReportExportRecord
	var index []int
	for i, r := range rows {
		next := r
		for _, m := range moves {
			if r.PersonalPath == m.from {
				next.PersonalPath = m.to
			}
			if r.CompanyPath == m.from {
				next.CompanyPath = m.to
			}
		}
		if next == r {
			continue
		}
		next.OutputDir = filepath.Dir(next.PersonalPath)
		if next.CompanyPath != "" {
			next.OutputDir = filepath.Dir(next.CompanyPath)
		}
		before, after, index = append(before, r), append(after, next), append(index, i)
	}
	if err := save(after); err != nil {
		return undo(errors.Join(err, save(before)))
	}
	for _, m := range moves {
		// Excel holds an open workbook: leave this export for another time.
		if err := os.Remove(m.from); err != nil {
			if problem := save(before); problem != nil {
				return errors.Join(err, problem) // both names remain valid
			}
			return undo(err)
		}
	}
	for k, i := range index {
		rows[i] = after[k]
	}
	return nil
}
