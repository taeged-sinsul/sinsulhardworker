package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"sinsulhardworker/internal/domain"
)

type scanner interface{ Scan(...any) error }

func collect[T any](s *Store, query string, scan func(scanner) (T, error), args ...any) ([]T, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) SaveLongTermTask(v domain.LongTermTask) (int64, error) {
	at := time.Now().UnixMilli()
	if v.ID == 0 {
		return s.change("long_term_task", "create", `
 INSERT INTO long_term_tasks
 (title,start_date,due_date,current_status,next_action,follow_up,state,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
			v.Title, v.StartDate, v.DueDate, v.CurrentStatus, v.NextAction, v.FollowUp, v.State, at)
	}
	return s.change("long_term_task", "update", `
 UPDATE long_term_tasks SET title=?,start_date=?,due_date=?,current_status=?,
 next_action=?,follow_up=?,state=?,updated_at=? WHERE id=? AND deleted_at=''`,
		v.Title, v.StartDate, v.DueDate, v.CurrentStatus, v.NextAction, v.FollowUp, v.State, at, v.ID)
}

func (s *Store) LongTermTasks() ([]domain.LongTermTask, error) {
	return collect(s, `SELECT id,title,start_date,due_date,current_status,next_action,follow_up,state,updated_at
 FROM long_term_tasks WHERE deleted_at='' ORDER BY id`, func(row scanner) (domain.LongTermTask, error) {
		var v domain.LongTermTask
		var at int64
		err := row.Scan(&v.ID, &v.Title, &v.StartDate, &v.DueDate, &v.CurrentStatus, &v.NextAction, &v.FollowUp, &v.State, &at)
		v.UpdatedAt = time.UnixMilli(at)
		return v, err
	})
}

func (s *Store) DeleteLongTermTask(id int64) error {
	_, err := s.change("long_term_task", "delete", "UPDATE long_term_tasks SET deleted_at=?,updated_at=? WHERE id=? AND deleted_at=''", timestamp(), time.Now().UnixMilli(), id)
	return err
}

func (s *Store) SaveOvertimeEntry(v domain.OvertimeEntry) (int64, error) {
	if _, err := time.Parse(time.DateOnly, v.WorkDate); err != nil {
		return 0, err
	}
	at := time.Now().UnixMilli()
	if v.ID == 0 {
		return s.change("overtime_entry", "create", `
 INSERT INTO overtime_entries
 (work_date,scheduled_end,actual_end,excluded_minutes,confirmed_minutes,uncertain,note,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
			v.WorkDate, stamp(v.ScheduledEnd), stamp(v.ActualEnd), v.ExcludedMinutes, v.ConfirmedMinutes, v.Uncertain, v.Note, at)
	}
	return s.change("overtime_entry", "update", `
 UPDATE overtime_entries SET work_date=?,scheduled_end=?,actual_end=?,
 excluded_minutes=?,confirmed_minutes=?,uncertain=?,note=?,updated_at=? WHERE id=? AND deleted_at=''`,
		v.WorkDate, stamp(v.ScheduledEnd), stamp(v.ActualEnd), v.ExcludedMinutes, v.ConfirmedMinutes, v.Uncertain, v.Note, at, v.ID)
}

func (s *Store) OvertimeEntries(date string) ([]domain.OvertimeEntry, error) {
	return collect(s, `SELECT id,work_date,scheduled_end,actual_end,excluded_minutes,confirmed_minutes,uncertain,note,updated_at
 FROM overtime_entries WHERE work_date=? AND deleted_at='' ORDER BY id`, func(row scanner) (domain.OvertimeEntry, error) {
		var v domain.OvertimeEntry
		var at int64
		var s, a sql.NullInt64
		err := row.Scan(&v.ID, &v.WorkDate, &s, &a, &v.ExcludedMinutes, &v.ConfirmedMinutes, &v.Uncertain, &v.Note, &at)
		v.ScheduledEnd, v.ActualEnd = instant(s), instant(a)
		v.UpdatedAt = time.UnixMilli(at)
		return v, err
	}, date)
}

func (s *Store) DeleteOvertimeEntry(id int64) error {
	_, err := s.change("overtime_entry", "delete", "UPDATE overtime_entries SET deleted_at=? WHERE id=? AND deleted_at=''", timestamp(), id)
	return err
}

func (s *Store) storeReportPaths(v *domain.ReportExportRecord) {
	v.OutputDir = s.storedPath(v.OutputDir)
	v.PersonalPath = s.storedPath(v.PersonalPath)
	v.CompanyPath = s.storedPath(v.CompanyPath)
}

func (s *Store) SaveReportExportRecord(v domain.ReportExportRecord) (int64, error) {
	s.storeReportPaths(&v)
	if _, err := time.Parse(time.DateOnly, v.WorkDate); err != nil {
		return 0, err
	}
	at := time.Now().UnixMilli()
	if !v.CreatedAt.IsZero() {
		at = v.CreatedAt.UnixMilli()
	}
	if v.ID == 0 {
		return s.change("report_export", "create", `
 INSERT INTO report_exports
 (work_date,output_dir,personal_path,company_path,personal_sha256,company_sha256,created_at) VALUES(?,?,?,?,?,?,?)`,
			v.WorkDate, v.OutputDir, v.PersonalPath, v.CompanyPath, v.PersonalSHA256, v.CompanySHA256, at)
	}
	return s.change("report_export", "update", `
 UPDATE report_exports SET work_date=?,output_dir=?,personal_path=?,company_path=?,
 personal_sha256=?,company_sha256=?,created_at=? WHERE id=? AND deleted_at=''`,
		v.WorkDate, v.OutputDir, v.PersonalPath, v.CompanyPath, v.PersonalSHA256, v.CompanySHA256, at, v.ID)
}

// SaveReportExportRecordOnce records a durable export and its sync operation
// atomically. A retry must describe the same export, even after a soft delete.
func (s *Store) SaveReportExportRecordOnce(ctx context.Context, v domain.ReportExportRecord) (int64, error) {
	s.storeReportPaths(&v)
	if strings.TrimSpace(v.UID) == "" {
		return 0, errors.New("report export UID is required")
	}
	if _, err := time.Parse(time.DateOnly, v.WorkDate); err != nil {
		return 0, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	at := v.CreatedAt
	if at.IsZero() {
		at = time.Now()
	}
	var id int64
	err = tx.QueryRowContext(ctx, `INSERT INTO report_exports(uid,work_date,output_dir,personal_path,company_path,personal_sha256,company_sha256,created_at)
 VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(uid) DO NOTHING RETURNING id`, v.UID, v.WorkDate, v.OutputDir, v.PersonalPath, v.CompanyPath, v.PersonalSHA256, v.CompanySHA256, at.UnixMilli()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		var created int64
		var dir, personal, company string
		err = tx.QueryRowContext(ctx, `SELECT id,created_at,output_dir,personal_path,company_path FROM report_exports WHERE uid=? AND work_date=? AND personal_sha256=? AND company_sha256=?`, v.UID, v.WorkDate, v.PersonalSHA256, v.CompanySHA256).Scan(&id, &created, &dir, &personal, &company)
		resolve := s.paths.ResolveLocal
		if err == nil && (resolve(dir) != resolve(v.OutputDir) || resolve(personal) != resolve(v.PersonalPath) || resolve(company) != resolve(v.CompanyPath)) {
			err = sql.ErrNoRows
		}
		if errors.Is(err, sql.ErrNoRows) || err == nil && !v.CreatedAt.IsZero() && created != v.CreatedAt.UnixMilli() {
			return 0, errors.New("report export UID conflicts with existing metadata")
		}
		if err != nil {
			return 0, err
		}
		return id, tx.Commit()
	}
	if err != nil {
		return 0, err
	}
	return id, commitChange(tx, domain.EntityReportExport, "create", id)
}

func (s *Store) ReportExports(date string) ([]domain.ReportExportRecord, error) {
	return s.reportExports("work_date=? AND deleted_at='' ORDER BY created_at,id", date)
}

// AllReportExports lists every export, grouped by day in saving order.
func (s *Store) AllReportExports() ([]domain.ReportExportRecord, error) {
	return s.reportExports("deleted_at='' ORDER BY work_date,created_at,id")
}

// LatestReportDate returns the last recorded report day before date, or "".
func (s *Store) LatestReportDate(date string) (string, error) {
	var day sql.NullString
	err := s.db.QueryRow("SELECT max(work_date) FROM report_exports WHERE deleted_at='' AND work_date<?", date).Scan(&day)
	return day.String, err
}

// LinkReportFiles stores local file locations. They mean nothing on another
// device, so this neither bumps the revision nor queues a sync operation.
func (s *Store) LinkReportFiles(v domain.ReportExportRecord) error {
	s.storeReportPaths(&v)
	_, err := s.db.Exec("UPDATE report_exports SET output_dir=?,personal_path=?,company_path=? WHERE id=?", v.OutputDir, v.PersonalPath, v.CompanyPath, v.ID)
	return err
}

func (s *Store) reportExports(where string, args ...any) ([]domain.ReportExportRecord, error) {
	return collect(s, `SELECT id,coalesce(uid,''),work_date,output_dir,personal_path,company_path,personal_sha256,company_sha256,created_at
 FROM report_exports WHERE `+where, func(row scanner) (domain.ReportExportRecord, error) {
		var v domain.ReportExportRecord
		var at int64
		err := row.Scan(&v.ID, &v.UID, &v.WorkDate, &v.OutputDir, &v.PersonalPath, &v.CompanyPath, &v.PersonalSHA256, &v.CompanySHA256, &at)
		v.CreatedAt = time.UnixMilli(at)
		v.OutputDir = s.paths.ResolveLocal(v.OutputDir)
		v.PersonalPath = s.paths.ResolveLocal(v.PersonalPath)
		v.CompanyPath = s.paths.ResolveLocal(v.CompanyPath)
		return v, err
	}, args...)
}

func (s *Store) DeleteReportExportRecord(id int64) error {
	_, err := s.change("report_export", "delete", "UPDATE report_exports SET deleted_at=? WHERE id=? AND deleted_at=''", timestamp(), id)
	return err
}
