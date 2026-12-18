// Package inputfmt formats date and time edits and validates completed input.
package inputfmt

import (
	"regexp"
	"strings"
	"time"
)

// NormalizeDigits converts full-width digits to ASCII, leaving other text intact.
func NormalizeDigits(text string) string {
	return strings.Map(func(r rune) rune {
		if r >= '０' && r <= '９' {
			return '0' + r - '０'
		}
		return r
	}, text)
}

var (
	dateParts  = regexp.MustCompile(`^([0-9]{4})(?: *[-./] *| )([0-9]{1,2})(?: *[-./] *| )([0-9]{1,2})$`)
	koreanDate = regexp.MustCompile(`^([0-9]{4}) *년 *([0-9]{1,2}) *월 *([0-9]{1,2}) *일$`)
	timeParts  = regexp.MustCompile(`^([0-9]{1,2}) *[:.] *([0-9]{1,2})$`)
	koreanTime = regexp.MustCompile(`^([0-9]{1,2}) *시(?: *([0-9]{1,2}) *분)?$`)
)

func pad(s string) string {
	if len(s) == 1 {
		return "0" + s
	}
	return s
}

func digitsOnly(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// NormalizeDate returns YYYY-MM-DD for a compact, separated or Korean date.
// Blank or invalid input returns ("", false).
func NormalizeDate(text string) (string, bool) {
	s := strings.Join(strings.Fields(NormalizeDigits(text)), " ")
	var canonical string
	if len(s) == 8 && digitsOnly(s) {
		canonical = s[:4] + "-" + s[4:6] + "-" + s[6:]
	} else {
		parts := dateParts.FindStringSubmatch(s)
		if parts == nil {
			parts = koreanDate.FindStringSubmatch(s)
		}
		if parts == nil {
			return "", false
		}
		canonical = parts[1] + "-" + pad(parts[2]) + "-" + pad(parts[3])
	}
	if _, err := time.Parse(time.DateOnly, canonical); err != nil {
		return "", false
	}
	return canonical, true
}

// NormalizeTime returns HH:MM for a 24-hour time. One or two digits denote
// hours, and longer compact times end in MM. Blank or invalid input returns ("", false).
func NormalizeTime(text string) (string, bool) {
	s := strings.Join(strings.Fields(NormalizeDigits(text)), " ")
	var hour, minute string
	if digitsOnly(s) {
		switch len(s) {
		case 1, 2:
			hour = s
		case 3, 4:
			hour, minute = s[:len(s)-2], s[len(s)-2:]
		default:
			return "", false
		}
	} else {
		parts := timeParts.FindStringSubmatch(s)
		if parts == nil {
			parts = koreanTime.FindStringSubmatch(s)
		}
		if parts == nil {
			return "", false
		}
		hour, minute = parts[1], parts[2]
	}
	if minute == "" {
		minute = "00"
	}
	hour, minute = pad(hour), pad(minute)
	if hour > "23" || minute > "59" {
		return "", false
	}
	return hour + ":" + minute, true
}

// FormatDateLive converts digits to ASCII, keeps the first eight, and adds
// hyphens before digits five and seven. Typed hyphens after four or six digits
// are retained, even at the end. Other input and its caret pass through unchanged.
// Carets are UTF-16 offsets (one unit per accepted character). The caret stays
// after the same digits or typed hyphen. changed reports a text change only.
func FormatDateLive(text string, caret int) (formatted string, newCaret int, changed bool) {
	s := NormalizeDigits(text)
	var out strings.Builder
	digits := 0
	for i := 0; i < len(s); i++ {
		separator := digits == 4 || digits == 6
		afterHyphen := i > 0 && s[i-1] == '-'
		switch {
		case s[i] == '-':
			if !separator || afterHyphen {
				return text, caret, false
			}
			out.WriteByte('-')
		case s[i] >= '0' && s[i] <= '9':
			if digits == 8 {
				continue
			}
			if separator && !afterHyphen {
				out.WriteByte('-')
			}
			out.WriteByte(s[i])
			digits++
		default:
			return text, caret, false
		}
		if i < caret {
			newCaret = out.Len()
		}
	}
	formatted = out.String()
	return formatted, newCaret, formatted != text
}

// FormatTimeLive converts plain digits to ASCII, keeps the first four, and
// inserts a colon only when all four are present. Explicit colons and other
// free-form input pass through unchanged. Carets and changed follow FormatDateLive.
func FormatTimeLive(text string, caret int) (formatted string, newCaret int, changed bool) {
	s := NormalizeDigits(text)
	if !digitsOnly(s) {
		return text, caret, false
	}
	newCaret = min(max(caret, 0), len(s), 4)
	if len(s) >= 4 {
		s = s[:2] + ":" + s[2:4]
		if newCaret > 2 {
			newCaret++
		}
	}
	return s, newCaret, s != text
}
