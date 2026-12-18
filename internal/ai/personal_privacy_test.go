package ai

import (
	"context"
	"strings"
	"testing"
)

func TestPersonalWithholdsPrivateLines(t *testing.T) {
	var prompt string
	m := &Mock{Respond: func(r Request) (string, error) {
		prompt = r.Prompt
		return `{"markdown":"# 2026-12-17 (목)\n\n## 오늘 한 일\n- API 개발\n","day_number":3,"overtime_month_total_minutes":0}`, nil
	}}
	in := PersonalInput{
		Date:     "2026-12-17",
		RawNotes: "API 개발\n~ 병원 예약 10시\n- 회의 #개인 연봉 상담\n---private---\n이직 면접 준비\n---end---\n배포 확인",
		Items: []WorkItem{
			{Title: "[개인] 은행 업무", Status: "done", Note: "대출 서류"},
			{Title: "코드 리뷰", Status: "pending", Note: "PR 12\n~ 팀장 피드백 불만"},
		},
		CarryOver:       []string{"문서 정리", "#private 치과"},
		PreviousJournal: AppendWithheld("# 어제\n- 테스트 작성\n~ 어제 비밀", []string{"- 지난 개인 메모"}) + "\n## 내일\n- 배포",
	}
	r, err := (Extractor{Client: m}).Personal(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"병원", "연봉", "이직", "은행", "대출", "불만", "치과", "어제 비밀", "지난 개인 메모", "private---"} {
		if strings.Contains(prompt, secret) {
			t.Errorf("prompt leaked %q", secret)
		}
	}
	for _, kept := range []string{"API 개발", "배포 확인", "코드 리뷰", "PR 12", "문서 정리", "테스트 작성", "## 내일"} {
		if !strings.Contains(prompt, kept) {
			t.Errorf("prompt lost %q", kept)
		}
	}
	if !strings.Contains(r.Markdown, WithheldHeading) {
		t.Fatalf("withheld section missing:\n%s", r.Markdown)
	}
	for _, back := range []string{"병원 예약 10시", "연봉 상담", "이직 면접 준비", "은행 업무 (done)", "대출 서류", "코드 리뷰 메모", "팀장 피드백 불만", "치과 (이월)"} {
		if !strings.Contains(r.Markdown, back) {
			t.Errorf("journal lost withheld %q:\n%s", back, r.Markdown)
		}
	}
	if strings.Contains(r.Markdown, "---private---") {
		t.Error("block markers must not be copied into the journal")
	}
}

func TestPersonalWithoutPrivateLinesUnchanged(t *testing.T) {
	m := &Mock{Respond: func(r Request) (string, error) {
		return `{"markdown":"# 일지","day_number":1,"overtime_month_total_minutes":0}`, nil
	}}
	r, err := (Extractor{Client: m}).Personal(context.Background(), PersonalInput{RawNotes: "그냥 메모"})
	if err != nil || r.Markdown != "# 일지" {
		t.Fatalf("%q %v", r.Markdown, err)
	}
}

func TestPreviousJournalBoundaries(t *testing.T) {
	cfg := DefaultPrivacyConfig()
	for _, tc := range []struct{ name, text, want string }{
		{"marked", AppendWithheld("first", []string{"## 3. next", "- [ ] hidden", "# one", withheldEnd, "hidden too"}) + "last", "first\n\nlast"},
		{"legacy", "first\r\n" + WithheldHeading + "\r\n### child\r\n## 7. title\r\nhidden", "first"},
		{"truncated", "first\n" + withheldStart + "\n## 3. next\nhidden", "first"},
		{"nested", "first\n- ~ parent\n  - [ ] ---private---\n  hidden\n  - ---end---\n  child\nlast", "first\nlast"},
		{"bullets", "first\n1. [✓] ---PRIVATE---\n- [ ] hidden\n* ---end---\nlast", "first\nlast"},
		{"unterminated", "first\n- ---private---\n- ---private---\n- ---end---\nhidden", "first"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SanitizePreviousJournal(tc.text, cfg); got != tc.want {
				t.Fatalf("got %q", got)
			}
		})
	}
}
