package ui

import (
	"context"
	"time"

	"sinsulhardworker/internal/domain"
)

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
				a.fault(step("알림 처리 결과를 기록하지 못했습니다.", err))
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

	a.reconcile()
	a.triggerSync()
}

func (a *app) reconcile() {
	if a.keyMissing || a.scheduler == nil {
		return
	}
	if err := a.scheduler.Reconcile(time.Now()); err != nil {
		a.fault(step("알림 일정을 갱신하지 못했습니다.", err))
	}
	a.refresh()
}

func (a *app) refresh() {
	if a.keyMissing {
		return
	}
	now := time.Now()
	if date := now.Format(time.DateOnly); date != a.today {
		if a.day.Format(time.DateOnly) == a.today {
			a.switchDay(now)
		}
		a.today = date
		a.background(func() func() {
			err := a.store.BackupDaily(domain.PathsFor(a.DataDir).BackupsDir(), 7)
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
	a.pending = a.noticeQueue(items, now)
	if a.trayAdded {
		if err = a.tray(modifyIcon); err != nil {
			a.fault(err)
		}
	}
	if p := a.pages[a.tab]; p != nil && p.refresh != nil && (a.tab == 0 || a.tab == 2 || a.tab == historyTab || a.tab == linksTab) {
		p.refresh()
	}
	a.main.InvalidateRect(nil, false)
	a.presentNotice(now)
}
