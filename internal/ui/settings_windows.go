package ui

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/rodrigocfd/windigo/co"
	"sinsulhardworker/internal/ai"
	"sinsulhardworker/internal/domain"
	platform "sinsulhardworker/internal/platform/windows"
	"sinsulhardworker/internal/report/xlsx"
	syncengine "sinsulhardworker/internal/sync"
	"sinsulhardworker/internal/updater"
)

const settingsSaved = "설정을 저장했습니다."

type aiProvider struct {
	id, name, modelName, key, level string
}

var aiProviders = []aiProvider{
	{"openai", "OpenAI", "GPT-6.1 Terra", platform.OpenAIKey, ai.OpenAIReasoningEffort},
	{"gemini", "Gemini", "Gemini Helium", platform.GeminiKey, ai.GeminiThinkingLevel},
}

// aiProviderIDs are the provider ids in combo box order.
func aiProviderIDs() []string {
	ids := make([]string, len(aiProviders))
	for i, p := range aiProviders {
		ids[i] = p.id
	}
	return ids
}

func (p aiProvider) modelLabel() string {
	return domain.ModelForProvider(p.id) + " · 추론 " + levelKO(p.level)
}

const (
	labelX = 268 // field labels inside settings cards
	fieldX = 400 // fields inside settings cards
)

// Settings card geometry: every card spans the content column and stacks
// with cardGap; rows start one rowStep below the card top.
const (
	cardX, cardW = contentL, contentR - contentL
	cardTop      = 116
)

