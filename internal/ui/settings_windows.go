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
	{"openai", "OpenAI", "GPT 6.1 Terra", platform.OpenAIKey, ai.OpenAIReasoningEffort},
	{"gemini", "Gemini", "Gemini 4 Hydrogen", platform.GeminiKey, ai.GeminiThinkingLevel},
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
	y := cardTop
	p.card(cardX, y, cardW, 124)
	p.cardHead(cardX, y, cardW, "동작", "시작과 트레이 동작", startupTip)
	startup := p.check(268, y+44, 330, startupLabel, s.StartWithWindows)
	startup.EnableWindow(!p.Isolated)
	closeTray := p.check(268, y+76, 330, "닫을 때 트레이로 보내기", s.CloseToTray)
	var tray, minimize *control
	p.prop(func() {
		tray = p.check(692, y+44, 330, "트레이 아이콘 표시", s.TrayIcon)
		minimize = p.check(692, y+76, 330, "최소화 시 트레이로 보내기", s.MinimizeToTray)
	})
	tray.click = func() { closeTray.EnableWindow(tray.checked()); minimize.EnableWindow(tray.checked()) }
	tray.click()

	y += 124 + cardGap
	p.card(cardX, y, cardW, 146)
	p.cardHead(cardX, y, cardW, "저장 경로", "일지 파일을 저장할 위치", "")
	p.label(labelX, y+rowStep, 124, "출력 폴더")
	root := p.edit(fieldX, y+rowStep, 544, fieldH, s.OutputRootDir).cue("예: C:\\업무일지")
	p.right(func() {
		p.button(952, y+rowStep, 84, "찾아보기", false, func() {
			if v := p.pickFolder("일지를 저장할 출력 폴더 선택", root.value()); v != "" {
				root.set(v)
			}
		})
		p.button(1044, y+rowStep, 72, "열기", false, func() {
			if filepath.IsAbs(root.value()) {
				if err := os.MkdirAll(root.value(), 0700); err != nil {
					p.warn(step("출력 폴더를 만들지 못했습니다.", err))
					return
				}
			}
			p.folder(root.value())
		})
	})
	pattern := field(y+rowStep+validationStep, "폴더 이름 규칙", s.OutputFolderPattern)

	y += 146 + cardGap
	p.card(cardX, y, cardW, 100)
	p.cardHead(cardX, y, cardW, "데이터", "매일 자동 백업 · 최근 7개 보관", backupTip)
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
	y = cardTop
	p.card(cardX, y, cardW, 152)
	p.cardHead(cardX, y, cardW, "템플릿 파일", templateCopyHint, templateCopyNote)
	p.label(labelX, y+rowStep, 124, "개인 템플릿 (.md)")
	personal := p.edit(fieldX, y+rowStep, 544, fieldH, s.PersonalTemplatePath).cue("선택 사항 · Markdown 템플릿")
	p.label(labelX, y+rowStep+validationStep, 124, "회사 템플릿 (.xlsx)")
	company := p.edit(fieldX, y+rowStep+validationStep, 544, fieldH, s.CompanyTemplatePath).cue("일일 업무 보고 엑셀 양식")
	p.right(func() {
		p.button(952, y+rowStep, 84, "찾아보기", false, func() {
			if v := p.pickFile("개인 템플릿 선택", personal.value(), "Markdown 문서 (*.md)", "*.md"); v != "" {
				personal.set(v)
			}
		})
		p.button(952, y+rowStep+validationStep, 84, "찾아보기", false, func() {
			if v := p.pickFile("회사 템플릿 선택", company.value(), "Excel 통합 문서 (*.xlsx)", "*.xlsx"); v != "" {
				company.set(v)
			}
		})
		p.button(1044, y+rowStep+validationStep, 72, "검사", false, func() {
			path := company.value()
			if path == "" {
				p.warn(ko("회사 템플릿(.xlsx) 파일을 먼저 선택해 주세요."))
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

	y += 152 + cardGap
	p.card(cardX, y, cardW, 204)
	p.cardHead(cardX, y, cardW, "보고서 규칙", "회사 보고서 파일 이름과 작성 정보", filenameTip)
	filename := field(y+rowStep, "회사 파일 이름 규칙", s.CompanyFilenamePattern).cue("{author}_{yymmdd}.xlsx")
	p.label(labelX, y+rowStep+validationStep, 124, "작성자")
	var author, hire, count, mode *control
	p.left(func() {
		author = p.edit(fieldX, y+rowStep+validationStep, 240, fieldH, s.AuthorName).cue("이름")
		p.label(668, y+rowStep+validationStep, 80, "입사일")
		hire = p.edit(752, y+rowStep+validationStep, 240, fieldH, s.HireDate).cue("YYYY-MM-DD")
		p.label(labelX, y+rowStep+2*validationStep, 124, "일수 계산")
		count = p.combo(fieldX, y+rowStep+2*validationStep, 240, []string{"달력일", "영업일 (월~금)"}, 0)
		p.label(668, y+rowStep+2*validationStep, 80, "오늘 D열")
		mode = p.combo(752, y+rowStep+2*validationStep, 240, []string{"시간대 (오전/오후/종일)", "진행 상태"}, 0)
	})
	if s.DayCountMode == "business" {
		count.choose(1)
	}
	if s.CompanyTodayColDMode == "status" {
		mode.choose(1)
	}

	// AI
	p.group = groupAI
	var labels []string
	selected := 0
	for i, option := range aiProviders {
		labels = append(labels, option.name+" — "+option.modelName+" (추론 "+levelKO(option.level)+")")
		if s.AIProvider == option.id {
			selected = i
		}
	}
	y = cardTop
	p.card(cardX, y, cardW, 146)
	p.cardHead(cardX, y, cardW, "공급사 및 모델", "일지 초안 작성에 사용", "")
	p.label(labelX, y+rowStep, 124, "AI 공급사")
	provider := p.combo(fieldX, y+rowStep, 716, labels, selected)
	model := field(y+2*rowStep, "모델 · 추론 수준", aiProviders[selected].modelLabel(), co.ES_READONLY)
	provider.change = func() {
		model.set(aiProviders[provider.index()].modelLabel())
	}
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
		choose := func(c *control, old, current string, options []string) {
			if old != current && c.index() == slices.Index(options, old) {
				if i := slices.Index(options, current); i >= 0 {
					c.choose(i)
				}
			}
		}
		choose(count, s.DayCountMode, v.DayCountMode, dayCountModes)
		choose(mode, s.CompanyTodayColDMode, v.CompanyTodayColDMode, columnDModes)
		choose(provider, s.AIProvider, v.AIProvider, aiProviderIDs())
		if s.AIProvider != v.AIProvider {
			provider.change()
		}
		s = v
	}
	y += 146 + cardGap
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
	server, email, syncAuto, bucket, archive := p.syncPreferences(personal, company)

	// 연동: one Flow card. The address and key rows apply only to direct calls.
	p.group = groupLinks
	modes := flowModes
	var flowMode *control
	direct := func() bool { return flowMode != nil && modes[max(flowMode.index(), 0)] == domain.FlowDirect }
	pocket := func() bool { return !direct() }
	y = cardTop
	p.when(pocket, func() { p.card(cardX, y, cardW, 146) })
	p.when(direct, func() { p.card(cardX, y, cardW, 238) })
	p.cardHead(cardX, y, cardW, "Flow", "업무 게시와 일정 연동", flowTip)
	p.label(labelX, y+rowStep, 124, "연동 방식")
	flowMode = p.combo(fieldX, y+rowStep, 716, []string{"PocketBase 서버", "PC 직접 호출", "사용 안 함"}, max(0, slices.Index(modes, s.FlowMode)))
	flowMode.change = p.reshow
	project := field(y+2*rowStep, "기본 프로젝트", s.FlowDefaultProject).cue("게시 대상 프로젝트 · 항목별로 변경할 수 있습니다")
	var flowURL *control
	p.when(direct, func() {
		flowURL = field(y+3*rowStep, "Flow 기본 URL", s.FlowBaseURL).cue("보안 연결 주소 (https://)")
		p.label(labelX, y+4*rowStep, 124, "Flow API 키")
		keys = append(keys, p.secretField(y+4*rowStep, platform.FlowToken))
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
	p.card(cardX, y, cardW, 230+notes*22)
	p.cardHead(cardX, y, cardW, "버전 및 자동 업데이트", "서명을 확인한 뒤 설치", "")
	p.label(labelX, y+rowStep, 124, "현재 버전")
	p.text(fieldX, y+rowStep, 300, fieldH, "v"+strings.TrimPrefix(p.version, "v"), fontBodyBold, ink)
	repo := field(y+2*rowStep, "GitHub 저장소", domain.NormalizeUpdateRepository(s.UpdateRepository))
	repo.cue(domain.DefaultUpdateRepository)
	auto := p.check(fieldX, y+139, 420, "시작할 때 자동으로 새 버전 확인", s.AutoCheckUpdates)
	check := p.button(fieldX, y+176, 124, updateCheck, false, func() { p.checkUpdate(repo.value(), false) })
	install := p.button(fieldX+132, y+176, 124, updateInstall, false, func() {
		if run := p.activeUpdate; run != nil {
			if run.install && !run.applying {
				run.cancel()
				p.updateMessage(updateCanceling)
			}
			return
		}
		p.checkUpdate(repo.value(), true)
	})
	p.dynamic(fieldX+272, y+176, 444, fieldH, fontCaption, labelInk, 0, func() string { return p.updateStatus })
	note := y + 224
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
			TrayIcon: tray.checked(), MinimizeToTray: minimize.checked(),
			OutputRootDir: root.value(), OutputFolderPattern: pattern.value(),
			PersonalTemplatePath: personal.value(), CompanyTemplatePath: company.value(),
			CompanyFilenamePattern: filename.value(), AuthorName: author.value(), HireDate: hire.value(),
			SyncEnabled: syncAuto.checked(), AutoUploadS3: archive.checked(),
			S3Bucket: bucket.value(), PocketBaseURL: server.value(), PocketBaseEmail: email.value(),
			FlowBaseURL: flowURL.value(), FlowDefaultProject: project.value(),
			UpdateRepository: repo.value(), AutoCheckUpdates: auto.checked(),
		}
		pick := func(c *control, options []string) string {
			if i := c.index(); i >= 0 && i < len(options) {
				return options[i]
			}
			return ""
		}
		f.DayCountMode, f.CompanyTodayColDMode = pick(count, dayCountModes), pick(mode, columnDModes)
		f.AIProvider, f.FlowMode = pick(provider, aiProviderIDs()), pick(flowMode, modes)
		for _, k := range keys {
			f.SecretEdits = f.SecretEdits || k.edited()
		}
		return f
	}
	// inputs are the controls of settingsForm fields that validation can
	// point at.
	inputs := map[string]*control{
		"OutputRootDir": root, "CompanyFilenamePattern": filename, "AuthorName": author, "HireDate": hire,
		"S3Bucket": bucket, "PocketBaseURL": server, "PocketBaseEmail": email,
		"PersonalTemplatePath": personal, "CompanyTemplatePath": company,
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
		// looks like a success.
		fail := func(err error, c *control, field string) bool {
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
			p.warn(err)
			return false
		}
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
			form := p.form()
			if bad := validateSettings(form); bad != nil {
				return fail(ko(bad.Msg), inputs[bad.Field], bad.Field)
			}
			next := p.settings
			next.SyncEnabled = form.SyncEnabled
			next.S3Bucket = form.S3Bucket
			next.AutoUploadS3 = form.AutoUploadS3
			next.FlowMode = modes[max(flowMode.index(), 0)]
			next.FlowBaseURL = form.FlowBaseURL
			next.FlowDefaultProject = form.FlowDefaultProject
			next.PocketBaseURL = domain.NormalizePocketBaseURL(form.PocketBaseURL)
			next.PocketBaseEmail = form.PocketBaseEmail
			if p.syncStatus.LoggedIn && (next.PocketBaseURL != p.settings.PocketBaseURL || next.PocketBaseEmail != p.settings.PocketBaseEmail) {
				field := "PocketBaseURL"
				if next.PocketBaseURL == p.settings.PocketBaseURL {
					field = "PocketBaseEmail"
				}
				return fail(ko("서버 주소나 이메일을 변경하려면 먼저 로그아웃해 주세요."), inputs[field], field)
			}
			next.OutputRootDir = form.OutputRootDir
			next.OutputFolderPattern = form.OutputFolderPattern
			next.MinimizeToTray = form.MinimizeToTray
			next.CloseToTray = form.CloseToTray
			next.TrayIcon = form.TrayIcon
			next.PersonalTemplatePath = form.PersonalTemplatePath
			next.CompanyTemplatePath = form.CompanyTemplatePath
			next.CompanyFilenamePattern = form.CompanyFilenamePattern
			next.AuthorName = form.AuthorName
			next.HireDate = form.HireDate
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
			next.DayCountMode = form.DayCountMode
			next.CompanyTodayColDMode = form.CompanyTodayColDMode
			next.AIProvider = aiProviders[max(provider.index(), 0)].id
			next.AIModel = domain.ModelForProvider(next.AIProvider)
			next.UpdateRepository = domain.NormalizeUpdateRepository(form.UpdateRepository)
			next.AutoCheckUpdates = form.AutoCheckUpdates
			creds := platform.Credentials{Store: p.store}
			// Stored credentials may include environment fallbacks. Only send
			// a provider when the user explicitly entered or cleared its key.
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
			if next.TrayIcon != p.trayAdded {
				op := uintptr(deleteIcon)
				if next.TrayIcon {
					op = addIcon
				}
				if err := p.tray(op); err != nil {
					return fail(err, nil, "")
				}
			}
			if err := p.store.UpdateSettings(func(current *domain.AppSettings) {
				// A pull can commit before its UI notification is processed.
				mergeSyncedSettings(&next, s, *current)
				managed.apply(&next, raw)
				*current = next
			}); err != nil {
				return fail(step("설정을 저장하지 못했습니다.", err), nil, "")
			}
			if next.FlowMode != p.settings.FlowMode || next.FlowBaseURL != p.settings.FlowBaseURL || updates.Flow != nil {
				p.discard(flowTab)
			}
			p.settings = next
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
			repo.EnableWindow(run == nil)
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
	if next.DayCountMode == shown.DayCountMode {
		next.DayCountMode = current.DayCountMode
	}
	if next.CompanyTodayColDMode == shown.CompanyTodayColDMode {
		next.CompanyTodayColDMode = current.CompanyTodayColDMode
	}
	if next.AIProvider == shown.AIProvider {
		next.AIProvider, next.AIModel = current.AIProvider, current.AIModel
	}
	if next.PersonalTemplatePath == shown.PersonalTemplatePath {
		next.PersonalTemplatePath = current.PersonalTemplatePath
	}
	if next.CompanyTemplatePath == shown.CompanyTemplatePath {
		next.CompanyTemplatePath = current.CompanyTemplatePath
	}
	next.AlarmEscalateMinutes = current.AlarmEscalateMinutes
}

// checkUpdate runs a manual check or install with the repository in the form.
// A repository the user typed is kept right away, so it is not lost when the
// app restarts before the settings page is saved.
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
	client := updater.Client{Repository: repo, PublicKey: key, LogPath: filepath.Join(a.DataDir, "logs", "updater.log")}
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
