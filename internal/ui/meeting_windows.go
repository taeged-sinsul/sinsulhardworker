package ui

import (
	"context"
	"errors"
	"time"

	"sinsulhardworker/internal/connector/flow"
	"sinsulhardworker/internal/domain"
	platform "sinsulhardworker/internal/platform/windows"
	"sinsulhardworker/internal/store/sqlite"
	syncengine "sinsulhardworker/internal/sync"
)

// The watcher belongs to the app, not the calendar tab. The window thread
// owns state and timers; workers receive only an immutable source and range.
type meetingWatch struct {
	rule             flow.MeetingRule
	sent             map[string]time.Time
	next             flow.MeetingAlert
	last             time.Time
	failure, prefill string
	timer            *time.Timer
	busy             bool
}

func (a *app) startMeetingWatch() {
	if a.Isolated {
		return
	}
	state, err := a.store.MeetingReminder()
	if err != nil {
		a.fault(step("회의록 알림 설정을 불러오지 못했습니다.", err))
		return
	}
	a.meetingWatch.rule, a.meetingWatch.sent = state.Rule, state.Sent
	a.pollMeetings()
}

func (a *app) scheduleMeetingPoll(delay time.Duration) {
	m := &a.meetingWatch
	if m.timer != nil {
		m.timer.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(max(time.Second, delay), func() {
		a.post(func() {
			if m.timer == timer {
				a.pollMeetings()
			}
		})
	})
	m.timer = timer
}

func (a *app) pollMeetings() {
	a.checkMeetings(false)
}

func (a *app) checkMeetings(fresh bool) {
	m := &a.meetingWatch
	if m.timer != nil {
		m.timer.Stop()
		m.timer = nil
	}
	if a.keyMissing || a.Isolated || !m.rule.Enabled || m.busy || a.ctx == nil || a.ctx.Err() != nil {
		return
	}
	settings := a.settings
	gate := flowGateFor(settings, a.Isolated, a.Engine != nil, a.syncStatus.LoggedIn)
	if !gate.online || a.restoring || a.locked {
		a.scheduleMeetingPoll(time.Minute)
		return
	}
	if platform.Presenting() {
		a.scheduleMeetingPoll(30 * time.Second)
		return
	}
	now := time.Now()
	from, to := now.AddDate(0, 0, -2), now.AddDate(0, 0, 21)
	var fetch func(context.Context, time.Time, time.Time) ([]flow.CalendarEvent, error)
	switch {
	case settings.FlowMode == domain.FlowDirect:
		fetch = a.directFlow(settings).FetchCalendarEvents
	case fresh || m.last.IsZero():
		// Check the connection when enabling a rule, even with an empty cache.
		fresh = true
		fetch = a.Engine.FreshFlowCalendarEvents
	default:
		fetch = a.Engine.FlowCalendarEvents
	}
	epoch := a.keyEpoch
	rule := m.rule
	m.busy = true
	a.background(func() func() {
		ctx, cancel := context.WithTimeout(a.ctx, 45*time.Second)
		defer cancel()
		rows, err := fetch(ctx, from, to)
		return func() {
			m.busy = false
			if a.keyMissing || epoch != a.keyEpoch || m.rule != rule || settings.FlowMode != a.settings.FlowMode || settings.FlowBaseURL != a.settings.FlowBaseURL ||
				settings.PocketBaseURL != a.settings.PocketBaseURL || settings.PocketBaseEmail != a.settings.PocketBaseEmail ||
				(settings.FlowMode == domain.FlowPocketBase && !a.syncStatus.LoggedIn) || a.locked || a.restoring || a.Isolated {
				a.pollMeetings()
				return
			}
			a.applyMeetings(rows, err, fresh)
		}
	})
}

func (a *app) applyMeetings(events []flow.CalendarEvent, err error, fresh bool) {
	if a.keyMissing {
		return
	}
	m := &a.meetingWatch
	if a.tab == flowTab || a.tab == 0 {
		defer a.main.InvalidateRect(nil, false)
	}
	if err != nil {
		m.next = flow.MeetingAlert{}
		m.failure = "일정 조회 실패 · 연결과 API 키를 확인해 주세요."
		if errors.Is(err, syncengine.ErrCalendarStale) {
			m.failure = "최신 일정 확인을 기다리고 있습니다."
		}
		a.scheduleMeetingPoll(time.Minute)
		return
	}
	now := time.Now()
	due, next := m.rule.Plan(events, m.sent, now)
	// A moved or deleted meeting may still be in the server cache. Never
	// dispatch from that cache alone, even on resume or a delayed retry.
	if len(due) > 0 && (a.locked || platform.Presenting()) {
		a.scheduleMeetingPoll(30 * time.Second)
		return
	}
	if len(due) > 0 && a.settings.FlowMode == domain.FlowPocketBase && !fresh {
		a.checkMeetings(true)
		return
	}
	m.last, m.next, m.failure = now, next, ""
	if len(due) > 0 {
		if m.sent == nil {
			m.sent = make(map[string]time.Time)
		}
		for id, at := range m.sent {
			if now.Sub(at) > 30*24*time.Hour {
				delete(m.sent, id)
			}
		}
		for _, alert := range due {
			m.sent[alert.ID] = now
			a.showMeetingReminder(domain.WorkItem{
				DueAt: alert.DueAt.In(flowZone), RemindAt: alert.DueAt.In(flowZone),
				Title: m.rule.Message, Note: alert.Title + " · " + alert.EndAt.In(flowZone).Format("15:04") + " 종료",
			})
		}
		if err := a.store.SaveMeetingReminder(sqlite.MeetingReminder{Rule: m.rule, Sent: m.sent}); err != nil {
			a.fault(step("회의록 알림 기록을 저장하지 못했습니다.", err))
		}
	}
	delay := 2 * time.Minute
	if next.ID != "" {
		delay = min(delay, time.Until(next.DueAt))
	}
	a.scheduleMeetingPoll(delay)
}
