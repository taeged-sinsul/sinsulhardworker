// Package ai holds the provider-neutral AI extraction engine: a small Client
// interface with pure net/http adapters (OpenAI, Gemini), the two-layer
// privacy filter, and the two structured extraction calls used by the dual
// report pipeline (personal Markdown journal and company report JSON).
package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Client is the provider-neutral contract. Implementations must be safe for
// concurrent use because the dual pipeline issues two calls in parallel.
type Client interface {
	// Name returns a short provider label such as "openai" or "gemini".
	Name() string
	// Generate performs one request. When req.Schema is non-nil the returned
	// Text must be a single JSON document matching that schema.
	Generate(ctx context.Context, req Request) (*Response, error)
}

// Request is one model invocation.
type Request struct {
	System          string         // system / developer instructions
	Prompt          string         // user content
	SchemaName      string         // identifier for the structured output schema
	Schema          map[string]any // JSON Schema (draft-2020 subset); nil means free text
	Temperature     *float64       // nil leaves the provider default
	MaxOutputTokens int            // 0 leaves the provider default
}

// Usage reports token accounting when the provider returns it.
type Usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

// Response is the normalized result of a Generate call.
type Response struct {
	Provider string
	Model    string
	Text     string
	Usage    Usage
}

// APIError is returned for non-2xx HTTP responses and provider-level refusals.
type APIError struct {
	Provider   string
	StatusCode int
	Code       string
	Message    string
}

func (e *APIError) Error() string {
	if e.StatusCode == 0 {
		return fmt.Sprintf("%s: %s", e.Provider, e.Message)
	}
	return fmt.Sprintf("%s: HTTP %d %s: %s", e.Provider, e.StatusCode, e.Code, e.Message)
}

// Retryable reports whether the error is transient (rate limit / server).
func (e *APIError) Retryable() bool {
	return e.StatusCode == http.StatusTooManyRequests || e.StatusCode >= 500
}

// ErrRefused is wrapped when a provider refuses or blocks the request.
var ErrRefused = errors.New("ai: request refused by provider")

// ErrNoClient is returned when an online call is requested without a client.
var ErrNoClient = errors.New("ai: no client configured")

// httpOptions are shared by the HTTP adapters.
type httpOptions struct {
	HTTP       *http.Client
	MaxRetries int
	Backoff    func(attempt int) time.Duration
}

func (o httpOptions) client() *http.Client {
	if o.HTTP != nil {
		return o.HTTP
	}
	return &http.Client{Timeout: 120 * time.Second}
}

func (o httpOptions) backoff(attempt int) time.Duration {
	if o.Backoff != nil {
		return o.Backoff(attempt)
	}
	return time.Duration(1<<attempt) * 500 * time.Millisecond
}

// postJSON sends body to url with headers, retrying transient failures. The
// decodeErr callback converts a non-2xx body into an *APIError.
func postJSON(ctx context.Context, o httpOptions, provider, url string, headers map[string]string, body any, decodeErr func(status int, raw []byte) *APIError) ([]byte, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	var last error
	for attempt := 0; attempt <= o.MaxRetries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(o.backoff(attempt)):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := o.client().Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			last = fmt.Errorf("%s: %w", provider, err)
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		resp.Body.Close()
		if err != nil {
			last = fmt.Errorf("%s: read body: %w", provider, err)
			continue
		}
		if resp.StatusCode/100 == 2 {
			return raw, nil
		}
		apiErr := decodeErr(resp.StatusCode, raw)
		apiErr.Provider, apiErr.StatusCode = provider, resp.StatusCode
		if !apiErr.Retryable() {
			return nil, apiErr
		}
		last = apiErr
	}
	return nil, last
}

// genericErr decodes the common {"error":{"message","type"|"status","code"}} envelope.
func genericErr(status int, raw []byte) *APIError {
	var env struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Status  string `json:"status"`
			Code    any    `json:"code"`
		} `json:"error"`
	}
	e := &APIError{StatusCode: status}
	if json.Unmarshal(raw, &env) == nil && env.Error.Message != "" {
		e.Message = env.Error.Message
		e.Code = env.Error.Type
		if e.Code == "" {
			e.Code = env.Error.Status
		}
		if e.Code == "" && env.Error.Code != nil {
			e.Code = fmt.Sprint(env.Error.Code)
		}
		return e
	}
	e.Message = strings.TrimSpace(string(raw))
	if len(e.Message) > 300 {
		e.Message = e.Message[:300]
	}
	return e
}

// CleanJSON trims whitespace and Markdown code fences some models add around
// JSON, then validates it.
func CleanJSON(text string) (string, error) {
	s := strings.TrimSpace(text)
	if strings.HasPrefix(s, "```") {
		s = strings.TrimPrefix(s, "```json")
		s = strings.TrimPrefix(s, "```JSON")
		s = strings.TrimPrefix(s, "```")
		s = strings.TrimSuffix(strings.TrimSpace(s), "```")
		s = strings.TrimSpace(s)
	}
	if !json.Valid([]byte(s)) {
		return "", fmt.Errorf("ai: model output is not valid JSON")
	}
	return s, nil
}

// Fallback tries Primary and, on any error, Secondary. It lets the app keep
// working when one provider is down: wire Secondary to a second provider.
// Fully offline generation is handled by Extractor (deterministic drafts).
type Fallback struct {
	Primary, Secondary Client
}

func (f Fallback) Name() string { return f.Primary.Name() + "+" + f.Secondary.Name() }

func (f Fallback) Generate(ctx context.Context, req Request) (*Response, error) {
	resp, err := f.Primary.Generate(ctx, req)
	if err == nil {
		return resp, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	resp, err2 := f.Secondary.Generate(ctx, req)
	if err2 != nil {
		return nil, errors.Join(err, err2)
	}
	return resp, nil
}
