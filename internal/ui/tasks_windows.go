package ui

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/rodrigocfd/windigo/co"
	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/report/markdown"
)

func (a *app) flush() bool {
	if !a.dirty {
		return true
	}
	a.main.KillTimer(saveTimer)
	raw, err := a.note.GetWindowText()
	if err == nil {
		err = a.store.SaveDailyNote(domain.DailyNote{Date: a.day.Format(time.DateOnly), RawText: strings.ReplaceAll(raw, "\r\n", "\n")})
	}
	if err != nil {
		a.setSaved(memoSaveFailed)
		a.warn(step("메모를 저장하지 못했습니다.", err))
		return false
	}
	a.dirty = false
	a.triggerSync()
	a.setSaved(memoSaved)
	return true
}

// savedInk is the color of the autosave caption: green once saved, red on
// failure and muted while saving.
func savedInk(saved string) int {
	switch saved {
	case memoSaveFailed:
		return red
	case memoSaving:
		return muted
	}
	return okInk
}

// memoTitle names the scratchpad: 오늘의 메모 today, otherwise its date,
// e.g. 메모 · 6월 1일 (월).
func memoTitle(day, now time.Time) string {
	if day.Format(time.DateOnly) == now.Format(time.DateOnly) {
		return memoToday
	}
	return fmt.Sprintf("메모 · %d월 %d일 (%s)", int(day.Month()), day.Day(), markdown.KoreanWeekday(day))
}
func (a *app) switchDay(t time.Time) {
	if !a.flush() {
		return
	}
	if a.note == nil {
		a.day = t
		return
	}
	n, err := a.store.DailyNote(t.Format(time.DateOnly))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		a.fault(step("메모를 불러오지 못했습니다.", err))
		return
	}
	a.day = t
	a.loading = true
	a.note.set(n.RawText)
	a.loading = false
	a.setSaved(memoSaved)
	if a.tab == 0 && a.pages[0].refresh != nil {
		a.pages[0].refresh()
	}
	a.main.InvalidateRect(nil, false)
}

func dayLabel(t time.Time) string {
	return t.Format("2006. 1. 2.") + " (" + markdown.KoreanWeekday(t) + ")"
}

