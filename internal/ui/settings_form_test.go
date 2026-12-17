package ui

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"sinsulhardworker/internal/domain"
	syncengine "sinsulhardworker/internal/sync"
)

var testProviders = []string{"openai", "gemini"}

// shownForm is what a freshly built settings page shows for s: trimmed
// inputs, the normalized update repository and combo box fallbacks.
func shownForm(s domain.AppSettings) settingsForm {
	f := savedForm(s)
	for _, v := range []*string{&f.OutputRootDir, &f.OutputFolderPattern, &f.PersonalTemplatePath, &f.CompanyTemplatePath,
		&f.CompanyFilenamePattern, &f.AuthorName, &f.HireDate, &f.S3Bucket, &f.PocketBaseURL, &f.PocketBaseEmail,
		&f.FlowBaseURL, &f.FlowDefaultProject} {
		*v = strings.TrimSpace(*v)
	}
	f.UpdateRepository = domain.NormalizeUpdateRepository(s.UpdateRepository)
	f.DayCountMode = choice(s.DayCountMode, dayCountModes)
	f.CompanyTodayColDMode = choice(s.CompanyTodayColDMode, columnDModes)
	f.FlowMode = choice(s.FlowMode, flowModes)
	f.AIProvider = choice(s.AIProvider, testProviders)
	return f
}

func TestUnsavedSettingsIgnoresNormalizedDefaults(t *testing.T) {
	dir := t.TempDir()
	defaults := domain.Defaults()
	defaults.OutputRootDir = filepath.Join(dir, "out")
	legacy := defaults
	// Settings saved by older builds or never touched.
	legacy.UpdateRepository, legacy.PocketBaseURL = "", ""
	legacy.DayCountMode, legacy.CompanyTodayColDMode, legacy.AIProvider, legacy.FlowMode = "", "unknown", "", ""
	legacy.AuthorName, legacy.S3Bucket = " 홍길동 ", "shw-archive "
	legacy.OutputRootDir = filepath.Join(dir, "out") + string(filepath.Separator)
	legacy.CompanyTemplatePath = filepath.Join(dir, "templates", "회사.xlsx")
	for name, s := range map[string]domain.AppSettings{"defaults": defaults, "legacy": legacy} {
		form := shownForm(s)
		if unsavedSettings(form, s, testProviders) {
			t.Errorf("%s: untouched form reported as unsaved: %+v", name, form)
		}
		// The repository and server cue text stand for the defaults.
		form.UpdateRepository, form.PocketBaseURL = " ", ""
		if unsavedSettings(form, s, testProviders) {
			t.Errorf("%s: blank repository or server reported as unsaved", name)
		}
		form.UpdateRepository, form.PocketBaseURL = domain.DefaultUpdateRepository, domain.DefaultPocketBaseURL+"/"
		if unsavedSettings(form, s, testProviders) {
			t.Errorf("%s: default repository or server reported as unsaved", name)
		}
	}
	if runtime.GOOS == "windows" {
		form := shownForm(legacy)
		form.CompanyTemplatePath = strings.ToUpper(form.CompanyTemplatePath)
		if unsavedSettings(form, legacy, testProviders) {
			t.Error("case-only template path difference reported as unsaved")
		}
	}

	for name, edit := range map[string]func(*settingsForm){
		"personal template": func(f *settingsForm) { f.PersonalTemplatePath = filepath.Join(dir, "개인.md") },
		"company template":  func(f *settingsForm) { f.CompanyTemplatePath = filepath.Join(dir, "다른.xlsx") },
		"filename rule":     func(f *settingsForm) { f.CompanyFilenamePattern = "보고_{yymmdd}.xlsx" },
		"author":            func(f *settingsForm) { f.AuthorName = "김철수" },
		"hire date":         func(f *settingsForm) { f.HireDate = "2024-03-02" },
		"day count":         func(f *settingsForm) { f.DayCountMode = "business" },
		"column d":          func(f *settingsForm) { f.CompanyTodayColDMode = columnDModes[1] },
		"ai provider":       func(f *settingsForm) { f.AIProvider = "gemini" },
		"api key":           func(f *settingsForm) { f.SecretEdits = true },
		"sync":              func(f *settingsForm) { f.SyncEnabled = !f.SyncEnabled },
		"bucket":            func(f *settingsForm) { f.S3Bucket = "other-bucket" },
		"server":            func(f *settingsForm) { f.PocketBaseURL = "pb.example" },
		"email":             func(f *settingsForm) { f.PocketBaseEmail = "user@example.test" },
		"flow mode":         func(f *settingsForm) { f.FlowMode = domain.FlowDisabled },
		"flow url":          func(f *settingsForm) { f.FlowBaseURL = "https://flow.example" },
		"flow project":      func(f *settingsForm) { f.FlowDefaultProject = "업무" },
		"update repository": func(f *settingsForm) { f.UpdateRepository = "owner/repo" },
		"auto update":       func(f *settingsForm) { f.AutoCheckUpdates = !f.AutoCheckUpdates },
		"output folder":     func(f *settingsForm) { f.OutputRootDir = filepath.Join(dir, "elsewhere") },
		"tray":              func(f *settingsForm) { f.TrayIcon = !f.TrayIcon },
		"startup":           func(f *settingsForm) { f.StartWithWindows = !f.StartWithWindows },
	} {
		form := shownForm(legacy)
		edit(&form)
		if !unsavedSettings(form, legacy, testProviders) {
			t.Errorf("%s edit not detected", name)
		}
	}
}

