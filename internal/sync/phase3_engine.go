package sync

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"sinsulhardworker/internal/connector/flow"
	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/remote/pbclient"
)

type ArchiveResult struct {
	Bucket, PersonalKey, CompanyKey string
	Uploaded                        int
	Skipped                         bool
}

var bucketPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)

func userObjectKey(userID, key string) string {
	prefix := "users/" + userID + "/"
	if userID == "" || strings.HasPrefix(key, prefix) {
		return key
	}
	return prefix + key
}

func validObject(bucket, key string) bool {
	if !bucketPattern.MatchString(bucket) || len(key) > 1024 || strings.ContainsAny(key, "\\:") || strings.IndexFunc(key, unicode.IsControl) >= 0 {
		return false
	}
	for _, part := range strings.Split(key, "/") {
		if part == "" || strings.HasPrefix(part, ".") || len(part) > 255 || strings.TrimSpace(part) != part {
			return false
		}
	}
	return true
}

// Bound the in-memory snapshot to the server's upload limit.
func readObject(filename string) ([]byte, error) {
	f, err := os.Open(filename)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	const limit = 50 << 20
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if len(data) > limit {
		return nil, errors.New("file exceeds 50 MiB")
	}
	return data, err
}

func (e *Engine) uploadObject(ctx context.Context, s *Session, remote S3Remote, obj S3Object, data []byte) error {
	obj.SHA256 = digest(data)
	receipt, err := request(ctx, e, s, func(ctx context.Context, s Session) (S3Object, error) {
		return remote.UploadS3(ctx, s, obj, data)
	})
	if err != nil {
		return err
	}
	if !strings.EqualFold(receipt.SHA256, obj.SHA256) || receipt.Bucket != obj.Bucket || receipt.Key != obj.Key {
		return errors.New("S3 upload receipt mismatch")
	}
	return nil
}

func (e *Engine) ArchiveDailyExports(ctx context.Context, workDate, personalMDPath, companyXLSXPath string) (ArchiveResult, error) {
	var result ArchiveResult
	v, err := e.store.Settings()
	if err != nil {
		return result, err
	}
	result.Bucket = v.S3Bucket
	remote, ok := e.remote.(S3Remote)
	if !v.AutoUploadS3 || !ok || (personalMDPath == "" && companyXLSXPath == "") {
		result.Skipped = true
		return result, nil
	}
	date, err := time.Parse(time.DateOnly, workDate)
	if err != nil {
		return result, err
	}
	folder := date.Format("2006/01/")
	name := strings.ReplaceAll(filepath.Base(companyXLSXPath), ":", "_")
	inputs := []struct {
		file, ext, category, key string
		saved                    *string
	}{
		{personalMDPath, ".md", "journal", "journals/" + folder + workDate + ".md", &result.PersonalKey},
		{companyXLSXPath, ".xlsx", "report", "reports/" + folder + name, &result.CompanyKey},
	}
	// Do not turn an ordinary logged-out export into a failed sync.
	if _, err = e.session(); errors.Is(err, ErrAuthNeeded) {
		result.Skipped = true
		return result, nil
	} else if err != nil {
		return result, err
	}
	err = e.run(ctx, false, false, func(s *Session) error {
		for _, in := range inputs {
			if in.file == "" {
				continue
			}
			in.key = userObjectKey(s.UserID, in.key)
			if !strings.EqualFold(filepath.Ext(in.file), in.ext) || !validObject(result.Bucket, in.key) {
				return errors.New("invalid archive destination or extension")
			}
			data, err := readObject(in.file)
			if err != nil {
				return err
			}
			obj := S3Object{Bucket: result.Bucket, Key: in.key, Category: in.category, Filename: path.Base(in.key)}
			if err = e.uploadObject(ctx, s, remote, obj, data); err != nil {
				return err
			}
			*in.saved = in.key
			result.Uploaded++
		}
		return nil
	})
	status := "ok"
	if err != nil {
		status = "error"
		var network net.Error
		if ctx.Err() == nil && (errors.Is(err, ErrOffline) || errors.Is(err, ErrAuthNeeded) || errors.As(err, &network)) {
			result.Skipped, status, err = true, "warn", nil
		}
	}
	detail, _ := json.Marshal(map[string]any{"date": workDate, "uploaded": result.Uploaded, "skipped": result.Skipped})
	log := domain.ActivityLog{Category: "s3", Action: "archive", Title: workDate, DetailJSON: string(detail), Status: status}
	if result.Skipped {
		return result, e.store.AppendActivityLog(log)
	}
	return result, errors.Join(err, e.RecordActivity(ctx, log))
}

