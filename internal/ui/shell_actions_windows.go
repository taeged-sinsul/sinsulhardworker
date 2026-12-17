package ui

import (
	"context"
	"path/filepath"
	"time"

	"github.com/rodrigocfd/windigo/co"

	"sinsulhardworker/internal/domain"
	platform "sinsulhardworker/internal/platform/windows"
)

func (a *app) action(index int) {
	if a.restoring {
		return
	}
	if a.testTitle != "" {
		a.testTitle = ""
		a.refresh()
		return
	}
	item := a.pending[a.popupIndex]
	switch index {
	case 0:
		a.complete(item)
	case 1, 2:
		a.mutated(a.store.Snooze(item.ID, time.Now().Add([]time.Duration{0, 10, 30}[index]*time.Minute)))
	case 4:
		a.dismiss(item)
	case 3:
		a.opened = item.ID
		a.popup.ShowWindow(co.SW_HIDE)
		day := time.Now()
		if item.ReceivedAt.After(day) {
			day = item.ReceivedAt
		}
		a.switchDay(day)
		a.navigate(0)
		a.open()
	}
}

func (a *app) complete(i domain.WorkItem) {
	err := a.store.Complete(i.ID, time.Now(), i.Note)
	a.mutated(err)
	if err == nil && i.Kind == domain.KindSignal {
		a.finishSignal(i, "done")
	}
}

func (a *app) dismiss(i domain.WorkItem) {
	if i.Kind != domain.KindSignal {
		return
	}
	err := a.store.Skip(i.ID)
	a.mutated(err)
	if err == nil {
		a.finishSignal(i, "dismissed")
	}
}

func (a *app) finishSignal(i domain.WorkItem, status string) {
	a.background(func() func() {
		ctx, cancel := context.WithTimeout(a.ctx, 30*time.Second)
		defer cancel()
		log := domain.ActivityLog{Category: "signal", Action: status, Title: i.Title, Status: "ok"}
		var err error
		if a.Engine != nil {
			err = a.Engine.AckSignal(ctx, i.SignalID, status)
			if err != nil {
				log.Status = "warn"
			}
			if logErr := a.Engine.RecordActivity(ctx, log); err == nil {
				err = logErr
			}
		} else {
			err = a.store.SetSignalStatus(i.SignalID, status)
			if err == nil {
				err = a.store.AppendActivityLog(log)
			}
		}
		return func() {
			if err != nil {
				a.message(friendlyErrorKO("시그널 처리 결과를 기록하지 못했습니다.", err))
			}
			if a.tab == linksTab {
				a.pages[linksTab].refresh()
			}
		}
	})
}

func (a *app) mutated(err error) {
	if err != nil {
		a.fault(step("업무를 저장하지 못했습니다.", err))
		return
	}
	a.opened = 0
	a.reconcile()
	a.triggerSync()
}

func (a *app) reconcile() {
	if a.scheduler == nil {
		return
	}
	if err := a.scheduler.Reconcile(time.Now()); err != nil {
		a.fault(step("알림 일정을 갱신하지 못했습니다.", err))
	}
	a.refresh()
}

func (a *app) refresh() {
	now := time.Now()
	if date := now.Format(time.DateOnly); date != a.today {
		if a.day.Format(time.DateOnly) == a.today {
			a.switchDay(now)
		}
		a.today = date
		a.background(func() func() {
			err := a.store.BackupDaily(filepath.Join(a.DataDir, "backups"), 7)
			return func() {
				if err != nil {
					a.fault(step("로컬 백업을 만들지 못했습니다.", err))
				}
			}
		})
	}
	items, err := a.store.Pending(now)
	if err != nil {
		a.fault(step("알림 목록을 불러오지 못했습니다.", err))
		return
	}
	// Keep an opened item selected in Today without masking other alarms.
	if a.opened != 0 {
		for j, i := range items {
			if i.ID == a.opened {
				items = append(items[:j], items[j+1:]...)
				break
			}
		}
	}
	a.popupIndex = 0
	a.pending = items
	a.overdue = false
	for _, i := range items {
		if a.settings.AlarmEscalateMinutes > 0 && !now.Before(i.DueAt.Add(time.Duration(a.settings.AlarmEscalateMinutes)*time.Minute)) {
			a.overdue = true
		}
	}
	if a.trayAdded {
		if err = a.tray(modifyIcon); err != nil {
			a.fault(err)
		}
	}
	if p := a.pages[a.tab]; p != nil && p.refresh != nil && (a.tab == 0 || a.tab == 2 || a.tab == historyTab || a.tab == linksTab) {
		p.refresh()
	}
	a.main.InvalidateRect(nil, false)
	a.main.KillTimer(presentationTimer)

	if (a.testTitle == "" && len(items) == 0) || a.locked {
		a.popup.ShowWindow(co.SW_HIDE)
		return
	}
	if platform.Presenting() {
		a.popup.ShowWindow(co.SW_HIDE)
		a.main.SetTimer(presentationTimer, 30000)
		return
	}
	a.popup.InvalidateRect(nil, false)
	if !a.popup.IsWindowVisible() {
		a.fail(a.place(true))
		a.popup.ShowWindow(co.SW_SHOWNOACTIVATE)
	}
}
