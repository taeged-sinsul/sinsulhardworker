package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"sinsulhardworker/internal/domain"
)

const (
	DefaultGeminiModel  = domain.DefaultGeminiModel
	GeminiThinkingLevel = "MEDIUM"
)

// Gemini is a dependency-free adapter for the Gemini generateContent API
// using responseMimeType "application/json" plus responseSchema.
type Gemini struct {
	APIKey     string
	Model      string
	BaseURL    string // default https://generativelanguage.googleapis.com/v1beta
	HTTP       *http.Client
	MaxRetries int
	Backoff    func(attempt int) time.Duration
}

func (c *Gemini) Name() string { return "gemini" }

func (c *Gemini) base() string {
	if c.BaseURL != "" {
		return strings.TrimRight(c.BaseURL, "/")
	}
	return "https://generativelanguage.googleapis.com/v1beta"
}

// Generate implements Client.
func (c *Gemini) Generate(ctx context.Context, req Request) (*Response, error) {
	if c.Model == "" {
		return nil, fmt.Errorf("gemini: model is required")
	}
	part := func(s string) map[string]any { return map[string]any{"parts": []map[string]string{{"text": s}}} }
	user := part(req.Prompt)
	user["role"] = "user"
	body := map[string]any{"contents": []any{user}}
	if req.System != "" {
		body["systemInstruction"] = part(req.System)
	}
	modelID := strings.TrimPrefix(c.Model, "models/")
	gen := map[string]any{}
	if modelID == DefaultGeminiModel {
		gen["thinkingConfig"] = map[string]string{"thinkingLevel": GeminiThinkingLevel}
	}
	if req.Schema != nil {
		gen["responseMimeType"] = "application/json"
		gen["responseSchema"] = GeminiSchema(req.Schema)
	}
	if req.Temperature != nil {
		gen["temperature"] = *req.Temperature
	}
	if req.MaxOutputTokens > 0 {
		gen["maxOutputTokens"] = req.MaxOutputTokens
	}
	if len(gen) > 0 {
		body["generationConfig"] = gen
	}
	endpoint := fmt.Sprintf("%s/models/%s:generateContent", c.base(), url.PathEscape(modelID))
	raw, err := postJSON(ctx, httpOptions{HTTP: c.HTTP, MaxRetries: c.MaxRetries, Backoff: c.Backoff}, "gemini", endpoint,
		map[string]string{"x-goog-api-key": c.APIKey}, body, genericErr)
	if err != nil {
		return nil, err
	}
	var out struct {
		ModelVersion   string `json:"modelVersion"`
		PromptFeedback *struct {
			BlockReason string `json:"blockReason"`
		} `json:"promptFeedback"`
		Candidates []struct {
			FinishReason string `json:"finishReason"`
			Content      struct {
				Parts []struct {
					Text    string `json:"text"`
					Thought bool   `json:"thought"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
		UsageMetadata struct {
			PromptTokenCount     int `json:"promptTokenCount"`
			CandidatesTokenCount int `json:"candidatesTokenCount"`
		} `json:"usageMetadata"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("gemini: decode response: %w", err)
	}
	if out.PromptFeedback != nil && out.PromptFeedback.BlockReason != "" {
		return nil, fmt.Errorf("gemini: %w: %s", ErrRefused, out.PromptFeedback.BlockReason)
	}
	if len(out.Candidates) == 0 {
		return nil, &APIError{Provider: "gemini", Message: "no candidates returned"}
	}
	cand := out.Candidates[0]
	switch cand.FinishReason {
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII":
		return nil, fmt.Errorf("gemini: %w: %s", ErrRefused, cand.FinishReason)
	case "MAX_TOKENS":
		return nil, &APIError{Provider: "gemini", Message: "incomplete response: max tokens"}
	}
	var text strings.Builder
	for _, p := range cand.Content.Parts {
		if !p.Thought {
			text.WriteString(p.Text)
		}
	}
	s := text.String()
	if req.Schema != nil {
		if s, err = CleanJSON(s); err != nil {
			return nil, fmt.Errorf("gemini: %w", err)
		}
	}
	model := out.ModelVersion
	if model == "" {
		model = c.Model
	}
	return &Response{Provider: "gemini", Model: model, Text: s,
		Usage: Usage{out.UsageMetadata.PromptTokenCount, out.UsageMetadata.CandidatesTokenCount}}, nil
}

// GeminiSchema converts the JSON Schema subset used by this package into the
// OpenAPI-style Schema object accepted by Gemini's responseSchema: types are
// upper-cased, ["T","null"] becomes nullable, and unsupported keywords
// (additionalProperties, $schema, strict) are dropped. propertyOrdering is
// added so the model emits fields in a stable order.
func GeminiSchema(s map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range s {
		switch k {
		case "additionalProperties", "$schema", "strict", "title":
			continue
		case "type":
			switch t := v.(type) {
			case string:
				out["type"] = strings.ToUpper(t)
			case []any:
				for _, x := range t {
					if x == "null" {
						out["nullable"] = true
					} else if xs, ok := x.(string); ok {
						out["type"] = strings.ToUpper(xs)
					}
				}
			case []string:
				for _, x := range t {
					if x == "null" {
						out["nullable"] = true
					} else {
						out["type"] = strings.ToUpper(x)
					}
				}
			}
		case "properties":
			props := map[string]any{}
			var order []string
			for name, sub := range v.(map[string]any) {
				props[name] = GeminiSchema(sub.(map[string]any))
				order = append(order, name)
			}
			out["properties"] = props
			sort.Strings(order)
			if req, ok := s["required"].([]string); ok && len(req) == len(order) {
				order = append([]string(nil), req...)
			}
			out["propertyOrdering"] = order
		case "items":
			out["items"] = GeminiSchema(v.(map[string]any))
		case "enum":
			var vals []any
			if list, ok := v.([]any); ok {
				for _, x := range list {
					if x != nil {
						vals = append(vals, x)
					}
				}
			} else if list, ok := v.([]string); ok {
				for _, x := range list {
					vals = append(vals, x)
				}
			}
			out["enum"] = vals
			out["format"] = "enum"
		default:
			out[k] = v
		}
	}
	return out
}
