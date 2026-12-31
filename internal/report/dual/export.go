package dual

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"sinsulhardworker/internal/ai"
	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/report/xlsx"
)

// Default naming patterns.
const (
	DefaultPersonalPattern = "{yyyy-mm-dd}.md"
	DefaultCompanyPattern  = domain.CompanyFilenamePattern
)

// ExportOptions control where and how both files are written.
type ExportOptions struct {
	OutputRootDir string
	OnExists      xlsx.OnExists
	Sanitize      *xlsx.SanitizeOptions // nil: xlsx.DefaultSanitize()
	Measurer      xlsx.TextMeasurer
	AllowBlocking bool // export despite block-severity warnings (e.g. leaks)
	Now           func() time.Time
}

// ExportResult lists what was written.
type ExportResult struct {
	ExportID       string         `json:"exportId"`
	WorkDate       string         `json:"workDate"`
	GeneratedAt    time.Time      `json:"generatedAt"`
	Dir            string         `json:"dir"` // folder of the company report, or of a lone journal
	PersonalPath   string         `json:"personalPath"`
	CompanyPath    string         `json:"companyPath"`
	SidecarPath    string         `json:"sidecarPath"`
	PersonalSHA256 string         `json:"personalSha256"`
	CompanySHA256  string         `json:"companySha256"`
	SidecarSHA256  string         `json:"sidecarSha256"`
	XlsxWarnings   []xlsx.Warning `json:"xlsxWarnings,omitempty"`
}

// ErrBlocked is returned when the draft still has block-severity warnings.
var ErrBlocked = errors.New("dual: draft has blocking warnings (possible private content in the company report)")

// ExpandPattern fills {yymmdd} {yyyymmdd} {yyyy-mm-dd} {yyyy} {mm} {dd}
// {author} and sanitizes each path segment for Windows.
func ExpandPattern(pattern string, date time.Time, author string) (string, error) {
	author = strings.Map(func(c rune) rune {
		if unicode.IsControl(c) || strings.ContainsRune(`/\:*?"<>|`, c) {
			return -1
		}
		return c
	}, author)
	author = strings.Trim(strings.ReplaceAll(author, "..", ""), ". ")
	if author == "" && pattern == DefaultCompanyPattern {
		pattern = domain.FallbackCompanyFilenamePattern
	}
	r := strings.NewReplacer(
		"{yymmdd}", date.Format("060102"), "{yyyymmdd}", date.Format("20060102"),
		"{yyyy-mm-dd}", date.Format(time.DateOnly), "{yyyy}", date.Format("2006"),
		"{mm}", date.Format("01"), "{dd}", date.Format("02"), "{author}", author,
	)
	var segs []string
	for _, seg := range strings.FieldsFunc(r.Replace(pattern), func(c rune) bool { return c == '/' || c == '\\' }) {
		seg = safeSegment(seg)
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("dual: invalid path pattern %q", pattern)
		}
		segs = append(segs, seg)
	}
	if len(segs) == 0 {
		return "", fmt.Errorf("dual: empty path pattern %q", pattern)
	}
	return filepath.Join(segs...), nil
}

