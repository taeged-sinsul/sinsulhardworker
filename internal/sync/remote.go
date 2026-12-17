// Package sync coordinates offline SQLite edits with an authenticated remote.
package sync

import (
	"context"
	"errors"
	"time"

	"sinsulhardworker/internal/store/sqlite"
)

const (
	TokenSecretKey   = "pocketbase_token"
	OpenAIKey        = "openai_api_key"
	GeminiKey        = "gemini_api_key"
	FlowKey          = "flow_api_key"
	PersonalTemplate = "personal_md"
	CompanyTemplate  = "company_xlsx"
)

var ErrAuthNeeded = errors.New("sign in to PocketBase")
var ErrUnauthorized = errors.New("PocketBase authorization expired")
var errJournalReset = errors.New("server journal reset")
var ErrConflict = errors.New("remote revisions changed repeatedly")
var ErrPayloadTooLarge = errors.New("sync payload exceeds 2 MiB")
var ErrOffline = errors.New("PocketBase network unavailable")

// SecretStore is implemented by windows.Credentials. Load returns an owned buffer.
type SecretStore interface {
	Save(name string, plain []byte) error
	Load(name string) ([]byte, error)
	Delete(name string) error
}

type Session struct {
	ServerURL, UserID, DeviceID string
	Token                       string `json:"-"`
}
type Auth struct {
	UserID string
	Token  string `json:"-"`
}
type Keys struct {
	OpenAI, Gemini, Flow                   string `json:"-"`
	OpenAISource, GeminiSource, FlowSource string `json:"-"`
}

// KeySources reports "user", "env", or "" (unknown or unavailable).
type KeySources struct{ OpenAI, Gemini, Flow string }

// KeysUpdate omits untouched providers. An explicit empty string clears a key.
type KeysUpdate struct {
	OpenAI, Gemini, Flow *string `json:"-"`
}
type Template struct {
	ID, Collection, Kind, Name, File, SHA256 string
	UpdatedAt                                time.Time
}
type Bootstrap struct {
	Cursor    int64
	Keys      Keys
	Templates []Template
}
type Page struct {
	Records []sqlite.SyncRecord
	Cursor  int64
	HasMore bool
}
type PushResult struct {
	Accepted  []string
	Revisions map[string]int64
	Conflicts map[string]sqlite.SyncRecord // rejected op ID -> current server record
}

// Remote adapters translate HTTP 401 to ErrUnauthorized. FullSnapshot returns
// all records in one Page. Upload methods consume files before returning.
type Remote interface {
	AuthWithPassword(ctx context.Context, serverURL, email, password string) (Auth, error)
	AuthRefresh(context.Context, Session) (Auth, error)
	Bootstrap(context.Context, Session) (Bootstrap, error)
	SaveKeys(context.Context, Session, KeysUpdate) error
	Push(context.Context, Session, []sqlite.OutboxOp) (PushResult, error)
	Pull(ctx context.Context, s Session, cursor int64, limit int) (Page, error)
	FullSnapshot(context.Context, Session) (Page, error)
	UploadTemplate(ctx context.Context, s Session, template Template, data []byte) error
	DownloadProtectedFile(context.Context, Session, Template) ([]byte, error)
	UploadDBSnapshot(ctx context.Context, s Session, path, sha256 string) error
}

type SyncSummary struct {
	Pushed, Pulled, Conflicts int
	Templates                 int
	Cursor                    int64
}
type RestoreSummary struct {
	Records, Templates, Keys int
	Cursor                   int64
}
type LoginResult struct {
	Restored bool
	Restore  RestoreSummary
	Sync     SyncSummary
}
