package ui

import (
	"testing"

	"sinsulhardworker/internal/domain"
	syncengine "sinsulhardworker/internal/sync"
)

func TestSettingsSaveMergesPullBeforeNotification(t *testing.T) {
	shown := domain.Defaults()
	next, current := shown, shown
	next.AuthorName = "my edit"
	current.AuthorName, current.HireDate = "remote", "2022-12-03"
	current.PersonalTemplatePath, current.CompanyTemplatePath = "new.md", "new.xlsx"
	current.AIProvider, current.AIModel = "gemini", domain.ModelForProvider("gemini")
	current.DayCountMode, current.CompanyTodayColDMode = "business", "status"
	current.AlarmEscalateMinutes = 15
	mergeSyncedSettings(&next, shown, current)
	current.AuthorName = "my edit"
	if next != current {
		t.Fatal("stale form overwrote a synced setting or discarded an edit")
	}
}

func TestSyncLabelDistinguishesNetworkErrors(t *testing.T) {
	a := app{syncStatus: domain.SyncStatus{LoggedIn: true}}
	for _, err := range []string{syncengine.ErrConflict.Error(), syncengine.ErrPayloadTooLarge.Error(), "PocketBase sync failed"} {
		a.syncStatus.LastError = err
		if got := a.syncLabel(); got != "동기화 ● 오류" {
			t.Fatal(got)
		}
	}
	a.syncStatus.LastError = syncengine.ErrOffline.Error()
	if got := a.syncLabel(); got != "동기화 ○ 오프라인" {
		t.Fatal(got)
	}
}
