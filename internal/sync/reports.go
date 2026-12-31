package sync

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/remote/pbclient"
	"sinsulhardworker/internal/report/markdown"
)

// reportRetryDelay spaces out attempts after a storage failure.
const reportRetryDelay = 10 * time.Minute

func btoi(v bool) int {
	if v {
		return 1
	}
	return 0
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return path != "" && err == nil && info.Mode().IsRegular()
}

// ReportProgress describes one restore of saved report files. The last call of
// a restore has Finished set.
type ReportProgress struct {
	Done, Total int  // downloads handled so far, of those attempted
	Restored    int  // files now available on this PC
	Finished    bool // Failed is only meaningful then
	Failed      bool // interrupted; the engine retries later
}

type missingReport struct {
	domain.ReportExportRecord
	personal, company bool
	latest            bool     // last export of its day
	known             []string // journal digests of every export of its day
}

// RestoreReports reconnects history rows that arrived without files, as after
// a login on another PC or a full restore. It first looks for the saved files
// in the reports folder, then downloads them from the user's cloud archive.
// Local files are never overwritten. It returns the number of restored files.
func (e *Engine) RestoreReports(ctx context.Context) (restored int, err error) {
	var p ReportProgress
	report := func() {
		if e.OnReports != nil {
			p.Restored = restored
			e.OnReports(p)
		}
	}
	defer func() {
		// Stay silent when there was nothing to do, which is almost always.
		if restored > 0 || p.Total > 0 {
			p.Finished, p.Failed = true, err != nil
			report()
		}
	}()
	if e.dataDir == "" {
		return 0, nil
	}
	missing, err := e.missingReports()
	if err != nil || len(missing) == 0 {
		return 0, err
	}
	root := domain.PathsFor(e.dataDir).ReportsDir()
	if restored, err = e.linkLocalReports(root, missing); err != nil {
		return restored, err
	}
	remote, ok := e.remote.(archiveRemote)
	now := time.Now()
	e.mu.Lock()
	tried, wait := maps.Clone(e.reportTried), now.Before(e.reportRetry)
	e.mu.Unlock()
	if !ok || wait {
		return restored, nil
	}
	months := map[string][]*missingReport{}
	for _, r := range missing {
		if (r.personal || r.company) && !tried[r.UID] {
			months[r.WorkDate[:7]] = append(months[r.WorkDate[:7]], r)
			p.Total += btoi(r.personal) + btoi(r.company)
		}
	}
	if len(months) == 0 {
		return restored, nil
	}
	order := make([]string, 0, len(months))
	for m := range months {
		order = append(order, m)
	}
	// The latest month matters most: the next journal continues from it.
	slices.SortFunc(order, func(a, b string) int { return cmp.Compare(b, a) })
	report()
	var problem error
	step := func(done, files int) {
		p.Done, restored = p.Done+done, restored+files
		report()
	}
	err = e.run(ctx, false, false, func(s *Session) error {
		for _, m := range order {
			month, err := time.Parse("2006-01", m)
			if err != nil {
				continue
			}
			err = e.downloadReports(ctx, s, remote, root, month, months[m], step)
			if errors.Is(err, ErrAuthNeeded) || errors.Is(err, ErrUnauthorized) {
				return err
			}
			if err != nil {
				// Storage may be unavailable while record sync still works.
				problem = err
				return nil
			}
			e.mu.Lock()
			if e.reportTried == nil {
				e.reportTried = map[string]bool{}
			}
			for _, r := range months[m] {
				e.reportTried[r.UID] = true
			}
			e.mu.Unlock()
		}
		return nil
	})
	if err = errors.Join(err, problem); err != nil {
		e.mu.Lock()
		e.reportRetry = now.Add(reportRetryDelay)
		e.mu.Unlock()
	}
	return restored, err
}

// retryReports makes the next pass look in the archive again.
func (e *Engine) retryReports() {
	e.mu.Lock()
	e.reportTried, e.reportRetry = nil, time.Time{}
	e.mu.Unlock()
}

func (e *Engine) missingReports() ([]*missingReport, error) {
	rows, err := e.store.AllReportExports()
	if err != nil {
		return nil, err
	}
	known := map[string][]string{}
	for _, r := range rows {
		known[r.WorkDate] = append(known[r.WorkDate], strings.ToLower(r.PersonalSHA256))
	}
	var out []*missingReport
	for i, r := range rows {
		if _, err := time.Parse(time.DateOnly, r.WorkDate); err != nil || r.UID == "" {
			continue
		}
		m := &missingReport{ReportExportRecord: r, latest: i+1 == len(rows) || rows[i+1].WorkDate != r.WorkDate, known: known[r.WorkDate]}
		m.personal = r.PersonalSHA256 != "" && !fileExists(r.PersonalPath)
		m.company = r.CompanySHA256 != "" && !fileExists(r.CompanyPath)
		if m.personal || m.company {
			out = append(out, m)
		}
	}
	return out, nil
}

// link records where a file of this export is on this PC.
func (e *Engine) link(r *missingReport, path string, company bool) error {
	if company {
		r.CompanyPath, r.company = path, false
	} else {
		r.PersonalPath, r.personal = path, false
	}
	r.OutputDir = filepath.Dir(cmp.Or(r.CompanyPath, r.PersonalPath))
	return e.store.LinkReportFiles(r.ReportExportRecord)
}

