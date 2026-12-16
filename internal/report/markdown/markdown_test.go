package markdown

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func day(s string) time.Time {
	t, err := time.ParseInLocation(time.DateOnly, s, time.Local)
	if err != nil {
		panic(err)
	}
	return t
}

func TestComputeDayNumber(t *testing.T) {
	cases := []struct {
		hire, target string
		mode         DayCountMode
		want         int
	}{
		{"2026-12-01", "2026-12-01", DayCountCalendar, 1},
		{"2026-12-01", "2026-12-16", DayCountCalendar, 16},
		{"2026-11-30", "2027-01-02", DayCountCalendar, 34},
		{"2024-02-28", "2024-03-01", DayCountCalendar, 3},  // leap year
		{"2026-12-01", "2026-12-16", DayCountBusiness, 12}, // Tue..Wed two weeks later
		{"2026-12-04", "2026-12-06", DayCountBusiness, 1},  // Fri hire, Sunday target
		{"2026-12-01", "2026-12-16", "", 16},
	}
	for _, c := range cases {
		got, err := ComputeDayNumber(day(c.hire), day(c.target), c.mode)
		if err != nil || got != c.want {
			t.Errorf("%s->%s %s: got %d %v want %d", c.hire, c.target, c.mode, got, err, c.want)
		}
	}
	got, _ := ComputeDayNumber(day("2026-12-01"), day("2026-12-16"), DayCountBusiness, day("2026-12-03"), day("2026-12-06"))
	if got != 11 {
		t.Errorf("business with holidays = %d", got)
	}
	if _, err := ComputeDayNumber(day("2026-12-02"), day("2026-12-01"), DayCountCalendar); err == nil {
		t.Error("expected error for target before hire")
	}
	if _, err := ComputeDayNumber(day("2026-12-01"), day("2026-12-02"), "lunar"); err == nil {
		t.Error("expected error for unknown mode")
	}
	for d, w := range map[string]string{"2026-12-14": "월", "2026-12-16": "수", "2026-12-20": "일"} {
		if KoreanWeekday(day(d)) != w {
			t.Errorf("%s weekday %s", d, KoreanWeekday(day(d)))
		}
	}
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFindLatestJournalAcrossLayouts(t *testing.T) {
	root := t.TempDir()
	if _, err := FindLatestJournal(root, day("2026-12-16")); !errors.Is(err, ErrNoJournal) {
		t.Fatal(err)
	}
	if _, err := FindLatestJournal(filepath.Join(root, "missing"), day("2026-12-16")); !errors.Is(err, ErrNoJournal) {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "2026-11", "2026-11-27.md"), "nov")
	write(t, filepath.Join(root, "2026-11", "notes.txt"), "ignored")
	write(t, filepath.Join(root, "261130_업무일지", "2026-11-30.md"), "mon")
	write(t, filepath.Join(root, "261130_업무일지", "scratch.md"), "other")
	write(t, filepath.Join(root, "261130_업무일지", "일일업무보고_작성자_261130.xlsx"), "x")
	write(t, filepath.Join(root, "261216_업무일지", "2026-12-16.md"), "today")
	write(t, filepath.Join(root, "999999_업무일지", "x.md"), "invalid date")
	write(t, filepath.Join(root, "2026-12-01.md"), "flat")

	j, err := FindLatestJournal(root, day("2026-12-16"))
	if err != nil || filepath.Base(j.Path) != "2026-12-01.md" || j.Layout != LayoutFlat {
		t.Fatalf("%+v %v", j, err)
	}
	j, err = FindLatestJournal(root, day("2026-12-01"))
	if err != nil || filepath.Base(j.Path) != "2026-11-30.md" || j.Layout != LayoutDailyFolder {
		t.Fatalf("%+v %v", j, err)
	}
	j, err = FindLatestJournal(root, day("2026-11-30"))
	if err != nil || j.Layout != LayoutMonthFolder || j.Date.Format(time.DateOnly) != "2026-11-27" {
		t.Fatalf("%+v %v", j, err)
	}
	j, err = FindLatestJournal(root, time.Date(2027, 1, 5, 23, 0, 0, 0, time.Local))
	if err != nil || filepath.Base(j.Path) != "2026-12-16.md" {
		t.Fatalf("%+v %v", j, err)
	}
}

