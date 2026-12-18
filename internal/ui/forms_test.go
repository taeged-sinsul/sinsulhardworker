package ui

import (
	"errors"
	"strings"
	"testing"
	"time"

	"sinsulhardworker/internal/inputfmt"
)

// Shorthand dates and times submit as the canonical values they name.
func TestWorkInputShorthand(t *testing.T) {
	now := time.Date(2026, 3, 2, 8, 0, 0, 0, time.Local)
	for _, tc := range []struct {
		date, hhmm string
		due        time.Time
		notify     bool
	}{
		{"20261012", "930", time.Date(2026, 10, 12, 9, 30, 0, 0, time.Local), true},
		{"2026.10.12", "0930", time.Date(2026, 10, 12, 9, 30, 0, 0, time.Local), true},
		{"2026-10-12", "9", time.Date(2026, 10, 12, 9, 0, 0, 0, time.Local), true},
		{"2026년 10월 12일", "21시 5분", time.Date(2026, 10, 12, 21, 5, 0, 0, time.Local), true},
		{" 2026-10-12 ", " ", time.Date(2026, 10, 12, 23, 59, 0, 0, time.Local), false},
		{"２０２６１０１２", "１８:００", time.Date(2026, 10, 12, 18, 0, 0, 0, time.Local), true},
	} {
		w, err := workInput(" 보고 ", tc.date, tc.hhmm, now)
		if err != nil || w.title != "보고" || !w.due.Equal(tc.due) || w.notify != tc.notify || !w.received.Equal(now) {
			t.Errorf("%q %q: %+v %v", tc.date, tc.hhmm, w, err)
		}
	}
	// Work already due is received when due.
	past, err := workInput("보고", "2026-03-01", "09:00", now)
	if err != nil || !past.received.Equal(past.due) {
		t.Fatal("past due", past, err)
	}
	// Each error names its own field; a time error never mentions a date.
	for _, tc := range []struct{ title, date, hhmm, field, msg string }{
		{" ", "2026-10-12", "", "title", workTitleMissing},
		{"보고", "2026-02-30", "09:00", "date", workDateInvalid},
		{"보고", "", "09:00", "date", workDateInvalid},
		{"보고", "2026-10-12", "24:00", "time", workTimeInvalid},
		{"보고", "2026-10-12", "9:75", "time", workTimeInvalid},
		{"보고", "2026-10-12", "아침", "time", workTimeInvalid},
	} {
		_, err := workInput(tc.title, tc.date, tc.hhmm, now)
		if errField(err) != tc.field || err.Error() != tc.msg || friendlyErrorKO("", err) != tc.msg {
			t.Errorf("%+v: %v (%s)", tc, err, errField(err))
		}
	}
	for _, word := range []string{"날짜", "기한", "YYYY"} {
		if strings.Contains(workTimeInvalid, word) {
			t.Errorf("quick add time error %q mentions %q", workTimeInvalid, word)
		}
	}
}

func TestRoutineInput(t *testing.T) {
	r, err := routineInput(" 주간 보고 ", "930", "15", false, 0)
	if err != nil || r.name != "주간 보고" || r.at != "09:30" || r.preAlert != 15 {
		t.Fatal(r, err)
	}
	// A blank pre-alert is none; full-width digits are digits.
	if r, err := routineInput("보고", "18", "", true, 1<<1); err != nil || r.at != "18:00" || r.preAlert != 0 {
		t.Fatal(r, err)
	}
	if r, err := routineInput("보고", "0900", "１０", false, 0); err != nil || r.preAlert != 10 {
		t.Fatal(r, err)
	}
	for _, tc := range []struct {
		name, at, pre string
		weekly        bool
		mask          int
		field, msg    string
	}{
		{"", "09:00", "0", false, 0, "name", routineNameMissing},
		{"보고", "", "0", false, 0, "time", routineTimeInvalid},
		{"보고", "25:00", "0", false, 0, "time", routineTimeInvalid},
		{"보고", "09:00", "1440", false, 0, "pre", routinePreInvalid},
		{"보고", "09:00", "-1", false, 0, "pre", routinePreInvalid},
		{"보고", "09:00", "열", false, 0, "pre", routinePreInvalid},
		{"보고", "09:00", "0", true, 0, "days", routineNoWeekday},
	} {
		_, err := routineInput(tc.name, tc.at, tc.pre, tc.weekly, tc.mask)
		if errField(err) != tc.field || err.Error() != tc.msg {
			t.Errorf("%+v: %v", tc, err)
		}
	}
	if routineNoWeekday != "요일을 하나 이상 선택해 주세요." {
		t.Fatal(routineNoWeekday)
	}
}

// A later start moves the end of a new Flow event one hour after it.
func TestAutoEndTime(t *testing.T) {
	for _, tc := range []struct {
		start, end, want string
		ok               bool
	}{
		{"11:00", "10:00", "12:00", true},
		{"10:00", "10:00", "11:00", true},
		{"10:30", "", "11:30", true},
		{"10:30", "나중", "11:30", true},
		{"23:15", "10:00", "23:59", true},
		{"23:59", "10:00", "23:59", true}, // clamped; validation reports an end not after the start
		{"09:00", "10:00", "", false},
		{"09:30", "1000", "", false}, // the end parses as 10:00
		{"1", "10:00", "", false},    // still typing
		{"113", "10:00", "", false},  // still typing
		{"", "10:00", "", false},
		{"25:00", "10:00", "", false},
	} {
		got, ok := autoEndTime(tc.start, tc.end)
		if got != tc.want || ok != tc.ok {
			t.Errorf("%q %q: got %q %v", tc.start, tc.end, got, ok)
		}
	}
}

// Backspace after a separator deletes the digit before it.
func TestMaskBackspace(t *testing.T) {
	for _, tc := range []struct {
		text  string
		caret int
		sep   rune
		want  string // formatted result
		at    int
		ok    bool
	}{
		{"2026-03", 5, '-', "2020-3", 3, true},
		{"2026-03-02", 8, '-', "2026-00-2", 6, true},
		{"2026-", 5, '-', "202", 3, true},
		{"09:30", 3, ':', "030", 1, true},
		{"2026-03", 6, '-', "", 0, false}, // not after a separator
		{"2026-03", 0, '-', "", 0, false},
		{"2026.3", 5, '-', "", 0, false},
		{"9시:", 3, ':', "", 0, false},
	} {
		digits, at, ok := maskBackspace(tc.text, tc.caret, tc.sep)
		if ok != tc.ok {
			t.Errorf("%q@%d: ok %v", tc.text, tc.caret, ok)
			continue
		}
		if !ok {
			continue
		}
		format := inputfmt.FormatDateLive
		if tc.sep == ':' {
			format = inputfmt.FormatTimeLive
		}
		got, caret, _ := format(digits, at)
		if got != tc.want || caret != tc.at {
			t.Errorf("%q@%d: got %q@%d, want %q@%d", tc.text, tc.caret, got, caret, tc.want, tc.at)
		}
	}
}

func TestFieldError(t *testing.T) {
	err := invalidField("date", workDateInvalid)
	var k koError
	if !errors.As(err, &k) || string(k) != workDateInvalid || errField(err) != "date" || errField(errors.New("x")) != "" || errField(nil) != "" {
		t.Fatal(err)
	}
	if friendlyErrorKO("", step("업무를 추가하지 못했습니다.", err)) != "업무를 추가하지 못했습니다. "+workDateInvalid {
		t.Fatal(friendlyErrorKO("", step("업무를 추가하지 못했습니다.", err)))
	}
}
