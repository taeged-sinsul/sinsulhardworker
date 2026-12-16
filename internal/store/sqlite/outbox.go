package sqlite

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"sinsulhardworker/internal/domain"
)

type OutboxOp struct {
	OpID         string          `json:"op_id"`
	EntityType   string          `json:"entity_type"`
	EntityUID    string          `json:"entity_uid"`
	Op           string          `json:"op"`
	BaseRevision int64           `json:"base_revision"`
	DeletedAt    string          `json:"deleted_at"`
	PayloadJSON  json.RawMessage `json:"payload_json"`
	CreatedAt    string          `json:"created_at"`
}

func timestamp() string { return time.Now().UTC().Format(time.RFC3339Nano) }
func uid() string       { var b [16]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }

// All dynamically selected SQL identifiers come from this closed list.
// IDs, foreign keys and machine-specific report paths stay off the wire.
type entitySpec struct{ table, key, fields string }

var specs = map[string]entitySpec{
	domain.EntityRoutineRule:   {"routine_rules", "id", "weekday_mask,time_hhmm,pre_alert_min,category,checklist,context_note,link_or_path,enabled,timezone,schedule_uid,updated_at"},
	domain.EntityWorkItem:      {"work_items", "id", "kind,title,received_at,due_at,remind_at,occurrence_date,snoozed_until,acknowledged_at,completed_at,status,signal_id,attachments_json"},
	domain.EntityManagedFile:   {"managed_files", "id", "name,logical_key,s3_bucket,s3_key,sha256,version,linked_routine_uid,updated_at"},
	domain.EntityDailyNote:     {"daily_notes", "date", "raw_text,updated_at"},
	domain.EntityDailyDraft:    {"daily_drafts", "date", "personal_markdown,company_report_json,status,updated_at"},
	domain.EntityLongTermTask:  {"long_term_tasks", "id", "title,start_date,due_date,current_status,next_action,follow_up,state,updated_at"},
	domain.EntityOvertimeEntry: {"overtime_entries", "id", "work_date,scheduled_end,actual_end,excluded_minutes,confirmed_minutes,uncertain,note,updated_at"},
	domain.EntityReportExport:  {"report_exports", "id", "work_date,personal_sha256,company_sha256,created_at"},
	domain.EntityAppSettings:   {"settings", "id", ""},
}

func (spec entitySpec) source() string {
	if spec.table == "routine_rules" {
		return "workflows"
	}
	return spec.table
}

func seedOutbox(tx *sql.Tx) error {
	for _, kind := range []string{domain.EntityRoutineRule, domain.EntityWorkItem, domain.EntityDailyNote, domain.EntityDailyDraft, domain.EntityLongTermTask, domain.EntityOvertimeEntry, domain.EntityReportExport, domain.EntityAppSettings} {
		spec := specs[kind]
		if kind == domain.EntityAppSettings {
			v, err := settings(tx)
			if err != nil {
				return err
			}
			if shared(v) == shared(domain.Defaults()) {
				continue
			}
		}
		if err := enqueueRows(tx, kind, "seed", "SELECT "+spec.key+" FROM "+spec.source()+" ORDER BY "+spec.key); err != nil {
			return err
		}
	}
	return nil
}

func changePending(tx *sql.Tx, assignment, op string, value any, id int64) error {
	return enqueueRows(tx, domain.EntityWorkItem, op, "UPDATE work_items SET "+assignment+" WHERE workflow_id=? AND deleted_at='' AND "+active+" RETURNING id", value, id)
}

func enqueueRows(tx *sql.Tx, kind, op, query string, args ...any) error {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var ids []any
	for rows.Next() {
		var id any
		if err = rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		if err = enqueue(tx, kind, op, id); err != nil {
			return err
		}
	}
	return nil
}

