package sync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/store/sqlite"
)

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// MaxTemplateBytes matches the PocketBase templates.file limit.
const MaxTemplateBytes = 20 << 20

var ErrTemplateTooLarge = errors.New("template exceeds 20 MiB")

func templateExt(kind string) (string, error) {
	switch kind {
	case PersonalTemplate:
		return ".md", nil
	case CompanyTemplate:
		return ".xlsx", nil
	}
	return "", errors.New("invalid template extension")
}

// TemplatePath is the content-addressed managed copy of a template:
// <dataDir>/templates/<kind>-<sha256><ext>. Server downloads and local
// imports share it, so identical content always resolves to one file.
func TemplatePath(dataDir, kind, sha256Hex string) (string, error) {
	ext, err := templateExt(kind)
	if err != nil {
		return "", err
	}
	if b, err := hex.DecodeString(sha256Hex); err != nil || len(b) != sha256.Size {
		return "", errors.New("invalid template SHA-256")
	}
	return filepath.Join(domain.PathsFor(dataDir).TemplatesDir(), kind+"-"+strings.ToLower(sha256Hex)+ext), nil
}

func samePath(a, b string) bool {
	if x, err := filepath.Abs(a); err == nil {
		a = x
	}
	if x, err := filepath.Abs(b); err == nil {
		b = x
	}
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

// ImportLocalTemplate copies a user-selected template into the managed
// template folder so the original can be moved or deleted. changed reports
// whether the returned path differs from srcPath. An empty srcPath is a no-op.
func ImportLocalTemplate(dataDir, kind, srcPath string) (managedPath, sha256Hex string, changed bool, err error) {
	if srcPath == "" {
		return "", "", false, nil
	}
	ext, err := templateExt(kind)
	if err != nil {
		return "", "", false, err
	}
	if dataDir == "" {
		return "", "", false, errors.New("template data directory is required")
	}
	if !strings.EqualFold(filepath.Ext(srcPath), ext) {
		return "", "", false, errors.New("invalid template extension")
	}
	f, err := os.Open(srcPath)
	if err != nil {
		return "", "", false, err
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxTemplateBytes+1))
	f.Close()
	if err != nil {
		return "", "", false, err
	}
	if len(data) > MaxTemplateBytes {
		return "", "", false, ErrTemplateTooLarge
	}
	if len(data) == 0 {
		return "", "", false, errors.New("template data is empty")
	}
	sha256Hex = digest(data)
	managedPath, err = TemplatePath(dataDir, kind, sha256Hex)
	if err != nil {
		return "", "", false, err
	}
	// The name is the digest of the bytes just read, so the copy is current.
	if samePath(srcPath, managedPath) {
		return managedPath, sha256Hex, false, nil
	}
	if err = os.MkdirAll(filepath.Dir(managedPath), 0700); err != nil {
		return "", "", false, err
	}
	if err = publishFile(managedPath, data); err != nil {
		return "", "", false, err
	}
	return managedPath, sha256Hex, true, nil
}

