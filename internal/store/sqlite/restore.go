package sqlite

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"sinsulhardworker/internal/domain"
)

type SyncRecord struct {
	EntityType  string          `json:"entity_type"`
	EntityUID   string          `json:"entity_uid"`
	Revision    int64           `json:"revision"`
	DeletedAt   string          `json:"deleted_at"`
	PayloadJSON json.RawMessage `json:"payload_json"`
}

func (s *Store) ApplyRemoteRecord(rec SyncRecord) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = applyRecord(tx, rec); err != nil {
		return err
	}
	return tx.Commit()
}

func backupNotes(tx *sql.Tx, date string) error {
	_, err := tx.Exec(`INSERT OR IGNORE INTO daily_note_conflicts(date,raw_text,revision,saved_at)
 SELECT date,raw_text,revision,? FROM daily_notes WHERE (?='' OR date=?) AND deleted_at=''
 AND EXISTS(SELECT 1 FROM sync_outbox WHERE entity_type='daily_note' AND entity_uid=date AND sent_at='')`, timestamp(), date, date)
	return err
}

func applyRecord(tx *sql.Tx, r SyncRecord) error {
	spec, ok := specs[r.EntityType]
	if !ok || r.EntityUID == "" || r.Revision < 0 {
		return errors.New("invalid sync record")
	}
	if spec.key == "date" {
		if _, err := time.Parse(time.DateOnly, r.EntityUID); err != nil {
			return err
		}
	}
	if r.EntityType == domain.EntityAppSettings && r.EntityUID != "settings" {
		return errors.New("invalid settings ID")
	}
	if r.DeletedAt != "" {
		if _, err := time.Parse(time.RFC3339Nano, r.DeletedAt); err != nil {
			return err
		}
	}
	var stale, pending bool
	// A failed pull can resume before our last acknowledged write. Never
	// replay an older intermediate version over the user's accepted edit.
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sync_versions WHERE entity_type=?1 AND entity_uid=?2 AND revision>=?3)
 OR EXISTS(SELECT 1 FROM sync_outbox WHERE entity_type=?1 AND entity_uid=?2 AND sent_at<>'' AND base_revision>=?3),
 EXISTS(SELECT 1 FROM sync_outbox WHERE entity_type=?1 AND entity_uid=?2 AND sent_at='')`, r.EntityType, r.EntityUID, r.Revision).Scan(&stale, &pending)
	if err != nil || stale {
		return err
	}
	if pending && r.EntityType == domain.EntityDailyNote {
		if err = backupNotes(tx, r.EntityUID); err != nil {
			return err
		}
	}
	// An edit can arrive while the pull is in flight. Keep it visible until
	// the server accepts the queued operation and emits its canonical revision.
	if !pending {
		switch {
		case r.EntityType == domain.EntityAppSettings:
			err = applySettings(tx, r)
		case r.DeletedAt != "":
			err = applyDelete(tx, spec, r)
		default:
			err = applyUpsert(tx, spec, r)
		}
		if err != nil {
			return fmt.Errorf("apply %s: %w", r.EntityType, err)
		}
	}
	_, err = tx.Exec(`INSERT INTO sync_versions VALUES(?,?,?,?) ON CONFLICT(entity_type,entity_uid)
 DO UPDATE SET revision=excluded.revision,deleted_at=excluded.deleted_at`, r.EntityType, r.EntityUID, r.Revision, r.DeletedAt)
	return err
}

func applySettings(tx *sql.Tx, r SyncRecord) error {
	v, err := settings(tx)
	if err != nil {
		return err
	}
	p := shared(domain.Defaults())
	if r.DeletedAt == "" {
		if err = json.Unmarshal(r.PayloadJSON, &p); err != nil {
			return err
		}
	}
	p.apply(&v)
	if err = writeSettings(tx, v); err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE settings SET revision=?,deleted_at=? WHERE id=1", r.Revision, r.DeletedAt)
	return err
}

func applyDelete(tx *sql.Tx, spec entitySpec, r SyncRecord) error {
	key := "uid"
	if spec.key == "date" {
		key = "date"
	}
	if r.EntityType == domain.EntityRoutineRule {
		when, _ := time.Parse(time.RFC3339Nano, r.DeletedAt)
		if _, err := tx.Exec("UPDATE workflows SET deleted_at=? WHERE uid=?", when.UnixMilli(), r.EntityUID); err != nil {
			return err
		}
		_, err := tx.Exec("UPDATE routine_rules SET deleted_at=?,revision=? WHERE id=(SELECT id FROM workflows WHERE uid=?)", r.DeletedAt, r.Revision, r.EntityUID)
		return err
	}
	if r.EntityType == domain.EntityWorkItem && len(r.PayloadJSON) > 0 {
		// Replanning releases the occurrence key. User-archived items retain it.
		var m map[string]any
		if err := json.Unmarshal(r.PayloadJSON, &m); err != nil {
			return err
		}
		if val, ok := m["occurrence_date"]; ok && val == nil {
			if _, err := tx.Exec("UPDATE work_items SET occurrence_date=NULL WHERE uid=?", r.EntityUID); err != nil {
				return err
			}
		}
	}
	_, err := tx.Exec("UPDATE "+spec.table+" SET deleted_at=?,revision=? WHERE "+key+"=?", r.DeletedAt, r.Revision, r.EntityUID)
	return err
}

func applyUpsert(tx *sql.Tx, spec entitySpec, r SyncRecord) error {
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(r.PayloadJSON))
	dec.UseNumber()
	if !json.Valid(r.PayloadJSON) || dec.Decode(&m) != nil || m == nil {
		return errors.New("invalid sync payload")
	}
	key := "uid"
	var id any = r.EntityUID
	fields := strings.Split(spec.fields, ",")
	if spec.key == "date" {
		key = "date"
	}
	switch r.EntityType {
	case domain.EntityRoutineRule:
		var local int64
		err := tx.QueryRow(`INSERT INTO workflows(uid,title,trigger) VALUES(?,?,?)
 ON CONFLICT(uid) DO UPDATE SET title=excluded.title,trigger=excluded.trigger,deleted_at=NULL RETURNING id`,
			r.EntityUID, m["name"], m["recurrence_kind"]).Scan(&local)
		if err != nil {
			return err
		}
		if m["time_hhmm"] == nil {
			return nil
		} // Legacy workflow without a schedule.
		key, id = "id", local
	case domain.EntityWorkItem:
		if raw, ok := m["attachments_json"]; ok && raw != nil {
			text, ok := raw.(string)
			var keys []string
			if !ok || json.Unmarshal([]byte(text), &keys) != nil || keys == nil {
				return errors.New("invalid work item attachments")
			}
		}
		if w, ok := m["workflow_uid"].(string); ok && w != "" {
			var local int64
			// The parent may arrive on another page or be a tombstone in a snapshot.
			trigger := "daily"
			if m["kind"] == "signal" {
				trigger = "signal"
			}
			if _, err := tx.Exec("INSERT INTO workflows(uid,title,trigger,deleted_at) VALUES(?,?,?,0) ON CONFLICT(uid) DO NOTHING", w, m["title"], trigger); err != nil {
				return err
			}
			if err := tx.QueryRow("SELECT id FROM workflows WHERE uid=?", w).Scan(&local); err != nil {
				return err
			}
			m["workflow_id"] = local
		} else {
			m["workflow_id"] = nil
		}
		fields = append(fields, "workflow_id")
	case domain.EntityReportExport:
		// Preserve local paths on an echo, ignore any paths in the server payload.
		fields = append(fields, "output_dir", "personal_path", "company_path")
		for _, k := range fields[len(fields)-3:] {
			m[k] = ""
		}
	}
	args := []any{id, r.Revision, r.DeletedAt}
	updates := []string{"revision=excluded.revision", "deleted_at=excluded.deleted_at"}
	for _, field := range fields {
		value := m[field]
		if value == nil {
			switch field {
			case "updated_at", "created_at", "weekday_mask", "enabled", "pre_alert_min", "excluded_minutes", "confirmed_minutes", "uncertain":
				value = 0
			case "checklist", "attachments_json":
				value = "[]"
			case "version":
				value = 0
			case "workflow_id", "occurrence_date", "snoozed_until", "acknowledged_at", "completed_at", "scheduled_end", "actual_end", "received_at", "due_at", "remind_at", "raw_text", "title":
			default:
				value = ""
			}
		}
		args = append(args, value)
		if field != "output_dir" && field != "personal_path" && field != "company_path" {
			updates = append(updates, field+"=excluded."+field)
		}
	}
	q := "INSERT INTO " + spec.table + "(" + key + ",revision,deleted_at," + strings.Join(fields, ",") + ") VALUES(?" + strings.Repeat(",?", len(args)-1) + ") ON CONFLICT(" + key + ") DO UPDATE SET " + strings.Join(updates, ",")
	if r.EntityType != domain.EntityWorkItem {
		_, err := tx.Exec(q, args...)
		return err
	}
	var item int64
	if err := tx.QueryRow(q+" RETURNING id", args...).Scan(&item); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM item_notes WHERE item_id=?", item); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM journal WHERE item_id=?", item); err != nil {
		return err
	}
	if m["note"] != nil {
		if _, err := tx.Exec("INSERT INTO item_notes VALUES(?,?)", item, m["note"]); err != nil {
			return err
		}
	}
	if m["recorded"] != nil {
		if _, err := tx.Exec("INSERT INTO journal VALUES(?,?,?)", item, m["recorded"], m["journal_note"]); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) ReplaceFromSnapshot(records []SyncRecord, cursor int64) error {
	return s.restore(records, cursor, replaceAll)
}

// HydrateFromSnapshot is the first-login variant. Preserve pending drafts,
// preferences and any edits made while the network request was in flight.
func (s *Store) HydrateFromSnapshot(records []SyncRecord, cursor int64) error {
	return s.restore(records, cursor, hydrate)
}

// ResetJournal discards obsolete revision guards, never unsent edits.
// Only an explicit full restore may remove local-only rows.
func (s *Store) ResetJournal(records []SyncRecord, cursor int64) error {
	return s.restore(records, cursor, resetJournal)
}

type restoreMode int

const (
	hydrate restoreMode = iota
	replaceAll
	resetJournal
)

func (s *Store) restore(records []SyncRecord, cursor int64, mode restoreMode) error {
	if cursor < 0 {
		return errors.New("negative cursor")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if mode == resetJournal {
		if _, err = tx.Exec("DELETE FROM sync_versions; DELETE FROM sync_outbox WHERE sent_at<>''"); err != nil {
			return err
		}
	}
	if mode == replaceAll {
		if err = backupNotes(tx, ""); err != nil {
			return err
		}
		if _, err = tx.Exec(`DELETE FROM item_notes; DELETE FROM journal; DELETE FROM work_items;
 DELETE FROM routine_rules; DELETE FROM workflows; DELETE FROM daily_notes; DELETE FROM daily_drafts;
 DELETE FROM long_term_tasks; DELETE FROM overtime_entries; DELETE FROM report_exports;
 DELETE FROM sync_versions; DELETE FROM sync_outbox;`); err != nil {
			return err
		}
	}
	for _, r := range records {
		if err = applyRecord(tx, r); err != nil {
			return err
		}
	}
	if mode == replaceAll {
		// Keep this PC's bindings for surviving UIDs. A snapshot cannot
		// supply a local path or reconstruct the original watcher payload.
		if _, err = tx.Exec(`DELETE FROM managed_files WHERE uid NOT IN
 (SELECT entity_uid FROM sync_versions WHERE entity_type='managed_file' AND deleted_at='');
 DELETE FROM signals WHERE work_item_id NOT IN (SELECT uid FROM work_items WHERE uid IS NOT NULL)`); err != nil {
			return err
		}
	}
	if err = setState(tx, map[string]string{"pull_cursor": fmt.Sprint(cursor), "hydrated": "1"}); err != nil {
		return err
	}
	return tx.Commit()
}
