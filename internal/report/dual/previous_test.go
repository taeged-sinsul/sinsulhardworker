package dual

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sinsulhardworker/internal/ai"
	"sinsulhardworker/internal/report/markdown"
)

func TestPrivacyAcrossExports(t *testing.T) {
	for _, mode := range []string{"offline", "fallback", "custom"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			in := baseInput(t, root)
			in.LongTerm = []markdown.LongTermTask{{Title: "~ secretLongTerm", NextAction: "secretFollowUp"}}
			in.RawNotes = "visible\n---private---\n## 3. nested\n- [ ] secretBlock\n---end---\n~ parent\n    secretChild"
			in.Items = []ai.WorkItem{{Title: "publicTask", Status: "pending", Note: "~ private\n   secretNote"}}
			in.Overtime.Note = "secretOvertime"
			if mode == "custom" {
				in.PersonalTemplate = "{{heading}}\n## 2. tasks\n{{section:2}}\n{{section:4}}\n{{overtime}}\n---private---\nsecretTemplate\n---end---"
			}
			g := Generator{}
			if mode == "fallback" {
				g.FallbackOffline = true
				g.Extractor.Client = &ai.Mock{Respond: func(ai.Request) (string, error) { return "", errors.New("offline") }}
			}
			d, err := g.Generate(t.Context(), in)
			must(t, err)
			if d.PersonalSource != "offline" {
				t.Fatal(d.PersonalSource)
			}
			for _, token := range []string{ai.WithheldHeading, "secretOvertime", "secretChild", "secretBlock", "secretNote", "secretLongTerm", "secretFollowUp"} {
				if !strings.Contains(d.PersonalMarkdown, token) {
					t.Fatal(d.PersonalMarkdown)
				}
			}
			_, err = Export(d, ExportOptions{OutputRootDir: root})
			must(t, err)
			in.LongTerm = nil
			in.Overtime = nil
			in.RawNotes = "~ secretToday"
			in.Items = nil
			in.PersonalTemplate = ""
			for range 2 {
				in.Date = in.Date.AddDate(0, 0, 1)
				mock := &ai.Mock{Respond: func(r ai.Request) (string, error) {
					if r.SchemaName == "company_daily_report" {
						return `{"today":[],"tomorrow":[],"issues":[],"misc":[]}`, nil
					}
					return `{"markdown":"# journal\n## 3. next\n- [ ] publicTask","day_number":1,"overtime_month_total_minutes":90}`, nil
				}}
				g.Extractor.Client = mock
				d, err = g.Generate(t.Context(), in)
				must(t, err)
				if d.PersonalSource != "ai" || len(d.CarryOver) != 1 || d.CarryOver[0].Text != "publicTask" || d.Overtime.ConfirmedTotal() != 90 || !strings.Contains(d.PersonalMarkdown, "secretOvertime") {
					t.Fatalf("%+v\n%s", d.CarryOver, d.PersonalMarkdown)
				}
				for _, c := range mock.Calls() {
					if strings.Contains(c.Prompt, "secret") {
						t.Fatal(c.Prompt)
					}
					if c.SchemaName == "personal_journal" && (!strings.Contains(c.Prompt, "publicTask") || !strings.Contains(c.Prompt, "90")) {
						t.Fatal(c.Prompt)
					}
				}
				_, err = Export(d, ExportOptions{OutputRootDir: root})
				must(t, err)
			}
		})
	}
}

func TestContextualCarry(t *testing.T) {
	for _, secret := range []string{
		"---private---\n- [ ] secret\n---end---",
		"- [ ] ---private---\n- [ ] secret\n- ---end---",
		"- [ ] ~ parent\n  - [ ] secret",
		ai.WithheldHeading + "\n### nested\n## 3. next\n- [ ] secret",
		"- ---private---\n- [ ] secret",
	} {
		in := Input{Date: time.Now(), PreviousJournal: "## 3. next\n- [ ] public\n" + secret, PreviousSidecar: &CompanySidecar{Report: ai.CompanyReport{Tomorrow: []ai.ReportRow{{Task: "~ secret"}, {Task: "secret"}, {Task: "public", Note: "---private---\nsecret"}, {Task: "safe"}}}}}
		d, err := (&Generator{}).Generate(t.Context(), in)
		must(t, err)
		if len(d.CarryOver) != 1 || len(d.CarryCandidates) != 1 || d.CarryCandidates[0].Task != "safe" || strings.Contains(d.PersonalMarkdown, "secret") {
			t.Fatal(secret, d.CarryOver, d.CarryCandidates)
		}
	}
}