// journal is the Today screen: a scratchpad on the left, today's work on the right.
func (p *page) journal() {
	p.cols = []span{{contentL, 754}, {770, contentR}}
	p.yb = 300
	// Header: date navigation and the main action.
	p.iconButton(248, 22, 34, "\ue76b", func() { p.switchDay(p.day.AddDate(0, 0, -1)) })
	p.left(func() {
		p.dynamic(290, 22, 210, 34, fontPage, ink, co.DT_CENTER, func() string { return dayLabel(p.day) })
	})
	p.iconButton(508, 22, 34, "\ue76c", func() { p.switchDay(p.day.AddDate(0, 0, 1)) })
	p.button(550, 22, 60, "오늘", false, func() { p.switchDay(time.Now()) })
	p.with(anchorRight, span{contentL, contentR}, func() {
		// A draft under review is offered as a way back, never as a disabled button.
		p.when(func() bool { return p.draft != nil }, func() {
			p.infoButton(784, 22, 204, draftResume, func() { p.navigate(reviewTab) })
		})
		compose := p.button(1000, 22, 136, "일지 작성", true, p.generate)
		compose.busyFn = func() bool { return p.busy }
	})

	// Scratchpad.
	p.card(248, 76, 506, 574)
	p.dynamic(268, 90, 300, 22, fontSection, ink, 0, func() string { return memoTitle(p.day, time.Now()) })
	p.toned(534, 90, 200, 22, fontCaption, co.DT_RIGHT, func() string { return p.saved }, func() int { return savedInk(p.saved) })
	p.line(249, 122, 504)
	p.note = p.notepad(258, 128, 486, 512, "")
	p.note.change = func() {
		if p.loading {
			return
		}
		p.dirty = true
		p.setSaved(memoSaving)
		p.fail(p.main.SetTimer(saveTimer, 1000))
	}
	p.switchDay(p.day)

	// Today's work: three cards cardGap apart.
	var items []domain.WorkItem
	var done int
	signal := false // a signal row is selected
	p.card(770, 76, 366, 300)
	p.title(790, 92, 200, "진행할 업무")
	p.dynamic(990, 92, 126, 22, fontCaption, muted, co.DT_RIGHT, func() string { return fmt.Sprintf("%d건", len(items)) })
	tasks := p.list(790, 122, 326, 196, []string{"시간", "업무"}, 72, 0)
	tasks.empty = "진행할 업무가 없습니다"
	tasks.columnTone = []int{muted}
	complete := p.button(790, 328, 72, "완료", false, func() {
		if i := tasks.selectedRow(); i >= 0 && i < len(items) {
			p.complete(items[i])
		}
	})
	snooze := p.ghost(870, 328, 104, "10분 미루기", func() {
		if i := tasks.selectedRow(); i >= 0 && i < len(items) {
			p.mutated(p.store.Snooze(items[i].ID, time.Now().Add(10*time.Minute)))
		}
	})
	p.right(func() {
		p.when(func() bool { return signal }, func() {
			p.button(1004, 328, 112, "시그널 무시", false, func() {
				if i := tasks.selectedRow(); i >= 0 && i < len(items) {
					p.dismiss(items[i])
				}
			})
		})
	})
	tasks.change = func() {
		i := tasks.selectedRow()
		if next := i >= 0 && i < len(items) && items[i].Kind == domain.KindSignal; next != signal {
			signal = next
			p.reshow()
		}
	}
	y := 76 + 300 + cardGap
	p.card(770, y, 366, 100)
	p.title(790, y+12, 300, "단발성 업무 빠른 추가")
	var title *control
	p.fill(func() { title = p.edit(790, y+46, 150, fieldH, "").cue("업무 제목") })
	var alarm *control
	p.right(func() {
		alarm = p.timeEdit(948, y+46, 92, "")
		add := p.button(1048, y+46, 68, "추가", false, func() {
			if p.addWork(title, nil, alarm, p.day.Format(time.DateOnly), "") {
				title.set("")
				alarm.set("")
			}
		})
		submitWith(add, title, alarm)
	})
	y += 100 + cardGap
	p.card(770, y, 366, 650-y)
	p.title(790, y+12, 200, "완료 기록")
	p.dynamic(990, y+12, 126, 22, fontCaption, muted, co.DT_RIGHT, func() string { return fmt.Sprintf("%d건", done) })
	timeline := p.list(790, y+40, 326, 650-y-54, []string{"완료", "업무"}, 72, 0)
	timeline.empty = "아직 완료한 업무가 없습니다"
	timeline.columnTone = []int{muted}
	p.refresh = func() {
		target := p.opened
		if i := tasks.selectedRow(); target == 0 && i >= 0 && i < len(items) {
			target = items[i].ID
		}
		all, err := p.store.Today(p.day)
		if err != nil {
			p.fault(step("오늘 업무를 불러오지 못했습니다.", err))
			return
		}
		items = nil
		var rows [][]string
		selection := 0
		for _, i := range all {
			if i.Completed || i.Status == domain.Skipped {
				continue
			}
			if i.ID == target {
				selection = len(items)
			}
			items = append(items, i)
			rows = append(rows, []string{workTime(i), i.Title})
		}
		tasks.rows(rows, selection)
		tasks.change()
		complete.EnableWindow(len(items) > 0)
		snooze.EnableWindow(len(items) > 0)
		history, err := p.store.History(p.day)
		if err != nil {
			p.fault(step("완료 기록을 불러오지 못했습니다.", err))
			return
		}
		rows = nil
		for _, j := range history {
			rows = append(rows, []string{j.At.Format("15:04"), j.Title})
		}
		done = len(rows)
		timeline.rows(rows, -1)
		// The draft pill and the signal action depend on state set elsewhere.
		p.reshow()
		p.main.InvalidateRect(nil, false)
	}
}
func workTime(i domain.WorkItem) string {
	if !i.SnoozedUntil.IsZero() {
		return "↻ " + i.SnoozedUntil.Format("15:04")
	}
	if !i.AcknowledgedAt.IsZero() {
		return "—"
	}
	return i.DueAt.Format("15:04")
}

