package updater

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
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

// Only call CleanupOld after the replacement has successfully initialized.
func CleanupOld(files FileSystem, exe string) error {
	if files == nil {
		files = OS{}
	}
	err := files.Remove(exe + ".old")
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func swap(files FileSystem, exe, temp string) error {
	old := exe + ".old"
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
