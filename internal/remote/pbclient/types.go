package pbclient

import (
	"encoding/json"
	"strings"
	"time"
)

// Server-side limits mirrored from shw_sync.pb.js.
const (
	MaxPushChanges   = 500
	MaxPushBodyBytes = 5 << 20
	MaxPayloadBytes  = 2 << 20
	DefaultPullLimit = 200
	MaxPullLimit     = 1000
)

// Template kinds accepted by the shw_templates collection.
const (
	TemplateKindPersonalMarkdown = "personal_md"
	TemplateKindCompanyXLSX      = "company_xlsx"
)

// Collection names created by pb_migrations/1765900000_shw_init.js.
const (
	CollectionTemplates       = "shw_templates"
	CollectionAttachments     = "shw_attachments"
	CollectionDeviceSnapshots = "shw_device_snapshots"
	CollectionSyncChanges     = "shw_sync_changes"
	CollectionSignals         = "shw_signals"
)

// Op is a sync change operation.
type Op string

const (
	OpUpsert Op = "upsert"
	OpDelete Op = "delete"
)

// AuthRecord is the subset of the users auth record the app needs.
type AuthRecord struct {
	ID             string `json:"id"`
	CollectionID   string `json:"collectionId"`
	CollectionName string `json:"collectionName"`
	Email          string `json:"email"`
	Name           string `json:"name,omitempty"`
	Verified       bool   `json:"verified"`
}

// AuthResult is the PocketBase auth response.
type AuthResult struct {
	Token  string     `json:"token"`
	Record AuthRecord `json:"record"`
}

// HealthResponse is returned by GET /api/shw/health.
type HealthResponse struct {
	OK         bool   `json:"ok"`
	Service    string `json:"service"`
	Version    int    `json:"version"`
	ServerTime string `json:"serverTime"`
}

// AIKeys holds the resolved provider keys returned by bootstrap. Source is
// "user" (saved from the app), "env" (server environment fallback) or ""
// (not configured).
//
// Flow is ONLY the user's own saved Flow API key (FlowSource "user" or ""):
// the server never exports its SHW_FLOW_API_KEY fallback.
type AIKeys struct {
	OpenAI       string `json:"openai"`
	Gemini       string `json:"gemini"`
	Flow         string `json:"flow,omitempty"`
	OpenAISource string `json:"openaiSource,omitempty"`
	GeminiSource string `json:"geminiSource,omitempty"`
	FlowSource   string `json:"flowSource,omitempty"`
}

// BootstrapKeys is the "keys" object of GET /api/shw/bootstrap.
type BootstrapKeys = AIKeys

