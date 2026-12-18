package sqlite

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"sinsulhardworker/internal/domain"
)

const managedSelect = `SELECT f.id,f.name,f.logical_key,f.s3_bucket,f.s3_key,f.local_path,f.sha256,f.version,
 coalesce(w.id,0),f.revision,f.updated_at FROM managed_files f LEFT JOIN workflows w ON f.linked_routine_uid=w.uid
 WHERE f.deleted_at=''`

func scanManaged(row scanner) (domain.ManagedFile, error) {
	var f domain.ManagedFile
	var at int64
	err := row.Scan(&f.ID, &f.Name, &f.LogicalKey, &f.S3Bucket, &f.S3Key, &f.LocalPath, &f.SHA256, &f.Version, &f.LinkedRoutineID, &f.Revision, &at)
	f.UpdatedAt = time.UnixMilli(at)
	return f, err
}

func (s *Store) readManaged(row scanner) (domain.ManagedFile, error) {
	f, err := scanManaged(row)
	f.LocalPath = s.paths.ResolveLocal(f.LocalPath)
	return f, err
}

func (s *Store) GetManagedFile(id int64) (domain.ManagedFile, error) {
	return s.readManaged(s.db.QueryRow(managedSelect+" AND f.id=?", id))
}

func (s *Store) ListManagedFiles() ([]domain.ManagedFile, error) {
	return collect(s, managedSelect+" ORDER BY f.name,f.id", s.readManaged)
}

func (s *Store) DeleteManagedFile(id int64) error {
	_, err := s.change(domain.EntityManagedFile, "delete", "UPDATE managed_files SET deleted_at=?,updated_at=? WHERE id=? AND deleted_at=''", timestamp(), time.Now().UnixMilli(), id)
	return err
}

// SaveManagedFile resolves the device's numeric routine ID to the portable UID.
// A path-only change must never create an outbox operation.
func (s *Store) SaveManagedFile(f domain.ManagedFile) (int64, error) {
	f.LocalPath = s.storedPath(f.LocalPath)
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var linked string
	if f.LinkedRoutineID != 0 {
		if err = tx.QueryRow("SELECT uid FROM workflows WHERE id=? AND trigger!='signal'", f.LinkedRoutineID).Scan(&linked); err != nil {
			return 0, err
		}
	}
	at := time.Now().UnixMilli()
	if f.ID == 0 {
		err = tx.QueryRow(`INSERT INTO managed_files(name,logical_key,s3_bucket,s3_key,local_path,sha256,version,linked_routine_uid,updated_at)
  VALUES(?,?,?,?,?,?,?,?,?) RETURNING id`, f.Name, f.LogicalKey, f.S3Bucket, f.S3Key, f.LocalPath, f.SHA256, f.Version, linked, at).Scan(&f.ID)
	} else {
		old, err := scanManaged(tx.QueryRow(managedSelect+" AND f.id=?", f.ID))
		if err != nil {
			return 0, err
		}
		if f.Revision != 0 && f.Revision != old.Revision {
			return 0, errors.New("managed file revision changed")
		}
		if old.Name == f.Name && old.LogicalKey == f.LogicalKey && old.S3Bucket == f.S3Bucket && old.S3Key == f.S3Key && old.SHA256 == f.SHA256 && old.Version == f.Version && old.LinkedRoutineID == f.LinkedRoutineID {
			if _, err = tx.Exec("UPDATE managed_files SET local_path=? WHERE id=?", f.LocalPath, f.ID); err != nil {
				return 0, err
			}
			return f.ID, tx.Commit()
		}
		// A referenced workflow may arrive on a later sync page.
		if old.LinkedRoutineID == 0 && f.LinkedRoutineID == 0 {
			if err = tx.QueryRow("SELECT linked_routine_uid FROM managed_files WHERE id=?", f.ID).Scan(&linked); err != nil {
				return 0, err
			}
		}
		if _, err = tx.Exec(`UPDATE managed_files SET name=?,logical_key=?,s3_bucket=?,s3_key=?,local_path=?,sha256=?,version=?,linked_routine_uid=?,updated_at=? WHERE id=?`,
			f.Name, f.LogicalKey, f.S3Bucket, f.S3Key, f.LocalPath, f.SHA256, f.Version, linked, at, f.ID); err != nil {
			return 0, err
		}
	}
	if err != nil {
		return 0, err
	}
	return f.ID, commitChange(tx, domain.EntityManagedFile, "upsert", f.ID)
}

