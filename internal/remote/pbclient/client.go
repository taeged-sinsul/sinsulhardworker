// Package pbclient is a small client for the
// SinsulHardWorker PocketBase backend (PocketBase v0.40.x + the
// server/pocketbase/pb_hooks/shw_sync.pb.js routes).
//
// The desktop app authenticates exclusively as a normal "users" collection
// record (auth-with-password / auth-refresh). It never handles superuser
// credentials or storage (S3) keys: protected files are fetched with
// short-lived file tokens (POST /api/files/token).
package pbclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"sinsulhardworker/internal/domain"
)

const (
	// DefaultTimeout is the default per-request timeout (kept below the
	// 100 s Cloudflare proxy limit).
	DefaultTimeout = 90 * time.Second

	// DefaultMaxRetries is the default number of retries for safe/idempotent requests.
	DefaultMaxRetries = 3

	// DefaultRetryBaseDelay is the initial exponential backoff delay.
	DefaultRetryBaseDelay = 500 * time.Millisecond

	// DefaultRetryMaxDelay caps a single backoff delay.
	DefaultRetryMaxDelay = 10 * time.Second

	// UsersCollection is the only auth collection the desktop app uses.
	UsersCollection = "users"

	// maxJSONResponseBytes guards against runaway responses (full snapshot included).
	maxJSONResponseBytes = 256 << 20

	// maxErrorBodyBytes limits how much of an error body is read.
	maxErrorBodyBytes = 64 << 10
)

// Client is a concurrency-safe PocketBase HTTP/SSE client.
type Client struct {
	baseURL    string
	baseURLErr error

	httpClient *http.Client
	sseClient  *http.Client
	userAgent  string

	maxRetries     int
	retryBaseDelay time.Duration
	retryMaxDelay  time.Duration

	realtimeMinBackoff time.Duration
	realtimeMaxBackoff time.Duration

	mu     sync.RWMutex
	token  string
	userID string
}

// Option customizes a Client.
type Option func(*Client)

// WithHTTPClient replaces the underlying HTTP client used for regular requests.
// Its Transport is also reused for the realtime (SSE) connection.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		if hc != nil {
			c.httpClient = hc
		}
	}
}

// WithTimeout sets the per-request timeout for regular (non-SSE) requests.
func WithTimeout(d time.Duration) Option {
	return func(c *Client) {
		if d > 0 {
			c.httpClient.Timeout = d
		}
	}
}

// WithUserAgent sets the User-Agent header.
func WithUserAgent(ua string) Option {
	return func(c *Client) {
		c.userAgent = strings.TrimSpace(ua)
	}
}

// WithRetry configures the exponential backoff retry policy for safe requests.
// maxRetries <= 0 disables retries.
func WithRetry(maxRetries int, baseDelay, maxDelay time.Duration) Option {
	return func(c *Client) {
		if maxRetries < 0 {
			maxRetries = 0
		}
		c.maxRetries = maxRetries
		if baseDelay > 0 {
			c.retryBaseDelay = baseDelay
		}
		if maxDelay > 0 {
			c.retryMaxDelay = maxDelay
		}
	}
}

// WithRealtimeBackoff configures the SSE reconnect backoff window.
func WithRealtimeBackoff(minDelay, maxDelay time.Duration) Option {
	return func(c *Client) {
		if minDelay > 0 {
			c.realtimeMinBackoff = minDelay
		}
		if maxDelay > 0 {
			c.realtimeMaxBackoff = maxDelay
		}
	}
}

// WithToken seeds the client with a previously persisted auth token.
func WithToken(token string) Option {
	return func(c *Client) {
		c.setTokenLocked(token, "")
	}
}

// WithSession seeds the token and the owner ID verified at sign-in.
func WithSession(token, userID string) Option {
	return func(c *Client) { c.setTokenLocked(token, userID) }
}

// New creates a client for the PocketBase instance at baseURL.
//
// The base URL is normalized: a missing scheme defaults to https, and
// trailing "/", "/_" (admin UI) and "/api" suffixes are removed, e.g.
// "pb.example.invalid/_/" -> "https://pb.example.invalid".
// An invalid URL is reported by every request (see BaseURLError).
func New(baseURL string, opts ...Option) *Client {
	c := &Client{
		httpClient:         &http.Client{Timeout: DefaultTimeout},
		userAgent:          "sinsulhardworker-pbclient/1",
		maxRetries:         DefaultMaxRetries,
		retryBaseDelay:     DefaultRetryBaseDelay,
		retryMaxDelay:      DefaultRetryMaxDelay,
		realtimeMinBackoff: time.Second,
		realtimeMaxBackoff: 30 * time.Second,
	}
	c.baseURL, c.baseURLErr = NormalizeBaseURL(baseURL)

	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}

	// Restrict redirects to the original origin, including the scheme.
	client := *c.httpClient
	checkRedirect := client.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		origin := via[0].URL
		if req.URL.Scheme != origin.Scheme || !strings.EqualFold(req.URL.Host, origin.Host) || len(via) >= 10 {
			return http.ErrUseLastResponse
		}
		if checkRedirect != nil {
			return checkRedirect(req, via)
		}
		return nil
	}
	c.httpClient = &client
	// SSE connections are long-lived: no overall timeout, cancellation via ctx.
	c.sseClient = &http.Client{
		Transport:     c.httpClient.Transport,
		CheckRedirect: c.httpClient.CheckRedirect,
		Jar:           c.httpClient.Jar,
	}

	return c
}

