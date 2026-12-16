package updater

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type testFS struct {
	OS
	failMove, failLaunch bool
	launched             string
}

var fail = errors.New("injected failure")

func (f *testFS) Rename(from, to string) error {
	if f.failMove && strings.HasPrefix(filepath.Base(from), ".update-") {
		return fail
	}
	return os.Rename(from, to)
}

func (f *testFS) Launch(path string, args ...string) error {
	f.launched = path + " " + strings.Join(args, " ")
	if f.failLaunch {
		return fail
	}
	return nil
}

func TestInstall(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		want error
	}{
		{"valid", nil}, {"tamper", ErrSignature}, {"checksum", ErrChecksum}, {"downgrade", ErrVersion}, {"move", fail}, {"launch", fail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			exe := filepath.Join(dir, asset)
			if err := os.WriteFile(exe, []byte("old"), 0600); err != nil {
				t.Fatal(err)
			}
			binary := []byte("new")
			raw := fmt.Appendf(nil, `{"version":"v1.10.0","sha256":"%x"}`, sha256.Sum256(binary))
			sig := ed25519.Sign(priv, raw)
			current := "v1.9.0"
			switch tc.name {
			case "tamper":
				raw[0] = '!' // Invalid JSON must fail authentication first.
			case "checksum":
				binary = []byte("changed")
			case "downgrade":
				current = "v2.0.0"
			}
			assets := map[string][]byte{"manifest.json": raw, "manifest.json.sig": sig, asset: binary}
			downloaded := false
			client := Client{Repository: "owner/example", PublicKey: pub, HTTP: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
				name := strings.TrimPrefix(r.URL.String(), "https://github.com/owner/example/releases/latest/download/")
				data, ok := assets[name]
				if !ok {
					t.Fatalf("unexpected URL %s", r.URL)
				}
				if name == asset {
					downloaded = true
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data))}, nil
			})}}
			files := &testFS{failMove: tc.name == "move", failLaunch: tc.name == "launch"}
			err := client.Install(context.Background(), current, exe, files)
			if !errors.Is(err, tc.want) {
				t.Fatal(err)
			}
			if downloaded && (tc.want == ErrVersion || tc.want == ErrSignature) {
				t.Fatal("download before verification")
			}
			want := "old"
			if err == nil {
				want = "new"
				old, err := os.ReadFile(exe + ".old")
				if err != nil || string(old) != "old" || files.launched != exe+" --updated" {
					t.Fatal(err, files.launched)
				}
				if err = CleanupOld(files, exe); err != nil {
					t.Fatal(err)
				}
			}
			got, err := os.ReadFile(exe)
			if err != nil || string(got) != want {
				t.Fatal(err, string(got))
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 1 {
				t.Fatal(err, entries)
			}
		})
	}
}

func TestSemver(t *testing.T) {
	ordered := []string{"1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta", "1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0", "v1.0.1"}
	for i, a := range ordered {
		for j, b := range ordered {
			if newer(a, b) != (i > j) {
				t.Fatal(a, b)
			}
		}
	}
	for _, bad := range []string{"v1.0.0+build", "v2", "v2.01.0", "2.0.0-01", "2.0.0+", "dev"} {
		if newer(bad, "1.0.0") {
			t.Fatal(bad)
		}
	}
}
