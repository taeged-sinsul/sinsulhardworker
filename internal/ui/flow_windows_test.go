package ui

import (
	"crypto/rand"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"
	"sinsulhardworker/internal/connector/flow"
	"sinsulhardworker/internal/domain"
	platform "sinsulhardworker/internal/platform/windows"
	"sinsulhardworker/internal/store/sqlite"
)

func TestFlowNavigationAndDates(t *testing.T) {
	if len(tabs) != 7 || len(icons) != 7 || reviewTab != 7 {
		t.Fatal("sidebar size")
	}
	for i, name := range []string{"업무 일지", "반복 알림", "일회성 알림", "Flow 캘린더", "연동 · 파일", "일지 보관함", "설정"} {
		if tabs[i] != name || navAt(40, navTop+i*navH+12) != i {
			t.Fatal(name)
		}
	}
	if navAt(40, navTop+reviewTab*navH) != -1 {
		t.Fatal("review visible")
	}
	if _, err := flowEventInput("1", "일정", "2026-02-29", "09:00", "10:00", "", false); err == nil {
		t.Fatal("invalid day")
	}
	if _, err := flowEventInput("1", "일정", "2026-01-01", "10:00", "09:00", "", false); err == nil {
		t.Fatal("reversed time")
	}
	day, err := flowEventInput("1", "일정", "2026-02-01", "", "", "", true)
	check(t, err)
	if !day.AllDay || day.EndAt.Sub(day.StartAt) != 24*time.Hour-time.Second || flowMonth(day.StartAt.UTC()).Month() != time.February {
		t.Fatal("Korean month boundary")
	}
}

// New events accept shorthand dates and times, and each error names the
// field to mark.
func TestFlowEventShorthand(t *testing.T) {
	want, err := flowEventInput("7", "회의", "2026-06-01", "09:30", "10:00", "", false)
	check(t, err)
	for _, in := range [][3]string{
		{"20260601", "930", "1000"},
		{"2026.6.1", "9:30", "10"},
		{"2026년 6월 1일", "9시 30분", "10시"},
		{"２０２６-０６-０１", "０９３０", "10:00"},
	} {
		got, err := flowEventInput("7", " 회의 ", in[0], in[1], in[2], "", false)
		if err != nil || !got.StartAt.Equal(want.StartAt) || !got.EndAt.Equal(want.EndAt) || got.Title != "회의" || got.IdempotencyKey != want.IdempotencyKey {
			t.Errorf("%v: %+v %v", in, got, err)
		}
	}
	for _, tc := range []struct{ calendar, title, date, start, end, field, msg string }{
		{"", "회의", "2026-06-01", "09:00", "10:00", "calendar", eventCalendarMissing},
		{"7", " ", "2026-06-01", "09:00", "10:00", "title", eventTitleMissing},
		{"7", "회의", "2026-06-31", "09:00", "10:00", "date", eventDateInvalid},
		{"7", "회의", "2026-06-01", "9시 반", "10:00", "start", eventTimeInvalid},
		{"7", "회의", "2026-06-01", "09:00", "24:00", "end", eventTimeInvalid},
		{"7", "회의", "2026-06-01", "10:00", "0930", "end", eventEndBeforeStart},
	} {
		_, err := flowEventInput(tc.calendar, tc.title, tc.date, tc.start, tc.end, "", false)
		if errField(err) != tc.field || err.Error() != tc.msg {
			t.Errorf("%+v: %v", tc, err)
		}
	}
	// An all-day event ignores the time inputs.
	if _, err := flowEventInput("7", "휴가", "20260601", "아무거나", "", "", true); err != nil {
		t.Fatal(err)
	}
}

func TestFlowEventIdempotencyKey(t *testing.T) {
	a, err := flowEventInput("7", "회의", "2026-06-01", "09:00", "10:00", "메모", false)
	check(t, err)
	b, err := flowEventInput("7", "회의", "2026-06-01", "09:00", "10:00", "메모", false)
	check(t, err)
	if len(a.IdempotencyKey) != 64 || a.IdempotencyKey != b.IdempotencyKey || a.IdempotencyKey != flowEventKey(a) {
		t.Fatal("retry must reuse the key", a.IdempotencyKey, b.IdempotencyKey)
	}
	for _, in := range [][7]string{
		{"8", "회의", "2026-06-01", "09:00", "10:00", "메모", ""},
		{"7", "회의2", "2026-06-01", "09:00", "10:00", "메모", ""},
		{"7", "회의", "2026-06-02", "09:00", "10:00", "메모", ""},
		{"7", "회의", "2026-06-01", "09:30", "10:00", "메모", ""},
		{"7", "회의", "2026-06-01", "09:00", "10:30", "메모", ""},
		{"7", "회의", "2026-06-01", "09:00", "10:00", "", ""},
		{"7", "회의", "2026-06-01", "", "", "메모", "all"},
	} {
		c, err := flowEventInput(in[0], in[1], in[2], in[3], in[4], in[5], in[6] != "")
		check(t, err)
		if c.IdempotencyKey == a.IdempotencyKey {
			t.Fatal("distinct events share a key", in)
		}
	}
}

