package domain

import (
	"fmt"
	"strings"
	"time"
)

type Kind string

const (
	Routine    Kind = "routine"
	OneOff     Kind = "one_off"
	KindSignal Kind = "signal"
)

type Workflow struct {
	ID      int64
	Title   string
	Trigger string // daily, weekly or signal
}

type WorkStatus string

const (
	Pending WorkStatus = "pending"
	Snoozed WorkStatus = "snoozed"
	Done    WorkStatus = "done"
	Skipped WorkStatus = "skipped"
)

type WorkItem struct {
	OccurrenceDate                            string
	ReceivedAt, DueAt, RemindAt               time.Time
	SnoozedUntil, AcknowledgedAt, CompletedAt time.Time
	Status                                    WorkStatus
	ID, WorkflowID                            int64 // WorkflowID is zero for independent work.
	Kind                                      Kind
	Title, Note                               string
	SignalID                                  string
	AttachmentKeys                            []string
	Received, Due                             time.Time // Phase 0 aliases
	Completed                                 bool
}

func NewOneOff(title, received, due string, now time.Time) (WorkItem, error) {
	parse := func(value string) (time.Time, error) {
		return time.ParseInLocation("2006-01-02 15:04", now.Format(time.DateOnly)+" "+value, now.Location())
	}
	start := now
	var err error
	if received != "" {
		start, err = parse(received)
		if err != nil {
			return WorkItem{}, err
		}
	}
	end, err := parse(due)
	if err != nil {
		return WorkItem{}, err
	}
	title = strings.TrimSpace(title)
	if title == "" || end.Before(start) {
		return WorkItem{}, fmt.Errorf("provide a title and a due time at or after receipt")
	}
	return WorkItem{Kind: OneOff, Title: title, Received: start, Due: end, ReceivedAt: start, DueAt: end, RemindAt: end, Status: Pending}, nil
}

type JournalEntry struct {
	ItemID int64
	Title  string
	Kind   Kind
	At     time.Time
	Note   string
}

type DailyNote struct {
	Date, RawText string
	Revision      int64
	UpdatedAt     time.Time
}

type DailyDraft struct {
	Date, PersonalMarkdown, CompanyReportJSON, Status string
	UpdatedAt                                         time.Time
}

type RoutineRule struct {
	ID                      int64
	Name, RecurrenceKind    string
	WeekdayMask             int // Bit 0 is Sunday, matching time.Weekday.
	TimeHHMM                string
	PreAlertMin             int
	Category                string
	Checklist               []string
	ContextNote, LinkOrPath string
	Enabled                 bool
	Timezone                string // Empty uses the local timezone.
	Revision                int64
	UpdatedAt, DeletedAt    time.Time
}

type LongTermTask struct {
	ID                                                                    int64
	Title, StartDate, DueDate, CurrentStatus, NextAction, FollowUp, State string
	UpdatedAt, DeletedAt                                                  time.Time
}

type OvertimeEntry struct {
	ID                                int64
	WorkDate                          string
	ScheduledEnd, ActualEnd           time.Time
	ExcludedMinutes, ConfirmedMinutes int
	Uncertain                         bool
	Note                              string
	UpdatedAt                         time.Time
}

type ReportExportRecord struct {
	UID                                                                           string
	ID                                                                            int64
	WorkDate, OutputDir, PersonalPath, CompanyPath, PersonalSHA256, CompanySHA256 string
	CreatedAt                                                                     time.Time
}

const (
	DefaultOpenAIModel = "gpt-6.1-terra"
	DefaultGeminiModel = "gemini-4-hydrogen"
	// DefaultUpdateRepository is the GitHub owner/repo that publishes releases.
	DefaultUpdateRepository = "taeged-sinsul/sinsulhardworker"
)

// NormalizeUpdateRepository trims the configured repository and falls back to
// DefaultUpdateRepository when it is blank, so settings saved by older builds
// with an empty value never disable update checks.
func NormalizeUpdateRepository(raw string) string {
	if s := strings.TrimSpace(raw); s != "" {
		return s
	}
	return DefaultUpdateRepository
}

func ModelForProvider(provider string) string {
	switch provider {
	case "openai":
		return DefaultOpenAIModel
	case "gemini":
		return DefaultGeminiModel
	default:
		return ""
	}
}

type AppSettings struct {
	S3Bucket                                                          string
	AutoUploadS3                                                      bool
	FlowMode, FlowBaseURL, FlowDefaultProject                         string
	PocketBaseURL, PocketBaseEmail                                    string
	SyncEnabled                                                       bool
	DeviceID, LastSyncAt, LastSyncError                               string
	StartWithWindows, MinimizeToTray, CloseToTray, StartHiddenInTray  bool
	OutputRootDir, OutputFolderPattern                                string
	PersonalTemplatePath, CompanyTemplatePath, CompanyFilenamePattern string
	AuthorName, HireDate, DayCountMode, CompanyTodayColDMode          string
	AIProvider, AIModel                                               string
	UpdateRepository                                                  string
	TrayIcon                                                          bool
	AutoCheckUpdates                                                  bool
	AlarmEscalateMinutes                                              int
	AlarmMonitorMode                                                  string
	StartupInitialized                                                bool
}

func Defaults() AppSettings {
	return AppSettings{PocketBaseURL: DefaultPocketBaseURL, SyncEnabled: true, TrayIcon: true, StartWithWindows: false, MinimizeToTray: true, CloseToTray: false, StartHiddenInTray: true,
		S3Bucket: "shw-archive", AutoUploadS3: true, FlowMode: FlowPocketBase, FlowBaseURL: DefaultFlowBaseURL,
		OutputFolderPattern: "{yymmdd}_업무일지", CompanyFilenamePattern: "일일업무보고_{author}_{yymmdd}.xlsx",
		DayCountMode: "calendar", CompanyTodayColDMode: "time_of_day", AIProvider: "openai", AIModel: DefaultOpenAIModel,
		UpdateRepository: DefaultUpdateRepository, AutoCheckUpdates: true,
		AlarmEscalateMinutes: 10, AlarmMonitorMode: "cursor"}
}

type Startup interface{ SetEnabled(bool) error }

func (s *AppSettings) ApplyStartup(adapter Startup, enabled bool) error {
	if err := adapter.SetEnabled(enabled); err != nil {
		return err
	}
	s.StartWithWindows = enabled
	s.StartupInitialized = true
	return nil
}

func Day(t time.Time) (time.Time, time.Time) {
	y, m, d := t.Date()
	start := time.Date(y, m, d, 0, 0, 0, 0, t.Location())
	return start, start.AddDate(0, 0, 1)
}
