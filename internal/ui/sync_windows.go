package ui

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/rodrigocfd/windigo/co"
	"sinsulhardworker/internal/domain"
	syncengine "sinsulhardworker/internal/sync"
)

func (a *app) initSync() {
	if a.Engine == nil || a.Isolated {
		return
	}
	a.Engine.OnStatus = func(s domain.SyncStatus) {
		a.post(func() {
			loginChanged := a.syncStatus.LoggedIn != s.LoggedIn
			a.syncStatus = s
			a.refreshSync()
			if loginChanged && a.settings.FlowMode == domain.FlowPocketBase {
				a.pollMeetings()
			}
		})
	}
	a.Engine.OnFlowUpdated = func() { a.post(a.flowUpdated) }
	a.Engine.OnSignals = func() { a.post(a.reconcile) }
	a.Engine.OnReports = func(v syncengine.ReportProgress) { a.post(func() { a.reportsProgress(v) }) }
	a.Engine.OnData = func() { a.post(func() { a.reloadSyncData(false) }) }
	a.syncStatus = a.Engine.Status()
	a.syncStatus.LoggedIn = a.Engine.LoggedIn()
	if a.settings.SyncEnabled && a.syncStatus.LoggedIn {
		a.Engine.Start(a.ctx)
	}
}

// flowRefreshGap coalesces bursts of Flow SSE updates into one reload.
const flowRefreshGap = 2 * time.Second

// flowUpdated runs on the UI thread for each Flow SSE update. Updates within
// flowRefreshGap of the last reload collapse into one trailing reload, and a
// reload that arrives while a Flow request is in flight is deferred by the
// page's pending flag instead of starting another request.
func (a *app) flowUpdated() {
	if a.keyMissing || a.flowRefreshQueued {
		return
	}
	if wait := flowRefreshGap - time.Since(a.flowRefreshAt); wait > 0 {
		a.flowRefreshQueued = true
		time.AfterFunc(wait, func() {
			a.post(func() {
				a.flowRefreshQueued = false
				a.flowUpdated()
			})
		})
		return
	}
	if a.settings.FlowMode == domain.FlowPocketBase && a.meetingWatch.rule.Enabled && time.Since(a.flowRefreshAt) >= flowRefreshGap {
		a.flowRefreshAt = time.Now()
		a.pollMeetings()
	}
	p := a.pages[flowTab]
	if a.tab != flowTab || a.settings.FlowMode != domain.FlowPocketBase || p == nil || p.refresh == nil {
		return
	}
	a.flowRefreshAt = time.Now()
	p.refresh()
}

func (a *app) refreshSync() {
	if p := a.pages[flowTab]; p != nil && a.settings.FlowMode == domain.FlowPocketBase && p.pbLoggedIn != a.syncStatus.LoggedIn {
		a.discard(flowTab)
		if a.tab == flowTab {
			a.navigate(flowTab)
		}
	}
	if p := a.pages[settingsTab]; p != nil && p.refresh != nil {
		p.refresh()
	}
	a.main.InvalidateRect(nil, false)
}

// reportsProgress shows saved files arriving after a login or full restore: a
// spinning toast and the footer count the downloads until they finish.
func (a *app) reportsProgress(v syncengine.ReportProgress) {
	shown := a.statusTone == toneBusy && a.status == reportsProgressText(a.reports)
	first := a.reports.Total == 0
	a.reports = v
	if !v.Finished {
		// Another message replaces the toast; the footer keeps counting.
		if first || shown {
			a.progress(reportsProgressText(v))
		}
		a.main.InvalidateRect(nil, false)
		return
	}
	a.reports = syncengine.ReportProgress{}
	for _, tab := range []int{0, historyTab} {
		if p := a.pages[tab]; p != nil && a.tab == tab && p.refresh != nil {
			p.refresh()
		}
	}
	a.main.InvalidateRect(nil, false)
	switch {
	case v.Failed:
		a.caution(ko(fmt.Sprintf(reportsInterrupted, v.Restored)))
	case v.Restored > 0:
		a.success(fmt.Sprintf(reportsRestored, v.Restored))
	case shown:
		a.message(reportsNone)
	}
}

func reportsProgressText(v syncengine.ReportProgress) string {
	return fmt.Sprintf(reportsLoading, v.Done, v.Total)
}

func (a *app) triggerSync() {
	if a.Engine == nil {
		return
	}
	a.syncStatus.PendingCount, _ = a.store.PendingOutboxCount()
	a.refreshSync()
	a.Engine.Trigger()
}

func syncTime(raw, layout string) string {
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.Local().Format(layout)
	}
	return "기록 없음"
}

