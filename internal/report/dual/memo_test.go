package dual

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"sinsulhardworker/internal/ai"
)

func TestReportsFromFreeformNotes(t *testing.T) {
	for _, mode := range []string{"offline", "fallback"} {
		t.Run(mode, func(t *testing.T) {
			g := Generator{}
			if mode == "fallback" {
				g.FallbackOffline = true
				g.Extractor.Client = &ai.Mock{Respond: func(ai.Request) (string, error) {
					return "", errors.New("offline")
				}}
			}
			d, err := g.Generate(t.Context(), Input{
				Date: time.Now(), CompanyTemplate: template(t),
				RawNotes: "오전 업무\n1. 회의록 발송\n2) 담당자 통화\n~ 병원 예약\n오후 업무\n- 자료 정리\n이슈: 서버 점검\n내일 할 일\n* 일정 공유",
			})
			must(t, err)
			if len(d.Company.Today) != 3 || len(d.Company.Tomorrow) != 1 || len(d.Company.Issues) != 1 {
				t.Fatal(d.Company)
			}
			if d.Company.Today[0].Task != "회의록 발송" || d.Company.Today[0].ColumnD != "오전" ||
				d.Company.Today[2].ColumnD != "오후" || d.Company.Tomorrow[0].Task != "일정 공유" || d.Company.Issues[0].Task != "서버 점검" {
				t.Fatal(d.Company)
			}
			if strings.Contains(fmt.Sprint(d.Company), "병원") || !strings.Contains(d.PersonalMarkdown, "병원 예약") || !strings.Contains(d.PersonalMarkdown, "- [ ] 일정 공유") {
				t.Fatalf("memo classification or privacy failed: %#v\n%s", d.Company, d.PersonalMarkdown)
			}
		})
	}
}
