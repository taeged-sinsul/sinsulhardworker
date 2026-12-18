package ui

import (
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"sinsulhardworker/internal/inputfmt"
)

// Form input rules without Win32 calls, so they are tested on every platform.
// Dates and times are forgiving: 20261012, 2026.10.12 and 930 are accepted and
// stored as 2026-10-12 and 09:30.

// workFields is validated one-off work.
type workFields struct {
	title         string
	received, due time.Time
	notify        bool
}

// workInput validates one-off work due on date at hhmm. A blank time means
// no alarm and the end of the day. Errors name the field to mark: title, date
// or time. The date error only arises where the form has a date field.
func workInput(title, date, hhmm string, now time.Time) (workFields, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return workFields{}, invalidField("title", workTitleMissing)
	}
	day, ok := inputfmt.NormalizeDate(date)
	if !ok {
		return workFields{}, invalidField("date", workDateInvalid)
	}
	w := workFields{title: title, notify: strings.TrimSpace(hhmm) != ""}
	at := "23:59"
	if w.notify {
		if at, ok = inputfmt.NormalizeTime(hhmm); !ok {
			return workFields{}, invalidField("time", workTimeInvalid)
		}
	}
	due, err := time.ParseInLocation("2006-01-02 15:04", day+" "+at, time.Local)
	if err != nil {
		return workFields{}, invalidField("date", workDateInvalid)
	}
	w.due, w.received = due, now
	if due.Before(now) {
		w.received = due
	}
	return w, nil
}

// routineFields is a validated routine time and pre-alert.
type routineFields struct {
	name, at string
	preAlert int
}

// routineInput validates a routine. A blank pre-alert means none. A weekly
// routine needs at least one weekday. Errors name the field to mark: name,
// time, pre or days.
func routineInput(name, at, pre string, weekly bool, weekdays int) (routineFields, error) {
	r := routineFields{name: strings.TrimSpace(name)}
	if r.name == "" {
		return r, invalidField("name", routineNameMissing)
	}
	var ok bool
	if r.at, ok = inputfmt.NormalizeTime(at); !ok {
		return r, invalidField("time", routineTimeInvalid)
	}
	if pre = strings.TrimSpace(inputfmt.NormalizeDigits(pre)); pre != "" {
		n, err := strconv.Atoi(pre)
		if err != nil || n < 0 || n > 1439 {
			return r, invalidField("pre", routinePreInvalid)
		}
		r.preAlert = n
	}
	if weekly && weekdays == 0 {
		return r, invalidField("days", routineNoWeekday)
	}
	return r, nil
}

// autoEndTime returns the end time to show after the start time of a new
// event changed: one hour after start, at most 23:59, when start is a
// complete HH:MM time and end is missing, invalid or not after it.
func autoEndTime(start, end string) (string, bool) {
	s, ok := inputfmt.NormalizeTime(start)
	if !ok || strings.TrimSpace(start) != s {
		return "", false
	}
	if e, ok := inputfmt.NormalizeTime(end); ok && e > s {
		return "", false
	}
	t, _ := time.Parse("15:04", s)
	next := "23:59"
	if t.Hour() < 23 {
		next = t.Add(time.Hour).Format("15:04")
	}
	if next == strings.TrimSpace(end) {
		return "", false
	}
	return next, true
}

// maskBackspace handles Backspace right after the separator of a formatted
// date or time, such as 2026-|03: it deletes the digit before the separator
// instead of leaving the caret stuck there. It returns the remaining digits
// and the caret among them, to be formatted again, and ok when the text is
// only digits and sep and the caret, a UTF-16 offset, follows a separator.
func maskBackspace(text string, caret int, sep rune) (digits string, at int, ok bool) {
	u := utf16.Encode([]rune(inputfmt.NormalizeDigits(text)))
	if caret < 2 || caret > len(u) || rune(u[caret-1]) != sep || u[caret-2] < '0' || u[caret-2] > '9' {
		return "", 0, false
	}
	var b strings.Builder
	for i, r := range u {
		switch {
		case rune(r) == sep:
		case r >= '0' && r <= '9':
			if i == caret-2 {
				continue
			}
			if i < caret-2 {
				at++
			}
			b.WriteByte(byte(r))
		default:
			return "", 0, false
		}
	}
	return b.String(), at, true
}
