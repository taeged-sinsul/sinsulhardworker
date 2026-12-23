package ui

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rodrigocfd/windigo/co"
	"golang.org/x/sys/windows"
	"sinsulhardworker/internal/connector/flow"
	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/inputfmt"
	"sinsulhardworker/internal/report/markdown"
)

// Select the transport on the UI thread. Workers never inspect live settings.
type flowAPI struct {
	syncNow     func(context.Context) error
	projects    func(context.Context) ([]flow.Project, error)
	calendars   func(context.Context) ([]flow.CalendarMeta, error)
	events      func(context.Context, time.Time, time.Time) ([]flow.CalendarEvent, error)
	detail      func(context.Context, string, string, string) (flow.CalendarEvent, error)
	create      func(context.Context, flow.CreateEventRequest) (flow.CreateEventResult, error)
	rooms       func(context.Context) ([]flow.ChatRoom, error)
	messages    func(context.Context, string, int) ([]flow.ChatMessage, error)
	sendMessage func(context.Context, string, string) (flow.SendMessageResult, error)
	publish     func(context.Context, flow.PublishRequest) (flow.PublishReceipt, error)
}

type flowView struct {
	*page
	flowAPI
	online  bool
	pending bool
	actions []flowAction
	load    func(loud bool) // reloads the active sub-tab
}

// flowAction is a network action, enabled while Flow is idle and ok holds.
type flowAction struct {
	*control
	ok func() bool
}

// flowGate describes the Flow connection: whether it is usable, the header
// pill, the reason shown while it is not and the settings sub-tab that fixes it.
type flowGate struct {
	online bool
	pill   string
	reason string
	group  int
}

func flowGateFor(s domain.AppSettings, isolated, engine, loggedIn bool) flowGate {
	switch {
	case isolated:
		return flowGate{pill: flowOfflinePill, reason: flowGateIsolated, group: groupLinks}
	case s.FlowMode == domain.FlowDirect:
		return flowGate{online: true, pill: flowDirectPill}
	case s.FlowMode == domain.FlowPocketBase && engine && loggedIn:
		return flowGate{online: true, pill: flowServerPill}
	case s.FlowMode == domain.FlowPocketBase:
		return flowGate{pill: flowOfflinePill, reason: flowGateLogin, group: groupSync}
	}
	return flowGate{pill: flowOfflinePill, reason: flowGateDisabled, group: groupLinks}
}

