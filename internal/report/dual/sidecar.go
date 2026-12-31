package dual

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"sinsulhardworker/internal/ai"
	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/report/markdown"
	"sinsulhardworker/internal/report/xlsx"
)

// SidecarSchema identifies company-report sidecar JSON files.
const SidecarSchema = "sinsulhardworker.company-report/v1"

// CompanySidecar is written for each company .xlsx so the next day's run
// can offer yesterday's "tomorrow" rows as carry-forward candidates.
type CompanySidecar struct {
	PersonalFile   string           `json:"personalFile,omitempty"`
	PersonalSHA256 string           `json:"personalSha256,omitempty"`
	ExportID       string           `json:"exportId,omitempty"`
	ExportIndex    int              `json:"exportIndex,omitempty"`
	Schema         string           `json:"schema"`
	Date           string           `json:"date"` // YYYY-MM-DD
	Author         string           `json:"author"`
	CompanyFile    string           `json:"companyFile"`
	CompanySHA256  string           `json:"companySha256"`
	ColumnDMode    string           `json:"columnDMode"`
	Report         ai.CompanyReport `json:"report"`
	GeneratedAt    time.Time        `json:"generatedAt"`
}

type exportPair struct {
	journal   markdown.JournalFile
	sidecar   *CompanySidecar
	path      string
	generated time.Time
	index     int
}

func (p exportPair) newer(q exportPair) bool {
	if !p.journal.Date.Equal(q.journal.Date) {
		return p.journal.Date.After(q.journal.Date)
	}
	if !p.generated.Equal(q.generated) {
		return p.generated.After(q.generated)
	}
	if p.index != q.index {
		return p.index > q.index
	}
	if p.path != q.path {
		return p.path < q.path
	}
	return p.journal.Path < q.journal.Path
}

func fileMatches(path, hash string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return false
	}
	b, err := os.ReadFile(path)
	return err == nil && strings.EqualFold(sum(b), hash)
}

