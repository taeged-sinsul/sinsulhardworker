package pbclient

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// Flow connector limits mirrored from server/pocketbase/pb_hooks/shw_flow.pb.js.
const (
	MaxFlowPublishBodyChars = 64 << 10
	MaxFlowAttachments      = 20
)

var idempotencyKeyRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:\-]{0,127}$`)

// FlowStatus reports whether the server-side Flow connector is usable.
// The API key itself never leaves the server.
type FlowStatus struct {
	Configured            bool   `json:"configured"`
	BaseURL               string `json:"baseUrl"` // scheme + host only
	HasKey                bool   `json:"hasKey"`
	KeySource             string `json:"keySource"` // "user", "env" or ""
	ItemsPathConfigured   bool   `json:"itemsPathConfigured"`
	PublishPathConfigured bool   `json:"publishPathConfigured"`
}

// FlowItem is a normalized Flow calendar/task/post item.
type FlowItem struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Project string `json:"project"`
	Title   string `json:"title"`
	DueAt   string `json:"dueAt"`
	EndsAt  string `json:"endsAt"`
	URL     string `json:"url"`
	Summary string `json:"summary"`
}

// FlowItemsOptions selects the upstream path and pass-through filters.
// Path "" uses the server's SHW_FLOW_ITEMS_PATH.
type FlowItemsOptions struct {
	Path    string
	Kind    string
	Project string
	From    string
	To      string
	Page    string
	Limit   string
	Cursor  string
	Query   string
}

// FlowPublishRequest is an explicit, user-approved publish.
// IdempotencyKey is required; repeating it returns the original result.
type FlowPublishRequest struct {
	ProjectRef     string   `json:"projectRef"`
	Title          string   `json:"title"`
	Body           string   `json:"body"`
	AttachmentKeys []string `json:"attachmentKeys,omitempty"`
	IdempotencyKey string   `json:"idempotencyKey"`
}

// FlowPublishResult is returned by FlowPublish.
type FlowPublishResult struct {
	OK         bool   `json:"ok"`
	ExternalID string `json:"externalId"`
	URL        string `json:"url"`
	Duplicate  bool   `json:"duplicate"`
}

// IsFlowNotConfigured reports whether err means the Flow connector (base URL,
// key or path) is not configured on the server (503 / 412).
func IsFlowNotConfigured(err error) bool {
	s := StatusCode(err)
	return s == http.StatusServiceUnavailable || s == http.StatusPreconditionFailed
}

// FlowStatus calls GET /api/shw/flow/status.
func (c *Client) FlowStatus(ctx context.Context) (FlowStatus, error) {
	var out FlowStatus
	err := c.doJSON(ctx, http.MethodGet, "/api/shw/flow/status", nil, nil, &out, true, true)
	return out, err
}

// FlowItems proxies the configured Flow items endpoint and returns normalized items.
//
// It is not auto-retried: a 503 here means "not configured", not a transient outage.
func (c *Client) FlowItems(ctx context.Context, opts FlowItemsOptions) ([]FlowItem, error) {
	q := url.Values{}
	if p := strings.TrimSpace(opts.Path); p != "" {
		if !strings.HasPrefix(p, "/") || strings.Contains(p, "//") || strings.Contains(p, "..") || strings.ContainsAny(p, "?#\\ \r\n") {
			return nil, errors.New("pbclient: invalid Flow path")
		}
		q.Set("path", p)
	}
	for name, v := range map[string]string{
		"kind": opts.Kind, "project": opts.Project, "from": opts.From, "to": opts.To,
		"page": opts.Page, "limit": opts.Limit, "cursor": opts.Cursor, "q": opts.Query,
	} {
		if v = strings.TrimSpace(v); v != "" {
			q.Set(name, v)
		}
	}
	var out struct {
		Items []FlowItem `json:"items"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/shw/flow/items", q, nil, &out, true, false); err != nil {
		return nil, err
	}
	if out.Items == nil {
		out.Items = []FlowItem{}
	}
	return out.Items, nil
}

// FlowPublish posts to the configured Flow publish endpoint. Never auto-retried
// (a lost response could otherwise double-post); callers may safely retry with
// the SAME IdempotencyKey.
func (c *Client) FlowPublish(ctx context.Context, req FlowPublishRequest) (FlowPublishResult, error) {
	var out FlowPublishResult
	req.ProjectRef = strings.TrimSpace(req.ProjectRef)
	req.Title = strings.TrimSpace(req.Title)
	req.IdempotencyKey = strings.TrimSpace(req.IdempotencyKey)
	switch {
	case req.ProjectRef == "" || len(req.ProjectRef) > 500 || strings.ContainsAny(req.ProjectRef, "\r\n"):
		return out, errors.New("pbclient: invalid Flow project ref")
	case req.Title == "" || len([]rune(req.Title)) > 300:
		return out, errors.New("pbclient: invalid Flow title")
	case len([]rune(req.Body)) > MaxFlowPublishBodyChars:
		return out, errors.New("pbclient: Flow body is too long")
	case !idempotencyKeyRe.MatchString(req.IdempotencyKey):
		return out, errors.New("pbclient: a valid idempotency key is required")
	case len(req.AttachmentKeys) > MaxFlowAttachments:
		return out, errors.New("pbclient: too many Flow attachments")
	}
	for _, k := range req.AttachmentKeys {
		if err := ValidateS3Key(k); err != nil {
			return out, err
		}
	}
	err := c.doJSON(ctx, http.MethodPost, "/api/shw/flow/publish", nil, req, &out, true, false)
	return out, err
}
