// Package updater authenticates release metadata before interpreting it.
package updater

import (
	"archive/zip"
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
	"strings"
	"time"

	"sinsulhardworker/internal/domain"
)

const asset = "sinsulhardworker-windows-amd64.zip"
const executable = "sinsulhardworker.exe"
const archiveName = "release.zip"
const replacementName = "replacement.exe"
const backupName = "previous.exe"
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
	Version   string `json:"version"`
	Asset     string `json:"asset"`
	SHA256    string `json:"sha256"`
	ExeSHA256 string `json:"exe_sha256"`
}

var (
	ErrSignature = errors.New("invalid release signature")
	ErrVersion   = errors.New("release version invalid or not newer")
	ErrChecksum  = errors.New("invalid release checksum")
	ErrArchive   = errors.New("invalid portable ZIP")
	repository   = regexp.MustCompile(`^[a-zA-Z0-9_-]+/[a-zA-Z0-9_-][a-zA-Z0-9_.-]*$`)
)

type Client struct {
	Repository string // owner/repository
	PublicKey  ed25519.PublicKey
	HTTP       *http.Client
	Progress   ProgressFunc // Optional, called synchronously on the caller's goroutine.
	LogPath    string
	TmpDir     string // Dedicated data/tmp/updates directory. Defaults to the portable path beside exe.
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
	if m.Asset != asset {
		return Manifest{}, ErrArchive
	}
	for _, value := range []string{m.SHA256, m.ExeSHA256} {
		if hash, err := hex.DecodeString(value); err != nil || len(hash) != sha256.Size {
			return Manifest{}, ErrChecksum
		}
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
	if !filepath.IsAbs(exe) || !strings.EqualFold(filepath.Base(exe), executable) {
		return errors.New("absolute path to sinsulhardworker.exe required")
	}
	m, err := c.check(ctx, current)
	if err != nil {
		return err
	}
	root := c.TmpDir
	if root == "" {
		root = domain.PathsFor(filepath.Join(filepath.Dir(exe), "data")).UpdatesTmpDir()
	}
	if !filepath.IsAbs(root) {
		return errors.New("absolute update directory required")
	}
	if err = os.MkdirAll(root, 0700); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(root, "shw-update-*")
	if err != nil {
		return err
	}
	// Leave a live backup for the new process, including on failed rollback.
	archive := filepath.Join(dir, archiveName)
	temp := filepath.Join(dir, replacementName)
	defer func() {
		os.Remove(archive)
		os.Remove(temp)
		os.Remove(dir) // succeeds only if empty
	}()
	f, err := os.OpenFile(archive, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	h := sha256.New()
	c.logf("download start")
	c.report(Progress{Stage: Downloading})
	err = c.get(ctx, asset, io.MultiWriter(f, h), maxBinary+(1<<20))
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
	if err = extract(ctx, archive, temp, m.ExeSHA256, maxBinary); err != nil {
		return err
	}
	c.logf("ZIP and executable checksum verified")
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

// extract never uses an archive entry as a filesystem path.
func extract(ctx context.Context, archive, temp, expected string, limit int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	z, err := zip.OpenReader(archive)
	if z != nil {
		defer z.Close()
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrArchive, err)
	}
	var binary *zip.File
	var dataDir bool
	for _, f := range z.File {
		switch f.Name {
		case executable:
			if binary != nil || !f.Mode().IsRegular() || f.UncompressedSize64 == 0 || f.UncompressedSize64 > uint64(limit) {
				return ErrArchive
			}
			binary = f
		case "data/":
			if dataDir || f.Mode().Type() != os.ModeDir || f.UncompressedSize64 != 0 || f.CompressedSize64 != 0 {
				return ErrArchive
			}
			dataDir = true
		default:
			return ErrArchive
		}
	}
	if binary == nil || !dataDir {
		return ErrArchive
	}
	src, err := binary.Open()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrArchive, err)
	}
	defer src.Close()
	dst, err := os.OpenFile(temp, os.O_EXCL|os.O_CREATE|os.O_WRONLY, 0700)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, h), io.LimitReader(cancelReader{ctx, src}, limit+1))
	if err == nil && (n > limit || uint64(n) != binary.UncompressedSize64) {
		err = ErrArchive
	}
	if err == nil && !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), expected) {
		err = ErrChecksum
	}
	if err == nil {
		err = dst.Sync()
	}
	return errors.Join(err, dst.Close())
}

type cancelReader struct {
	ctx context.Context
	io.Reader
}

func (r cancelReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(b)
}
