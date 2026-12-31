package ui

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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

// The raw memo auto-saves separately from the explicit two-file export.
func (p *page) journal() {
	p.cols = []span{{contentL, 774}, {790, contentR}}
	p.yb = 288
	var date, saved, toggle *control
	journal, shownDay, viewing := "", "", false
	var editable domain.ReportExportRecord // the day's latest report with both files here
	view := func(on bool) {
		viewing = on
		toggle.set(map[bool]string{false: journalView, true: journalMemo}[on])
		p.reshow()
	}
	p.left(func() {
		p.dynamic(248, 21, 222, 36, fontPage, ink, 0, func() string { return dayLabel(p.day) })
		p.iconButton(473, 22, 34, "\ue76b", func() { p.switchDay(p.day.AddDate(0, 0, -1)) })
		p.iconButton(513, 22, 34, "\ue76c", func() { p.switchDay(p.day.AddDate(0, 0, 1)) })
		p.button(555, 22, 62, "오늘", false, func() { p.switchDay(time.Now()) })
		// Enter opens the typed day, for writing an earlier journal.
		date = p.dateEdit(625, 22, 112, "")
		date.submit = func() {
			day, err := time.ParseInLocation(time.DateOnly, date.committed(), time.Local)
			if err != nil {
				p.caution(ko(journalDateBad))
				return
			}
			p.switchDay(day)
		}
	})
	p.with(anchorRight, span{contentL, contentR}, func() {
		p.when(func() bool { return editable.UID != "" }, func() {
			p.button(904, 22, 104, journalEdit, false, func() { p.reopen(editable) })
		})
		// A saved draft of the shown day is reached through its files instead.
		p.when(func() bool {
			return p.draft != nil && (editable.UID == "" || p.review == nil || p.review.reviewStep() != 3 || p.draft.Date.Format(time.DateOnly) != editable.WorkDate)
		}, func() {
			p.infoButton(800, 22, 96, "최근 일지", func() { p.navigate(reviewTab) })
		})
		p.button(1018, 22, 118, "양식 설정", false, func() { p.openSettings(groupTemplate) })
	})
	p.card(248, 76, 526, 574)
	p.dynamic(268, 93, 190, 24, fontSection, ink, 0, func() string {
		if viewing {
			return p.day.Format("1월 2일") + " 작성된 일지"
		}
		return memoTitle(p.day, time.Now())
	})
	p.right(func() {
		p.when(func() bool { return journal == "" }, func() {
			p.toned(534, 93, 220, 24, fontCaption, co.DT_RIGHT, func() string { return p.saved }, func() int { return savedInk(p.saved) })
		})
		p.when(func() bool { return journal != "" && !viewing }, func() {
			p.toned(502, 93, 110, 24, fontCaption, co.DT_RIGHT, func() string { return p.saved }, func() int { return savedInk(p.saved) })
		})
		p.when(func() bool { return journal != "" }, func() {
			toggle = p.button(622, 88, 132, journalView, false, func() { view(!viewing) })
		})
	})
	p.line(249, 130, 524)
	p.when(func() bool { return viewing }, func() {
		saved = p.edit(258, 140, 506, 426, "", co.ES_READONLY)
		saved.bare = true
	})
	p.when(func() bool { return !viewing }, func() { p.note = p.notepad(258, 140, 506, 426, "") })
	p.note.cue("편하게 적어 두세요.\r\n\r\n예) 오전 회의, 자료 검토\r\n     오후 테스트 완료\r\n     내일 수정본 전달")
	p.note.change = func() {
		if p.loading {
			return
		}
		p.dirty = true
		p.setSaved(memoSaving)
		p.fail(p.main.SetTimer(saveTimer, 1000))
	}
	p.switchDay(p.day)

	p.line(249, 576, 524)
	p.left(func() { p.text(268, 596, 145, 34, "개인용 · 제출용", fontBodyBold, labelInk) })
	p.right(func() {
		p.button(416, 596, 104, "미리보기", false, p.generate)
		compose := p.button(530, 596, 224, "일지 저장    Ctrl + Enter", true, p.generateAndSave)
		compose.busyFn = func() bool { return p.busy }
		submitWith(compose, p.note)
	})

	p.card(790, 76, 346, 305)
	p.dynamic(808, 92, 190, 24, fontSection, ink, 0, func() string {
		if p.day.Format(time.DateOnly) == time.Now().Format(time.DateOnly) {
			return "오늘의 알림"
		}
		return p.day.Format("1월 2일") + " 알림"
	})
	p.right(func() { p.ghost(1014, 88, 104, "반복 설정  ›", func() { p.navigate(1) }) })
	tasks := p.list(808, 132, 310, 231, []string{"시간", "상태", "내용"}, 60, 68, 0)
	tasks.empty = "등록된 알림 없음"
	tasks.columnTone = []int{blue, muted, body}
	tasks.cellInk = func(row, col int) (int, bool) {
		if col == 0 {
			return blue, true
		}
		return 0, false
	}

	p.card(790, 397, 346, 121)
	p.title(808, 412, 240, "한 번만 알림")
	var title, alarm *control
	p.fill(func() { title = p.edit(808, 451, 146, fieldH, "").cue("알림 내용") })
	p.right(func() {
		alarm = p.timeEdit(962, 451, 82, "")
		add := p.button(1052, 451, 66, "추가", false, func() {
			if p.addWork(title, nil, alarm, p.day.Format(time.DateOnly), "") {
				title.set("")
				alarm.set("")
			}
		})
		submitWith(add, title, alarm)
	})

	p.card(790, 534, 346, 116)
	p.title(808, 549, 210, "Flow 회의록 알림")
	p.right(func() {
		p.ghost(1036, 543, 82, "설정  ›", func() {
			p.navigate(flowTab)
			if v := p.pages[flowTab]; p.tab == flowTab && v != nil && v.selectGroup != nil {
				v.selectGroup(3)
			}
		})
	})
	p.dynamic(808, 582, 306, 21, fontBodyBold, teal, 0, func() string {
		m := &p.meetingWatch
		if !m.rule.Enabled {
			return "일정 제목으로 회의 찾기"
		}
		if !p.Isolated && !flowGateFor(p.settings, p.Isolated, p.Engine != nil, p.syncStatus.LoggedIn).online {
			return "Flow 연결 필요"
		}
		if m.next.ID != "" {
			return m.next.DueAt.In(flowZone).Format("1/2 15:04") + "   " + m.next.Title
		}
		return m.rule.Keyword
	})
	p.dynamic(808, 608, 306, 22, fontCaption, muted, 0, func() string {
		m := &p.meetingWatch
		if !m.rule.Enabled {
			return "회의가 끝나면 메일 보낼 시간을 알려 드립니다."
		}
		if !p.Isolated && !flowGateFor(p.settings, p.Isolated, p.Engine != nil, p.syncStatus.LoggedIn).online {
			return "설정에서 Flow 연동을 확인해 주세요."
		}
		if m.failure != "" {
			return m.failure
		}
		if m.last.IsZero() {
			return "Flow 일정 확인 대기 중"
		}
		if m.rule.DelayMinutes == 0 {
			return "종료 직후  ·  " + m.rule.Message
		}
		return fmt.Sprintf("종료 %d분 후  ·  %s", m.rule.DelayMinutes, m.rule.Message)
	})

	p.refresh = func() {
		entries, err := p.store.DayReminders(p.day)
		if err != nil {
			p.fault(step("알림 목록을 불러오지 못했습니다.", err))
			return
		}
		var rows [][]string
		for _, i := range entries {
			rows = append(rows, []string{workTime(i), oneOffStatus(i), i.Title})
		}
		tasks.rows(rows, -1)
		day := p.day.Format(time.DateOnly)
		text := p.savedJournal(day)
		editable = p.editableExport(day)
		if day != shownDay || text != journal {
			// Open the finished journal only when there is no memo to work on.
			changed := day != shownDay
			if changed {
				date.set(day)
			}
			appeared := journal == "" && text != ""
			journal, shownDay = text, day
			saved.set(text)
			if changed || appeared || text == "" {
				view(text != "" && strings.TrimSpace(p.note.text()) == "")
			}
		}
		p.reshow()
		p.main.InvalidateRect(nil, false)
	}
}