func (p *page) flowPage() {
	v := &flowView{page: p}
	gate := flowGateFor(p.settings, p.Isolated, p.Engine != nil, p.syncStatus.LoggedIn)
	switch {
	case gate.online && p.settings.FlowMode == domain.FlowDirect:
		c := p.directFlow(p.settings)
		c.PublishPath = "" // The dedicated page always uses Flow Open API v2.
		v.flowAPI = flowAPI{projects: c.FetchProjects, calendars: c.FetchCalendars, events: c.FetchCalendarEvents, detail: c.FetchCalendarEvent, create: c.CreateCalendarEvent,
			rooms: c.FetchChatRooms, messages: c.FetchChatMessages, sendMessage: c.SendChatMessage, publish: c.Publish}
	case gate.online:
		e := p.Engine
		v.flowAPI = flowAPI{syncNow: e.FlowSyncNow, projects: e.FlowProjects, calendars: e.FlowCalendars, events: e.FlowCalendarEvents, create: e.FlowCreateCalendarEvent,
			rooms: e.FlowChatRooms, messages: e.FlowChatMessages, sendMessage: e.FlowSendChatMessage, publish: e.FlowPublish}
	}
	v.online = gate.online
	online := func() bool { return v.online }
	p.pbLoggedIn = p.syncStatus.LoggedIn
	p.yb = 300
	// The header and the connection gate keep their place; the post editor
	// of 프로젝트 stretches below its title field.
	p.groupStretch = map[int]int{0: 640, 1: 516, 3: 420, 4: 540}

	// Header: title, connection pill and the one refresh action.
	p.heading(248, 22, 72, "Flow")
	p.pillArt(322, 27, 260, false, func() string { return gate.pill }, func() tone {
		if gate.online {
			return toneSuccess
		}
		return toneNone
	})
	p.when(func() bool { return v.online && p.active != 4 }, func() {
		p.right(func() {
			refresh := p.ghostIcon(1102, 22, 34, "\ue72c", func() {
				if v.online && !v.linkBusy {
					v.reload()
				}
			})
			v.actions = append(v.actions, flowAction{control: refresh})
		})
	})

	// The local reminder rule can be configured before connecting.
	p.when(func() bool { return !v.online && p.active != 4 }, func() {
		p.with(anchorFill, span{contentL, contentR}, func() {
			p.card(492, 150, 400, 258)
			p.text(492, 172, 400, 52, "\ue8bd", fontHero, faint).flags = co.DT_CENTER
			p.text(492, 230, 400, 26, flowGateTitle, fontSection, ink).flags = co.DT_CENTER
			p.text(512, 260, 360, 44, gate.reason, fontCaption, muted).flags = co.DT_CENTER | co.DT_WORDBREAK
		})
		p.with(anchorCenter, span{contentL, contentR}, func() {
			p.button(622, 320, 140, flowOpenSettings, true, func() { p.openSettings(gate.group) })
			p.ghost(622, 357, 140, "회의록 알림", func() { p.selectGroup(3) })
		})
	})

	p.when(func() bool { return !v.online && p.active == 4 }, func() {
		p.button(248, 64, 112, "연결 안내", false, func() { p.selectGroup(0) })
		p.title(378, 70, 200, "회의록 알림")
	})
	var bar []*control
	p.selectGroup = func(i int) {
		for j, b := range bar {
			b.selected = i == j
			b.InvalidateRect(nil, false)
		}
		p.show(i + 1)
		p.refresh()
	}
	p.when(online, func() {
		// Put the calendar and its alarm rule first. The existing chat and
		// project groups retain their IDs for programmatic navigation.
		order := []int{0, 3, 1, 2}
		buttons := p.tabBar(248, 64, 888, []string{"캘린더", "회의록 알림", "채팅", "프로젝트"}, []int{92, 116, 72, 100}, func(i int) { p.selectGroup(order[i]) })
		bar = make([]*control, len(buttons))
		for i, button := range buttons {
			bar[order[i]] = button
		}
	})
	bar[0].selected = true
	var loaders []func(bool)
	p.when(online, func() {
		p.group, p.active = 1, 1
		loaders = append(loaders, v.calendar())
		p.group = 2
		loaders = append(loaders, v.chats())
		p.group = 3
		loaders = append(loaders, v.projectsPage())
	})
	p.group = 4
	reminderRefresh := p.flowReminderForm()
	p.group = 0
	v.load = func(loud bool) {
		if p.active == 4 {
			v.pending = false
			reminderRefresh()
			return
		}
		if !v.online {
			return
		}
		if p.linkBusy {
			v.pending = true
			return
		}
		v.pending = false
		loaders[p.active-1](loud)
	}
	p.refresh = func() { v.load(false) }
	p.finished = func() {
		v.syncActions()
		if v.pending && p.tab == flowTab {
			p.refresh()
		}
	}
}

// reload is the header refresh: PocketBase mode syncs Flow first, PC direct
// mode reloads the active sub-tab.
func (v *flowView) reload() {
	if v.syncNow == nil {
		v.load(true)
		return
	}
	again := func() { v.pending = true }
	v.run(flowSyncing, func(ctx context.Context) (string, error) {
		return flowSynced, v.syncNow(ctx)
	}, again, func(error) { again() })
}

func (v *flowView) action(x, y, w int, label string, primary bool, click func(), ok func() bool) *control {
	b := v.button(x, y, w, label, primary, func() {
		if v.online && !v.linkBusy && (ok == nil || ok()) {
			click()
		}
	})
	v.actions = append(v.actions, flowAction{b, ok})
	b.EnableWindow(v.online && (ok == nil || ok()))
	return b
}

// syncActions enables network actions while Flow is idle and their form is ready.
func (v *flowView) syncActions() {
	for _, b := range v.actions {
		b.EnableWindow(v.online && !v.linkBusy && (b.ok == nil || b.ok()))
	}
}

// run starts a Flow request and reports whether it started. An empty
// progress keeps background reloads quiet.
func (v *flowView) run(progress string, work func(context.Context) (string, error), done func(), onErr func(error)) bool {
	if !v.online || v.linkBusy {
		return false
	}
	for _, b := range v.actions {
		b.EnableWindow(false)
	}
	v.perform(progress, work, done, onErr)
	return true
}

// loudness returns the progress and result text of a load: background
// reloads stay quiet, the header refresh reports its outcome.
func loudness(loud bool) (string, string) {
	if loud {
		return flowRefreshing, flowReloaded
	}
	return "", ""
}

var flowZone = time.FixedZone("KST", 9*60*60)