// syncLabel is the sync state in words. Its color is syncState's dot.
func (a *app) syncLabel() string {
	_, label := a.syncState()
	return label
}

// syncState returns the dot color and label of the sync state.
func (a *app) syncState() (int, string) {
	s := a.syncStatus
	switch {
	case a.reports.Total > 0:
		return blue, fmt.Sprintf("일지 받는 중 %d/%d", a.reports.Done, a.reports.Total)
	case s.Syncing:
		return blue, "동기화 진행 중"
	case !s.LoggedIn && s.LastError == syncengine.ErrAuthNeeded.Error():
		return amber, "다시 로그인 필요"
	case !s.LoggedIn:
		return faint, "로컬 모드"
	case s.LastError == syncengine.ErrOffline.Error():
		return amber, "동기화 오프라인"
	case s.LastError != "":
		return red, "동기화 오류"
	case s.PendingCount > 0:
		return amber, fmt.Sprintf("동기화 대기 %d건", s.PendingCount)
	case !a.settings.SyncEnabled:
		return faint, "자동 동기화 꺼짐"
	case s.LastSyncAt == "":
		return faint, "동기화 대기 중"
	default:
		return okInk, "동기화 완료 " + syncTime(s.LastSyncAt, "15:04")
	}
}

func (a *app) reloadSyncData(rebuild bool) {
	v, err := a.store.Settings()
	if err != nil {
		a.fault(step("설정을 불러오지 못했습니다.", err))
		return
	}
	// Report output and template paths always resolve inside the data folder.
	domain.PathsFor(a.DataDir).ApplySettings(&v)
	a.settings = v
	a.refreshKeyAccess()
	if !a.dirty && a.note != nil {
		// Leave the caret and undo history intact for echoes of local notes.
		n, err := a.store.DailyNote(a.day.Format(time.DateOnly))
		if (err == nil || errors.Is(err, sql.ErrNoRows)) && a.note.text() != n.RawText {
			a.switchDay(a.day)
		}
	}
	if rebuild {
		a.discard(settingsTab)
		if a.tab == settingsTab {
			a.navigateGroup(settingsTab, groupSync)
		}
	} else if p := a.pages[settingsTab]; p != nil && p.refreshSettings != nil {
		p.refreshSettings()
	}
	// Hidden views refresh on navigation. Avoid resetting an active routine
	// editor on every background echo.
	if rebuild && !a.keyMissing {
		for _, p := range a.pages[:settingsTab] {
			if p != nil && p.refresh != nil && p != a.pages[flowTab] {
				p.refresh()
			}
		}
	}
	a.reconcile()
}

// settingsNotice updates the action bar chip of the settings page, if one
// exists.
func (a *app) settingsNotice(text string, t tone) {
	if p := a.pages[settingsTab]; p != nil && p.notice != nil && !p.hasUnsavedChanges() {
		p.setChip(p.notice, text, t)
	}
}

// All operations read controls before starting a worker. background posts the
// completion to the window queue, including when the user has changed tabs.
func (a *app) syncAction(progress, success string, reload bool, work func(context.Context) error) {
	a.syncActionThen(progress, success, reload, work, nil)
}

// syncActionThen is syncAction with a hook that runs on the UI thread when
// work finishes, with its error or nil. When done returns true it has
// reported the outcome itself.
func (a *app) syncActionThen(progress, success string, reload bool, work func(context.Context) error, done func(error) bool) {
	if a.Engine == nil || a.syncBusy {
		return
	}
	// Login and full restore reset the form. Manual sync, like background
	// sync, must preserve unsaved edits.
	rebuild := !a.syncStatus.LoggedIn || a.restoring
	a.syncBusy = true
	a.refreshSync()
	a.progress(progress)
	a.background(func() func() {
		ctx, cancel := context.WithTimeout(a.ctx, 2*time.Minute)
		defer cancel()
		err := work(ctx)
		return func() {
			a.syncBusy = false
			if a.restoring {
				a.restoring = false
				a.main.EnableWindow(true)
			}
			if reload {
				a.syncStatus.LoggedIn = a.Engine.LoggedIn()
				if err == nil || a.syncStatus.LoggedIn {
					a.reloadSyncData(rebuild)
				}
				if a.settings.SyncEnabled && a.syncStatus.LoggedIn {
					a.Engine.Start(a.ctx)
				}
			}
			a.refreshSync()
			if done != nil && done(err) {
				return
			}
			if err != nil {
				a.warn(err)
				return
			}
			a.success(success)
		}
	})
}

