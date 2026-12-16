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
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

const asset = "sinsulhardworker.exe"
const maxBinary = 256 << 20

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
}

func (c Client) get(ctx context.Context, name string, w io.Writer, limit int64) error {
	if !repository.MatchString(c.Repository) {
		return errors.New("invalid repository")
	}
	url := "https://github.com/" + c.Repository + "/releases/latest/download/" + name
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}
	res, err := client.Do(req)
	if err != nil {
		return errors.New("release download failed")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return errors.New("release asset unavailable")
	}
	n, err := io.Copy(w, io.LimitReader(res.Body, limit+1))
	if err != nil || n == 0 || n > limit {
		return errors.New("invalid or incomplete release asset")
	}
	return nil
}

func (c Client) Check(ctx context.Context, current string) (Manifest, error) {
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
	if json.Unmarshal(raw.Bytes(), &m) != nil || !newer(m.Version, current) {
		return Manifest{}, ErrVersion
	}
	if hash, err := hex.DecodeString(m.SHA256); err != nil || len(hash) != sha256.Size {
		return Manifest{}, ErrChecksum
	}
	return m, nil
}

// Install rechecks the signed manifest and stages the binary on the same volume.
// Release the single-instance lock before relaunch and exit after success.
func (c Client) Install(ctx context.Context, current, exe string, fs FileSystem) error {
	if !filepath.IsAbs(exe) {
		return errors.New("absolute executable path required")
	}
	m, err := c.Check(ctx, current)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(exe), ".update-*.exe")
	if err != nil {
		return err
	}
	temp := f.Name()
	defer os.Remove(temp)
	h := sha256.New()
	err = c.get(ctx, asset, io.MultiWriter(f, h), maxBinary)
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
	if err = ctx.Err(); err != nil {
		return err
	}
	if fs == nil {
		fs = OS{}
	}
	return swap(fs, exe, temp)
}