// addWork adds one-off work from a form and reports whether it was added.
// date is nil on the quick add, which uses day. Shorthand such as 20261012
// or 930 is accepted and shown in its canonical form. An invalid field is
// outlined and focused; after a successful add the title has the focus for
// the next entry.
func (p *page) addWork(title, date, alarm *control, day, note string) bool {
	if date != nil {
		day = date.committed()
	}
	w, err := workInput(title.value(), day, alarm.committed(), time.Now())
	if err != nil {
		p.reject(err, map[string]*control{"title": title, "date": date, "time": alarm})
		return false
	}
	_, err = p.store.AddOneOff(w.title, note, w.received, w.due, w.notify)
	p.mutated(err)
	if err == nil {
		p.success(workAdded)
		title.SetFocus()
	}
	return err == nil
}

func oneOffStatus(i domain.WorkItem) string {
	switch {
	case i.Completed:
		return "완료"
	case i.Status == domain.Snoozed:
		return "미룸"
	}
	return "진행 중"
}

// oneOffs lists one-off work on the left and adds or acts on it on the right.
func (p *page) oneOffs() {
	p.cols = []span{{contentL, 640}, {656, contentR}}
	p.yb = 560
	p.heading(248, 22, 400, "단발성 업무")
	list := p.list(248, 76, 392, 574, []string{"기한", "알람", "상태", "제목"}, 92, 62, 62, 0)
	list.empty = "등록된 단발성 업무가 없습니다"

	p.card(656, 76, 480, 296)
	p.title(676, 92, 300, "새 업무 추가")
	p.label(676, 124, 72, "제목")
	title := p.edit(756, 124, 360, fieldH, "").cue("무엇을 해야 하나요?")
	p.label(676, 168, 72, "기한")
	date := p.dateEdit(756, 168, 130, time.Now().Format(time.DateOnly))
	var alarm *control
	p.left(func() {
		p.label(904, 168, 48, "알람")
		alarm = p.timeEdit(952, 168, 96, "")
	})
	p.label(676, 212, 72, "메모")
	note := p.edit(756, 212, 360, 90, "").cue(cueMemo)
	p.right(func() {
		add := p.button(1004, 318, 112, "업무 추가", true, func() {
			if p.addWork(title, date, alarm, "", note.text()) {
				title.set("")
				alarm.set("")
				note.set("")
			}
		})
		submitWith(add, title, date, alarm)
	})

	var items []domain.WorkItem
	sel := func() *domain.WorkItem {
		if i := list.selectedRow(); i >= 0 && i < len(items) {
			return &items[i]
		}
		return nil
	}
	p.card(656, 388, 480, 262)
	p.title(676, 404, 300, "선택한 업무")
	p.dynamic(676, 434, 440, 24, fontBodyBold, ink, 0, func() string {
		if i := sel(); i != nil {
			return i.Title
		}
		return ""
	})
	p.dynamic(676, 458, 440, 22, fontCaption, muted, 0, func() string {
		i := sel()
		if i == nil {
			return "목록에서 업무를 선택하면 내용이 여기에 표시됩니다."
		}
		alarm := "알람 없음"
		if t := workTime(*i); t != "—" {
			alarm = "알람 " + t
		}
		return "기한 " + i.DueAt.Format("2006-01-02") + "   ·   " + alarm + "   ·   " + oneOffStatus(*i)
	})
	detail := p.edit(676, 488, 440, 102, "", co.ES_READONLY) // its placeholder follows the selection
	var done, del *control
	p.right(func() {
		done = p.button(940, 602, 84, "완료", false, func() {
			if i := sel(); i != nil && !i.Completed {
				p.complete(*i)
			}
		})
		del = p.danger(1032, 602, 84, "삭제", func() {
			if i := sel(); i != nil {
				// The modal dialog pumps messages and can refresh the list.
				id := i.ID
				if p.confirm("선택한 업무를 삭제할까요?") {
					p.mutated(p.store.DeleteItem(id))
				}
			}
		})
	})
	list.change = func() {
		i := sel()
		done.EnableWindow(i != nil && !i.Completed)
		del.EnableWindow(i != nil)
		memo, placeholder := "", ""
		if i != nil {
			memo, placeholder = i.Note, cueNoMemo
		}
		detail.cue(placeholder)
		detail.set(memo)
		p.main.InvalidateRect(nil, false)
	}
	p.refresh = func() {
		all, err := p.store.OneOffs()
		if err != nil {
			p.fault(step("단발성 업무를 불러오지 못했습니다.", err))
			return
		}
		items = all
		var rows [][]string
		for _, i := range items {
			rows = append(rows, []string{i.DueAt.Format("01-02"), workTime(i), oneOffStatus(i), i.Title})
		}
		list.rows(rows, 0)
		list.change()
	}
}

