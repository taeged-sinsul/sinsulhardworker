package ui

import (
	"strings"
	"testing"

	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/store/sqlite"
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

func TestManualUpdateCheckKeepsRepository(t *testing.T) {
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	settings, err := db.Settings()
	if err != nil || settings.UpdateRepository != domain.DefaultUpdateRepository {
		t.Fatal(settings.UpdateRepository, err)
	}
	a := &app{store: db, settings: settings}
	a.Isolated = true // update() returns before any network or UI work
	stored := func() string {
		t.Helper()
		v, err := db.Settings()
		if err != nil {
			t.Fatal(err)
		}
		return v.UpdateRepository
	}
	a.checkUpdate(" owner/fork ", false)
	if a.settings.UpdateRepository != "owner/fork" || stored() != "owner/fork" {
		t.Fatal("typed repository not persisted:", a.settings.UpdateRepository, stored())
	}
	a.checkUpdate("", false)
	if a.settings.UpdateRepository != domain.DefaultUpdateRepository || stored() != domain.DefaultUpdateRepository {
		t.Fatal("cleared repository did not fall back:", a.settings.UpdateRepository, stored())
	}
}

func TestSyncLabelDistinguishesNetworkErrors(t *testing.T) {
	a := app{syncStatus: domain.SyncStatus{LoggedIn: true}}
	for _, err := range []string{syncengine.ErrConflict.Error(), syncengine.ErrPayloadTooLarge.Error(), "PocketBase sync failed"} {
		a.syncStatus.LastError = err
		if dot, got := a.syncState(); got != "동기화 오류" || dot != red || a.syncLabel() != got {
			t.Fatal(got)
		}
	}
	a.syncStatus.LastError = syncengine.ErrOffline.Error()
	if dot, got := a.syncState(); got != "동기화 오프라인" || dot != amber {
		t.Fatal(got)
	}
	// The footer paints the state as a dot, so labels carry no glyphs.
	for _, s := range []domain.SyncStatus{
		{Syncing: true}, {LastError: syncengine.ErrAuthNeeded.Error()}, {},
		{LoggedIn: true, PendingCount: 3}, {LoggedIn: true}, {LoggedIn: true, LastSyncAt: "2026-12-18T09:30:00Z"},
	} {
		a.syncStatus = s
		label := a.syncLabel()
		assertKorean(t, label)
		if strings.ContainsAny(label, "●○◐") {
			t.Fatal("glyph in sync label", label)
		}
	}
	a.syncStatus, a.settings.SyncEnabled = domain.SyncStatus{LoggedIn: true, LastSyncAt: "2026-12-18T09:30:00Z"}, true
	if dot, got := a.syncState(); dot != okInk || !strings.HasPrefix(got, "동기화 완료 ") {
		t.Fatal(got)
	}
}
