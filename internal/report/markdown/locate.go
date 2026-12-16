package markdown

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// ErrNoJournal is returned when no earlier journal exists.
var ErrNoJournal = fmt.Errorf("markdown: no previous journal: %w", fs.ErrNotExist)

// Journal layouts recognised by ScanJournals.
const (
	LayoutDailyFolder = "daily_folder" // {root}/{yymmdd}_업무일지/*.md
	LayoutMonthFolder = "month_folder" // {root}/YYYY-MM/YYYY-MM-DD.md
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

// ScanJournals lists every journal under root in both supported layouts
// (plus flat YYYY-MM-DD.md files at the root), oldest first. Only one file is
// reported per date; a YYYY-MM-DD.md name wins over other .md files.
func ScanJournals(root string) ([]JournalFile, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	best := map[time.Time]JournalFile{}
	prefer := map[time.Time]bool{}
	add := func(j JournalFile, named bool) {
		if _, ok := best[j.Date]; !ok || (named && !prefer[j.Date]) {
			best[j.Date], prefer[j.Date] = j, named
		}
	}
	for _, e := range entries {
		name := e.Name()
		switch {
		case !e.IsDir():
			if m := reDateFile.FindStringSubmatch(name); m != nil {
				if d, err := time.ParseInLocation(time.DateOnly, m[1], time.UTC); err == nil {
					add(JournalFile{filepath.Join(root, name), d, LayoutFlat}, true)
				}
			}
		case reMonthDir.MatchString(name):
			files, err := os.ReadDir(filepath.Join(root, name))
			if err != nil {
				continue
			}
			for _, f := range files {
				m := reDateFile.FindStringSubmatch(f.Name())
				if f.IsDir() || m == nil || !strings.HasPrefix(m[1], name) {
					continue
				}
				if d, err := time.ParseInLocation(time.DateOnly, m[1], time.UTC); err == nil {
					add(JournalFile{filepath.Join(root, name, f.Name()), d, LayoutMonthFolder}, true)
				}
			}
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
				if f.IsDir() || !strings.EqualFold(filepath.Ext(f.Name()), ".md") {
					continue
				}
				named := strings.HasPrefix(f.Name(), d.Format(time.DateOnly))
				add(JournalFile{filepath.Join(root, name, f.Name()), d, LayoutDailyFolder}, named)
			}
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
