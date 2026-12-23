package sqlite

import (
	"testing"
	"time"
)

func TestNotificationDeliveryIsNotCompletion(t *testing.T) {
	s := memoryStore(t)
	now := time.Date(2026, 12, 24, 14, 0, 0, 0, time.Local)
	id, err := s.AddOneOff("회의 준비", "메모", now.Add(-time.Hour), now, true)
	check(t, err)
	i, err := s.Item(id)
	check(t, err)
	check(t, s.NoticeShown(i, now))
	check(t, s.NoticeShown(i, now))
	pending, err := s.Pending(now)
	check(t, err)
	entries, err := s.History(now)
	check(t, err)
	today, err := s.DayReminders(now)
	check(t, err)
	tomorrow, err := s.DayReminders(now.AddDate(0, 0, 1))
	check(t, err)
	if len(pending) != 0 || len(entries) != 0 || len(today) != 1 || today[0].Completed || today[0].AcknowledgedAt.IsZero() || len(tomorrow) != 0 {
		t.Fatal("a delivered reminder must stay on its day and never report work", pending, entries, today, tomorrow)
	}
}

func TestNotificationRetimedDuringPopup(t *testing.T) {
	s := memoryStore(t)
	now := time.Now().Truncate(time.Millisecond)
	id, err := s.AddOneOff("보고", "", now, now, true)
	check(t, err)
	i, err := s.Item(id)
	check(t, err)
	updated := i
	updated.DueAt = now.Add(time.Hour)
	updated.RemindAt = updated.DueAt
	check(t, s.UpdateItem(updated))
	check(t, s.NoticeShown(i, now))
	list, err := s.Pending(updated.DueAt)
	check(t, err)
	if len(list) != 1 || list[0].ID != id || !list[0].AcknowledgedAt.IsZero() {
		t.Fatal("rescheduled alert suppressed", list)
	}
}
