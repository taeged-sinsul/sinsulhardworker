package dual

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"sinsulhardworker/internal/ai"
)

// SidecarSchema identifies company-report sidecar JSON files.
const SidecarSchema = "sinsulhardworker.company-report/v1"

// CompanySidecar is written next to the company .xlsx so the next day's run
// can offer yesterday's "tomorrow" rows as carry-forward candidates.
type CompanySidecar struct {
	Schema        string           `json:"schema"`
	Date          string           `json:"date"` // YYYY-MM-DD
	Author        string           `json:"author"`
	CompanyFile   string           `json:"companyFile"`
	CompanySHA256 string           `json:"companySha256"`
	ColumnDMode   string           `json:"columnDMode"`
	Report        ai.CompanyReport `json:"report"`
	GeneratedAt   time.Time        `json:"generatedAt"`
}

var reDatedDir = regexp.MustCompile(`^(\d{6})(?:_.*)?$`)

// FindLatestSidecar returns the newest sidecar dated strictly before
// beforeDate found in {root}/{yymmdd}_*/ folders, or nil when none exists.
func FindLatestSidecar(root string, beforeDate time.Time) (*CompanySidecar, string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, "", nil
		}
		return nil, "", err
	}
	type cand struct {
		date time.Time
		dir  string
	}
	var dirs []cand
	y, mo, d := beforeDate.Date()
	cut := time.Date(y, mo, d, 0, 0, 0, 0, time.UTC)
	for _, e := range entries {
		m := reDatedDir.FindStringSubmatch(e.Name())
		if !e.IsDir() || m == nil {
			continue
		}
		t, err := time.ParseInLocation("060102", m[1], time.UTC)
		if err != nil || !t.Before(cut) {
			continue
		}
		dirs = append(dirs, cand{t, filepath.Join(root, e.Name())})
	}
	sort.Slice(dirs, func(i, j int) bool { return dirs[i].date.After(dirs[j].date) })
	for _, c := range dirs {
		files, _ := filepath.Glob(filepath.Join(c.dir, "*.json"))
		sort.Sort(sort.Reverse(sort.StringSlice(files)))
		for _, f := range files {
			if strings.HasPrefix(filepath.Base(f), ".~") {
				continue
			}
			b, err := os.ReadFile(f)
			if err != nil {
				continue
			}
			var sc CompanySidecar
			if json.Unmarshal(b, &sc) == nil && sc.Schema == SidecarSchema {
				return &sc, f, nil
			}
		}
	}
	return nil, "", nil
}
