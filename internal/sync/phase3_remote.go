package sync

import (
	"context"
	"errors"

	"sinsulhardworker/internal/connector/flow"
	"sinsulhardworker/internal/domain"
)

// Each capability is optional. Implementations use the same authentication
// and ErrUnauthorized contract as Remote.
var ErrFlowNotConfigured = errors.New("Flow not configured")
var ErrUnsupported = errors.New("remote capability unavailable")

type S3Object struct {
	Bucket, Key, Category, Filename, SHA256 string
}

type S3Remote interface {
	UploadS3(context.Context, Session, S3Object, []byte) (S3Object, error)
	ListS3(ctx context.Context, s Session, bucket, prefix string) ([]S3Object, error)
	DownloadS3(ctx context.Context, s Session, bucket, key string) ([]byte, error)
}

type SignalRemote interface {
	// ListSignals returns the next batch of pending signals.
	ListSignals(context.Context, Session) ([]domain.Signal, error)
	AckSignal(ctx context.Context, s Session, id, status string) error
	RunWatchers(context.Context, Session) error
}

type LogRemote interface {
	AppendLog(context.Context, Session, domain.ActivityLog) error
}

type LogReader interface {
	ListLogs(context.Context, Session, int) ([]domain.ActivityLog, error)
}

type FlowStatus struct {
	Configured, HasKey, ItemsPathConfigured, PublishPathConfigured bool
	BaseURL, KeySource                                             string
}

type FlowRemote interface {
	FlowStatus(context.Context, Session) (FlowStatus, error)
	FlowItems(ctx context.Context, s Session, project string) ([]flow.Item, error)
	FlowPublish(context.Context, Session, flow.PublishRequest) (flow.PublishReceipt, error)
}
