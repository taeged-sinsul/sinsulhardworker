package sync

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"strings"
	"sync"
	"time"

	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/remote/pbclient"
	"sinsulhardworker/internal/store/sqlite"
)

type Engine struct {
	store         *sqlite.Store
	remote        Remote
	secrets       SecretStore
	dataDir       string
	gate          chan struct{}
	refreshAfter  time.Time       // guarded by gate, for short-lived refreshed JWTs
	reportTried   map[string]bool // guarded by mu: exports not in the archive, checked once per login
	reportRetry   time.Time       // guarded by mu: no archive access before this
	trigger       chan struct{}
	signalTrigger chan struct{}
	mu            sync.Mutex
	cancel        context.CancelFunc
	done          chan struct{}
	status        domain.SyncStatus
	keySources    KeySources
	notifications []domain.SyncStatus
	notifying     bool

	// Set before starting the engine. Invoked serially off the UI thread.
	OnStatus      func(domain.SyncStatus)
	OnFlowUpdated func()                 // post a UI refresh after a Flow cache change
	OnReports     func(p ReportProgress) // show downloads of saved journals, then refresh
	OnData        func()                 // post a UI refresh after receiving remote records
	OnSignals     func()                 // reconcile alarms after a batch creates signal work
}

func NewEngine(store *sqlite.Store, remote Remote, secrets SecretStore, dataDir string) *Engine {
	return &Engine{store: store, remote: remote, secrets: secrets, dataDir: dataDir, gate: make(chan struct{}, 1), trigger: make(chan struct{}, 1), signalTrigger: make(chan struct{}, 1)}
}

// KeySources returns the last known server sources for the current session.
func (e *Engine) KeySources() KeySources {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.keySources
}

func (e *Engine) session() (Session, error) {
	v, err := e.store.Settings()
	if err != nil {
		return Session{}, err
	}
	server, user, err := e.store.SyncAccount()
	if err != nil {
		return Session{}, err
	}
	if user == "" || server != v.PocketBaseURL {
		return Session{}, ErrAuthNeeded
	}
	if err := domain.ValidatePocketBaseURL(server); err != nil {
		return Session{}, err
	}
	token, err := e.secrets.Load(TokenSecretKey)
	defer clear(token)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && len(token) == 0) {
		return Session{}, ErrAuthNeeded
	}
	if err != nil {
		return Session{}, err
	}
	return Session{ServerURL: server, UserID: user, DeviceID: v.DeviceID, Token: string(token)}, nil
}

func (e *Engine) expire() error {
	e.mu.Lock()
	e.keySources = KeySources{}
	if e.cancel != nil {
		e.cancel()
	}
	e.mu.Unlock()
	return errors.Join(ErrAuthNeeded, e.secrets.Delete(TokenSecretKey))
}

// Logout waits for any in-flight refresh before deleting the token.
func (e *Engine) Logout() error {
	e.Stop()
	e.gate <- struct{}{}
	defer func() { <-e.gate }()
	if err := e.secrets.Delete(TokenSecretKey); err != nil {
		return err
	}
	e.mu.Lock()
	e.keySources = KeySources{}
	e.mu.Unlock()
	e.publish(false, false, false, "")
	return nil
}

func (e *Engine) LoggedIn() bool { _, err := e.session(); return err == nil }

func (e *Engine) saveSecret(name, value string) error {
	b := []byte(value)
	defer clear(b)
	return e.secrets.Save(name, b)
}

func (e *Engine) refreshDue(token string) bool {
	exp := pbclient.TokenExpiry(token)
	now := time.Now()
	return !exp.IsZero() && exp.Sub(now) < 24*time.Hour && (!now.Before(e.refreshAfter) || !now.Before(exp))
}

