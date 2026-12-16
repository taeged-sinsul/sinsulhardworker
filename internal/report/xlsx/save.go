package xlsx

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// OnExists decides what happens when the destination file already exists.
// Existing files are never overwritten.
type OnExists string

const (
	OnExistsSuffix OnExists = "suffix" // default: name_2.ext, name_3.ext, ...
	OnExistsFail   OnExists = "fail"
)

// ErrExists is returned with OnExistsFail.
var ErrExists = fmt.Errorf("xlsx: destination exists: %w", fs.ErrExist)

// Candidate returns the n-th collision-free candidate for path (n=1 is path).
func Candidate(path string, n int) string {
	if n <= 1 {
		return path
	}
	ext := filepath.Ext(path)
	return fmt.Sprintf("%s_%d%s", strings.TrimSuffix(path, ext), n, ext)
}

// StageFile writes data to a synced temporary file next to path.
func StageFile(path string, data []byte) (string, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".~"+filepath.Base(path)+".*.tmp")
	if err != nil {
		return "", err
	}
	name := tmp.Name()
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(name)
		return "", err
	}
	return name, nil
}

// CommitStaged moves a staged temp file to path (or a suffixed candidate)
// without ever replacing an existing file. A hard link gives an atomic
// no-clobber publish; filesystems without links fall back to stat+rename.
func CommitStaged(tmp, path string, policy OnExists) (string, error) {
	if policy == "" {
		policy = OnExistsSuffix
	}
	for n := 1; n < 10000; n++ {
		cand := Candidate(path, n)
		err := os.Link(tmp, cand)
		if err == nil {
			os.Remove(tmp)
			return cand, nil
		}
		exists := errors.Is(err, fs.ErrExist)
		if !exists {
			if _, serr := os.Lstat(cand); serr == nil {
				exists = true
			} else if errors.Is(serr, fs.ErrNotExist) {
				if rerr := os.Rename(tmp, cand); rerr != nil {
					return "", rerr
				}
				return cand, nil
			} else {
				return "", serr
			}
		}
		if policy == OnExistsFail {
			return "", fmt.Errorf("%w: %s", ErrExists, cand)
		}
	}
	return "", fmt.Errorf("xlsx: no free file name for %s", path)
}

// WriteNew atomically writes data to path without overwriting existing files
// and returns the path actually written.
func WriteNew(path string, data []byte, policy OnExists) (string, error) {
	tmp, err := StageFile(path, data)
	if err != nil {
		return "", err
	}
	final, err := CommitStaged(tmp, path, policy)
	if err != nil {
		os.Remove(tmp)
		return "", err
	}
	return final, nil
}
