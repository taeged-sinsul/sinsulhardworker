package sync

import (
	"context"
	"errors"
	"time"

	"sinsulhardworker/internal/connector/flow"
)

var ErrCalendarStale = errors.New("calendar refresh pending")

// Only refresh the calendar when a notification is due. The normal calendar
// page and background polling can read the PocketBase cache cheaply.
func (e *Engine) FreshFlowCalendarEvents(ctx context.Context, start, end time.Time) ([]flow.CalendarEvent, error) {
	r, ok := e.remote.(interface {
		FreshFlowCalendarEvents(context.Context, Session, time.Time, time.Time) ([]flow.CalendarEvent, error)
	})
	if !ok {
		return nil, ErrUnsupported
	}
	return withSession(ctx, e, func(ctx context.Context, s Session) ([]flow.CalendarEvent, error) {
		return r.FreshFlowCalendarEvents(ctx, s, start, end)
	})
}

func (p *PBRemote) FreshFlowCalendarEvents(ctx context.Context, s Session, start, end time.Time) ([]flow.CalendarEvent, error) {
	since := time.Now().Add(-time.Minute)
	rows, err := p.calendarEvents(ctx, s, start, end, true)
	if err != nil {
		return nil, err
	}
	// The hook can silently return a stale snapshot during backoff or an
	// overlapping cron run. Wait for a recent successful sweep before firing.
	status, err := p.client(s).FlowStatus(ctx)
	if err != nil {
		return nil, flowError(err)
	}
	if !status.Configured {
		return nil, ErrFlowNotConfigured
	}
	last, err := time.Parse(time.RFC3339, status.LastCalendarSync)
	if err != nil || last.Before(since) {
		return nil, ErrCalendarStale
	}
	return rows, nil
}
