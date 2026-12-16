package sqlite

import (
	"time"

	"sinsulhardworker/internal/domain"
)

func (s *Store) daily(entity, op, date, query string, args ...any) error {
	if _, err := time.Parse(time.DateOnly, date); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = tx.QueryRow(query+" RETURNING date", append([]any{date}, args...)...).Scan(&date); err != nil {
		return err
	}
	return commitChange(tx, entity, op, date)
}

func (s *Store) SaveDailyNote(n domain.DailyNote) error {
	return s.daily("daily_note", "upsert", n.Date, `INSERT INTO daily_notes(date,raw_text,revision,updated_at) VALUES(?,?,1,?)
 ON CONFLICT(date) DO UPDATE SET raw_text=excluded.raw_text,revision=revision+1,deleted_at='',updated_at=excluded.updated_at`, n.RawText, time.Now().UnixMilli())
}

func (s *Store) DailyNote(date string) (domain.DailyNote, error) {
	var n domain.DailyNote
	var at int64
	err := s.db.QueryRow("SELECT date,raw_text,revision,updated_at FROM daily_notes WHERE date=? AND deleted_at=''", date).Scan(&n.Date, &n.RawText, &n.Revision, &at)
	n.UpdatedAt = time.UnixMilli(at)
	return n, err
}

func (s *Store) DeleteDailyNote(date string) error {
	return s.daily("daily_note", "delete", date, "UPDATE daily_notes SET deleted_at=?2 WHERE date=?1 AND deleted_at=''", timestamp())
}

func (s *Store) SaveDailyDraft(d domain.DailyDraft) error {
	return s.daily("daily_draft", "upsert", d.Date, `INSERT INTO daily_drafts(date,personal_markdown,company_report_json,status,updated_at) VALUES(?,?,?,?,?)
 ON CONFLICT(date) DO UPDATE SET personal_markdown=excluded.personal_markdown,company_report_json=excluded.company_report_json,
 status=excluded.status,deleted_at='',updated_at=excluded.updated_at`, d.PersonalMarkdown, d.CompanyReportJSON, d.Status, time.Now().UnixMilli())
}

func (s *Store) DailyDraft(date string) (domain.DailyDraft, error) {
	var d domain.DailyDraft
	var at int64
	err := s.db.QueryRow("SELECT date,personal_markdown,company_report_json,status,updated_at FROM daily_drafts WHERE date=? AND deleted_at=''", date).Scan(&d.Date, &d.PersonalMarkdown, &d.CompanyReportJSON, &d.Status, &at)
	d.UpdatedAt = time.UnixMilli(at)
	return d, err
}

func (s *Store) DeleteDailyDraft(date string) error {
	return s.daily("daily_draft", "delete", date, "UPDATE daily_drafts SET deleted_at=?2 WHERE date=?1 AND deleted_at=''", timestamp())
}

func (s *Store) SaveSecret(name string, dpapiBlob []byte) error {
	_, err := s.db.Exec("INSERT OR REPLACE INTO secrets VALUES(?,?)", name, dpapiBlob)
	return err
}

func (s *Store) Secret(name string) ([]byte, error) {
	var b []byte
	err := s.db.QueryRow("SELECT dpapi_blob FROM secrets WHERE name=?", name).Scan(&b)
	return b, err
}

func (s *Store) DeleteSecret(name string) error {
	_, err := s.db.Exec("DELETE FROM secrets WHERE name=?", name)
	return err
}
