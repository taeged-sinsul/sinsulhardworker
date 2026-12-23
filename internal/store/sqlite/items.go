package sqlite

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"sinsulhardworker/internal/domain"
)

func instant(v sql.NullInt64) time.Time {
	if v.Valid {
		return time.UnixMilli(v.Int64)
	}
	return time.Time{}
}

func stamp(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UnixMilli()
}

func normalize(i domain.WorkItem) (domain.WorkItem, error) {
	if i.ReceivedAt.IsZero() {
		i.ReceivedAt = i.Received
	}
	if i.DueAt.IsZero() {
		i.DueAt = i.Due
	}
	if i.RemindAt.IsZero() {
		i.RemindAt = i.DueAt
	}
	if i.ReceivedAt.IsZero() || i.DueAt.IsZero() || i.RemindAt.After(i.DueAt) {
		return i, errors.New("invalid work times")
	}
	if i.Kind == domain.Routine {
		if i.OccurrenceDate == "" {
			i.OccurrenceDate = i.DueAt.Format(time.DateOnly)
		}
		if _, err := time.Parse(time.DateOnly, i.OccurrenceDate); err != nil {
			return i, err
		}
	} else {
		i.OccurrenceDate = ""
	}
	return i, nil
}

const insertItem = `INSERT INTO work_items(workflow_id,kind,title,received_at,due_at,remind_at,occurrence_date)
 SELECT NULLIF(?1,0),?2,?3,?4,?5,?6,NULLIF(?7,'') WHERE ?1=0 OR EXISTS
 (SELECT 1 FROM workflows WHERE id=?1 AND deleted_at IS NULL AND (trigger='signal')=(?2='signal'))`

// AddItem creates pending work. State changes go through the lifecycle methods.
func (s *Store) AddItem(item domain.WorkItem) (int64, error) {
	i, err := normalize(item)
	if err != nil {
		return 0, err
	}
	return s.change(domain.EntityWorkItem, "create", insertItem, i.WorkflowID, i.Kind, i.Title, stamp(i.ReceivedAt), stamp(i.DueAt), stamp(i.RemindAt), i.OccurrenceDate)
}