// NormalizeBaseURL validates and normalizes a PocketBase base URL.
func NormalizeBaseURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("pbclient: empty base URL")
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}

	u, err := url.Parse(s)
	if err != nil {
		return "", fmt.Errorf("pbclient: invalid base URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("pbclient: unsupported URL scheme %q", u.Scheme)
	}
	if u.Host == "" {
		return "", errors.New("pbclient: base URL has no host")
	}

	p := u.Path
	for {
		before := p
		p = strings.TrimRight(p, "/")
		p = strings.TrimSuffix(p, "/_")
		p = strings.TrimSuffix(p, "/api")
		if p == before {
			break
		}
	}

	u.Path = p
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	u.User = nil
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)

	if err := domain.ValidatePocketBaseURL(u.String()); err != nil {
		return "", err
	}
	return u.String(), nil
}

// BaseURL returns the normalized base URL.
func (c *Client) BaseURL() string { return c.baseURL }

// BaseURLError returns the base URL validation error (nil when valid).
func (c *Client) BaseURLError() error { return c.baseURLErr }

// SetToken sets (or clears with "") the users auth token. The user id is
// derived from the token claims (unverified, informational only).
func (c *Client) SetToken(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.setTokenLocked(token, "")
}

func (c *Client) setTokenLocked(token, userID string) {
	c.token = strings.TrimSpace(token)
	if userID == "" && c.token != "" {
		userID = tokenClaim(c.token, "id")
	}
	if c.token == "" {
		userID = ""
	}
	c.userID = userID
}

// Token returns the current auth token ("" when not authenticated).
func (c *Client) Token() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.token
}

// UserID returns the authenticated users record id ("" when unknown).
func (c *Client) UserID() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.userID
}

// TokenExpiry returns the "exp" claim of the current token (zero when unknown).
func (c *Client) TokenExpiry() time.Time {
	return TokenExpiry(c.Token())
}

// TokenExpiry reads an unverified JWT claim solely for refresh scheduling.
func TokenExpiry(tok string) time.Time {
	if tok == "" {
		return time.Time{}
	}
	exp := tokenClaim(tok, "exp")
	if exp == "" {
		return time.Time{}
	}
	sec, err := strconv.ParseFloat(exp, 64)
	if err != nil || sec <= 0 {
		return time.Time{}
	}
	return time.Unix(int64(sec), 0).UTC()
}

// tokenClaim extracts a top-level claim from a JWT without verifying it.
func tokenClaim(token, claim string) string {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return ""
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		return ""
	}
	switch v := claims[claim].(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	default:
		return ""
	}
}

// -------------------------------------------------------------------
// Errors
// -------------------------------------------------------------------

// ErrNotAuthenticated is returned when an authenticated call has no token.
var ErrNotAuthenticated = errors.New("pbclient: not authenticated")

// APIError is a non-2xx PocketBase response.
type APIError struct {
	Status  int            `json:"status"`
	Message string         `json:"message"`
	Data    map[string]any `json:"data,omitempty"`
	// Method and Path identify the failed request (no query string, no secrets).
	Method string `json:"-"`
	Path   string `json:"-"`
}

func (e *APIError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = http.StatusText(e.Status)
	}
	return fmt.Sprintf("pbclient: %s %s: %d %s", e.Method, e.Path, e.Status, msg)
}

// StatusCode returns the HTTP status of err when it is (or wraps) an *APIError, else 0.
func StatusCode(err error) int {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.Status
	}
	return 0
}

// IsUnauthorized reports whether err is a 401 (expired/invalid token).
func IsUnauthorized(err error) bool { return StatusCode(err) == http.StatusUnauthorized }

// IsForbidden reports whether err is a 403.
func IsForbidden(err error) bool { return StatusCode(err) == http.StatusForbidden }

// IsNotFound reports whether err is a 404.
func IsNotFound(err error) bool { return StatusCode(err) == http.StatusNotFound }

// -------------------------------------------------------------------
// Request plumbing
// -------------------------------------------------------------------

type request struct {
	method      string
	path        string // absolute API path, e.g. "/api/shw/health"
	query       url.Values
	body        []byte
	contentType string
	auth        bool // attach the Authorization header (fail fast if missing)
	retry       bool // safe/idempotent: retry on transient failures
	accept      string
}

