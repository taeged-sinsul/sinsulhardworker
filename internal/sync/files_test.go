package sync

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestImportLocalTemplateCopiesAndDeduplicates(t *testing.T) {
	data, src := t.TempDir(), t.TempDir()
	if path, sum, changed, err := ImportLocalTemplate(data, PersonalTemplate, ""); path != "" || sum != "" || changed || err != nil {
		t.Fatal("empty source must be a no-op")
	}
	original := filepath.Join(src, "Personal.MD")
	must(t, os.WriteFile(original, []byte("# 일지\n"), 0600))
	path, sum, changed, err := ImportLocalTemplate(data, PersonalTemplate, original)
	must(t, err)
	want := filepath.Join(data, "templates", PersonalTemplate+"-"+digest([]byte("# 일지\n"))+".md")
	if !changed || sum != digest([]byte("# 일지\n")) || path != want {
		t.Fatal("unexpected managed copy", path, changed)
	}
	// Server downloads use the same content-addressed name.
	if hydrated, err := TemplatePath(data, PersonalTemplate, strings.ToUpper(sum)); err != nil || hydrated != want {
		t.Fatal("hydrate path differs", hydrated, err)
	}
	must(t, os.Remove(original))
	if b, err := os.ReadFile(path); err != nil || string(b) != "# 일지\n" {
		t.Fatal("managed copy lost with the original", err)
	}
	// Re-saving the managed copy is a no-op.
	again, sum2, changed, err := ImportLocalTemplate(data, PersonalTemplate, path)
	must(t, err)
	if changed || sum2 != sum || again != path {
		t.Fatal("re-import of the managed copy must not change anything", again, changed)
	}
	// Windows paths are case-insensitive, so another spelling names the same
	// managed copy. Elsewhere the upper-cased path is a different, missing file.
	if runtime.GOOS == "windows" {
		again, sum2, changed, err := ImportLocalTemplate(data, PersonalTemplate, strings.ToUpper(path))
		must(t, err)
		if changed || sum2 != sum || !strings.EqualFold(again, path) {
			t.Fatal("re-import of the managed copy spelled with another case must not change anything", again, changed)
		}
	}

	for _, tc := range []struct {
		kind, name string
		size       int64
	}{
		{CompanyTemplate, "a.md", 1},
		{PersonalTemplate, "a.xlsx", 1},
		{"other", "a.md", 1},
		{PersonalTemplate, "empty.md", 0},
	} {
		p := filepath.Join(src, tc.name)
		must(t, os.WriteFile(p, make([]byte, tc.size), 0600))
		if _, _, _, err := ImportLocalTemplate(data, tc.kind, p); err == nil {
			t.Fatal("accepted", tc)
		}
	}
	big := filepath.Join(src, "big.xlsx")
	f, err := os.Create(big)
	must(t, err)
	must(t, f.Truncate(MaxTemplateBytes+1))
	must(t, f.Close())
	if _, _, _, err := ImportLocalTemplate(data, CompanyTemplate, big); !errors.Is(err, ErrTemplateTooLarge) {
		t.Fatal("oversized template", err)
	}
	if _, _, _, err := ImportLocalTemplate(data, PersonalTemplate, filepath.Join(src, "missing.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing source", err)
	}
}

func TestPruneTemplatesKeepsCurrentCopy(t *testing.T) {
	data, src := t.TempDir(), t.TempDir()
	var paths []string
	for _, content := range []string{"v1", "v2", "v3"} {
		p := filepath.Join(src, "p.md")
		must(t, os.WriteFile(p, []byte(content), 0600))
		path, _, changed, err := ImportLocalTemplate(data, PersonalTemplate, p)
		must(t, err)
		if !changed {
			t.Fatal("new content must be a new copy")
		}
		paths = append(paths, path)
	}
	c := filepath.Join(src, "c.xlsx")
	must(t, os.WriteFile(c, []byte("company"), 0600))
	company, _, _, err := ImportLocalTemplate(data, CompanyTemplate, c)
	must(t, err)
	dir := filepath.Join(data, "templates")
	foreign := []string{filepath.Join(dir, "notes.md"), filepath.Join(dir, PersonalTemplate+"-mine.md")}
	for _, p := range foreign {
		must(t, os.WriteFile(p, []byte("user"), 0600))
	}
	// A path outside the managed folder never prunes.
	must(t, PruneTemplates(data, PersonalTemplate, filepath.Join(src, "p.md")))
	must(t, PruneTemplates(data, PersonalTemplate, ""))
	for _, p := range paths {
		if _, err := os.Stat(p); err != nil {
			t.Fatal("pruned without a managed current copy", err)
		}
	}
	current := paths[2]
	again, _, changed, err := ImportLocalTemplate(data, PersonalTemplate, current)
	must(t, err)
	if changed || again != current {
		t.Fatal("re-save must be a no-op")
	}
	must(t, PruneTemplates(data, PersonalTemplate, strings.ToUpper(current)))
	for _, p := range paths[:2] {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("superseded copy kept", p)
		}
	}
	for _, p := range append(foreign, current, company) {
		if _, err := os.Stat(p); err != nil {
			t.Fatal("pruned a file that must stay", p)
		}
	}
}

func TestUploadManagedTemplatesUsesStableName(t *testing.T) {
	m := server()
	e, _, _ := device(t, m)
	login(t, e)
	src := t.TempDir()
	var names []string
	for i, content := range []string{"v1", "v2"} {
		p := filepath.Join(src, "p.md")
		must(t, os.WriteFile(p, []byte(content), 0600))
		path, _, _, err := ImportLocalTemplate(e.dataDir, PersonalTemplate, p)
		must(t, err)
		must(t, e.UploadLocalTemplates(t.Context(), path, ""))
		if m.uploads != i+1 {
			t.Fatal("upload count", m.uploads)
		}
		names = append(names, m.lastName)
	}
	if names[0] != PersonalTemplate+".md" || names[1] != names[0] {
		t.Fatal("managed copies must update one server record", names)
	}
	p := filepath.Join(src, "양식.md")
	must(t, os.WriteFile(p, []byte("v3"), 0600))
	must(t, e.UploadLocalTemplates(t.Context(), p, ""))
	if m.lastName != "양식.md" {
		t.Fatal("unmanaged file keeps its own name", m.lastName)
	}
}

func TestTemplatePathRejectsInvalidDigest(t *testing.T) {
	for _, sum := range []string{"", strings.Repeat("0", 63), strings.Repeat("g", 64), "../bad", strings.Repeat("0", 60) + "/../"} {
		if path, err := TemplatePath(t.TempDir(), PersonalTemplate, sum); err == nil || path != "" {
			t.Fatal(path, err)
		}
	}
}
