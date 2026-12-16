package pbclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// AuthWithPassword authenticates a users-collection account and stores the token.
// Never retried automatically (avoids amplifying auth rate limits).
func (c *Client) AuthWithPassword(ctx context.Context, identity, password string) (AuthResult, error) {
	var out AuthResult
	identity = strings.TrimSpace(identity)
	if identity == "" || password == "" {
		return out, errors.New("pbclient: identity and password are required")
	}
	body := map[string]string{"identity": identity, "password": password}
	err := c.doJSON(ctx, http.MethodPost, "/api/collections/"+UsersCollection+"/auth-with-password", nil, body, &out, false, false)
	if err != nil {
		return AuthResult{}, err
	}
	if out.Token == "" {
		return AuthResult{}, errors.New("pbclient: auth response has no token")
	}
	c.mu.Lock()
	c.setTokenLocked(out.Token, out.Record.ID)
	c.mu.Unlock()
	return out, nil
}

// AuthRefresh renews the current token. On 401 the stored token is cleared.
func (c *Client) AuthRefresh(ctx context.Context) (AuthResult, error) {
	var out AuthResult
	err := c.doJSON(ctx, http.MethodPost, "/api/collections/"+UsersCollection+"/auth-refresh", nil, nil, &out, true, true)
	if err != nil {
		if IsUnauthorized(err) {
			c.SetToken("")
		}
		return AuthResult{}, err
	}
	if out.Token == "" {
		return AuthResult{}, errors.New("pbclient: auth refresh response has no token")
	}
	c.mu.Lock()
	c.setTokenLocked(out.Token, out.Record.ID)
	c.mu.Unlock()
	return out, nil
}

// Health calls the public GET /api/shw/health.
func (c *Client) Health(ctx context.Context) (HealthResponse, error) {
	var out HealthResponse
	err := c.doJSON(ctx, http.MethodGet, "/api/shw/health", nil, nil, &out, false, true)
	return out, err
}

// Bootstrap calls GET /api/shw/bootstrap.
func (c *Client) Bootstrap(ctx context.Context) (BootstrapResponse, error) {
	return c.BootstrapDevice(ctx, BootstrapOptions{})
}

// BootstrapDevice is Bootstrap that also registers/heartbeats the device in shw_devices.
func (c *Client) BootstrapDevice(ctx context.Context, opts BootstrapOptions) (BootstrapResponse, error) {
	var out BootstrapResponse
	q := url.Values{}
	if v := strings.TrimSpace(opts.DeviceID); v != "" {
		q.Set("deviceId", v)
	}
	if v := strings.TrimSpace(opts.DeviceName); v != "" {
		q.Set("deviceName", v)
	}
	if v := strings.TrimSpace(opts.AppVersion); v != "" {
		q.Set("appVersion", v)
	}
	err := c.doJSON(ctx, http.MethodGet, "/api/shw/bootstrap", q, nil, &out, true, true)
	return out, err
}

// SaveKeys upserts the user's AI keys (nil fields are left untouched).
func (c *Client) SaveKeys(ctx context.Context, update KeysUpdate) (KeysStatus, error) {
	var out KeysStatus
	err := c.doJSON(ctx, http.MethodPut, "/api/shw/keys", nil, update, &out, true, true)
	return out, err
}

// Push uploads local changes. It is retried on transient failures because the
// server deduplicates by (owner, deviceId, opId).
func (c *Client) Push(ctx context.Context, req PushRequest) (PushResponse, error) {
	var out PushResponse
	if strings.TrimSpace(req.DeviceID) == "" {
		return out, errors.New("pbclient: push requires a device id")
	}
	if len(req.Changes) > MaxPushChanges {
		return out, fmt.Errorf("pbclient: push has %d changes (max %d per request)", len(req.Changes), MaxPushChanges)
	}
	if req.Changes == nil {
		req.Changes = []Change{}
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return out, fmt.Errorf("pbclient: encode push: %w", err)
	}
	if len(raw) > MaxPushBodyBytes {
		return out, fmt.Errorf("pbclient: push body is %d bytes (max %d)", len(raw), MaxPushBodyBytes)
	}
	resp, err := c.do(ctx, request{
		method:      http.MethodPost,
		path:        "/api/shw/sync/push",
		body:        raw,
		contentType: "application/json",
		auth:        true,
		retry:       true,
	})
	if err != nil {
		return out, err
	}
	err = decodeJSON(resp, &out, http.MethodPost, "/api/shw/sync/push")
	return out, err
}

// Pull fetches journaled changes with seq > cursor (limit <= 0 uses the server default).
func (c *Client) Pull(ctx context.Context, cursor int64, limit int) (PullResponse, error) {
	var out PullResponse
	if cursor < 0 {
		cursor = 0
	}
	q := url.Values{}
	q.Set("cursor", strconv.FormatInt(cursor, 10))
	if limit > 0 {
		if limit > MaxPullLimit {
			limit = MaxPullLimit
		}
		q.Set("limit", strconv.Itoa(limit))
	}
	err := c.doJSON(ctx, http.MethodGet, "/api/shw/sync/pull", q, nil, &out, true, true)
	return out, err
}

// FullSnapshot fetches every live record plus templates (fresh PC / restore all).
// Apply the records, then continue with Pull(resp.Cursor, ...).
func (c *Client) FullSnapshot(ctx context.Context) (FullSnapshotResponse, error) {
	var out FullSnapshotResponse
	err := c.doJSON(ctx, http.MethodGet, "/api/shw/sync/snapshot/full", nil, nil, &out, true, true)
	return out, err
}