func (c *Client) endpoint(path string, query url.Values) (string, error) {
	if c.baseURLErr != nil {
		return "", c.baseURLErr
	}
	u := c.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	return u, nil
}

func isRetryableStatus(status int) bool {
	switch status {
	case http.StatusTooManyRequests, // 429
		http.StatusBadGateway,         // 502
		http.StatusServiceUnavailable, // 503
		http.StatusGatewayTimeout,     // 504
		524:                           // Cloudflare: a timeout occurred
		return true
	}
	return false
}

func isRetryableNetErr(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	var opErr *net.OpError
	return errors.As(err, &opErr)
}

func (c *Client) backoff(attempt int, resp *http.Response) time.Duration {
	if resp != nil {
		if ra := strings.TrimSpace(resp.Header.Get("Retry-After")); ra != "" {
			if secs, err := strconv.Atoi(ra); err == nil && secs >= 0 {
				d := time.Duration(secs) * time.Second
				if d > c.retryMaxDelay {
					d = c.retryMaxDelay
				}
				return d
			}
		}
	}
	d := c.retryBaseDelay << uint(attempt)
	if d <= 0 || d > c.retryMaxDelay {
		d = c.retryMaxDelay
	}
	return d
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// do executes req and returns a 2xx response (caller closes the body) or an error.
func (c *Client) do(ctx context.Context, req request) (*http.Response, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	endpoint, err := c.endpoint(req.path, req.query)
	if err != nil {
		return nil, err
	}

	token := c.Token()
	if req.auth && token == "" {
		return nil, ErrNotAuthenticated
	}

	attempts := 1
	if req.retry {
		attempts += c.maxRetries
	}

	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		var body io.Reader
		if req.body != nil {
			body = bytes.NewReader(req.body)
		}
		httpReq, err := http.NewRequestWithContext(ctx, req.method, endpoint, body)
		if err != nil {
			return nil, fmt.Errorf("pbclient: build request: %w", err)
		}
		if req.contentType != "" {
			httpReq.Header.Set("Content-Type", req.contentType)
		}
		if req.accept != "" {
			httpReq.Header.Set("Accept", req.accept)
		} else {
			httpReq.Header.Set("Accept", "application/json")
		}
		if c.userAgent != "" {
			httpReq.Header.Set("User-Agent", c.userAgent)
		}
		if token != "" {
			httpReq.Header.Set("Authorization", token)
		}

		resp, err := c.httpClient.Do(httpReq)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			retryable := isRetryableNetErr(err)
			// strip *url.Error so query values (e.g. file tokens) never reach logs
			var urlErr *url.Error
			if errors.As(err, &urlErr) && urlErr.Err != nil {
				err = urlErr.Err
			}
			lastErr = fmt.Errorf("pbclient: %s %s: %w", req.method, req.path, err)
			if attempt+1 < attempts && retryable {
				if err := sleepCtx(ctx, c.backoff(attempt, nil)); err != nil {
					return nil, err
				}
				continue
			}
			return nil, lastErr
		}

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return resp, nil
		}

		apiErr := readAPIError(resp, req.method, req.path)
		lastErr = apiErr
		if attempt+1 < attempts && isRetryableStatus(resp.StatusCode) {
			if err := sleepCtx(ctx, c.backoff(attempt, resp)); err != nil {
				return nil, err
			}
			continue
		}
		return nil, apiErr
	}

	return nil, lastErr
}

func readAPIError(resp *http.Response, method, path string) *APIError {
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
	apiErr := &APIError{Status: resp.StatusCode, Method: method, Path: path}
	var parsed APIError
	if len(raw) > 0 && json.Unmarshal(raw, &parsed) == nil {
		apiErr.Message = parsed.Message
		apiErr.Data = parsed.Data
	}
	if apiErr.Message == "" {
		apiErr.Message = http.StatusText(resp.StatusCode)
	}
	return apiErr
}

// doJSON sends an optional JSON body and decodes an optional JSON response.
func (c *Client) doJSON(ctx context.Context, method, path string, query url.Values, in, out any, auth, retry bool) error {
	req := request{method: method, path: path, query: query, auth: auth, retry: retry}
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("pbclient: encode request: %w", err)
		}
		req.body = raw
		req.contentType = "application/json"
	}
	resp, err := c.do(ctx, req)
	if err != nil {
		return err
	}
	return decodeJSON(resp, out, method, path)
}

func decodeJSON(resp *http.Response, out any, method, path string) error {
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBodyBytes))
		return nil
	}
	dec := json.NewDecoder(io.LimitReader(resp.Body, maxJSONResponseBytes))
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("pbclient: %s %s: decode response: %w", method, path, err)
	}
	return nil
}
