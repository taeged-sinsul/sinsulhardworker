package updater

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
)

type FileSystem interface {
	Rename(string, string) error
	Remove(string) error
	Lstat(string) (fs.FileInfo, error)
	Launch(string, ...string) error
}

type OS struct{}

func (OS) Rename(from, to string) error           { return os.Rename(from, to) }
func (OS) Remove(path string) error               { return os.Remove(path) }
func (OS) Lstat(path string) (fs.FileInfo, error) { return os.Lstat(path) }
func (OS) Launch(path string, args ...string) error {
	child := exec.Command(path, args...)
	if err := child.Start(); err != nil {
		return err
	}
	_ = child.Process.Release()
	return nil
}

var stagingDir = regexp.MustCompile(`^shw-update-[0-9]+$`)

// Cleanup runs after successful initialization. Only remove known regular files
// in our staging directories. Never walk or recursively remove the data tree.
func Cleanup(root string) error {
	if !filepath.IsAbs(root) {
		return errors.New("absolute update directory required")
	}
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() || !stagingDir.MatchString(entry.Name()) {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		files, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		empty := true
		for _, f := range files {
			switch f.Name() {
			case archiveName, replacementName, backupName:
				if f.Type().IsRegular() {
					if err := os.Remove(filepath.Join(dir, f.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
						return err
					}
					continue
				}
			}
			empty = false
		}
		if empty {
			if err := os.Remove(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

func swap(files FileSystem, exe, temp string) error {
	old := filepath.Join(filepath.Dir(temp), backupName)
	if _, err := files.Lstat(old); err == nil {
		return errors.New("previous backup still exists")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := files.Rename(exe, old); err != nil {
		return err
	}
	if err := files.Rename(temp, exe); err != nil {
		return errors.Join(err, files.Rename(old, exe))
	}
	if err := files.Launch(exe, "--updated"); err != nil {
		if moveErr := files.Rename(exe, temp); moveErr != nil {
			return errors.Join(err, moveErr)
		}
		return errors.Join(err, files.Rename(old, exe))
	}
	return nil
}
