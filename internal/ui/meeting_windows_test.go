package ui

import (
	"testing"

	"sinsulhardworker/internal/domain"
)

func TestMeetingFormInIsolatedMode(t *testing.T) {
	store, settings, dir := setupReport(t)
	settings.FlowMode = domain.FlowDirect
	a := headlessApp(t, store, settings, dir, true)
	a.navigate(flowTab)
	p := a.pages[flowTab]
	p.openMeetingRule("  제9회  운영 회의 ")
	if p.active != 4 {
		t.Fatal("missing meeting editor")
	}
	checkControlBounds(t, p)
	var fields []*control
	var enabled, delay, save *control
	for _, c := range p.controls {
		if !p.shown(c.item) {
			continue
		}
		switch c.kind {
		case ctlCheck:
			enabled = c
		case ctlEdit:
			fields = append(fields, c)
		case ctlCombo:
			delay = c
		case ctlPrimary:
			save = c
		}
	}
	if len(fields) != 2 || enabled == nil || delay == nil || save == nil {
		t.Fatal("incomplete meeting editor")
	}
	if !enabled.checked() || fields[0].value() != "제9회 운영 회의" || fields[1].value() != minutesMessage || delay.index() != 0 {
		t.Fatal("defaults or title prefill")
	}
	fields[0].set("  ")
	save.click()
	if !fields[0].invalid || a.meetingWatch.rule.Enabled {
		t.Fatal("accepted empty pattern")
	}
	fields[0].set("운영 회의")
	fields[1].set("회의록 발송")
	delay.choose(2)
	save.click()
	state, err := store.MeetingReminder()
	check(t, err)
	if state.Rule.Keyword != "운영 회의" || state.Rule.Message != "회의록 발송" || state.Rule.DelayMinutes != 10 || state.Rule.Since.IsZero() || !state.Rule.Enabled {
		t.Fatal("not saved", state.Rule)
	}
	if a.meetingWatch.busy || a.meetingWatch.timer != nil || len(a.meetingQueue) != 0 {
		t.Fatal("isolated app must never poll or dispatch")
	}
	enabled.setChecked(false)
	save.click()
	state, err = store.MeetingReminder()
	check(t, err)
	if state.Rule.Enabled || state.Rule.Keyword != "운영 회의" {
		t.Fatal("disable should keep the pattern")
	}
}
