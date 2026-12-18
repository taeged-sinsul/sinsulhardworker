package sqlite

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"sinsulhardworker/internal/domain"
)

func (s *Store) state(key string) (string, error) {
	var value string
	err := s.db.QueryRow("SELECT value FROM sync_state WHERE key=?", key).Scan(&value)
	return value, err
}

func setState(tx *sql.Tx, values map[string]string) error {
	for k, v := range values {
		if _, err := tx.Exec("INSERT INTO sync_state VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", k, v); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) DeviceID() (string, error) { return s.state("device_id") }
func (s *Store) SyncCursor() (int64, error) {
	v, err := s.state("pull_cursor")
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(v, 10, 64)
}

func (s *Store) SetSyncCursor(cursor int64) error {
	if cursor < 0 {
		return errors.New("negative cursor")
	}
	_, err := s.db.Exec("UPDATE sync_state SET value=? WHERE key='pull_cursor'", cursor)
	return err
}

func (s *Store) Hydrated() (bool, error) {
	v, err := s.state("hydrated")
	return v == "1", err
}

func (s *Store) SyncAccount() (server, user string, err error) {
	err = s.db.QueryRow("SELECT (SELECT value FROM sync_state WHERE key='server_url'),(SELECT value FROM sync_state WHERE key='user_id')").Scan(&server, &user)
	return
}

var ErrAccountMismatch = errors.New("local database belongs to another PocketBase account or server")

// Bind the cursor and queue to the authenticated account, independently of
// the editable URL. Never replay a saved credential to a changed destination.
func (s *Store) BindAccount(server, email, user string) error {
	server = domain.NormalizePocketBaseURL(server)
	if user == "" {
		return errors.New("missing account ID")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var mismatch bool
	if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sync_state WHERE value<>'' AND
 ((key='server_url' AND value<>?) OR (key='user_id' AND value<>?)))`, server, user).Scan(&mismatch); err != nil {
		return err
	}
	if mismatch {
		return ErrAccountMismatch
	}
	// Discard only pre-login preferences. A later edit during the snapshot
	// fetch is a real user change, as are edits on an already hydrated PC.
	empty, err := localEmpty(tx)
	if err != nil {
		return err
	}
	if empty {
		if _, err = tx.Exec(`DELETE FROM sync_outbox WHERE entity_type=? AND sent_at=''
 AND (SELECT value FROM sync_state WHERE key='hydrated')='0'`, domain.EntityAppSettings); err != nil {
			return err
		}
	}
	v, err := settings(tx)
	if err != nil {
		return err
	}
	v.PocketBaseURL, v.PocketBaseEmail = server, email
	if err = writeSettings(tx, v); err != nil {
		return err
	}
	if err = setState(tx, map[string]string{"user_id": user, "server_url": server}); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) RecordSyncResult(message string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	values := map[string]string{"last_sync_error": message}
	if message == "" {
		values["last_sync_at"] = time.Now().UTC().Format(time.RFC3339)
		values["hydrated"] = "1"
	}
	if err = setState(tx, values); err != nil {
		return err
	}
	return tx.Commit()
}

// Tombstones are data too. A database with pending deletions is not fresh.
func localEmpty(db reader) (bool, error) {
	var empty bool
	err := db.QueryRow(`SELECT NOT EXISTS(SELECT 1 FROM workflows UNION ALL SELECT 1 FROM work_items
 UNION ALL SELECT 1 FROM managed_files
 UNION ALL SELECT 1 FROM daily_notes UNION ALL SELECT 1 FROM long_term_tasks UNION ALL SELECT 1 FROM overtime_entries)`).Scan(&empty)
	return empty, err
}
func (s *Store) IsLocalDataEmpty() (bool, error) { return localEmpty(s.db) }

// Daily backup may overlap a manual upload. Keep active staging directories
// out of crash recovery, including while the upload is waiting on the network.
var uploadDirs = struct {
	sync.Mutex
	active map[string]bool
}{active: make(map[string]bool)}

func cleanUploadDirs(dir string) error {
	uploadDirs.Lock()
	defer uploadDirs.Unlock()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), ".upload-") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if !uploadDirs.active[path] {
			if err := os.RemoveAll(path); err != nil {
				return err
			}
		}
	}
	return nil
}

func NewUploadDir(parent string) (string, func(), error) {
	if err := os.MkdirAll(parent, 0700); err != nil {
		return "", nil, err
	}
	if err := cleanUploadDirs(parent); err != nil {
		return "", nil, err
	}
	uploadDirs.Lock()
	defer uploadDirs.Unlock()
	dir, err := os.MkdirTemp(parent, ".upload-*")
	if err != nil {
		return "", nil, err
	}
	uploadDirs.active[dir] = true
	return dir, func() {
		uploadDirs.Lock()
		defer uploadDirs.Unlock()
		delete(uploadDirs.active, dir)
		os.RemoveAll(dir)
	}, nil
}

// CreateUploadSnapshot vacuums the sanitized copy a second time so even
// freelist pages cannot contain deleted DPAPI ciphertext or local settings.
// Pending export manifests stay outside SQLite. Only the shared report UID,
// hashes and timestamps survive here. All local export paths are scrubbed.
func (s *Store) CreateUploadSnapshot(path string) error {
	temp := path + ".local"
	if _, err := s.db.Exec("VACUUM INTO ?", temp); err != nil {
		return err
	}
	defer os.Remove(temp)
	db, err := sql.Open("sqlite", temp+"?_pragma=temp_store(MEMORY)")
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err = db.Exec(`DELETE FROM secrets; DELETE FROM settings; UPDATE sync_state SET value=CASE WHEN key IN ('hydrated','pull_cursor') THEN '0' ELSE '' END;
 DELETE FROM sync_outbox; DELETE FROM legacy_sync_outbox;
 UPDATE managed_files SET local_path=''; DELETE FROM activity_logs;
 UPDATE report_exports SET output_dir='',personal_path='',company_path='';`); err != nil {
		return err
	}
	_, err = db.Exec("VACUUM INTO ?", path)
	return err
}
