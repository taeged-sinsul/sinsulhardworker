package ai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func decodeBody(t *testing.T, r *http.Request) map[string]any {
	t.Helper()
	b, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

var testSchema = map[string]any{
	"type":                 "object",
	"properties":           map[string]any{"ok": map[string]any{"type": "boolean"}},
	"required":             []string{"ok"},
	"additionalProperties": false,
}

func TestOpenAIResponsesStructuredOutput(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer sk-test" {
			t.Errorf("unexpected request %s %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		body := decodeBody(t, r)
		format := body["text"].(map[string]any)["format"].(map[string]any)
		if format["type"] != "json_schema" || format["strict"] != true || format["name"] != "probe" {
			t.Errorf("format = %v", format)
		}
		reasoning, _ := body["reasoning"].(map[string]any)
		if body["instructions"] != "sys" || body["input"] != "hello" || body["model"] != "gpt-6.1-terra" || reasoning["effort"] != "medium" {
			t.Errorf("body = %v", body)
		}
		io.WriteString(w, `{"model":"gpt-test-2026","status":"completed","output":[{"type":"reasoning"},{"type":"message","content":[{"type":"output_text","text":"{\"ok\":true}"}]}],"usage":{"input_tokens":7,"output_tokens":3}}`)
	}))
	defer srv.Close()
	c := &OpenAI{APIKey: "sk-test", Model: DefaultOpenAIModel, BaseURL: srv.URL + "/v1"}
	resp, err := c.Generate(context.Background(), Request{System: "sys", Prompt: "hello", SchemaName: "probe", Schema: testSchema})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != `{"ok":true}` || resp.Model != "gpt-test-2026" || resp.Usage.InputTokens != 7 || resp.Usage.OutputTokens != 3 {
		t.Fatalf("%+v", resp)
	}
}

func TestOpenAIChatCompletionsAndRefusal(t *testing.T) {
	var refuse atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Errorf("path %s", r.URL.Path)
		}
		body := decodeBody(t, r)
		rf := body["response_format"].(map[string]any)
		if rf["type"] != "json_schema" || rf["json_schema"].(map[string]any)["strict"] != true {
			t.Errorf("response_format = %v", rf)
		}
		if msgs := body["messages"].([]any); len(msgs) != 2 {
			t.Errorf("messages = %v", msgs)
		}
		if refuse.Load() {
			io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"content":null,"refusal":"nope"}}]}`)
			return
		}
		io.WriteString(w, "{\"model\":\"m\",\"choices\":[{\"finish_reason\":\"stop\",\"message\":{\"content\":\"```json\\n{\\\"ok\\\":false}\\n```\"}}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":2}}")
	}))
	defer srv.Close()
	c := &OpenAI{APIKey: "k", Model: "m", BaseURL: srv.URL, API: OpenAIChat}
	resp, err := c.Generate(context.Background(), Request{System: "s", Prompt: "p", Schema: testSchema})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != `{"ok":false}` || resp.Usage.InputTokens != 5 {
		t.Fatalf("%+v", resp)
	}
	refuse.Store(true)
	if _, err = c.Generate(context.Background(), Request{System: "s", Prompt: "p", Schema: testSchema}); !errors.Is(err, ErrRefused) {
		t.Fatalf("want refusal, got %v", err)
	}
}

func TestOpenAIRetriesTransientErrors(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"error":{"message":"slow down","type":"rate_limit"}}`)
			return
		}
		io.WriteString(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"{\"ok\":true}"}]}]}`)
	}))
	defer srv.Close()
	c := &OpenAI{APIKey: "k", Model: "m", BaseURL: srv.URL, MaxRetries: 2, Backoff: func(int) time.Duration { return time.Millisecond }}
	if _, err := c.Generate(context.Background(), Request{Prompt: "p", Schema: testSchema}); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 2 {
		t.Fatalf("hits = %d", hits.Load())
	}
}

func TestOpenAINonRetryableError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"error":{"message":"bad key","type":"invalid_request_error","code":"invalid_api_key"}}`)
	}))
	defer srv.Close()
	c := &OpenAI{APIKey: "k", Model: "m", BaseURL: srv.URL, MaxRetries: 3, Backoff: func(int) time.Duration { return 0 }}
	_, err := c.Generate(context.Background(), Request{Prompt: "p"})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 401 || apiErr.Message != "bad key" || apiErr.Retryable() {
		t.Fatalf("%v", err)
	}
}

func TestOpenAIRejectsInvalidJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"not json"}]}]}`)
	}))
	defer srv.Close()
	c := &OpenAI{APIKey: "k", Model: "m", BaseURL: srv.URL}
	if _, err := c.Generate(context.Background(), Request{Prompt: "p", Schema: testSchema}); err == nil {
		t.Fatal("expected invalid JSON error")
	}
}

