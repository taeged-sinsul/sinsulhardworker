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
		a.setSaved("저장 실패")
		a.fault(step("메모를 저장하지 못했습니다.", err))
		return false
	}
	a.dirty = false
	a.triggerSync()
	a.setSaved("저장됨")
	return true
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
	a.setSaved("저장됨")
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
	p.dynamic(290, 22, 178, 34, fontPage, ink, co.DT_CENTER, func() string { return dayLabel(p.day) })
	p.iconButton(476, 22, 34, "\ue76c", func() { p.switchDay(p.day.AddDate(0, 0, 1)) })
	p.button(518, 22, 60, "오늘", false, func() { p.switchDay(time.Now()) })
	var resume *control
	p.with(anchorRight, span{contentL, contentR}, func() {
		resume = p.button(856, 22, 132, "초안 계속 편집", false, func() { p.navigate(reviewTab) })
		p.button(1000, 22, 136, "일지 작성", true, p.generate)
	})

	// Scratchpad.
	p.card(248, 76, 506, 574)
	p.title(268, 90, 300, "오늘의 메모")
	p.dynamic(534, 90, 200, 22, fontCaption, muted, co.DT_RIGHT, func() string { return p.saved })
	p.line(249, 122, 504)
	p.note = p.notepad(258, 128, 486, 512, "")
	p.note.change = func() {
		if p.loading {
			return
		}
		p.dirty = true
		p.setSaved("저장 중…")
		p.fail(p.main.SetTimer(saveTimer, 1000))
	}
	p.switchDay(p.day)

	// Today's work.
	var items []domain.WorkItem
	var done int
	p.card(770, 76, 366, 574)
	p.title(790, 92, 200, "진행할 업무")
	p.dynamic(990, 92, 126, 22, fontCaption, muted, co.DT_RIGHT, func() string { return fmt.Sprintf("%d건", len(items)) })
	tasks := p.list(790, 122, 326, 206, []string{"시간", "업무"}, 72, 0)
	tasks.empty = "진행할 업무가 없습니다"
	complete := p.button(790, 338, 80, "완료", false, func() {
		if i := tasks.selectedRow(); i >= 0 && i < len(items) {
			p.complete(items[i])
		}
	})
	snooze := p.button(878, 338, 110, "10분 미루기", false, func() {
		if i := tasks.selectedRow(); i >= 0 && i < len(items) {
			p.mutated(p.store.Snooze(items[i].ID, time.Now().Add(10*time.Minute)))
		}
	})
	dismiss := p.button(996, 338, 120, "시그널 무시", false, func() {
		if i := tasks.selectedRow(); i >= 0 && i < len(items) {
			p.dismiss(items[i])
		}
	})
	tasks.change = func() {
		i := tasks.selectedRow()
		dismiss.EnableWindow(i >= 0 && i < len(items) && items[i].Kind == domain.KindSignal)
	}
	p.line(771, 390, 364)
	p.title(790, 404, 300, "단발성 업무 빠른 추가")
	var title *control
	p.fill(func() { title = p.edit(790, 434, 170, fieldH, "").cue("업무 제목") })
	var alarm *control
	p.right(func() {
		alarm = p.edit(968, 434, 72, fieldH, "").cue("HH:MM")
		p.button(1048, 434, 68, "추가", true, func() {
			if p.addWork(title.value(), p.day.Format(time.DateOnly), alarm.value(), "") {
				title.set("")
				alarm.set("")
			}
		})
	})
	p.title(790, 488, 200, "완료 기록")
	p.dynamic(990, 488, 126, 22, fontCaption, muted, co.DT_RIGHT, func() string { return fmt.Sprintf("%d건", done) })
	timeline := p.list(790, 516, 326, 114, []string{"완료", "업무"}, 72, 0)
	timeline.empty = "아직 완료한 업무가 없습니다"
	p.refresh = func() {
		resume.EnableWindow(p.draft != nil)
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
func (a *app) addWork(title, date, hhmm, note string) bool {
	if title == "" {
		a.warn(ko("업무 제목을 입력해 주세요."))
		return false
	}
	notify := hhmm != ""
	if !notify {
		hhmm = "23:59"
	}
	due, err := time.ParseInLocation("2006-01-02 15:04", date+" "+hhmm, time.Local)
	if err != nil || len(hhmm) != 5 {
		a.warn(ko("날짜는 YYYY-MM-DD, 시간은 HH:MM 형식으로 입력해 주세요."))
		return false
	}
	now := time.Now()
	if due.Before(now) {
		now = due
	}
	_, err = a.store.AddOneOff(title, note, now, due, notify)
	a.mutated(err)
	if err == nil {
		a.message("단발성 업무를 추가했습니다.")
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
	date := p.edit(756, 168, 130, fieldH, time.Now().Format(time.DateOnly)).cue("YYYY-MM-DD")
	var alarm *control
	p.left(func() {
		p.label(904, 168, 48, "알람")
		alarm = p.edit(952, 168, 104, fieldH, "").cue("HH:MM")
	})
	p.label(676, 212, 72, "메모")
	note := p.edit(756, 212, 360, 90, "")
	p.right(func() {
		p.button(1004, 318, 112, "업무 추가", true, func() {
			if p.addWork(title.value(), date.value(), alarm.value(), note.text()) {
				title.set("")
				alarm.set("")
				note.set("")
			}
		})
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
	detail := p.edit(676, 488, 440, 102, "", co.ES_READONLY)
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
		memo := ""
		if i != nil {
			memo = i.Note
		}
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
	name := p.edit(724, 128, 392, fieldH, "").cue("예: 주간 보고서 제출")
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
	at := p.edit(724, 262, 110, fieldH, "").cue("HH:MM")
	var pre *control
	p.left(func() {
		p.label(860, 262, 84, "사전 알림")
		pre = p.edit(944, 262, 80, fieldH, "").cue("0")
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
	fresh := func() { list.selectRow(-1); load(domain.RoutineRule{Enabled: true, TimeHHMM: "09:00"}) }
	list.change = func() {
		if i := list.selectedRow(); i >= 0 && i < len(rules) {
			load(rules[i])
		}
	}
	p.right(func() {
		p.button(476, 22, 108, "+ 새 루틴", false, fresh)
	})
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
				p.message("루틴을 삭제했습니다.")
			}
		})
		p.button(1010, 602, 106, "저장", true, func() {
			n, err := strconv.Atoi(pre.value())
			if err != nil || n < 0 || n > 1439 || name.value() == "" {
				p.warn(ko("이름과 사전 알림(0~1439분)을 확인해 주세요."))
				return
			}
			r := rule
			r.Name = name.value()
			r.Enabled = enabled.checked()
			r.TimeHHMM = at.value()
			r.PreAlertMin = n
			r.LinkOrPath = path.value()
			r.Checklist = nil
			if checklist.value() != "" {
				r.Checklist = strings.Split(checklist.value(), "\n")
			}
			r.RecurrenceKind = "daily"
			r.WeekdayMask = 0
			if kind.index() == 1 {
				r.RecurrenceKind = "weekly"
				for j, d := range days {
					if d.checked() {
						r.WeekdayMask |= 1 << ((j + 1) % 7)
					}
				}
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
			p.message("루틴을 저장했습니다.")
		})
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
		a.warn(ko("폴더의 전체 경로를 입력해 주세요. 예: C:\\업무일지"))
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

// history lists recorded days on the left and previews the selected day.
func (p *page) history() {
	p.cols = []span{{contentL, 520}, {536, contentR}}
	p.yb = 450
	p.heading(248, 22, 400, "이력")
	dates := p.list(248, 76, 272, 574, []string{"기록 날짜"}, 0)
	dates.empty = "아직 기록이 없습니다"
	var days []string
	var exports []domain.ReportExportRecord
	var journal string
	current := ""

	p.card(536, 76, 600, 574)
	p.dynamic(556, 92, 400, 22, fontCard, ink, 0, func() string {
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
	p.text(556, 282, 300, 20, "미리보기", fontCaption, muted)
	preview := p.edit(556, 306, 560, 280, "", co.ES_READONLY)
	view := p.button(556, 602, 110, "일지 보기", false, func() {
		if i := dates.selectedRow(); i >= 0 && i < len(days) {
			day, _ := time.ParseInLocation(time.DateOnly, days[i], time.Local)
			p.switchDay(day)
			p.navigate(0)
		}
	})
	var open *control
	p.right(func() {
		open = p.button(1006, 602, 110, "폴더 열기", true, func() {
			if i := reports.selectedRow(); i >= 0 && i < len(exports) {
				p.folder(exports[i].OutputDir)
			}
		})
	})
	reports.change = func() {
		i := reports.selectedRow()
		open.EnableWindow(i >= 0)
		text := journal
		if i >= 0 && i < len(exports) {
			if b, err := os.ReadFile(exports[i].PersonalPath); err == nil {
				text += "\n\n──────────  저장한 개인 일지  ──────────\n\n" + string(b)
			} else {
				text += "\n\n(" + friendlyErrorKO("저장한 개인 일지를 열 수 없습니다.", err) + ")"
			}
		}
		preview.set(text)
	}
	dates.change = func() {
		i := dates.selectedRow()
		if i < 0 || i >= len(days) {
			return
		}
		current = days[i]
		day, _ := time.ParseInLocation(time.DateOnly, days[i], time.Local)
		n, err := p.store.DailyNote(days[i])
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			p.fault(step("메모를 불러오지 못했습니다.", err))
			return
		}
		journal = "[메모]\n" + n.RawText + "\n"
		entries, err := p.store.History(day)
		if err != nil {
			p.fault(step("완료 기록을 불러오지 못했습니다.", err))
			return
		}
		if len(entries) > 0 {
			journal += "\n[완료한 업무]"
		}
		for _, j := range entries {
			journal += "\n" + j.At.Format("15:04") + "   " + j.Title
			if j.Note != "" {
				journal += "  ·  " + j.Note
			}
		}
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
		p.main.InvalidateRect(nil, false)
	}
	p.refresh = func() {
		var err error
		days, err = p.store.HistoryDates()
		if err != nil {
			p.fault(step("이력을 불러오지 못했습니다.", err))
			return
		}
		var rows [][]string
		for _, day := range days {
			label := day
			if t, err := time.ParseInLocation(time.DateOnly, day, time.Local); err == nil {
				label = dayLabel(t)
			}
			rows = append(rows, []string{label})
		}
		dates.rows(rows, 0)
		open.EnableWindow(false)
		view.EnableWindow(len(days) > 0)
		dates.change()
	}
}
