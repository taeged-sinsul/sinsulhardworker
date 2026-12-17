package sqlite

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
)

// ImportLegacy copies an older database at src to dst when dst does not
// exist yet. VACUUM INTO takes a consistent snapshot without migrating src,
// so the old schema and data stay as they were; opening dst with Open
// upgrades the copy. It reports whether a copy was made.
func ImportLegacy(src, dst string) (bool, error) {
	if _, err := os.Stat(dst); err == nil || !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if info, err := os.Stat(src); err != nil || !info.Mode().IsRegular() {
		if err == nil || errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return false, err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dst), ".import-")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(tmp)
	db, err := sql.Open("sqlite", src+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return false, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	staged := filepath.Join(tmp, filepath.Base(dst))
	if _, err = db.Exec("VACUUM INTO ?", staged); err != nil {
		return false, err
	}
	if err = db.Close(); err != nil {
		return false, err
	}
	if err = os.Rename(staged, dst); err != nil {
		return false, err
	}
	return true, nil
}
