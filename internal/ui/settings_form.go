package ui

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/report/xlsx"
	syncengine "sinsulhardworker/internal/sync"
)

// Settings form logic without Win32 calls, so it is tested on every platform.

// Values of the settings combo boxes, in display order.
var (
	dayCountModes = []string{"calendar", "business"}
	columnDModes  = []string{xlsx.ColumnDTimeOfDay, xlsx.ColumnDStatus}
	flowModes     = []string{domain.FlowPocketBase, domain.FlowDirect, domain.FlowDisabled}
)

// managedTemplates are the data-folder copies of the templates in the form.
type managedTemplates struct {
	paths   [2]string // personal, company
	changed bool      // a path now differs from the form, i.e. a new copy
}

// templateImportError tells which template of the form could not be imported.
type templateImportError struct {
	index int // 0 personal, 1 company
	err   error
}

func (e *templateImportError) Error() string { return e.err.Error() }
func (e *templateImportError) Unwrap() error { return e.err }

// importTemplates copies the personal and company templates in the form into
// <dataDir>/templates, the location the sync engine also restores them to.
func importTemplates(dataDir, personal, company string) (managedTemplates, error) {
	var out managedTemplates
	for i, in := range []struct{ kind, src, what string }{
		{syncengine.PersonalTemplate, personal, "개인 템플릿을 앱 폴더에 저장하지 못했습니다."},
		{syncengine.CompanyTemplate, company, "회사 템플릿을 앱 폴더에 저장하지 못했습니다."},
	} {
		path, _, changed, err := syncengine.ImportLocalTemplate(dataDir, in.kind, in.src)
		if err != nil {
			return out, &templateImportError{i, step(in.what, err)}
		}
		out.paths[i] = path
		out.changed = out.changed || changed
	}
	return out, nil
}

// missingTemplate returns which template file of the form no longer exists,
// 0 personal or 1 company, or -1 when err is not a missing template file.
func missingTemplate(err error) int {
	var t *templateImportError
	if errors.As(err, &t) && errors.Is(t.err, os.ErrNotExist) {
		return t.index
	}
	return -1
}

// importTemplatesOrClear imports the templates in form. When the optional
// personal template no longer exists and clearPersonal agrees, it empties
// form[0] and imports the company template alone, so the remaining settings
// can still be saved.
func importTemplatesOrClear(dataDir string, form *[2]string, clearPersonal func() bool) (managedTemplates, error) {
	managed, err := importTemplates(dataDir, form[0], form[1])
	if missingTemplate(err) == 0 && clearPersonal() {
		form[0] = ""
		managed, err = importTemplates(dataDir, form[0], form[1])
	}
	return managed, err
}

// apply replaces form paths with their managed copies. A path that a pull
// changed after the form was shown no longer equals the form value and wins.
func (m managedTemplates) apply(next *domain.AppSettings, form [2]string) {
	for i, path := range []*string{&next.PersonalTemplatePath, &next.CompanyTemplatePath} {
		if *path == form[i] {
			*path = m.paths[i]
		}
	}
}

// pathKey is a file path in the form used to compare paths. Windows paths
// are case-insensitive.
func pathKey(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	path = filepath.Clean(path)
	if runtime.GOOS == "windows" {
		path = strings.ToLower(path)
	}
	return path
}

func samePath(a, b string) bool { return pathKey(a) == pathKey(b) }

// unsavedCompanyTemplate reports whether the form holds a company template
// that is not the saved one yet.
func unsavedCompanyTemplate(form, saved string) bool {
	return strings.TrimSpace(form) != "" && !samePath(form, saved)
}

// inspectedTemplateKO is the [검사] result for path. A path that is not the
// saved template yet is marked, so the user knows it still needs [저장].
func inspectedTemplateKO(summary, path, saved string) string {
	if unsavedCompanyTemplate(path, saved) {
		return summary + templateUnsavedSuffix
	}
	return summary
}

