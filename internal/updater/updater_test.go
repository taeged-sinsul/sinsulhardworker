package updater

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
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
	if f.failMove && filepath.Base(from) == replacementName {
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
		{"valid", nil}, {"wrong asset", ErrArchive}, {"exe checksum", ErrChecksum}, {"corrupt", ErrArchive}, {"extra", ErrArchive}, {"tamper", ErrSignature}, {"checksum", ErrChecksum}, {"downgrade", ErrVersion}, {"move", fail}, {"launch", fail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			exe := filepath.Join(dir, executable)
			if err := os.WriteFile(exe, []byte("old"), 0600); err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(dir, "data", "tmp", "updates")
			if err := os.MkdirAll(root, 0700); err != nil {
				t.Fatal(err)
			}
			db := filepath.Join(dir, "data", "work.db")
			if err := os.WriteFile(db, []byte("existing"), 0600); err != nil {
				t.Fatal(err)
			}
			binary := makeZip(t, executable, "data/")
			expected := []byte("new")
			name := asset
			switch tc.name {
			case "exe checksum":
				expected = []byte("other")
			case "corrupt":
				binary = []byte("invalid zip")
			case "extra":
				binary = makeZip(t, executable, "data/work.db")
			case "wrong asset":
				name = executable
			}
			raw := fmt.Appendf(nil, `{"version":"v1.10.0","asset":"%s","sha256":"%x","exe_sha256":"%x"}`, name, sha256.Sum256(binary), sha256.Sum256(expected))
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
			logPath := filepath.Join(t.TempDir(), "logs", "updater.log")
			var events []Progress
			client := Client{Repository: "owner/example", PublicKey: pub, LogPath: logPath, HTTP: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
				name := strings.TrimPrefix(r.URL.String(), "https://github.com/owner/example/releases/latest/download/")
				data, ok := assets[name]
				if !ok {
					t.Fatalf("unexpected URL %s", r.URL)
				}
				if name == asset {
					downloaded = true
					if deadline, ok := r.Context().Deadline(); !ok || time.Until(deadline) > 3*time.Minute || time.Until(deadline) < 2*time.Minute {
						t.Fatal("unexpected install deadline", deadline)
					}
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data)), ContentLength: int64(len(data))}, nil
			})}}
			client.Progress = func(p Progress) { events = append(events, p) }
			files := &testFS{failMove: tc.name == "move", failLaunch: tc.name == "launch"}
			err := client.Install(context.Background(), current, exe, files)
			if !errors.Is(err, tc.want) {
				t.Fatal(err)
			}
			if downloaded && (tc.want == ErrVersion || tc.want == ErrSignature || tc.name == "wrong asset") {
				t.Fatal("download before verification")
			}
			log, readErr := os.ReadFile(logPath)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if _, e := time.Parse(time.RFC3339, strings.Fields(string(log))[0]); e != nil {
				t.Fatal(e)
			}
			if err != nil && !strings.Contains(string(log), tc.want.Error()) {
				t.Fatal("missing error detail", string(log))
			}
			if tc.want == ErrChecksum && (events[len(events)-1].Stage != Verifying || files.launched != "") {
				t.Fatal("bad checksum advanced past verification", events)
			}
			want := "old"
			if err == nil {
				var stages []Stage
				for _, p := range events {
					stages = append(stages, p.Stage)
				}
				if !slices.Equal(slices.Compact(stages), []Stage{Checking, Downloading, Verifying, Applying}) ||
					!slices.Contains(events, Progress{Stage: Downloading, BytesDone: int64(len(binary)), BytesTotal: int64(len(binary))}) {
					t.Fatal(events)
				}
				for _, text := range []string{"install start", "signature verified", "version=\"v1.10.0\"", fmt.Sprintf("download bytes=%d", len(binary)), "checksum verified", "swap and restart", "install succeeded"} {
					if !strings.Contains(string(log), text) {
						t.Fatal(text, string(log))
					}
				}
				want = "new"
				backups, err := filepath.Glob(filepath.Join(root, "shw-update-*", backupName))
				if err != nil || len(backups) != 1 {
					t.Fatal(err, backups)
				}
				old, err := os.ReadFile(backups[0])
				if err != nil || string(old) != "old" || files.launched != exe+" --updated" {
					t.Fatal(err, files.launched)
				}
				if err = Cleanup(root); err != nil {
					t.Fatal(err)
				}
			}
			got, err := os.ReadFile(exe)
			if err != nil || string(got) != want {
				t.Fatal(err, string(got))
			}
			if got, err := os.ReadFile(db); err != nil || string(got) != "existing" {
				t.Fatal("data changed", err)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 2 {
				t.Fatal(entries, err)
			}
			entries, err := os.ReadDir(root)
			if err != nil || len(entries) != 0 {
				t.Fatal(err, entries)
			}
		})
	}
}

func TestMetadataTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		client := Client{Repository: "owner/example", HTTP: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Path, ".json") {
				time.Sleep(10 * time.Second)
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}"))}, nil
			}
			<-r.Context().Done()
			return nil, r.Context().Err()
		})}}
		if _, err := client.Check(t.Context(), "v1.0.0"); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 25*time.Second {
			t.Fatal(err, time.Since(start))
		}
	})
	if releaseHTTP.Transport.(*http.Transport).ResponseHeaderTimeout != 30*time.Second {
		t.Fatal("missing response header deadline")
	}
}

func TestCancelPartialDownload(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	raw := fmt.Appendf(nil, `{"version":"v2.0.0","asset":"%s","sha256":"%x","exe_sha256":"%x"}`, asset, sha256.Sum256([]byte("complete")), sha256.Sum256([]byte("new")))
	disconnected := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch filepath.Base(r.URL.Path) {
		case "manifest.json":
			w.Write(raw)
		case "manifest.json.sig":
			w.Write(ed25519.Sign(priv, raw))
		case asset:
			w.Write([]byte("part"))
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			close(disconnected)
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dir := t.TempDir()
	exe := filepath.Join(dir, executable)
	if err := os.WriteFile(exe, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	client := Client{Repository: "owner/example", PublicKey: pub, LogPath: filepath.Join(t.TempDir(), "updater.log")}
	client.TmpDir = filepath.Join(t.TempDir(), "tmp", "updates")
	client.HTTP = &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		req := r.Clone(r.Context())
		req.URL.Scheme, req.URL.Host = "http", server.Listener.Addr().String()
		return http.DefaultTransport.RoundTrip(req)
	})}
	client.Progress = func(p Progress) {
		if p.Stage == Downloading && p.BytesDone > 0 {
			files, _ := filepath.Glob(filepath.Join(client.TmpDir, "shw-update-*", archiveName))
			if p.BytesTotal > 0 || p.BytesDone != 4 || len(files) != 1 {
				t.Errorf("expected partial staging file: %+v %v", p, files)
			}
			cancel()
		}
	}
	files := &testFS{}
	if err := client.Install(ctx, "v1.0.0", exe, files); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	select {
	case <-disconnected:
	case <-time.After(3 * time.Second):
		t.Fatal("request was not canceled")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != executable || files.launched != "" {
		t.Fatal(err, entries, files.launched)
	}
	if dirs, err := os.ReadDir(client.TmpDir); err != nil || len(dirs) != 0 {
		t.Fatal(dirs, err)
	}
	log, err := os.ReadFile(client.LogPath)
	if err != nil || !strings.Contains(string(log), "install canceled") || !strings.Contains(string(log), "download bytes=4") {
		t.Fatal(err, string(log))
	}
}

