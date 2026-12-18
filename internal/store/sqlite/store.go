package sqlite

import (
	"database/sql"
	_ "embed"
	"fmt"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
	"sinsulhardworker/internal/domain"
)

//go:embed schema.sql
var schema string

//go:embed v2.sql
var v2 string

//go:embed v3.sql
var v3 string

//go:embed v4.sql
var v4 string

type Store struct {
	db    *sql.DB
	paths domain.PortablePaths
}

func Open(path string) (*Store, error) {
	// A second invocation may briefly open the same database to add work or export.
	db, err := sql.Open("sqlite", path+"?_pragma=temp_store(MEMORY)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if path != ":memory:" {
		s.paths = domain.PathsFor(filepath.Dir(path))
	}
	if err = s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Keep managed paths relative on disk, including for custom --data-dir roots.
// A user-selected external import or upload source is left unchanged.
func (s *Store) storedPath(path string) string {
	if s.paths.DataDir != "" && filepath.IsAbs(path) {
		if rel, err := filepath.Rel(s.paths.DataDir, path); err == nil && filepath.IsLocal(rel) {
			return rel
		}
	}
	return path
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err = tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	switch version {
	case 0:
		if _, err = tx.Exec(schema); err != nil {
			return err
		}
		fallthrough
	case 1:
		if _, err = tx.Exec(v2); err != nil {
			return err
		}
	case 2, 3, 4:
	default:
		return fmt.Errorf("unsupported schema version %d", version)
	}
	// Optional v2 extension, also for databases created before one-off notes.
	if _, err = tx.Exec("CREATE TABLE IF NOT EXISTS item_notes (item_id INTEGER PRIMARY KEY REFERENCES work_items(id), note TEXT NOT NULL)"); err != nil {
		return err
	}
	if version < 3 {
		if _, err = tx.Exec(v3); err != nil {
			return err
		}
	}
	if version < 4 {
		for _, column := range []struct{ name, def string }{{"signal_id", "''"}, {"attachments_json", "'[]'"}} {
			var present bool
			if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('work_items') WHERE name=?)", column.name).Scan(&present); err != nil {
				return err
			}
			if !present {
				if _, err = tx.Exec("ALTER TABLE work_items ADD COLUMN " + column.name + " TEXT NOT NULL DEFAULT " + column.def); err != nil {
					return err
				}
			}
		}
		if _, err = tx.Exec(v4); err != nil {
			return err
		}
	}
	// Also install the ack queue on existing v4 databases. A synced work
	// item can arrive before its signal, so the queue has no foreign key.
	if _, err = tx.Exec(`CREATE TABLE IF NOT EXISTS signal_acks (
		id TEXT PRIMARY KEY, status TEXT NOT NULL CHECK(status IN ('done','dismissed')))`); err != nil {
		return err
	}
	if version < 3 {
		if err = seedOutbox(tx); err != nil {
			return err
		}
	}
	if _, err = tx.Exec("INSERT INTO sync_state VALUES('device_id',lower(hex(randomblob(16)))) ON CONFLICT(key) DO UPDATE SET value=excluded.value WHERE value=''"); err != nil {
		return err
	}
	return tx.Commit()
}

// commitChange writes a single sync intent in the same transaction as its data.
func commitChange(tx *sql.Tx, entity, op string, id any) error {
	if err := enqueue(tx, entity, op, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) change(entity, op, query string, args ...any) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var id int64
	if err = tx.QueryRow(query+" RETURNING id", args...).Scan(&id); err != nil {
		return 0, err
	}
	return id, commitChange(tx, entity, op, id)
}

func (s *Store) AddWorkflow(w domain.Workflow) (int64, error) {
	return s.change(domain.EntityRoutineRule, "create", "INSERT INTO workflows(title,trigger) VALUES(?,?)", w.Title, w.Trigger)
}

func (s *Store) Workflows() ([]domain.Workflow, error) {
	rows, err := s.db.Query("SELECT id,title,trigger FROM workflows WHERE deleted_at IS NULL ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Workflow
	for rows.Next() {
		var w domain.Workflow
		if err = rows.Scan(&w.ID, &w.Title, &w.Trigger); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// History includes completed work even after archival.
func (s *Store) History(day time.Time) ([]domain.JournalEntry, error) {
	a, b := domain.Day(day)
	rows, err := s.db.Query(`SELECT item_id,title,kind,recorded,note FROM journal JOIN work_items ON work_items.id=item_id
 WHERE recorded>=? AND recorded<? ORDER BY recorded,item_id`, a.UnixMilli(), b.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.JournalEntry
	for rows.Next() {
		var j domain.JournalEntry
		var stamp int64
		if err = rows.Scan(&j.ItemID, &j.Title, &j.Kind, &stamp, &j.Note); err != nil {
			return nil, err
		}
		j.At = time.UnixMilli(stamp)
		out = append(out, j)
	}
	return out, rows.Err()
}