// routines is a master-detail editor for recurring routines.
func (p *page) routines() {
	p.cols = []span{{contentL, 584}, {600, contentR}}
	p.yb = 360
	p.heading(248, 22, 240, "반복 루틴")
	// Created first, so Tab runs from the header action through the list
	// into the editor; a new routine starts in 이름.
	var fresh func()
	var name *control
	p.right(func() {
		p.button(476, 22, 108, "+ 새 루틴", false, func() { fresh(); name.SetFocus() })
	})
	list := p.list(248, 76, 336, 574, []string{"시간", "사용", "루틴"}, 64, 52, 0)
	list.empty = "등록된 루틴이 없습니다"
	var rules []domain.RoutineRule
	var rule domain.RoutineRule

	p.card(600, 76, 536, 574)
	p.dynamic(620, 92, 300, 22, fontCard, ink, 0, func() string {
		if rule.ID == 0 {
			return "새 루틴"
		}
		return "루틴 편집"
	})
	p.label(620, 128, 96, "이름")
	name = p.edit(724, 128, 392, fieldH, "").cue("예: 주간 보고서 제출")
	p.label(620, 174, 96, "반복")
	kind := p.combo(724, 174, 140, []string{"매일", "매주"}, 0)
	enabled := p.check(884, 177, 90, "사용", true)
	p.label(620, 218, 96, "요일")
	var days []*control
	for j, v := range []string{"월", "화", "수", "목", "금", "토", "일"} {
		days = append(days, p.check(724+j*54, 221, 50, v, false))
	}
	kind.change = func() {
		for _, d := range days {
			d.EnableWindow(kind.index() == 1)
		}
	}
	p.label(620, 262, 96, "알림 시간")
	at := p.timeEdit(724, 262, 96, "")
	var pre *control
	p.left(func() {
		p.label(860, 262, 84, "사전 알림")
		pre = p.edit(944, 262, 80, fieldH, "", co.ES_NUMBER).cue("0")
		send(pre.HWND, co.EM_SETLIMITTEXT, 4, 0)
		p.label(1032, 262, 40, "분 전")
	})
	p.label(620, 306, 96, "체크리스트")
	p.caption(620, 334, 96, 40, "한 줄에 하나씩")
	checklist := p.edit(724, 306, 392, 110, "")
	p.label(620, 428, 96, "링크/파일")
	path := p.edit(724, 428, 308, fieldH, "").cue("https:// 또는 파일 경로")
	p.right(func() {
		p.button(1040, 428, 76, "파일", false, func() {
			if v := p.pickFile("루틴에 연결할 파일 선택", path.value()); v != "" {
				path.set(v)
			}
		})
	})
	var del *control
	load := func(r domain.RoutineRule) {
		rule = r
		name.set(r.Name)
		enabled.setChecked(r.Enabled)
		kind.choose(0)
		if r.RecurrenceKind == "weekly" {
			kind.choose(1)
		}
		kind.change()
		for j, d := range days {
			d.setChecked(r.WeekdayMask&(1<<((j+1)%7)) != 0)
		}
		at.set(r.TimeHHMM)
		pre.set(strconv.Itoa(r.PreAlertMin))
		checklist.set(strings.Join(r.Checklist, "\n"))
		path.set(r.LinkOrPath)
		del.EnableWindow(r.ID != 0)
		p.main.InvalidateRect(nil, false)
	}
	fresh = func() { list.selectRow(-1); load(domain.RoutineRule{Enabled: true, TimeHHMM: "09:00"}) }
	list.change = func() {
		if i := list.selectedRow(); i >= 0 && i < len(rules) {
			load(rules[i])
		}
	}
	p.right(func() {
		p.button(800, 602, 110, "알람 테스트", false, func() {
			p.testTitle = name.value()
			if p.testTitle == "" {
				p.testTitle = "알람 테스트"
			}
			p.app.refresh()
		})
		del = p.danger(918, 602, 84, "삭제", func() {
			if rule.ID != 0 && p.confirm("이 루틴과 진행 중인 알림을 삭제할까요?") {
				if err := p.store.DeleteRoutineRule(rule.ID); err != nil {
					p.warn(step("루틴을 삭제하지 못했습니다.", err))
					return
				}
				p.reconcile()
				p.triggerSync()
				p.refresh()
				p.success(routineDeleted)
			}
		})
		save := p.button(1010, 602, 106, "저장", true, func() {
			weekly, mask := kind.index() == 1, 0
			for j, d := range days {
				if weekly && d.checked() {
					mask |= 1 << ((j + 1) % 7)
				}
			}
			in, err := routineInput(name.value(), at.committed(), pre.value(), weekly, mask)
			if err != nil {
				p.reject(err, map[string]*control{"name": name, "time": at, "pre": pre, "days": days[0]})
				return
			}
			r := rule
			r.Name = in.name
			r.Enabled = enabled.checked()
			r.TimeHHMM = in.at
			r.PreAlertMin = in.preAlert
			r.LinkOrPath = path.value()
			r.Checklist = nil
			if checklist.value() != "" {
				r.Checklist = strings.Split(checklist.value(), "\n")
			}
			r.RecurrenceKind, r.WeekdayMask = "daily", 0
			if weekly {
				r.RecurrenceKind, r.WeekdayMask = "weekly", mask
			}
			id, err := p.store.SaveRoutineRule(r)
			if err != nil {
				p.warn(step("루틴을 저장하지 못했습니다.", err))
				return
			}
			rule.ID = id
			p.reconcile()
			p.triggerSync()
			p.refresh()
			p.success(routineSaved)
		})
		submitWith(save, name, at, pre, path)
	})
	p.refresh = func() {
		all, err := p.store.RoutineRules()
		if err != nil {
			p.warn(step("루틴 목록을 불러오지 못했습니다.", err))
			return
		}
		rules = all
		var rows [][]string
		sel := 0
		for j, r := range rules {
			if r.ID == rule.ID {
				sel = j
			}
			on := "끔"
			if r.Enabled {
				on = "켬"
			}
			rows = append(rows, []string{r.TimeHHMM, on, r.Name})
		}
		list.rows(rows, sel)
		if len(rows) > 0 {
			list.change()
		} else {
			fresh()
		}
	}
}
func (a *app) folder(path string) {
	if strings.TrimSpace(path) == "" {
		a.warn(ko("폴더 경로를 먼저 선택해 주세요."))
		return
	}
	if !filepath.IsAbs(path) {
		a.warn(ko("폴더 경로가 올바르지 않습니다. 경로를 확인해 주세요."))
		return
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		a.warn(ko("폴더를 찾을 수 없습니다. 경로를 확인해 주세요."))
		return
	}
	cmd := exec.Command("explorer.exe", filepath.Clean(path))
	if err = cmd.Start(); err == nil {
		cmd.Process.Release()
	} else {
		a.warn(step("탐색기에서 폴더를 열지 못했습니다.", err))
	}
}

