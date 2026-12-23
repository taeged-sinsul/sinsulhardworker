package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/rodrigocfd/windigo/co"
	"sinsulhardworker/internal/domain"
	platform "sinsulhardworker/internal/platform/windows"
)

const (
	popupW, popupH       = 440, 150
	popupBtnX, popupStep = 150, 110
	noticeDuration       = 15 * time.Second
)

// Time changes, sync and routine edits may all refresh the same popup.
// Only a different delivery should start a new fifteen-second interval.
type noticeKey struct {
	id                  int64
	due, remind, snooze time.Time
	title, note         string
	pre, test           bool
}

func (a *app) showMeetingReminder(item domain.WorkItem) {
	if a.keyMissing {
		return
	}
	a.meetingQueue = append(a.meetingQueue, item)
	a.refresh()
}

func (a *app) noticeQueue(items []domain.WorkItem, now time.Time) []domain.WorkItem {
	for id, until := range a.previewed {
		if !now.Before(until) {
			delete(a.previewed, id)
		}
	}
	q := append([]domain.WorkItem{}, a.meetingQueue...)
	for _, i := range items {
		if until, ok := a.previewed[i.ID]; ok && until.Equal(i.DueAt) && now.Before(until) {
			continue
		}
		q = append(q, i)
	}
	return q
}

func (a *app) nextNotice(now time.Time) noticeKey {
	if a.testTitle != "" {
		return noticeKey{title: a.testTitle, test: true}
	}
	if len(a.pending) == 0 {
		return noticeKey{}
	}
	i := a.pending[0]
	return noticeKey{id: i.ID, due: i.DueAt, remind: i.RemindAt, snooze: i.SnoozedUntil, title: i.Title, note: i.Note, pre: now.Before(i.DueAt)}
}

func (a *app) presentNotice(now time.Time) {
	a.main.KillTimer(presentationTimer)
	key := a.nextNotice(now)
	if a.keyMissing || key == (noticeKey{}) || a.locked || a.restoring || platform.Presenting() {
		a.main.KillTimer(noticeTimer)
		a.visibleNotice = noticeKey{}
		a.popup.ShowWindow(co.SW_HIDE)
		if !a.keyMissing && key != (noticeKey{}) && !a.locked {
			a.main.SetTimer(presentationTimer, 15000)
		}
		return
	}
	if a.visibleNotice != key {
		a.visibleNotice = key
		a.noticeUntil = now.Add(noticeDuration)
		a.fail(a.main.SetTimer(noticeTimer, int(noticeDuration/time.Millisecond)))
	}
	a.popup.InvalidateRect(nil, false)
	if !a.popup.IsWindowVisible() {
		a.fail(a.place(true))
		a.popup.ShowWindow(co.SW_SHOWNOACTIVATE)
	}
}

func (a *app) expireNotice(now time.Time) {
	if a.visibleNotice == (noticeKey{}) {
		return
	}
	if left := a.noticeUntil.Sub(now); left > 0 {
		a.fail(a.main.SetTimer(noticeTimer, max(1, int(left/time.Millisecond))))
		return
	}
	a.closeNotice(now)
}

// A reminder never adds an entry to the work journal. Server signals retain
// their two explicit responses; letting one time out sends neither response.
func (a *app) closeNotice(now time.Time) {
	key := a.visibleNotice
	if a.keyMissing || key == (noticeKey{}) || a.locked || a.restoring {
		return
	}
	a.visibleNotice = noticeKey{}
	a.main.KillTimer(noticeTimer)
	a.popup.ShowWindow(co.SW_HIDE)
	switch {
	case key.test:
		a.testTitle = ""
	case len(a.pending) == 0:
	case key.id == 0 && len(a.meetingQueue) > 0:
		a.meetingQueue = a.meetingQueue[1:]
	case key.pre:
		if a.previewed == nil {
			a.previewed = make(map[int64]time.Time)
		}
		a.previewed[key.id] = key.due
	default:
		if err := a.store.NoticeShown(a.pending[0], now); err != nil {
			a.warn(step("알림 표시 기록을 저장하지 못했습니다.", err))
		} else {
			a.triggerSync()
		}
	}
	a.refresh()
}

func (a *app) clickNotice(x, y int) {
	if a.keyMissing || a.visibleNotice == (noticeKey{}) || a.locked || a.restoring {
		return
	}
	if x >= popupW-46 && y <= 46 {
		a.closeNotice(time.Now())
		return
	}
	if a.testTitle == "" && len(a.pending) > 0 && a.pending[0].Kind == domain.KindSignal && y >= 104 && y < 137 {
		switch {
		case x >= popupBtnX && x < popupBtnX+100:
			a.complete(a.pending[0])
		case x >= popupBtnX+popupStep && x < popupBtnX+popupStep+100:
			a.dismiss(a.pending[0])
		}
	}
}

func (a *app) paintAlarm(c canvas, width, height int) {
	when := time.Now()
	title, meta, kind, accent := a.testTitle, "알림 미리보기", "테스트", 0x85c5ff
	signal := false
	if title == "" {
		if len(a.pending) == 0 {
			return
		}
		item := a.pending[0]
		title, meta, when = item.Title, strings.Join(strings.Fields(item.Note), " "), item.DueAt
		kind = "업무 알림"
		switch {
		case item.ID == 0:
			kind, accent = "회의록", 0x62e1c8
		case item.Kind == domain.KindSignal:
			kind, signal = "받은 알림", true
		case time.Now().Before(when):
			kind, accent = "사전 알림", 0xffcd78
		case item.Kind == domain.Routine:
			kind = "반복 알림"
		}
	}
	const panel = 130
	c.box(0, 0, width, height, cardLine)
	c.box(1, 1, width-2, height-2, white)
	c.box(0, 0, panel, height, 0x122a46)
	c.box(0, 0, 4, height, accent)
	c.text(4, 20, panel-4, 26, fontBodyBold, accent, kind, co.DT_CENTER)
	c.text(4, 45, panel-4, 54, fontSpec{tenths: 243, bold: true}, white, when.Format("15:04"), co.DT_CENTER)
	c.text(4, 103, panel-4, 24, fontBody, navInk, when.Format("1월 2일"), co.DT_CENTER)
	c.text(width-43, 6, 36, 32, fontNav, muted, "\ue711", co.DT_CENTER)
	x, w := popupBtnX, width-popupBtnX-15
	font := fontSpec{tenths: 126, bold: true}
	y := 19
	if !signal && meta == "" {
		y = 36
	}
	if c.measure(font, title) > w-29 {
		font.tenths = 114
		c.text(x, y, w-29, 47, font, ink, title, co.DT_WORDBREAK|co.DT_END_ELLIPSIS)
	} else {
		c.text(x, y+3, w-29, 34, font, ink, title, 0)
	}
	if meta != "" {
		c.text(x, 68, w, 25, fontBody, muted, meta, 0)
	}
	if signal {
		for i, label := range []string{"완료", "무시"} {
			x := popupBtnX + i*popupStep
			c.round(x, 104, 100, 32, 6, inputLine, white)
			c.text(x, 104, 100, 32, fontBody, body, label, co.DT_CENTER)
		}
	} else {
		c.box(x, 103, w, 1, line)
		c.text(x, 111, w, 28, fontCaption, muted, "15초 후 닫힘", 0)
	}
	if len(a.pending) > 1 && a.testTitle == "" {
		c.text(width-70, 111, 55, 28, fontBodyBold, blue, fmt.Sprintf("+%d", len(a.pending)-1), co.DT_RIGHT)
	}
}
