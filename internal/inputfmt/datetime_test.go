package inputfmt

import (
	"testing"
	"unicode/utf16"
)

func TestNormalizeDigits(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "0123456789": "0123456789", "０１２３４５６７８９": "0123456789",
		" 🕘９시 3０분.": " 🕘9시 30분.",
	} {
		if got := NormalizeDigits(in); got != want {
			t.Errorf("NormalizeDigits(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalizeDate(t *testing.T) {
	for in, want := range map[string]string{
		"20261012": "2026-10-12", "2026.10.12": "2026-10-12", "2026/10/12": "2026-10-12",
		" 2026 10 12 ": "2026-10-12", "2026\t3\u30002": "2026-03-02", "2026-3-2": "2026-03-02",
		"2026년 3월 2일": "2026-03-02", "２０２６년３월２일": "2026-03-02",
		" ２０２６１０１２ ": "2026-10-12", "2026. 3. 2": "2026-03-02",
		"2024-02-29": "2024-02-29", "20000229": "2000-02-29", "19000229": "",
		"2026-02-30": "", "2026-02-29": "", "2024/13/40": "", "20260001": "", "2026-1-0": "",
		"": "", "  ": "", "2026101": "", "202610123": "", "26-03-02": "", "2026-003-2": "",
		"2026--3-2": "", "2026-03-02x": "", "2026년 3일 2월": "", "2026a3b2": "",
	} {
		if got, ok := NormalizeDate(in); got != want || ok != (want != "") {
			t.Errorf("NormalizeDate(%q) = (%q, %t), want (%q, %t)", in, got, ok, want, want != "")
		}
	}
}

func TestNormalizeTime(t *testing.T) {
	for in, want := range map[string]string{
		"9": "09:00", "14": "14:00", "930": "09:30", "0930": "09:30", "125": "01:25",
		"9:5": "09:05", "09:05": "09:05", "9.5": "09:05", "14.30": "14:30",
		"9시 30분": "09:30", "9시": "09:00", " ９시５분 ": "09:05", " ０９３０ ": "09:30",
		"０:０": "00:00", "0": "00:00", "000": "00:00", "2359": "23:59", "23:59": "23:59",
		"": "", "  ": "", "24": "", "2400": "", "25:00": "", "12:60": "", "999": "",
		"00000": "", "9:": "", ":30": "", "9:3:2": "", "9.500": "", "09 30": "",
		"9분": "", "24시": "", "12시 60분": "", "9시 30": "", "-1": "", "9am": "",
	} {
		if got, ok := NormalizeTime(in); got != want || ok != (want != "") {
			t.Errorf("NormalizeTime(%q) = (%q, %t), want (%q, %t)", in, got, ok, want, want != "")
		}
	}
}

type liveFormatter func(string, int) (string, int, bool)

func checkLive(t *testing.T, format liveFormatter, in string, caret int, want string, wantCaret int) {
	t.Helper()
	got, c, changed := format(in, caret)
	if got != want || c != wantCaret || changed != (in != want) {
		t.Errorf("format(%q, %d) = (%q, %d, %t), want (%q, %d, %t)", in, caret, got, c, changed, want, wantCaret, in != want)
	}
	if again, next, changed := format(got, c); changed || again != got || next != c {
		t.Errorf("second format(%q, %d) = (%q, %d, %t)", got, c, again, next, changed)
	}
}

func TestSequentialTyping(t *testing.T) {
	for _, tc := range []struct {
		format liveFormatter
		keys   string
		want   []string
	}{
		{FormatDateLive, "20261012", []string{"2", "20", "202", "2026", "2026-1", "2026-10", "2026-10-1", "2026-10-12"}},
		{FormatDateLive, "2026-10-12", []string{"2", "20", "202", "2026", "2026-", "2026-1", "2026-10", "2026-10-", "2026-10-1", "2026-10-12"}},
		{FormatTimeLive, "０９３０", []string{"0", "09", "093", "09:30"}},
		{FormatTimeLive, "930", []string{"9", "93", "930"}},
		{FormatTimeLive, "125", []string{"1", "12", "125"}},
		{FormatTimeLive, "9:30", []string{"9", "9:", "9:3", "9:30"}},
	} {
		var current string
		for i, key := range []rune(tc.keys) {
			checkLive(t, tc.format, current+string(key), len(current)+1, tc.want[i], len(tc.want[i]))
			current = tc.want[i]
		}
	}
}

func TestLivePasteAndMiddleEdits(t *testing.T) {
	for _, tc := range []struct {
		format   liveFormatter
		in, want string
		carets   []int // expected output offset for each possible input offset
	}{
		{FormatDateLive, "２０２６１０１２", "2026-10-12", []int{0, 1, 2, 3, 4, 6, 7, 9, 10}},
		{FormatDateLive, "202610-12", "2026-10-12", []int{0, 1, 2, 3, 4, 6, 7, 8, 9, 10}},
		{FormatDateLive, "2026-1012", "2026-10-12", []int{0, 1, 2, 3, 4, 5, 6, 7, 9, 10}},
		{FormatDateLive, "202610-", "2026-10-", []int{0, 1, 2, 3, 4, 6, 7, 8}},
		{FormatDateLive, "20261012345", "2026-10-12", []int{0, 1, 2, 3, 4, 6, 7, 9, 10, 10, 10, 10}},
		{FormatDateLive, "2026-10-123", "2026-10-12", []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 10}},
		{FormatTimeLive, "0930", "09:30", []int{0, 1, 2, 4, 5}},
		{FormatTimeLive, "１２３４５６", "12:34", []int{0, 1, 2, 4, 5, 5, 5}},
	} {
		for caret, wantCaret := range tc.carets {
			checkLive(t, tc.format, tc.in, caret, tc.want, wantCaret)
		}
	}
}

func TestLivePassThrough(t *testing.T) {
	for _, tc := range []struct {
		format liveFormatter
		inputs []string
	}{
		{FormatDateLive, []string{"", "-", "2026-", "2026-10-", "2026-10-12", "202-10-12", "2026-3-2", "２０２６.３.２", "2026--1", "2026-10--", "20261012-", "202610123x", " 20261012 ", "2026년 3월 2일", "📆2026"}},
		{FormatTimeLive, []string{"", "9", "930", "125", "9:30", "09:30", "1:5", "9시 30분", "９.５", "12345x", " 1234 ", "🕘9"}},
	} {
		for _, in := range tc.inputs {
			for caret := 0; caret <= len(utf16.Encode([]rune(in))); caret++ {
				checkLive(t, tc.format, in, caret, in, caret)
			}
		}
	}
}
