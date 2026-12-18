package dual

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/report/xlsx"
)

// Keep the stage links until history is acknowledged. SameFile then proves
// ownership even when another writer publishes identical bytes in a race.
const pendingFolder = ".shw-pending"

var pendingMu sync.Mutex

type pendingManifest struct {
	ExportResult
	Copied [3]bool `json:"copied"`
}

type pending struct {
	ExportResult
	folder string
	copies [3]os.FileInfo
	copied [3]bool // Durable evidence that exclusive creation completed.
}

func (p pending) manifest() string { return filepath.Join(p.folder, p.ExportID+".pending") }
func (p pending) stage(i int) string {
	return filepath.Join(p.folder, fmt.Sprintf("%s.%d.stage", p.ExportID, i))
}
func (p pending) paths() []string { return []string{p.PersonalPath, p.CompanyPath, p.SidecarPath} }
func (p pending) hashes() []string {
	return []string{p.PersonalSHA256, p.CompanySHA256, p.SidecarSHA256}
}

func syncDir(path string) error {
	// Windows does not support FlushFileBuffers on directory handles.
	if runtime.GOOS == "windows" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

func removeIfExists(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func writeSynced(path string, data []byte) error {
	tmp, err := xlsx.StageFile(path, data)
	if err != nil {
		return err
	}
	if err = os.Rename(tmp, path); err != nil {
		return errors.Join(err, removeIfExists(tmp))
	}
	return syncDir(filepath.Dir(path))
}

func (p pending) writeManifest() error {
	// Store relative names so a pending export survives moving the folder.
	result := p.ExportResult
	for _, v := range []*string{&result.Dir, &result.PersonalPath, &result.CompanyPath, &result.SidecarPath} {
		rel, err := filepath.Rel(filepath.Dir(p.folder), *v)
		if err != nil {
			return err
		}
		*v = rel
	}
	data, err := json.Marshal(pendingManifest{result, p.copied})
	if err != nil {
		return err
	}
	return writeSynced(p.manifest(), data)
}

func (p pending) writeStage(i int, data []byte) error {
	return writeSynced(p.stage(i), data)
}

func (p *pending) publish(i int) error {
	path := p.paths()[i]
	copyInfo, err := xlsx.PublishNew(p.stage(i), path)
	p.copies[i] = copyInfo
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return xlsx.ErrExists
		}
		return fmt.Errorf("publish %s: %w", path, err)
	}
	if err = syncDir(filepath.Dir(path)); err != nil {
		return err
	}
	if copyInfo != nil {
		p.copied[i] = true
		return p.writeManifest()
	}
	return nil
}

func publishExport(root string, res ExportResult, data [][]byte) (err error) {
	pendingMu.Lock()
	defer pendingMu.Unlock()
	p := pending{ExportResult: res, folder: filepath.Join(root, pendingFolder)}
	for _, path := range append(p.paths(), p.manifest()) {
		if err = checkPath(root, path); err != nil {
			return err
		}
		if err = os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return err
		}
	}
	if err = syncDir(root); err != nil {
		return err
	}
	if err = p.writeManifest(); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			if cleanup := p.cleanup(true); cleanup != nil {
				err = errors.Join(err, cleanup)
			}
		}
	}()
	for i, b := range data {
		if err = p.writeStage(i, b); err != nil {
			return err
		}
	}
	for i := range data {
		if err = p.publish(i); err != nil {
			return err
		}
	}
	return nil
}

// Never follow paths from a manifest outside the selected report root.
func checkPath(root, path string) error {
	rel, err := filepath.Rel(root, path)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return fmt.Errorf("unsafe export path %q", path)
	}
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		root = filepath.Join(root, part)
		info, err := os.Lstat(root)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return fmt.Errorf("unexpected link or special file %q", root)
		}
	}
	return nil
}

func loadPending(root, id string) (pending, error) {
	var p pending
	if len(id) != 26 || strings.Trim(id, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") != "" {
		return p, errors.New("invalid export ID")
	}
	p.ExportID = id
	p.folder = filepath.Join(root, pendingFolder)
	if err := checkPath(root, p.manifest()); err != nil {
		return p, err
	}
	b, err := os.ReadFile(p.manifest())
	if err != nil {
		return p, err
	}
	var manifest pendingManifest
	if json.Unmarshal(b, &manifest) != nil || manifest.ExportID != id {
		return p, fmt.Errorf("invalid manifest %s", id)
	}
	p.ExportResult, p.copied = manifest.ExportResult, manifest.Copied
	if _, err = time.Parse(time.DateOnly, p.WorkDate); err != nil {
		return p, err
	}
	paths := domain.PathsFor(filepath.Dir(root))
	for _, v := range []*string{&p.Dir, &p.PersonalPath, &p.CompanyPath, &p.SidecarPath} {
		if filepath.IsLocal(*v) && filepath.Clean(*v) == *v {
			*v = filepath.Join(root, *v)
		} else if filepath.IsAbs(*v) && paths.ReportsDir() == root && filepath.Clean(*v) == *v {
			// Older manifests used absolute names. The checks below still require
			// every rebased destination to be local to the current report root.
			*v = paths.ResolveLocal(*v)
		}
	}
	if rel, err := filepath.Rel(root, p.Dir); err != nil || !filepath.IsLocal(rel) || filepath.Clean(p.Dir) != p.Dir {
		return p, errors.New("invalid pending export directory")
	}
	for i, path := range p.paths() {
		rel, err := filepath.Rel(p.Dir, path)
		if err != nil || !filepath.IsLocal(rel) || rel == "." || path != filepath.Clean(path) {
			return p, errors.New("invalid pending destination")
		}
		if err = checkPath(root, path); err != nil {
			return p, err
		}
		if len(p.hashes()[i]) != 64 {
			return p, errors.New("invalid manifest digest")
		}
	}
	return p, nil
}

