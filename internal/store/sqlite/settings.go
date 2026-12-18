package sqlite

import (
	"database/sql"
	"encoding/json"
	"errors"

	"sinsulhardworker/internal/domain"
)

// Explicit allowlist. The settings JSON itself must never become a payload.
type sharedSettings struct {
	AuthorName           string `json:"author_name"`
	HireDate             string `json:"hire_date"`
	DayCountMode         string `json:"day_count_mode"`
	CompanyTodayColDMode string `json:"company_today_col_d_mode"`
	AIProvider           string `json:"ai_provider"`
	AlarmEscalateMinutes int    `json:"alarm_escalate_minutes"`
}

func shared(v domain.AppSettings) sharedSettings {
	return sharedSettings{v.AuthorName, v.HireDate, v.DayCountMode, v.CompanyTodayColDMode, v.AIProvider, v.AlarmEscalateMinutes}
}

func (p sharedSettings) apply(v *domain.AppSettings) {
	v.AuthorName, v.HireDate, v.DayCountMode, v.CompanyTodayColDMode = p.AuthorName, p.HireDate, p.DayCountMode, p.CompanyTodayColDMode
	v.AIProvider, v.AlarmEscalateMinutes = p.AIProvider, p.AlarmEscalateMinutes
}

type reader interface{ QueryRow(string, ...any) *sql.Row }

func settings(db reader) (domain.AppSettings, error) {
	v := domain.Defaults()
	var data, device, at, lastError string
	err := db.QueryRow(`SELECT coalesce((SELECT data FROM settings WHERE id=1),'{}'),
 (SELECT value FROM sync_state WHERE key='device_id'),(SELECT value FROM sync_state WHERE key='last_sync_at'),
 (SELECT value FROM sync_state WHERE key='last_sync_error')`).Scan(&data, &device, &at, &lastError)
	if err != nil {
		return v, err
	}
	if err = json.Unmarshal([]byte(data), &v); err != nil {
		return v, err
	}
	// Older versions allowed both tray behaviors to be disabled.
	v.TrayIcon, v.MinimizeToTray = true, true
	if v.AIProvider == "" {
		v.AIProvider = "openai"
	}
	v.AIModel = domain.ModelForProvider(v.AIProvider)
	v.PocketBaseURL = domain.NormalizePocketBaseURL(v.PocketBaseURL)
	// Older builds persisted "" here, which json.Unmarshal lays over the default.
	v.UpdateRepository = domain.NormalizeUpdateRepository(v.UpdateRepository)
	v.DeviceID, v.LastSyncAt, v.LastSyncError = device, at, lastError
	return v, nil
}

func (s *Store) Settings() (domain.AppSettings, error) {
	v, err := settings(s.db)
	if err == nil && s.paths.DataDir != "" {
		s.paths.ApplySettings(&v)
	}
	return v, err
}

func writeSettings(tx *sql.Tx, v domain.AppSettings) error {
	v.AIModel = domain.ModelForProvider(v.AIProvider)
	if (v.DayCountMode != "calendar" && v.DayCountMode != "business") ||
		(v.FlowMode != domain.FlowPocketBase && v.FlowMode != domain.FlowDirect && v.FlowMode != domain.FlowDisabled) ||
		(v.CompanyTodayColDMode != "time_of_day" && v.CompanyTodayColDMode != "status") ||
		v.AIModel == "" || (v.AlarmMonitorMode != "cursor" && v.AlarmMonitorMode != "primary") || v.AlarmEscalateMinutes < 0 {
		return errors.New("invalid settings")
	}
	v.PocketBaseURL = domain.NormalizePocketBaseURL(v.PocketBaseURL)
	if err := domain.ValidatePocketBaseURL(v.PocketBaseURL); err != nil {
		return err
	}
	v.UpdateRepository = domain.NormalizeUpdateRepository(v.UpdateRepository)
	// These values are read from sync_state so a stale settings dialog cannot overwrite them.
	v.DeviceID, v.LastSyncAt, v.LastSyncError = "", "", ""
	v.TrayIcon, v.MinimizeToTray = true, true
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO settings(id,data) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data,deleted_at=''", string(data))
	return err
}

func (s *Store) SaveSettings(v domain.AppSettings) error {
	return s.UpdateSettings(func(current *domain.AppSettings) { *current = v })
}

func (s *Store) UpdateSettings(update func(*domain.AppSettings)) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	v, err := settings(tx)
	if err != nil {
		return err
	}
	if s.paths.DataDir != "" {
		s.paths.ApplySettings(&v)
	}
	before := shared(v)
	update(&v)
	if s.paths.DataDir != "" {
		v.PersonalTemplatePath = s.storedPath(v.PersonalTemplatePath)
		v.CompanyTemplatePath = s.storedPath(v.CompanyTemplatePath)
		v.OutputRootDir = ""
		v.OutputFolderPattern = domain.ReportFolderPattern
		v.CompanyFilenamePattern = domain.CompanyFilenamePattern
	}
	if err = writeSettings(tx, v); err != nil {
		return err
	}
	if before != shared(v) {
		return commitChange(tx, domain.EntityAppSettings, "upsert", 1)
	}
	return tx.Commit()
}

func (s *Store) ResetSettings() error { return s.SaveSettings(domain.Defaults()) }