// WorkItemID is a sync UID, stable across devices and independent of row IDs.
// Receiving an existing alarm via sync before its signal must not rearm it.
func (s *Store) UpsertSignalAndMaterialize(sig domain.Signal) (domain.WorkItem, bool, error) {
	var zero domain.WorkItem
	if strings.TrimSpace(sig.DedupeKey) == "" || sig.DeliverAt.IsZero() || strings.TrimSpace(sig.SignalType) == "" || strings.TrimSpace(sig.Title) == "" {
		return zero, false, errors.New("invalid signal")
	}
	sig.WorkItemID = fmt.Sprintf("%x", sha256.Sum256([]byte("signal:"+sig.DedupeKey)))
	if sig.ID == "" {
		sig.ID = sig.WorkItemID
	}
	if sig.CreatedAt.IsZero() {
		sig.CreatedAt = time.Now()
	}
	if sig.Status == "" {
		sig.Status = "pending"
	}
	if sig.PayloadJSON == "" {
		sig.PayloadJSON = "{}"
	}
	if sig.AttachmentKeys == nil {
		sig.AttachmentKeys = []string{}
	}
	attachments, _ := json.Marshal(sig.AttachmentKeys)
	tx, err := s.db.Begin()
	if err != nil {
		return zero, false, err
	}
	defer tx.Rollback()
	result, err := tx.Exec(`INSERT INTO signals(id,dedupe_key,signal_type,title,payload_json,source_url,target_project,attachment_keys,deliver_at,status,work_item_id,created_at)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(dedupe_key) DO NOTHING`, sig.ID, sig.DedupeKey, sig.SignalType, sig.Title, sig.PayloadJSON, sig.SourceURL, sig.TargetProject, string(attachments), sig.DeliverAt.Format(time.RFC3339Nano), sig.Status, sig.WorkItemID, sig.CreatedAt.Format(time.RFC3339Nano))
	if err != nil {
		return zero, false, err
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return zero, false, err
	}
	created := false
	if inserted != 0 {
		// The legacy work_items CHECK requires a workflow. Keep this internal
		// workflow hidden from the user's list of routine rules.
		const workflow = "signal-inbox"
		if _, err = tx.Exec(`INSERT INTO workflows(uid,title,trigger,deleted_at) VALUES(?,'Signals','signal',0) ON CONFLICT(uid) DO NOTHING`, workflow); err != nil {
			return zero, false, err
		}
		received := min(sig.CreatedAt.UnixMilli(), sig.DeliverAt.UnixMilli())
		var id int64
		err = tx.QueryRow(`INSERT INTO work_items(uid,workflow_id,kind,title,received_at,due_at,remind_at,signal_id,attachments_json)
  SELECT ?1,id,'signal',?2,?3,?4,?4,?5,?6 FROM workflows WHERE uid=?7 AND NOT EXISTS
  (SELECT 1 FROM sync_versions WHERE entity_type='work_item' AND entity_uid=?1 AND deleted_at<>'')
  ON CONFLICT(uid) DO NOTHING RETURNING id`, sig.WorkItemID, sig.Title, received, sig.DeliverAt.UnixMilli(), sig.ID, string(attachments), workflow).Scan(&id)
		if err == nil {
			if err = enqueue(tx, domain.EntityWorkItem, "create", id); err != nil {
				return zero, false, err
			}
			created = true
		} else if !errors.Is(err, sql.ErrNoRows) {
			return zero, false, err
		}
	}
	items, err := queryItems(tx, "uid=?", sig.WorkItemID)
	if err != nil {
		return zero, false, err
	}
	if err = tx.Commit(); err != nil {
		return zero, false, err
	}
	if len(items) == 0 {
		return zero, false, nil
	}
	return items[0], created, nil
}