func identity(tx *sql.Tx, kind string, id any) (string, error) {
	spec := specs[kind]
	if spec.key == "date" {
		return fmt.Sprint(id), nil
	}
	if kind == domain.EntityAppSettings {
		return "settings", nil
	}
	var key string
	err := tx.QueryRow("SELECT coalesce(uid,'') FROM "+spec.source()+" WHERE id=?", id).Scan(&key)
	if err != nil || key != "" {
		return key, err
	}
	key = uid()
	if kind == domain.EntityWorkItem {
		// Two devices materializing the same scheduled occurrence must agree.
		var occurrence string
		err = tx.QueryRow(`SELECT coalesce(w.uid||':'||i.occurrence_date||':'||coalesce(r.schedule_uid,''),'')
 FROM work_items i LEFT JOIN workflows w ON w.id=i.workflow_id LEFT JOIN routine_rules r ON r.id=w.id WHERE i.id=?`, id).Scan(&occurrence)
		if err != nil {
			return "", err
		}
		if occurrence != "" {
			key = fmt.Sprintf("%x", sha256.Sum256([]byte(occurrence)))
		}
	}
	_, err = tx.Exec("UPDATE "+spec.source()+" SET uid=? WHERE id=?", key, id)
	return key, err
}

func enqueue(tx *sql.Tx, kind, action string, id any) error {
	spec := specs[kind]
	key, err := identity(tx, kind, id)
	if err != nil {
		return err
	}
	var base int64
	err = tx.QueryRow(`SELECT max(coalesce((SELECT revision FROM sync_versions WHERE entity_type=?1 AND entity_uid=?2),0),
 coalesce((SELECT base_revision+1 FROM sync_outbox WHERE entity_type=?1 AND entity_uid=?2 ORDER BY rowid DESC LIMIT 1),0))`, kind, key).Scan(&base)
	if err != nil {
		return err
	}
	if action != "seed" {
		if _, err = tx.Exec("UPDATE "+spec.table+" SET revision=max(revision,?) WHERE "+spec.key+"=?", base+1, id); err != nil {
			return err
		}
	}
	data, deleted, err := payload(tx, kind, id)
	if err != nil {
		return err
	}
	op := "upsert"
	if deleted != "" || action == "delete" {
		op = "delete"
		if deleted == "" {
			deleted = timestamp()
		}
	}
	_, err = tx.Exec(`INSERT INTO sync_outbox(op_id,entity_type,entity_uid,op,base_revision,deleted_at,payload_json,created_at)
 VALUES(?,?,?,?,?,?,?,?)`, uid(), kind, key, op, base, deleted, string(data), timestamp())
	return err
}

func payload(tx *sql.Tx, kind string, id any) ([]byte, string, error) {
	if kind == domain.EntityAppSettings {
		v, err := settings(tx)
		if err != nil {
			return nil, "", err
		}
		data, err := json.Marshal(shared(v))
		return data, "", err
	}
	spec := specs[kind]
	fields := spec.fields
	from := spec.table + " WHERE " + spec.key + "=?"
	deleted := "deleted_at"
	switch kind {
	case domain.EntityRoutineRule:
		fields += ",title AS name,trigger AS recurrence_kind"
		from = "workflows w LEFT JOIN routine_rules r USING(id) WHERE w.id=?"
		deleted = "coalesce(r.deleted_at,strftime('%Y-%m-%dT%H:%M:%fZ',w.deleted_at/1000.0,'unixepoch'),'')"
	case domain.EntityWorkItem:
		fields += `,(SELECT uid FROM workflows WHERE id=workflow_id) AS workflow_uid,
 (SELECT note FROM item_notes WHERE item_id=work_items.id) AS note,
 (SELECT note FROM journal WHERE item_id=work_items.id) AS journal_note,
 (SELECT recorded FROM journal WHERE item_id=work_items.id) AS recorded`
	}
	rows, err := tx.Query("SELECT "+fields+","+deleted+" FROM "+from, id)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, "", err
	}
	if !rows.Next() {
		if err = rows.Err(); err != nil {
			return nil, "", err
		}
		return nil, "", sql.ErrNoRows
	}
	values := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range values {
		ptrs[i] = &values[i]
	}
	if err = rows.Scan(ptrs...); err != nil {
		return nil, "", err
	}
	m := map[string]any{}
	for i, c := range cols[:len(cols)-1] {
		m[strings.ToLower(c)] = values[i]
	}
	data, err := json.Marshal(m)
	return data, values[len(cols)-1].(string), err
}