// Materialize is a no-op for an existing occurrence, including archived work.
func (s *Store) Materialize(item domain.WorkItem) error {
	if item.Kind != domain.Routine || item.WorkflowID <= 0 {
		return errors.New("expected routine occurrence")
	}
	i, err := normalize(item)
	if err != nil {
		return err
	}
	_, err = s.change(domain.EntityWorkItem, "create", insertItem+` ON CONFLICT(workflow_id,occurrence_date) WHERE workflow_id != '' DO NOTHING`, i.WorkflowID, i.Kind, i.Title, stamp(i.ReceivedAt), stamp(i.DueAt), stamp(i.RemindAt), i.OccurrenceDate)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

const active = "status IN ('pending','snoozed')"

func (s *Store) UpdateItem(item domain.WorkItem) error {
	i, err := normalize(item)
	if err != nil {
		return err
	}
	_, err = s.change(domain.EntityWorkItem, "update", `UPDATE work_items SET title=?,received_at=?,due_at=?,remind_at=?
 WHERE id=? AND kind=? AND coalesce(workflow_id,0)=? AND deleted_at='' AND `+active, i.Title, stamp(i.ReceivedAt), stamp(i.DueAt), stamp(i.RemindAt), i.ID, i.Kind, i.WorkflowID)
	return err
}

func (s *Store) Item(id int64) (domain.WorkItem, error) {
	items, err := s.items("id=?", id)
	if err != nil {
		return domain.WorkItem{}, err
	}
	if len(items) == 0 {
		return domain.WorkItem{}, sql.ErrNoRows
	}
	return items[0], nil
}

func (s *Store) Today(day time.Time) ([]domain.WorkItem, error) {
	a, b := domain.Day(day)
	return s.items("received_at < ? AND (due_at >= ? OR "+active+") ORDER BY due_at,id", b.UnixMilli(), a.UnixMilli())
}

func (s *Store) Scheduled() ([]domain.WorkItem, error) {
	return s.items(active + " AND acknowledged_at IS NULL ORDER BY coalesce(snoozed_until,remind_at),id")
}

func (s *Store) Pending(at time.Time) ([]domain.WorkItem, error) {
	return s.items(active+" AND acknowledged_at IS NULL AND coalesce(snoozed_until,remind_at)<=? ORDER BY coalesce(snoozed_until,remind_at),id", at.UnixMilli())
}

func (s *Store) items(filter string, args ...any) ([]domain.WorkItem, error) {
	return queryItems(s.db, filter, args...)
}

func queryItems(db interface {
	Query(string, ...any) (*sql.Rows, error)
}, filter string, args ...any) ([]domain.WorkItem, error) {
	rows, err := db.Query(`SELECT id,coalesce(workflow_id,0),kind,title,coalesce(occurrence_date,''),received_at,due_at,remind_at,signal_id,attachments_json,
 snoozed_until,acknowledged_at,completed_at,status,coalesce((SELECT note FROM item_notes WHERE item_id=work_items.id),'') FROM work_items WHERE deleted_at='' AND `+filter, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.WorkItem
	for rows.Next() {
		var i domain.WorkItem
		var r, d, m int64
		var z, a, c sql.NullInt64
		var attachments string
		if err = rows.Scan(&i.ID, &i.WorkflowID, &i.Kind, &i.Title, &i.OccurrenceDate, &r, &d, &m, &i.SignalID, &attachments, &z, &a, &c, &i.Status, &i.Note); err != nil {
			return nil, err
		}
		if attachments != "[]" {
			if err = json.Unmarshal([]byte(attachments), &i.AttachmentKeys); err != nil {
				return nil, err
			}
		}
		i.ReceivedAt, i.DueAt, i.RemindAt = time.UnixMilli(r), time.UnixMilli(d), time.UnixMilli(m)
		i.SnoozedUntil, i.AcknowledgedAt, i.CompletedAt = instant(z), instant(a), instant(c)
		i.Received, i.Due, i.Completed = i.ReceivedAt, i.DueAt, i.Status == domain.Done
		out = append(out, i)
	}
	return out, rows.Err()
}

const liveItem = " WHERE id=? AND deleted_at='' AND " + active

func (s *Store) Complete(id int64, at time.Time, note string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = tx.QueryRow("UPDATE work_items SET status='done',completed_at=?,snoozed_until=NULL"+liveItem+" RETURNING id", at.UnixMilli(), id).Scan(&id); err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT INTO journal(item_id,recorded,note) VALUES(?,?,?)", id, at.UnixMilli(), note); err != nil {
		return err
	}
	return commitChange(tx, domain.EntityWorkItem, "complete", id)
}

func (s *Store) Snooze(id int64, until time.Time) error {
	_, err := s.change(domain.EntityWorkItem, "snooze", "UPDATE work_items SET status='snoozed',snoozed_until=?,acknowledged_at=NULL"+liveItem, until.UnixMilli(), id)
	return err
}

func (s *Store) Acknowledge(id int64, at time.Time) error {
	_, err := s.change(domain.EntityWorkItem, "acknowledge", "UPDATE work_items SET status='pending',acknowledged_at=?,snoozed_until=NULL"+liveItem, at.UnixMilli(), id)
	return err
}

func (s *Store) Skip(id int64) error {
	_, err := s.change(domain.EntityWorkItem, "skip", "UPDATE work_items SET status='skipped',snoozed_until=NULL"+liveItem, id)
	return err
}

func (s *Store) DeleteItem(id int64) error {
	_, err := s.change(domain.EntityWorkItem, "delete", "UPDATE work_items SET deleted_at=? WHERE id=? AND deleted_at=''", timestamp(), id)
	return err
}

// AddOneOff commits notes and optional alarm suppression with the work item.
// A date without a time stays on the work list until completed or snoozed.
func (s *Store) AddOneOff(title, note string, received, due time.Time, notify bool) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var id int64
	var ack any
	if !notify {
		ack = received.UnixMilli()
	}
	err = tx.QueryRow("INSERT INTO work_items(kind,title,received_at,due_at,remind_at,acknowledged_at) VALUES('one_off',?1,?2,?3,?3,?4) RETURNING id", title, received.UnixMilli(), due.UnixMilli(), ack).Scan(&id)
	if err != nil {
		return 0, err
	}
	if note != "" {
		if _, err = tx.Exec("INSERT INTO item_notes VALUES(?,?)", id, note); err != nil {
			return 0, err
		}
	}
	return id, commitChange(tx, domain.EntityWorkItem, "create", id)
}

func (s *Store) OneOffs() ([]domain.WorkItem, error) {
	return s.items("kind='one_off' ORDER BY status='done', due_at,id")
}

func (s *Store) HistoryDates() ([]string, error) {
	return collect(s, `SELECT date FROM daily_notes WHERE deleted_at='' UNION SELECT work_date FROM report_exports WHERE deleted_at=''
 UNION SELECT date(recorded/1000.0,'unixepoch','localtime') FROM journal ORDER BY 1 DESC`,
		func(r scanner) (string, error) { var day string; err := r.Scan(&day); return day, err })
}

// DayReminders is a date-bounded agenda. Previously notified items remain
// visible on their own day without carrying over as unfinished tasks.
func (s *Store) DayReminders(day time.Time) ([]domain.WorkItem, error) {
	start, end := domain.Day(day)
	return s.items(active+" AND due_at>=? AND due_at<? ORDER BY due_at,id", start.UnixMilli(), end.UnixMilli())
}

// NoticeShown records delivery only. A concurrent sync may have rescheduled
// or removed this reminder during the popup, so match the displayed version.
func (s *Store) NoticeShown(i domain.WorkItem, at time.Time) error {
	_, err := s.change(domain.EntityWorkItem, "acknowledge", `UPDATE work_items SET acknowledged_at=?,status='pending',snoozed_until=NULL
 WHERE id=? AND deleted_at='' AND acknowledged_at IS NULL AND due_at=? AND remind_at IS ? AND snoozed_until IS ? AND `+active,
		at.UnixMilli(), i.ID, stamp(i.DueAt), stamp(i.RemindAt), stamp(i.SnoozedUntil))
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}
