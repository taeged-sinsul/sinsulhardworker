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
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rodrigocfd/windigo/co"
	"sinsulhardworker/internal/connector/flow"
	"sinsulhardworker/internal/domain"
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
	actions []*control
}

func (p *page) flowPage() {
	v := &flowView{page: p}
	hint := "설정의 연동 탭에서 Flow를 사용하도록 설정해 주세요."
	switch {
	case p.Isolated:
		hint = "테스트 환경에서는 외부 연결이 꺼져 있습니다."
	case p.settings.FlowMode == domain.FlowDirect:
		c := p.directFlow(p.settings)
		c.PublishPath = "" // The dedicated page always uses Flow Open API v2.
		v.flowAPI = flowAPI{projects: c.FetchProjects, calendars: c.FetchCalendars, events: c.FetchCalendarEvents, detail: c.FetchCalendarEvent, create: c.CreateCalendarEvent,
			rooms: c.FetchChatRooms, messages: c.FetchChatMessages, sendMessage: c.SendChatMessage, publish: c.Publish}
		v.online = true
		hint = "PC 직접 호출"
	case p.settings.FlowMode == domain.FlowPocketBase:
		hint = "설정의 동기화 탭에서 PocketBase에 로그인해 주세요."
		if e := p.Engine; e != nil && p.syncStatus.LoggedIn {
			v.flowAPI = flowAPI{syncNow: e.FlowSyncNow, projects: e.FlowProjects, calendars: e.FlowCalendars, events: e.FlowCalendarEvents, create: e.FlowCreateCalendarEvent,
				rooms: e.FlowChatRooms, messages: e.FlowChatMessages, sendMessage: e.FlowSendChatMessage, publish: e.FlowPublish}
			v.online = true
			hint = "PocketBase 서버 연동"
		}
	}
	p.heading(248, 22, 120, "Flow")
	p.dynamic(380, 22, 756, 34, fontCaption, muted, co.DT_RIGHT, func() string { return hint })
	p.pbLoggedIn = p.syncStatus.LoggedIn
	p.yb = 260
	p.groupStretch = map[int]int{3: 420}
	var bar []*control
	p.selectGroup = func(i int) {
		for j, b := range bar {
			b.selected = i == j
			b.InvalidateRect(nil, false)
		}
		p.show(i + 1)
		p.refresh()
	}
	bar = p.tabBar(248, 64, 888, []string{"캘린더", "채팅", "프로젝트"}, []int{84, 64, 100}, p.selectGroup)
	bar[0].selected = true
	p.group, p.active = 1, 1
	calendar := v.calendar()
	p.group = 2
	chats := v.chats()
	p.group = 3
	projects := v.projectsPage()
	p.refresh = func() {
		if !v.online {
			return
		}
		if p.linkBusy {
			v.pending = true
			return
		}
		v.pending = false
		[]func(){calendar, chats, projects}[p.active-1]()
	}
	p.finished = func() {
		for _, button := range v.actions {
			button.EnableWindow(v.online)
		}
		if v.pending && p.tab == flowTab {
			p.refresh()
		}
	}
}

func (v *flowView) action(x, y, w int, label string, primary bool, click func()) {
	b := v.button(x, y, w, label, primary, func() {
		if v.online && !v.linkBusy {
			click()
		}
	})
	b.EnableWindow(v.online)
	v.actions = append(v.actions, b)
}

func (v *flowView) run(progress string, work func(context.Context) (string, error), done func()) {
	if !v.online || v.linkBusy {
		return
	}
	for _, b := range v.actions {
		b.EnableWindow(false)
	}
	v.perform(progress, work, done)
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
	v.message("오늘 일지에 일정을 추가했습니다.")
}

