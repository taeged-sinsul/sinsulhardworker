package sqlite

import (
	"encoding/json"
	"errors"

	"sinsulhardworker/internal/domain"
)

// RebaseOutbox is only for an explicit revision rejection (the operation
// was not committed remotely). Preserve both note versions before retrying.
func (s *Store) RebaseOutbox(op OutboxOp, server SyncRecord) error {
	if server.EntityUID != op.EntityUID || server.EntityType != op.EntityType || server.Revision <= 0 {
		return errors.New("invalid remote conflict")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if op.EntityType == domain.EntityWorkItem && op.BaseRevision == 0 && op.Op == "upsert" {
		// Creating a scheduled item is automatic. A different device may
		// already have completed, snoozed or archived the same occurrence.
		var item struct {
			Kind   domain.Kind
			Status domain.WorkStatus
		}
		if err = json.Unmarshal(op.PayloadJSON, &item); err != nil {
			return err
		}
		if (item.Kind == domain.Routine || item.Kind == domain.KindSignal) && item.Status == domain.Pending {
			if _, err = tx.Exec("DELETE FROM sync_outbox WHERE op_id=? AND sent_at=''", op.OpID); err != nil {
				return err
			}
			if err = applyRecord(tx, server); err != nil {
				return err
			}
		}
	}
	if op.EntityType == domain.EntityDailyNote {
		if err = backupNotes(tx, op.EntityUID); err != nil {
			return err
		}
		if server.DeletedAt == "" {
			var note struct {
				Text *string `json:"raw_text"`
			}
			if err = json.Unmarshal(server.PayloadJSON, &note); err != nil {
				return err
			}
			if note.Text == nil {
				return errors.New("missing remote note")
			}
			if _, err = tx.Exec("INSERT OR IGNORE INTO daily_note_conflicts VALUES(?,?,?,?)", op.EntityUID, *note.Text, server.Revision, timestamp()); err != nil {
				return err
			}
		}
	}
	_, err = tx.Exec(`WITH ordered AS MATERIALIZED (
 SELECT op_id,row_number() OVER(ORDER BY rowid)-1 AS offset FROM sync_outbox
 WHERE entity_type=? AND entity_uid=? AND sent_at='')
 UPDATE sync_outbox SET base_revision=?+ordered.offset FROM ordered WHERE ordered.op_id=sync_outbox.op_id`, op.EntityType, op.EntityUID, server.Revision)
	if err != nil {
		return err
	}
	return tx.Commit()
}