func TestGeminiGenerateContent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1beta/models/gemini-4-hydrogen:generateContent" || r.Header.Get("x-goog-api-key") != "g-key" {
			t.Errorf("unexpected %s key=%q", r.URL.Path, r.Header.Get("x-goog-api-key"))
		}
		if r.URL.Query().Get("key") != "" {
			t.Error("API key must not be sent in the URL")
		}
		body := decodeBody(t, r)
		gen := body["generationConfig"].(map[string]any)
		thinking, _ := gen["thinkingConfig"].(map[string]any)
		if gen["responseMimeType"] != "application/json" || thinking["thinkingLevel"] != "MEDIUM" {
			t.Errorf("generationConfig = %v", gen)
		}
		schema := gen["responseSchema"].(map[string]any)
		if schema["type"] != "OBJECT" || schema["additionalProperties"] != nil {
			t.Errorf("schema = %v", schema)
		}
		props := schema["properties"].(map[string]any)
		cd := props["column_d"].(map[string]any)
		if cd["type"] != "STRING" || cd["nullable"] != true || cd["format"] != "enum" || len(cd["enum"].([]any)) != 3 {
			t.Errorf("column_d = %v", cd)
		}
		if body["systemInstruction"].(map[string]any)["parts"].([]any)[0].(map[string]any)["text"] != "sys" {
			t.Errorf("systemInstruction = %v", body["systemInstruction"])
		}
		io.WriteString(w, `{"modelVersion":"gemini-test-001","candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"thinking","thought":true},{"text":"{\"ok\":"},{"text":"true}"}]}}],"usageMetadata":{"promptTokenCount":11,"candidatesTokenCount":4}}`)
	}))
	defer srv.Close()
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"ok":       map[string]any{"type": "boolean"},
			"column_d": enumField([]string{"오전", "오후", "종일"}),
		},
		"required":             []string{"ok", "column_d"},
		"additionalProperties": false,
	}
	c := &Gemini{APIKey: "g-key", Model: DefaultGeminiModel, BaseURL: srv.URL + "/v1beta"}
	resp, err := c.Generate(context.Background(), Request{System: "sys", Prompt: "p", Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != `{"ok":true}` || resp.Model != "gemini-test-001" || resp.Usage.OutputTokens != 4 {
		t.Fatalf("%+v", resp)
	}
}

func TestGeminiBlockedAndErrors(t *testing.T) {
	var mode atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case 0:
			io.WriteString(w, `{"promptFeedback":{"blockReason":"SAFETY"}}`)
		case 1:
			io.WriteString(w, `{"candidates":[{"finishReason":"MAX_TOKENS","content":{"parts":[{"text":"{"}]}}]}`)
		default:
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"error":{"code":400,"message":"bad schema","status":"INVALID_ARGUMENT"}}`)
		}
	}))
	defer srv.Close()
	c := &Gemini{APIKey: "k", Model: "m", BaseURL: srv.URL}
	if _, err := c.Generate(context.Background(), Request{Prompt: "p", Schema: testSchema}); !errors.Is(err, ErrRefused) {
		t.Fatalf("want refusal, got %v", err)
	}
	mode.Store(1)
	if _, err := c.Generate(context.Background(), Request{Prompt: "p", Schema: testSchema}); err == nil || !strings.Contains(err.Error(), "max tokens") {
		t.Fatalf("got %v", err)
	}
	mode.Store(2)
	var apiErr *APIError
	if _, err := c.Generate(context.Background(), Request{Prompt: "p"}); !errors.As(err, &apiErr) || apiErr.Code != "INVALID_ARGUMENT" {
		t.Fatalf("got %v", err)
	}
}

func TestFallbackUsesSecondary(t *testing.T) {
	bad := &Mock{Respond: func(Request) (string, error) { return "", errors.New("down") }}
	good := &Mock{Respond: func(Request) (string, error) { return `{"ok":true}`, nil }}
	resp, err := Fallback{bad, good}.Generate(context.Background(), Request{Schema: testSchema})
	if err != nil || resp.Text != `{"ok":true}` || len(bad.Calls()) != 1 || len(good.Calls()) != 1 {
		t.Fatal(resp, err)
	}
}