func TestFlowFormatting(t *testing.T) {
	june := time.Date(2026, 6, 1, 9, 0, 0, 0, flowZone)
	if got := flowDateLabel(june); got != "6/1 (월)" {
		t.Fatal(got)
	}
	// The list date is the Korean date even for a UTC timestamp.
	if got := flowDateLabel(time.Date(2026, 12, 17, 16, 30, 0, 0, time.UTC)); got != "12/18 (금)" {
		t.Fatal(got)
	}
	meeting := flow.CalendarEvent{StartAt: june, EndAt: june.Add(time.Hour)}
	trip := flow.CalendarEvent{StartAt: june.AddDate(0, 0, -2), EndAt: june.AddDate(0, 0, 1), AllDay: true}
	for _, tc := range []struct {
		e    flow.CalendarEvent
		now  time.Time
		want bool
	}{
		{meeting, june.Add(10 * time.Hour), true},
		{meeting, june.AddDate(0, 0, 1), false},
		{trip, june, true},
		{trip, june.AddDate(0, 0, 2), false},
		{meeting, time.Date(2026, 5, 31, 15, 30, 0, 0, time.UTC), true}, // 00:30 KST on 6/1
	} {
		if eventToday(tc.e, tc.now) != tc.want {
			t.Error(tc.e.StartAt, tc.now)
		}
	}
	pairs := eventPairs(flow.CalendarEvent{CalendarName: "일정", Attendees: []string{"가", "나"}})
	if pairs[1] != [2]string{"장소", ""} || pairs[2][1] != "가, 나" {
		t.Fatal(pairs)
	}
	if unreadLabel(0) != "" || unreadLabel(3) != "3" {
		t.Fatal("unread count only above zero")
	}
	at := time.Date(2026, 1, 2, 6, 4, 0, 0, time.UTC)
	got := chatText([]flow.ChatMessage{
		{RegisterName: "나중", RegisteredAt: at.Add(time.Minute), Contents: "둘째"},
		{RegisterName: "김신설", RegisteredAt: at, Contents: "첫 줄\r\n둘째 줄", Attachments: []flow.ChatAttachment{{FileName: "문서.pdf"}}},
		{RegisterID: "u1", Contents: "이름 없음"},
	})
	want := "u1\n    이름 없음\n\n김신설 · 01/02 15:04\n    첫 줄\n    둘째 줄\n    첨부 · 문서.pdf\n\n나중 · 01/02 15:05\n    둘째"
	if got != want {
		t.Fatalf("transcript\n%s\nwant\n%s", got, want)
	}
	for _, link := range []string{"", "C:\\Windows\\notepad.exe", "file:///C:/x", "javascript:alert(1)", "https://"} {
		if openLink(link) == nil {
			t.Fatal("opened", link)
		}
	}
}

func TestFlowGate(t *testing.T) {
	s := domain.Defaults()
	for _, tc := range []struct {
		mode               string
		isolated, loggedIn bool
		online             bool
		group              int
	}{
		{domain.FlowDisabled, false, false, false, groupLinks},
		{domain.FlowDirect, false, false, true, 0},
		{domain.FlowDirect, true, false, false, groupLinks},
		{domain.FlowPocketBase, false, false, false, groupSync},
		{domain.FlowPocketBase, false, true, true, 0},
	} {
		s.FlowMode = tc.mode
		g := flowGateFor(s, tc.isolated, true, tc.loggedIn)
		if g.online != tc.online || g.group != tc.group || g.pill == "" || (g.reason == "") != g.online {
			t.Errorf("%+v: %+v", tc, g)
		}
	}
	// Without an engine PocketBase mode is not connected.
	s.FlowMode = domain.FlowPocketBase
	if flowGateFor(s, false, false, true).online {
		t.Fatal("PocketBase without an engine")
	}

	// Without a connection, the gate offers the right settings tab
	// and access to the local rule, with no remote content visible.
	store, settings, dir := setupReport(t)
	for _, tc := range []struct {
		mode  string
		group int
	}{{domain.FlowDisabled, groupLinks}, {domain.FlowPocketBase, groupSync}} {
		settings.FlowMode = tc.mode
		a := headlessApp(t, store, settings, dir, false)
		a.navigate(flowTab)
		p := a.pages[flowTab]
		var open, alarm *control
		for _, c := range p.controls {
			if !p.shown(c.item) {
				continue
			}
			switch {
			case c.kind == ctlList || c.kind == ctlEdit || c.kind == ctlTab:
				t.Fatal("Flow content shown without a connection", c.text())
			case c.text() == flowOpenSettings:
				open = c
			case c.text() == "회의록 알림":
				alarm = c
			}
		}
		if open == nil || open.kind != ctlPrimary {
			t.Fatal("missing 설정 열기")
		}
		if alarm == nil {
			t.Fatal("missing offline alarm editor")
		}
		alarm.click()
		if p.active != 4 || p.shown(open.item) || p.shown(alarm.item) {
			t.Fatal("offline editor")
		}
		p.selectGroup(0)
		if !p.shown(open.item) {
			t.Fatal("return to connection gate")
		}
		open.click()
		if a.tab != settingsTab || a.pages[settingsTab].active != tc.group {
			t.Fatal("settings group", a.tab, a.pages[settingsTab].active)
		}
		closeHeadless(a)
	}
}

