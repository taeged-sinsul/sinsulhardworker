package domain

import "time"

const (
	DefaultFlowBaseURL = "https://api.flow.team"
	EntityManagedFile  = "managed_file"
	FlowPocketBase     = "pocketbase"
	FlowDirect         = "direct"
	FlowDisabled       = "disabled"
)

type ManagedFile struct {
	ID                                 int64
	Name, LogicalKey, S3Bucket, S3Key  string
	LocalPath                          string `json:"-"`
	SHA256                             string
	Version, LinkedRoutineID, Revision int64
	UpdatedAt, DeletedAt               time.Time
}

type Signal struct {
	ID, DedupeKey, SignalType, Title      string
	PayloadJSON, SourceURL, TargetProject string
	AttachmentKeys                        []string
	DeliverAt                             time.Time
	Status, WorkItemID                    string
	CreatedAt                             time.Time
}

type ActivityLog struct {
	ID, Category, Action, Title, DetailJSON, Status string
	CreatedAt                                       time.Time
}
