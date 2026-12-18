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
		a.post(func() { a.syncStatus = s; a.refreshSync() })
	}
	a.Engine.OnFlowUpdated = func() { a.post(a.flowUpdated) }
	a.Engine.OnSignals = func() { a.post(a.reconcile) }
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
	if a.flowRefreshQueued {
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
			a.navigateGroup(settingsTab, 4)
		}
	} else if p := a.pages[settingsTab]; p != nil && p.refreshSettings != nil {
		p.refreshSettings()
	}
	// Hidden views refresh on navigation. Avoid resetting an active routine
	// editor on every background echo.
	if rebuild {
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

func (p *page) syncPreferences(personal, company *control) (server, email, auto, bucket, archive *control) {
	// 계정: connection pill, server, email, password and account actions.
	p.card(248, 116, 888, 258)
	p.title(268, 130, 300, "PocketBase 계정")
	p.pillArt(668, 129, 448, true, func() string {
		switch {
		case p.Engine == nil:
			return "테스트 환경 · 서버 연결 꺼짐"
		case p.syncStatus.LoggedIn:
			return "연결됨 · " + p.syncStatus.Email
		default:
			return "로그인 안 됨"
		}
	}, func() tone {
		if p.Engine != nil && p.syncStatus.LoggedIn {
			return toneSuccess
		}
		return toneNone
	})
	p.label(labelX, 162, 124, "서버 주소")
	server = p.edit(fieldX, 162, 716, fieldH, p.settings.PocketBaseURL).cue(domain.DefaultPocketBaseURL)
	p.label(labelX, 162+validationStep, 124, "이메일")
	email = p.edit(fieldX, 162+validationStep, 716, fieldH, p.settings.PocketBaseEmail).cue(cueEmail)
	p.label(labelX, 162+2*validationStep, 124, "비밀번호")
	password := p.edit(fieldX, 162+2*validationStep, 716, fieldH, "", co.ES_PASSWORD).cue("로그인할 때만 사용합니다")
	// Secondary: the footer 저장 is the page's only primary action.
	login := p.button(fieldX, 324, 152, "로그인 및 동기화", false, func() {
		url, user, secret := server.value(), email.value(), password.text()
		if url == "" || user == "" || secret == "" {
			p.warn(ko("서버 주소, 이메일, 비밀번호를 모두 입력해 주세요."))
			return
		}
		password.set("")
		enabled := auto.checked()
		p.syncAction("로그인 및 동기화 중…", "로그인과 동기화를 완료했습니다.", true, func(ctx context.Context) error {
			p.Engine.Stop()
			if err := p.store.UpdateSettings(func(s *domain.AppSettings) { s.SyncEnabled = enabled }); err != nil {
				return err
			}
			_, err := p.Engine.LoginAndSync(ctx, url, user, secret)
			return err
		})
	})
	health := p.button(fieldX+160, 324, 108, "연결 확인", false, func() {
		url := server.value()
		if url == "" {
			p.warn(ko("서버 주소를 입력해 주세요."))
			return
		}
		p.syncAction("서버 연결 확인 중…", "서버에 연결할 수 있습니다.", false, func(ctx context.Context) error { return p.Remote.Health(ctx, url) })
	})
	// Enter in the email or password field logs in.
	submitWith(login, email, password)
	var logout *control
	p.right(func() {
		logout = p.danger(1012, 324, 104, "로그아웃", func() {
			password.set("")
			p.syncAction("로그아웃 중…", "로그아웃했습니다.", false, func(context.Context) error { return p.Engine.Logout() })
		})
	})

	// 동기화 및 백업: what runs in the background, live stats and manual actions.
	p.card(248, 390, 888, 220)
	p.cardHead(248, 390, 888, "동기화 및 백업", "자동 동기화 · 수동 백업 · 복구", syncScopeTip)
	p.left(func() {
		auto = p.check(268, 432, 400, "업무 기록 백그라운드 자동 동기화", p.settings.SyncEnabled)
		p.label(268, 468, 80, "S3 버킷")
		bucket = p.edit(350, 468, 206, fieldH, p.settings.S3Bucket).cue(cueBucket)
		archive = p.check(268, 520, 400, "일지 저장 시 S3 버킷 자동 업로드", p.settings.AutoUploadS3)
		for i, label := range []string{"마지막 동기화", "대기 변경", "상태"} {
			p.text(700, 432+i*28, 104, 26, label, fontCaption, muted)
		}
	})
	p.dynamic(812, 432, 304, 26, fontBody, labelInk, 0, func() string { return syncTime(p.syncStatus.LastSyncAt, "2006.01.02 15:04") })
	p.dynamic(812, 460, 304, 26, fontBody, labelInk, 0, func() string { return fmt.Sprintf("%d건", p.syncStatus.PendingCount) })
	p.dynamic(812, 488, 304, 26, fontBody, labelInk, 0, func() string {
		if p.syncStatus.LastError == syncengine.ErrPayloadTooLarge.Error() {
			return p.syncLabel() + " · " + FriendlyErrorKO("", syncengine.ErrPayloadTooLarge)
		}
		return p.syncLabel()
	})
	now := p.button(268, 556, 116, "지금 동기화", false, func() {
		p.syncAction("동기화 중…", "동기화를 완료했습니다.", true, func(ctx context.Context) error { _, err := p.Engine.SyncNow(ctx); return err })
	})
	upload := p.button(392, 556, 128, "템플릿 업로드", false, func() {
		md, xlsx := personal.value(), company.value()
		if md == "" && xlsx == "" {
			p.warn(ko("업로드할 템플릿을 먼저 선택해 주세요."))
			return
		}
		p.syncAction("템플릿 업로드 중…", "템플릿을 서버에 반영했습니다.", false, func(ctx context.Context) error { return p.Engine.UploadLocalTemplates(ctx, md, xlsx) })
	})
	backup := p.button(528, 556, 136, "DB 백업 업로드", false, func() {
		p.syncAction("백업 업로드 중…", "백업을 서버에 저장했습니다.", false, func(ctx context.Context) error {
			return p.Engine.UploadDBBackup(ctx, domain.PathsFor(p.DataDir).BackupsDir())
		})
	})
	var restore *control
	p.right(func() {
		restore = p.danger(932, 556, 184, "서버에서 전체 복구", func() {
			if !p.confirm("이 PC의 업무 기록을 서버 데이터로 교체합니다. 동기화하지 않은 변경 내용은 사라집니다. 전체 복구를 진행할까요?") || !p.flush() {
				return
			}
			if p.syncBusy {
				return
			}
			p.restoring = true
			p.main.EnableWindow(false)
			p.syncAction("서버에서 복구 중…", "서버에서 전체 복구를 완료했습니다.", true, func(ctx context.Context) error {
				p.Engine.Stop()
				_, err := p.Engine.RestoreAll(ctx)
				return err
			})
		})
	})
	p.refresh = func() {
		ready := p.Engine != nil && !p.syncBusy
		logged := p.syncStatus.LoggedIn
		login.EnableWindow(ready && !logged)
		health.EnableWindow(ready && p.Remote != nil)
		for _, c := range []*control{server, email, password} {
			c.EnableWindow(ready && !logged)
		}
		restore.EnableWindow(ready && logged && p.activeUpdate == nil)
		for _, c := range []*control{logout, now, upload, backup} {
			c.EnableWindow(ready && logged)
		}
	}
	return
}
