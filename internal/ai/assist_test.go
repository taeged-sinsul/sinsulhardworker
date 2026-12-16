package ai

import (
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func assistInput(kind AssistKind) AssistRequest {
	return AssistRequest{Kind: kind, Title: "검토\n~HIDDEN", RawNotes: "work\r\n- [ ] ~HIDDEN\n  HIDDEN\n[개인] HIDDEN", MeetingContext: "context\n[개인] HIDDEN",
		PayloadJSON: `{"content":["context\n~HIDDEN",{"note":"[개인] HIDDEN"}],"~HIDDEN":"HIDDEN"}`,
		To:          []string{"team", "~HIDDEN"}, CC: []string{"review", "[개인] HIDDEN"}}
}
func TestAssistProviders(t *testing.T) {
	for _, provider := range []string{"openai", "gemini"} {
		t.Run(provider, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				body := string(b)
				if strings.Contains(body, "HIDDEN") || !strings.Contains(body, "work") || !strings.Contains(body, "context") || !strings.Contains(body, "action_items") {
					t.Errorf("unexpected prompt %s", body)
				}
				const result = `{"title":"검토","summary":"요약","agenda":["논의"],"decisions":["검토 완료"],"action_items":["공유"]}`
				if provider == "openai" {
					if !strings.Contains(body, `"strict":true`) {
						t.Error("missing strict schema")
					}
					fmt.Fprintf(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":%q}]}]}`, result)
				} else {
					if !strings.Contains(body, `"responseSchema"`) {
						t.Error("missing schema")
					}
					fmt.Fprintf(w, `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":%q}]}}]}`, result)
				}
			}))
			defer srv.Close()
			var client Client = &OpenAI{Model: DefaultOpenAIModel, APIKey: rand.Text(), BaseURL: srv.URL}
			if provider == "gemini" {
				client = &Gemini{Model: DefaultGeminiModel, APIKey: rand.Text(), BaseURL: srv.URL}
			}
			for _, kind := range []AssistKind{MeetingMinutes, NoticeBriefing} {
				d, err := DraftAssist(t.Context(), client, assistInput(kind))
				if err != nil || d.Offline || d.Title != "검토" || !strings.Contains(d.Body, "공유") || strings.Contains(d.Body, "HIDDEN") {
					t.Fatal(d, err)
				}
				if kind == MeetingMinutes && (!strings.Contains(d.Body, "team") || !strings.Contains(d.Body, "review")) {
					t.Fatal(d)
				}
			}
		})
	}
}
func TestAssistOffline(t *testing.T) {
	for _, kind := range []AssistKind{MeetingMinutes, NoticeBriefing} {
		var previous string
		for _, client := range []Client{nil, &OpenAI{}, &Gemini{}, &Mock{}} {
			d, err := DraftAssist(t.Context(), client, assistInput(kind))
			if err != nil || !d.Offline || strings.Contains(d.Body, "HIDDEN") || !strings.Contains(d.Body, "context") || !strings.Contains(d.Body, "work") || previous != "" && previous != d.Body {
				t.Fatal(d, err)
			}
			previous = d.Body
		}
	}
}
func TestAssistRejectsInvalidDraft(t *testing.T) {
	for _, bad := range []string{`{"title":"only"}`, `{"title":"a","summary":"b","agenda":[],"action_items":[],"decisions":[],"extra":true}`, `{"title":"a","summary":"b","agenda":[],"action_items":[],"decisions":null}`} {
		if _, err := DraftAssist(t.Context(), &Mock{Respond: func(Request) (string, error) { return bad, nil }}, assistInput(MeetingMinutes)); err == nil {
			t.Fatal(bad)
		}
	}
}