func TestLogLimitAndOpenFailure(t *testing.T) {
	dir := t.TempDir()
	client := Client{LogPath: filepath.Join(dir, "updater.log")}
	if err := os.WriteFile(client.LogPath, make([]byte, maxLogSize), 0600); err != nil {
		t.Fatal(err)
	}
	client.logf("new entry")
	if log, err := os.ReadFile(client.LogPath); err != nil || len(log) > maxLogSize || !strings.Contains(string(log), "new entry") {
		t.Fatal(err, len(log))
	}
	client.LogPath = dir
	if _, err := client.Check(t.Context(), "v1.0.0"); err == nil || err.Error() != "invalid repository" {
		t.Fatal("log failure changed check result", err)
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

func makeZip(t *testing.T, names ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, name := range names {
		h := zip.FileHeader{Name: name, Method: zip.Deflate}
		switch name {
		case "link":
			h.Name = executable
			h.SetMode(os.ModeSymlink | 0700)
		case "pipe":
			h.Name = executable
			h.SetMode(os.ModeNamedPipe | 0600)
		case "data/":
			h.SetMode(os.ModeDir | 0755)
		}
		dst, err := w.CreateHeader(&h)
		if err != nil {
			t.Fatal(err)
		}
		if name != "data/" {
			if _, err = dst.Write([]byte("new")); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestZIPAllowlist(t *testing.T) {
	for _, names := range [][]string{
		{"data/"}, {executable}, {executable, executable, "data/"}, {executable, "data/", "data/"}, {"link", "data/"}, {"pipe", "data/"},
		{executable, "../outside"}, {executable, "/abs"}, {executable, "data\\work.db"}, {executable, "data/extra"},
		{"SinsulHardWorker/" + executable}, {"../" + executable}, {"C:\\" + executable},
	} {
		t.Run(strings.Join(names, ","), func(t *testing.T) {
			dir := t.TempDir()
			src, dst := filepath.Join(dir, archiveName), filepath.Join(dir, replacementName)
			if err := os.WriteFile(src, makeZip(t, names...), 0600); err != nil {
				t.Fatal(err)
			}
			if err := extract(t.Context(), src, dst, fmt.Sprintf("%x", sha256.Sum256([]byte("new"))), maxBinary); !errors.Is(err, ErrArchive) {
				t.Fatal(err)
			}
			if _, err := os.Stat(dst); !os.IsNotExist(err) {
				t.Fatal("wrote invalid entry")
			}
		})
	}
}

func TestDecompressionLimit(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, archiveName), filepath.Join(dir, replacementName)
	if err := os.WriteFile(src, makeZip(t, executable, "data/"), 0600); err != nil {
		t.Fatal(err)
	}
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte("new")))
	if err := extract(t.Context(), src, dst, hash, 2); !errors.Is(err, ErrArchive) {
		t.Fatal(err)
	}
	if err := extract(t.Context(), src, dst, hash, 3); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupPreservesUnknownFiles(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "shw-update-123")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	keep := []string{filepath.Join(root, backupName), filepath.Join(root, executable+".old"), filepath.Join(dir, "work.db")}
	staging := filepath.Join(dir, backupName)
	for _, path := range append(keep, staging) {
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := Cleanup(root); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range keep {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(staging); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestMalformedSignedHashes(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	valid := strings.Repeat("a", 64)
	for _, pair := range [][2]string{{valid, ""}, {valid, strings.Repeat("z", 64)}, {"abcd", valid}} {
		raw := fmt.Appendf(nil, `{"version":"v2.0.0","asset":"%s","sha256":"%s","exe_sha256":"%s"}`, asset, pair[0], pair[1])
		client := Client{Repository: "owner/repo", PublicKey: pub, HTTP: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
			data := raw
			if strings.HasSuffix(r.URL.Path, ".sig") {
				data = ed25519.Sign(priv, raw)
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(data))}, nil
		})}}
		if _, err := client.Check(t.Context(), "v1.0.0"); !errors.Is(err, ErrChecksum) {
			t.Fatal(err)
		}
	}
}
