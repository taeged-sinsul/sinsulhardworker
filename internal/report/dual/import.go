package dual

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/report/markdown"
	"sinsulhardworker/internal/report/xlsx"
)

// Limits for one import. A journal is a few dozen kilobytes.
const (
	maxImportFiles = 5000
	maxJournalSize = 2 << 20
)

// ErrNoJournals is returned when a selection holds no YYYY-MM-DD.md file.
var ErrNoJournals = errors.New("dual: no dated journals in the selected file")

// ImportResult lists journals now stored in the reports folder and the work
// dates left alone because a different journal already exists.
type ImportResult struct {
	Imported []ExportResult
	Skipped  []string
}

// ImportJournals copies hand-written journals from a .zip or a single .md
// file to {root}/개인일지/YYYY-MM/YYYY-MM-DD.md, where the next draft finds them. It
// never overwrites. Importing the same file again returns the same results,
// so an interrupted import can be repeated.
func ImportJournals(root, source string) (*ImportResult, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	files, err := readJournals(source)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, ErrNoJournals
	}
	existing := map[string][]string{}
	all, err := markdown.JournalCandidates(root)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, j := range all {
		date := j.Date.Format(time.DateOnly)
		existing[date] = append(existing[date], j.Path)
	}
	dates := make([]string, 0, len(files))
	for d := range files {
		dates = append(dates, d)
	}
	slices.Sort(dates)
	res := &ImportResult{}
	for _, date := range dates {
		data := files[date]
		path := filepath.Join(domain.ReportDir(root, domain.PersonalFolder, date), date+".md")
		hash := sum(data)
		if paths := existing[date]; len(paths) > 0 {
			if !slices.Contains(paths, path) || len(paths) > 1 || !fileMatches(path, hash) {
				res.Skipped = append(res.Skipped, date)
				continue
			}
		} else if err := writeJournal(root, path, data); err != nil {
			return res, fmt.Errorf("import %s: %w", date, err)
		}
		// A fixed time keeps the history row identical on every device.
		at, _ := time.Parse(time.DateOnly, date)
		id := sha256.Sum256([]byte("import\x00" + date + "\x00" + hash))
		res.Imported = append(res.Imported, ExportResult{
			ExportID: base32.StdEncoding.EncodeToString(id[:])[:26], WorkDate: date, GeneratedAt: at.Add(9 * time.Hour),
			Dir: filepath.Dir(path), PersonalPath: path, PersonalSHA256: hash,
		})
	}
	return res, nil
}

func writeJournal(root, path string, data []byte) error {
	if err := checkPath(root, path); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	tmp, err := xlsx.StageFile(path, data)
	if err != nil {
		return err
	}
	_, err = xlsx.PublishNew(tmp, path)
	return errors.Join(err, removeIfExists(tmp))
}

func readJournals(source string) (map[string][]byte, error) {
	files := map[string][]byte{}
	add := func(name string, size int64, open func() (io.ReadCloser, error)) error {
		date, ok := journalDate(name)
		if !ok {
			return nil
		}
		if size > maxJournalSize {
			return fmt.Errorf("dual: journal %s is too large", date)
		}
		r, err := open()
		if err != nil {
			return err
		}
		defer r.Close()
		data, err := io.ReadAll(io.LimitReader(r, maxJournalSize+1))
		if err != nil {
			return err
		}
		if len(data) > maxJournalSize {
			return fmt.Errorf("dual: journal %s is too large", date)
		}
		data = bytes.ReplaceAll(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), []byte("\r\n"), []byte("\n"))
		if len(bytes.TrimSpace(data)) == 0 {
			return nil
		}
		if !utf8.Valid(data) {
			return fmt.Errorf("dual: journal %s is not UTF-8", date)
		}
		if old, dup := files[date]; dup && !bytes.Equal(old, data) {
			return fmt.Errorf("dual: the selection has two different journals for %s", date)
		}
		files[date] = data
		return nil
	}
	if !strings.EqualFold(filepath.Ext(source), ".zip") {
		info, err := os.Stat(source)
		if err != nil {
			return nil, err
		}
		return files, add(filepath.Base(source), info.Size(), func() (io.ReadCloser, error) { return os.Open(source) })
	}
	z, err := zip.OpenReader(source)
	if err != nil {
		return nil, err
	}
	defer z.Close()
	if len(z.File) > maxImportFiles {
		return nil, errors.New("dual: the archive has too many files")
	}
	for _, f := range z.File {
		// Only the date in the base name is used, so an entry path can never
		// choose where a file is written.
		name := f.Name[strings.LastIndexAny(f.Name, `/\`)+1:]
		if !f.Mode().IsRegular() {
			continue
		}
		if err := add(name, int64(min(f.UncompressedSize64, maxJournalSize+1)), f.Open); err != nil {
			return nil, err
		}
	}
	return files, nil
}

func journalDate(name string) (string, bool) {
	date, ok := strings.CutSuffix(name, ".md")
	if !ok {
		return "", false
	}
	_, err := time.Parse(time.DateOnly, date)
	return date, err == nil && len(date) == len(time.DateOnly)
}