func (p *page) preferences() {
	s := p.settings
	p.heading(248, 22, 400, "설정")
	var tabs []*control
	selectTab := func(i int) {
		for j, b := range tabs {
			b.selected = j == i
			b.InvalidateRect(nil, false)
		}
		p.show(i + 1)
	}
	p.selectGroup = selectTab
	tabs = p.tabBar(248, 64, 888, []string{"일반", "템플릿", "AI", "동기화", "연동", "업데이트"}, []int{72, 88, 64, 88, 72, 100}, selectTab)
	p.active = max(1, p.active)
	tabs[p.active-1].selected = true
	field := func(y int, title, value string, extra ...co.ES) *control {
		p.label(labelX, y, fieldX-labelX-8, title)
		return p.edit(fieldX, y, contentR-cardPad-fieldX, fieldH, value, extra...)
	}

	// 일반
	p.group = groupGeneral
	// The tray icon is always shown and minimizing always hides to it; only
	// startup and closing are choices.
	y := cardTop
	p.card(cardX, y, cardW, 120)
	p.cardHead(cardX, y, cardW, "시작과 종료", "", startupTip)
	startup := p.check(268, y+44, 330, startupLabel, s.StartWithWindows)
	startup.EnableWindow(!p.Isolated)
	closeTray := p.check(268, y+76, 330, "닫을 때 트레이로 보내기", s.CloseToTray)

	// Journals, reports, templates and backups all live in the data folder;
	// it is shown read-only and cannot be moved from here.
	y += 120 + cardGap
	p.card(cardX, y, cardW, 100)
	p.cardHead(cardX, y, cardW, "데이터", "", backupTip)
	if p.Isolated {
		p.left(func() {
			p.pillArt(326, y+13, 140, false, func() string { return "테스트 환경" }, func() tone { return toneWarn })
			p.info(434, y+14, isolatedTip)
		})
	}
	p.label(labelX, y+rowStep, 124, "데이터 폴더")
	p.edit(fieldX, y+rowStep, 636, fieldH, p.DataDir, co.ES_READONLY)
	p.right(func() {
		p.button(1044, y+rowStep, 72, "열기", false, func() { p.folder(p.DataDir) })
	})

	// 템플릿
	p.group = groupTemplate
	// Template inputs show a short name, e.g. 앱 폴더에 보관됨 · 1a2b3c4d, and
	// the full path on hover; the buttons beside them pick or clear a file.
	// Each row is created in Tab order: input, then its buttons.
	y = cardTop
	label := func(path string) string { return templateLabel(p.DataDir, path) }
	p.card(cardX, y, cardW, 166)
	p.cardHead(cardX, y, cardW, "일지 양식", "", templateCopyNote)
	p.label(labelX, y+rowStep, 124, "개인 일지")
	personal := p.displayEdit(fieldX, y+rowStep, 544, s.PersonalTemplatePath, label).cue("선택 사항")
	var clearPersonal *control
	p.right(func() {
		p.button(952, y+rowStep, 84, "찾아보기", false, func() {
			if v := p.pickFile("개인 템플릿 선택", personal.value(), "Markdown 문서 (*.md)", "*.md"); v != "" {
				personal.set(v)
			}
		})
		clearPersonal = p.ghost(1044, y+rowStep, 72, clearLabel, func() {
			if personal.value() != "" {
				personal.set("") // EN_CHANGE updates the button and dirty state.
			}
		})
	})
	personal.change = func() { clearPersonal.EnableWindow(personal.value() != "") }
	personal.change()
	p.label(labelX, y+rowStep+validationStep, 124, "회사 일지")
	company := p.displayEdit(fieldX, y+rowStep+validationStep, 544, s.CompanyTemplatePath, label).cue("회사 양식 선택")
	p.right(func() {
		p.button(952, y+rowStep+validationStep, 84, "찾아보기", false, func() {
			if v := p.pickFile("회사 템플릿 선택", company.value(), "Excel 통합 문서 (*.xlsx)", "*.xlsx"); v != "" {
				company.set(v)
			}
		})
		p.button(1044, y+rowStep+validationStep, 72, "검사", false, func() {
			path := company.value()
			if path == "" {
				p.warn(ko("회사 양식을 선택해 주세요."))
				return
			}
			p.progress("템플릿 검사 중…")
			p.background(func() func() {
				info, err := xlsx.InspectTemplate(path)
				return func() {
					if err != nil {
						p.warn(step("템플릿을 검사하지 못했습니다.", err))
						return
					}
					p.message(inspectedTemplateKO(templateSummaryKO(info), path, p.settings.CompanyTemplatePath))
				}
			})
		})
	})

	// Report folders and file names are fixed; only the author details vary.
	y += 166 + cardGap
	p.card(cardX, y, cardW, 112)
	p.cardHead(cardX, y, cardW, "작성 정보", "", "")
	p.label(labelX, y+rowStep, 124, "작성자")
	var author, hire *control
	p.left(func() {
		author = p.edit(fieldX, y+rowStep, 240, fieldH, s.AuthorName).cue("이름")
		p.label(668, y+rowStep, 80, "입사일")
		hire = p.dateEdit(752, y+rowStep, 170, s.HireDate)
	})

	// AI
	p.group = groupAI
	var labels []string
	selected := 0
	for i, option := range aiProviders {
		labels = append(labels, option.modelName)
		if s.AIProvider == option.id {
			selected = i
		}
	}
	y = cardTop
	p.card(cardX, y, cardW, 100)
	p.cardHead(cardX, y, cardW, "AI 서비스", "선택한 AI의 키가 필요합니다.", "")
	p.label(labelX, y+rowStep, 124, "사용할 AI")
	provider := p.combo(fieldX, y+rowStep, 716, labels, selected)
	// Refresh untouched fields even when another field has an unsaved edit.
	p.refreshSettings = func() {
		v := p.settings
		update := func(c *control, old, current string) {
			if old != current && c.text() == old {
				c.set(current)
			}
		}
		update(author, s.AuthorName, v.AuthorName)
		update(hire, s.HireDate, v.HireDate)
		update(personal, s.PersonalTemplatePath, v.PersonalTemplatePath)
		update(company, s.CompanyTemplatePath, v.CompanyTemplatePath)
		ids := aiProviderIDs()
		if s.AIProvider != v.AIProvider && provider.index() == slices.Index(ids, s.AIProvider) {
			if i := slices.Index(ids, v.AIProvider); i >= 0 {
				provider.choose(i)
			}
		}
		s = v
	}
	y += 100 + cardGap
	p.card(cardX, y, cardW, 172)
	p.text(cardX+cardPad, y+14, 20, 22, "\ue72e", fontGlyph, labelInk) // Lock
	p.title(cardX+cardPad+22, y+14, 300, "API 키")
	p.right(func() { p.info(contentR-cardPad-18, y+14, apiKeyTip) })
	var keys []*secretField
	for i, option := range aiProviders {
		row := y + rowStep + i*rowStep
		p.label(labelX, row, 124, option.name+" API 키")
		keys = append(keys, p.secretField(row, option.key))
	}
	p.caption(fieldX, y+3*rowStep-4, 716, 20, apiKeyPrivacy)

	p.group = groupSync
	server, email, archive := p.syncPreferences(personal, company)

	// 연동: one Flow card. The address and key rows apply only to direct calls.
	p.group = groupLinks
	modes := flowModes
	var flowMode *control
	direct := func() bool { return flowMode != nil && modes[max(flowMode.index(), 0)] == domain.FlowDirect }
	pocket := func() bool { return !direct() }
	y = cardTop
	p.when(pocket, func() { p.card(cardX, y, cardW, 100) })
	p.when(direct, func() { p.card(cardX, y, cardW, 2*rowStep+validationStep+fieldH+20) })
	p.cardHead(cardX, y, cardW, "Flow", "", flowTip)
	p.label(labelX, y+rowStep, 124, "연동 방식")
	flowMode = p.combo(fieldX, y+rowStep, 716, []string{"PocketBase 서버", "PC 직접 호출", "사용 안 함"}, max(0, slices.Index(modes, s.FlowMode)))
	flowMode.change = p.reshow
	var flowURL *control
	p.when(direct, func() {
		// The address may get an inline validation caption.
		flowURL = field(y+2*rowStep, "Flow 기본 URL", s.FlowBaseURL).cue("보안 연결 주소 (https://)")
		p.label(labelX, y+2*rowStep+validationStep, 124, "Flow API 키")
		keys = append(keys, p.secretField(y+2*rowStep+validationStep, platform.FlowToken))
	})
	refresh := p.refresh
	p.refresh = func() {
		refresh()
		if p.Engine == nil {
			return
		}
		sources := p.Engine.KeySources()
		for i, source := range []string{sources.OpenAI, sources.Gemini, sources.Flow} {
			linked := p.syncStatus.LoggedIn && source != ""
			if keys[i].linked != linked {
				keys[i].linked = linked
				keys[i].render()
			}
		}
	}
	var updateDirty func()
	prior := p.refreshSettings
	p.refreshSettings = func() {
		prior()
		for _, k := range keys {
			k.reload(platform.Credentials{Store: p.store})
		}
		updateDirty()
	}

	// 업데이트
	p.group = groupUpdate
	notes := 0
	if p.UpdateKey == "" {
		notes++
	}
	if p.Isolated {
		notes++
	}
	y = cardTop
	p.card(cardX, y, cardW, 184+notes*22)
	p.cardHead(cardX, y, cardW, "업데이트", "", "")
	p.label(labelX, y+rowStep, 124, "현재 버전")
	p.text(fieldX, y+rowStep, 300, fieldH, "v"+strings.TrimPrefix(p.version, "v"), fontBodyBold, ink)
	auto := p.check(fieldX, y+93, 420, "시작할 때 자동으로 새 버전 확인", s.AutoCheckUpdates)
	check := p.button(fieldX, y+130, 124, updateCheck, false, func() { p.checkUpdate(p.settings.UpdateRepository, false) })
	install := p.button(fieldX+132, y+130, 124, updateInstall, false, func() {
		if run := p.activeUpdate; run != nil {
			if run.install && !run.applying {
				run.cancel()
				p.updateMessage(updateCanceling)
			}
			return
		}
		p.checkUpdate(p.settings.UpdateRepository, true)
	})
	p.dynamic(fieldX+272, y+130, 444, fieldH, fontCaption, labelInk, 0, func() string { return p.updateStatus })
	note := y + 178
	if p.UpdateKey == "" {
		p.caption(fieldX, note, 716, 20, updateNoKey)
		note += 22
	}
	if p.Isolated {
		p.caption(fieldX, note, 716, 20, updateIsolated)
	}

	// The form as shown, compared with the saved settings when leaving the page.
	p.form = func() settingsForm {
		f := settingsForm{
			StartWithWindows: startup.checked(), CloseToTray: closeTray.checked(),
			PersonalTemplatePath: personal.value(), CompanyTemplatePath: company.value(),
			AuthorName: author.value(), HireDate: hire.value(),
			AutoUploadS3:  archive.checked(),
			PocketBaseURL: server.value(), PocketBaseEmail: email.value(),
			FlowBaseURL:      flowURL.value(),
			AutoCheckUpdates: auto.checked(),
		}
		pick := func(c *control, options []string) string {
			if i := c.index(); i >= 0 && i < len(options) {
				return options[i]
			}
			return ""
		}
		f.AIProvider, f.FlowMode = pick(provider, aiProviderIDs()), pick(flowMode, modes)
		for _, k := range keys {
			f.SecretEdits = f.SecretEdits || k.edited()
		}
		return f
	}
	// inputs are the controls of settingsForm fields that validation can
	// point at.
	inputs := map[string]*control{
		"AuthorName": author, "HireDate": hire,
		"PocketBaseURL": server, "PocketBaseEmail": email,
		"PersonalTemplatePath": personal, "CompanyTemplatePath": company,
		"FlowBaseURL": flowURL,
	}

	// Sticky action bar: status chip and save time on the left, 취소 and 저장
	// on the right.
	p.group = 0
	reset := func() { p.discard(settingsTab); p.navigateGroup(settingsTab, p.active) }
	barY := refH - footerH - actionBarH
	p.bar()
	p.left(func() { p.notice = p.chip(268, barY+14, 520) })
	p.stamp = func() string {
		if p.notice.tone != toneSuccess || p.settingsSavedAt.IsZero() {
			return ""
		}
		return fmt.Sprintf(savedStampKO, p.settingsSavedAt.Format("15:04"))
	}
	var save *control
	chipDirty := false
	// Secret keys in order: OpenAI, Gemini (AI tab) and Flow (연동 tab).
	secretGroups := []int{groupAI, groupAI, groupLinks}
	// updateDirty marks the sub-tabs with unsaved edits, styles 저장 as the
	// primary action while there are any and counts them in the chip.
	updateDirty = func() {
		if !p.ready {
			return
		}
		var dirty [groupUpdate + 1]bool
		n := 0
		for _, f := range diffFields(p.form(), p.settings, aiProviderIDs()) {
			if g := settingsFieldGroup(f); g > 0 {
				dirty[g] = true
				n++
			}
		}
		for i, k := range keys {
			if k.edited() {
				dirty[secretGroups[i]] = true
				n++
			}
		}
		for i, b := range tabs {
			if b.dirty != dirty[i+1] {
				b.dirty = dirty[i+1]
				b.InvalidateRect(nil, false)
			}
		}
		kind := ctlSecondary
		if n > 0 {
			kind = ctlPrimary
		}
		if save.kind != kind {
			save.kind = kind
			save.InvalidateRect(nil, false)
		}
		switch {
		case n > 0:
			p.setChip(p.notice, fmt.Sprintf(settingsDirtyKO, n), toneWarn)
			chipDirty = true
		case chipDirty || p.notice.tone == toneError:
			p.setChip(p.notice, "", toneNone)
			chipDirty = false
		}
	}
	p.onEdit = func(c *control) {
		// A first key selects its service in the visible combo. Never replace
		// a configured choice, or switch services on a sync or a key deletion.
		for i, key := range keys[:len(aiProviders)] {
			if c == key.input && key.edited() && !key.clearing {
				active := keys[max(0, provider.index())]
				if active.length == 0 && !active.edited() {
					provider.choose(i)
				}
			}
		}
		if c != nil && c.invalid {
			c.invalid, c.invalidText = false, ""
			p.invalidateFrame(c)
		}
		updateDirty()
	}
	p.right(func() {
		// fail reports a refused save without a message box: the chip turns
		// red, the toast explains, and the offending input, if any, is shown,
		// focused and outlined with an inline caption. A failed save never
		// looks like a success. A value in the wrong format is an amber
		// toast; a blocked save is a red one that stays.
		refuse := func(err error, c *control, field string, format bool) bool {
			if c != nil {
				if g := settingsFieldGroup(field); g > 0 && g != p.active {
					p.selectGroup(g - 1)
				}
				c.invalid = true
				c.invalidText = invalidShort(field)
				c.SetFocus()
				p.main.InvalidateRect(nil, false)
			}
			chipDirty = false
			p.setChip(p.notice, saveFailedChip, toneError)
			if format {
				p.caution(err)
			} else {
				p.warn(err)
			}
			return false
		}
		fail := func(err error, c *control, field string) bool { return refuse(err, c, field, false) }
		// saveForm reports whether the settings were saved.
		p.saveForm = func() bool {
			for _, c := range p.controls {
				c.invalid, c.invalidText = false, ""
			}
			if p.syncBusy {
				return fail(ko(settingsSaveBusy), nil, "")
			}
			if run := p.activeUpdate; run != nil && run.install {
				return fail(ko(settingsSaveUpdating), nil, "")
			}
			// A shorthand date such as 20241012 is shown and saved as 2024-10-12.
			hire.committed()
			form := p.form()
			if bad := validateSettings(form); bad != nil {
				return refuse(ko(bad.Msg), inputs[bad.Field], bad.Field, true)
			}
			next := p.settings
			next.AutoUploadS3 = form.AutoUploadS3
			next.FlowMode = modes[max(flowMode.index(), 0)]
			next.FlowBaseURL = form.FlowBaseURL
			next.PocketBaseURL = domain.NormalizePocketBaseURL(form.PocketBaseURL)
			next.PocketBaseEmail = form.PocketBaseEmail
			if p.syncStatus.LoggedIn && (next.PocketBaseURL != p.settings.PocketBaseURL || next.PocketBaseEmail != p.settings.PocketBaseEmail) {
				field := "PocketBaseURL"
				if next.PocketBaseURL == p.settings.PocketBaseURL {
					field = "PocketBaseEmail"
				}
				return fail(ko("서버 주소나 이메일을 변경하려면 먼저 로그아웃해 주세요."), inputs[field], field)
			}
			// The tray icon is always shown and minimizing hides to it.
			next.TrayIcon, next.MinimizeToTray = true, true
			next.CloseToTray = form.CloseToTray
			next.PersonalTemplatePath = form.PersonalTemplatePath
			next.CompanyTemplatePath = form.CompanyTemplatePath
			next.AuthorName = form.AuthorName
			next.HireDate = normalizeHireDate(form.HireDate)
			// Copy the selected templates into the data folder before any other
			// side effect, so an unreadable file aborts the save cleanly. A
			// missing optional personal template may be dropped instead.
			raw := [2]string{next.PersonalTemplatePath, next.CompanyTemplatePath}
			managed, err := importTemplatesOrClear(p.DataDir, &raw, func() bool { return p.confirm(personalTemplateMissingAsk) })
			if raw[0] == "" && next.PersonalTemplatePath != "" {
				// The user agreed to drop the missing personal template.
				personal.set("")
				next.PersonalTemplatePath = ""
			}
			switch missingTemplate(err) {
			case -1:
				if err != nil {
					return fail(err, nil, "")
				}
			case 0:
				// Declined: keep every edit and point at the personal template.
				return fail(err, personal, "PersonalTemplatePath")
			case 1:
				return fail(ko(companyTemplateMissing), company, "CompanyTemplatePath")
			}
			next.AIProvider = aiProviders[max(provider.index(), 0)].id
			next.AIModel = domain.ModelForProvider(next.AIProvider)
			next.AutoCheckUpdates = form.AutoCheckUpdates
			creds := platform.Credentials{Store: p.store}
			// Stored credentials may include environment fallbacks. Only send
			// a provider when the user explicitly entered or cleared its key.
			// A later credential or settings write may fail after a key has
			// already been deleted. Reflect the persisted state even then.
			defer p.refreshKeyAccess()
			var updates syncengine.KeysUpdate
			for i, target := range []**string{&updates.OpenAI, &updates.Gemini, &updates.Flow} {
				value, err := keys[i].save(creds)
				if err != nil {
					return fail(step("API 키를 저장하지 못했습니다.", err), nil, "")
				}
				*target = value
			}
			// Windows login startup always launches into the tray.
			next.StartHiddenInTray = true
			if !p.Isolated && form.StartWithWindows != next.StartWithWindows {
				if err := next.ApplyStartup(platform.Startup{}, form.StartWithWindows); err != nil {
					return fail(step("Windows 시작 설정을 바꾸지 못했습니다.", err), nil, "")
				}
			}
			if err := p.store.UpdateSettings(func(current *domain.AppSettings) {
				// A pull can commit before its UI notification is processed.
				mergeSyncedSettings(&next, s, *current)
				managed.apply(&next, raw)
				// Legacy output paths and name patterns never survive a save.
				domain.PathsFor(p.DataDir).ApplySettings(&next)
				*current = next
			}); err != nil {
				return fail(step("설정을 저장하지 못했습니다.", err), nil, "")
			}
			flowChanged := next.FlowMode != p.settings.FlowMode || next.FlowBaseURL != p.settings.FlowBaseURL || updates.Flow != nil
			if flowChanged {
				p.discard(flowTab)
			}
			p.settings = next
			p.refreshKeyAccess()
			if flowChanged {
				p.pollMeetings()
			}
			p.settingsSavedAt = time.Now()
			// Superseded copies go only after the new paths are saved. Failure
			// leaves an unused file behind and is not worth interrupting the save.
			_ = syncengine.PruneTemplates(p.DataDir, syncengine.PersonalTemplate, next.PersonalTemplatePath)
			_ = syncengine.PruneTemplates(p.DataDir, syncengine.CompanyTemplate, next.CompanyTemplatePath)
			p.triggerSync()
			reset()
			// reset can leave no settings page when its flush fails.
			p.settingsNotice(settingsSaved, toneSuccess)
			p.success(settingsSaved)
			// Only templates that got a new copy are uploaded, even while
			// background sync is paused. Upload results update the chip.
			p.applySyncSettings(updates, managed.uploads(next.PersonalTemplatePath, next.CompanyTemplatePath))
			return true
		}
		p.ghost(944, barY+11, 84, "취소", reset)
		save = p.button(1036, barY+11, 100, "저장", false, func() { p.saveForm() })
		refreshForm := p.refresh
		p.refresh = func() {
			refreshForm()
			run := p.activeUpdate
			installing := run != nil && run.install
			check.EnableWindow(!p.Isolated && run == nil)
			save.EnableWindow(!installing)
			if installing {
				install.set(updateCancel)
				install.EnableWindow(!run.applying && run.ctx.Err() == nil)
			} else {
				install.set(updateInstall)
				install.EnableWindow(!p.Isolated && run == nil)
			}
		}
	})
	p.ready = true
}

