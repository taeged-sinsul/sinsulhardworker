package ui

import (
	"slices"
	"testing"
	"time"

	"github.com/rodrigocfd/windigo/win"
	"sinsulhardworker/internal/connector/flow"
)

func TestFlowGridWeeksAndBoundaries(t *testing.T) {
	for _, tc := range []struct {
		year  int
		month time.Month
		start string
		rows  int
	}{
		{2026, time.February, "2026-02-01", 4},
		{2024, time.February, "2024-01-28", 5},
		{2026, time.August, "2026-07-26", 6},
		{2026, time.January, "2025-12-28", 5},
	} {
		g := flowMonthGrid{day: time.Date(tc.year, tc.month, 1, 0, 0, 0, 0, flowZone)}
		start, n := g.weeks()
		if n != tc.rows || start.Format(time.DateOnly) != tc.start {
			t.Errorf("%v start=%s weeks=%d", tc, start, n)
		}
		for _, dpi := range []int{72, 96, 120, 144, 192} {
			cv := canvas{dpi: dpi}
			r := cv.rect(262, 178, 513, 421)
			m := g.layout(cv, r)
			for i := range 7 * m.rows {
				cell := m.cell(i)
				if got, slot := m.hit(cell.Left, cell.Top); got != i || slot != -1 {
					t.Fatal("date hit", dpi, i, got, slot)
				}
				if got, _ := m.hit(cell.Right-1, cell.Bottom-1); got != i {
					t.Fatal("boundary", dpi, i, got)
				}
				for j := range m.capacity(cell) {
					if got, slot := m.hit(cell.Left+8, cell.Top+m.rowTop+int32(j)*m.rowHeight+3); got != i || slot != j {
						t.Fatal("event hit", dpi, i, j, got, slot)
					}
				}
			}
			if i, _ := m.hit(r.Left, r.Top+1); i >= 0 {
				t.Fatal("weekday header selected")
			}
			if i, _ := m.hit(r.Right, r.Bottom); i >= 0 {
				t.Fatal("outside")
			}
		}
	}
	jan := time.Date(2024, 1, 31, 10, 0, 0, 0, flowZone)
	if got := shiftFlowMonth(jan, 1).Format(time.DateOnly); got != "2024-02-29" {
		t.Fatal("month overflow", got)
	}
	if got := shiftFlowMonth(jan, -1).Format(time.DateOnly); got != "2023-12-31" {
		t.Fatal("year rollover", got)
	}
}

func TestFlowMonthDayAgenda(t *testing.T) {
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, flowZone)
	g := flowMonthGrid{day: day}
	g.populate([]flow.CalendarEvent{
		{EventKey: "before", StartAt: day.Add(-time.Hour), EndAt: day.Add(-time.Minute)},
		{EventKey: "trip", StartAt: day.Add(-time.Hour), EndAt: day.Add(40 * time.Hour), AllDay: true},
		{EventKey: "meeting", StartAt: day.Add(time.Minute).UTC(), EndAt: day.Add(time.Hour).UTC()},
		{EventKey: "last", StartAt: day.AddDate(0, 0, 30), EndAt: day.AddDate(1, 0, 0)},
		{EventKey: "after", StartAt: day.AddDate(0, 1, 0)},
	})
	if !slices.Equal(g.byDay[1], []int{1, 2}) || !slices.Equal(g.byDay[2], []int{1}) || len(g.byDay[3]) != 0 || !slices.Equal(g.byDay[31], []int{3}) {
		t.Fatal(g.byDay)
	}
	m := g.layout(canvas{dpi: 96}, win.RECT{Right: 512, Bottom: 420})
	picked := time.Time{}
	key := ""
	g.pick = func(d time.Time, k string) { picked, key = d, k }
	g.click(m, 2, 1)
	if !picked.Equal(day) || key != "meeting" {
		t.Fatal("click title", picked, key)
	}
	g.click(m, 1, 0)
	if !picked.Equal(day.AddDate(0, 0, -1)) || key != "" {
		t.Fatal("click previous month", picked, key)
	}
	g.populate(nil)
	if len(g.byDay[1]) != 0 || len(g.events) != 0 {
		t.Fatal("stale agenda")
	}
}