func TestInspectedTemplateMarksUnsavedPath(t *testing.T) {
	dir := t.TempDir()
	saved := filepath.Join(dir, "templates", "company.xlsx")
	const summary = "템플릿 정상 · 시트 '일일보고'"
	if got := inspectedTemplateKO(summary, saved, saved); got != summary {
		t.Fatal(got)
	}
	if got := inspectedTemplateKO(summary, filepath.Join(dir, "templates", ".", "company.xlsx"), saved); got != summary {
		t.Fatal("cleaned path marked", got)
	}
	picked := filepath.Join(dir, "downloads", "회사 양식.xlsx")
	for _, savedPath := range []string{saved, ""} {
		got := inspectedTemplateKO(summary, picked, savedPath)
		if got != summary+" · 저장 전" {
			t.Fatal(got)
		}
		assertKorean(t, got)
	}
	if runtime.GOOS == "windows" && inspectedTemplateKO(summary, strings.ToUpper(saved), saved) != summary {
		t.Fatal("case-only difference marked on Windows")
	}
	if unsavedCompanyTemplate(" ", saved) || unsavedCompanyTemplate(saved, saved) || !unsavedCompanyTemplate(picked, "") {
		t.Fatal("unsavedCompanyTemplate")
	}
}

func TestImportTemplatesOrClearMissingPersonal(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	company := filepath.Join(dir, "회사 양식.xlsx")
	if err := os.WriteFile(company, []byte("company workbook bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(dir, "없는 개인 양식.md")

	// Declined: nothing is imported and the form is kept.
	asked := 0
	form := [2]string{gone, company}
	_, err := importTemplatesOrClear(dataDir, &form, func() bool { asked++; return false })
	if asked != 1 || missingTemplate(err) != 0 || form != [2]string{gone, company} {
		t.Fatal("declined", asked, err, form)
	}
	if got := friendlyErrorKO("", err); got != "개인 템플릿을 앱 폴더에 저장하지 못했습니다. 지정한 파일 또는 폴더를 찾을 수 없습니다." {
		t.Fatal(got)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "templates")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("declined import copied a template", err)
	}

	// Accepted: the personal path is cleared and the company template saved.
	managed, err := importTemplatesOrClear(dataDir, &form, func() bool { asked++; return true })
	if err != nil || asked != 2 || form[0] != "" || form[1] != company {
		t.Fatal("accepted", err, asked, form)
	}
	if managed.paths[0] != "" || !managed.changed || filepath.Dir(managed.paths[1]) != filepath.Join(dataDir, "templates") ||
		!strings.HasPrefix(filepath.Base(managed.paths[1]), syncengine.CompanyTemplate+"-") {
		t.Fatal("company template not imported", managed)
	}
	next := domain.AppSettings{PersonalTemplatePath: form[0], CompanyTemplatePath: form[1]}
	managed.apply(&next, form)
	if next.PersonalTemplatePath != "" || next.CompanyTemplatePath != managed.paths[1] {
		t.Fatal("apply", next)
	}

	// A missing company template is reported without asking about the personal one.
	form = [2]string{"", filepath.Join(dir, "없는 회사 양식.xlsx")}
	_, err = importTemplatesOrClear(dataDir, &form, func() bool { t.Fatal("asked"); return false })
	if missingTemplate(err) != 1 {
		t.Fatal("company", err)
	}
	// Both missing: after clearing the personal template the company one still fails.
	form = [2]string{gone, filepath.Join(dir, "없는 회사 양식.xlsx")}
	_, err = importTemplatesOrClear(dataDir, &form, func() bool { return true })
	if missingTemplate(err) != 1 || form[0] != "" {
		t.Fatal("both", err, form)
	}
	// Other failures are not treated as missing files.
	form = [2]string{filepath.Join(dir, "개인.txt"), company}
	if _, err = importTemplatesOrClear(dataDir, &form, func() bool { t.Fatal("asked"); return false }); err == nil || missingTemplate(err) != -1 {
		t.Fatal("bad extension", err)
	}
	if missingTemplate(nil) != -1 || missingTemplate(os.ErrNotExist) != -1 {
		t.Fatal("missingTemplate")
	}
}

func TestSettingsMessagesKO(t *testing.T) {
	for _, s := range []string{personalTemplateMissingAsk, companyTemplateMissing, settingsSaveBusy, settingsSaveUpdating, settingsUnsavedAsk, templateUnsavedHint, templateUnsavedSuffix} {
		assertKorean(t, s)
	}
}
