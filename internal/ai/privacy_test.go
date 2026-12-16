package ai

import (
	"context"
	"strings"
	"testing"
)

const syntheticNotes = `- [O] 견적서 초안 작성
  - 검토 요청 완료
~ 치과 예약 변경하기
- [개인] 적금 만기 확인
  - 하위 메모도 숨김
#private 가족 모임 장소 정하기
- 배포 체크리스트 정리 #private 아님? 숨김
회의록 정리
---private---
비밀 블록 첫 줄
비밀 블록 둘째 줄
---end---
- [ ] 서버 점검 일정 공유
- 탁구동호회 회비 납부`

func TestPrivacySplitStripsAllPrivateForms(t *testing.T) {
	cfg := DefaultPrivacyConfig()
	cfg.Denylist = []string{"탁구동호회"}
	s := cfg.Split(syntheticNotes)
	for _, gone := range []string{"치과", "적금", "하위 메모", "가족 모임", "배포 체크리스트", "비밀 블록", "---private---", "탁구동호회"} {
		if strings.Contains(s.Safe, gone) {
			t.Errorf("safe text still contains %q:\n%s", gone, s.Safe)
		}
	}
	for _, kept := range []string{"견적서 초안 작성", "검토 요청 완료", "회의록 정리", "서버 점검 일정 공유"} {
		if !strings.Contains(s.Safe, kept) {
			t.Errorf("safe text lost %q:\n%s", kept, s.Safe)
		}
	}
	if s.Removed != 10 {
		t.Errorf("removed = %d, private = %q", s.Removed, s.Private)
	}
}

func TestPrivacyUnterminatedBlockHidesRest(t *testing.T) {
	s := DefaultPrivacyConfig().Split("공개 줄\n---PRIVATE---\n숨길 줄\n또 숨길 줄")
	if s.Safe != "공개 줄" {
		t.Fatalf("%q", s.Safe)
	}
}

func TestCustomPrefixesAndTags(t *testing.T) {
	cfg := PrivacyConfig{LinePrefixes: []string{"!!"}, Tags: []string{"@me"}, BlockStart: "<<", BlockEnd: ">>"}
	s := cfg.Split("!! hidden\nvisible\nnote @me hidden\n~ visible because default prefix is replaced\n<<\nx\n>>")
	if s.Safe != "visible\n~ visible because default prefix is replaced" {
		t.Fatalf("%q", s.Safe)
	}
}

func TestLeakDetector(t *testing.T) {
	cfg := DefaultPrivacyConfig()
	cfg.Denylist = []string{"탁구동호회"}
	s := cfg.Split(syntheticNotes)
	clean := map[string]string{"today[0].task": "견적서 초안 작성 및 검토 요청", "today[1].task": "회의록 정리"}
	if leaks := s.DetectLeaks(clean); len(leaks) != 0 {
		t.Fatalf("false positives: %+v", leaks)
	}
	dirty := map[string]string{
		"today[0].task": "치과 예약 변경",    // exact token
		"today[1].note": "적금은 다음 주",    // token with particle
		"misc[0]":       "탁구동호회 회비 납부", // denylist
		"today[2].task": "가족모임 준비",     // n-gram of "가족" ... ensure fuzzy match below
	}
	leaks := s.DetectLeaks(dirty)
	got := map[string]string{}
	for _, l := range leaks {
		got[l.Field+"|"+l.Token] = l.Kind
	}
	for key, kind := range map[string]string{
		"today[0].task|치과": "token",
		"today[1].note|적금": "token",
		"misc[0]|탁구동호회":    "denylist",
	} {
		if got[key] != kind {
			t.Errorf("missing leak %s (%s); got %v", key, kind, got)
		}
	}
}

func TestLeakDetectorNGram(t *testing.T) {
	s := DefaultPrivacyConfig().Split("공개 업무\n~ 정형외과진료 받기")
	leaks := s.DetectLeaks(map[string]string{"today[0].note": "오후 외과진료 때문에 조퇴"})
	if len(leaks) != 1 || leaks[0].Kind != "ngram" || leaks[0].Severity != "medium" {
		t.Fatalf("%+v", leaks)
	}
}

