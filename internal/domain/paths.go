package domain

import (
	"path/filepath"
	"strings"
	"unicode"
)

const (
	ReportFolderPattern            = "{yymmdd}_업무일지"
	PersonalFolder                 = "개인일지"         // {reports}/개인일지/YYYY-MM/YYYY-MM-DD.md
	CompanyFolder                  = "회사보고서"        // {reports}/회사보고서/YYYY-MM/*.xlsx
	RecordFolder                   = ".shw-records" // JSON that pairs both files, for the app only
	CompanyFilenamePattern         = "일일업무보고_{author}_{yymmdd}.xlsx"
	FallbackCompanyFilenamePattern = "일일업무보고_{yymmdd}.xlsx"
)

// ReportDir is the month folder of one kind of report file. date is YYYY-MM-DD.
func ReportDir(root, kind, date string) string {
	return filepath.Join(root, kind, date[:min(len(date), 7)])
}

type PortablePaths struct{ DataDir string }

// IsPortableFilename accepts a single file name on Windows. Check the stem
// too, since older Windows versions reserve e.g. NUL.txt as a device.
func IsPortableFilename(name string) bool {
	stem, _, _ := strings.Cut(name, ".")
	return filepath.IsLocal(name) && (stem == "" || filepath.IsLocal(strings.TrimRight(stem, " "))) &&
		strings.TrimSpace(name) == name && !strings.HasSuffix(name, ".") &&
		!strings.ContainsAny(name, `/\:*?"<>|`) && strings.IndexFunc(name, unicode.IsControl) < 0
}

func PathsFor(dataDir string) PortablePaths    { return PortablePaths{DataDir: dataDir} }
func (p PortablePaths) DBPath() string         { return filepath.Join(p.DataDir, "work.db") }
func (p PortablePaths) BackupsDir() string     { return filepath.Join(p.DataDir, "backups") }
func (p PortablePaths) TemplatesDir() string   { return filepath.Join(p.DataDir, "templates") }
func (p PortablePaths) ManagedDir() string     { return filepath.Join(p.DataDir, "managed") }
func (p PortablePaths) AttachmentsDir() string { return filepath.Join(p.DataDir, "attachments") }
func (p PortablePaths) ReportsDir() string     { return filepath.Join(p.DataDir, "reports") }
func (p PortablePaths) TmpDir() string         { return filepath.Join(p.DataDir, "tmp") }
func (p PortablePaths) ExcelizeTmpDir() string { return filepath.Join(p.TmpDir(), "excelize") }
func (p PortablePaths) UpdatesTmpDir() string  { return filepath.Join(p.TmpDir(), "updates") }
func (p PortablePaths) LogsDir() string        { return filepath.Join(p.DataDir, "logs") }

// ResolveLocal rebases stored data-relative paths and older absolute paths
// after moving a portable installation. Explicit external upload sources
// remain readable. Never use a stored path to choose a download target.
func (p PortablePaths) ResolveLocal(stored string) string {
	if stored == "" || p.DataDir == "" {
		return stored
	}
	if !filepath.IsAbs(stored) {
		if !filepath.IsLocal(stored) {
			return ""
		}
		return filepath.Join(p.DataDir, stored)
	}
	if rel, err := filepath.Rel(p.DataDir, stored); err == nil && filepath.IsLocal(rel) {
		return stored
	}
	for dir := stored; ; dir = filepath.Dir(dir) {
		switch strings.ToLower(filepath.Base(dir)) {
		case "templates", "managed", "reports", "attachments":
			rel, err := filepath.Rel(filepath.Dir(dir), stored)
			if err == nil && filepath.IsLocal(rel) && strings.EqualFold(filepath.Base(filepath.Dir(dir)), "data") {
				return filepath.Join(p.DataDir, rel)
			}
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	return stored
}

func (p PortablePaths) ApplySettings(v *AppSettings) {
	v.OutputRootDir = p.ReportsDir()
	v.OutputFolderPattern = ReportFolderPattern
	v.CompanyFilenamePattern = CompanyFilenamePattern
	v.PersonalTemplatePath = p.ResolveLocal(v.PersonalTemplatePath)
	v.CompanyTemplatePath = p.ResolveLocal(v.CompanyTemplatePath)
}