func flowEventInput(calendar, title, date, start, end, memo string, allDay bool) (flow.CreateEventRequest, error) {
	if calendar == "" || title == "" {
		return flow.CreateEventRequest{}, ko("캘린더를 선택하고 제목을 입력해 주세요.")
	}
	if allDay {
		start, end = "00:00", "23:59"
	}
	const layout = "2006-01-02 15:04"
	from, err := time.ParseInLocation(layout, date+" "+start, flowZone)
	to, endErr := time.ParseInLocation(layout, date+" "+end, flowZone)
	if err != nil || endErr != nil || from.Format(layout) != date+" "+start || to.Format(layout) != date+" "+end {
		return flow.CreateEventRequest{}, ko("날짜는 YYYY-MM-DD, 시간은 HH:MM 형식으로 입력해 주세요.")
	}
	if !to.After(from) {
		return flow.CreateEventRequest{}, ko("종료 시간은 시작 시간보다 늦어야 합니다.")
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

func (v *flowView) calendar() func() {
	now := time.Now().In(flowZone)
	month := flowMonth(now)
	var calendars []flow.CalendarMeta
	var events []flow.CalendarEvent
	var selected string
	var cancelDetail context.CancelFunc
	var detailRequest int
	var list, details, combo, date *control
	var load func(bool)
	chooseMonth := func(t time.Time) {
		month = flowMonth(t)
		if cancelDetail != nil {
			cancelDetail()
			cancelDetail = nil
		}
		detailRequest++
		date.set(t.Format(time.DateOnly))
		selected = ""
		events = nil
		list.rows(nil, -1)
		details.set("")
		v.main.InvalidateRect(nil, false)
		v.refresh()
	}
	v.with(anchorAuto, span{248, 718}, func() {
		v.button(248, 116, 34, "◀", false, func() { chooseMonth(month.AddDate(0, -1, 0)) })
		v.left(func() {
			v.dynamic(284, 116, 124, 34, fontCard, ink, co.DT_CENTER, func() string { return month.Format("2006년 01월") })
		})
		v.button(410, 116, 34, "▶", false, func() { chooseMonth(month.AddDate(0, 1, 0)) })
		v.button(452, 116, 56, "오늘", false, func() { chooseMonth(time.Now().In(flowZone)) })
		v.right(func() {
			v.action(516, 116, 110, "지금 동기화", false, func() { load(true) })
			v.action(634, 116, 84, "새로고침", false, func() { v.refresh() })
		})
		list = v.list(248, 164, 470, 486, []string{"날짜", "시간", "제목", "캘린더"}, 62, 103, 174, 0)
		list.empty = "이달에 표시할 일정이 없습니다."
	})
	v.with(anchorAuto, span{734, 1136}, func() {
		v.card(734, 116, 402, 222)
		v.title(750, 134, 172, "일정 상세")
		v.right(func() {
			v.button(962, 128, 158, "오늘 일지에 반영", false, func() {
				if i := list.selectedRow(); i >= 0 && i < len(events) {
					v.addToJournal(events[i])
				} else {
					v.message("먼저 일정을 선택해 주세요.")
				}
			})
		})
		details = v.edit(750, 172, 370, 150, "", co.ES_READONLY)
		v.card(734, 350, 402, 300)
		v.title(750, 364, 240, "새 일정 등록")
		v.label(750, 396, 72, "캘린더")
		combo = v.combo(826, 396, 294, nil, -1)
		v.label(750, 437, 72, "제목")
		title := v.edit(826, 437, 294, fieldH, "")
		v.label(750, 478, 72, "날짜")
		date = v.edit(826, 478, 154, fieldH, now.Format(time.DateOnly))
		all := v.check(992, 481, 110, "종일", false)
		v.label(750, 519, 72, "시작")
		start := v.edit(826, 519, 102, fieldH, "09:00")
		v.label(946, 519, 60, "종료")
		end := v.edit(1010, 519, 110, fieldH, "10:00")
		all.click = func() { start.EnableWindow(!all.checked()); end.EnableWindow(!all.checked()) }
		v.label(750, 560, 72, "메모")
		memo := v.edit(826, 560, 294, fieldH, "")
		v.right(func() {
			v.action(1004, 602, 116, "일정 등록", true, func() {
				id := ""
				if i := combo.index(); i >= 0 && i < len(calendars) {
					id = calendars[i].CalendarSrno
				}
				in, err := flowEventInput(id, title.value(), date.value(), start.value(), end.value(), memo.value(), all.checked())
				if err != nil {
					v.warn(err)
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
					month = flowMonth(in.StartAt)
					v.pending = true
				})
			})
		})
	})
	showDetail := func(e flow.CalendarEvent) {
		details.set(fmt.Sprintf("%s\n%s\n캘린더  %s\n장소  %s\n참석자  %s\n%s", e.Title, eventPeriod(e), e.CalendarName, cmp.Or(e.Location, "없음"), cmp.Or(strings.Join(e.Attendees, ", "), "없음"), e.Body))
	}
	list.change = func() {
		if cancelDetail != nil {
			cancelDetail()
			cancelDetail = nil
		}
		detailRequest++
		i := list.selectedRow()
		if i < 0 || i >= len(events) {
			details.set("")
			return
		}
		e := events[i]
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
				if v.pages[flowTab] != v.page || request != detailRequest || i >= len(events) || events[i].EventKey != e.EventKey {
					return
				}
				if err != nil {
					if v.tab == flowTab && v.active == 1 {
						v.message(friendlyErrorKO("일정 상세 정보를 불러오지 못했습니다.", err))
					}
					return
				}
				e.Location = cmp.Or(d.Location, e.Location)
				e.Body = cmp.Or(d.Body, e.Body)
				if len(d.Attendees) > 0 {
					e.Attendees = d.Attendees
				}
				events[i] = e
				showDetail(e)
			}
		})
	}
	load = func(syncNow bool) {
		from := month
		var meta []flow.CalendarMeta
		var rows []flow.CalendarEvent
		var syncErr error
		v.run("일정 확인 중…", func(ctx context.Context) (string, error) {
			if syncNow && v.syncNow != nil {
				syncErr = v.syncNow(ctx)
			}
			var err error
			meta, err = v.calendars(ctx)
			if err == nil {
				rows, err = v.events(ctx, from, from.AddDate(0, 1, 0).Add(-time.Second))
			}
			slices.SortStableFunc(rows, func(a, b flow.CalendarEvent) int { return a.StartAt.Compare(b.StartAt) })
			if syncErr != nil {
				return friendlyErrorKO("", syncErr), err
			}
			return fmt.Sprintf("일정 %d건을 불러왔습니다.", len(rows)), err
		}, func() {
			if !month.Equal(from) {
				return
			}
			current := ""
			if i := combo.index(); i >= 0 && i < len(calendars) {
				current = calendars[i].CalendarSrno
			}
			calendars, events = meta, rows
			names := map[string]string{}
			var options []string
			index := 0
			for i, c := range calendars {
				name := cmp.Or(c.CalendarName, c.CalendarSrno)
				names[c.CalendarSrno] = name
				options = append(options, name)
				if c.CalendarSrno == current {
					index = i
				}
			}
			combo.options(options, index)
			var cells [][]string
			index = 0
			for i, e := range events {
				if e.EventKey == selected {
					index = i
				}
				name := cmp.Or(e.CalendarName, names[e.CalendarSrno], e.CalendarSrno)
				events[i].CalendarName = name
				cells = append(cells, []string{e.StartAt.In(flowZone).Format("01/02"), eventTime(e), e.Title, name})
			}
			list.rows(cells, index)
			list.change()
		})
	}
	return func() { load(false) }
}