func TestBuildWorkContextFiltersItems(t *testing.T) {
	items := []WorkItem{
		{Title: "보고서 제출", Status: "done", Note: "팀장 확인\n~ 병원 들렀다 옴"},
		{Title: "[개인] 택배 반품", Status: "done"},
		{Title: "고객 미팅 준비", Status: "pending"},
	}
	wc, split := BuildWorkContext("2026-12-16", "~ 개인 메모\n업무 메모", items, DefaultPrivacyConfig())
	if wc.Notes != "업무 메모" || len(wc.Items) != 2 || wc.Items[0].Note != "팀장 확인" {
		t.Fatalf("%+v", wc)
	}
	req := CompanyRequest(CompanyInput{Context: wc})
	for _, gone := range []string{"병원", "택배", "개인 메모"} {
		if strings.Contains(req.Prompt, gone) {
			t.Errorf("company prompt leaks %q", gone)
		}
	}
	leaks := split.DetectLeaks(map[string]string{"x": "택배 반품 처리"})
	if len(leaks) == 0 {
		t.Fatal("expected item-title leak to be detected")
	}
}

func TestExtractorCompanyAndPersonalWithMock(t *testing.T) {
	enums := Enums{EnumColumnD: {"오전", "오후", "종일"}, EnumCategory: {"개발", "회의"}, EnumStaff: {"직원A"}}
	m := &Mock{Respond: func(r Request) (string, error) {
		if r.SchemaName == "company_daily_report" {
			if strings.Contains(r.Prompt, "직원A") {
				t.Error("staff list must not be sent to the model")
			}
			return `{"today":[{"category":"개발","project":null,"task":"API 개발","column_d":"오전","note":""},{"category":null,"project":null,"task":"","column_d":null,"note":""}],"tomorrow":[],"issues":[],"misc":[" ",null,"참고"]}`, nil
		}
		return `{"markdown":"# 2026-12-16 (수)","day_number":42,"overtime_month_total_minutes":90}`, nil
	}}
	ex := Extractor{Client: m}
	rep, err := ex.Company(context.Background(), CompanyInput{Context: WorkContext{Date: "2026-12-16"}, Enums: enums})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Today) != 1 || rep.Today[0].Project != "" || rep.Today[0].ColumnD != "오전" || len(rep.Misc) != 1 {
		t.Fatalf("%+v", rep)
	}
	pr, err := ex.Personal(context.Background(), PersonalInput{Date: "2026-12-16", DayNumber: 42})
	if err != nil || pr.DayNumber != 42 || pr.OvertimeMonthTotalMinutes != 90 {
		t.Fatal(pr, err)
	}
	schema := CompanySchema(CompanyInput{Enums: enums})
	row := schema["properties"].(map[string]any)["today"].(map[string]any)["items"].(map[string]any)
	if enum := row["properties"].(map[string]any)["category"].(map[string]any)["enum"].([]any); len(enum) != 3 || enum[2] != nil {
		t.Fatalf("category enum = %v", enum)
	}
}

func TestOfflineCompany(t *testing.T) {
	in := CompanyInput{
		Context: WorkContext{Items: []WorkItem{
			{Title: "문서 정리", Status: "done", Start: "09:00", End: "11:00", Category: "문서"},
			{Title: "테스트", Status: "done", Start: "09:00", End: "17:00", Category: "없는값"},
			{Title: "리뷰", Status: "pending"},
			{Title: "건너뜀", Status: "skipped"},
		}},
		CarryCandidates: []ReportRow{{Task: "어제 계획"}},
		Enums:           Enums{EnumColumnD: {"오전", "오후", "종일"}, EnumCategory: {"문서"}},
	}
	rep := OfflineCompany(in)
	if len(rep.Today) != 2 || rep.Today[0].ColumnD != "오전" || rep.Today[1].ColumnD != "종일" || rep.Today[1].Category != "" {
		t.Fatalf("%+v", rep.Today)
	}
	if len(rep.Tomorrow) != 1 || rep.Tomorrow[0].Task != "리뷰" {
		t.Fatalf("%+v", rep.Tomorrow)
	}
	in.ColumnDMode = ColumnDStatus
	in.Enums[EnumColumnD] = []string{"완료", "진행중", "예정"}
	rep = OfflineCompany(in)
	if rep.Today[0].ColumnD != "완료" || rep.Tomorrow[0].ColumnD != "예정" {
		t.Fatalf("%+v", rep)
	}
	if _, err := (Extractor{}).Personal(context.Background(), PersonalInput{}); err != ErrNoClient {
		t.Fatal(err)
	}
}
