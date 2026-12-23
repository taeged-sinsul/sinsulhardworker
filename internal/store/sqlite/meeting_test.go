package sqlite

import (
	"path/filepath"
	"testing"
	"time"

	"sinsulhardworker/internal/connector/flow"
)

func TestMeetingReminderLocalOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "work.db")
	s, err := Open(path)
	check(t, err)
	initial, err := s.MeetingReminder()
	check(t, err)
	if initial.Rule.Enabled {
		t.Fatal("must be opt-in")
	}
	n, err := s.PendingOutboxCount()
	check(t, err)
	now := time.Now().UTC()
	r := MeetingReminder{Rule: flow.MeetingRule{Enabled: true, Keyword: "회의", Message: "메일 보내기", Since: now}, Sent: map[string]time.Time{"event": now}}
	check(t, s.SaveMeetingReminder(r))
	check(t, s.Close())
	s, err = Open(path)
	check(t, err)
	defer s.Close()
	got, err := s.MeetingReminder()
	check(t, err)
	if got.Rule != r.Rule || !got.Sent["event"].Equal(now) {
		t.Fatal("state lost after restart")
	}
	count, err := s.PendingOutboxCount()
	check(t, err)
	if n != count {
		t.Fatal("local rule enqueued")
	}
	backup := filepath.Join(dir, "sanitized.db")
	check(t, s.CreateUploadSnapshot(backup))
	copy, err := Open(backup)
	check(t, err)
	defer copy.Close()
	got, err = copy.MeetingReminder()
	check(t, err)
	if got.Rule.Keyword != "" || got.Rule.Message != "" || len(got.Sent) > 0 {
		t.Fatal("reminder leaked to S3 snapshot")
	}
}
