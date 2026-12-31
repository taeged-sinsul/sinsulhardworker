package sync

import (
	"context"
	"time"

	"sinsulhardworker/internal/domain"
)

func (e *Engine) Status() domain.SyncStatus {
	e.mu.Lock()
	status := e.status
	e.mu.Unlock()
	status.PendingCount, _ = e.store.PendingOutboxCount()
	if v, err := e.store.Settings(); err == nil {
		status.Email, status.LastSyncAt = v.PocketBaseEmail, v.LastSyncAt
		if !status.Syncing && status.LastError == "" {
			status.LastError = v.LastSyncError
		}
	}
	return status
}

func (e *Engine) publish(syncing, connected, loggedIn bool, message string) {
	status := e.Status()
	status.Syncing, status.Connected, status.LoggedIn, status.LastError = syncing, connected, loggedIn, message
	e.mu.Lock()
	defer e.mu.Unlock()
	e.status = status
	if e.OnStatus == nil {
		return
	}
	e.notifications = append(e.notifications, status)
	if e.notifying {
		return
	}
	e.notifying = true
	go e.notify()
}

// Drain in order, without holding any engine locks during callbacks. A
// callback may call Status, Trigger or Stop, including from a UI dispatcher.
func (e *Engine) notify() {
	for {
		e.mu.Lock()
		if len(e.notifications) == 0 {
			e.notifying = false
			e.mu.Unlock()
			return
		}
		next, callback := e.notifications[0], e.OnStatus
		e.notifications = e.notifications[1:]
		e.mu.Unlock()
		if callback != nil {
			callback(next)
		}
	}
}

func (e *Engine) Start(parent context.Context) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(parent)
	e.cancel = cancel
	e.done = make(chan struct{})
	go e.loop(ctx)
	e.Trigger()
}

func (e *Engine) Trigger() {
	select {
	case e.trigger <- struct{}{}:
	default:
	}
}

func (e *Engine) Stop() {
	e.mu.Lock()
	cancel, done := e.cancel, e.done
	e.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

type realtimeRemote interface {
	SubscribeRealtime(context.Context, Session, func(string)) error
}

func (e *Engine) subscribe(ctx context.Context, remote realtimeRemote, s Session) (context.CancelFunc, <-chan struct{}) {
	live, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer cancel()
		_ = remote.SubscribeRealtime(live, s, func(topic string) {
			if topic == flowCalendarTopic || topic == flowChatsTopic {
				if e.OnFlowUpdated != nil {
					e.OnFlowUpdated()
				}
				return
			}
			if topic == "PB_CONNECT" || topic == "shw_signals/*" {
				select {
				case e.signalTrigger <- struct{}{}:
				default:
				}
			}
			e.Trigger()
		})
	}()
	return cancel, done
}

func (e *Engine) loop(ctx context.Context) {
	defer func() { e.mu.Lock(); e.cancel = nil; close(e.done); e.mu.Unlock() }()
	// Keep at most one stream alive and join it before signalling Stop.
	var stream Session
	var stopStream context.CancelFunc
	var ended <-chan struct{}
	disconnect := func() {
		if stopStream != nil {
			stopStream()
			<-ended
			stopStream = nil
			ended = nil
		}
	}
	defer disconnect()
	// A periodic retry is necessary after reconnect even without new edits.
	retry := time.NewTicker(time.Minute)
	defer retry.Stop()
	debounce := time.NewTimer(time.Second)
	debounce.Stop()
	defer debounce.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ended:
			disconnect()
			continue
		case <-e.signalTrigger:
			attempt, cancel := context.WithTimeout(ctx, 30*time.Second)
			_, _ = e.PullSignals(attempt)
			cancel()
			continue
		case <-e.trigger:
			debounce.Reset(750 * time.Millisecond)
			continue
		case <-retry.C:
			debounce.Stop()
		case <-debounce.C:
		}
		v, err := e.store.Settings()
		if err != nil || !v.SyncEnabled || v.PocketBaseEmail == "" {
			continue
		}
		attempt, cancel := context.WithTimeout(ctx, 2*time.Minute)
		result, err := e.SyncNow(attempt)
		if _, ok := e.remote.(SignalRemote); ok && err == nil {
			_, _ = e.PullSignals(attempt)
		}
		cancel()
		if (result.Pulled > 0 || result.Templates > 0) && e.OnData != nil {
			e.OnData()
		}
		if err == nil {
			attempt, cancel := context.WithTimeout(ctx, 10*time.Minute)
			_, _ = e.RestoreReports(attempt)
			cancel()
		}
		remote, ok := e.remote.(realtimeRemote)
		if !ok || err != nil || ctx.Err() != nil {
			continue
		}
		session, err := e.session()
		if err != nil || (stopStream != nil && stream == session) {
			continue
		}
		disconnect()
		stream = session
		stopStream, ended = e.subscribe(ctx, remote, session)
	}
}
