package alarm

import (
	"testing"
	"time"

	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/store/sqlite"
)

type fakeTimer struct {
	at   time.Time
	fire func()
}

func (f *fakeTimer) Stop() bool {
	active := f.fire != nil
	f.fire = nil
	return active
}

type fakeClock struct {
	now   time.Time
	timer *fakeTimer
}

func (f *fakeClock) Now() time.Time { return f.now }
func (f *fakeClock) AfterFunc(d time.Duration, fire func()) Timer {
	if f.timer != nil && f.timer.fire != nil {
		panic("overlapping wakeups")
	}
	f.timer = &fakeTimer{f.now.Add(d), fire}
	return f.timer
}

func (f *fakeClock) advance(t *testing.T, d time.Duration) {
	t.Helper()
	next := f.now.Add(d)
	if f.timer == nil || !f.timer.at.Equal(next) {
		t.Fatalf("next timer %v, expected %v", f.timer, next)
	}
	f.now = next
	fire := f.timer.fire
	f.timer.fire = nil
	fire()
}

type fixture struct {
	*fakeClock
	db        *sqlite.Store
	s         *Scheduler
	due       []DueEvent
	escalated []EscalationEvent
}

func setup(t *testing.T) *fixture {
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{db: db, fakeClock: &fakeClock{now: time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)}}
	f.s = New(db, f.fakeClock, 10*time.Minute, Callbacks{
		Due:        func(e DueEvent) { f.due = append(f.due, e) },
		Escalation: func(e EscalationEvent) { f.escalated = append(f.escalated, e) },
		Error:      func(err error) { t.Fatal(err) },
	})
	t.Cleanup(func() { f.s.Stop(); db.Close() })
	return f
}

func (f *fixture) reconcile(t *testing.T) {
	t.Helper()
	if err := f.s.Reconcile(f.now); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) add(t *testing.T) int64 {
	item, err := domain.NewOneOff("task", "09:00", "15:00", f.now)
	if err != nil {
		t.Fatal(err)
	}
	id, err := f.db.AddItem(item)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestReminderSnoozeAndAck(t *testing.T) {
	f := setup(t)
	id := f.add(t)
	second := f.add(t)
	f.reconcile(t)
	if len(f.due) != 0 {
		t.Fatal("early reminder")
	}
	f.advance(t, 6*time.Hour)
	if len(f.due) != 2 {
		t.Fatal(f.due)
	}
	deadline := f.now
	if err := f.db.Acknowledge(second, f.now); err != nil {
		t.Fatal(err)
	}
	for n, delay := range []time.Duration{10 * time.Minute, 30 * time.Minute} {
		if err := f.db.Snooze(id, f.now.Add(delay)); err != nil {
			t.Fatal(err)
		}
		f.reconcile(t)
		f.advance(t, delay)
		if len(f.due) != 3+n || f.due[2+n].Item.ID != id || !f.due[2+n].Item.DueAt.Equal(deadline) {
			t.Fatal(f.due)
		}
	}
	if err := f.db.Complete(id, f.now, ""); err != nil {
		t.Fatal(err)
	}
	f.reconcile(t)
	f.advance(t, 8*time.Hour+20*time.Minute)
	if len(f.due) != 4 {
		t.Fatal(f.due)
	}
}

func TestResumeAndOverdue(t *testing.T) {
	f := setup(t)
	id := f.add(t)
	f.reconcile(t)
	stale := f.timer.fire
	f.now = f.now.Add(6*time.Hour + 5*time.Minute)
	f.reconcile(t)
	stale()
	f.reconcile(t)
	if len(f.due) != 1 || len(f.escalated) != 0 {
		t.Fatal(f.due, f.escalated)
	}
	f.advance(t, 5*time.Minute)
	f.reconcile(t)
	if len(f.escalated) != 1 || f.escalated[0].Item.ID != id {
		t.Fatal(f.escalated)
	}
	f.advance(t, 8*time.Hour+50*time.Minute)
	items, err := f.db.Today(f.now)
	if err != nil || len(items) != 1 || items[0].Status != domain.Pending {
		t.Fatal(items, err)
	}
	if len(f.due) != 1 || len(f.escalated) != 1 {
		t.Fatal("duplicate after rollover")
	}
}

func TestDailyWeekly(t *testing.T) {
	f := setup(t)
	for _, r := range []domain.RoutineRule{
		{Name: "daily", RecurrenceKind: "daily", Enabled: true, TimeHHMM: "10:00", PreAlertMin: 15},
		{Name: "weekly", RecurrenceKind: "weekly", Enabled: true, WeekdayMask: 1 << time.Monday, TimeHHMM: "11:00", Timezone: "UTC"},
		{Name: "inactive", RecurrenceKind: "daily", TimeHHMM: "12:00"},
	} {
		if _, err := f.db.SaveRoutineRule(r); err != nil {
			t.Fatal(err)
		}
	}
	f.reconcile(t)
	f.reconcile(t)
	items, err := f.db.Scheduled()
	if err != nil || len(items) != 2 {
		t.Fatal(items, err)
	}
	f.advance(t, 45*time.Minute)
	if len(f.due) != 1 || f.due[0].Item.Title != "daily" {
		t.Fatal(f.due)
	}
	f.advance(t, 15*time.Minute)
	if len(f.due) != 2 {
		t.Fatal(f.due)
	}
	for _, i := range items {
		if err = f.db.Skip(i.ID); err != nil {
			t.Fatal(err)
		}
	}
	f.reconcile(t)
	f.advance(t, 14*time.Hour)
	items, err = f.db.Scheduled()
	if err != nil || len(items) != 1 || items[0].Title != "daily" || items[0].OccurrenceDate != "2026-01-06" {
		t.Fatal(items, err)
	}
}

func TestPreAlertBeforeMidnight(t *testing.T) {
	f := setup(t)
	_, err := f.db.SaveRoutineRule(domain.RoutineRule{Name: "early", RecurrenceKind: "weekly", Enabled: true, WeekdayMask: 1 << time.Tuesday, TimeHHMM: "00:05", PreAlertMin: 15})
	if err != nil {
		t.Fatal(err)
	}
	f.reconcile(t)
	f.advance(t, 14*time.Hour+50*time.Minute)
	f.advance(t, 10*time.Minute)
	if len(f.due) != 1 {
		t.Fatal(f.due)
	}
	f.advance(t, 5*time.Minute)
	if len(f.due) != 2 || f.due[0].Item.ID != f.due[1].Item.ID {
		t.Fatal(f.due)
	}
}