func TestFixedCompanyNamePairsWithJournal(t *testing.T) {
	root := t.TempDir()
	in := baseInput(t, root)
	d, err := (&Generator{}).Generate(t.Context(), in)
	must(t, err)
	for i := 1; i <= 2; i++ {
		r, err := Export(d, ExportOptions{OutputRootDir: root})
		must(t, err)
		if !strings.HasPrefix(filepath.Base(r.CompanyPath), "일일업무보고_"+in.Author+"_"+in.Date.Format("060102")) {
			t.Fatal("unexpected company name", r.CompanyPath)
		}
		pair, err := resolvePrevious(root, in.Author, in.Date.AddDate(0, 0, 1))
		must(t, err)
		if pair.index != i || pair.path != r.SidecarPath {
			t.Fatalf("missing export %d: %+v", i, pair)
		}
	}
}

// Files saved under earlier naming rules still carry over, and a new save
// of the same day takes the next number under the current rule.
func TestEarlierCompanyNamesPair(t *testing.T) {
	for _, c := range []struct{ author, stem string }{{"작성자", "작성자_261216"}, {"작성자", "일일업무보고_작성자_261216"}, {"", "일일업무보고_261216"}, {"", "일일업무보고__261216"}} {
		root := t.TempDir()
		in := baseInput(t, root)
		in.Author = c.author
		d, err := (&Generator{}).Generate(t.Context(), in)
		must(t, err)
		r, err := Export(d, ExportOptions{OutputRootDir: root})
		must(t, err)
		var sc CompanySidecar
		b, err := os.ReadFile(r.SidecarPath)
		must(t, err)
		must(t, json.Unmarshal(b, &sc))
		sc.CompanyFile = c.stem + ".xlsx"
		b, err = json.Marshal(sc)
		must(t, err)
		must(t, os.Remove(r.SidecarPath))
		record := filepath.Join(filepath.Dir(r.SidecarPath), c.stem+".json")
		write(t, record, string(b))
		must(t, os.Rename(r.CompanyPath, filepath.Join(r.Dir, sc.CompanyFile)))
		pair, err := resolvePrevious(root, in.Author, in.Date.AddDate(0, 0, 1))
		must(t, err)
		if pair.path != record {
			t.Fatalf("%s: %+v", c.stem, pair)
		}
		r, err = Export(d, ExportOptions{OutputRootDir: root})
		must(t, err)
		want := "일일업무보고_작성자_261216_2.xlsx"
		if c.author == "" {
			want = "일일업무보고_261216_2.xlsx"
		}
		if filepath.Base(r.CompanyPath) != want || filepath.Base(r.PersonalPath) != "2026-12-16_2.md" {
			t.Fatal(c.stem, r.CompanyPath, r.PersonalPath)
		}
	}
}

