package flow

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"time"
)

// MeetingRule follows matching occurrences, not a weekly recurrence. Since
// prevents a newly enabled rule from notifying about already-finished work.
type MeetingRule struct {
	Enabled          bool
	Keyword, Message string
	DelayMinutes     int
	Since            time.Time
}

type MeetingAlert struct {
	ID, Title    string
	EndAt, DueAt time.Time
}

func meetingText(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), ""))
}

func (r MeetingRule) Matches(e CalendarEvent) bool {
	if !r.Enabled || e.AllDay || e.StartAt.IsZero() || !e.EndAt.After(e.StartAt) ||
		(e.EventSrno == "" && e.EventKey == "") || r.DelayMinutes < 0 || r.DelayMinutes > 1440 {
		return false
	}
	keyword := meetingText(r.Keyword)
	return keyword != "" && strings.Contains(meetingText(e.Title), keyword)
}

// The PB cache and the direct API use different event keys. Prefer a stable
// occurrence ID shared by both, falling back to the start instant for series
// without an instance ID. Store neither the title nor attendee details.
func meetingID(e CalendarEvent) string {
	id := cmp.Or(e.EventSrno, e.EventKey)
	instance := cmp.Or(e.RepeatInstanceID, e.StartAt.UTC().Format(time.RFC3339Nano))
	return fmt.Sprintf("%x", sha256.Sum256([]byte(e.CalendarSrno+"\x00"+id+"\x00"+instance)))
}

// Plan uses the latest complete snapshot. Never merge with an earlier result:
// a missing occurrence may have been cancelled or moved out of range. Catch up
// after a short outage, without replaying old meetings after a weekend away.
func (r MeetingRule) Plan(events []CalendarEvent, sent map[string]time.Time, now time.Time) (due []MeetingAlert, next MeetingAlert) {
	seen := make(map[string]bool)
	for _, e := range events {
		if !r.Matches(e) {
			continue
		}
		at := e.EndAt.Add(time.Duration(r.DelayMinutes) * time.Minute)
		if at.Before(r.Since) || now.Sub(at) > 12*time.Hour {
			continue
		}
		id := meetingID(e)
		if _, ok := sent[id]; ok || seen[id] {
			continue
		}
		seen[id] = true
		alert := MeetingAlert{ID: id, Title: strings.Join(strings.Fields(e.Title), " "), EndAt: e.EndAt, DueAt: at}
		if !at.After(now) {
			due = append(due, alert)
		} else if next.ID == "" || at.Before(next.DueAt) {
			next = alert
		}
	}
	slices.SortStableFunc(due, func(a, b MeetingAlert) int { return a.DueAt.Compare(b.DueAt) })
	return due, next
}
