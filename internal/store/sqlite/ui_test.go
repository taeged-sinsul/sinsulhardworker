package sqlite

import (
	"testing"
	"time"

	"sinsulhardworker/internal/alarm"
	"sinsulhardworker/internal/domain"
)

func TestReplanning(t *testing.T) {
	s := memoryStore(t)
	now := time.Date(time.Now().Year()+1, 1, 5, 11, 0, 0, 0, time.Local)
	planner := alarm.New(s, nil, time.Minute, alarm.Callbacks{})
	defer planner.Stop()
	rule := domain.RoutineRule{Name: "A", TimeHHMM: "10:00", Enabled: true, RecurrenceKind: "daily"}
	save := func() {
		id, err := s.SaveRoutineRule(rule)
		check(t, err)
		rule.ID = id
		check(t, planner.Reconcile(now))
	}
	save()
	items, err := s.Scheduled()
	check(t, err)
	if len(items) != 1 {
		t.Fatal(items)
	}
	id := items[0].ID
	check(t, s.Snooze(id, now.Add(time.Hour)))
	rule.Name = "B"
	save()
	renamed, err := s.Item(id)
	check(t, err)
	if renamed.Title != "B" || renamed.Status != domain.Snoozed {
		t.Fatal(renamed)
	}
	rule.TimeHHMM = "13:00"
	save()
	items, err = s.Scheduled()
	check(t, err)
	if len(items) != 1 || items[0].DueAt.Hour() != 13 {
		t.Fatal(items)
	}
	check(t, s.Complete(items[0].ID, now, ""))
	rule.Enabled = false
	save()
	rule.Enabled = true
	save()
	items, err = s.Scheduled()
	check(t, err)
	if len(items) != 0 {
		t.Fatal(items)
	}
	entries, err := s.History(now)
	check(t, err)
	if len(entries) != 1 {
		t.Fatal(entries)
	}
}

func TestOptionalAlarmAndHistory(t *testing.T) {
	s := memoryStore(t)
	now := time.Now()
	id, err := s.AddOneOff("Task", "Details", now, now, false)
	check(t, err)
	items, err := s.Scheduled()
	check(t, err)
	if len(items) != 0 {
		t.Fatal(items)
	}
	all, err := s.OneOffs()
	check(t, err)
	if len(all) != 1 || all[0].Note != "Details" || all[0].WorkflowID != 0 {
		t.Fatal(all)
	}
	check(t, s.Complete(id, now, all[0].Note))
	check(t, s.SaveDailyNote(domain.DailyNote{Date: now.Format(time.DateOnly)}))
	days, err := s.HistoryDates()
	check(t, err)
	if len(days) != 1 || days[0] != now.Format(time.DateOnly) {
		t.Fatal(days)
	}
}
