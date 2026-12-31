package markdown

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"sinsulhardworker/internal/domain"
)

// ErrNoJournal is returned when no earlier journal exists.
var ErrNoJournal = fmt.Errorf("markdown: no previous journal: %w", fs.ErrNotExist)

// Journal layouts recognised by ScanJournals.
const (
	LayoutPersonal    = "personal"     // {root}/개인일지/YYYY-MM/YYYY-MM-DD.md
	LayoutDailyFolder = "daily_folder" // {root}/{yymmdd}_업무일지/*.md, until v0.4.4
	LayoutMonthFolder = "month_folder" // {root}/YYYY-MM/YYYY-MM-DD.md, until v0.4.4
	LayoutFlat        = "flat"         // {root}/YYYY-MM-DD.md
)

// JournalFile is one discovered journal.
type JournalFile struct {
	Path   string
	Date   time.Time
	Layout string
}

var (
	reDailyDir = regexp.MustCompile(`^(\d{6})(?:_.*)?$`)
	reMonthDir = regexp.MustCompile(`^(\d{4})-(\d{2})$`)
	reDateFile = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})(?:[_ .].*)?\.md$`)
)

func parseYYMMDD(s string) (time.Time, bool) {
	t, err := time.ParseInLocation("060102", s, time.UTC)
	return t, err == nil
}

// CollisionIndex returns the numeric suffix shared by a set of exported files.
func CollisionIndex(path string) int {
	stem := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if i := strings.LastIndexByte(stem, '_'); i >= 0 {
		if n, err := strconv.Atoi(stem[i+1:]); err == nil && n >= 2 {
			return n
		}
	}
	return 1
}

func monthJournals(root, month, layout string) (out []JournalFile) {
	files, err := os.ReadDir(filepath.Join(root, month))
	if err != nil {
		return nil
	}
	for _, f := range files {
		m := reDateFile.FindStringSubmatch(f.Name())
		if f.IsDir() || f.Type()&os.ModeSymlink != 0 || m == nil || !strings.HasPrefix(m[1], month) {
			continue
		}
		if d, err := time.ParseInLocation(time.DateOnly, m[1], time.UTC); err == nil {
			out = append(out, JournalFile{filepath.Join(root, month, f.Name()), d, layout})
		}
	}
	return out
}

// JournalCandidates enumerates all versions so callers can validate companion files.
func JournalCandidates(root string) ([]JournalFile, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var out []JournalFile
	for _, e := range entries {
		if e.Type()&os.ModeSymlink != 0 {
			continue
		}
		name := e.Name()
		switch {
		case !e.IsDir():
			if m := reDateFile.FindStringSubmatch(name); m != nil {
				if d, err := time.ParseInLocation(time.DateOnly, m[1], time.UTC); err == nil {
					out = append(out, JournalFile{filepath.Join(root, name), d, LayoutFlat})
				}
			}
		case name == domain.PersonalFolder:
			dir := filepath.Join(root, name)
			months, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, m := range months {
				if m.IsDir() && reMonthDir.MatchString(m.Name()) {
					out = append(out, monthJournals(dir, m.Name(), LayoutPersonal)...)
				}
			}
		case reMonthDir.MatchString(name):
			out = append(out, monthJournals(root, name, LayoutMonthFolder)...)
		case reDailyDir.MatchString(name):
			d, ok := parseYYMMDD(reDailyDir.FindStringSubmatch(name)[1])
			if !ok {
				continue
			}
			files, err := os.ReadDir(filepath.Join(root, name))
			if err != nil {
				continue
			}
			for _, f := range files {
				if f.IsDir() || f.Type()&os.ModeSymlink != 0 || !strings.EqualFold(filepath.Ext(f.Name()), ".md") {
					continue
				}

				out = append(out, JournalFile{filepath.Join(root, name, f.Name()), d, LayoutDailyFolder})
			}
		}
	}
	return out, nil
}

// ScanJournals reports the highest numbered date-named journal per day,
// falling back to custom names in daily folders. Results are oldest first.
func ScanJournals(root string) ([]JournalFile, error) {
	all, err := JournalCandidates(root)
	if err != nil {
		return nil, err
	}
	best := map[time.Time]JournalFile{}
	for _, j := range all {
		old, ok := best[j.Date]
		named := func(p string) bool { return strings.HasPrefix(filepath.Base(p), j.Date.Format(time.DateOnly)) }
		if !ok || named(j.Path) && !named(old.Path) || named(j.Path) == named(old.Path) && CollisionIndex(j.Path) > CollisionIndex(old.Path) {
			best[j.Date] = j
		}
	}
	out := make([]JournalFile, 0, len(best))
	for _, j := range best {
		out = append(out, j)
	}
	sort.Slice(out, func(i, k int) bool { return out[i].Date.Before(out[k].Date) })
	return out, nil
}

// FindLatestJournal returns the newest journal dated strictly before
// beforeDate (calendar day), skipping any gap of days off or months.
func FindLatestJournal(rootDir string, beforeDate time.Time) (*JournalFile, error) {
	all, err := ScanJournals(rootDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNoJournal
		}
		return nil, err
	}
	cut := dateOnly(beforeDate)
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].Date.Before(cut) {
			j := all[i]
			return &j, nil
		}
	}
	return nil, ErrNoJournal
}