// TemplateMeta describes a shw_templates record (file is a protected file name).
type TemplateMeta struct {
	ID         string `json:"id"`
	Collection string `json:"collection,omitempty"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	SHA256     string `json:"sha256"`
	File       string `json:"file"`
	UpdatedAt  string `json:"updatedAt"`
}

// SnapshotMeta describes a shw_device_snapshots record.
type SnapshotMeta struct {
	ID         string `json:"id"`
	Collection string `json:"collection,omitempty"`
	DeviceID   string `json:"deviceId"`
	SHA256     string `json:"sha256"`
	SizeBytes  int64  `json:"sizeBytes"`
	File       string `json:"file"`
	CreatedAt  string `json:"createdAt"`
}

// BootstrapResponse is returned by GET /api/shw/bootstrap.
type BootstrapResponse struct {
	APIVersion     int            `json:"apiVersion"`
	UserID         string         `json:"userId"`
	Email          string         `json:"email"`
	Cursor         int64          `json:"cursor"`
	ServerTime     string         `json:"serverTime"`
	Keys           BootstrapKeys  `json:"keys"`
	Templates      []TemplateMeta `json:"templates"`
	LatestSnapshot *SnapshotMeta  `json:"latestSnapshot"`
}

// BootstrapOptions optionally registers/heartbeats the calling device.
type BootstrapOptions struct {
	DeviceID   string
	DeviceName string
	AppVersion string
}

// KeysUpdate updates the user's saved AI/Flow keys. A nil field is left
// untouched; a pointer to "" clears the saved key (env fallback then applies).
type KeysUpdate struct {
	OpenAI *string `json:"openai,omitempty"`
	Gemini *string `json:"gemini,omitempty"`
	Flow   *string `json:"flow,omitempty"`
}

// KeysStatus is returned by PUT /api/shw/keys (effective availability, no secrets).
type KeysStatus struct {
	OK           bool   `json:"ok"`
	HasOpenAI    bool   `json:"hasOpenAI"`
	HasGemini    bool   `json:"hasGemini"`
	HasFlow      bool   `json:"hasFlow"`
	OpenAISource string `json:"openaiSource,omitempty"`
	GeminiSource string `json:"geminiSource,omitempty"`
	FlowSource   string `json:"flowSource,omitempty"`
}

// Change is a single local mutation pushed to the server.
type Change struct {
	OpID         string          `json:"opId"`
	EntityType   string          `json:"entityType"`
	UID          string          `json:"uid"`
	Op           Op              `json:"op"`
	BaseRevision int64           `json:"baseRevision"`
	DeletedAt    string          `json:"deletedAt,omitempty"`
	Payload      json.RawMessage `json:"payload,omitempty"`
	// Force skips the server revision check (last-writer-wins); use only for
	// explicit conflict resolution.
	Force bool `json:"force,omitempty"`
}

// PushRequest is the body of POST /api/shw/sync/push.
type PushRequest struct {
	DeviceID string   `json:"deviceId"`
	Changes  []Change `json:"changes"`
}

// PushResult reports the applied revision/seq of an accepted change.
type PushResult struct {
	OpID       string `json:"opId"`
	EntityType string `json:"entityType"`
	UID        string `json:"uid"`
	Revision   int64  `json:"revision"`
	Seq        int64  `json:"seq"`
	Duplicate  bool   `json:"duplicate"`
}

// Conflict reports a rejected change together with the current server state.
// Conflicting ops are NOT journaled, so the same opId may be retried after a rebase.
type Conflict struct {
	OpID            string          `json:"opId"`
	EntityType      string          `json:"entityType"`
	UID             string          `json:"uid"`
	Reason          string          `json:"reason"`
	BaseRevision    int64           `json:"baseRevision"`
	ServerRevision  int64           `json:"serverRevision"`
	ServerDeletedAt string          `json:"serverDeletedAt"`
	ServerPayload   json.RawMessage `json:"serverPayload"`
}

// PushResponse is returned by POST /api/shw/sync/push.
type PushResponse struct {
	Accepted  []string     `json:"accepted"`
	Results   []PushResult `json:"results"`
	Conflicts []Conflict   `json:"conflicts"`
	Cursor    int64        `json:"cursor"`
}

// RemoteChange is a journaled change returned by pull.
type RemoteChange struct {
	Seq        int64           `json:"seq"`
	DeviceID   string          `json:"deviceId"`
	OpID       string          `json:"opId"`
	EntityType string          `json:"entityType"`
	UID        string          `json:"uid"`
	Op         Op              `json:"op"`
	Revision   int64           `json:"revision"`
	DeletedAt  string          `json:"deletedAt"`
	Payload    json.RawMessage `json:"payload"`
	CreatedAt  string          `json:"createdAt"`
}

// PullResponse is returned by GET /api/shw/sync/pull.
type PullResponse struct {
	Changes    []RemoteChange `json:"changes"`
	NextCursor int64          `json:"nextCursor"`
	HasMore    bool           `json:"hasMore"`
	// LatestCursor is the newest server seq; a local cursor greater than this
	// means the server journal was reset and a full snapshot is required.
	LatestCursor int64 `json:"latestCursor"`
}

// RemoteRecord is a live (non-deleted) synced entity.
type RemoteRecord struct {
	EntityType string          `json:"entityType"`
	UID        string          `json:"uid"`
	Revision   int64           `json:"revision"`
	DeletedAt  string          `json:"deletedAt"`
	UpdatedAt  string          `json:"updatedAt"`
	Payload    json.RawMessage `json:"payload"`
}

// FullSnapshotResponse is returned by GET /api/shw/sync/snapshot/full.
type FullSnapshotResponse struct {
	Cursor     int64          `json:"cursor"`
	ServerTime string         `json:"serverTime"`
	Records    []RemoteRecord `json:"records"`
	Templates  []TemplateMeta `json:"templates"`
}

// RealtimeEvent is a single SSE message from /api/realtime.
//
// Topic is the SSE event name: "PB_CONNECT" on every (re)connect (ClientID is
// set; callers should pull to catch up on anything missed while offline), or
// the subscribed topic (e.g. "shw_sync_changes/*") for record events.
type RealtimeEvent struct {
	ID       string          `json:"-"`
	Topic    string          `json:"-"`
	ClientID string          `json:"clientId,omitempty"`
	Action   string          `json:"action,omitempty"` // create | update | delete
	Record   json.RawMessage `json:"record,omitempty"`
	Data     json.RawMessage `json:"-"` // raw SSE data payload
}

// ParseTime parses timestamps produced by the SHW hooks / PocketBase
// (RFC3339 or "2006-01-02 15:04:05.000Z"). Empty input yields the zero time.
func ParseTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), nil
	}
	t, err := time.Parse("2006-01-02 15:04:05.000Z07:00", s)
	if err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}