func (p pending) cleanup(rollback bool) error {
	var failures []error
	for i := 2; i >= 0; i-- {
		stage := p.stage(i)
		src, err := os.Lstat(stage)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !fileMatches(stage, p.hashes()[i]) {
			failures = append(failures, fmt.Errorf("modified stage retained: %s", stage))
			continue
		}
		if rollback {
			path := p.paths()[i]
			dst, err := os.Lstat(path)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if err == nil && (os.SameFile(src, dst) || (os.SameFile(p.copies[i], dst) && fileMatches(path, p.hashes()[i]))) {
				if err = os.Remove(path); err != nil {
					return err
				}
				if err = syncDir(filepath.Dir(path)); err != nil {
					return err
				}
			}
		}
		if err = os.Remove(stage); err != nil {
			return err
		}
	}
	if len(failures) > 0 {
		return errors.Join(failures...)
	}
	if err := removeIfExists(p.manifest()); err != nil {
		return err
	}
	return syncDir(p.folder)
}

func (p pending) verify() error {
	for i, path := range p.paths() {
		if !fileMatches(path, p.hashes()[i]) {
			return fmt.Errorf("missing or modified export: %s", path)
		}
	}
	return p.verifySidecar(p.SidecarPath)
}

func (p pending) verifySidecar(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var sc CompanySidecar
	if json.Unmarshal(b, &sc) != nil || sc.Schema != SidecarSchema || sc.ExportID != p.ExportID || sc.Date != p.WorkDate ||
		!sc.GeneratedAt.Equal(p.GeneratedAt) || sc.PersonalFile != filepath.Base(p.PersonalPath) || sc.CompanyFile != filepath.Base(p.CompanyPath) ||
		sc.PersonalSHA256 != p.PersonalSHA256 || sc.CompanySHA256 != p.CompanySHA256 {
		return errors.New("sidecar does not match pending export")
	}
	return nil
}

func (p pending) recover() (bool, error) {
	if _, err := os.Lstat(p.SidecarPath); err == nil {
		return true, p.verify()
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	// No completion marker. Finish only if all stages survived and every
	// published file is still linked or matches a completed exclusive copy.
	// Never delete a copy after restart based on a digest alone.
	for i, path := range p.paths() {
		src, err := os.Lstat(p.stage(i))
		if errors.Is(err, os.ErrNotExist) {
			return false, p.cleanup(true)
		}
		if err != nil {
			return false, err
		}
		if !fileMatches(p.stage(i), p.hashes()[i]) {
			return false, fmt.Errorf("modified stage %s", p.stage(i))
		}
		dst, err := os.Lstat(path)
		if err == nil && !os.SameFile(src, dst) && !(p.copied[i] && fileMatches(path, p.hashes()[i])) {
			return false, p.cleanup(true)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	if err := p.verifySidecar(p.stage(2)); err != nil {
		return false, err
	}
	for i, path := range p.paths() {
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			if err = p.publish(i); err != nil {
				return false, err
			}
		} else if err != nil {
			return false, err
		}
	}
	return true, p.verify()
}

// RecoverPendingExports returns verified exports awaiting history recording.
// Process successful results even when another manifest caused an error.
func RecoverPendingExports(root string) ([]ExportResult, error) {
	pendingMu.Lock()
	defer pendingMu.Unlock()
	if root == "" {
		return nil, errors.New("missing output root")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	folder := filepath.Join(root, pendingFolder)
	if err = checkPath(root, folder); err != nil {
		return nil, err
	}
	files, err := os.ReadDir(folder)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var results []ExportResult
	var failures []error
	for _, f := range files {
		id, ok := strings.CutSuffix(f.Name(), ".pending")
		if !ok {
			continue
		}
		p, err := loadPending(root, id)
		if err == nil {
			var ready bool
			ready, err = p.recover()
			if err == nil && ready {
				results = append(results, p.ExportResult)
			}
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("recover %s: %w", id, err))
		}
	}
	return results, errors.Join(failures...)
}

// CompletePendingExport acknowledges a committed history row. It only
// removes staging links and the manifest, never the published reports.
func CompletePendingExport(root, exportID string) error {
	pendingMu.Lock()
	defer pendingMu.Unlock()
	if root == "" {
		return errors.New("missing output root")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	p, err := loadPending(root, exportID)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err = p.verify(); err != nil {
		return err
	}
	return p.cleanup(false)
}
