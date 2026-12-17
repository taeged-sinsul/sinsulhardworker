// Package updater authenticates release metadata before interpreting it.
package updater

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

const asset = "sinsulhardworker.exe"
const maxBinary = 256 << 20
const InstallTimeout = 3 * time.Minute

type Stage string

const (
	Checking    Stage = "checking"
	Downloading Stage = "downloading"
	Verifying   Stage = "verifying"
	Applying    Stage = "applying"
)

type Progress struct {
	Stage                 Stage
	BytesDone, BytesTotal int64 // A nonpositive total means unknown.
}

type ProgressFunc func(Progress)

var releaseHTTP = func() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = 30 * time.Second
	return &http.Client{Transport: t}
}()

type Manifest struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

var (
	ErrSignature = errors.New("invalid release signature")
	ErrVersion   = errors.New("release version invalid or not newer")
	ErrChecksum  = errors.New("invalid binary checksum")
	repository   = regexp.MustCompile(`^[a-zA-Z0-9_-]+/[a-zA-Z0-9_-][a-zA-Z0-9_.-]*$`)
)

type Client struct {
	Repository string // owner/repository
	PublicKey  ed25519.PublicKey
	HTTP       *http.Client
	Progress   ProgressFunc // Optional, called synchronously on the caller's goroutine.
	LogPath    string
}

func (c Client) report(p Progress) {
	if c.Progress != nil {
		c.Progress(p)
	}
}

type downloadWriter struct {
	ctx      context.Context
	dst      io.Writer
	progress Progress
	report   ProgressFunc
}

func (w *downloadWriter) Write(b []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := w.dst.Write(b)
	w.progress.BytesDone += int64(n)
	w.report(w.progress)
	if err == nil {
		err = w.ctx.Err()
	}
	return n, err
}

func (c Client) get(ctx context.Context, name string, w io.Writer, limit int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !repository.MatchString(c.Repository) {
		return errors.New("invalid repository")
	}
	endpoint := "https://github.com/" + c.Repository + "/releases/latest/download/" + name
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	client := c.HTTP
	if client == nil {
		client = releaseHTTP
	}
	res, err := client.Do(req)
	if err != nil {
		// Redirect URLs can contain signed query parameters. Keep only the cause.
		var u *url.Error
		if errors.As(err, &u) {
			err = u.Err
		}
		return fmt.Errorf("release download failed (%s): %w", name, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("release asset unavailable (%s, HTTP %d)", name, res.StatusCode)
	}
	if res.ContentLength > limit {
		return fmt.Errorf("incomplete release asset (%s): too large", name)
	}
	if name == asset {
		p := Progress{Stage: Downloading, BytesTotal: res.ContentLength}
		c.report(p)
		if err := ctx.Err(); err != nil {
			return err
		}
		w = &downloadWriter{ctx: ctx, dst: w, progress: p, report: c.report}
	}
	n, err := io.Copy(w, io.LimitReader(res.Body, limit+1))
	if name == asset {
		c.logf("download bytes=%d total=%d", n, res.ContentLength)
	}
	if cause := ctx.Err(); cause != nil {
		return cause
	}
	if err != nil {
		return fmt.Errorf("incomplete release asset (%s): %w", name, err)
	}
	if n == 0 || n > limit || res.ContentLength > 0 && n != res.ContentLength {
		return fmt.Errorf("invalid or incomplete release asset (%s)", name)
	}
	return nil
}

func (c Client) Check(ctx context.Context, current string) (m Manifest, err error) {
	defer func() { c.logResult("check", err) }()
	return c.check(ctx, current)
}

func (c Client) check(ctx context.Context, current string) (Manifest, error) {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	c.logf("checking repository=%q current=%q", c.Repository, current)
	c.report(Progress{Stage: Checking})
	var raw, sig bytes.Buffer
	if err := c.get(ctx, "manifest.json", &raw, 64<<10); err != nil {
		return Manifest{}, err
	}
	if err := c.get(ctx, "manifest.json.sig", &sig, ed25519.SignatureSize); err != nil {
		return Manifest{}, err
	}
	if len(c.PublicKey) != ed25519.PublicKeySize || !ed25519.Verify(c.PublicKey, raw.Bytes(), sig.Bytes()) {
		return Manifest{}, ErrSignature
	}
	var m Manifest
	if err := json.Unmarshal(raw.Bytes(), &m); err != nil {
		return Manifest{}, fmt.Errorf("invalid manifest: %w", err)
	}
	c.logf("signature verified manifest version=%q", m.Version)
	if !newer(m.Version, current) {
		return Manifest{}, ErrVersion
	}
	if hash, err := hex.DecodeString(m.SHA256); err != nil || len(hash) != sha256.Size {
		return Manifest{}, ErrChecksum
	}
	return m, nil
}

// Install rechecks the signed manifest and stages the binary on the same volume.
// The replacement waits for the caller to exit after a successful swap.
func (c Client) Install(ctx context.Context, current, exe string, fs FileSystem) (err error) {
	ctx, cancel := context.WithTimeout(ctx, InstallTimeout)
	defer cancel()
	c.logf("install start")
	defer func() { c.logResult("install", err) }()
	if !filepath.IsAbs(exe) {
		return errors.New("absolute executable path required")
	}
	m, err := c.check(ctx, current)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(exe), ".update-*.exe")
	if err != nil {
		return err
	}
	temp := f.Name()
	defer func() {
		if e := os.Remove(temp); e != nil && !errors.Is(e, os.ErrNotExist) {
			c.logf("staging cleanup failed: %v", e)
		}
	}()
	h := sha256.New()
	c.logf("download start")
	c.report(Progress{Stage: Downloading})
	err = c.get(ctx, asset, io.MultiWriter(f, h), maxBinary)
	if err == nil {
		c.report(Progress{Stage: Verifying})
		err = ctx.Err()
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	expected, _ := hex.DecodeString(m.SHA256)
	if !bytes.Equal(h.Sum(nil), expected) {
		return ErrChecksum
	}
	c.logf("checksum verified")
	if err := ctx.Err(); err != nil {
		return err
	}
	c.report(Progress{Stage: Applying})
	if fs == nil {
		fs = OS{}
	}
	// Once renaming starts, complete the swap or rollback without interruption.
	if err := ctx.Err(); err != nil {
		return err
	}
	c.logf("swap and restart")
	return swap(fs, exe, temp)
}
