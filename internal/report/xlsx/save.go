package xlsx

import (
	"errors"
	"fmt"
	"io"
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
	if err = errors.Join(err, tmp.Close()); err != nil {
		return "", errors.Join(err, os.Remove(name))
	}
	return name, nil
}

// PublishNew retains the stage for recovery. Hard links publish atomically.
// FAT/exFAT cannot link, so exclusively create the destination and copy.
// Return the copy's identity for rollback without deleting another writer's file.
func PublishNew(stage, path string) (os.FileInfo, error) {
	if err := os.Link(stage, path); err == nil || errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	return copyExclusive(stage, path)
}

func copyExclusive(stage, path string) (os.FileInfo, error) {
	src, err := os.Open(stage)
	if err != nil {
		return nil, err
	}
	defer src.Close()
	dst, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	info, err := dst.Stat()
	if err == nil {
		_, err = io.Copy(dst, src)
	}
	if err == nil {
		err = dst.Sync()
	}
	if err = errors.Join(err, dst.Close()); err != nil {
		if current, e := os.Lstat(path); e == nil && os.SameFile(info, current) {
			err = errors.Join(err, os.Remove(path))
		}
		return nil, err
	}
	return info, nil
}

// CommitStaged publishes without ever replacing an existing file.
func CommitStaged(tmp, path string, policy OnExists) (string, error) {
	if policy == "" {
		policy = OnExistsSuffix
	}
	for n := 1; n < 10000; n++ {
		cand := Candidate(path, n)
		_, err := PublishNew(tmp, cand)
		if err == nil {
			os.Remove(tmp)
			return cand, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		if policy == OnExistsFail {
			return "", fmt.Errorf("%w: %s", ErrExists, cand)
		}
	}
	return "", fmt.Errorf("xlsx: no free file name for %s", path)
}

// WriteNew writes data to path without overwriting existing files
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
