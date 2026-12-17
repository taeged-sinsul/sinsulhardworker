package ui

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"path/filepath"
	"regexp"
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

const settingsSaved = "● 설정이 저장되었습니다."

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
	tabs = p.tabBar(248, 64, 888, []string{"일반", "템플릿", "AI", "동기화", "연동", "업데이트"}, []int{64, 80, 56, 80, 64, 92}, selectTab)
	p.active = max(1, p.active)
	tabs[p.active-1].selected = true
	field := func(y int, title, value string, extra ...co.ES) *control {
		p.label(labelX, y, fieldX-labelX-8, title)
		return p.edit(fieldX, y, contentR-20-fieldX, fieldH, value, extra...)
	}

	// 일반
	p.group = 1
	p.card(248, 116, 888, 152)
	p.title(268, 130, 300, "동작")
	startup := p.check(268, 160, 330, "Windows 시작 시 실행", s.StartWithWindows)
	startup.EnableWindow(!p.Isolated)
	closeTray := p.check(268, 192, 330, "닫을 때 트레이로 보내기", s.CloseToTray)
	hidden := p.check(268, 224, 330, "로그인 시 트레이에서 조용히 시작", s.StartHiddenInTray)
	hidden.EnableWindow(!p.Isolated)
	var tray, minimize *control
	p.prop(func() {
		tray = p.check(692, 160, 330, "트레이 아이콘 표시", s.TrayIcon)
		minimize = p.check(692, 192, 330, "최소화 시 트레이로 보내기", s.MinimizeToTray)
	})
	tray.click = func() { closeTray.EnableWindow(tray.checked()); minimize.EnableWindow(tray.checked()) }
	tray.click()

	p.card(248, 280, 888, 150)
	p.title(268, 294, 300, "저장 경로")
	p.label(labelX, 326, 124, "출력 폴더")
	root := p.edit(fieldX, 326, 544, fieldH, s.OutputRootDir).cue("예: C:\\업무일지")
	p.right(func() {
		p.button(952, 326, 84, "찾아보기", false, func() {
			if v := p.pickFolder("일지를 저장할 출력 폴더 선택", root.value()); v != "" {
				root.set(v)
			}
		})
		p.button(1044, 326, 72, "열기", false, func() {
			if filepath.IsAbs(root.value()) {
				if err := os.MkdirAll(root.value(), 0700); err != nil {
					p.warn(step("출력 폴더를 만들지 못했습니다.", err))
					return
				}
			}
			p.folder(root.value())
		})
	})
	pattern := field(372, "폴더 이름 규칙", s.OutputFolderPattern)

	extra := 0
	if p.Isolated {
		extra = 22
	}
	p.card(248, 442, 888, 120+extra)
	p.title(268, 456, 300, "데이터")
	p.label(labelX, 488, 124, "데이터 폴더")
	p.edit(fieldX, 488, 636, fieldH, p.DataDir, co.ES_READONLY)
	p.right(func() {
		p.button(1044, 488, 72, "열기", false, func() { p.folder(p.DataDir) })
	})
	p.caption(fieldX, 530, 716, 20, "매일 로컬 백업을 만들고 최근 7개를 보관합니다.")
	if p.Isolated {
		p.caption(fieldX, 552, 716, 20, "테스트 환경에서는 Windows 시작 설정과 업데이트 설치를 사용할 수 없습니다.")
	}

	// 템플릿
	p.group = 2
	p.card(248, 116, 888, 170)
	p.title(268, 130, 300, "템플릿 파일")
	p.label(labelX, 162, 124, "개인 템플릿 (.md)")
	personal := p.edit(fieldX, 162, 544, fieldH, s.PersonalTemplatePath).cue("선택 사항 · Markdown 템플릿")
	p.label(labelX, 208, 124, "회사 템플릿 (.xlsx)")
	company := p.edit(fieldX, 208, 544, fieldH, s.CompanyTemplatePath).cue("일일 업무 보고 엑셀 양식")
	p.right(func() {
		p.button(952, 162, 84, "찾아보기", false, func() {
			if v := p.pickFile("개인 템플릿 선택", personal.value(), "Markdown 문서 (*.md)", "*.md"); v != "" {
				personal.set(v)
			}
		})
		p.button(952, 208, 84, "찾아보기", false, func() {
			if v := p.pickFile("회사 템플릿 선택", company.value(), "Excel 통합 문서 (*.xlsx)", "*.xlsx"); v != "" {
				company.set(v)
			}
		})
		p.button(1044, 208, 72, "검사", false, func() {
			path := company.value()
			if path == "" {
				p.warn(ko("회사 템플릿(.xlsx) 파일을 먼저 선택해 주세요."))
				return
			}
			p.message("템플릿 검사 중…")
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
	p.caption(fieldX, 252, 716, 20, templateCopyNote)

	p.card(248, 300, 888, 220)
	p.title(268, 314, 300, "보고서 규칙")
	filename := field(346, "회사 파일 이름 규칙", s.CompanyFilenamePattern)
	p.label(labelX, 392, 124, "작성자")
	var author, hire, count, mode *control
	p.left(func() {
		author = p.edit(fieldX, 392, 240, fieldH, s.AuthorName).cue("이름")
		p.label(668, 392, 80, "입사일")
		hire = p.edit(752, 392, 160, fieldH, s.HireDate).cue("YYYY-MM-DD")
		p.label(labelX, 438, 124, "일수 계산")
		count = p.combo(fieldX, 438, 240, []string{"달력일", "영업일 (월~금)"}, 0)
		p.label(668, 438, 80, "오늘 D열")
		mode = p.combo(752, 438, 240, []string{"시간대 (오전/오후/종일)", "진행 상태"}, 0)
	})
	if s.DayCountMode == "business" {
		count.choose(1)
	}
	if s.CompanyTodayColDMode == "status" {
		mode.choose(1)
	}
	p.caption(fieldX, 482, 716, 20, "파일 이름에 {author}, {yymmdd}, {yyyy-mm-dd} 같은 치환자를 쓸 수 있습니다.")

	// AI
	p.group = 3
	var labels []string
	selected := 0
	for i, option := range aiProviders {
		labels = append(labels, option.name+" — "+option.modelName+" (추론 "+levelKO(option.level)+")")
		if s.AIProvider == option.id {
			selected = i
		}
	}
	p.card(248, 116, 888, 150)
	p.title(268, 130, 300, "공급사 및 모델")
	p.label(labelX, 162, 124, "AI 공급사")
	provider := p.combo(fieldX, 162, 716, labels, selected)
	model := field(208, "모델 · 추론 수준", aiProviders[selected].modelLabel(), co.ES_READONLY)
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
	p.card(248, 280, 888, 226)
	p.title(268, 294, 400, "API 키 (DPAPI 암호화)")
	var keys []*secretField
	for i, option := range aiProviders {
		y := 326 + i*46
		p.label(labelX, y, 124, option.name+" API 키")
		keys = append(keys, p.secretField(y, option.key))
	}
	p.caption(fieldX, 422, 716, 20, "키는 이 PC에 암호화해 저장하며, 로그인 중 변경하면 서버에도 저장합니다. 빈칸은 기존 키를 유지합니다.")
	p.caption(fieldX, 444, 716, 20, "키가 있으면 일지 작성 시 개인 메모와 이전 일지를 선택한 공급사로 보냅니다.")
	p.caption(fieldX, 466, 716, 20, "키가 없으면 인터넷 연결 없이 오프라인 초안을 작성합니다.")

	p.group = 4
	server, email, syncAuto, bucket, archive := p.syncPreferences(personal, company)
	p.group = 5
	p.card(248, 116, 888, 204)
	p.title(268, 132, 400, "Flow 연동")
	modes := flowModes
	p.label(labelX, 170, 124, "Flow 연동 방식")
	flowMode := p.combo(fieldX, 170, 716, []string{"PocketBase 서버", "PC 직접 호출", "사용 안 함"}, max(0, slices.Index(modes, s.FlowMode)))
	project := field(220, "기본 프로젝트", s.FlowDefaultProject).cue("게시 대상 프로젝트 · 항목별로 변경할 수 있습니다")
	p.caption(fieldX, 270, 716, 22, "서버 방식은 로그인한 계정의 연동 설정을 사용합니다.")
	p.card(248, 334, 888, 222)
	p.title(268, 350, 450, "Flow API 설정")
	flowURL := field(390, "Flow 기본 URL", s.FlowBaseURL).cue("보안 연결 주소")
	p.label(labelX, 438, 124, "Flow API 키")
	keys = append(keys, p.secretField(438, platform.FlowToken))
	p.caption(fieldX, 488, 716, 22, "개인 키는 이 PC에 암호화해 저장하며, PocketBase에 로그인하면 서버와 동기화합니다.")
	p.caption(fieldX, 514, 716, 22, "기본 주소는 PC 직접 호출 방식에서 사용합니다. 빈칸은 기존 키를 유지합니다.")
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
	prior := p.refreshSettings
	p.refreshSettings = func() {
		prior()
		for _, k := range keys {
			k.reload(platform.Credentials{Store: p.store})
		}
	}
	// 업데이트
	p.group = 6
	notes := 0
	if p.UpdateKey == "" {
		notes++
	}
	if p.Isolated {
		notes++
	}
	p.card(248, 116, 888, 230+notes*22)
	p.title(268, 130, 300, "버전 및 자동 업데이트")
	p.label(labelX, 162, 124, "현재 버전")
	p.text(fieldX, 162, 300, fieldH, "v"+strings.TrimPrefix(p.version, "v"), fontBodyBold, ink)
	repo := field(208, "GitHub 저장소", domain.NormalizeUpdateRepository(s.UpdateRepository))
	repo.cue(domain.DefaultUpdateRepository)
	auto := p.check(fieldX, 255, 420, "시작할 때 자동으로 새 버전 확인", s.AutoCheckUpdates)
	check := p.button(fieldX, 292, 124, updateCheck, false, func() { p.checkUpdate(repo.value(), false) })
	install := p.button(fieldX+132, 292, 124, updateInstall, false, func() {
		if run := p.activeUpdate; run != nil {
			if run.install && !run.applying {
				run.cancel()
				p.updateMessage(updateCanceling)
			}
			return
		}
		p.checkUpdate(repo.value(), true)
	})
	p.dynamic(fieldX+272, 292, 444, fieldH, fontCaption, blue, 0, func() string { return p.updateStatus })
	y := 340
	if p.UpdateKey == "" {
		p.caption(fieldX, y, 716, 20, updateNoKey)
		y += 22
	}
	if p.Isolated {
		p.caption(fieldX, y, 716, 20, updateIsolated)
	}

	// The form as shown, compared with the saved settings when leaving the page.
	p.form = func() settingsForm {
		f := settingsForm{
			StartWithWindows: startup.checked(), CloseToTray: closeTray.checked(), StartHiddenInTray: hidden.checked(),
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
			f.SecretEdits = f.SecretEdits || k.clearing || k.input.value() != ""
		}
		return f
	}
	// showTemplate brings a template input into view after a failed save.
	showTemplate := func(c *control) {
		p.selectGroup(1)
		c.SetFocus()
	}

	// Footer actions.
	p.group = 0
	reset := func() { p.discard(settingsTab); p.navigateGroup(settingsTab, p.active) }
	p.right(func() {
		p.notice = p.statusText(552, 612, 380) // wide enough for the key sync failure notice
		var save *control
		// saveForm reports whether the settings were saved. Every refusal is
		// shown in a message box, so a failed save never looks like a success.
		p.saveForm = func() bool {
			if p.syncBusy {
				p.warn(ko(settingsSaveBusy))
				return false
			}
			if run := p.activeUpdate; run != nil && run.install {
				p.warn(ko(settingsSaveUpdating))
				return false
			}
			next := p.settings
			next.SyncEnabled = syncAuto.checked()
			next.S3Bucket = bucket.value()
			if !regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`).MatchString(next.S3Bucket) {
				p.warn(ko("S3 버킷 이름은 영문 소문자와 숫자, 붙임표로 3~63자 이내로 입력해 주세요. 처음과 끝에는 붙임표를 쓸 수 없습니다."))
				return false
			}
			next.AutoUploadS3 = archive.checked()
			next.FlowMode = modes[flowMode.index()]
			next.FlowBaseURL = flowURL.value()
			next.FlowDefaultProject = project.value()
			next.PocketBaseURL = domain.NormalizePocketBaseURL(server.value())
			next.PocketBaseEmail = email.value()
			if p.syncStatus.LoggedIn && (next.PocketBaseURL != p.settings.PocketBaseURL || next.PocketBaseEmail != p.settings.PocketBaseEmail) {
				p.warn(ko("서버 주소나 이메일을 변경하려면 먼저 로그아웃해 주세요."))
				return false
			}
			next.OutputRootDir = root.value()
			next.OutputFolderPattern = pattern.value()
			next.MinimizeToTray = minimize.checked()
			next.CloseToTray = closeTray.checked()
			next.TrayIcon = tray.checked()
			next.PersonalTemplatePath = personal.value()
			next.CompanyTemplatePath = company.value()
			next.CompanyFilenamePattern = filename.value()
			next.AuthorName = author.value()
			next.HireDate = hire.value()
			if !filepath.IsAbs(next.OutputRootDir) {
				p.warn(ko("출력 폴더는 C:\\업무일지 처럼 전체 경로로 입력해 주세요."))
				return false
			}
			if !strings.EqualFold(filepath.Ext(next.CompanyFilenamePattern), ".xlsx") || strings.ContainsAny(next.CompanyFilenamePattern+next.AuthorName, "/\\") {
				p.warn(ko("회사 파일 이름 규칙은 .xlsx로 끝나야 하며, 이름과 규칙에 / 또는 \\ 를 쓸 수 없습니다."))
				return false
			}
			if next.HireDate != "" {
				if _, err := time.Parse(time.DateOnly, next.HireDate); err != nil {
					p.warn(ko("입사일은 YYYY-MM-DD 형식으로 입력해 주세요. 예: 2024-03-02"))
					return false
				}
			}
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
					p.warn(err)
					return false
				}
			case 0:
				// Declined: keep every edit and point at the personal template.
				p.message(friendlyErrorKO("", err))
				showTemplate(personal)
				return false
			case 1:
				p.warn(ko(companyTemplateMissing))
				showTemplate(company)
				return false
			}
			next.DayCountMode = dayCountModes[count.index()]
			next.CompanyTodayColDMode = columnDModes[mode.index()]
			next.AIProvider = aiProviders[provider.index()].id
			next.AIModel = domain.ModelForProvider(next.AIProvider)
			next.UpdateRepository = domain.NormalizeUpdateRepository(repo.value())
			next.AutoCheckUpdates = auto.checked()
			creds := platform.Credentials{Store: p.store}
			// Stored credentials may include environment fallbacks. Only send
			// a provider when the user explicitly entered or cleared its key.
			var updates syncengine.KeysUpdate
			for i, target := range []**string{&updates.OpenAI, &updates.Gemini, &updates.Flow} {
				value, err := keys[i].save(creds)
				if err != nil {
					p.warn(step("API 키를 저장하지 못했습니다.", err))
					return false
				}
				*target = value
			}
			next.StartHiddenInTray = hidden.checked()
			if !p.Isolated && (startup.checked() != next.StartWithWindows || startup.checked() && next.StartHiddenInTray != p.settings.StartHiddenInTray) {
				if err := next.ApplyStartup(platform.Startup{ShowWindow: !next.StartHiddenInTray}, startup.checked()); err != nil {
					p.warn(step("Windows 시작 설정을 바꾸지 못했습니다.", err))
					return false
				}
			}
			if next.TrayIcon != p.trayAdded {
				op := uintptr(deleteIcon)
				if next.TrayIcon {
					op = addIcon
				}
				if err := p.tray(op); err != nil {
					p.warn(err)
					return false
				}
			}
			if err := p.store.UpdateSettings(func(current *domain.AppSettings) {
				// A pull can commit before its UI notification is processed.
				mergeSyncedSettings(&next, s, *current)
				managed.apply(&next, raw)
				*current = next
			}); err != nil {
				p.warn(step("설정을 저장하지 못했습니다.", err))
				return false
			}
			if next.FlowMode != p.settings.FlowMode || next.FlowBaseURL != p.settings.FlowBaseURL || updates.Flow != nil {
				p.discard(flowTab)
			}
			p.settings = next
			// Superseded copies go only after the new paths are saved. Failure
			// leaves an unused file behind and is not worth interrupting the save.
			_ = syncengine.PruneTemplates(p.DataDir, syncengine.PersonalTemplate, next.PersonalTemplatePath)
			_ = syncengine.PruneTemplates(p.DataDir, syncengine.CompanyTemplate, next.CompanyTemplatePath)
			p.triggerSync()
			var upload *[2]string
			if managed.changed {
				upload = &[2]string{next.PersonalTemplatePath, next.CompanyTemplatePath}
			}
			p.applySyncSettings(updates, upload)
			reset()
			// reset can leave no settings page when its flush fails.
			p.settingsNotice(settingsSaved)
			p.message(settingsSaved)
			return true
		}
		save = p.button(942, 612, 92, "저장", true, func() { p.saveForm() })
		p.button(1044, 612, 92, "취소", false, reset)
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
	switch a.ask(settingsUnsavedAsk) {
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