// resolvePrevious only joins files of the same generation: in one directory
// for older exports, in the month folders of the same month otherwise.
// An incomplete daily export is never treated as an independent journal.
func resolvePrevious(root, author string, before time.Time) (exportPair, error) {
	var best, standalone, edited exportPair
	if root == "" {
		return best, nil
	}
	all, err := markdown.JournalCandidates(root)
	if errors.Is(err, os.ErrNotExist) {
		return best, nil
	}
	if err != nil {
		return best, err
	}
	// Avoid hashing every workbook in a long-running archive.
	slices.SortStableFunc(all, func(a, b markdown.JournalFile) int { return b.Date.Compare(a.Date) })
	dirs := map[string][]os.DirEntry{}
	type companionFile struct {
		os.DirEntry
		dir string
	}
	for _, j := range all {
		if best.sidecar != nil && j.Date.Before(best.journal.Date) {
			break
		}
		date := j.Date.Format(time.DateOnly)
		if date >= before.Format(time.DateOnly) {
			continue
		}
		info, err := os.Lstat(j.Path)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			continue
		}
		dir := filepath.Dir(j.Path)
		companyDir, sources := dir, []string{dir}
		if j.Layout == markdown.LayoutPersonal {
			companyDir = domain.ReportDir(root, domain.CompanyFolder, date)
			sources = []string{companyDir, domain.ReportDir(root, domain.RecordFolder, date)}
		}
		var entries []companionFile
		for _, src := range sources {
			list, ok := dirs[src]
			if !ok {
				list, err = os.ReadDir(src)
				if err != nil && !(src != dir && errors.Is(err, os.ErrNotExist)) {
					return best, err
				}
				dirs[src] = list
			}
			for _, e := range list {
				entries = append(entries, companionFile{e, src})
			}
		}
		idx := markdown.CollisionIndex(j.Path)
		candidate := exportPair{journal: j, index: idx}
		companion := false
		for _, e := range entries {
			if !e.Type().IsRegular() {
				continue
			}
			name := e.Name()
			ext := filepath.Ext(name)
			if ext != ".json" && !strings.EqualFold(ext, ".xlsx") {
				continue
			}
			stem := strings.TrimSuffix(name, ext)
			n := markdown.CollisionIndex(name)
			// A default unsuffixed workbook ends in its six-digit work date.
			if strings.HasSuffix(stem, "_"+j.Date.Format("060102")) || strings.HasSuffix(stem, "_"+j.Date.Format("20060102")) {
				n = 1
			}
			// A custom pattern can end in digits (e.g. report_{yyyy}).
			// Only a suffixed journal requires a matching numeric suffix.
			if idx > 1 && n != idx {
				continue
			}
			if n == idx && (strings.Contains(stem, j.Date.Format("060102")) || strings.Contains(stem, date)) {
				// Restored workbooks have no sidecar. Outside a daily export
				// folder the journal is complete on its own.
				companion = companion || j.Layout != markdown.LayoutMonthFolder && j.Layout != markdown.LayoutPersonal
			}
			if ext != ".json" {
				continue
			}
			path := filepath.Join(e.dir, name)
			b, err := os.ReadFile(path)
			var sc CompanySidecar
			if err != nil || json.Unmarshal(b, &sc) != nil || sc.Schema != SidecarSchema || sc.Date != date {
				continue
			}
			companion = true
			companyExt := filepath.Ext(sc.CompanyFile)
			if (author != "" && sc.Author != author) || (sc.ExportIndex != 0 && sc.ExportIndex != idx) ||
				(sc.ExportIndex == 0 && n != idx) || !strings.EqualFold(companyExt, ".xlsx") || sc.CompanyFile != stem+companyExt {
				continue
			}
			// A v1 sidecar without extra fields is a legacy export. A new
			// export binds both digests and cannot silently downgrade.
			if sc.ExportID != "" && (sc.PersonalFile == "" || sc.PersonalSHA256 == "" || sc.ExportIndex != idx) {
				continue
			}
			if strings.HasPrefix(stem, "일일업무보고_") && strings.HasSuffix(strings.TrimSuffix(stem, fmt.Sprintf("_%d", idx)), j.Date.Format("060102")) {
				expected, err := ExpandPattern(DefaultCompanyPattern, j.Date, sc.Author)
				// Early versions kept both underscores around an empty author.
				legacy := expected
				if expected == "일일업무보고_"+j.Date.Format("060102")+".xlsx" {
					legacy = "일일업무보고__" + j.Date.Format("060102") + ".xlsx"
				}
				if err != nil || (xlsx.Candidate(expected, idx) != stem+".xlsx" && xlsx.Candidate(legacy, idx) != stem+".xlsx") {
					continue
				}
			}

			if sc.PersonalFile != "" {
				if sc.PersonalFile != filepath.Base(j.Path) {
					continue
				}
			} else if filepath.Base(j.Path) != xlsx.Candidate(date+".md", idx) {
				continue
			}
			if sc.PersonalSHA256 != "" && !fileMatches(j.Path, sc.PersonalSHA256) {
				// The user edited this journal after saving it. Its text is
				// newer than anything from an earlier day.
				if candidate.newer(edited) {
					edited = candidate
				}
				continue
			}
			workbook := filepath.Join(companyDir, sc.CompanyFile)
			if !fileMatches(workbook, sc.CompanySHA256) {
				// Corrected in Excel after saving: the journal still counts.
				if info, err := os.Lstat(workbook); err == nil && info.Mode().IsRegular() && info.Size() > 0 && candidate.newer(edited) {
					edited = candidate
				}
				continue
			}
			p := exportPair{j, &sc, path, sc.GeneratedAt, idx}
			if p.newer(best) {
				best = p
			}
		}
		if !companion && j.Layout != markdown.LayoutDailyFolder && candidate.newer(standalone) {
			standalone = candidate
		}
	}
	// The latest work date wins. On the same day a complete export is the most
	// reliable, then an edited one, then a journal without a company report.
	latest := best
	for _, p := range []exportPair{edited, standalone} {
		if p.journal.Path != "" && (latest.journal.Path == "" || p.journal.Date.After(latest.journal.Date)) {
			latest = p
		}
	}
	return latest, nil
}

// FindLatestSidecar returns the newest complete export before beforeDate.
func FindLatestSidecar(root string, beforeDate time.Time) (*CompanySidecar, string, error) {
	p, err := resolvePrevious(root, "", beforeDate)
	return p.sidecar, p.path, err
}
