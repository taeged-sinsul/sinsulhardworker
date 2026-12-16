package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"sinsulhardworker/internal/domain"
)

// OpenAIAPI selects the OpenAI endpoint family.
type OpenAIAPI string

const (
	DefaultOpenAIModel    = domain.DefaultOpenAIModel
	OpenAIReasoningEffort = "medium"

	OpenAIResponses OpenAIAPI = "responses"        // POST /v1/responses (default)
	OpenAIChat      OpenAIAPI = "chat_completions" // POST /v1/chat/completions
)

// OpenAI is a dependency-free adapter for OpenAI structured outputs.
type OpenAI struct {
	APIKey       string
	Model        string
	BaseURL      string // default https://api.openai.com/v1
	API          OpenAIAPI
	Organization string
	HTTP         *http.Client
	MaxRetries   int
	Backoff      func(attempt int) time.Duration
}

func (c *OpenAI) Name() string { return "openai" }

func (c *OpenAI) opts() httpOptions {
	return httpOptions{HTTP: c.HTTP, MaxRetries: c.MaxRetries, Backoff: c.Backoff}
}

func (c *OpenAI) base() string {
	if c.BaseURL != "" {
		return strings.TrimRight(c.BaseURL, "/")
	}
	return "https://api.openai.com/v1"
}

func (c *OpenAI) headers() map[string]string {
	h := map[string]string{"Authorization": "Bearer " + c.APIKey}
	if c.Organization != "" {
		h["OpenAI-Organization"] = c.Organization
	}
	return h
}

// Generate implements Client.
func (c *OpenAI) Generate(ctx context.Context, req Request) (*Response, error) {
	if c.Model == "" {
		return nil, fmt.Errorf("openai: model is required")
	}
	if c.API == OpenAIChat {
		return c.chat(ctx, req)
	}
	return c.responses(ctx, req)
}

func schemaName(req Request) string {
	if req.SchemaName != "" {
		return req.SchemaName
	}
	return "result"
}

func (c *OpenAI) responses(ctx context.Context, req Request) (*Response, error) {
	body := map[string]any{"model": c.Model, "input": req.Prompt, "store": false}
	if c.Model == DefaultOpenAIModel {
		body["reasoning"] = map[string]string{"effort": OpenAIReasoningEffort}
	}
	if req.System != "" {
		body["instructions"] = req.System
	}
	if req.Schema != nil {
		body["text"] = map[string]any{"format": map[string]any{
			"type": "json_schema", "name": schemaName(req), "schema": req.Schema, "strict": true,
		}}
	}
	if req.Temperature != nil {
		body["temperature"] = *req.Temperature
	}
	if req.MaxOutputTokens > 0 {
		body["max_output_tokens"] = req.MaxOutputTokens
	}
	raw, err := postJSON(ctx, c.opts(), "openai", c.base()+"/responses", c.headers(), body, genericErr)
	if err != nil {
		return nil, err
	}
	var out struct {
		Model             string `json:"model"`
		Status            string `json:"status"`
		OutputText        string `json:"output_text"`
		IncompleteDetails *struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
		Output []struct {
			Type    string `json:"type"`
			Content []struct {
				Type    string `json:"type"`
				Text    string `json:"text"`
				Refusal string `json:"refusal"`
			} `json:"content"`
		} `json:"output"`
		Usage struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("openai: decode response: %w", err)
	}
	var text strings.Builder
	for _, item := range out.Output {
		if item.Type != "message" {
			continue
		}
		for _, part := range item.Content {
			switch part.Type {
			case "output_text":
				text.WriteString(part.Text)
			case "refusal":
				return nil, fmt.Errorf("openai: %w: %s", ErrRefused, part.Refusal)
			}
		}
	}
	if text.Len() == 0 {
		text.WriteString(out.OutputText)
	}
	if out.Status == "incomplete" {
		reason := "unknown"
		if out.IncompleteDetails != nil {
			reason = out.IncompleteDetails.Reason
		}
		return nil, &APIError{Provider: "openai", Message: "incomplete response: " + reason}
	}
	return c.finish(req, out.Model, text.String(), Usage{out.Usage.InputTokens, out.Usage.OutputTokens})
}

func (c *OpenAI) chat(ctx context.Context, req Request) (*Response, error) {
	var msgs []map[string]string
	if req.System != "" {
		msgs = append(msgs, map[string]string{"role": "system", "content": req.System})
	}
	msgs = append(msgs, map[string]string{"role": "user", "content": req.Prompt})
	body := map[string]any{"model": c.Model, "messages": msgs}
	if req.Schema != nil {
		body["response_format"] = map[string]any{"type": "json_schema", "json_schema": map[string]any{
			"name": schemaName(req), "schema": req.Schema, "strict": true,
		}}
	}
	if req.Temperature != nil {
		body["temperature"] = *req.Temperature
	}
	if req.MaxOutputTokens > 0 {
		body["max_completion_tokens"] = req.MaxOutputTokens
	}
	raw, err := postJSON(ctx, c.opts(), "openai", c.base()+"/chat/completions", c.headers(), body, genericErr)
	if err != nil {
		return nil, err
	}
	var out struct {
		Model   string `json:"model"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content *string `json:"content"`
				Refusal *string `json:"refusal"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("openai: decode response: %w", err)
	}
	if len(out.Choices) == 0 {
		return nil, &APIError{Provider: "openai", Message: "no choices returned"}
	}
	ch := out.Choices[0]
	if ch.Message.Refusal != nil && *ch.Message.Refusal != "" {
		return nil, fmt.Errorf("openai: %w: %s", ErrRefused, *ch.Message.Refusal)
	}
	if ch.FinishReason == "length" {
		return nil, &APIError{Provider: "openai", Message: "incomplete response: max tokens"}
	}
	text := ""
	if ch.Message.Content != nil {
		text = *ch.Message.Content
	}
	return c.finish(req, out.Model, text, Usage{out.Usage.PromptTokens, out.Usage.CompletionTokens})
}

func (c *OpenAI) finish(req Request, model, text string, usage Usage) (*Response, error) {
	if model == "" {
		model = c.Model
	}
	if req.Schema != nil {
		clean, err := CleanJSON(text)
		if err != nil {
			return nil, fmt.Errorf("openai: %w", err)
		}
		text = clean
	}
	return &Response{Provider: "openai", Model: model, Text: text, Usage: usage}, nil
}