func (e *Engine) linkLocalReports(root string, missing []*missingReport) (int, error) {
	journals, err := markdown.JournalCandidates(root)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	hashes := map[string]string{}
	hash := func(path string) string {
		got, ok := hashes[path]
		if !ok {
			if data, err := readObject(path); err == nil {
				got = digest(data)
			}
			hashes[path] = got
		}
		return got
	}
	matches := func(path, want string) bool {
		got := hash(path)
		return got != "" && strings.EqualFold(got, want)
	}
	byDate := map[string][]string{}
	for _, j := range journals {
		date := j.Date.Format(time.DateOnly)
		byDate[date] = append(byDate[date], j.Path)
	}
	n := 0
	for _, r := range missing {
		dirs := map[string]bool{domain.ReportDir(root, domain.CompanyFolder, r.WorkDate): true}
		for _, path := range byDate[r.WorkDate] {
			dirs[filepath.Dir(path)] = true
			if r.personal && matches(path, r.PersonalSHA256) {
				if err := e.link(r, path, false); err != nil {
					return n, err
				}
				n++
			}
		}
		// A journal that matches no export was edited after saving. That is
		// the version to keep using for its day.
		for _, path := range byDate[r.WorkDate] {
			if got := hash(path); r.personal && r.latest && got != "" && !slices.Contains(r.known, got) {
				if err := e.link(r, path, false); err != nil {
					return n, err
				}
				n++
			}
		}
		if !r.company {
			continue
		}
		for dir := range dirs {
			entries, _ := os.ReadDir(dir)
			for _, f := range entries {
				path := filepath.Join(dir, f.Name())
				if r.company && f.Type().IsRegular() && strings.EqualFold(filepath.Ext(path), ".xlsx") && matches(path, r.CompanySHA256) {
					if err := e.link(r, path, true); err != nil {
						return n, err
					}
					n++
				}
			}
		}
	}
	return n, nil
}

func (e *Engine) downloadReports(ctx context.Context, s *Session, remote archiveRemote, root string, month time.Time, rows []*missingReport, step func(done, files int)) error {
	files, err := request(ctx, e, s, func(ctx context.Context, s Session) ([]ArchiveEntry, error) {
		return remote.ListArchive(ctx, s, month)
	})
	if err != nil {
		return err
	}
	for _, r := range rows {
		for _, company := range []bool{false, true} {
			want, category, wanted, kind := r.PersonalSHA256, pbclient.S3CategoryJournal, r.personal, domain.PersonalFolder
			if company {
				want, category, wanted, kind = r.CompanySHA256, pbclient.S3CategoryReport, r.company, domain.CompanyFolder
			}
			if !wanted {
				continue
			}
			i := slices.IndexFunc(files, func(f ArchiveEntry) bool {
				return f.category == category && strings.EqualFold(f.sha, want) && (company || f.name == r.WorkDate+".md")
			})
			if i < 0 && !company && r.latest {
				// The archive keeps one journal per day. If it is not this exact
				// version it is still the user's journal for the date.
				i = slices.IndexFunc(files, func(f ArchiveEntry) bool { return f.category == category && f.name == r.WorkDate+".md" })
			}
			if i < 0 {
				step(1, 0) // never uploaded
				continue
			}
			entry := files[i]
			path, exists := reportTarget(filepath.Join(domain.ReportDir(root, kind, r.WorkDate), entry.name), entry.sha)
			if !exists {
				data, err := request(ctx, e, s, func(ctx context.Context, s Session) ([]byte, error) { return remote.ReadArchive(ctx, s, entry) })
				if err != nil {
					return err
				}
				if int64(len(data)) != entry.size || !strings.EqualFold(digest(data), entry.sha) {
					return errors.New("archive checksum mismatch")
				}
				if err := saveReport(path, data); err != nil {
					return err
				}
			}
			if err := e.link(r, path, company); err != nil {
				return err
			}
			step(1, 1)
		}
	}
	return nil
}

// reportTarget returns the first path that is free or already holds the file,
// numbering other versions of the day like a repeated export: name_2.md.
func reportTarget(path, sha string) (target string, exists bool) {
	ext := filepath.Ext(path)
	target = path
	for i := 2; ; i++ {
		if _, err := os.Lstat(target); err != nil {
			return target, false
		}
		if data, err := readObject(target); err == nil && strings.EqualFold(digest(data), sha) {
			return target, true
		}
		target = fmt.Sprintf("%s_%d%s", strings.TrimSuffix(path, ext), i, ext)
	}
}

// saveReport writes a new file completely or not at all.
func saveReport(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	stage := path + ".download"
	defer os.Remove(stage)
	if err := publishFile(stage, data); err != nil {
		return err
	}
	if err := os.Link(stage, path); err == nil || errors.Is(err, os.ErrExist) {
		return err
	}
	// FAT and exFAT have no hard links.
	if _, err := os.Lstat(path); err == nil {
		return os.ErrExist
	}
	return os.Rename(stage, path)
}