// applySyncSettings pushes changed API keys and, when templates is set, newly
// imported template copies (personal, company) after a local settings save.
func (a *app) applySyncSettings(keys syncengine.KeysUpdate, templates *[2]string) {
	if a.Engine == nil || !a.syncStatus.LoggedIn {
		return
	}
	auto := a.settings.SyncEnabled
	keysChanged := keys != (syncengine.KeysUpdate{})
	if auto {
		a.Engine.Start(a.ctx)
	}
	if !keysChanged && templates == nil && auto {
		return
	}
	progress, success := "동기화 설정 적용 중…", settingsSaved
	if templates != nil {
		progress, success = "템플릿 업로드 중…", templatesSaved
	}
	// Set by the worker; background posts done to the UI thread after work returns.
	failure := keyPushFailed
	a.syncActionThen(progress, success, false, func(ctx context.Context) error {
		if !auto {
			a.Engine.Stop()
		}
		if keysChanged {
			if err := a.Engine.PushKeysUpdate(ctx, keys); err != nil {
				return step("이 PC에 저장한 API 키를 서버에 반영하지 못했습니다.", err)
			}
		}
		if templates != nil {
			if err := a.Engine.UploadLocalTemplates(ctx, templates[0], templates[1]); err != nil {
				failure = templateUploadFailed
				return step(templateUploadContext, err)
			}
		}
		return nil
	}, func(err error) bool {
		// The settings are saved locally; do not leave the "saved" notice as
		// is. A failed upload is a partial success: amber, not red.
		if err != nil {
			a.settingsNotice(failure, toneWarn)
			a.caution(err)
			return true
		}
		if templates != nil {
			a.settingsNotice(templatesSaved, toneSuccess)
		}
		return false
	})
}

const keyPushFailed = "로컬에 저장되었으나 서버 키 동기화에 실패했습니다."

func (a *app) enableSync() error {
	return a.store.UpdateSettings(func(s *domain.AppSettings) { s.SyncEnabled = true })
}

func (a *app) loginAndSync(ctx context.Context, url, user, password string) error {
	a.Engine.Stop()
	_, err := a.Engine.LoginAndSync(ctx, url, user, password)
	// Authentication may succeed even if the initial pull is interrupted.
	// Let the background worker resume that pull, but a rejected login must
	// not alter the previous sync preference.
	if err != nil && !a.Engine.LoggedIn() {
		return err
	}
	if saveErr := a.enableSync(); saveErr != nil {
		return saveErr
	}
	return err
}