func (s *Store) PendingOutbox(limit int) ([]OutboxOp, error) {
	if limit <= 0 {
		limit = 200
	}
	return collect(s, `SELECT op_id,entity_type,entity_uid,op,base_revision,deleted_at,payload_json,created_at FROM sync_outbox WHERE sent_at='' ORDER BY rowid LIMIT ?`, scanOutbox, limit)
}

func scanOutbox(row scanner) (OutboxOp, error) {
	var op OutboxOp
	var raw string
	err := row.Scan(&op.OpID, &op.EntityType, &op.EntityUID, &op.Op, &op.BaseRevision, &op.DeletedAt, &raw, &op.CreatedAt)
	op.PayloadJSON = json.RawMessage(raw)
	return op, err
}

// PushCandidates selects only the oldest pending change per entity. Return
// oversized heads last, with an empty payload marker to bound memory usage.
func (s *Store) PushCandidates(limit, maxBytes int) ([]OutboxOp, error) {
	return collect(s, `WITH heads AS (
 SELECT min(rowid) AS first_id, count(*) AS queued FROM sync_outbox
 WHERE sent_at='' GROUP BY entity_type,entity_uid)
 SELECT op_id,entity_type,entity_uid,op,base_revision,deleted_at,
 CASE WHEN octet_length(payload_json)>?1 THEN '' ELSE payload_json END,created_at
 FROM heads JOIN sync_outbox ON sync_outbox.rowid=heads.first_id
 ORDER BY CASE WHEN octet_length(payload_json)<=?1 THEN 0 WHEN queued>1 THEN 1 ELSE 2 END,
 first_id LIMIT ?2`, scanOutbox, maxBytes, limit)
}

// A newer full state can replace an unsendable operation. Retain the original
// base revision for the next change and never discard a lone pending edit.
func (s *Store) SupersedeOversized(op OutboxOp) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	r, err := tx.Exec(`UPDATE sync_outbox SET base_revision=base_revision-1
 WHERE entity_type=? AND entity_uid=? AND sent_at='' AND rowid>(SELECT rowid FROM sync_outbox WHERE op_id=? AND sent_at='')`, op.EntityType, op.EntityUID, op.OpID)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	if _, err = tx.Exec("DELETE FROM sync_outbox WHERE op_id=?", op.OpID); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (s *Store) PendingOutboxCount() (int, error) {
	var n int
	err := s.db.QueryRow("SELECT count(*) FROM sync_outbox WHERE sent_at=''").Scan(&n)
	return n, err
}

func (s *Store) MarkOutboxAcked(ids []string) error {
	return s.AckOutboxRevisions(ids, nil)
}

// AckOutboxRevisions commits the server's actual base for subsequent edits.
// A recreated record can start at revision one even with a higher local base.
func (s *Store) AckOutboxRevisions(ids []string, revisions map[string]int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	at := timestamp()
	for _, id := range ids {
		if rev := revisions[id]; rev > 0 {
			var kind, key string
			var base int64
			if err = tx.QueryRow("SELECT entity_type,entity_uid,base_revision FROM sync_outbox WHERE op_id=? AND sent_at=''", id).Scan(&kind, &key, &base); err != nil {
				return err
			}
			if delta := rev - 1 - base; delta != 0 {
				if _, err = tx.Exec("UPDATE sync_outbox SET base_revision=base_revision+? WHERE entity_type=? AND entity_uid=? AND sent_at=''", delta, kind, key); err != nil {
					return err
				}
			}
		}
		if _, err = tx.Exec("UPDATE sync_outbox SET sent_at=? WHERE op_id=? AND sent_at=''", at, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}