// RecordActivity commits locally first. Telemetry must not change sync status,
// stall an ongoing sync, or roll back a successful operation on network failure.
func (e *Engine) RecordActivity(ctx context.Context, entry domain.ActivityLog) error {
	if entry.ID == "" {
		entry.ID = rand.Text()
	}
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = time.Now()
	}
	if entry.DetailJSON == "" {
		entry.DetailJSON = "{}"
	}
	if entry.Status == "" {
		entry.Status = "ok"
	}
	if err := e.store.AppendActivityLog(entry); err != nil {
		return err
	}
	remote, ok := e.remote.(LogRemote)
	if !ok {
		return nil
	}
	v, err := e.store.Settings()
	if err != nil || !v.SyncEnabled {
		return nil
	}
	select {
	case e.gate <- struct{}{}:
		defer func() { <-e.gate }()
	default:
		return nil
	}
	if s, err := e.session(); err == nil {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_ = e.send(ctx, &s, func(ctx context.Context, s Session) error { return remote.AppendLog(ctx, s, entry) })
	}
	return nil
}

func (e *Engine) PullSignals(ctx context.Context) (int, error) {
	remote, ok := e.remote.(SignalRemote)
	if !ok {
		return 0, ErrUnsupported
	}
	n := 0
	err := e.run(ctx, false, false, func(s *Session) error {
		retryErr := e.retrySignalAcks(ctx, s)
		signals, err := request(ctx, e, s, remote.ListSignals)
		if err != nil {
			return err
		}
		problems := []error{retryErr}
		for _, sig := range signals {
			if err = ctx.Err(); err != nil {
				return err
			}
			if sig.Status != "" && sig.Status != "pending" {
				continue
			}
			if sig.DeliverAt.IsZero() {
				sig.DeliverAt = time.Now()
			}
			if strings.TrimSpace(sig.Title) == "" {
				sig.Title = "새 시그널"
			}
			_, created, err := e.store.UpsertSignalAndMaterialize(sig)
			if err != nil {
				problems = append(problems, err)
				continue
			}
			if created {
				n++
			}
			// Pending signals are listed again if delivery fails, including
			// those already materialized on a previous pull.
			_ = e.sendSignalAck(ctx, s, remote, sig.ID, "delivered")
		}
		return errors.Join(problems...)
	})
	// Outside the gate so the callback can request a sync or acknowledge work.
	if n > 0 && e.OnSignals != nil {
		e.OnSignals()
	}
	return n, err
}

func (e *Engine) AckSignal(ctx context.Context, signalID, status string) error {
	if signalID == "" || (status != "delivered" && status != "done" && status != "dismissed") {
		return errors.New("invalid signal acknowledgement")
	}
	if status != "delivered" {
		if err := e.store.QueueSignalAck(signalID, status); err != nil {
			return err
		}
	}
	remote, ok := e.remote.(SignalRemote)
	if !ok {
		return ErrUnsupported
	}
	return e.run(ctx, false, false, func(s *Session) error {
		return e.sendSignalAck(ctx, s, remote, signalID, status)
	})
}

func (e *Engine) sendSignalAck(ctx context.Context, s *Session, remote SignalRemote, id, status string) error {
	err := e.send(ctx, s, func(ctx context.Context, s Session) error {
		err := remote.AckSignal(ctx, s, id, status)
		if pbclient.IsNotFound(err) || pbclient.IsConflict(err) {
			return nil
		}
		return err
	})
	if err != nil {
		return err
	}
	if status == "delivered" {
		return e.store.SetSignalStatus(id, status)
	}
	return e.store.ClearSignalAck(id, status)
}

func (e *Engine) retrySignalAcks(ctx context.Context, s *Session) error {
	remote, ok := e.remote.(SignalRemote)
	if !ok {
		return nil
	}
	acks, err := e.store.PendingSignalAcks()
	if err != nil {
		return err
	}
	var problems []error
	for _, ack := range acks {
		if err := e.sendSignalAck(ctx, s, remote, ack.ID, ack.Status); err != nil {
			problems = append(problems, err)
			if ctx.Err() != nil || errors.Is(err, ErrAuthNeeded) {
				break
			}
		}
	}
	return errors.Join(problems...)
}

func (e *Engine) SyncManagedFileUp(ctx context.Context, fileID int64) error {
	return e.syncManaged(ctx, fileID, true)
}

func (e *Engine) SyncManagedFileDown(ctx context.Context, fileID int64) error {
	return e.syncManaged(ctx, fileID, false)
}