// hasUnsavedChanges reports whether the settings form differs from the saved
// settings. Untouched normalized defaults do not count as changes.
func (p *page) hasUnsavedChanges() bool {
	return p != nil && p.form != nil && unsavedSettings(p.form(), p.settings, aiProviderIDs())
}

// unsavedCompanyTemplate reports whether the settings page holds a company
// template that has not been saved yet.
func (a *app) unsavedCompanyTemplate() bool {
	p := a.pages[settingsTab]
	return p != nil && p.form != nil && unsavedCompanyTemplate(p.form().CompanyTemplatePath, a.settings.CompanyTemplatePath)
}

// leaveSettings runs before another tab replaces the settings tab and
// reports whether navigation may continue. Unsaved edits are saved, thrown
// away or kept on the tab, as the user chooses.
func (a *app) leaveSettings() bool {
	p := a.pages[settingsTab]
	if a.tab != settingsTab || !p.hasUnsavedChanges() {
		return true
	}
	if a.dialog == nil && (!a.main.IsWindowVisible() || a.main.IsIconic()) {
		// Nobody can answer. Keep the edits for when the window is shown.
		return true
	}
	switch a.choose(question{instruction: leaveAskTitle, content: leaveAskBody, yes: leaveSaveKO, no: leaveDiscardKO, fallback: settingsUnsavedAsk}) {
	case co.ID_YES:
		return p.saveForm != nil && p.saveForm()
	case co.ID_NO:
		// Rebuilt from the saved settings on the next visit.
		a.discard(settingsTab)
		return true
	default:
		return false
	}
}

