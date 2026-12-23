package ui

import (
	"testing"
	"time"

	"sinsulhardworker/internal/domain"
)

func TestNoticeQueueAndPreAlert(t *testing.T) {
	now := time.Now()
	i := domain.WorkItem{ID: 1, Title: "보고", DueAt: now.Add(time.Minute), RemindAt: now}
	one := domain.WorkItem{ID: 2, Title: "일회성", DueAt: now}
	a := app{previewed: map[int64]time.Time{1: i.DueAt}, meetingQueue: []domain.WorkItem{{Title: "회의록", DueAt: now}}}
	a.pending = a.noticeQueue([]domain.WorkItem{i, one}, now)
	if len(a.pending) != 2 || a.nextNotice(now).title != "회의록" || a.pending[1].ID != 2 {
		t.Fatal(a.pending)
	}
	a.meetingQueue = nil
	a.pending = a.noticeQueue([]domain.WorkItem{i}, i.DueAt)
	if len(a.pending) != 1 || a.nextNotice(i.DueAt).pre || len(a.previewed) != 0 {
		t.Fatal("pre-alert swallowed scheduled notice")
	}
}

func TestTimedNoticeDelivery(t *testing.T) {
	store, settings, dir := setupReport(t)
	a := headlessApp(t, store, settings, dir, true)
	now := time.Now()
	a.today = now.Format(time.DateOnly)
	id, err := store.AddOneOff("일회성", "", now, now, true)
	check(t, err)
	a.pending, err = store.Pending(now)
	check(t, err)
	a.visibleNotice = a.nextNotice(now)
	a.noticeUntil = now.Add(noticeDuration)
	a.locked = true
	a.expireNotice(a.noticeUntil)
	i, err := store.Item(id)
	check(t, err)
	if !i.AcknowledgedAt.IsZero() {
		t.Fatal("delivered behind lock screen")
	}
	a.locked = false
	a.expireNotice(a.noticeUntil)
	i, err = store.Item(id)
	check(t, err)
	if i.AcknowledgedAt.IsZero() || i.Completed || len(a.pending) > 0 || !i.SnoozedUntil.IsZero() {
		t.Fatal(i)
	}
}