// savedJournal is the latest readable journal saved for a day, or "".
func (p *page) savedJournal(day string) string {
	exports, err := p.store.ReportExports(day)
	if err != nil {
		p.fault(step("저장한 보고서 목록을 불러오지 못했습니다.", err))
		return ""
	}
	for i := len(exports) - 1; i >= 0; i-- {
		if exports[i].PersonalPath == "" {
			continue
		}
		if b, err := os.ReadFile(exports[i].PersonalPath); err == nil {
			return string(b)
		}
	}
	return ""
}

// editableExport is the latest export of a day whose files are on this PC,
// or a zero record.
func (p *page) editableExport(day string) domain.ReportExportRecord {
	exports, _ := p.store.ReportExports(day) // savedJournal reported a failure
	for _, r := range slices.Backward(exports) {
		if isFile(r.PersonalPath) && isFile(r.CompanyPath) {
			return r
		}
	}
	return domain.ReportExportRecord{}
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return path != "" && err == nil && info.Mode().IsRegular()
}

func workTime(i domain.WorkItem) string {
	if !i.SnoozedUntil.IsZero() {
		return i.SnoozedUntil.Format("15:04")
	}
	if !i.AcknowledgedAt.IsZero() && i.AcknowledgedAt.Before(i.DueAt) {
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
	if err == nil && !w.notify {
		err = invalidField("time", "알림 시간을 입력해 주세요.")
	}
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
	case i.Status == domain.Skipped:
		return "제외"
	case !i.AcknowledgedAt.IsZero():
		if i.AcknowledgedAt.Before(i.DueAt) {
			return "없음"
		}
		return "표시됨"
	}
	return "예정"
}

