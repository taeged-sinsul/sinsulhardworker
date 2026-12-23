package dual

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"sinsulhardworker/internal/ai"
)

func TestGeminiReviewsOnlyCompanyEvidence(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		if r.Method != http.MethodPost || r.Header.Get("x-goog-api-key") != "test-key" {
			t.Error("wrong method or key")
		}
		if strings.Contains(string(body), "withheld-token") {
			t.Error("a private note reached a provider")
		}
		switch r.URL.Path {
		case "/v1beta/models/gemini-helium:generateContent":
			reply := `{"markdown":"private-draft"}`
			if strings.Contains(string(body), "WORK_CONTEXT") {
				reply = `{"today":[{"task":"회의록 발송 완료","category":"category-token"}]}`
			}
			fmt.Fprintf(w, `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":%q}]}}]}`, reply)
		case "/v1beta/decisions":
			calls.Add(1)
			var request struct {
				Model, Input string
				Questions    map[string]struct{ Type, Instructions string }
			}
			if err := json.Unmarshal(body, &request); err != nil {
				t.Error(err)
				return
			}
			if request.Model != "gemini-decision-2" || len(request.Questions) != 2 {
				t.Error("wrong decision model or question count")
			}
			for _, key := range []string{"row_0", "missing"} {
				if q := request.Questions[key]; q.Type != "noul" || q.Instructions == "" {
					t.Errorf("invalid question %s", key)
				}
			}
			for _, text := range []string{"발송 필요", "회의 종료", "회의록 발송 완료"} {
				if !strings.Contains(request.Input, text) {
					t.Errorf("missing evidence %s", text)
				}
			}
			for _, text := range []string{"private-draft", "previous-token", "author-token", "project-token", "category-token"} {
				if strings.Contains(string(body), text) {
					t.Errorf("excess data in decision request: %s", text)
				}
			}
			io.WriteString(w, `{"answers":{"row_0":{"type":"noul","noul":0.97},"missing":{"type":"noul","noul":0.95}}}`)
		default:
			t.Errorf("wrong endpoint %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	g := Generator{Extractor: ai.Extractor{Client: &ai.Gemini{Model: ai.DefaultGeminiModel, APIKey: "test-key", BaseURL: srv.URL + "/v1beta"}}}
	d, err := g.Generate(context.Background(), Input{
		Date: time.Date(2026, 7, 2, 0, 0, 0, 0, time.UTC), Author: "author-token", PreviousJournal: "previous-token",
		RawNotes: "회의록 발송 필요\n내일 일정 확인 필요\n~ withheld-token",
		Items:    []ai.WorkItem{{Title: "회의 종료", Status: "done", Project: "project-token", Note: "~ withheld-token"}},
	})
	must(t, err)
	for range 2 {
		if !d.NeedsDecisionReview() || d.Blocking() {
			t.Fatalf("review should pause quick save only: %+v", d.Warnings)
		}
		var completion, missing int
		for _, w := range d.Warnings {
			if w.Code == "decision_completion" && w.Field == "today[0].task" {
				completion++
			}
			if w.Code == "decision_missing" {
				missing++
			}
		}
		if completion != 1 || missing != 1 {
			t.Fatalf("unexpected review: %+v", d.Warnings)
		}
		g.Recheck(d)
	}
	d.Company.Today[0].Task = "회의 참석"
	g.Recheck(d)
	if d.NeedsDecisionReview() || calls.Load() != 1 {
		t.Fatal("edited report kept stale warnings or repeated the request")
	}
}

func TestGeminiDecisionFallbackAndPrivacy(t *testing.T) {
	for _, tc := range []struct {
		name, task, reply    string
		request, unavailable bool
	}{
		{"negative high confidence", "검토", `{"answers":{"row_0":{"type":"noul","noul":0.001,"confidence":0.999},"missing":{"type":"noul","noul":0.94}}}`, true, false},
		{"partial", "검토", `{"answers":{"row_0":{"type":"noul","noul":1}}}`, true, true},
		{"blocked", "검토", "", true, true},
		{"private output", "~ withheld", "", false, false},
		{"prior leak", "confidential123", "", false, false},
		{"today leak", "local123", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if tc.reply == "" {
					http.Error(w, "provider-token", http.StatusTooManyRequests)
					return
				}
				io.WriteString(w, tc.reply)
			}))
			defer srv.Close()
			g := Generator{Extractor: ai.Extractor{Client: &ai.Gemini{Model: ai.DefaultGeminiModel, APIKey: "test-key", BaseURL: srv.URL, MaxRetries: 2}}}
			cfg := ai.DefaultPrivacyConfig()
			work, split := ai.BuildWorkContext("", "자료 검토\n~ local123", nil, cfg)
			d := &DualDraft{Company: ai.CompanyReport{Today: []ai.ReportRow{{Task: tc.task}}}, CompanySource: "ai", context: work, hasPrivacy: true, privacy: split}
			d.Leaks = split.DetectLeaks(d.Company.Fields())
			must(t, g.checkCompanyDecision(context.Background(), d, cfg, ai.SplitPreviousJournal("~ confidential123", cfg)))
			unavailable := false
			for _, w := range d.Warnings {
				if w.Code == "decision_unavailable" && w.Severity == SeverityInfo && !strings.Contains(w.Message, "provider-token") {
					unavailable = true
				}
			}
			if d.NeedsDecisionReview() || unavailable != tc.unavailable || (calls.Load() == 1) != tc.request || calls.Load() > 1 {
				t.Fatalf("unexpected decision result: %d calls, warnings %+v", calls.Load(), d.Warnings)
			}
		})
	}
}
