package sqlite

import (
	"errors"
	"os"
	"path/filepath"
	"time"
)

// BackupDaily publishes at most one complete snapshot per local day.
func (s *Store) BackupDaily(backupDir string, keep int) error {
	return s.backupAt(backupDir, keep, time.Now())
}

func (s *Store) backupAt(dir string, keep int, now time.Time) error {
	if keep <= 0 {
		keep = 7
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err := cleanUploadDirs(dir); err != nil {
		return err
	}
	const pattern = "work-2006-01-02.db"
	dst := filepath.Join(dir, now.Format(pattern))
	if info, err := os.Stat(dst); errors.Is(err, os.ErrNotExist) {
		tmp, err := os.MkdirTemp(dir, ".snapshot-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		path := filepath.Join(tmp, "work.db")
		if _, err = s.db.Exec("VACUUM INTO ?", path); err != nil {
			return err
		}
		if err = os.Rename(path, dst); err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else if !info.Mode().IsRegular() || info.Size() == 0 {
		return errors.New("invalid existing backup")
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for n := len(files) - 1; n >= 0; n-- {
		f := files[n]
		if _, err = time.Parse(pattern, f.Name()); err != nil || !f.Type().IsRegular() {
			continue
		}
		keep--
		if keep < 0 {
			if err = os.Remove(filepath.Join(dir, f.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}