func (p *page) syncPreferences(personal, company *control) (server, email, archive *control) {
	logged := func() bool { return p.syncStatus.LoggedIn }
	// Login changes the account and reloads the form. Keep edits on other
	// tabs intact until the user saves or cancels them.
	unsaved := func() bool {
		form := p.form()
		form.PocketBaseURL, form.PocketBaseEmail = p.settings.PocketBaseURL, p.settings.PocketBaseEmail
		if unsavedSettings(form, p.settings, aiProviderIDs()) {
			p.warn(ko("다른 설정을 먼저 저장하거나 취소해 주세요."))
			return true
		}
		return false
	}
	var password, login, health, logout, now, upload, backup, restore *control
	p.when(func() bool { return !logged() }, func() {
		p.card(cardX, cardTop, cardW, 258)
		p.cardHead(cardX, cardTop, cardW, "PocketBase", "로그인하면 자동 동기화 · 로그아웃 시 이 PC에만 저장", syncScopeTip)
		p.label(labelX, 162, 124, "서버 주소")
		server = p.edit(fieldX, 162, 716, fieldH, p.settings.PocketBaseURL).cue(domain.DefaultPocketBaseURL)
		p.label(labelX, 162+validationStep, 124, "이메일")
		email = p.edit(fieldX, 162+validationStep, 716, fieldH, p.settings.PocketBaseEmail).cue(cueEmail)
		p.label(labelX, 162+2*validationStep, 124, "비밀번호")
		password = p.edit(fieldX, 162+2*validationStep, 716, fieldH, "", co.ES_PASSWORD).cue("저장되지 않습니다")
		login = p.button(fieldX, 324, 152, "로그인 및 동기화", true, func() {
			url, user, secret := server.value(), email.value(), password.text()
			if url == "" || user == "" || secret == "" {
				p.warn(ko("서버 주소, 이메일, 비밀번호를 입력해 주세요."))
				return
			}
			if unsaved() {
				return
			}
			password.set("")
			p.syncAction("로그인 중…", "동기화를 완료했습니다.", true, func(ctx context.Context) error {
				return p.loginAndSync(ctx, url, user, secret)
			})
		})
		health = p.button(fieldX+160, 324, 108, "연결 확인", false, func() {
			url := server.value()
			if url == "" {
				p.warn(ko("서버 주소를 입력해 주세요."))
				return
			}
			p.syncAction("연결 확인 중…", "서버에 연결할 수 있습니다.", false, func(ctx context.Context) error { return p.Remote.Health(ctx, url) })
		})
		submitWith(login, email, password)
	})

	p.when(logged, func() {
		p.card(cardX, cardTop, cardW, 124)
		p.cardHead(cardX, cardTop, cardW, "PocketBase", "", syncScopeTip)
		p.dynamic(labelX, 160, 600, 26, fontBodyBold, ink, 0, func() string { return p.settings.PocketBaseEmail })
		p.dynamic(labelX, 188, 600, 26, fontCaption, muted, 0, func() string { return p.settings.PocketBaseURL })
		p.right(func() {
			logout = p.danger(1012, 168, 104, "로그아웃", func() {
				password.set("")
				p.syncAction("로그아웃 중…", "이 PC에만 저장합니다.", false, func(context.Context) error { return p.Engine.Logout() })
			})
		})

		y := cardTop + 124 + cardGap
		p.card(cardX, y, cardW, 190)
		p.cardHead(cardX, y, cardW, "동기화 및 백업", "", "")
		p.dynamic(labelX, y+42, 620, fieldH, fontBody, labelInk, 0, func() string {
			if p.syncStatus.LastError == syncengine.ErrPayloadTooLarge.Error() {
				return FriendlyErrorKO("", syncengine.ErrPayloadTooLarge)
			}
			return p.syncLabel()
		})
		p.dynamic(804, y+42, 312, fieldH, fontCaption, muted, co.DT_RIGHT, func() string {
			return "최근 동기화  " + syncTime(p.syncStatus.LastSyncAt, "2006.01.02 15:04")
		})
		p.left(func() {
			archive = p.check(labelX, y+82, 412, "일지 저장 시 S3에 업로드", p.settings.AutoUploadS3)
		})
		p.dynamic(804, y+82, 312, fieldH, fontCaption, muted, co.DT_RIGHT, func() string { return "S3  " + p.settings.S3Bucket })
		now = p.button(labelX, y+136, 136, "지금 동기화", false, func() {
			resume := !p.settings.SyncEnabled
			p.syncAction("동기화 중…", "동기화를 완료했습니다.", true, func(ctx context.Context) error {
				if resume {
					if err := p.enableSync(); err != nil {
						return err
					}
				}
				_, err := p.Engine.SyncNow(ctx)
				return err
			})
		})
		upload = p.button(412, y+136, 128, "템플릿 업로드", false, func() {
			md, xlsx := personal.value(), company.value()
			if md == "" && xlsx == "" {
				p.warn(ko("업로드할 템플릿을 선택해 주세요."))
				return
			}
			p.syncAction("템플릿 업로드 중…", "템플릿을 서버에 반영했습니다.", false, func(ctx context.Context) error { return p.Engine.UploadLocalTemplates(ctx, md, xlsx) })
		})
		backup = p.button(548, y+136, 136, "DB 백업 업로드", false, func() {
			p.syncAction("백업 업로드 중…", "백업을 서버에 저장했습니다.", false, func(ctx context.Context) error {
				return p.Engine.UploadDBBackup(ctx, domain.PathsFor(p.DataDir).BackupsDir())
			})
		})
		p.right(func() {
			restore = p.danger(932, y+136, 184, "서버에서 전체 복구", func() {
				if unsaved() || !p.confirm("이 PC의 업무 기록을 서버 데이터로 교체합니다. 동기화하지 않은 변경 내용은 사라집니다. 전체 복구를 진행할까요?") || !p.flush() || p.syncBusy {
					return
				}
				p.restoring = true
				p.main.EnableWindow(false)
				p.syncAction("서버에서 복구 중…", "복구를 완료했습니다.", true, func(ctx context.Context) error {
					p.Engine.Stop()
					_, err := p.Engine.RestoreAll(ctx)
					return err
				})
			})
		})
	})

	lastLogin := logged()
	p.refresh = func() {
		ready := p.Engine != nil && !p.syncBusy
		if logged() != lastLogin {
			lastLogin = logged()
			p.reshow()
		}
		health.EnableWindow(ready && !logged() && p.Remote != nil)
		for _, c := range []*control{login, server, email, password} {
			c.EnableWindow(ready && !logged())
		}
		restore.EnableWindow(ready && logged() && !p.keyMissing && p.activeUpdate == nil)
		if p.settings.SyncEnabled {
			now.set("지금 동기화")
		} else {
			// A session saved with background sync off needs an explicit opt-in.
			now.set("자동 동기화 시작")
		}
		for _, c := range []*control{logout, now} {
			c.EnableWindow(ready && logged())
		}
		for _, c := range []*control{upload, backup, archive} {
			c.EnableWindow(ready && logged() && !p.keyMissing)
		}
	}
	return
}
