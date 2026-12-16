// Package alarm schedules silent visual notifications. Call Reconcile at
// startup, after edits, and on resume, unlock or a wall-clock change.
package alarm

import (
	"sync"
	"time"
	_ "time/tzdata"

	"sinsulhardworker/internal/domain"
)

type Store interface {
	RoutineRules() ([]domain.RoutineRule, error)
	Materialize(domain.WorkItem) error
	Scheduled() ([]domain.WorkItem, error)
}

type Timer interface{ Stop() bool }
type Clock interface {
	Now() time.Time
	AfterFunc(time.Duration, func()) Timer
}

type WallClock struct{}

func (WallClock) Now() time.Time                            { return time.Now() }
func (WallClock) AfterFunc(d time.Duration, f func()) Timer { return time.AfterFunc(d, f) }

type DueEvent struct {
	Item domain.WorkItem
	At   time.Time
}

type EscalationEvent struct {
	Item domain.WorkItem
	At   time.Time
}

// Timer callbacks run on a worker goroutine. Marshal visual updates to the UI thread.
type Callbacks struct {
	Due        func(DueEvent)
	Escalation func(EscalationEvent)
	Error      func(error)
}

type Scheduler struct {
	store     Store
	clock     Clock
	grace     time.Duration
	callbacks Callbacks

	mu         sync.Mutex
	timer      Timer
	generation uint64
	stopped    bool
	sent       map[int64]delivery
}

type delivery struct {
	reminder, deadline, snooze int64
	stage                      int
}

func New(store Store, clock Clock, grace time.Duration, callbacks Callbacks) *Scheduler {
	if clock == nil {
		clock = WallClock{}
	}
	return &Scheduler{store: store, clock: clock, grace: grace, callbacks: callbacks}
}

func (s *Scheduler) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = true
	if s.timer != nil {
		s.timer.Stop()
	}
}

func (s *Scheduler) Reconcile(now time.Time) error { return s.run(now, 0) }

func (s *Scheduler) run(now time.Time, generation uint64) error {
	s.mu.Lock()
	if s.stopped || generation != 0 && generation != s.generation {
		s.mu.Unlock()
		return nil
	}
	if s.timer != nil {
		s.timer.Stop()
	}
	s.generation++
	token := s.generation
	next, events, err := s.plan(now)
	if err != nil {
		next = now.Add(time.Minute)
	}
	s.timer = s.clock.AfterFunc(max(0, next.Sub(s.clock.Now())), func() {
		if err := s.run(s.clock.Now(), token); err != nil && s.callbacks.Error != nil {
			s.callbacks.Error(err)
		}
	})
	s.mu.Unlock()
	for _, emit := range events {
		emit()
	}
	return err
}

func (s *Scheduler) plan(now time.Time) (time.Time, []func(), error) {
	_, next := domain.Day(now)
	consider := func(t time.Time) {
		if t.After(now) && t.Before(next) {
			next = t
		}
	}
	if err := s.materialize(now, consider); err != nil {
		return next, nil, err
	}
	items, err := s.store.Scheduled()
	if err != nil {
		return next, nil, err
	}
	events := s.notifications(now, items, consider)
	return next, events, nil
}

func (s *Scheduler) materialize(now time.Time, consider func(time.Time)) error {
	rules, err := s.store.RoutineRules()
	if err != nil {
		return err
	}
	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}
		loc := now.Location()
		if rule.Timezone != "" {
			loc, err = time.LoadLocation(rule.Timezone)
			if err != nil {
				return err
			}
		}
		day, midnight := domain.Day(now.In(loc))
		consider(midnight)
		hhmm, err := time.Parse("15:04", rule.TimeHHMM)
		if err != nil {
			return err
		}
		for _, date := range []time.Time{day, midnight} {
			if rule.RecurrenceKind == "weekly" && rule.WeekdayMask&(1<<date.Weekday()) == 0 {
				continue
			}
			due := time.Date(date.Year(), date.Month(), date.Day(), hhmm.Hour(), hhmm.Minute(), 0, 0, loc)
			remind := due.Add(-time.Duration(rule.PreAlertMin) * time.Minute)
			// Tomorrow's pre-alert may fall before midnight.
			if date.After(now) && remind.After(now) {
				consider(remind)
				continue
			}
			item := domain.WorkItem{WorkflowID: rule.ID, Kind: domain.Routine, Title: rule.Name,
				OccurrenceDate: date.Format(time.DateOnly), ReceivedAt: date, DueAt: due, RemindAt: remind, Status: domain.Pending}
			if err = s.store.Materialize(item); err != nil {
				return err
			}
		}
	}
	return nil
}

const (
	preAlertStage = iota + 1
	dueStage
	escalationStage
)

func (s *Scheduler) notifications(now time.Time, items []domain.WorkItem, consider func(time.Time)) []func() {
	sent := make(map[int64]delivery, len(items))
	var events []func()
	for _, item := range items {
		trigger := item.RemindAt
		if trigger.IsZero() {
			trigger = item.DueAt
		}
		if !item.SnoozedUntil.IsZero() {
			trigger = item.SnoozedUntil
		}
		if trigger.After(now) {
			consider(trigger)
			continue
		}
		d := delivery{reminder: item.RemindAt.UnixMilli(), deadline: item.DueAt.UnixMilli(), snooze: item.SnoozedUntil.UnixMilli()}
		prev := s.sent[item.ID]
		if prev.reminder == d.reminder && prev.deadline == d.deadline && prev.snooze == d.snooze {
			d.stage = prev.stage
		}
		// Collapse missed pre-alerts into a single current due notification.
		stage := preAlertStage
		at := trigger
		if item.DueAt.After(now) {
			consider(item.DueAt)
		} else {
			stage = dueStage
			if at.Before(item.DueAt) {
				at = item.DueAt
			}
		}
		if d.stage < stage {
			d.stage = stage
			if cb := s.callbacks.Due; cb != nil {
				events = append(events, func() { cb(DueEvent{item, at}) })
			}
		}
		if s.grace > 0 {
			escalate := item.DueAt.Add(s.grace)
			if escalate.Before(trigger) {
				escalate = trigger
			}
			if escalate.After(now) {
				consider(escalate)
			} else if d.stage < escalationStage {
				d.stage = escalationStage
				if cb := s.callbacks.Escalation; cb != nil {
					events = append(events, func() { cb(EscalationEvent{item, escalate}) })
				}
			}
		}
		sent[item.ID] = d
	}
	s.sent = sent
	return events
}