// historyCount is the muted report column of the dates list, e.g. 보고서 2.
func historyCount(n int) string {
	if n <= 0 {
		return ""
	}
	return fmt.Sprintf(historyReports, n)
}

// historyNotesText is the 메모 · 완료 view of a day: the scratchpad, then
// the work completed that day.
func historyNotesText(note string, entries []domain.JournalEntry) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(note))
	if len(entries) > 0 {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("완료한 업무")
	}
	for _, j := range entries {
		b.WriteString("\n" + j.At.Format("15:04") + "   " + j.Title)
		if j.Note != "" {
			b.WriteString("  ·  " + j.Note)
		}
	}
	return b.String()
}

// history lists recorded days on the left and previews the selected day.
func (p *page) history() {
	p.cols = []span{{contentL, 520}, {536, contentR}}
	p.yb = 450
	p.heading(248, 22, 400, "이력")
	// Stored export paths follow the portable folder when it is moved.
	paths := domain.PathsFor(p.DataDir)
	dates := p.list(248, 76, 272, 574, []string{"기록 날짜", "보고서"}, 176, 0)
	dates.empty = "아직 기록이 없습니다"
	dates.columnTone = []int{0, muted}
	var days []string
	var exports []domain.ReportExportRecord
	var notes string
	current := ""
	saved := false // the preview shows the saved journal instead of the notes

	p.card(536, 76, 600, 574)
	p.dynamic(556, 92, 400, 22, fontSection, ink, 0, func() string {
		if current == "" {
			return "기록 미리보기"
		}
		day, err := time.ParseInLocation(time.DateOnly, current, time.Local)
		if err != nil {
			return current
		}
		return dayLabel(day) + " 기록"
	})
	p.text(556, 124, 300, 20, "저장한 보고서", fontCaption, muted)
	reports := p.list(556, 148, 560, 120, []string{"저장 시각", "회사 보고서 파일"}, 92, 0)
	reports.empty = "이 날짜에 저장한 보고서가 없습니다"
	reports.columnTone = []int{muted}
	preview := p.edit(556, 330, 560, 256, "", co.ES_READONLY)
	var segments []*control
	show := func() {
		for i, s := range segments {
			s.selected = (i == 1) == saved
			s.InvalidateRect(nil, false)
		}
		if !saved {
			preview.set(notes)
			return
		}
		i := reports.selectedRow()
		if i < 0 || i >= len(exports) {
			preview.set(historyNoReport)
			return
		}
		b, err := os.ReadFile(paths.ResolveLocal(exports[i].PersonalPath))
		if err != nil {
			preview.set(friendlyErrorKO("저장한 개인 일지를 열 수 없습니다.", err))
			return
		}
		preview.set(string(b))
	}
	// A two-segment toggle between the day's notes and the saved journal.
	segments = p.tabBar(556, 282, 560, []string{historyNotes, historySaved}, []int{110, 110}, func(i int) {
		saved = i == 1
		show()
	})
	segments[0].selected = true
	view := p.button(556, 602, 150, historyOpenDay, false, func() {
		if i := dates.selectedRow(); i >= 0 && i < len(days) {
			day, _ := time.ParseInLocation(time.DateOnly, days[i], time.Local)
			p.switchDay(day)
			p.navigate(0)
		}
	})
	var open *control
	p.right(func() {
		open = p.button(1006, 602, 110, "폴더 열기", false, func() {
			if i := reports.selectedRow(); i >= 0 && i < len(exports) {
				p.folder(paths.ResolveLocal(exports[i].OutputDir))
			}
		})
	})
	reports.change = func() {
		open.EnableWindow(reports.selectedRow() >= 0)
		if saved {
			show()
		}
	}
	dates.change = func() {
		i := dates.selectedRow()
		if i < 0 || i >= len(days) {
			current, notes, exports = "", "", nil
			reports.rows(nil, -1)
			open.EnableWindow(false)
			view.EnableWindow(false)
			show()
			p.main.InvalidateRect(nil, false)
			return
		}
		view.EnableWindow(true)
		current = days[i]
		day, _ := time.ParseInLocation(time.DateOnly, days[i], time.Local)
		n, err := p.store.DailyNote(days[i])
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			p.fault(step("메모를 불러오지 못했습니다.", err))
			return
		}
		entries, err := p.store.History(day)
		if err != nil {
			p.fault(step("완료 기록을 불러오지 못했습니다.", err))
			return
		}
		notes = historyNotesText(n.RawText, entries)
		exports, err = p.store.ReportExports(days[i])
		if err != nil {
			p.fault(step("저장한 보고서 목록을 불러오지 못했습니다.", err))
			return
		}
		var rows [][]string
		for _, r := range exports {
			rows = append(rows, []string{r.CreatedAt.Format("15:04:05"), filepath.Base(r.CompanyPath)})
		}
		reports.rows(rows, len(rows)-1)
		reports.change()
		show()
		p.main.InvalidateRect(nil, false)
	}
	p.refresh = func() {
		var err error
		days, err = p.store.HistoryDates()
		if err != nil {
			p.fault(step("이력을 불러오지 못했습니다.", err))
			return
		}
		selection := 0
		var rows [][]string
		for i, day := range days {
			if day == current {
				selection = i
			}
			label := day
			if t, err := time.ParseInLocation(time.DateOnly, day, time.Local); err == nil {
				label = dayLabel(t)
			}
			count := 0
			if list, err := p.store.ReportExports(day); err == nil {
				count = len(list)
			}
			rows = append(rows, []string{label, historyCount(count)})
		}
		dates.rows(rows, selection)
		open.EnableWindow(false)
		view.EnableWindow(len(days) > 0)
		dates.change()
	}
}