func flowMonth(t time.Time) time.Time {
	t = t.In(flowZone)
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, flowZone)
}
func eventTime(e flow.CalendarEvent) string {
	if e.AllDay {
		return "종일"
	}
	return e.StartAt.In(flowZone).Format("15:04") + "–" + e.EndAt.In(flowZone).Format("15:04")
}
func eventPeriod(e flow.CalendarEvent) string {
	start, end := e.StartAt.In(flowZone), e.EndAt.In(flowZone)
	if start.Format(time.DateOnly) == end.Format(time.DateOnly) {
		return start.Format(time.DateOnly) + "  " + eventTime(e)
	}
	if e.AllDay {
		return start.Format(time.DateOnly) + " ~ " + end.Format(time.DateOnly) + "  종일"
	}
	return start.Format("2006-01-02 15:04") + " ~ " + end.Format("2006-01-02 15:04")
}

// flowDateLabel is the compact list date, e.g. 6/1 (월).
func flowDateLabel(t time.Time) string {
	t = t.In(flowZone)
	return fmt.Sprintf("%d/%d (%s)", int(t.Month()), t.Day(), markdown.KoreanWeekday(t))
}

// eventToday reports whether an event takes place on the Korean date of now.
func eventToday(e flow.CalendarEvent, now time.Time) bool {
	day := now.In(flowZone).Format(time.DateOnly)
	end := e.EndAt
	if end.Before(e.StartAt) {
		end = e.StartAt
	}
	return e.StartAt.In(flowZone).Format(time.DateOnly) <= day && day <= end.In(flowZone).Format(time.DateOnly)
}

// eventPairs are the detail rows of an event; empty values are not painted.
func eventPairs(e flow.CalendarEvent) [][2]string {
	return [][2]string{{"캘린더", e.CalendarName}, {"장소", e.Location}, {"참석자", strings.Join(e.Attendees, ", ")}}
}

func (v *flowView) addToJournal(e flow.CalendarEvent) {
	if !v.flush() {
		return
	}
	today := time.Now().Format(time.DateOnly)
	n, err := v.store.DailyNote(today)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		v.warn(step("오늘 메모를 읽지 못했습니다.", err))
		return
	}
	line := "- [Flow] " + eventPeriod(e) + " · " + strings.Join(strings.Fields(e.Title), " ")
	if e.Location != "" {
		line += " (" + strings.Join(strings.Fields(e.Location), " ") + ")"
	}
	n.Date = today
	if n.RawText != "" && !strings.HasSuffix(n.RawText, "\n") {
		n.RawText += "\n"
	}
	n.RawText += line
	if err := v.store.SaveDailyNote(n); err != nil {
		v.warn(step("오늘 메모에 일정을 추가하지 못했습니다.", err))
		return
	}
	if v.day.Format(time.DateOnly) == today && v.note != nil {
		v.loading = true
		v.note.set(n.RawText)
		v.loading = false
	}
	v.triggerSync()
	v.success(flowJournalAdded)
}

// flowEventInput validates a new event. Dates and times may be shorthand,
// such as 2026.6.1 or 930. Errors name the field to mark: calendar, title,
// date, start or end.
func flowEventInput(calendar, title, date, start, end, memo string, allDay bool) (flow.CreateEventRequest, error) {
	title = strings.TrimSpace(title)
	switch {
	case calendar == "":
		return flow.CreateEventRequest{}, invalidField("calendar", eventCalendarMissing)
	case title == "":
		return flow.CreateEventRequest{}, invalidField("title", eventTitleMissing)
	}
	day, ok := inputfmt.NormalizeDate(date)
	if !ok {
		return flow.CreateEventRequest{}, invalidField("date", eventDateInvalid)
	}
	if allDay {
		start, end = "00:00", "23:59"
	}
	if start, ok = inputfmt.NormalizeTime(start); !ok {
		return flow.CreateEventRequest{}, invalidField("start", eventTimeInvalid)
	}
	if end, ok = inputfmt.NormalizeTime(end); !ok {
		return flow.CreateEventRequest{}, invalidField("end", eventTimeInvalid)
	}
	const layout = "2006-01-02 15:04"
	from, err := time.ParseInLocation(layout, day+" "+start, flowZone)
	to, endErr := time.ParseInLocation(layout, day+" "+end, flowZone)
	if err != nil || endErr != nil {
		return flow.CreateEventRequest{}, invalidField("date", eventDateInvalid)
	}
	if !to.After(from) {
		return flow.CreateEventRequest{}, invalidField("end", eventEndBeforeStart)
	}
	if allDay {
		to = to.Add(59 * time.Second)
	}
	in := flow.CreateEventRequest{CalendarSrno: calendar, Title: title, Body: memo, StartAt: from, EndAt: to, AllDay: allDay}
	in.IdempotencyKey = flowEventKey(in)
	return in, nil
}