// oneOffs lists one-off work on the left and adds or acts on it on the right.
func (p *page) oneOffs() {
	p.cols = []span{{contentL, 640}, {656, contentR}}
	p.yb = 560
	p.heading(248, 22, 400, "일회성 알림")
	list := p.list(248, 76, 392, 574, []string{"날짜", "시간", "상태", "제목"}, 65, 56, 72, 0)
	list.empty = "등록된 일회성 알림이 없습니다"

	p.card(656, 76, 480, 296)
	p.title(676, 92, 300, "새 알림")
	p.label(676, 124, 72, "제목")
	title := p.edit(756, 124, 360, fieldH, "").cue("무엇을 해야 하나요?")
	p.label(676, 168, 72, "날짜")
	date := p.dateEdit(756, 168, 130, time.Now().Format(time.DateOnly))
	var alarm *control
	p.left(func() {
		p.label(904, 168, 48, "시간")
		alarm = p.timeEdit(952, 168, 96, "")
	})
	p.label(676, 212, 72, "메모")
	note := p.edit(756, 212, 360, 90, "").cue(cueMemo)
	p.right(func() {
		add := p.button(1004, 318, 112, "알림 추가", true, func() {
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
	p.title(676, 404, 300, "선택한 알림")
	p.dynamic(676, 434, 440, 24, fontBodyBold, ink, 0, func() string {
		if i := sel(); i != nil {
			return i.Title
		}
		return ""
	})
	p.dynamic(676, 458, 440, 22, fontCaption, muted, 0, func() string {
		i := sel()
		if i == nil {
			return "목록에서 알림을 선택하면 내용이 여기에 표시됩니다."
		}
		alarm := "알림 없음"
		if t := workTime(*i); t != "—" {
			alarm = "알림 " + t
		}
		return "날짜 " + i.DueAt.Format("2006-01-02") + "   ·   " + alarm + "   ·   " + oneOffStatus(*i)
	})
	detail := p.edit(676, 488, 440, 102, "", co.ES_READONLY) // its placeholder follows the selection
	var del *control
	p.right(func() {
		del = p.danger(1032, 602, 84, "삭제", func() {
			if i := sel(); i != nil {
				// The modal dialog pumps messages and can refresh the list.
				id := i.ID
				if p.confirm("선택한 알림을 삭제할까요?") {
					p.mutated(p.store.DeleteItem(id))
				}
			}
		})
	})
	list.change = func() {
		i := sel()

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
	p.heading(248, 22, 220, "반복 알림")
	// Created first, so Tab runs from the header action through the list
	// into the editor; a new routine starts in 이름.
	var fresh func()
	var name *control
	p.right(func() {
		p.button(476, 22, 108, "+ 새 알림", false, func() { fresh(); name.SetFocus() })
	})
	list := p.list(248, 76, 336, 574, []string{"시간", "반복", "내용"}, 64, 83, 0)
	list.empty = "등록된 반복 알림이 없습니다"
	var rules []domain.RoutineRule
	var rule domain.RoutineRule

	p.card(600, 76, 536, 574)
	p.dynamic(620, 92, 300, 22, fontCard, ink, 0, func() string {
		if rule.ID == 0 {
			return "새 알림"
		}
		return "알림 편집"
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
	p.label(620, 306, 96, "참고 메모")
	p.caption(620, 334, 96, 40, "선택 사항")
	checklist := p.edit(724, 306, 392, 110, "")
	p.label(620, 428, 96, "링크/파일")
	path := p.edit(724, 428, 308, fieldH, "").cue("https:// 또는 파일 경로")
	p.right(func() {
		p.button(1040, 428, 76, "파일", false, func() {
			if v := p.pickFile("반복 알림에 연결할 파일 선택", path.value()); v != "" {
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
		p.button(800, 602, 110, "알림 테스트", false, func() {
			p.testTitle = name.value()
			if p.testTitle == "" {
				p.testTitle = "알림 테스트"
			}
			p.app.refresh()
		})
		del = p.danger(918, 602, 84, "삭제", func() {
			if rule.ID != 0 && p.confirm("이 반복 알림을 삭제할까요?") {
				if err := p.store.DeleteRoutineRule(rule.ID); err != nil {
					p.warn(step("반복 알림을 삭제하지 못했습니다.", err))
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
				p.warn(step("반복 알림을 저장하지 못했습니다.", err))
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
			p.warn(step("반복 알림 목록을 불러오지 못했습니다.", err))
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
				on = "매일"
				if r.RecurrenceKind == "weekly" {
					on = ""
					for j, n := range []string{"월", "화", "수", "목", "금", "토", "일"} {
						if r.WeekdayMask&(1<<((j+1)%7)) != 0 {
							on += n
						}
					}
				}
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

// exportTime tells when a report was saved, which can be days after its work
// date. Imported journals carry a fixed placeholder instead of a real time.
func exportTime(r domain.ReportExportRecord) string {
	if r.CompanySHA256 == "" && r.CreatedAt.UTC().Format(time.DateTime) == r.WorkDate+" 09:00:00" {
		return historyImportedAt
	}
	at := r.CreatedAt.Local()
	return dayLabel(at) + " " + at.Format("15:04")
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
	p.heading(248, 22, 140, "일지 보관함")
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
	reports := p.list(556, 148, 560, 120, []string{"저장 일시", "회사 보고서 파일"}, 168, 0)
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
		if exports[i].PersonalPath == "" || errors.Is(err, os.ErrNotExist) {
			preview.set(historyMissing)
			return
		}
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
	edit := p.button(716, 602, 120, historyEdit, false, func() {
		if i := reports.selectedRow(); i >= 0 && i < len(exports) {
			p.reopen(exports[i])
		}
	})
	var journals, books *control
	p.right(func() {
		show := func(path func(domain.ReportExportRecord) string) func() {
			return func() {
				if i := reports.selectedRow(); i >= 0 && i < len(exports) {
					p.folder(filepath.Dir(path(exports[i])))
				}
			}
		}
		journals = p.button(892, 602, 108, historyJournals, false, show(func(r domain.ReportExportRecord) string { return r.PersonalPath }))
		books = p.button(1008, 602, 108, historyBooks, false, show(func(r domain.ReportExportRecord) string { return r.CompanyPath }))
	})
	p.button(396, 18, 124, historyImport, false, p.importJournals)
	reports.change = func() {
		i := reports.selectedRow()
		journals.EnableWindow(i >= 0 && i < len(exports) && exports[i].PersonalPath != "")
		books.EnableWindow(i >= 0 && i < len(exports) && exports[i].CompanyPath != "")
		edit.EnableWindow(i >= 0 && i < len(exports) && (exports[i].CompanyPath != "" || exports[i].CompanySHA256 != ""))
		if saved {
			show()
		}
	}
	dates.change = func() {
		i := dates.selectedRow()
		if i < 0 || i >= len(days) {
			current, notes, exports = "", "", nil
			reports.rows(nil, -1)
			journals.EnableWindow(false)
			books.EnableWindow(false)
			edit.EnableWindow(false)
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
			name := historyPersonal
			if r.CompanyPath != "" {
				name = filepath.Base(r.CompanyPath)
			} else if r.CompanySHA256 != "" {
				name = historyNoCompany
			}
			rows = append(rows, []string{exportTime(r), name})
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
		journals.EnableWindow(false)
		books.EnableWindow(false)
		view.EnableWindow(len(days) > 0)
		dates.change()
	}
}