// Retry only the failed request. Push retries retain the original op IDs.
func request[T any](ctx context.Context, e *Engine, s *Session, fn func(context.Context, Session) (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if !e.refreshDue(s.Token) {
		result, err := fn(ctx, *s)
		if !errors.Is(err, ErrUnauthorized) {
			return result, err
		}
	}
	auth, err := e.remote.AuthRefresh(ctx, *s)
	if errors.Is(err, ErrUnauthorized) {
		return zero, e.expire()
	}
	if err != nil {
		return zero, err
	}
	if auth.Token == "" || (auth.UserID != "" && auth.UserID != s.UserID) {
		return zero, e.expire()
	}
	if err = e.saveSecret(TokenSecretKey, auth.Token); err != nil {
		return zero, err
	}
	s.Token = auth.Token
	// If even a newly issued token lasts less than a day, wait half of its
	// lifetime instead of refreshing again on every page in the same sync.
	e.refreshAfter = time.Time{}
	if ttl := time.Until(pbclient.TokenExpiry(auth.Token)); ttl > 0 && ttl < 48*time.Hour {
		e.refreshAfter = time.Now().Add(ttl / 2)
	}
	result, err := fn(ctx, *s)
	if errors.Is(err, ErrUnauthorized) {
		err = e.expire()
	}
	return result, err
}

func (e *Engine) send(ctx context.Context, s *Session, fn func(context.Context, Session) error) error {
	_, err := request(ctx, e, s, func(ctx context.Context, s Session) (struct{}, error) { return struct{}{}, fn(ctx, s) })
	return err
}

func (e *Engine) run(ctx context.Context, login, recordSync bool, fn func(*Session) error) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case e.gate <- struct{}{}:
	}
	defer func() { <-e.gate }()
	s, err := e.session()
	e.publish(true, false, err == nil, "")
	if login || err == nil {
		err = fn(&s)
	}
	// Never persist or display arbitrary remote errors, which can include
	// protected file URLs, auth headers or server response bodies.
	message := ""
	if err != nil {
		message = "PocketBase sync failed"
		var network net.Error
		switch {
		case errors.Is(err, ErrAuthNeeded), errors.Is(err, ErrUnauthorized):
			message = ErrAuthNeeded.Error()
		case errors.Is(err, ErrConflict):
			message = ErrConflict.Error()
		case errors.Is(err, ErrPayloadTooLarge):
			message = ErrPayloadTooLarge.Error()
		case errors.As(err, &network):
			message = ErrOffline.Error()
		}
	}
	if (recordSync || err != nil) && !errors.Is(err, context.Canceled) {
		if saveErr := e.store.RecordSyncResult(message); err == nil {
			err = saveErr
		}
	}
	e.publish(false, err == nil, s.Token != "" && !errors.Is(err, ErrAuthNeeded), message)
	return err
}

func (e *Engine) LoginAndSync(ctx context.Context, serverURL, email, password string) (result LoginResult, err error) {
	serverURL = domain.NormalizePocketBaseURL(serverURL)
	if err := domain.ValidatePocketBaseURL(serverURL); err != nil {
		return result, err
	}
	email = strings.TrimSpace(email)
	err = e.run(ctx, true, true, func(s *Session) error {
		auth, err := e.remote.AuthWithPassword(ctx, serverURL, email, password)
		if err != nil {
			return err
		}
		if auth.Token == "" || auth.UserID == "" {
			return ErrAuthNeeded
		}
		if err = e.store.BindAccount(serverURL, email, auth.UserID); err != nil {
			return err
		}
		if err = e.saveSecret(TokenSecretKey, auth.Token); err != nil {
			return err
		}
		device, err := e.store.DeviceID()
		if err != nil {
			return err
		}
		*s = Session{serverURL, auth.UserID, device, auth.Token}
		e.mu.Lock()
		e.keySources = KeySources{}
		e.mu.Unlock()
		e.refreshAfter = time.Time{}
		e.retryReports()
		if err = e.hydrate(ctx, s, &result.Restore, false); err != nil {
			return err
		}
		empty, err := e.store.IsLocalDataEmpty()
		if err != nil {
			return err
		}
		if empty {
			result.Restored = true
			return e.snapshot(ctx, s, &result.Restore, true)
		}
		return e.incremental(ctx, s, &result.Sync)
	})
	return
}

func (e *Engine) SyncNow(ctx context.Context) (summary SyncSummary, err error) {
	err = e.run(ctx, false, true, func(s *Session) error {
		hydrated, err := e.store.Hydrated()
		if err != nil {
			return err
		}
		if !hydrated {
			// Also recover a first login interrupted after credentials were saved.
			var restore RestoreSummary
			if err = e.hydrate(ctx, s, &restore, false); err != nil {
				return err
			}
			summary.Templates = restore.Templates
			empty, err := e.store.IsLocalDataEmpty()
			if err != nil {
				return err
			}
			if empty {
				if err = e.snapshot(ctx, s, &restore, true); err != nil {
					return err
				}
				summary.Pulled = restore.Records
			}
		}
		if err := e.incremental(ctx, s, &summary); err != nil {
			return err
		}
		return e.retrySignalAcks(ctx, s)
	})
	return
}

