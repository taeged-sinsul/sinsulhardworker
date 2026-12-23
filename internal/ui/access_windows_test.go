package ui

import (
	"testing"
	"time"

	"sinsulhardworker/internal/domain"
	platform "sinsulhardworker/internal/platform/windows"
)

func TestAIKeyGate(t *testing.T) {
	store, s, dir := setupReport(t)
	creds := platform.Credentials{Store: store}
	s.AIProvider = "openai"
	check(t, creds.Save("gemini_api_key", []byte("isolated-alternate")))
	if HasAIKey(store, s) {
		t.Fatal("wrong provider enabled work")
	}
	check(t, store.SaveSecret(platform.OpenAIKey, []byte("unreadable")))
	if HasAIKey(store, s) {
		t.Fatal("unreadable key enabled work")
	}
	check(t, creds.Save(platform.OpenAIKey, []byte("   ")))
	if HasAIKey(store, s) {
		t.Fatal("empty key enabled work")
	}
	check(t, creds.Delete(platform.OpenAIKey))
	a := headlessApp(t, store, s, dir, true)
	a.keyMissing = !HasAIKey(store, s)
	a.navigate(0)
	if a.tab != settingsTab || a.pages[settingsTab].active != groupAI {
		t.Fatal("expected key registration")
	}
	for i := 0; i < settingsTab; i++ {
		if a.activeNavAt(20, navTop+navH*i+1) != -1 {
			t.Fatal("active when locked", i)
		}
		a.navigate(i)
		if a.tab != settingsTab || a.pages[i] != nil {
			t.Fatal("navigation bypass", i)
		}
	}
	a.startReport(true)
	if a.busy {
		t.Fatal("generation started without key")
	}
	check(t, creds.Save(platform.OpenAIKey, []byte("isolated-test")))
	a.refreshKeyAccess()
	a.navigate(0)
	if a.keyMissing || a.tab != 0 {
		t.Fatal("usable key failed to unlock")
	}
	a.popup = a.main // hidden window, needed by the native timer controls
	a.startReminders()
	defer a.stopReminders()
	if a.scheduler == nil {
		t.Fatal("scheduler did not start")
	}
	a.meetingWatch.timer = time.NewTimer(time.Hour)
	a.pending = []domain.WorkItem{{Title: "queued"}}
	a.meetingQueue = a.pending
	a.testTitle = "preview"
	a.visibleNotice = noticeKey{title: "visible"}
	check(t, creds.Delete(platform.OpenAIKey))
	a.refreshKeyAccess()
	a.showMeetingReminder(domain.WorkItem{Title: "arrived late"})
	a.reconcile()
	if !a.keyMissing || a.tab != settingsTab || a.scheduler != nil || a.meetingWatch.timer != nil ||
		a.visibleNotice != (noticeKey{}) || len(a.pending)+len(a.meetingQueue) != 0 || a.testTitle != "" {
		t.Fatal("notification or task survived key removal")
	}
	a.settings.AIProvider = "gemini"
	a.refreshKeyAccess()
	if a.keyMissing || a.scheduler == nil {
		t.Fatal("did not resume with selected key")
	}
}
