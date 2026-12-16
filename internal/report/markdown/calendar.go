// Package markdown renders the personal work journal and owns every value
// that must be computed deterministically in Go rather than guessed by AI:
// Day N, Korean weekday, previous-journal discovery, carry-over items and the
// monthly overtime ledger.
package markdown

import (
	"fmt"
	"time"
)

// DayCountMode selects how Day N is counted from the hire date.
type DayCountMode string

const (
	DayCountCalendar DayCountMode = "calendar" // every calendar day counts
	DayCountBusiness DayCountMode = "business" // Monday-Friday minus holidays
)

var koreanWeekdays = [...]string{"일", "월", "화", "수", "목", "금", "토"}

// KoreanWeekday returns 월..일 for t.
func KoreanWeekday(t time.Time) string { return koreanWeekdays[t.Weekday()] }

func dateOnly(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// ComputeDayNumber returns the 1-based day index of targetDate counted from
// hireDate (the hire date itself is Day 1). In business mode weekends and the
// given holidays are skipped; a non-working target keeps the count of the last
// working day. It fails when targetDate precedes hireDate.
func ComputeDayNumber(hireDate, targetDate time.Time, mode DayCountMode, holidays ...time.Time) (int, error) {
	h, t := dateOnly(hireDate), dateOnly(targetDate)
	if t.Before(h) {
		return 0, fmt.Errorf("markdown: target date %s is before hire date %s", t.Format(time.DateOnly), h.Format(time.DateOnly))
	}
	switch mode {
	case "", DayCountCalendar:
		return int(t.Sub(h).Hours()/24) + 1, nil
	case DayCountBusiness:
		skip := map[time.Time]bool{}
		for _, d := range holidays {
			skip[dateOnly(d)] = true
		}
		n := 0
		for d := h; !d.After(t); d = d.AddDate(0, 0, 1) {
			if wd := d.Weekday(); wd != time.Saturday && wd != time.Sunday && !skip[d] {
				n++
			}
		}
		return n, nil
	default:
		return 0, fmt.Errorf("markdown: unknown day count mode %q", mode)
	}
}

// FormatYYMMDD formats t as yymmdd.
func FormatYYMMDD(t time.Time) string { return t.Format("060102") }