func (v *flowView) sidebar(title, empty string, headers []string, widths ...int) *control {
	var list *control
	v.with(anchorAuto, span{248, 580}, func() {
		v.card(248, 116, 332, 534)
		v.title(262, 134, 172, title)
		v.right(func() { v.action(480, 128, 86, "새로고침", false, func() { v.refresh() }) })
		list = v.list(260, 174, 308, 462, headers, widths...)
		list.empty = empty
	})
	return list
}

func chatText(messages []flow.ChatMessage) string {
	slices.SortStableFunc(messages, func(a, b flow.ChatMessage) int { return a.RegisteredAt.Compare(b.RegisteredAt) })
	var b strings.Builder
	for _, m := range messages {
		at := ""
		if !m.RegisteredAt.IsZero() {
			at = m.RegisteredAt.In(flowZone).Format("01/02 15:04")
		}
		fmt.Fprintf(&b, "%s  %s\n%s\n", at, cmp.Or(m.RegisterName, m.RegisterID, "참여자"), m.Contents)
		for _, file := range m.Attachments {
			fmt.Fprintf(&b, "첨부  %s\n", file.FileName)
		}
		b.WriteByte('\n')
	}
	return strings.TrimSpace(b.String())
}

func (v *flowView) chats() func() {
	list := v.sidebar("채팅방", "표시할 채팅방이 없습니다.", []string{"채팅방", "미확인", "최근 메시지"}, 116, 60, 0)
	var rooms []flow.ChatRoom
	var current flow.ChatRoom
	var history, input *control
	drafts := map[string]string{}
	v.with(anchorAuto, span{596, 1136}, func() {
		v.card(596, 116, 540, 534)
		v.dynamic(612, 128, 508, 34, fontCard, ink, 0, func() string { return cmp.Or(current.Title, "채팅방을 선택해 주세요.") })
		history = v.edit(612, 174, 508, 382, "", co.ES_READONLY)
		input = v.edit(612, 568, 408, 66, "").cue("메시지를 입력하세요.")
		v.right(func() {
			v.action(1030, 584, 90, "전송", true, func() {
				id, text := current.RoomID, input.value()
				if id == "" || text == "" {
					v.message("채팅방을 선택하고 메시지를 입력해 주세요.")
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
				})
			})
		})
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
	var load func(bool)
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
		load(false)
	}
	load = func(refreshRooms bool) {
		requested := current.RoomID
		next := rooms
		index := 0
		var text string
		var messageErr error
		v.run("채팅 확인 중…", func(ctx context.Context) (string, error) {
			if refreshRooms {
				var err error
				next, err = v.rooms(ctx)
				if err != nil {
					return "", err
				}
			}
			if len(next) == 0 {
				return "표시할 채팅방이 없습니다.", nil
			}
			for i, r := range next {
				if r.RoomID == requested {
					index = i
					break
				}
			}
			messages, err := v.messages(ctx, next[index].RoomID, 100)
			messageErr = err
			if err != nil {
				return friendlyErrorKO("", err), nil
			}
			text = chatText(messages)
			return "채팅을 불러왔습니다.", nil
		}, func() {
			if current.RoomID != requested {
				return
			}
			if refreshRooms {
				rooms = next
				var cells [][]string
				for _, r := range rooms {
					cells = append(cells, []string{r.Title, strconv.Itoa(r.UnreadCount), r.LastMessage})
				}
				list.rows(cells, index)
			}
			if len(next) == 0 {
				selectRoom(flow.ChatRoom{})
				return
			}
			selectRoom(next[index])
			if messageErr == nil && history.text() != text {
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
		})
	}
	return func() { load(true) }
}

func (v *flowView) projectsPage() func() {
	list := v.sidebar("프로젝트", "표시할 프로젝트가 없습니다.", []string{"프로젝트명"}, 0)
	var projects []flow.Project
	current := flow.Project{ProjectID: v.settings.FlowDefaultProject}
	var info *control
	v.with(anchorAuto, span{596, 1136}, func() {
		v.card(596, 116, 540, 534)
		v.title(612, 134, 300, "프로젝트 정보")
		info = v.edit(612, 166, 508, 74, "", co.ES_READONLY)
		v.title(612, 252, 200, "새 게시글")
		v.label(612, 286, 60, "제목")
		title := v.edit(674, 286, 446, fieldH, "")
		v.label(612, 332, 60, "내용")
		body := v.edit(674, 332, 446, 250, "")
		v.right(func() {
			v.action(1020, 600, 100, "게시", true, func() {
				in := flow.PublishRequest{ProjectRef: current.ProjectID, Title: title.value(), Body: body.value(), IdempotencyKey: rand.Text()}
				if current.Title == "" || in.ProjectRef == "" || in.Title == "" || in.Body == "" {
					v.message("프로젝트를 선택하고 제목과 내용을 입력해 주세요.")
					return
				}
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
				})
			})
		})
	})
	list.change = func() {
		i := list.selectedRow()
		if i < 0 || i >= len(projects) {
			current = flow.Project{}
			info.set("")
			return
		}
		current = projects[i]
		info.set(current.Title + "\n프로젝트 번호  " + current.ProjectID + "\n" + current.ProjectURL)
	}
	return func() {
		var next []flow.Project
		v.run("프로젝트 확인 중…", func(ctx context.Context) (string, error) {
			var err error
			next, err = v.projects(ctx)
			return fmt.Sprintf("프로젝트 %d건을 불러왔습니다.", len(next)), err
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
			list.rows(cells, index)
			list.change()
		})
	}
}
