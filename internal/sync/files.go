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
		path, ext := v.PersonalTemplatePath, ".md"
		if kind == CompanyTemplate {
			path, ext = v.CompanyTemplatePath, ".xlsx"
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
		dir := filepath.Join(e.dataDir, "templates")
		if err = os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		// Never derive a filesystem path from a remote name. Content-addressed
		// names leave the previously selected file intact if recovery fails.
		dst := filepath.Join(dir, kind+"-"+hash+ext)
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
			t := Template{Kind: input.kind, Name: filepath.Base(input.path), SHA256: digest(data)}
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