func mergeSyncedSettings(next *domain.AppSettings, shown, current domain.AppSettings) {
	if next.AuthorName == shown.AuthorName {
		next.AuthorName = current.AuthorName
	}
	if next.HireDate == shown.HireDate {
		next.HireDate = current.HireDate
	}
	// The compact form never edits these options. Preserve the current
	// account, export and integration preferences, including legacy values.
	next.DayCountMode = current.DayCountMode
	next.CompanyTodayColDMode = current.CompanyTodayColDMode
	next.SyncEnabled = current.SyncEnabled
	next.S3Bucket = current.S3Bucket
	next.FlowDefaultProject = current.FlowDefaultProject
	next.UpdateRepository = current.UpdateRepository
	if next.AIProvider == shown.AIProvider {
		next.AIProvider = current.AIProvider
		next.AIModel = domain.ModelForProvider(next.AIProvider)
	}
	if next.PersonalTemplatePath == shown.PersonalTemplatePath {
		next.PersonalTemplatePath = current.PersonalTemplatePath
	}
	if next.CompanyTemplatePath == shown.CompanyTemplatePath {
		next.CompanyTemplatePath = current.CompanyTemplatePath
	}
	next.AlarmEscalateMinutes = current.AlarmEscalateMinutes
}

// checkUpdate keeps the configured repository across an update restart.
func (a *app) checkUpdate(repo string, install bool) {
	if a.activeUpdate != nil {
		return
	}
	repo = domain.NormalizeUpdateRepository(repo)
	if repo != a.settings.UpdateRepository && a.store != nil && !a.syncBusy {
		if err := a.store.UpdateSettings(func(current *domain.AppSettings) { current.UpdateRepository = repo }); err != nil {
			a.warn(step(updateRepoFailed, err))
			return
		}
		a.settings.UpdateRepository = repo
		if p := a.pages[settingsTab]; p != nil && p.onEdit != nil {
			p.onEdit(nil)
		}
	}
	a.update(repo, install, false)
}