func (e *Engine) syncManaged(ctx context.Context, id int64, up bool) error {
	remote, ok := e.remote.(S3Remote)
	if !ok {
		return ErrUnsupported
	}
	return e.run(ctx, false, false, func(s *Session) error {
		f, err := e.store.GetManagedFile(id)
		if err != nil {
			return err
		}
		if f.S3Bucket == "" {
			v, err := e.store.Settings()
			if err != nil {
				return err
			}
			f.S3Bucket = v.S3Bucket
		}
		if f.S3Key == "" {
			f.S3Key = userObjectKey(s.UserID, "managed/"+f.LogicalKey+"/"+f.Name)
		} else if up {
			// Existing unprefixed keys remain readable until the next upload.
			f.S3Key = userObjectKey(s.UserID, f.S3Key)
		}
		if !validObject(f.S3Bucket, f.S3Key) {
			return errors.New("invalid managed file destination")
		}
		if up && f.LocalPath == "" {
			return errors.New("missing managed file path")
		}
		if !up {
			if e.dataDir == "" {
				return errors.New("missing managed file path")
			}
			// Never allow remote names to select arbitrary local paths or executable extensions.
			ext := strings.ToLower(path.Ext(f.S3Key))
			switch ext {
			case ".xlsx", ".md", ".txt", ".csv", ".pdf", ".docx":
			default:
				ext = ".bin"
			}
			f.LocalPath = filepath.Join(domain.PathsFor(e.dataDir).ManagedDir(), fmt.Sprintf("%d-%s%s", id, digest([]byte(f.LogicalKey))[:16], ext))
		}
		local, err := readObject(f.LocalPath)
		var localHash string
		if err == nil {
			localHash = digest(local)
		} else if up || !errors.Is(err, os.ErrNotExist) {
			return err
		}
		objects, err := request(ctx, e, s, func(ctx context.Context, s Session) ([]S3Object, error) {
			return remote.ListS3(ctx, s, f.S3Bucket, f.S3Key)
		})
		if err != nil {
			return err
		}
		var serverHash string
		for _, o := range objects {
			if o.Key == f.S3Key && o.Bucket == f.S3Bucket {
				if o.SHA256 == "" {
					return errors.New("missing S3 checksum")
				}
				serverHash = strings.ToLower(o.SHA256)
				break
			}
		}
		if up {
			if localHash != serverHash {
				obj := S3Object{Bucket: f.S3Bucket, Key: f.S3Key, Category: "managed_file", Filename: path.Base(f.S3Key)}
				if err = e.uploadObject(ctx, s, remote, obj, local); err != nil {
					return err
				}
				serverHash = localHash
			}
		} else {
			if serverHash == "" {
				return os.ErrNotExist
			}
			if serverHash != localHash {
				data, err := request(ctx, e, s, func(ctx context.Context, s Session) ([]byte, error) {
					return remote.DownloadS3(ctx, s, f.S3Bucket, f.S3Key)
				})
				if err != nil {
					return err
				}
				if digest(data) != serverHash {
					return errors.New("managed file SHA-256 mismatch")
				}
				if err = ctx.Err(); err != nil {
					return err
				}
				// A local edit made while the download was in flight wins.
				current, err := readObject(f.LocalPath)
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
				if (err == nil && digest(current) != localHash) || (err != nil && localHash != "") {
					return ErrConflict
				}
				if err = os.MkdirAll(filepath.Dir(f.LocalPath), 0700); err != nil {
					return err
				}
				if err = publishFile(f.LocalPath, data); err != nil {
					return err
				}
			}
		}
		if !strings.EqualFold(serverHash, f.SHA256) {
			f.Version++
		}
		f.SHA256 = serverHash
		_, err = e.store.SaveManagedFile(f)
		return err
	})
}

func withSession[T any](ctx context.Context, e *Engine, fn func(context.Context, Session) (T, error)) (out T, err error) {
	err = e.run(ctx, false, false, func(s *Session) error {
		var problem error
		out, problem = request(ctx, e, s, fn)
		return problem
	})
	return
}

func (e *Engine) RunWatchers(ctx context.Context) error {
	r, ok := e.remote.(SignalRemote)
	if !ok {
		return ErrUnsupported
	}
	return e.run(ctx, false, false, func(s *Session) error { return e.send(ctx, s, r.RunWatchers) })
}

func (e *Engine) DownloadS3(ctx context.Context, bucket, key string) ([]byte, error) {
	r, ok := e.remote.(S3Remote)
	if !ok {
		return nil, ErrUnsupported
	}
	return withSession(ctx, e, func(ctx context.Context, s Session) ([]byte, error) { return r.DownloadS3(ctx, s, bucket, key) })
}

