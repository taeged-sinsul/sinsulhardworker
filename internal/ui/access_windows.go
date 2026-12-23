package ui

import (
	"bytes"

	"github.com/rodrigocfd/windigo/co"

	"sinsulhardworker/internal/alarm"
	"sinsulhardworker/internal/domain"
	platform "sinsulhardworker/internal/platform/windows"
	"sinsulhardworker/internal/store/sqlite"
)

// HasAIKey checks local availability, not network reachability. Never send a
// probe, and never fall through to a provider the user did not select.
func HasAIKey(s *sqlite.Store, settings domain.AppSettings) bool {
	for _, provider := range aiProviders {
		if provider.id != settings.AIProvider {
			continue
		}
		b, err := (platform.Credentials{Store: s}).Load(provider.key)
		defer clear(b)
		return err == nil && len(bytes.TrimSpace(b)) > 0
	}
	return false
}

func (a *app) activeNavAt(x, y int) int {
	i := navAt(x, y)
	if a.keyMissing && i != settingsTab {
		return -1
	}
	return i
}

func (p *page) ownsControl(c *control) bool {
	if c == nil {
		return false
	}
	for _, ctl := range p.controls {
		if ctl == c {
			return true
		}
	}
	return false
}

func (a *app) startReminders() {
	if a.scheduler != nil || a.keyMissing || a.popup == 0 {
		return
	}
	a.scheduler = alarm.New(a.store, windowClock{a}, 0, alarm.Callbacks{
		Error: func(err error) { a.fault(step("알림 갱신 실패", err)) },
	})
	a.startMeetingWatch()
	a.reconcileExports()
}

func (a *app) stopReminders() {
	if a.scheduler != nil {
		a.scheduler.Stop()
		a.scheduler = nil
	}
	if t := a.meetingWatch.timer; t != nil {
		t.Stop()
		a.meetingWatch.timer = nil
	}
	a.pending, a.meetingQueue, a.previewed = nil, nil, nil
	a.visibleNotice = noticeKey{}
	a.testTitle = ""
	if a.main != 0 {
		a.main.KillTimer(presentationTimer)
		a.main.KillTimer(noticeTimer)
	}
	if a.popup != 0 {
		a.popup.ShowWindow(co.SW_HIDE)
	}
	if a.trayAdded {
		a.tray(modifyIcon)
	}
}

// Re-evaluate after local settings changes and PocketBase key restores. Keep
// login and settings available, even if the active provider's key is missing.
func (a *app) refreshKeyAccess() {
	missing := !HasAIKey(a.store, a.settings)
	if missing == a.keyMissing {
		return
	}
	a.keyEpoch++
	a.keyMissing = missing
	if missing {
		a.stopReminders()
		if a.tab != settingsTab {
			a.openSettings(groupAI)
		}
	} else {
		a.startReminders()
		a.reconcile()
	}
	if p := a.pages[settingsTab]; p != nil && p.refresh != nil {
		p.refresh()
	}
	a.main.InvalidateRect(nil, false)
}