const prevNovember = `# 2026-11-30 (월) 업무일지 · Day 30

## 1. 오늘 한 일

- [O] 견적 검토
- [ ] 회의록 공유
  - 참석자 확인

## 2. 진행 중 / 미완료

- [ ] 테스트 자동화

## 3. 내일 할 일

- [ ] 배포 준비
- [ ] 회의록 공유

## 7. 초과근무

- 기준월: 2026-11
- 이월: 2026-10 확정 합계 45분 (0시간 45분) · 참조: 2026-10-31.md

| 날짜 | 정규퇴근 | 실제퇴근 | 제외(분) | 인정(분) | 비고 |
| --- | --- | --- | --- | --- | --- |
| 2026-11-27 | 18:00 | 20:30 | 30 | 120 |  |
| 2026-11-28 | 18:00 | 19:?? | 0 | 60? | 미확정 |
| 2026-11-30 | 18:00 | 01:15 | 15 | 420 |  |

- 이번 달 확정 합계: 540분 (9시간 0분)
`

func TestOvertimeParseAndMonthRollover(t *testing.T) {
	l := ParseOvertimeLedger(prevNovember)
	if l.Month != "2026-11" || len(l.Rows) != 3 || l.Carry == nil || l.Carry.ConfirmedMinutes != 45 || l.Carry.LastFile != "2026-10-31.md" {
		t.Fatalf("%+v %+v", l, l.Carry)
	}
	if !l.Rows[1].Uncertain || l.Rows[0].Uncertain || l.ConfirmedTotal() != 540 || l.UncertainCount() != 1 {
		t.Fatalf("rows %+v total %d", l.Rows, l.ConfirmedTotal())
	}
	if m, _ := ConfirmedMinutes("18:00", "01:15", 15); m != 420 {
		t.Fatalf("past-midnight minutes = %d", m)
	}

	// Same month: everything carried forward, including the old carry.
	same, rolled := l.Advance(day("2026-11-30").AddDate(0, 0, 0), "2026-11-30.md")
	if rolled || len(same.Rows) != 3 || same.Carry == nil || same.Carry.Month != "2026-10" {
		t.Fatalf("same month: %+v", same)
	}

	// Rollover into December after days off: detail rows reset, total carried.
	dec, rolled := l.Advance(day("2026-12-02"), "2026-11-30.md")
	if !rolled || dec.Month != "2026-12" || len(dec.Rows) != 0 || dec.Carry.Month != "2026-11" || dec.Carry.ConfirmedMinutes != 540 || dec.Carry.LastFile != "2026-11-30.md" {
		t.Fatalf("rollover: %+v %+v", dec, dec.Carry)
	}
	if !strings.Contains(dec.RolloverSummary(), "2026-11 확정 초과근무 9시간 0분 이월") {
		t.Fatal(dec.RolloverSummary())
	}
	if err := dec.Upsert(OvertimeRow{Date: "2026-12-02", ScheduledEnd: "18:00", ActualEnd: "19:45", ExcludedMinutes: 15}); err != nil {
		t.Fatal(err)
	}
	if err := dec.Upsert(OvertimeRow{Date: "2026-12-01", ScheduledEnd: "18:00", ActualEnd: "?", Uncertain: true, ConfirmedMinutes: 30}); err != nil {
		t.Fatal(err)
	}
	if dec.Rows[0].Date != "2026-12-01" || dec.ConfirmedTotal() != 90 {
		t.Fatalf("%+v", dec.Rows)
	}
	if err := dec.VerifyTotal(120); err == nil {
		t.Fatal("expected mismatch: uncertain minutes must not count")
	} else {
		var mm *OvertimeMismatch
		if !errors.As(err, &mm) || mm.Expected != 90 {
			t.Fatal(err)
		}
	}
	if dec.VerifyTotal(90) != nil {
		t.Fatal("expected match")
	}

	// Round trip through Markdown keeps the ledger intact.
	back := ParseOvertimeLedger("## 7. 초과근무\n\n" + dec.Render())
	if back.Month != "2026-12" || len(back.Rows) != 2 || !back.Rows[0].Uncertain || back.ConfirmedTotal() != 90 || back.Carry.ConfirmedMinutes != 540 || back.Carry.LastFile != "2026-11-30.md" {
		t.Fatalf("round trip %+v %+v", back, back.Carry)
	}
	// A January jump with a December ledger that never had rows still carries 0.
	jan, rolled := OvertimeLedger{Month: "2026-12"}.Advance(day("2027-01-04"), "2026-12-31.md")
	if !rolled || jan.Carry.ConfirmedMinutes != 0 || jan.Carry.Month != "2026-12" {
		t.Fatalf("%+v", jan.Carry)
	}
}

