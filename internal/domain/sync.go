package domain

import (
	"errors"
	"net"
	"net/url"
	"strings"
)

var ErrPocketBaseHTTPS = errors.New("external PocketBase servers require HTTPS")

func ValidatePocketBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("invalid PocketBase URL")
	}
	host := u.Hostname()
	if u.Scheme == "http" && !strings.EqualFold(host, "localhost") && !net.ParseIP(host).IsLoopback() {
		return ErrPocketBaseHTTPS
	}
	return nil
}

const (
	DefaultPocketBaseURL = "https://pb-2.57451853.xyz"
	EntityRoutineRule    = "routine_rule"
	EntityWorkItem       = "work_item"
	EntityDailyNote      = "daily_note"
	EntityDailyDraft     = "daily_draft"
	EntityLongTermTask   = "long_term_task"
	EntityOvertimeEntry  = "overtime_entry"
	EntityAppSettings    = "app_settings"
	EntityReportExport   = "report_export"
)

type SyncStatus struct {
	Connected, Syncing    bool
	PendingCount          int
	LastSyncAt, LastError string
	LoggedIn              bool
	Email                 string
}

func NormalizePocketBaseURL(raw string) string {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	s = strings.TrimRight(strings.TrimSuffix(s, "/_"), "/")
	if s == "" {
		return DefaultPocketBaseURL
	}
	if !strings.Contains(s, "://") {
		s = "https://" + strings.TrimPrefix(s, "//")
	}
	return s
}