type updateRun struct {
	ctx               context.Context
	cancel            context.CancelFunc
	install, applying bool
	saveError         string
}

func (a *app) updateMessage(text string) {
	a.updateStatus = text
	a.message(text)
	if p := a.pages[settingsTab]; p != nil && p.refresh != nil {
		p.refresh()
	}
}

func (a *app) update(repo string, install, auto bool) {
	if a.activeUpdate != nil || a.Isolated || a.restoring {
		return
	}
	repo = domain.NormalizeUpdateRepository(repo)
	key, err := base64.StdEncoding.DecodeString(a.UpdateKey)
	if err != nil || len(key) != ed25519.PublicKeySize {
		if !auto {
			a.warn(ko(updateNoKey))
		}
		return
	}
	if install && (!a.confirm(updateConfirm) || !a.flush()) {
		return
	}
	ctx, cancel := context.WithTimeout(a.ctx, updater.InstallTimeout)
	run := &updateRun{ctx: ctx, cancel: cancel, install: install}
	a.activeUpdate = run
	a.updateMessage(updateChecking)
	paths := domain.PathsFor(a.DataDir)
	client := updater.Client{Repository: repo, PublicKey: key, TmpDir: paths.UpdatesTmpDir(), LogPath: filepath.Join(paths.LogsDir(), "updater.log")}
	client.Progress = a.updateProgress(run)
	a.background(func() func() {
		var m updater.Manifest
		var err error
		if install {
			var exe string
			exe, err = os.Executable()
			if err == nil {
				err = client.Install(ctx, a.version, exe, nil)
			}
		} else {
			m, err = client.Check(ctx, a.version)
		}
		return func() { a.finishUpdate(run, auto, m, err) }
	})
}