func (e *Engine) RestoreAll(ctx context.Context) (summary RestoreSummary, err error) {
	err = e.run(ctx, false, true, func(s *Session) error {
		if err := e.hydrate(ctx, s, &summary, true); err != nil {
			return err
		}
		e.retryReports()
		return e.snapshot(ctx, s, &summary, false)
	})
	if err == nil {
		e.Trigger() // reconnect the saved files in the background
	}
	return
}

func (e *Engine) snapshot(ctx context.Context, s *Session, summary *RestoreSummary, initial bool) error {
	page, err := request(ctx, e, s, e.remote.FullSnapshot)
	if err != nil {
		return err
	}
	if page.HasMore {
		return errors.New("incomplete full snapshot")
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	restore := e.store.ReplaceFromSnapshot
	if initial {
		restore = e.store.HydrateFromSnapshot
	}
	if err = restore(page.Records, page.Cursor); err != nil {
		return err
	}
	summary.Records, summary.Cursor = len(page.Records), page.Cursor
	return nil
}

func (e *Engine) incremental(ctx context.Context, s *Session, result *SyncSummary) error {
	pushErr := e.push(ctx, s, result)
	if pushErr != nil && !errors.Is(pushErr, ErrPayloadTooLarge) {
		return pushErr
	}
	cursor, err := e.store.SyncCursor()
	if err != nil {
		return err
	}
	for {
		page, err := request(ctx, e, s, func(ctx context.Context, s Session) (Page, error) { return e.remote.Pull(ctx, s, cursor, 200) })
		if errors.Is(err, errJournalReset) {
			snapshot, err := request(ctx, e, s, e.remote.FullSnapshot)
			if err != nil {
				return err
			}
			if err = ctx.Err(); err != nil {
				return err
			}
			if err = e.store.ResetJournal(snapshot.Records, snapshot.Cursor); err != nil {
				return err
			}
			result.Cursor = snapshot.Cursor
			result.Pulled += len(snapshot.Records)
			return pushErr
		}
		if err != nil {
			return err
		}
		if page.Cursor < cursor || (page.HasMore && page.Cursor == cursor) {
			return errors.New("invalid pull cursor")
		}
		for _, r := range page.Records {
			if err = ctx.Err(); err != nil {
				return err
			}
			if err = e.store.ApplyRemoteRecord(r); err != nil {
				return err
			}
			result.Pulled++
		}
		if err = e.store.SetSyncCursor(page.Cursor); err != nil {
			return err
		}
		cursor, result.Cursor = page.Cursor, page.Cursor
		if !page.HasMore {
			return pushErr
		}
	}
}

func (e *Engine) push(ctx context.Context, s *Session, result *SyncSummary) error {
	const maxPayload = 2 << 20
	retries := map[string]int{}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		ops, err := e.store.PushCandidates(200, maxPayload)
		if err != nil || len(ops) == 0 {
			return err
		}
		batch := make([]sqlite.OutboxOp, 0, len(ops))
		superseded := false
		size := 0
		for _, op := range ops {
			if len(op.PayloadJSON) == 0 || len(op.PayloadJSON) > maxPayload {
				replaced, err := e.store.SupersedeOversized(op)
				if err != nil {
					return err
				}
				superseded = superseded || replaced
				continue
			}
			if size+len(op.PayloadJSON) > 4<<20 && len(batch) > 0 {
				break
			}
			batch = append(batch, op)
			size += len(op.PayloadJSON)
		}
		if len(batch) == 0 {
			if superseded {
				continue
			}
			return ErrPayloadTooLarge
		}
		reply, err := request(ctx, e, s, func(ctx context.Context, s Session) (PushResult, error) { return e.remote.Push(ctx, s, batch) })
		if err != nil {
			return err
		}
		accepted := map[string]bool{}
		for _, id := range reply.Accepted {
			accepted[id] = true
		}
		var ack []string
		for _, op := range batch {
			if accepted[op.OpID] {
				ack = append(ack, op.OpID)
			}
		}
		if err = e.store.AckOutboxRevisions(ack, reply.Revisions); err != nil {
			return err
		}
		result.Pushed += len(ack)
		for _, op := range batch {
			if accepted[op.OpID] {
				continue
			}
			server, ok := reply.Conflicts[op.OpID]
			if !ok {
				return errors.New("missing push acknowledgement")
			}
			retries[op.OpID]++
			result.Conflicts++
			if retries[op.OpID] > 2 {
				return ErrConflict
			}
			if err = e.store.RebaseOutbox(op, server); err != nil {
				return err
			}
		}
	}
}