// Run the native controls on a hidden host. Only a loopback fixture is reachable.
func TestDesktopFlowActions(t *testing.T) {
	if os.Getenv("SHW_TEST_EXE") == "" {
		t.Skip("interactive desktop required")
	}
	trapDesktopHTTP(t)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	today := flowDay(time.Now())
	var sent, created, loaded atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data string
		switch r.Method + " " + r.URL.Path {
		case "GET /user/calendars":
			data = `{"editableCalendars":[{"calendarSrno":7,"calendarName":"일정"}]}`
		case "GET /user/calendars/events":
			loaded.Add(1)
			data = `{"events":[{"eventSrno":"101","calendarSrno":7,"eventName":"회의","eventStartDateTime":"20260601090000","eventFinishDateTime":"20260601100000"}]}`
		case "GET /user/calendars/events/101":
			data = `{"event":{"eventSrno":"101","calendarSrno":7,"eventName":"회의","eventBody":"자료","eventStartDateTime":"20260601090000","eventFinishDateTime":"20260601100000","location":"회의실","attendances":[{"attendanceName":"참석자"}]}}`
		case "POST /user/calendars/events":
			created.Add(1)
			data = `{"eventSrno":102}`
		case "GET /user/chats":
			data = `{"chatRooms":[{"roomId":"1","title":"알림","unreadCount":1}]}`
		case "GET /user/chats/1/messages":
			data = `{"messages":[{"messageId":"1","contents":"확인","attachments":[{"fileName":"문서"}]}]}`
		case "POST /user/chats/1/messages":
			sent.Add(1)
			data = `{"messageId":2}`
		case "GET /user/projects":
			data = `{"projects":[{"projectId":7,"title":"업무"}]}`
		default:
			t.Error(r.URL.Path)
			http.NotFound(w, r)
			return
		}
		data = strings.ReplaceAll(data, "20260601", today.Format("20060102"))
		fmt.Fprintf(w, `{"response":{"success":true,"data":%s}}`, data)
	}))
	defer srv.Close()
	db, err := sqlite.Open(":memory:")
	check(t, err)
	defer db.Close()
	creds := platform.Credentials{Store: db}
	check(t, creds.Save(platform.FlowToken, []byte(rand.Text())))
	check(t, win.InitCommonControlsEx(co.ICC_LISTVIEW_CLASSES))
	a := &app{store: db, settings: domain.Defaults(), byHandle: map[win.HWND]*control{}, ctx: t.Context()}
	a.settings.FlowMode, a.settings.FlowBaseURL = domain.FlowDirect, srv.URL
	a.instance, err = win.GetModuleHandle("")
	check(t, err)
	a.main, err = win.CreateWindowEx(0, win.ClassNameStr("STATIC"), "", co.WS_POPUP, win.POINT{}, win.SIZE{Cx: refW, Cy: refH}, 0, 0, a.instance, 0)
	check(t, err)
	defer a.main.DestroyWindow()
	a.setFont()
	defer a.font.DeleteObject()
	defer func() { a.workers.Wait(); a.discard(flowTab); a.discard(linksTab); a.freeFonts(); hoverApp = nil }()
	a.navigate(flowTab)
	p := a.pages[flowTab]
	settle := func() {
		for range 10 {
			a.workers.Wait()
			if len(a.queue) == 0 {
				return
			}
			a.drain()
		}
		t.Fatal("refresh loop")
	}
	// Visible controls only: the calendar shows either details or the form.
	find := func(name string) *control {
		t.Helper()
		for _, c := range p.controls {
			if p.shown(c.item) && c.click != nil && c.text() == name {
				return c
			}
		}
		t.Fatal(name)
		return nil
	}
	click := func(name string) {
		t.Helper()
		c := find(name)
		if !enabled(c.HWND) {
			t.Fatal("disabled", name)
		}
		c.click()
	}
	edit := func(i int) *control {
		t.Helper()
		for _, c := range p.controls {
			if p.shown(c.item) && c.kind == ctlEdit {
				if i == 0 {
					return c
				}
				i--
			}
		}
		t.Fatal("missing input")
		return nil
	}
	refresh := "\ue72c"
	settle()
	checkControlBounds(t, p)
	if !strings.Contains(edit(0).text(), "자료") || find("+ 새 일정") == nil {
		t.Fatal("missing detail", a.status)
	}
	for _, name := range []string{"새로고침", "지금 동기화"} {
		for _, c := range p.controls {
			if c.text() == name {
				t.Fatal("duplicate refresh", name)
			}
		}
	}
	click("오늘 일지에 반영")
	note, err := db.DailyNote(time.Now().Format(time.DateOnly))
	check(t, err)
	if !strings.Contains(note.RawText, "회의실") || a.status != flowJournalAdded || a.statusTone != toneSuccess {
		t.Fatal("missing journal line", a.status)
	}
	// One header refresh reloads the active sub-tab in PC direct mode.
	click(refresh)
	settle()
	if loaded.Load() != 2 || a.status != flowReloaded {
		t.Fatal("refresh count", loaded.Load(), a.status)
	}
	// + 새 일정 swaps the detail card for the form, prefilled from the event.
	click("+ 새 일정")
	checkControlBounds(t, p)
	title := edit(0)
	if edit(1).text() != today.Format(time.DateOnly) {
		t.Fatal("date not prefilled", edit(1).text())
	}
	// Date and time inputs format and submit on Enter.
	start, end := edit(2), edit(3)
	if edit(1).format == nil || start.format == nil || end.format == nil || title.submit == nil || end.submit == nil {
		t.Fatal("event inputs not wired")
	}
	// A later start moves the end one hour after it; the hook runs on EN_CHANGE.
	start.set("11:30")
	start.change()
	if end.text() != "12:30" {
		t.Fatal("end not moved", end.text())
	}
	start.set("0900")
	end.set("10")
	// A missing title is reported on the title, without a request.
	if a.shortcut(&win.MSG{HWnd: end.HWND, Msg: co.WM_KEYDOWN, WParam: win.WPARAM(co.VK_RETURN)}); a.status != eventTitleMissing || !title.invalid || created.Load() != 0 {
		t.Fatal("missing title", a.status)
	}
	title.set("등록")
	click("일정 등록")
	settle()
	if created.Load() != 1 || title.text() != "" || p.shown(title.item) {
		t.Fatal("create")
	}
	click("회의록 알림 설정")
	if p.active != 4 || edit(0).text() != "회의" {
		t.Fatal("missing reminder prefill", p.active)
	}
	checkControlBounds(t, p)
	click("채팅")
	settle()
	if text := edit(0).text(); !strings.Contains(text, "    첨부 · 문서") || !strings.Contains(text, "    확인") {
		t.Fatal("transcript", text)
	}
	checkControlBounds(t, p)
	input := edit(1)
	input.set("전송 확인")
	for _, c := range p.controls {
		if p.shown(c.item) && c.kind == ctlList {
			c.selectRow(-1)
			input.submit()
			settle()
			if sent.Load() != 0 || input.text() != "전송 확인" {
				t.Fatal("sent to a deselected room")
			}
			c.selectRow(0)
		}
	}
	input.submit() // Ctrl+Enter
	a.navigate(linksTab)
	settle()
	if sent.Load() != 1 || input.text() != "" || a.tab != linksTab {
		t.Fatal("hidden completion")
	}
	a.navigate(flowTab)
	click("프로젝트")
	settle()
	// 게시 turns on once a project is selected and the post is written.
	checkControlBounds(t, p)
	publish := find("게시")
	if enabled(publish.HWND) {
		t.Fatal("게시 without a post")
	}
	edit(0).set("제목")
	edit(1).set("내용")
	edit(1).change()
	if !enabled(publish.HWND) {
		t.Fatal("pending project reload")
	}
	click(refresh)
	settle()
	// No placeholder can enter the partial update, including on a populated vault.
	p.group = 4
	f := p.secretField(400, platform.FlowToken)
	update, err := f.save(creds)
	check(t, err)
	if update != nil {
		t.Fatal("untouched key sent")
	}
	f.input.set("새 키")
	update, err = f.save(creds)
	check(t, err)
	if update == nil || *update != "새 키" {
		t.Fatal("replacement")
	}
	f.clearing = true
	update, err = f.save(creds)
	check(t, err)
	if update == nil || *update != "" {
		t.Fatal("deletion")
	}
}