func (a *app) finishUpdate(run *updateRun, auto bool, m updater.Manifest, err error) {
	run.cancel()
	a.activeUpdate = nil
	switch {
	case run.saveError != "":
		a.updateMessage(run.saveError)
	case err != nil:
		a.updateMessage(updateErrorKO(err, run.install, auto))
	case run.install:
		// Exit explicitly. WM_CLOSE may only hide the window in the tray.
		a.updateMessage("")
		a.exit()
	default:
		a.updateMessage(updateAvailableKO(m.Version))
	}
}

func (a *app) updateProgress(run *updateRun) updater.ProgressFunc {
	var last updater.Stage
	var sent time.Time
	return func(p updater.Progress) {
		if p.Stage == last && time.Since(sent) < 150*time.Millisecond && (p.BytesTotal <= 0 || p.BytesDone != p.BytesTotal) {
			return
		}
		last, sent = p.Stage, time.Now()
		if p.Stage != updater.Applying {
			a.post(func() {
				if a.activeUpdate == run && run.ctx.Err() == nil {
					a.updateStatus = updateProgressKO(p)
					a.message(a.updateStatus)
				}
			})
			return
		}
		// Let the UI process earlier cancellations and save edits made during
		// the download before the worker crosses the rename boundary.
		ready := make(chan struct{})
		a.post(func() {
			defer close(ready)
			if run.ctx.Err() != nil {
				return
			}
			if !a.flush() {
				run.saveError = a.status
				run.cancel()
				return
			}
			run.applying = true
			a.updateMessage(updateProgressKO(p))
		})
		select {
		case <-ready:
		case <-run.ctx.Done():
		}
	}
}
