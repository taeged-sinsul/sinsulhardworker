package dual

import (
	"archive/zip"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sinsulhardworker/internal/ai"
	"sinsulhardworker/internal/report/markdown"
)

func makeZip(t *testing.T, files map[string]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "journals.zip")
	f, err := os.Create(path)
	must(t, err)
	z := zip.NewWriter(f)
	for name, body := range files {
		w, err := z.Create(name)
		must(t, err)
		_, err = w.Write([]byte(body))
		must(t, err)
	}
	must(t, z.Close())
	must(t, f.Close())
	return path
}

func TestImportJournals(t *testing.T) {
	root := filepath.Join(t.TempDir(), "reports")
	src := makeZip(t, map[string]string{
		"2026-12/2026-12-14.md": "\xef\xbb\xbf# a\r\n", "../../2026-12-15.md": "# b\n", "2026-12/readme.md": "x", "2026-12-16.txt": "x", "2026-13-01.md": "x",
	})
	first, err := ImportJournals(root, src)
	must(t, err)
	if len(first.Imported) != 2 || len(first.Skipped) != 0 {
		t.Fatalf("%+v", first)
	}
	b, err := os.ReadFile(filepath.Join(root, "개인일지", "2026-12", "2026-12-14.md"))
	must(t, err)
	if string(b) != "# a\n" {
		t.Fatalf("%q", b)
	}
	again, err := ImportJournals(root, src)
	must(t, err)
	if len(again.Imported) != 2 || again.Imported[0].ExportID != first.Imported[0].ExportID || !again.Imported[1].GeneratedAt.Equal(first.Imported[1].GeneratedAt) {
		t.Fatalf("%+v", again)
	}
	entries, err := os.ReadDir(filepath.Join(root, "개인일지", "2026-12"))
	must(t, err)
	if len(entries) != 2 {
		t.Fatal(entries)
	}
	// Neither an edited import nor an app export is replaced.
	write(t, filepath.Join(root, "개인일지", "2026-12", "2026-12-14.md"), "edited")
	write(t, filepath.Join(root, "261217_업무일지", "2026-12-17.md"), "app")
	res, err := ImportJournals(root, makeZip(t, map[string]string{"2026-12-14.md": "# a\n", "2026-12-17.md": "# c\n"}))
	must(t, err)
	if len(res.Imported) != 0 || strings.Join(res.Skipped, ",") != "2026-12-14,2026-12-17" {
		t.Fatalf("%+v", res)
	}
	if _, err = ImportJournals(root, makeZip(t, map[string]string{"a.txt": "x"})); !errors.Is(err, ErrNoJournals) {
		t.Fatal(err)
	}
	if _, err = ImportJournals(root, makeZip(t, map[string]string{"a/2026-12-20.md": "1", "b/2026-12-20.md": "2"})); err == nil {
		t.Fatal("ambiguous date accepted")
	}
}

// A hand-written journal newer than the last export is the one to continue.
func TestLatestJournalWins(t *testing.T) {
	root := t.TempDir()
	seedPrevious(t, root)
	before := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	newer := filepath.Join(root, "2026-12", "2026-12-18.md")
	write(t, newer, "## 3. 내일 할 일\n- [ ] 새 업무")
	p, err := resolvePrevious(root, "작성자", before)
	must(t, err)
	if p.journal.Path != newer || p.sidecar != nil {
		t.Fatalf("%+v", p)
	}
	p, err = resolvePrevious(root, "작성자", before.AddDate(0, 0, -2))
	must(t, err)
	if p.sidecar == nil {
		t.Fatal("same history without the newer journal lost its export")
	}
}

func TestEditedExportStillCarries(t *testing.T) {
	root := t.TempDir()
	in := baseInput(t, root)
	d, err := (&Generator{}).Generate(t.Context(), in)
	must(t, err)
	r, err := Export(d, ExportOptions{OutputRootDir: root})
	must(t, err)
	write(t, r.PersonalPath, "## 3. 내일 할 일\n- [ ] 직접 고친 업무")
	in.Date = in.Date.AddDate(0, 0, 1)
	in.RawNotes, in.Items, in.Overtime = "메모", nil, nil
	d, err = (&Generator{}).Generate(t.Context(), in)
	must(t, err)
	if len(d.CarryOver) != 1 || d.CarryOver[0].Text != "직접 고친 업무" || len(d.CarryCandidates) != 0 {
		t.Fatalf("%+v", d.CarryOver)
	}
}

func TestAIDraftKeepsCarriedWork(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "2026-12", "2026-12-15.md"), "# 일지\n\n## 5. 업무 상태 및 다음 액션\n\n### 5.2. 현재 진행 중\n\n- [ ] 화면 개선\n\n### 5.5. 장기 업무 추적 목록\n\n- [ ] **[장기]** 현장용 앱 준비\n  - 시안 작성\n- [ ] **[장기][개인]** 비밀통장 발급\n  - 비밀지점 방문\n")
	in := baseInput(t, root)
	in.RawNotes, in.Items, in.Overtime = "화면 개선 완료", nil, nil
	in.PersonalTemplate = "## 5. 업무 상태\n### 5.1. 오늘 완료한 업무\n### 5.5. 장기 업무 추적 목록\n"
	mock := &ai.Mock{Respond: func(r ai.Request) (string, error) {
		if r.SchemaName == "company_daily_report" {
			return `{"today":[],"tomorrow":[],"issues":[],"misc":[]}`, nil
		}
		return `{"markdown":"# 일지\n\n## 5. 업무 상태\n\n### 5.1. 오늘 완료한 업무\n\n- [O] 화면 개선\n\n### 5.5. 장기 업무 추적 목록\n\n- 없음\n","day_number":16,"overtime_month_total_minutes":0}`, nil
	}}
	d, err := (&Generator{Extractor: ai.Extractor{Client: mock}}).Generate(t.Context(), in)
	must(t, err)
	for _, c := range mock.Calls() {
		if strings.Contains(c.Prompt, "비밀") {
			t.Fatal(c.Prompt)
		}
	}
	if strings.Count(d.PersonalMarkdown, "화면 개선") != 1 || !strings.Contains(d.PersonalMarkdown, "시안 작성") || !strings.Contains(d.PersonalMarkdown, "비밀지점 방문") {
		t.Fatal(d.PersonalMarkdown)
	}
	restored := false
	for _, w := range d.Warnings {
		restored = restored || w.Code == "carry_restored" && strings.HasPrefix(w.Message, "1 ")
	}
	if !restored || len(markdown.ParseCarryOver(d.PersonalMarkdown)) != 2 {
		t.Fatal(d.Warnings, d.PersonalMarkdown)
	}
	// Without AI the same template must not lose the work either.
	d, err = (&Generator{}).Generate(t.Context(), in)
	must(t, err)
	if !strings.Contains(d.PersonalMarkdown, "시안 작성") || !strings.Contains(d.PersonalMarkdown, "비밀지점 방문") || strings.Contains(d.PersonalMarkdown, "[ ] 화면 개선") {
		t.Fatal(d.PersonalMarkdown)
	}
}
