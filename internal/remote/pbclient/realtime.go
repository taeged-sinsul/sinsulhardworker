package pbclient

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// maxSSEEventBytes caps a single SSE event (records carry up to 2 MiB payloads).
const maxSSEEventBytes = 8 << 20

// SubscribeRealtime connects to /api/realtime (SSE), subscribes to topics
// (e.g. "shw_sync_changes/*", "shw_signals/*") with the current users token
// and dispatches every message to onEvent until ctx is cancelled.
//
// Dropped connections (PocketBase idle timeout, Cloudflare 100 s limit,
// network loss) are re-established with exponential backoff and the
// subscriptions are re-submitted; every successful (re)connect delivers a
// "PB_CONNECT" event so the caller can Pull to catch up.
//
// It returns nil on clean cancellation, or a non-nil error when it cannot
// continue (no token, 401/403 on subscribe, invalid arguments).
// onEvent is called sequentially from the reading goroutine.
func (c *Client) SubscribeRealtime(ctx context.Context, topics []string, onEvent func(RealtimeEvent)) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if onEvent == nil {
		return errors.New("pbclient: onEvent callback is required")
	}
	clean := make([]string, 0, len(topics))
	for _, t := range topics {
		if t = strings.TrimSpace(t); t != "" {
			clean = append(clean, t)
		}
	}
	if len(clean) == 0 {
		return errors.New("pbclient: at least one realtime topic is required")
	}
	if c.baseURLErr != nil {
		return c.baseURLErr
	}

	delay := c.realtimeMinBackoff
	for {
		if ctx.Err() != nil {
			return nil
		}

		connected, err := c.realtimeSession(ctx, clean, onEvent)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil && isFatalRealtimeErr(err) {
			return err
		}
		if connected {
			delay = c.realtimeMinBackoff // healthy session: reset the backoff
		}

		if sleepCtx(ctx, delay) != nil {
			return nil
		}
		delay *= 2
		if delay > c.realtimeMaxBackoff {
			delay = c.realtimeMaxBackoff
		}
	}
}

func isFatalRealtimeErr(err error) bool {
	if errors.Is(err, ErrNotAuthenticated) {
		return true
	}
	switch StatusCode(err) {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return true
	}
	return false
}

// realtimeSession runs a single SSE connection. connected reports whether the
// PB_CONNECT handshake and subscription succeeded.
func (c *Client) realtimeSession(ctx context.Context, topics []string, onEvent func(RealtimeEvent)) (connected bool, err error) {
	if c.Token() == "" {
		return false, ErrNotAuthenticated
	}

	sessCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	endpoint := c.baseURL + "/api/realtime"
	req, err := http.NewRequestWithContext(sessCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")
	if c.userAgent != "" {
		req.Header.Set("User-Agent", c.userAgent)
	}

	resp, err := c.sseClient.Do(req)
	if err != nil {
		return false, fmt.Errorf("pbclient: realtime connect: %w", stripURLError(err))
	}
	if resp.StatusCode != http.StatusOK {
		return false, readAPIError(resp, http.MethodGet, "/api/realtime")
	}
	defer resp.Body.Close()

	reader := bufio.NewReaderSize(resp.Body, 64<<10)
	for {
		ev, err := readSSEEvent(reader)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return connected, nil
			}
			return connected, fmt.Errorf("pbclient: realtime read: %w", err)
		}
		if ev == nil {
			continue
		}

		if ev.Topic == "PB_CONNECT" {
			var hello struct {
				ClientID string `json:"clientId"`
			}
			if err := json.Unmarshal(ev.Data, &hello); err != nil || hello.ClientID == "" {
				return connected, errors.New("pbclient: realtime: invalid PB_CONNECT payload")
			}
			if err := c.setRealtimeSubscriptions(sessCtx, hello.ClientID, topics); err != nil {
				return connected, err
			}
			connected = true
			ev.ClientID = hello.ClientID
			onEvent(*ev)
			continue
		}

		if !connected {
			continue // ignore anything before the handshake completed
		}

		var msg struct {
			Action string          `json:"action"`
			Record json.RawMessage `json:"record"`
		}
		if json.Unmarshal(ev.Data, &msg) == nil {
			ev.Action = msg.Action
			ev.Record = msg.Record
		}
		onEvent(*ev)
	}
}

func (c *Client) setRealtimeSubscriptions(ctx context.Context, clientID string, topics []string) error {
	body := map[string]any{"clientId": clientID, "subscriptions": topics}
	return c.doJSON(ctx, http.MethodPost, "/api/realtime", nil, body, nil, true, true)
}

// readSSEEvent reads one SSE event; it returns (nil, nil) for comment-only or
// empty blocks.
func readSSEEvent(r *bufio.Reader) (*RealtimeEvent, error) {
	var (
		ev      RealtimeEvent
		data    bytes.Buffer
		hasData bool
		seen    bool
		total   int
	)
	for {
		line, err := r.ReadBytes('\n')
		total += len(line)
		if total > maxSSEEventBytes {
			return nil, errors.New("SSE event too large")
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil, io.EOF // drop a partial trailing event
			}
			return nil, err
		}

		line = bytes.TrimRight(line, "\r\n")
		if len(line) == 0 {
			if !seen {
				continue
			}
			if !hasData && ev.Topic == "" {
				return nil, nil
			}
			ev.Data = json.RawMessage(append([]byte(nil), data.Bytes()...))
			if ev.Topic == "" {
				ev.Topic = "message"
			}
			return &ev, nil
		}
		if line[0] == ':' {
			continue // comment / keep-alive
		}

		seen = true
		field, value := line, []byte(nil)
		if i := bytes.IndexByte(line, ':'); i >= 0 {
			field = line[:i]
			value = line[i+1:]
			if len(value) > 0 && value[0] == ' ' {
				value = value[1:]
			}
		}
		switch string(field) {
		case "event":
			ev.Topic = string(value)
		case "id":
			ev.ID = string(value)
		case "data":
			if hasData {
				data.WriteByte('\n')
			}
			data.Write(value)
			hasData = true
		}
	}
}

// stripURLError drops *url.Error wrapping so URLs never reach logs.
func stripURLError(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		return urlErr.Err
	}
	return err
}
