package sqlite

import (
	"path/filepath"
	"sinsulhardworker/internal/domain"
	"testing"
	"time"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestOneOffLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "work.db")
	s, err := Open(path)
	check(t, err)
	at := time.Date(2026, 1, 2, 9, 0, 0, 0, time.Local)
	due := at.Add(6 * time.Hour)
	rule, err := s.AddWorkflow(domain.Workflow{Title: "Routine", Trigger: "daily"})
	check(t, err)
	item := domain.WorkItem{Title: "Task", Kind: domain.OneOff, Received: at, Due: due}
	id, err := s.AddItem(item)
	check(t, err)
	item.WorkflowID = rule
	if _, err = s.AddItem(item); err == nil {
		t.Fatal("one-off accepted a rule")
	}
	item.Kind = domain.Routine
	_, err = s.AddItem(item)
	check(t, err)
	rules, err := s.Workflows()
	check(t, err)
	if len(rules) != 1 || rules[0].ID != rule {
		t.Fatal(rules)
	}
	today, err := s.Today(at)
	check(t, err)
	if len(today) != 2 || today[0].Kind != domain.OneOff || today[0].WorkflowID != 0 {
		t.Fatal(today)
	}
	pending := func(when time.Time, n int) {
		t.Helper()
		items, err := s.Pending(when)
		check(t, err)
		if len(items) != n {
			t.Fatal(items)
		}
	}
	pending(due.Add(-time.Second), 0)
	pending(due, 2)
	later := due.Add(10 * time.Minute)
	check(t, s.Snooze(id, later))
	pending(due, 1)
	pending(later, 2)
	check(t, s.Complete(id, later, "Done"))
	pending(later, 1)
	if s.Complete(id, later, "duplicate") == nil {
		t.Fatal("duplicate completion")
	}
	check(t, s.DeleteItem(id))
	check(t, s.Close())
	s, err = Open(path)
	check(t, err)
	defer s.Close()
	today, err = s.Today(at)
	check(t, err)
	if len(today) != 1 || today[0].Kind != domain.Routine {
		t.Fatal(today)
	}
	entries, err := s.History(at)
	check(t, err)
	if len(entries) != 1 || entries[0].Kind != domain.OneOff || entries[0].Note != "Done" || !entries[0].At.Equal(later) {
		t.Fatal(entries)
	}
	entries, err = s.History(at.AddDate(0, 0, 1))
	check(t, err)
	if len(entries) != 0 {
		t.Fatal(entries)
	}
	var count int
	check(t, s.db.QueryRow("SELECT count(*) FROM sync_outbox").Scan(&count))
	if count != 6 {
		t.Fatal(count)
	}
}

func TestSignalAndRollback(t *testing.T) {
	s, err := Open(":memory:")
	check(t, err)
	defer s.Close()
	id, err := s.AddWorkflow(domain.Workflow{Title: "Rule", Trigger: "signal"})
	check(t, err)
	at := time.Now()
	item := domain.WorkItem{Kind: domain.Routine, WorkflowID: id, Title: "Task", Received: at, Due: at}
	if _, err = s.AddItem(item); err == nil {
		t.Fatal("invalid trigger")
	}
	item.Kind = domain.KindSignal
	key, err := s.AddItem(item)
	check(t, err)
	_, err = s.db.Exec("DROP TABLE sync_outbox")
	check(t, err)
	if s.Complete(key, at, "") == nil {
		t.Fatal("expected rollback")
	}
	entries, err := s.History(at)
	check(t, err)
	items, err := s.Pending(at)
	check(t, err)
	if len(entries) != 0 || len(items) != 1 {
		t.Fatal(entries, items)
	}
}
