package ui

import (
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/inputfmt"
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
	changed [2]bool   // per kind: the copy is new, i.e. differs from the form
}

// anyChanged reports whether either template got a new copy.
func (m managedTemplates) anyChanged() bool { return m.changed[0] || m.changed[1] }

// uploads returns the saved template paths to upload after a save: only the
// kinds that got a new copy, with "" for the others. It returns nil when no
// template changed, so an unchanged template is never uploaded again.
func (m managedTemplates) uploads(personal, company string) *[2]string {
	if !m.anyChanged() {
		return nil
	}
	var out [2]string
	for i, path := range [2]string{personal, company} {
		if m.changed[i] && path == m.paths[i] {
			out[i] = path
		}
	}
	if out == [2]string{} {
		return nil // A concurrent pull superseded every imported copy.
	}
	return &out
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
		out.changed[i] = changed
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

// templateLabel is what the settings page shows for a template path: a copy
// kept in <dataDir>/templates by its short content hash, a file picked but
// not saved yet by its name, and nothing for an empty path, which leaves the
// cue banner visible. The full path is shown on hover.
func templateLabel(dataDir, path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	name := filepath.Base(path)
	if dataDir != "" && samePath(filepath.Dir(path), domain.PathsFor(dataDir).TemplatesDir()) {
		stem := strings.TrimSuffix(name, filepath.Ext(name))
		for _, kind := range []string{syncengine.PersonalTemplate, syncengine.CompanyTemplate} {
			if hash, ok := strings.CutPrefix(stem, kind+"-"); ok && len(hash) >= 8 {
				return templateStoredKO + " · " + hash[:8]
			}
		}
		return templateStoredKO + " · " + name
	}
	return name + templateUnsavedSuffix
}

// validFlowURL reports whether s is a Flow base address the direct client
// accepts: https, or http only on this PC.
func validFlowURL(s string) bool {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	host := u.Hostname()
	switch u.Scheme {
	case "https":
		return true
	case "http":
		return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
	}
	return false
}

// settingsForm holds what a settings page shows. The tray icon is always
// shown and minimizing always hides to it, so neither is a form field.
type settingsForm struct {
	StartWithWindows, CloseToTray                                        bool
	PersonalTemplatePath, CompanyTemplatePath                            string
	AuthorName, HireDate, DayCountMode, CompanyTodayColDMode, AIProvider string
	SyncEnabled, AutoUploadS3                                            bool
	S3Bucket, PocketBaseURL, PocketBaseEmail                             string
	FlowMode, FlowBaseURL, FlowDefaultProject                            string
	UpdateRepository                                                     string
	AutoCheckUpdates                                                     bool
	SecretEdits                                                          bool // a key was typed or marked for deletion
}

// savedForm is the form a settings page shows for s before any edit.
func savedForm(s domain.AppSettings) settingsForm {
	return settingsForm{
		StartWithWindows: s.StartWithWindows, CloseToTray: s.CloseToTray,
		PersonalTemplatePath: s.PersonalTemplatePath, CompanyTemplatePath: s.CompanyTemplatePath,
		AuthorName: s.AuthorName, HireDate: s.HireDate,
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
	for _, s := range []*string{&f.AuthorName, &f.HireDate,
		&f.S3Bucket, &f.PocketBaseEmail, &f.FlowBaseURL, &f.FlowDefaultProject} {
		*s = strings.TrimSpace(*s)
	}
	for _, s := range []*string{&f.PersonalTemplatePath, &f.CompanyTemplatePath} {
		*s = pathKey(*s)
	}
	// A hire date typed as 20241012 or 2024.10.12 is the date it names.
	f.HireDate = normalizeHireDate(f.HireDate)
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

// diffFields returns the names of the settingsForm fields that differ from
// the saved settings after normalization, in declaration order. SecretEdits
// is listed when a key was typed or marked for deletion.
func diffFields(form settingsForm, saved domain.AppSettings, providers []string) []string {
	a := reflect.ValueOf(form.normalized(providers))
	b := reflect.ValueOf(savedForm(saved).normalized(providers))
	var out []string
	for i := range a.NumField() {
		name := a.Type().Field(i).Name
		if name == "SecretEdits" {
			if form.SecretEdits {
				out = append(out, name)
			}
			continue
		}
		if a.Field(i).Interface() != b.Field(i).Interface() {
			out = append(out, name)
		}
	}
	return out
}

// Settings sub-tabs, as page groups.
const (
	groupGeneral  = 1 // 일반
	groupTemplate = 2 // 템플릿
	groupAI       = 3 // AI
	groupSync     = 4 // 동기화
	groupLinks    = 5 // 연동
	groupUpdate   = 6 // 업데이트
)

// settingsFieldGroup returns the settings sub-tab of a settingsForm field, or
// 0 for SecretEdits, which spans the AI and 연동 tabs, and unknown names.
func settingsFieldGroup(field string) int {
	switch field {
	case "StartWithWindows", "CloseToTray":
		return groupGeneral
	case "PersonalTemplatePath", "CompanyTemplatePath", "AuthorName", "HireDate", "DayCountMode", "CompanyTodayColDMode":
		return groupTemplate
	case "AIProvider":
		return groupAI
	case "SyncEnabled", "AutoUploadS3", "S3Bucket", "PocketBaseURL", "PocketBaseEmail":
		return groupSync
	case "FlowMode", "FlowBaseURL", "FlowDefaultProject":
		return groupLinks
	case "UpdateRepository", "AutoCheckUpdates":
		return groupUpdate
	}
	return 0
}

// invalidSetting is a settings value that cannot be saved.
type invalidSetting struct {
	Field string // settingsForm field name
	Msg   string // Korean message for the user
}

func (e *invalidSetting) Error() string { return e.Msg }

var s3Bucket = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)

// validateSettings checks the values a save would write, in the order the
// form shows them, and returns the first invalid one or nil. Report folders
// and file names are fixed inside the data folder, so no path is validated.
func validateSettings(f settingsForm) *invalidSetting {
	switch {
	case strings.ContainsAny(f.AuthorName, "/\\"):
		return &invalidSetting{"AuthorName", "작성자 이름에는 / 또는 \\ 를 쓸 수 없습니다."}
	case strings.TrimSpace(f.HireDate) != "" && !validHireDate(f.HireDate):
		return &invalidSetting{"HireDate", "입사일은 YYYY-MM-DD 형식으로 입력해 주세요. 예: 2024-03-02"}
	case !s3Bucket.MatchString(f.S3Bucket):
		return &invalidSetting{"S3Bucket", "S3 버킷 이름은 영문 소문자와 숫자, 붙임표로 3~63자 이내로 입력해 주세요. 처음과 끝에는 붙임표를 쓸 수 없습니다."}
	case f.FlowMode == domain.FlowDirect && strings.TrimSpace(f.FlowBaseURL) != "" && !validFlowURL(f.FlowBaseURL):
		return &invalidSetting{"FlowBaseURL", flowURLInvalid}
	}
	return nil
}

func validHireDate(v string) bool {
	_, ok := inputfmt.NormalizeDate(v)
	return ok
}

// normalizeHireDate returns the YYYY-MM-DD form of a hire date, or the
// trimmed text when it is blank or not a date.
func normalizeHireDate(v string) string {
	if d, ok := inputfmt.NormalizeDate(v); ok {
		return d
	}
	return strings.TrimSpace(v)
}

// invalidShort is the inline caption under an invalid input.
func invalidShort(field string) string {
	switch field {
	case "AuthorName":
		return "이름에 / \\ 는 쓸 수 없습니다"
	case "HireDate":
		return "YYYY-MM-DD 형식으로 입력해 주세요"
	case "S3Bucket":
		return "영문 소문자, 숫자, 붙임표 3~63자"
	case "PersonalTemplatePath", "CompanyTemplatePath":
		return "파일을 찾을 수 없습니다"
	case "PocketBaseURL", "PocketBaseEmail":
		return "로그아웃한 뒤 변경할 수 있습니다"
	case "FlowBaseURL":
		return "https:// 주소를 입력해 주세요"
	}
	return ""
}