func safeSegment(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || strings.ContainsRune(`<>:"|?*`, r) {
			return '_'
		}
		return r
	}, strings.TrimSpace(s))
	return strings.TrimRight(s, ". ")
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Export writes the personal .md, company .xlsx and sidecar .json into
// 개인일지, 회사보고서 and .shw-records below OutputRootDir, each in a YYYY-MM
// folder. All three are staged, validated and then
// committed under one shared collision suffix; any failure rolls back the
// files already committed. Existing files are never overwritten.
// Record the result using ExportID, then acknowledge it with CompletePendingExport.
func Export(d *DualDraft, o ExportOptions) (*ExportResult, error) {
	if d == nil {
		return nil, errors.New("dual: nil draft")
	}
	if o.OutputRootDir == "" {
		return nil, errors.New("dual: output root directory is required")
	}
	if len(d.Template) == 0 {
		return nil, errors.New("dual: company template is required for export")
	}
	if d.hasPrivacy {
		(&Generator{}).Recheck(d) // re-validate user edits before writing
	}
	if d.Blocking() && !o.AllowBlocking {
		return nil, ErrBlocked
	}
	now := time.Now
	if o.Now != nil {
		now = o.Now
	}
	pName, err := ExpandPattern(DefaultPersonalPattern, d.Date, d.Author)
	if err != nil {
		return nil, err
	}
	cName, err := ExpandPattern(DefaultCompanyPattern, d.Date, d.Author)
	if err != nil {
		return nil, err
	}
	root, err := filepath.Abs(o.OutputRootDir)
	if err != nil {
		return nil, err
	}
	date := d.Date.Format(time.DateOnly)
	dir := domain.ReportDir(root, domain.CompanyFolder, date)
	res := &ExportResult{Dir: dir, ExportID: rand.Text(), WorkDate: date, GeneratedAt: now().UTC()}

	// Build and validate every payload before touching the destination.
	san := xlsx.DefaultSanitize()
	if o.Sanitize != nil {
		san = *o.Sanitize
	}
	patch, err := xlsx.Patch(d.Template, d.Mapping, companyData(d), xlsx.PatchOptions{Measurer: o.Measurer, Sanitize: san})
	if err != nil {
		return nil, err
	}
	res.XlsxWarnings = patch.Warnings
	md := []byte(strings.ReplaceAll(d.PersonalMarkdown, "\r\n", "\n"))
	if len(strings.TrimSpace(string(md))) == 0 {
		return nil, errors.New("dual: personal markdown is empty")
	}

	policy := o.OnExists
	if policy == "" {
		policy = xlsx.OnExistsSuffix
	}
	jsonName := strings.TrimSuffix(cName, filepath.Ext(cName)) + ".json"
	base := []string{filepath.Join(domain.ReportDir(root, domain.PersonalFolder, date), pName), filepath.Join(dir, cName),
		filepath.Join(domain.ReportDir(root, domain.RecordFolder, date), jsonName)}

	for n := 1; n < 1000; n++ {
		final := []string{xlsx.Candidate(base[0], n), xlsx.Candidate(base[1], n), xlsx.Candidate(base[2], n)}
		free := true
		for _, p := range final {
			if _, err := os.Lstat(p); err == nil {
				free = false
			} else if !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
		}
		if !free {
			if policy == xlsx.OnExistsFail {
				return nil, fmt.Errorf("%w: %s", xlsx.ErrExists, dir)
			}
			continue
		}
		sc := CompanySidecar{
			Schema: SidecarSchema, Date: res.WorkDate, Author: d.Author,
			PersonalFile: filepath.Base(final[0]), PersonalSHA256: sum(md), ExportID: res.ExportID, ExportIndex: n,
			CompanyFile: filepath.Base(final[1]), CompanySHA256: sum(patch.Data),
			ColumnDMode: d.Mapping.ColumnDMode, Report: d.Company, GeneratedAt: res.GeneratedAt,
		}
		scData, err := json.MarshalIndent(sc, "", "  ")
		if err != nil {
			return nil, err
		}
		res.PersonalPath, res.CompanyPath, res.SidecarPath = final[0], final[1], final[2]
		res.PersonalSHA256, res.CompanySHA256, res.SidecarSHA256 = sc.PersonalSHA256, sc.CompanySHA256, sum(scData)
		err = publishExport(root, *res, [][]byte{md, patch.Data, scData})
		if err == xlsx.ErrExists && policy != xlsx.OnExistsFail {
			continue
		}
		if err != nil {
			return nil, err
		}
		return res, nil
	}
	return nil, fmt.Errorf("dual: no free file names in %s", dir)
}

func companyData(d *DualDraft) xlsx.ReportData {
	conv := func(rows []ai.ReportRow) []xlsx.Row {
		var out []xlsx.Row
		for _, r := range rows {
			out = append(out, xlsx.Row{
				xlsx.FieldCategory: r.Category, xlsx.FieldProject: r.Project, xlsx.FieldTask: r.Task,
				xlsx.FieldColumnD: r.ColumnD, xlsx.FieldNote: r.Note,
			})
		}
		return out
	}
	return xlsx.ReportData{
		Date: d.Date, Author: d.Author, Misc: d.Company.Misc,
		Tables: map[string][]xlsx.Row{
			xlsx.TableToday: conv(d.Company.Today), xlsx.TableTomorrow: conv(d.Company.Tomorrow), xlsx.TableIssues: conv(d.Company.Issues),
		},
	}
}

// PersonalFileName returns the default personal file name for a date.
func PersonalFileName(date time.Time) string { return date.Format(time.DateOnly) + ".md" }