// settingsForm holds what a settings page shows.
type settingsForm struct {
	StartWithWindows, CloseToTray, StartHiddenInTray, TrayIcon, MinimizeToTray bool
	OutputRootDir, OutputFolderPattern                                         string
	PersonalTemplatePath, CompanyTemplatePath, CompanyFilenamePattern          string
	AuthorName, HireDate, DayCountMode, CompanyTodayColDMode, AIProvider       string
	SyncEnabled, AutoUploadS3                                                  bool
	S3Bucket, PocketBaseURL, PocketBaseEmail                                   string
	FlowMode, FlowBaseURL, FlowDefaultProject                                  string
	UpdateRepository                                                           string
	AutoCheckUpdates                                                           bool
	SecretEdits                                                                bool // a key was typed or marked for deletion
}

// savedForm is the form a settings page shows for s before any edit.
func savedForm(s domain.AppSettings) settingsForm {
	return settingsForm{
		StartWithWindows: s.StartWithWindows, CloseToTray: s.CloseToTray, StartHiddenInTray: s.StartHiddenInTray,
		TrayIcon: s.TrayIcon, MinimizeToTray: s.MinimizeToTray,
		OutputRootDir: s.OutputRootDir, OutputFolderPattern: s.OutputFolderPattern,
		PersonalTemplatePath: s.PersonalTemplatePath, CompanyTemplatePath: s.CompanyTemplatePath,
		CompanyFilenamePattern: s.CompanyFilenamePattern, AuthorName: s.AuthorName, HireDate: s.HireDate,
		DayCountMode: s.DayCountMode, CompanyTodayColDMode: s.CompanyTodayColDMode, AIProvider: s.AIProvider,
		SyncEnabled: s.SyncEnabled, AutoUploadS3: s.AutoUploadS3,
		S3Bucket: s.S3Bucket, PocketBaseURL: s.PocketBaseURL, PocketBaseEmail: s.PocketBaseEmail,
		FlowMode: s.FlowMode, FlowBaseURL: s.FlowBaseURL, FlowDefaultProject: s.FlowDefaultProject,
		UpdateRepository: s.UpdateRepository, AutoCheckUpdates: s.AutoCheckUpdates,
	}
}

// choice is v when it is one of options, otherwise the first option, which
// is what a combo box shows for an unknown saved value.
func choice(v string, options []string) string {
	if slices.Contains(options, v) {
		return v
	}
	return options[0]
}

// normalized applies the defaults and trimming that the form and save apply,
// so untouched defaults compare equal to the saved settings.
func (f settingsForm) normalized(providers []string) settingsForm {
	for _, s := range []*string{&f.OutputFolderPattern, &f.CompanyFilenamePattern, &f.AuthorName, &f.HireDate,
		&f.S3Bucket, &f.PocketBaseEmail, &f.FlowBaseURL, &f.FlowDefaultProject} {
		*s = strings.TrimSpace(*s)
	}
	for _, s := range []*string{&f.OutputRootDir, &f.PersonalTemplatePath, &f.CompanyTemplatePath} {
		*s = pathKey(*s)
	}
	f.DayCountMode = choice(f.DayCountMode, dayCountModes)
	f.CompanyTodayColDMode = choice(f.CompanyTodayColDMode, columnDModes)
	f.FlowMode = choice(f.FlowMode, flowModes)
	f.AIProvider = choice(f.AIProvider, providers)
	f.PocketBaseURL = domain.NormalizePocketBaseURL(f.PocketBaseURL)
	f.UpdateRepository = domain.NormalizeUpdateRepository(f.UpdateRepository)
	return f
}

// unsavedSettings reports whether form differs from the saved settings.
// providers are the AI provider ids in combo box order.
func unsavedSettings(form settingsForm, saved domain.AppSettings, providers []string) bool {
	return form.SecretEdits || form.normalized(providers) != savedForm(saved).normalized(providers)
}