func TestPairRanking(t *testing.T) {
	root := t.TempDir()
	in := baseInput(t, root)
	d, err := (&Generator{}).Generate(t.Context(), in)
	must(t, err)
	before := in.Date.AddDate(0, 0, 1)
	var exports []*ExportResult
	assertPair := func(n int) {
		t.Helper()
		p, err := resolvePrevious(root, in.Author, before)
		must(t, err)
		if p.index != n || p.journal.Path != exports[n-1].PersonalPath || p.path != exports[n-1].SidecarPath {
			t.Fatalf("want %d got %+v", n, p)
		}
	}
	for n := 1; n <= 12; n++ {
		d.PersonalMarkdown = fmt.Sprintf("## 3. next\n- [ ] item%d", n)
		d.Company.Tomorrow = []ai.ReportRow{{Task: fmt.Sprintf("company%d", n)}}
		res, err := Export(d, ExportOptions{OutputRootDir: root, Now: func() time.Time { return in.Date }})
		must(t, err)
		exports = append(exports, res)
		if n == 2 || n >= 10 {
			assertPair(n)
		}
	}
	journals, err := markdown.ScanJournals(root)
	must(t, err)
	if len(journals) != 1 || journals[0].Path != exports[11].PersonalPath {
		t.Fatal(journals)
	}
	must(t, os.Remove(exports[11].SidecarPath))
	assertPair(11)
	write(t, exports[10].CompanyPath, "corrupt")
	assertPair(10)
	write(t, exports[9].PersonalPath, "modified")
	assertPair(9)
	write(t, exports[8].SidecarPath, "{")
	assertPair(8)
	change := func(n int, f func(*CompanySidecar)) {
		path := exports[n-1].SidecarPath
		b, err := os.ReadFile(path)
		must(t, err)
		var sc CompanySidecar
		must(t, json.Unmarshal(b, &sc))
		f(&sc)
		b, err = json.Marshal(sc)
		must(t, err)
		write(t, path, string(b))
	}
	change(8, func(sc *CompanySidecar) { sc.Author = "other" })
	assertPair(7)
	change(7, func(sc *CompanySidecar) { sc.Date = "2026-12-01" })
	assertPair(6)
	change(4, func(sc *CompanySidecar) { sc.GeneratedAt = sc.GeneratedAt.Add(time.Minute) })
	assertPair(4)
	in.Date = before
	in.PreviousJournal = "## 3. next\n- [ ] explicit"
	in.PreviousSidecar = &CompanySidecar{Report: ai.CompanyReport{Tomorrow: []ai.ReportRow{{Task: "override"}}}}
	d, err = (&Generator{}).Generate(t.Context(), in)
	must(t, err)
	if d.CarryOver[0].Text != "explicit" || d.CarryCandidates[0].Task != "override" {
		t.Fatal(d)
	}
}

func TestStandaloneFallback(t *testing.T) {
	for _, sub := range []string{"", "2026-12"} {
		root := t.TempDir()
		for _, n := range []int{2, 9, 10} {
			write(t, filepath.Join(root, sub, fmt.Sprintf("2026-12-15_%d.md", n)), prevJournal)
		}
		p, err := resolvePrevious(root, "", time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC))
		must(t, err)
		if p.index != 10 || p.sidecar != nil {
			t.Fatal(p)
		}
	}
}

// After a login on another PC the month folder holds the downloaded journal
// and workbook, without the sidecar that a local export has.
func TestCarryFromRestoredReports(t *testing.T) {
	root := t.TempDir()
	in := baseInput(t, root)
	day := in.Date.AddDate(0, 0, -1)
	dir := filepath.Join(root, day.Format("2006-01"))
	must(t, os.MkdirAll(dir, 0o755))
	must(t, os.WriteFile(filepath.Join(dir, day.Format(time.DateOnly)+".md"), []byte("# journal\n## 5. 업무 상태 및 다음 액션\n### 5.2. 현재 진행 중\n- [ ] restoredTask\n"), 0o600))
	must(t, os.WriteFile(filepath.Join(dir, "report_"+day.Format("060102")+".xlsx"), []byte("workbook"), 0o600))
	missing := func(last time.Time) string {
		t.Helper()
		in.LastReportDate = last.Format(time.DateOnly)
		d, err := (&Generator{}).Generate(t.Context(), in)
		must(t, err)
		if len(d.CarryOver) != 1 || d.CarryOver[0].Text != "restoredTask" {
			t.Fatal(d.CarryOver)
		}
		for _, w := range d.Warnings {
			if w.Code == "previous_missing" {
				return w.Message
			}
		}
		return ""
	}
	if w := missing(day); w != "" {
		t.Fatal(w)
	}
	// History lists a later report whose file is not on this PC.
	in.Date = in.Date.AddDate(0, 0, 1)
	if w := missing(in.Date.AddDate(0, 0, -1)); !strings.HasSuffix(w, day.Format(time.DateOnly)) {
		t.Fatal(w)
	}
}
