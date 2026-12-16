package flow

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Credentials is implemented by windows.Credentials. Load returns an owned buffer.
type Credentials interface{ Load(string) ([]byte, error) }

type DirectClient struct {
	BaseURL, ItemsPath, PublishPath string
	Credentials                     Credentials
	HTTP                            *http.Client
}

func (c *DirectClient) endpoint(path string) (string, error) {
	base, err := url.Parse(c.BaseURL)
	if err != nil || base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" ||
		(base.Scheme != "https" && !(base.Scheme == "http" && (strings.EqualFold(base.Hostname(), "localhost") || net.ParseIP(base.Hostname()).IsLoopback()))) {
		return "", errors.New("Flow requires HTTPS or loopback HTTP")
	}
	rel, err := url.Parse(path)
	if err != nil || rel.Path == "" || rel.IsAbs() || rel.Host != "" || rel.User != nil || rel.Fragment != "" || strings.Contains(rel.Path, "\\") || strings.HasPrefix(rel.Path, "//") {
		return "", errors.New("invalid Flow endpoint path")
	}
	for _, part := range strings.Split(rel.Path, "/") {
		if part == ".." {
			return "", errors.New("invalid Flow path traversal")
		}
	}
	base.Path = strings.TrimRight(base.Path, "/") + "/" + strings.TrimLeft(rel.Path, "/")
	base.RawPath = ""
	base.RawQuery = rel.RawQuery
	return base.String(), nil
}

func (c *DirectClient) do(ctx context.Context, path string, publish *PublishRequest, out any) error {
	target, err := c.endpoint(path)
	if err != nil {
		return err
	}
	method := http.MethodGet
	var body io.Reader
	if publish != nil {
		method = http.MethodPost
		b, err := json.Marshal(publish)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return err
	}
	if c.Credentials == nil {
		return errors.New("missing Flow credentials")
	}
	key, err := c.Credentials.Load("flow_api_key")
	defer clear(key)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("missing Flow API key")
	}
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(key)) == 0 {
		return errors.New("missing Flow API key")
	}
	req.Header.Set("Authorization", "Bearer "+string(key))
	req.Header.Set("Accept", "application/json")
	if publish != nil {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", publish.IdempotencyKey)
	}
	var client http.Client
	if c.HTTP != nil {
		client = *c.HTTP
	}
	if client.Timeout == 0 {
		client.Timeout = 30 * time.Second
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("Flow network request failed")
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("Flow HTTP %d", res.StatusCode)
	}
	const limit = 8 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return err
	}
	if len(data) > limit || json.Unmarshal(data, out) != nil {
		return errors.New("invalid Flow response")
	}
	return nil
}

func (c *DirectClient) FetchItems(ctx context.Context) ([]Item, error) {
	var raw json.RawMessage
	if err := c.do(ctx, c.ItemsPath, nil, &raw); err != nil {
		return nil, err
	}
	// Accept both an array and an items envelope from the configured API.
	if len(raw) > 0 && raw[0] == '{' {
		var page struct {
			Items json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, err
		}
		raw = page.Items
	}
	var items []Item
	if json.Unmarshal(raw, &items) != nil || items == nil {
		return nil, errors.New("missing Flow items")
	}
	for _, ev := range items {
		if ev.ID == "" {
			return nil, errors.New("invalid Flow item")
		}
	}
	return items, nil
}

// Publish passes the same key in the body and header on every retry. The
// configured endpoint must atomically replay receipts for repeated keys.
func (c *DirectClient) Publish(ctx context.Context, p PublishRequest) (PublishReceipt, error) {
	var receipt PublishReceipt
	if strings.TrimSpace(p.ProjectRef) == "" || strings.TrimSpace(p.Title) == "" || strings.TrimSpace(p.IdempotencyKey) == "" {
		return receipt, errors.New("missing Flow publish fields")
	}
	endpoint := c.PublishPath
	if strings.Contains(endpoint, "{projectRef}") {
		if strings.ContainsAny(p.ProjectRef, "/\\") || p.ProjectRef == "." || p.ProjectRef == ".." {
			return receipt, errors.New("invalid project reference")
		}
		endpoint = strings.ReplaceAll(endpoint, "{projectRef}", url.PathEscape(p.ProjectRef))
	}
	if p.AttachmentNames == nil {
		p.AttachmentNames = []string{}
	}
	if err := c.do(ctx, endpoint, &p, &receipt); err != nil {
		return PublishReceipt{}, err
	}
	if receipt.ID == "" || (receipt.IdempotencyKey != "" && receipt.IdempotencyKey != p.IdempotencyKey) {
		return PublishReceipt{}, errors.New("invalid Flow receipt")
	}
	receipt.IdempotencyKey = p.IdempotencyKey
	return receipt, nil
}