func TestParseJournalCarryOver(t *testing.T) {
	p := ParseJournal(prevNovember)
	if len(p.Done) != 2 || !p.Done[0].Done || p.Done[1].Done || len(p.Done[1].Children) != 1 {
		t.Fatalf("%+v", p.Done)
	}
	carry := p.CarryOver()
	var got []string
	for _, c := range carry {
		got = append(got, c.Text)
	}
	if strings.Join(got, ",") != "회의록 공유,테스트 자동화,배포 준비" {
		t.Fatal(got)
	}
}

func TestRenderSevenSectionsAndTemplate(t *testing.T) {
	ledger, _ := ParseOvertimeLedger(prevNovember).Advance(day("2026-12-01"), "2026-11-30.md")
	j := BuildJournal(JournalData{
		Date: day("2026-12-01"), DayNumber: 31,
		Done:     []ChecklistItem{{Text: "배포 준비", Children: []string{"체크리스트 갱신"}}},
		Pending:  []ChecklistItem{{Text: "테스트 자동화", Done: true}},
		Tomorrow: []ChecklistItem{{Text: "회의록 공유"}},
		Issues:   []string{"빌드 서버 느림"},
		LongTerm: []LongTermTask{{Title: "문서 체계 개편", StartDate: "2026-11-01", DueDate: "2027-01-31", Status: "초안"}, {Title: "교육 자료"}},
		Overtime: ledger,
	})
	md := Render(j)
	for _, want := range []string{
		"# 2026-12-01 (화) 업무일지 · Day 31",
		"> 월 전환: 2026-11",
		"## 1. 오늘 한 일\n\n- [O] 배포 준비\n  - 체크리스트 갱신\n",
		"## 2. 진행 중 / 미완료\n\n- [ ] 테스트 자동화\n",
		"## 3. 내일 할 일\n\n- [ ] 회의록 공유\n",
		"### 5.1 문서 체계 개편\n\n- 기간: 2026-11-01 ~ 2027-01-31\n- 현재 상태: 초안\n",
		"### 5.2 교육 자료\n\n- (없음)\n",
		"## 6. 회고\n\n- (없음)\n",
		"## 7. 초과근무\n\n- 기준월: 2026-12\n- 이월: 2026-11 확정 합계 540분",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q in:\n%s", want, md)
		}
	}
	if strings.Count(md, "\n## ") != 7 || strings.Contains(md, "  - [") {
		t.Errorf("layout broken:\n%s", md)
	}
	// Parsing our own output round-trips the checklists.
	p := ParseJournal(md)
	if len(p.Done) != 1 || len(p.Pending) != 1 || p.Overtime.Carry == nil {
		t.Fatalf("%+v", p)
	}

	tmpl := "---\ntags: [journal]\n---\n{{heading}}\n\n## 오늘\n{{section:1}}\n\n## 장기\n{{section:5.1}}\n\n## OT\n{{overtime}}\n{{unknown}} {{yymmdd}} {{weekday}} Day {{day}}"
	out := ApplyTemplate(tmpl, j)
	for _, want := range []string{"---\ntags: [journal]\n---\n# 2026-12-01 (화)", "## 오늘\n- [O] 배포 준비", "- 현재 상태: 초안", "## OT\n- 기준월: 2026-12", "{{unknown}} 261201 화 Day 31"} {
		if !strings.Contains(out, want) {
			t.Errorf("template output missing %q:\n%s", want, out)
		}
	}
}

func TestReplaceSection(t *testing.T) {
	md := "# t\n\n## 6. 회고\n\nok\n\n## 7. 초과근무\n\nAI wrong total 999분\n\n### 7.1 detail\nx\n"
	out := ReplaceSection(md, "7", "초과근무", "- 이번 달 확정 합계: 90분")
	if strings.Contains(out, "999") || strings.Contains(out, "7.1") || !strings.Contains(out, "## 6. 회고\n\nok") || !strings.HasSuffix(out, "- 이번 달 확정 합계: 90분\n") {
		t.Fatalf("%q", out)
	}
	md2 := "# t\n\n## 7. OT\nold\n\n## 8. extra\nkeep\n"
	if out := ReplaceSection(md2, "7", "", "new"); !strings.Contains(out, "## 7. OT\n\nnew\n\n## 8. extra\nkeep") {
		t.Fatalf("%q", out)
	}
	if out := ReplaceSection("# t", "7", "초과근무", "body"); !strings.HasSuffix(out, "## 7. 초과근무\n\nbody\n") {
		t.Fatalf("%q", out)
	}
}
