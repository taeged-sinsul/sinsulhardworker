package flow

import (
	"testing"
	"time"
)

func TestMeetingMovesAndCancellation(t *testing.T) {
	// The meeting order changed from Friday to Thursday, then ran longer.
	now := time.Date(2026, 12, 24, 16, 30, 0, 0, kst)
	rule := MeetingRule{Enabled: true, Keyword: "  Qc 회의 ", DelayMinutes: 10, Since: now.Add(-48 * time.Hour)}
	event := CalendarEvent{EventSrno: "100", CalendarSrno: "2", RepeatInstanceID: "7", Title: "12월 QC  회의 (2차)", StartAt: now.Add(23 * time.Hour), EndAt: now.Add(24 * time.Hour)}
	due, next := rule.Plan([]CalendarEvent{event}, nil, now)
	if len(due) != 0 || !next.DueAt.Equal(event.EndAt.Add(10*time.Minute)) {
		t.Fatalf("%+v %+v", due, next)
	}
	id := next.ID
	event.StartAt, event.EndAt = now.Add(-time.Hour), now.Add(-10*time.Minute)
	due, next = rule.Plan([]CalendarEvent{event}, nil, now.Add(-time.Second))
	if len(due) != 0 || !next.DueAt.Equal(now) || id != next.ID {
		t.Fatal("moved meeting")
	}
	event.EndAt = now.Add(20 * time.Minute)
	due, next = rule.Plan([]CalendarEvent{event}, nil, now)
	if len(due) != 0 || !next.DueAt.Equal(now.Add(30*time.Minute)) {
		t.Fatal("extended meeting")
	}
	due, next = rule.Plan(nil, nil, now.Add(30*time.Minute))
	if len(due) != 0 || next.ID != "" {
		t.Fatal("cancelled meeting")
	}
	due, next = rule.Plan([]CalendarEvent{event, event}, nil, now.Add(30*time.Minute))
	if len(due) != 1 || due[0].ID != id || next.ID != "" {
		t.Fatal("duplicate in feed or wrong timing")
	}
	sent := map[string]time.Time{id: now}
	event.EventKey = "changed-transport"
	due, next = rule.Plan([]CalendarEvent{event}, sent, now.Add(time.Hour))
	if len(due) != 0 || next.ID != "" {
		t.Fatal("sent item not suppressed")
	}
	event.RepeatInstanceID = "8"
	event.StartAt, event.EndAt = event.StartAt.AddDate(0, 0, 14), event.EndAt.AddDate(0, 0, 14)
	due, next = rule.Plan([]CalendarEvent{event}, sent, now)
	if len(due) != 0 || next.ID == id || next.ID == "" {
		t.Fatal("next recurrence suppressed")
	}
}

func TestMeetingFiltersAndCatchup(t *testing.T) {
	now := time.Date(2026, 12, 24, 16, 30, 0, 0, kst)
	rule := MeetingRule{Enabled: true, Keyword: "정기회의"}
	e := CalendarEvent{EventKey: "key", Title: "정기 회의", StartAt: now.Add(-time.Hour), EndAt: now}
	for _, d := range []time.Duration{0, time.Minute, 11 * time.Hour} {
		due, _ := rule.Plan([]CalendarEvent{e}, nil, now.Add(d))
		if len(due) != 1 || !due[0].DueAt.Equal(now) {
			t.Errorf("missing catch-up %s", d)
		}
	}
	for _, change := range []func(*MeetingRule, *CalendarEvent){
		func(r *MeetingRule, e *CalendarEvent) { r.Keyword = "   " },
		func(r *MeetingRule, e *CalendarEvent) { r.Enabled = false },
		func(r *MeetingRule, e *CalendarEvent) { r.Since = now.Add(time.Second) },
		func(r *MeetingRule, e *CalendarEvent) { e.AllDay = true },
		func(r *MeetingRule, e *CalendarEvent) { e.Title = "정기 보고" },
		func(r *MeetingRule, e *CalendarEvent) { e.EventKey = "" },
		func(r *MeetingRule, e *CalendarEvent) { e.EndAt = e.StartAt },
		func(r *MeetingRule, e *CalendarEvent) {
			e.StartAt = now.Add(-15 * time.Hour)
			e.EndAt = now.Add(-13 * time.Hour)
		},
	} {
		r, row := rule, e
		change(&r, &row)
		due, next := r.Plan([]CalendarEvent{row}, nil, now.Add(time.Minute))
		if len(due) != 0 || next.ID != "" {
			t.Errorf("unexpected alert %+v %+v", r, row)
		}
	}
}