// flowEventKey is deterministic, so a retry after a timeout reuses the key
// and the server returns the first event instead of creating a duplicate.
func flowEventKey(in flow.CreateEventRequest) string {
	raw, _ := json.Marshal([]any{in.CalendarSrno, in.Title, in.StartAt.Unix(), in.EndAt.Unix(), in.AllDay, in.Body})
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func (v *flowView) calendar() func(bool) {
	grid := &flowMonthGrid{day: flowDay(time.Now()), hot: -1, matches: func(e flow.CalendarEvent) bool {
		return v.meetingWatch.rule.Matches(e)
	}}
	month := flowMonth(grid.day)
	var calendars []flow.CalendarMeta
	var agenda []int
	var redrawAgenda func()
	var current flow.CalendarEvent // the selected event, with fetched details
	var selected string
	creating := false
	var cancelDetail context.CancelFunc
	var detailRequest int
	var gridButton, list, details, combo, date, title, memo, toJournal, alarm *control
	var monthStatus string
	stopDetail := func() {
		if cancelDetail != nil {
			cancelDetail()
			cancelDetail = nil
		}
		detailRequest++
	}
	showDetail := func(e flow.CalendarEvent) {
		current = e
		bodyText := strings.TrimSpace(e.Body)
		// Keep long titles available even when the one-line heading truncates.
		if v.textWidth(e.Title) > 260 {
			bodyText = strings.TrimSpace(e.Title + "\n\n" + bodyText)
		}
		details.set(bodyText)
		toJournal.EnableWindow(e.EventKey != "")
		alarm.EnableWindow(e.EventKey != "" && !e.AllDay)
		if grid.matches(e) {
			alarm.set("회의록 알림 편집")
		} else {
			alarm.set("회의록 알림 설정")
		}
		v.main.InvalidateRect(nil, false)
	}
	grid.pick = func(day time.Time, key string) {
		next := flowMonth(day)
		changed := !month.Equal(next)
		grid.day, month, selected = flowDay(day), next, key
		if creating {
			date.set(grid.day.Format(time.DateOnly))
		}
		if changed {
			grid.populate(nil)
			grid.hot = -1
			monthStatus = listLoading
		}
		redrawAgenda()
		if changed {
			v.refresh()
		}
	}
	setCreating := func(on bool) {
		creating = on
		if on {
			date.set(grid.day.Format(time.DateOnly))
		}
		v.reshow()
		if on && v.pages[flowTab] == v.page && v.tab == flowTab {
			title.SetFocus()
		}
	}
	v.with(anchorAuto, span{248, 788}, func() {
		v.card(248, 116, 540, 534)
		v.iconButton(264, 130, 34, "\ue76b", func() { grid.pick(shiftFlowMonth(grid.day, -1), "") })
		v.left(func() {
			v.dynamic(302, 130, 114, 34, fontSection, ink, co.DT_CENTER, func() string { return month.Format("2006년 1월") })
		})
		v.iconButton(420, 130, 34, "\ue76c", func() { grid.pick(shiftFlowMonth(grid.day, 1), "") })
		v.button(464, 130, 60, "오늘", false, func() { grid.pick(time.Now(), "") })
		v.right(func() { v.button(668, 130, 104, "+ 새 일정", false, func() { setCreating(!creating) }) })
		gridButton = v.child("BUTTON", "월간 달력", co.WS(co.BS_OWNERDRAW), 0, v.newItem(rect{262, 178, 512, 420}, false, true), ctlSecondary)
		gridButton.calendar = grid
		v.hover(gridButton)
		v.fail(gridButton.SetWindowSubclass(flowMonthProc, 4, nil))
		v.dynamic(264, 610, 240, 24, fontCaption, muted, 0, func() string {
			if monthStatus != "" {
				return monthStatus
			}
			if len(grid.events) == 0 {
				return flowNoEvents
			}
			return fmt.Sprintf("이달 일정 %d건  ·  한국 시간", len(grid.events))
		})
		v.right(func() {
			v.text(542, 610, 64, 24, "● 일정", fontCaption, blue)
			v.text(606, 610, 64, 24, "● 종일", fontCaption, okInk)
			v.text(670, 610, 105, 24, "● 회의록 알림", fontCaption, warnInk)
		})
	})
	v.with(anchorAuto, span{804, 1136}, func() {
		v.card(804, 116, 332, 534)
		v.when(func() bool { return !creating }, func() {
			v.dynamic(820, 132, 180, 28, fontSection, ink, 0, func() string {
				return grid.day.Format("1월 2일") + " (" + markdown.KoreanWeekday(grid.day) + ")"
			})
			v.right(func() {
				v.pillArt(1010, 134, 110, true, func() string {
					if monthStatus != "" && len(agenda) == 0 {
						return ""
					}
					return fmt.Sprintf("일정 %d건", len(agenda))
				}, func() tone { return toneInfo })
			})
			list = v.plainList(818, 172, 304, 124, []string{"시간", "제목"}, 100, 0)
			list.columnTone = []int{muted, 0}
			list.cellInk = func(row, col int) (int, bool) {
				if row >= 0 && row < len(agenda) && grid.matches(grid.events[agenda[row]]) {
					return warnInk, true
				}
				return 0, false
			}
			v.line(805, 310, 330)
			v.dynamic(820, 326, 300, 24, fontSection, ink, 0, func() string {
				return cmp.Or(current.Title, "일정 상세")
			})
			v.dynamic(820, 352, 300, 24, fontCaption, muted, 0, func() string {
				if current.EventKey == "" {
					return flowPickEvent
				}
				return eventPeriod(current)
			})
			v.pairs(820, 386, 300, 72, func() [][2]string { return eventPairs(current) })
			details = v.edit(820, 468, 300, 114, "", co.ES_READONLY)
			details.bare = true
			v.line(805, 590, 330)
			v.right(func() {
				toJournal = v.button(820, 602, 142, "오늘 일지에 반영", false, func() {
					if current.EventKey != "" {
						v.addToJournal(current)
					}
				})
				alarm = v.button(970, 602, 150, "회의록 알림 설정", true, func() {
					if grid.matches(current) {
						v.selectGroup(3)
					} else if current.EventKey != "" && !current.AllDay {
						v.openMeetingRule(current.Title)
					}
				})
			})
			toJournal.EnableWindow(false)
			alarm.EnableWindow(false)
		})
		v.when(func() bool { return creating }, func() {
			v.title(820, 132, 300, "새 일정")
			v.label(820, 172, 68, "캘린더")
			combo = v.combo(890, 172, 230, nil, -1)
			v.label(820, 218, 68, "제목")
			title = v.edit(890, 218, 230, fieldH, "").cue(cueEventTitle)
			v.label(820, 264, 68, "날짜")
			date = v.dateEdit(890, 264, 138, grid.day.Format(time.DateOnly))
			all := v.check(1042, 267, 74, "종일", false)
			v.label(820, 310, 68, "시작")
			start := v.timeEdit(890, 310, 84, "09:00")
			v.label(988, 310, 48, "종료")
			end := v.timeEdit(1036, 310, 84, "10:00")
			// A later start moves an end that would no longer follow it.
			start.change = func() {
				if next, ok := autoEndTime(start.text(), end.text()); ok {
					end.set(next)
				}
			}
			all.click = func() { start.EnableWindow(!all.checked()); end.EnableWindow(!all.checked()) }
			v.label(820, 356, 68, "메모")
			memo = v.edit(890, 356, 230, 220, "").cue(cueMemo)
			v.right(func() {
				v.ghost(920, 600, 84, "취소", func() { setCreating(false) })
				register := v.action(1012, 600, 108, "일정 등록", true, func() {
					id := ""
					if i := combo.index(); i >= 0 && i < len(calendars) {
						id = calendars[i].CalendarSrno
					}
					day, from, to := date.committed(), start.committed(), end.committed()
					in, err := flowEventInput(id, title.value(), day, from, to, memo.value(), all.checked())
					if err != nil {
						v.reject(err, map[string]*control{"calendar": combo, "title": title, "date": date, "start": start, "end": end})
						return
					}
					v.run("일정 등록 중…", func(ctx context.Context) (string, error) {
						_, err := v.create(ctx, in)
						return "일정을 등록했습니다.", err
					}, func() {
						if title.value() == in.Title && memo.value() == in.Body {
							title.set("")
							memo.set("")
						}
						selected = ""
						grid.day = flowDay(in.StartAt)
						month = flowMonth(grid.day)
						grid.populate(nil)
						monthStatus = listLoading
						redrawAgenda()
						if creating {
							setCreating(false)
						}
						v.pending = true
					}, nil)
				}, nil)
				submitWith(register, title, date, start, end)
			})
		})
	})
	list.change = func() {
		stopDetail()
		row := list.selectedRow()
		if row < 0 || row >= len(agenda) {
			showDetail(flow.CalendarEvent{})
			return
		}
		i := agenda[row]
		e := grid.events[i]
		selected = e.EventKey
		showDetail(e)
		// Direct calendar listings can omit attendance, location and body.
		if v.detail == nil || (len(e.Attendees) > 0 && e.Location != "" && e.Body != "") {
			return
		}
		request := detailRequest
		ctx, cancel := context.WithTimeout(v.ctx, 30*time.Second)
		cancelDetail = cancel
		v.background(func() func() {
			defer cancel()
			d, err := v.detail(ctx, e.EventSrno, e.StartRaw, e.EndRaw)
			return func() {
				if v.pages[flowTab] != v.page || request != detailRequest || i >= len(grid.events) || grid.events[i].EventKey != e.EventKey {
					return
				}
				if err != nil {
					if v.tab == flowTab && v.active == 1 {
						v.caution(step("일정 상세 정보를 불러오지 못했습니다.", err))
					}
					return
				}
				e.Location = cmp.Or(d.Location, e.Location)
				e.Body = cmp.Or(d.Body, e.Body)
				if len(d.Attendees) > 0 {
					e.Attendees = d.Attendees
				}
				grid.events[i] = e
				showDetail(e)
			}
		})
	}
	redrawAgenda = func() {
		agenda = grid.byDay[grid.day.Day()]
		index := 0
		var rows [][]string
		for i, idx := range agenda {
			e := grid.events[idx]
			if selected == e.EventKey {
				index = i
			}
			rows = append(rows, []string{eventTime(e), e.Title})
		}
		list.empty = cmp.Or(monthStatus, "이날은 등록된 일정이 없습니다.")
		list.rows(rows, index)
		list.change()
		gridButton.set("월간 달력 " + grid.day.Format("2006년 1월 2일"))
	}
	return func(loud bool) {
		from := month
		var meta []flow.CalendarMeta
		var rows []flow.CalendarEvent
		monthStatus = listLoading
		list.loading(len(agenda) == 0)
		progress, done := loudness(loud)
		v.run(progress, func(ctx context.Context) (string, error) {
			var err error
			meta, err = v.calendars(ctx)
			if err == nil {
				rows, err = v.events(ctx, from, from.AddDate(0, 1, 0).Add(-time.Second))
			}
			slices.SortStableFunc(rows, func(a, b flow.CalendarEvent) int { return a.StartAt.Compare(b.StartAt) })
			return done, err
		}, func() {
			if !month.Equal(from) {
				return
			}
			chosen := ""
			if i := combo.index(); i >= 0 && i < len(calendars) {
				chosen = calendars[i].CalendarSrno
			}
			calendars = meta
			names := map[string]string{}
			var options []string
			index := 0
			for i, c := range calendars {
				name := cmp.Or(c.CalendarName, c.CalendarSrno)
				names[c.CalendarSrno] = name
				options = append(options, name)
				if c.CalendarSrno == chosen {
					index = i
				}
			}
			combo.options(options, index)
			for i, e := range rows {
				rows[i].CalendarName = cmp.Or(e.CalendarName, names[e.CalendarSrno], e.CalendarSrno)
			}
			grid.populate(rows)
			monthStatus = ""
			redrawAgenda()
		}, func(err error) {
			if month.Equal(from) {
				monthStatus = "일정을 불러오지 못했습니다."
				list.failed(err)
				v.main.InvalidateRect(nil, false)
			}
		})
	}
}

// sidebar is the left card of 채팅 and 프로젝트 with a headerless list.
func (v *flowView) sidebar(title, empty string, headers []string, widths ...int) *control {
	var list *control
	v.with(anchorAuto, span{248, 580}, func() {
		v.card(248, 116, 332, 534)
		v.title(264, 132, 280, title)
		list = v.plainList(258, 166, 312, 472, headers, widths...)
		list.empty = empty
	})
	return list
}

// chatText formats a transcript: a 이름 · 01/02 15:04 line, then the
// indented message and attachments.
func chatText(messages []flow.ChatMessage) string {
	slices.SortStableFunc(messages, func(a, b flow.ChatMessage) int { return a.RegisteredAt.Compare(b.RegisteredAt) })
	var b strings.Builder
	for _, m := range messages {
		b.WriteString(cmp.Or(m.RegisterName, m.RegisterID, "참여자"))
		if !m.RegisteredAt.IsZero() {
			b.WriteString(" · " + m.RegisteredAt.In(flowZone).Format("01/02 15:04"))
		}
		b.WriteByte('\n')
		for line := range strings.SplitSeq(strings.TrimRight(strings.ReplaceAll(m.Contents, "\r\n", "\n"), "\n"), "\n") {
			b.WriteString("    " + line + "\n")
		}
		for _, file := range m.Attachments {
			b.WriteString("    첨부 · " + file.FileName + "\n")
		}
		b.WriteByte('\n')
	}
	return strings.TrimSpace(b.String())
}

// unreadLabel shows an unread count only when there is one.
func unreadLabel(n int) string {
	if n > 0 {
		return strconv.Itoa(n)
	}
	return ""
}

func (v *flowView) chats() func(bool) {
	list := v.sidebar("채팅방", flowNoRooms, []string{"채팅방", "미확인", "최근 메시지"}, 120, 40, 0)
	list.columnTone = []int{0, 0, muted}
	list.cellInk = func(_, col int) (int, bool) {
		if col == 1 {
			return blue, true
		}
		return 0, false
	}
	var rooms []flow.ChatRoom
	var current flow.ChatRoom
	var history, input *control
	fetching := false
	drafts := map[string]string{}
	sendNow := func() {
		id, text := current.RoomID, input.value()
		i := list.selectedRow()
		if id == "" || text == "" || i < 0 || i >= len(rooms) || rooms[i].RoomID != id {
			v.warn(ko("채팅방을 선택하고 메시지를 입력해 주세요."))
			return
		}
		v.run("메시지 전송 중…", func(ctx context.Context) (string, error) {
			_, err := v.sendMessage(ctx, id, text)
			return "메시지를 전송했습니다.", err
		}, func() {
			if current.RoomID == id && input.value() == text {
				input.set("")
			} else if strings.TrimSpace(drafts[id]) == text {
				delete(drafts, id)
			}
			v.pending = true
		}, nil)
	}
	v.with(anchorAuto, span{596, 1136}, func() {
		v.card(596, 116, 540, 534)
		v.dynamic(612, 128, 380, 34, fontSection, ink, 0, func() string { return cmp.Or(current.Title, "채팅방을 선택해 주세요.") })
		v.right(func() {
			v.dynamic(996, 128, 124, 34, fontCaption, muted, co.DT_RIGHT, func() string {
				if fetching {
					return listLoading
				}
				return ""
			})
		})
		v.line(597, 166, 538)
		history = v.edit(612, 174, 508, 382, "", co.ES_READONLY)
		history.bare = true
		input = v.edit(612, 568, 408, 66, "").cue(flowChatCue)
		input.submit = func() {
			if v.online && !v.linkBusy {
				sendNow()
			}
		}
		v.right(func() { v.action(1030, 584, 90, "전송", true, sendNow, nil) })
	})
	selectRoom := func(next flow.ChatRoom) {
		if current.RoomID != next.RoomID {
			drafts[current.RoomID] = input.text()
			input.set(drafts[next.RoomID])
			history.set("")
		}
		current = next
		v.main.InvalidateRect(nil, false)
	}
	var fetch func(refreshRooms, loud bool)
	list.change = func() {
		i := list.selectedRow()
		if i < 0 || i >= len(rooms) || rooms[i].RoomID == current.RoomID {
			return
		}
		selectRoom(rooms[i])
		if v.linkBusy {
			v.pending = true
			return
		}
		fetch(false, false)
	}
	fetch = func(refreshRooms, loud bool) {
		requested := current.RoomID
		next := rooms
		index := 0
		var text string
		var messageErr error
		if refreshRooms {
			list.loading(len(rooms) == 0)
		}
		progress, done := loudness(loud)
		stop := func() { fetching = false; v.main.InvalidateRect(nil, false) }
		fetching = v.run(progress, func(ctx context.Context) (string, error) {
			if refreshRooms {
				var err error
				next, err = v.rooms(ctx)
				if err != nil {
					return "", err
				}
			}
			if len(next) == 0 {
				return done, nil
			}
			for i, r := range next {
				if r.RoomID == requested {
					index = i
					break
				}
			}
			messages, err := v.messages(ctx, next[index].RoomID, 100)
			if err != nil {
				messageErr = err
				return "", nil
			}
			text = chatText(messages)
			return done, nil
		}, func() {
			stop()
			if current.RoomID != requested {
				return
			}
			if refreshRooms {
				rooms = next
				var cells [][]string
				for _, r := range rooms {
					cells = append(cells, []string{r.Title, unreadLabel(r.UnreadCount), r.LastMessage})
				}
				list.empty = flowNoRooms
				list.rows(cells, index)
			}
			if len(next) == 0 {
				selectRoom(flow.ChatRoom{})
				return
			}
			selectRoom(next[index])
			if messageErr != nil {
				v.fault(step("메시지를 불러오지 못했습니다.", messageErr))
				return
			}
			if history.text() != text {
				// Background refreshes must not yank a reader away from older
				// messages. Follow new messages only when the history was empty
				// (a newly selected room) or already scrolled to the bottom.
				follow := history.text() == "" || history.atBottom(v.lineH)
				first := int(send(history.HWND, co.EM_GETFIRSTVISIBLELINE, 0, 0))
				history.set(text)
				if follow {
					last := send(history.HWND, co.WM_GETTEXTLENGTH, 0, 0)
					send(history.HWND, co.EM_SETSEL, last, last)
					send(history.HWND, co.EM_SCROLLCARET, 0, 0)
				} else if delta := first - int(send(history.HWND, co.EM_GETFIRSTVISIBLELINE, 0, 0)); delta != 0 {
					send(history.HWND, co.EM_LINESCROLL, 0, uintptr(delta))
				}
			}
		}, func(err error) {
			stop()
			if len(rooms) == 0 {
				list.failed(err)
			}
		})
		v.main.InvalidateRect(nil, false)
	}
	return func(loud bool) { fetch(true, loud) }
}

// openLink opens a web address in the default browser. Only http and https
// links are opened, never local paths or other schemes.
func openLink(link string) error {
	u, err := url.Parse(strings.TrimSpace(link))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ko("열 수 있는 웹 주소가 아닙니다.")
	}
	target, err := windows.UTF16PtrFromString(u.String())
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, nil, target, nil, nil, 1)
}

