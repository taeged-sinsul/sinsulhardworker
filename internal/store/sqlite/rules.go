package sqlite

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"
	_ "time/tzdata"

	"sinsulhardworker/internal/domain"
)

func (s *Store) SaveRoutineRule(r domain.RoutineRule) (int64, error) {
	if r.RecurrenceKind != "daily" && (r.RecurrenceKind != "weekly" || r.WeekdayMask == 0) {
		return 0, errors.New("invalid recurrence")
	}
	if _, err := time.LoadLocation(r.Timezone); err != nil {
		return 0, err
	}
	if _, err := time.Parse("15:04", r.TimeHHMM); err != nil || len(r.TimeHHMM) != 5 {
		return 0, errors.New("expected HH:MM")
	}
	checklist, err := json.Marshal(r.Checklist)
	if err != nil {
		return 0, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var replan bool
	if r.ID == 0 {
		err = tx.QueryRow("INSERT INTO workflows(title,trigger) VALUES(?,?) RETURNING id", r.Name, r.RecurrenceKind).Scan(&r.ID)
	} else {
		err = tx.QueryRow(`SELECT trigger<>? OR weekday_mask<>? OR time_hhmm<>? OR pre_alert_min<>? OR timezone<>? OR enabled<>?
 FROM routine_rules JOIN workflows USING(id) WHERE id=?`, r.RecurrenceKind, r.WeekdayMask, r.TimeHHMM, r.PreAlertMin, r.Timezone, r.Enabled, r.ID).Scan(&replan)
		if err != nil {
			return 0, err
		}
		err = tx.QueryRow("UPDATE workflows SET title=?,trigger=? WHERE id=? AND trigger!='signal' AND deleted_at IS NULL RETURNING id", r.Name, r.RecurrenceKind, r.ID).Scan(&r.ID)
	}
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(`INSERT INTO routine_rules(id,weekday_mask,time_hhmm,pre_alert_min,category,checklist,context_note,link_or_path,enabled,timezone,revision,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,1,?)
 ON CONFLICT(id) DO UPDATE SET weekday_mask=excluded.weekday_mask,time_hhmm=excluded.time_hhmm,
 pre_alert_min=excluded.pre_alert_min,category=excluded.category,checklist=excluded.checklist,
 context_note=excluded.context_note,link_or_path=excluded.link_or_path,enabled=excluded.enabled,
 timezone=excluded.timezone,revision=revision+1,updated_at=excluded.updated_at`,
		r.ID, r.WeekdayMask, r.TimeHHMM, r.PreAlertMin, r.Category, string(checklist), r.ContextNote, r.LinkOrPath, r.Enabled, r.Timezone, time.Now().UnixMilli())
	if err != nil {
		return 0, err
	}
	if replan {
		if _, err = tx.Exec("UPDATE routine_rules SET schedule_uid=? WHERE id=?", uid(), r.ID); err != nil {
			return 0, err
		}
		err = retirePending(tx, r.ID)
	} else {
		// Renaming or editing the checklist must not reset a user's snooze.
		err = changePending(tx, "title=?", "update", r.Name, r.ID)
	}
	if err != nil {
		return 0, err
	}
	return r.ID, commitChange(tx, "routine_rule", "upsert", r.ID)
}

func (s *Store) RoutineRules() ([]domain.RoutineRule, error) {
	return collect(s, `SELECT id,title,trigger,weekday_mask,time_hhmm,pre_alert_min,category,checklist,context_note,link_or_path,enabled,timezone,revision,updated_at
 FROM routine_rules JOIN workflows USING(id) WHERE workflows.deleted_at IS NULL ORDER BY id`, func(row scanner) (domain.RoutineRule, error) {
		var r domain.RoutineRule
		var checklist string
		var at int64
		err := row.Scan(&r.ID, &r.Name, &r.RecurrenceKind, &r.WeekdayMask, &r.TimeHHMM, &r.PreAlertMin, &r.Category, &checklist, &r.ContextNote, &r.LinkOrPath, &r.Enabled, &r.Timezone, &r.Revision, &at)
		if err == nil {
			err = json.Unmarshal([]byte(checklist), &r.Checklist)
		}
		r.UpdatedAt = time.UnixMilli(at)
		return r, err
	})
}

// Release the occurrence key for replanning. Completed and explicitly
// archived occurrences retain theirs and can never be regenerated.
func retirePending(tx *sql.Tx, id int64) error {
	return changePending(tx, "deleted_at=?, occurrence_date=NULL", "delete", timestamp(), id)
}

func (s *Store) DeleteRoutineRule(id int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = tx.QueryRow("UPDATE workflows SET deleted_at=? WHERE id=? AND deleted_at IS NULL AND id IN (SELECT id FROM routine_rules) RETURNING id", time.Now().UnixMilli(), id).Scan(&id); err != nil {
		return err
	}
	if _, err = tx.Exec("UPDATE routine_rules SET deleted_at=? WHERE id=?", timestamp(), id); err != nil {
		return err
	}
	if err = retirePending(tx, id); err != nil {
		return err
	}
	return commitChange(tx, "routine_rule", "delete", id)
}
