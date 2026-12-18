package ui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"sinsulhardworker/internal/domain"
	syncengine "sinsulhardworker/internal/sync"
)

var testProviders = []string{"openai", "gemini"}

// shownForm is what a freshly built settings page shows for s: trimmed
// inputs, the normalized update repository and combo box fallbacks.
func shownForm(s domain.AppSettings) settingsForm {
	f := savedForm(s)
	for _, v := range []*string{&f.PersonalTemplatePath, &f.CompanyTemplatePath,
		&f.AuthorName, &f.HireDate, &f.S3Bucket, &f.PocketBaseURL, &f.PocketBaseEmail,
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
	legacy := defaults
	// Settings saved by older builds or never touched.
	legacy.UpdateRepository, legacy.PocketBaseURL = "", ""
	legacy.DayCountMode, legacy.CompanyTodayColDMode, legacy.AIProvider, legacy.FlowMode = "", "unknown", "", ""
	legacy.AuthorName, legacy.S3Bucket = " 홍길동 ", "shw-archive "
	// Output folders and name patterns are no longer settings: a legacy value
	// never marks the form dirty.
	legacy.OutputRootDir = filepath.Join(dir, "out") + string(filepath.Separator)
	legacy.OutputFolderPattern, legacy.CompanyFilenamePattern = "{yyyy}", "보고_{yymmdd}.xlsx"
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
		"startup":           func(f *settingsForm) { f.StartWithWindows = !f.StartWithWindows },
		"close to tray":     func(f *settingsForm) { f.CloseToTray = !f.CloseToTray },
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
	if managed.paths[0] != "" || managed.changed != [2]bool{false, true} || filepath.Dir(managed.paths[1]) != filepath.Join(dataDir, "templates") ||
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
	for _, s := range []string{personalTemplateMissingAsk, companyTemplateMissing, settingsSaveBusy, settingsSaveUpdating, settingsUnsavedAsk, templateUnsavedHint, templateUnsavedSuffix,
		templateCopyHint, dataHint, authorHint, attachmentsSaved, managedOutside, backupTip, apiKeyTip, apiKeyPrivacy, flowTip, syncScopeTip, saveFailedChip, leaveAskTitle, leaveAskBody, leaveSaveKO, leaveDiscardKO,
		fmt.Sprintf(settingsDirtyKO, 3), fmt.Sprintf(savedStampKO, "09:30")} {
		assertKorean(t, s)
	}
	// Startup texts name Windows, the only Latin word they may use.
	for _, s := range []string{startupLabel, startupTip} {
		if !strings.Contains(s, "트레이") {
			t.Errorf("startup text %q does not mention the tray", s)
		}
		assertKorean(t, strings.ReplaceAll(s, "Windows", ""))
	}
	// Hints stay short enough for a card title row.
	for _, s := range []string{templateCopyHint, dataHint, authorHint} {
		if n := utf8.RuneCountInString(s); n > 40 {
			t.Errorf("hint %q has %d characters", s, n)
		}
	}
	// The template note discloses both the local copy and the automatic
	// upload, which also runs while background sync is paused.
	for _, want := range []string{"사본", "원본", "로그인", "자동으로 업로드", "자동 동기화를 꺼 두어도"} {
		if !strings.Contains(templateCopyNote, want) {
			t.Errorf("templateCopyNote lacks %q", want)
		}
	}
}

func TestDiffFieldsAndGroups(t *testing.T) {
	saved := domain.Defaults()
	form := shownForm(saved)
	if got := diffFields(form, saved, testProviders); len(got) != 0 {
		t.Fatal("untouched form has changes", got)
	}
	// Whitespace and normalized defaults are not changes.
	form.AuthorName = " " + saved.AuthorName + " "
	form.UpdateRepository = ""
	if got := diffFields(form, saved, testProviders); len(got) != 0 {
		t.Fatal("normalized values reported", got)
	}
	form.AuthorName, form.HireDate = "김철수", "2024-03-02"
	form.FlowMode, form.S3Bucket = domain.FlowDisabled, "other-bucket"
	form.SecretEdits = true
	got := diffFields(form, saved, testProviders)
	want := []string{"AuthorName", "HireDate", "S3Bucket", "FlowMode", "SecretEdits"}
	if !slices.Equal(got, want) {
		t.Fatal(got)
	}
	groups := map[int]int{}
	for _, f := range got {
		groups[settingsFieldGroup(f)]++
	}
	if groups[groupTemplate] != 2 || groups[groupSync] != 1 || groups[groupLinks] != 1 || groups[0] != 1 {
		t.Fatal("groups", groups)
	}
	// Every form field except SecretEdits belongs to a sub-tab.
	typ := reflect.TypeOf(settingsForm{})
	for i := range typ.NumField() {
		name := typ.Field(i).Name
		if g := settingsFieldGroup(name); (g == 0) != (name == "SecretEdits") || g > groupUpdate {
			t.Errorf("%s in group %d", name, g)
		}
	}
	if unsavedSettings(form, saved, testProviders) != (len(got) > 0) {
		t.Fatal("diffFields disagrees with unsavedSettings")
	}
	for _, name := range []string{"OutputRootDir", "OutputFolderPattern", "CompanyFilenamePattern"} {
		if _, ok := typ.FieldByName(name); ok {
			t.Errorf("%s is a form field; report paths are fixed in the data folder", name)
		}
	}
	// Login startup always launches into the tray, so the form has no
	// separate choice for it and a saved value never marks the page dirty.
	if _, ok := typ.FieldByName("StartHiddenInTray"); ok {
		t.Fatal("StartHiddenInTray is a form field")
	}
	quiet := saved
	quiet.StartHiddenInTray = !quiet.StartHiddenInTray
	if got := diffFields(shownForm(saved), quiet, testProviders); len(got) != 0 {
		t.Fatal("StartHiddenInTray reported", got)
	}
	// Close to tray is off by default and turning it on is an 일반 change.
	if saved.CloseToTray || saved.StartWithWindows {
		t.Fatal("tray close or startup on by default", saved)
	}
	form = shownForm(saved)
	form.CloseToTray = true
	got = diffFields(form, saved, testProviders)
	if !slices.Equal(got, []string{"CloseToTray"}) || settingsFieldGroup(got[0]) != groupGeneral || !unsavedSettings(form, saved, testProviders) {
		t.Fatal("close to tray", got)
	}
	enabled := saved
	enabled.CloseToTray = true
	if got := diffFields(form, enabled, testProviders); len(got) != 0 {
		t.Fatal("saved close to tray still dirty", got)
	}
}

func TestValidateSettings(t *testing.T) {
	valid := shownForm(domain.Defaults())
	valid.S3Bucket, valid.HireDate = "shw-archive", "2024-03-02"
	if bad := validateSettings(valid); bad != nil {
		t.Fatal(bad)
	}
	for _, tc := range []struct {
		field string
		edit  func(*settingsForm)
	}{
		{"AuthorName", func(f *settingsForm) { f.AuthorName = `홍\길동` }},
		{"HireDate", func(f *settingsForm) { f.HireDate = "2024-02-30" }},
		{"HireDate", func(f *settingsForm) { f.HireDate = "2024/13/40" }},
		{"HireDate", func(f *settingsForm) { f.HireDate = "내일" }},
		{"S3Bucket", func(f *settingsForm) { f.S3Bucket = "-Bad" }},
		{"S3Bucket", func(f *settingsForm) { f.S3Bucket = "ab" }},
		{"FlowBaseURL", func(f *settingsForm) { f.FlowMode, f.FlowBaseURL = domain.FlowDirect, "http://flow.example" }},
		{"FlowBaseURL", func(f *settingsForm) { f.FlowMode, f.FlowBaseURL = domain.FlowDirect, "flow.example" }},
		{"FlowBaseURL", func(f *settingsForm) { f.FlowMode, f.FlowBaseURL = domain.FlowDirect, "ftp://flow.example" }},
		{"FlowBaseURL", func(f *settingsForm) { f.FlowMode, f.FlowBaseURL = domain.FlowDirect, "https://:443" }},
		{"FlowBaseURL", func(f *settingsForm) { f.FlowMode, f.FlowBaseURL = domain.FlowDirect, "https://flow.example/?q=x" }},
		{"FlowBaseURL", func(f *settingsForm) { f.FlowMode, f.FlowBaseURL = domain.FlowDirect, "https://flow.example/#a" }},
	} {
		f := valid
		tc.edit(&f)
		bad := validateSettings(f)
		if bad == nil || bad.Field != tc.field {
			t.Errorf("%s: got %v", tc.field, bad)
			continue
		}
		// Product names and address schemes are the only Latin words.
		assertKorean(t, strings.NewReplacer("Flow", "", "URL", "", "https://", "", "http://", "").Replace(bad.Msg))
		if bad.Error() != bad.Msg || invalidShort(bad.Field) == "" || settingsFieldGroup(bad.Field) == 0 {
			t.Errorf("%s: incomplete report", tc.field)
		}
	}
	// The author name has its own message, not a file name rule.
	f := valid
	f.AuthorName = "a/b"
	if bad := validateSettings(f); bad == nil || bad.Msg != "작성자 이름에는 / 또는 \\ 를 쓸 수 없습니다." || strings.Contains(bad.Msg, "규칙") {
		t.Fatal("author message", bad)
	}
	// The first invalid value in form order wins: 템플릿 before 동기화.
	f.S3Bucket = ""
	if bad := validateSettings(f); bad == nil || bad.Field != "AuthorName" {
		t.Fatal("order", bad)
	}
	// An empty hire date is allowed.
	f = valid
	f.HireDate = ""
	if bad := validateSettings(f); bad != nil {
		t.Fatal(bad)
	}
	// Shorthand hire dates are accepted as typed, before any blur.
	for _, v := range []string{"20241012", "2024.10.12", "2024/10/12", "2024년 10월 12일", " 2024-10-12 "} {
		f.HireDate = v
		if bad := validateSettings(f); bad != nil {
			t.Errorf("%q: %v", v, bad)
		}
		if got := normalizeHireDate(v); got != "2024-10-12" {
			t.Errorf("%q normalized to %q", v, got)
		}
	}
	// Flow addresses are checked only for direct calls; blank means not set up.
	f = valid
	for mode, url := range map[string]string{domain.FlowDirect: "", domain.FlowPocketBase: "http://flow.example", domain.FlowDisabled: "nonsense"} {
		f.FlowMode, f.FlowBaseURL = mode, url
		if bad := validateSettings(f); bad != nil {
			t.Errorf("%s %q: %v", mode, url, bad)
		}
	}
	f.FlowMode = domain.FlowDirect
	for _, url := range []string{"https://flow.example/api", " https://flow.example ", "http://localhost:8080", "http://127.0.0.1:9000"} {
		f.FlowBaseURL = url
		if bad := validateSettings(f); bad != nil {
			t.Errorf("%q: %v", url, bad)
		}
	}
	if settingsFieldGroup("FlowBaseURL") != groupLinks || invalidShort("FlowBaseURL") == "" {
		t.Fatal("FlowBaseURL report")
	}
}

// A shorthand hire date that names the saved date is not an unsaved change.
func TestHireDateShorthandNotDirty(t *testing.T) {
	saved := domain.Defaults()
	saved.HireDate = "2024-03-02"
	for _, v := range []string{"20240302", "2024.3.2", "2024-3-2"} {
		form := shownForm(saved)
		form.HireDate = v
		if got := diffFields(form, saved, testProviders); len(got) != 0 {
			t.Errorf("%q reported as %v", v, got)
		}
	}
	form := shownForm(saved)
	form.HireDate = "20240303"
	if got := diffFields(form, saved, testProviders); !slices.Equal(got, []string{"HireDate"}) {
		t.Fatal("changed hire date", got)
	}
	// An invalid value stays as typed and is a change.
	form.HireDate = "2024-13"
	if !unsavedSettings(form, saved, testProviders) {
		t.Fatal("invalid hire date not reported")
	}
}

// The tray icon is always shown and minimizing always hides to it: the form
// has no choice for either, and saved legacy values never mark it dirty.
func TestTrayTogglesRemoved(t *testing.T) {
	typ := reflect.TypeOf(settingsForm{})
	for _, name := range []string{"TrayIcon", "MinimizeToTray"} {
		if _, ok := typ.FieldByName(name); ok {
			t.Errorf("%s is a form field", name)
		}
		if settingsFieldGroup(name) != 0 {
			t.Errorf("%s still belongs to a sub-tab", name)
		}
	}
	saved := domain.Defaults()
	legacy := saved
	legacy.TrayIcon, legacy.MinimizeToTray = false, false
	if got := diffFields(shownForm(saved), legacy, testProviders); len(got) != 0 {
		t.Fatal("legacy tray settings reported", got)
	}
	assertKorean(t, trayAlwaysNote)
	for _, want := range []string{"트레이 아이콘", "항상", "최소화"} {
		if !strings.Contains(trayAlwaysNote, want) {
			t.Errorf("trayAlwaysNote lacks %q", want)
		}
	}
}

func TestTemplateLabel(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	templates := domain.PathsFor(dataDir).TemplatesDir()
	hash := strings.Repeat("1a2b3c4d", 8)
	for _, tc := range []struct{ path, want string }{
		{"", ""},
		{"  ", ""},
		{filepath.Join(templates, syncengine.CompanyTemplate+"-"+hash+".xlsx"), "앱 폴더에 보관됨 · 1a2b3c4d"},
		{filepath.Join(templates, syncengine.PersonalTemplate+"-"+hash+".md"), "앱 폴더에 보관됨 · 1a2b3c4d"},
		{filepath.Join(templates, "pulled.xlsx"), "앱 폴더에 보관됨 · pulled.xlsx"},
		{filepath.Join(t.TempDir(), "downloads", "회사 양식.xlsx"), "회사 양식.xlsx · 저장 전"},
	} {
		got := templateLabel(dataDir, tc.path)
		if got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.path, got, tc.want)
		}
		if got != "" {
			assertKorean(t, strings.NewReplacer(".xlsx", "", "pulled", "").Replace(got))
		}
	}
	if runtime.GOOS == "windows" {
		upper := strings.ToUpper(filepath.Join(templates, syncengine.CompanyTemplate+"-"+hash+".xlsx"))
		if got := templateLabel(dataDir, upper); !strings.HasPrefix(got, templateStoredKO) {
			t.Fatal("case-only difference", got)
		}
	}
	// Without a data folder every file is one picked from elsewhere.
	if got := templateLabel("", filepath.Join(templates, "a.md")); got != "a.md · 저장 전" {
		t.Fatal(got)
	}
}

