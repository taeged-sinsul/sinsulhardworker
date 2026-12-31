package markdown

import (
	"slices"
	"strings"
	"testing"
)

const handJournal = `# [2026-12-16] 일일 업무 일지 (Day 12)

## 1. 오늘의 주요 업무 (Today's Tasks)

- **문서 정리:** 초안 작성

## 2. 회의 및 미팅 내용 (Meetings)

### 2.1. 2차 보고 (예정)

- 안건 공유

## 5. 업무 상태 및 다음 액션 (Status & Next Actions)

### 5.1. 오늘 완료한 업무

- [O] **[완료]** 초안 작성

### 5.2. 현재 진행 중

- [ ] **[진행중]** 화면 개선

### 5.3. 이번 주 및 다음 주 예정

- 없음

### 5.4. 대기 또는 특정 일정 이후

- [ ] **[대기]** 안내 문서 수령
  - 수령 후 검토

### 5.5. 장기 업무 추적 목록 (Long-term To-Do & Schedule)
> 안내 문구

- [ ] **[장기][2027-03]** 현장용 앱 준비
  - **현재 상태:** 설계 중
  - **다음 행동:** 시안 작성
- [O] **[장기]** 교육 수강

### 5.6. 반복 일정 (Recurring Schedules)

- [ ] **[반복][매주 목요일]** 주간보고 등록

---

## 6. 일일 회고 및 개인 메모 (Daily Review)

- 회고

## 7. 연장근무 기록 및 누적 현황 (Overtime Log)

### 7.1. 평일 연장근무 및 대체휴무 현황

- **기록 대상 월:** 2026-12
- **전월 확정 누적:** 2026-11 확정 1시간 00분 (2026-10 확정 3시간 00분 포함)
- **전월 상세 참조:** ` + "`2026-11/2026-11-30.md`" + ` (전월 마지막 일지)

| 날짜 | 예정 퇴근 | 실제 업무 종료 | 휴게·식사 등 | 연장근무 시간 | 비고 |
|---|---|---|---|---|---|
| 2026-12-02 | 18:00 | 20:30 | 20:50경 귀가 | 2시간 30분 | 점검 |

- **당월 확정 누적:** 2시간 30분
- **미확정 내역:** 없음
- **전체 확정 누적:** 6시간 30분
- **사용 계획:** 반차 예정

### 7.2. 주말 교육 대체휴무 관리

- **발생 사유:** 주말 교육
`

func carryText(items []ChecklistItem) string {
	var out []string
	for _, it := range items {
		out = append(out, it.Group+":"+carryCore(it.Text))
	}
	slices.Sort(out)
	return strings.Join(out, ",")
}

const handCarry = "longterm:현장용 앱 준비,progress:화면 개선,recurring:주간보고 등록,waiting:안내 문서 수령"

func TestCarryHandWrittenJournal(t *testing.T) {
	items := ParseCarryOver(handJournal)
	if got := carryText(items); got != handCarry {
		t.Fatal(got)
	}
	if c := items[2].Children; len(c) != 2 || c[1] != "**다음 행동:** 시안 작성" {
		t.Fatal(c)
	}
	// The app layout must hand the same items on, day after day.
	d := JournalData{Date: day("2026-12-17"), Pending: items[:1], Waiting: items[1:2], LongTermItems: items[2:3], Recurring: items[3:]}
	if got := carryText(ParseCarryOver(Render(BuildJournal(d)))); got != handCarry {
		t.Fatal(got)
	}
}

func TestEnsureCarryOver(t *testing.T) {
	items := ParseCarryOver(handJournal)
	draft := "# 일지\n\n## 5. 업무 상태\n\n### 5.1. 오늘 완료한 업무\n\n- [O] 안내 문서 수령 완료\n\n### 5.2. 현재 진행 중\n\n- 없음\n\n### 5.5. 장기 업무 추적 목록\n\n- [ ] **[장기]** 다른 과제\n\n---\n\n## 6. 회고\n\n- 현장용 앱 준비 고민\n"
	got, added := EnsureCarryOver(draft, items)
	if carryText(added) != "longterm:현장용 앱 준비,progress:화면 개선,recurring:주간보고 등록" {
		t.Fatal(carryText(added))
	}
	if strings.Contains(got, "- 없음") || strings.Index(got, "시안 작성") > strings.Index(got, "## 6. 회고") || !strings.Contains(got, "### 반복 일정") {
		t.Fatal(got)
	}
	again, added := EnsureCarryOver(got, items)
	if len(added) != 0 || again != got {
		t.Fatal(added, again)
	}
	// A finished long-term item is not revived.
	if _, added = EnsureCarryOver("## 5. 업무 상태\n### 5.1. 오늘 완료한 업무\n- [O] 현장용 앱 준비\n", items[2:3]); len(added) != 0 {
		t.Fatal(added)
	}
}

func TestHandWrittenOvertime(t *testing.T) {
	l := ParseOvertimeLedger(handJournal)
	if l.Month != "2026-12" || l.ConfirmedTotal() != 150 || l.Rows[0].ExcludedMinutes != 0 || !strings.Contains(l.Rows[0].Note, "20:50경") ||
		l.Carry == nil || *l.Carry != (MonthCarry{"2026-11", 60, "2026-11/2026-11-30.md"}) || l.PriorMinutes == nil || *l.PriorMinutes != 240 {
		t.Fatalf("%+v", l)
	}
	same, _ := l.Advance(day("2026-12-17"), "2026-12-16.md")
	text := same.Render()
	if !strings.Contains(text, "전체 확정 누적: 390분") || !strings.Contains(text, "반차 예정") || !strings.Contains(text, "### 7.2. 주말 교육 대체휴무 관리") {
		t.Fatal(text)
	}
	if again := ParseOvertimeLedger("## 7. 초과근무\n\n" + text).Render(); again != text {
		t.Fatalf("not stable:\n%s\n---\n%s", text, again)
	}
	next, rolled := same.Advance(day("2027-01-04"), "2026-12-31.md")
	if !rolled || *next.PriorMinutes != 390 || *same.PriorMinutes != 240 || next.Carry.ConfirmedMinutes != 150 {
		t.Fatalf("%+v", next)
	}
	if strings.Contains(l.ForProvider().Render(), "반차") {
		t.Fatal("leave notes sent to the provider")
	}
}
