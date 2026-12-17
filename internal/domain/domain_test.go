package domain

import (
	"errors"
	"testing"
	"time"
)

type fakeStartup struct {
	enabled bool
	err     error
}

func TestDefaultUpdateRepository(t *testing.T) {
	if DefaultUpdateRepository != "taeged-sinsul/sinsulhardworker" {
		t.Fatalf("unexpected DefaultUpdateRepository %q", DefaultUpdateRepository)
	}
	if got := Defaults().UpdateRepository; got != DefaultUpdateRepository {
		t.Fatalf("unexpected default update repository %q", got)
	}
	for raw, want := range map[string]string{"": DefaultUpdateRepository, "  \t": DefaultUpdateRepository, " owner/repo ": "owner/repo", DefaultUpdateRepository: DefaultUpdateRepository} {
		if got := NormalizeUpdateRepository(raw); got != want {
			t.Errorf("NormalizeUpdateRepository(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestOneOffTimes(t *testing.T) {
	now := time.Date(2026, 1, 2, 9, 0, 0, 0, time.Local)
	item, err := NewOneOff("Task", "09:00", "15:00", now)
	if err != nil || item.Kind != OneOff || item.Received != now || item.Due.Sub(now) != 6*time.Hour {
		t.Fatal(item, err)
	}
	for _, due := range []string{"", "08:00", "25:00"} {
		if _, err = NewOneOff("Task", "", due, now); err == nil {
			t.Fatal(due)
		}
	}
}

func (f *fakeStartup) SetEnabled(enabled bool) error { f.enabled = enabled; return f.err }
func TestStartup(t *testing.T) {
	s := Defaults()
	if !s.StartWithWindows || !s.MinimizeToTray {
		t.Fatal(s)
	}
	f := &fakeStartup{err: errors.New("failed")}
	if s.ApplyStartup(f, false) == nil || !s.StartWithWindows {
		t.Fatal("failed write changed settings")
	}
	f.err = nil
	if s.ApplyStartup(f, false) != nil || s.StartWithWindows {
		t.Fatal(s)
	}
	if s.ApplyStartup(f, true) != nil || !f.enabled {
		t.Fatal(s)
	}
}
