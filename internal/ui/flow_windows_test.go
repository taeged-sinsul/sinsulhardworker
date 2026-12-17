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
	"sinsulhardworker/internal/domain"
	platform "sinsulhardworker/internal/platform/windows"
	"sinsulhardworker/internal/store/sqlite"
)

func TestFlowNavigationAndDates(t *testing.T) {
	if len(tabs) != 7 || len(icons) != 7 || reviewTab != 7 {
		t.Fatal("sidebar size")
	}
	for i, name := range []string{"오늘 / 일지", "반복 루틴", "단발성 업무", "Flow", "연동 · 파일", "이력", "설정"} {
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

// Run the native controls on a hidden host. Only a loopback fixture is reachable.
func TestDesktopFlowActions(t *testing.T) {
	if os.Getenv("SHW_TEST_EXE") == "" {
		t.Skip("interactive desktop required")
	}
	trapDesktopHTTP(t)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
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
	defer func() { a.workers.Wait(); a.discard(flowTab); a.discard(linksTab); hoverApp = nil }()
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
	click := func(name string) {
		t.Helper()
		for _, c := range p.controls {
			if p.visible(c.group) && c.click != nil && c.text() == name && enabled(c.HWND) {
				c.click()
				return
			}
		}
		t.Fatal(name)
	}
	edit := func(i int) *control {
		t.Helper()
		for _, c := range p.controls {
			if p.visible(c.group) && c.kind == ctlEdit {
				if i == 0 {
					return c
				}
				i--
			}
		}
		t.Fatal("missing input")
		return nil
	}
	settle()
	if !strings.Contains(edit(0).text(), "참석자") {
		t.Fatal("missing detail", a.status)
	}
	click("오늘 일지에 반영")
	note, err := db.DailyNote(time.Now().Format(time.DateOnly))
	check(t, err)
	if !strings.Contains(note.RawText, "회의실") {
		t.Fatal("missing journal line")
	}
	click("새로고침")
	settle()
	click("지금 동기화")
	settle()
	if loaded.Load() != 3 {
		t.Fatal("refresh count", loaded.Load())
	}
	edit(1).set("등록")
	click("일정 등록")
	settle()
	if created.Load() != 1 || edit(1).text() != "" {
		t.Fatal("create")
	}
	click("채팅")
	settle()
	if !strings.Contains(edit(0).text(), "문서") {
		t.Fatal("attachment")
	}
	edit(1).set("전송 확인")
	click("전송")
	a.navigate(linksTab)
	settle()
	if sent.Load() != 1 || edit(1).text() != "" || a.tab != linksTab {
		t.Fatal("hidden completion")
	}
	a.navigate(flowTab)
	click("프로젝트")
	settle()
	if !strings.Contains(edit(0).text(), "업무") {
		t.Fatal("pending project reload")
	}
	click("새로고침")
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