func (v *flowView) projectsPage() func(bool) {
	list := v.sidebar("프로젝트", flowNoProjects, []string{"프로젝트명"}, 0)
	var projects []flow.Project
	current := flow.Project{ProjectID: v.settings.FlowDefaultProject}
	var title, body, open *control
	ready := func() bool {
		return current.Title != "" && current.ProjectID != "" && title.value() != "" && body.value() != ""
	}
	v.with(anchorAuto, span{596, 1136}, func() {
		v.card(596, 116, 540, 534)
		v.dynamic(612, 132, 340, 26, fontSection, ink, 0, func() string { return cmp.Or(current.Title, "프로젝트를 선택해 주세요.") })
		v.right(func() {
			open = v.ghost(960, 128, 160, "브라우저에서 열기", func() {
				if err := openLink(current.ProjectURL); err != nil {
					v.warn(step("프로젝트 페이지를 열지 못했습니다.", err))
				}
			})
		})
		open.EnableWindow(false)
		v.pairs(612, 164, 508, 48, func() [][2]string {
			if current.Title == "" {
				return nil
			}
			return [][2]string{{"번호", current.ProjectID}, {"주소", current.ProjectURL}}
		})
		v.line(597, 222, 538)
		v.title(612, 236, 200, "새 게시글")
		v.label(612, 272, 60, "제목")
		title = v.edit(674, 272, 446, fieldH, "").cue(cuePostTitle)
		v.label(612, 318, 60, "내용")
		body = v.edit(674, 318, 446, 264, "").cue(cuePostBody)
		v.right(func() {
			v.action(1020, 600, 100, "게시", true, func() {
				in := flow.PublishRequest{ProjectRef: current.ProjectID, Title: title.value(), Body: body.value(), IdempotencyKey: rand.Text()}
				if !v.confirm(fmt.Sprintf("‘%s’ 프로젝트에 ‘%s’ 글을 게시할까요?", current.Title, in.Title)) {
					return
				}
				v.run("게시 중…", func(ctx context.Context) (string, error) {
					_, err := v.publish(ctx, in)
					return "게시했습니다.", err
				}, func() {
					if title.value() == in.Title && body.value() == in.Body {
						title.set("")
						body.set("")
					}
					v.syncActions()
				}, nil)
			}, ready)
		})
	})
	// 게시 turns on as soon as a project, a title and a body are present.
	title.change = func() {
		if !v.linkBusy {
			v.syncActions()
		}
	}
	body.change = title.change
	list.change = func() {
		current = flow.Project{}
		if i := list.selectedRow(); i >= 0 && i < len(projects) {
			current = projects[i]
		}
		open.EnableWindow(strings.HasPrefix(current.ProjectURL, "http"))
		title.change()
		v.main.InvalidateRect(nil, false)
	}
	return func(loud bool) {
		var next []flow.Project
		list.loading(len(projects) == 0)
		progress, done := loudness(loud)
		v.run(progress, func(ctx context.Context) (string, error) {
			var err error
			next, err = v.projects(ctx)
			return done, err
		}, func() {
			projects = next
			index := 0
			var cells [][]string
			for i, r := range projects {
				if r.ProjectID == current.ProjectID {
					index = i
				}
				cells = append(cells, []string{r.Title})
			}
			list.empty = flowNoProjects
			list.rows(cells, index)
			list.change()
		}, func(err error) {
			if len(projects) == 0 {
				list.failed(err)
			}
		})
	}
}