// PruneTemplates removes managed copies of kind other than keep. It only
// touches content-addressed names, and does nothing unless keep is itself a
// managed copy, so a user's own files and the current template are never removed.
func PruneTemplates(dataDir, kind, keep string) error {
	ext, err := templateExt(kind)
	if err != nil || dataDir == "" || keep == "" {
		return err
	}
	dir := domain.PathsFor(dataDir).TemplatesDir()
	if !samePath(filepath.Dir(keep), dir) {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, entry := range entries {
		name := entry.Name()
		hash, ok := strings.CutPrefix(name, kind+"-")
		if !ok || entry.IsDir() || !strings.EqualFold(filepath.Ext(name), ext) {
			continue
		}
		hash = hash[:len(hash)-len(ext)]
		if _, err := hex.DecodeString(hash); err != nil || len(hash) != sha256.Size*2 {
			continue
		}
		if path := filepath.Join(dir, name); !samePath(path, keep) {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func latest(templates []Template, kind string) (Template, bool) {
	var found Template
	for _, t := range templates {
		if t.Kind == kind && (found.Kind == "" || t.UpdatedAt.After(found.UpdatedAt)) {
			found = t
		}
	}
	return found, found.Kind != ""
}

func (e *Engine) hydrate(ctx context.Context, s *Session, summary *RestoreSummary, force bool) error {
	bootstrap, err := request(ctx, e, s, e.remote.Bootstrap)
	if err != nil {
		return err
	}
	v, err := e.store.Settings()
	if err != nil {
		return err
	}
	paths := map[string]string{}
	for _, kind := range []string{PersonalTemplate, CompanyTemplate} {
		t, ok := latest(bootstrap.Templates, kind)
		if !ok {
			continue
		}
		path := v.PersonalTemplatePath
		if kind == CompanyTemplate {
			path = v.CompanyTemplatePath
		}
		if !force && path != "" {
			if content, err := os.ReadFile(path); err == nil {
				if strings.EqualFold(digest(content), t.SHA256) {
					continue
				}
				if info, err := os.Stat(path); err == nil && !t.UpdatedAt.IsZero() && info.ModTime().After(t.UpdatedAt) {
					continue
				}
			}
		}
		data, err := request(ctx, e, s, func(ctx context.Context, s Session) ([]byte, error) { return e.remote.DownloadProtectedFile(ctx, s, t) })
		if err != nil {
			return err
		}
		hash := digest(data)
		if t.SHA256 != "" && !strings.EqualFold(hash, t.SHA256) {
			return errors.New("template SHA-256 mismatch")
		}
		// Never derive a filesystem path from a remote name. Content-addressed
		// names leave the previously selected file intact if recovery fails.
		dst, err := TemplatePath(e.dataDir, kind, hash)
		if err != nil {
			return err
		}
		if err = os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
			return err
		}
		if err = publishFile(dst, data); err != nil {
			return err
		}
		paths[kind] = dst
		summary.Templates++
	}
	keys := bootstrap.Keys
	sources := KeySources{}
	for _, provider := range []struct {
		name, key, source string
		dest              *string
	}{
		{OpenAIKey, keys.OpenAI, keys.OpenAISource, &sources.OpenAI},
		{GeminiKey, keys.Gemini, keys.GeminiSource, &sources.Gemini},
		{FlowKey, keys.Flow, keys.FlowSource, &sources.Flow},
	} {
		if provider.source == "env" {
			*provider.dest = "env"
		} else if provider.key != "" {
			*provider.dest = "user"
		}
		// Older servers omit Flow. Never erase a local key or copy the
		// server's shared Flow credential into the user's vault.
		if provider.key == "" || (provider.name == FlowKey && provider.source == "env") {
			continue
		}
		if err = e.saveSecret(provider.name, provider.key); err != nil {
			return err
		}
		summary.Keys++
	}
	e.mu.Lock()
	e.keySources = sources
	e.mu.Unlock()
	if len(paths) == 0 {
		return nil
	}
	return e.store.UpdateSettings(func(v *domain.AppSettings) {
		if path := paths[PersonalTemplate]; path != "" {
			v.PersonalTemplatePath = path
		}
		if path := paths[CompanyTemplate]; path != "" {
			v.CompanyTemplatePath = path
		}
	})
}

func publishFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".download-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (e *Engine) PushKeys(ctx context.Context, openAIKey, geminiKey *string) error {
	return e.PushKeysUpdate(ctx, KeysUpdate{OpenAI: openAIKey, Gemini: geminiKey})
}

func (e *Engine) PushKeysUpdate(ctx context.Context, update KeysUpdate) error {
	if update == (KeysUpdate{}) {
		return nil
	}
	return e.run(ctx, false, false, func(s *Session) error {
		if err := e.send(ctx, s, func(ctx context.Context, s Session) error {
			return e.remote.SaveKeys(ctx, s, update)
		}); err != nil {
			return err
		}
		record := func(source *string, key *string) {
			if key != nil {
				*source = "" // An environment fallback is unknown until the next bootstrap.
				if *key != "" {
					*source = "user"
				}
			}
		}
		e.mu.Lock()
		record(&e.keySources.OpenAI, update.OpenAI)
		record(&e.keySources.Gemini, update.Gemini)
		record(&e.keySources.Flow, update.Flow)
		e.mu.Unlock()
		return nil
	})
}

func (e *Engine) UploadLocalTemplates(ctx context.Context, personalPath, companyPath string) error {
	return e.run(ctx, false, false, func(s *Session) error {
		bootstrap, err := request(ctx, e, s, e.remote.Bootstrap)
		if err != nil {
			return err
		}
		for _, input := range []struct{ path, kind, ext string }{{personalPath, PersonalTemplate, ".md"}, {companyPath, CompanyTemplate, ".xlsx"}} {
			if input.path == "" {
				continue
			}
			if !strings.EqualFold(filepath.Ext(input.path), input.ext) {
				return errors.New("invalid template extension")
			}
			data, err := os.ReadFile(input.path)
			if err != nil {
				return err
			}
			name := filepath.Base(input.path)
			if managed, _ := TemplatePath(e.dataDir, input.kind, strings.TrimSuffix(strings.TrimPrefix(name, input.kind+"-"), filepath.Ext(name))); samePath(managed, input.path) {
				// Content-addressed copies keep one stable server record per kind
				// instead of a new record for every revision.
				name = input.kind + input.ext
			}
			t := Template{Kind: input.kind, Name: name, SHA256: digest(data)}
			existing, ok := latest(bootstrap.Templates, t.Kind)
			if ok && strings.EqualFold(t.SHA256, existing.SHA256) {
				continue
			}
			for _, old := range bootstrap.Templates {
				if old.Kind == t.Kind && old.Name == t.Name {
					t.ID = old.ID
					break
				}
			}
			if err = e.send(ctx, s, func(ctx context.Context, s Session) error { return e.remote.UploadTemplate(ctx, s, t, data) }); err != nil {
				return err
			}
		}
		return nil
	})
}

func (e *Engine) UploadDBBackup(ctx context.Context, backupDir string) error {
	return e.run(ctx, false, false, func(s *Session) error {
		dir, cleanup, err := sqlite.NewUploadDir(backupDir)
		if err != nil {
			return err
		}
		defer cleanup()
		path := filepath.Join(dir, "work.db")
		if err = e.store.CreateUploadSnapshot(path); err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		hash := sha256.New()
		_, err = io.Copy(hash, f)
		f.Close()
		if err != nil {
			return err
		}
		sum := hex.EncodeToString(hash.Sum(nil))
		return e.send(ctx, s, func(ctx context.Context, s Session) error { return e.remote.UploadDBSnapshot(ctx, s, path, sum) })
	})
}