const signalSelect = `SELECT id,dedupe_key,signal_type,title,payload_json,source_url,target_project,attachment_keys,deliver_at,status,work_item_id,created_at FROM signals`

func (s *Store) ListSignals() ([]domain.Signal, error) {
	return collect(s, signalSelect+" ORDER BY julianday(created_at) DESC,rowid DESC LIMIT 500", scanSignal)
}

func (s *Store) GetSignal(id string) (domain.Signal, error) {
	return scanSignal(s.db.QueryRow(signalSelect+" WHERE id=?", id))
}

func scanSignal(row scanner) (domain.Signal, error) {
	var sig domain.Signal
	var keys, deliver, created string
	err := row.Scan(
		&sig.ID, &sig.DedupeKey, &sig.SignalType, &sig.Title, &sig.PayloadJSON, &sig.SourceURL, &sig.TargetProject, &keys, &deliver, &sig.Status, &sig.WorkItemID, &created)
	if err == nil {
		err = json.Unmarshal([]byte(keys), &sig.AttachmentKeys)
	}
	if err == nil {
		sig.DeliverAt, err = time.Parse(time.RFC3339Nano, deliver)
	}
	if err == nil {
		sig.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
	}
	return sig, err
}

func (s *Store) SetSignalStatus(id, status string) error {
	// A delayed delivery receipt must never undo a local terminal action.
	_, err := s.db.Exec("UPDATE signals SET status=?1 WHERE id=?2 AND (?1<>'delivered' OR status='pending')", status, id)
	return err
}

func (s *Store) QueueSignalAck(id, status string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("UPDATE signals SET status=? WHERE id=?", status, id); err != nil {
		return err
	}
	if _, err = tx.Exec(`INSERT INTO signal_acks(id,status) VALUES(?,?)
		ON CONFLICT(id) DO UPDATE SET status=excluded.status`, id, status); err != nil {
		return err
	}
	return tx.Commit()
}

type SignalAck struct{ ID, Status string }

func (s *Store) PendingSignalAcks() ([]SignalAck, error) {
	return collect(s, "SELECT id,status FROM signal_acks ORDER BY rowid", func(row scanner) (SignalAck, error) {
		var ack SignalAck
		err := row.Scan(&ack.ID, &ack.Status)
		return ack, err
	})
}

func (s *Store) ClearSignalAck(id, status string) error {
	_, err := s.db.Exec("DELETE FROM signal_acks WHERE id=? AND status=?", id, status)
	return err
}

const activityCapacity = 1000
const logTime = "2006-01-02T15:04:05.000000000Z"

func (s *Store) AppendActivityLog(entry domain.ActivityLog) error {
	if entry.ID == "" {
		entry.ID = uid()
	}
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = time.Now()
	}
	if entry.DetailJSON == "" {
		entry.DetailJSON = "{}"
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`INSERT INTO activity_logs VALUES(?,?,?,?,?,?,?) ON CONFLICT(id) DO NOTHING`, entry.ID, entry.Category, entry.Action, entry.Title, entry.DetailJSON, entry.Status, entry.CreatedAt.UTC().Format(logTime)); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM activity_logs WHERE rowid IN (SELECT rowid FROM activity_logs ORDER BY created_at DESC,rowid DESC LIMIT -1 OFFSET ?)", activityCapacity); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ListActivityLogs(limit int) ([]domain.ActivityLog, error) {
	if limit <= 0 {
		limit = activityCapacity
	}
	return collect(s, `SELECT id,category,action,title,detail_json,status,created_at FROM activity_logs ORDER BY created_at DESC,rowid DESC LIMIT ?`, func(row scanner) (domain.ActivityLog, error) {
		var entry domain.ActivityLog
		var at string
		err := row.Scan(&entry.ID, &entry.Category, &entry.Action, &entry.Title, &entry.DetailJSON, &entry.Status, &at)
		if err == nil {
			entry.CreatedAt, err = time.Parse(logTime, at)
		}
		return entry, err
	}, limit)
}