func TestManagedTemplateUploadsPerKind(t *testing.T) {
	const md, xlsx = "personal.md", "company.xlsx"
	if got := (managedTemplates{}).uploads(md, xlsx); got != nil {
		t.Fatal("unchanged templates uploaded", got)
	}
	if got := (managedTemplates{paths: [2]string{md, xlsx}, changed: [2]bool{false, true}}).uploads(md, xlsx); got == nil || *got != [2]string{"", xlsx} {
		t.Fatal("company only", got)
	}
	if got := (managedTemplates{paths: [2]string{md, xlsx}, changed: [2]bool{true, false}}).uploads(md, xlsx); got == nil || *got != [2]string{md, ""} {
		t.Fatal("personal only", got)
	}
	if got := (managedTemplates{paths: [2]string{md, xlsx}, changed: [2]bool{true, true}}).uploads(md, xlsx); got == nil || *got != [2]string{md, xlsx} {
		t.Fatal("both", got)
	}

	// Importing a new company template next to an unchanged personal one
	// reports only the company copy as changed.
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	personal := filepath.Join(dir, "개인.md")
	company := filepath.Join(dir, "회사.xlsx")
	for path, data := range map[string]string{personal: "# 개인\n", company: "company v1"} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	first, err := importTemplates(dataDir, personal, company)
	if err != nil || first.changed != [2]bool{true, true} {
		t.Fatal(first.changed, err)
	}
	other := filepath.Join(dir, "새 회사.xlsx")
	if err := os.WriteFile(other, []byte("company v2"), 0600); err != nil {
		t.Fatal(err)
	}
	second, err := importTemplates(dataDir, first.paths[0], other)
	if err != nil || second.changed != [2]bool{false, true} || second.paths[0] != first.paths[0] {
		t.Fatal(second, err)
	}
	if got := second.uploads(second.paths[0], "pulled.xlsx"); got != nil {
		t.Fatal("concurrent pull uploaded", got)
	}
	if got := second.uploads(second.paths[0], second.paths[1]); got == nil || got[0] != "" || got[1] != second.paths[1] {
		t.Fatal("upload set", got)
	}
}