func (e *Engine) PullLogs(ctx context.Context) error {
	r, ok := e.remote.(LogReader)
	if !ok {
		return ErrUnsupported
	}
	rows, err := withSession(ctx, e, func(ctx context.Context, s Session) ([]domain.ActivityLog, error) { return r.ListLogs(ctx, s, 100) })
	if err != nil {
		return err
	}
	for _, l := range rows {
		if err = e.store.AppendActivityLog(l); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) FlowStatus(ctx context.Context) (FlowStatus, error) {
	r, ok := e.remote.(FlowRemote)
	if !ok {
		return FlowStatus{}, ErrUnsupported
	}
	return withSession(ctx, e, r.FlowStatus)
}

func (e *Engine) FlowItems(ctx context.Context, project string) ([]flow.Item, error) {
	r, ok := e.remote.(FlowRemote)
	if !ok {
		return nil, ErrUnsupported
	}
	return withSession(ctx, e, func(ctx context.Context, s Session) ([]flow.Item, error) { return r.FlowItems(ctx, s, project) })
}

func (e *Engine) FlowPublish(ctx context.Context, in flow.PublishRequest) (flow.PublishReceipt, error) {
	r, ok := e.remote.(FlowRemote)
	if !ok {
		return flow.PublishReceipt{}, ErrUnsupported
	}
	return withSession(ctx, e, func(ctx context.Context, s Session) (flow.PublishReceipt, error) { return r.FlowPublish(ctx, s, in) })
}

func (e *Engine) FlowSyncNow(ctx context.Context) error {
	r, ok := e.remote.(FlowV2Remote)
	if !ok {
		return ErrUnsupported
	}
	return e.run(ctx, false, false, func(s *Session) error { return e.send(ctx, s, r.FlowSyncNow) })
}

func (e *Engine) FlowProjects(ctx context.Context) ([]flow.Project, error) {
	r, ok := e.remote.(FlowV2Remote)
	if !ok {
		return nil, ErrUnsupported
	}
	return withSession(ctx, e, r.FlowProjects)
}

func (e *Engine) FlowCalendars(ctx context.Context) ([]flow.CalendarMeta, error) {
	r, ok := e.remote.(FlowV2Remote)
	if !ok {
		return nil, ErrUnsupported
	}
	return withSession(ctx, e, r.FlowCalendars)
}

func (e *Engine) FlowCalendarEvents(ctx context.Context, start, end time.Time) ([]flow.CalendarEvent, error) {
	r, ok := e.remote.(FlowV2Remote)
	if !ok {
		return nil, ErrUnsupported
	}
	return withSession(ctx, e, func(ctx context.Context, s Session) ([]flow.CalendarEvent, error) {
		return r.FlowCalendarEvents(ctx, s, start, end)
	})
}

func (e *Engine) FlowCreateCalendarEvent(ctx context.Context, in flow.CreateEventRequest) (flow.CreateEventResult, error) {
	r, ok := e.remote.(FlowV2Remote)
	if !ok {
		return flow.CreateEventResult{}, ErrUnsupported
	}
	return withSession(ctx, e, func(ctx context.Context, s Session) (flow.CreateEventResult, error) {
		return r.FlowCreateCalendarEvent(ctx, s, in)
	})
}

func (e *Engine) FlowChatRooms(ctx context.Context) ([]flow.ChatRoom, error) {
	r, ok := e.remote.(FlowV2Remote)
	if !ok {
		return nil, ErrUnsupported
	}
	return withSession(ctx, e, r.FlowChatRooms)
}

func (e *Engine) FlowChatMessages(ctx context.Context, roomID string, limit int) ([]flow.ChatMessage, error) {
	r, ok := e.remote.(FlowV2Remote)
	if !ok {
		return nil, ErrUnsupported
	}
	return withSession(ctx, e, func(ctx context.Context, s Session) ([]flow.ChatMessage, error) {
		return r.FlowChatMessages(ctx, s, roomID, limit)
	})
}

func (e *Engine) FlowSendChatMessage(ctx context.Context, roomID, contents string) (flow.SendMessageResult, error) {
	r, ok := e.remote.(FlowV2Remote)
	if !ok {
		return flow.SendMessageResult{}, ErrUnsupported
	}
	return withSession(ctx, e, func(ctx context.Context, s Session) (flow.SendMessageResult, error) {
		return r.FlowSendChatMessage(ctx, s, roomID, contents)
	})
}
