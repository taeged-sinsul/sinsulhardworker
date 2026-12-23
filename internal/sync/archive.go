package sync

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/remote/pbclient"
)

// ArchiveEntry keeps all download identifiers bound to the account and server
// that listed the object. The UI can only select an entry, never enter a key.
type ArchiveEntry struct {
	name, category     string
	size               int64
	updated            time.Time
	server, owner, sha string
	bucket, key        string
	record, file       string
}

func (v ArchiveEntry) Name() string       { return v.name }
func (v ArchiveEntry) Category() string   { return v.category }
func (v ArchiveEntry) Size() int64        { return v.size }
func (v ArchiveEntry) Updated() time.Time { return v.updated }

type archiveRemote interface {
	ListArchive(context.Context, Session, time.Time) ([]ArchiveEntry, error)
	ReadArchive(context.Context, Session, ArchiveEntry) ([]byte, error)
}

// A zero month selects device backups. Daily exports are partitioned by work
// month, not upload timestamp, matching ArchiveDailyExports.
func (e *Engine) ListArchive(ctx context.Context, month time.Time) ([]ArchiveEntry, error) {
	r, ok := e.remote.(archiveRemote)
	if !ok {
		return nil, ErrUnsupported
	}
	return withSession(ctx, e, func(ctx context.Context, s Session) ([]ArchiveEntry, error) {
		return r.ListArchive(ctx, s, month)
	})
}

func (p *PBRemote) ListArchive(ctx context.Context, s Session, month time.Time) ([]ArchiveEntry, error) {
	c := p.client(s)
	var rows []ArchiveEntry
	add := func(v ArchiveEntry, stamp string) {
		at, err := pbclient.ParseTime(stamp)
		if err != nil || at.IsZero() || len(v.sha) != 64 || v.size <= 0 || v.size > pbclient.MaxS3UploadBytes {
			return
		}
		v.updated, v.server, v.owner = at, s.ServerURL, s.UserID
		if v.record != "" {
			v.name = "backup-" + at.Local().Format("20060102-150405") + ".db"
		}
		rows = append(rows, v)
	}
	if month.IsZero() {
		backups, err := c.ListSnapshots(ctx)
		if err != nil {
			return nil, pbError(err)
		}
		for _, b := range backups {
			if !domain.IsPortableFilename(b.ID) || !domain.IsPortableFilename(b.File) {
				continue
			}
			add(ArchiveEntry{category: "backup", record: b.ID, file: b.File, sha: b.SHA256, size: b.SizeBytes}, b.CreatedAt)
		}
		return rows, nil
	}
	for _, source := range []struct{ category, dir, ext string }{
		{pbclient.S3CategoryJournal, "journals/", ".md"},
		{pbclient.S3CategoryReport, "reports/", ".xlsx"},
	} {
		prefix := userObjectKey(s.UserID, source.dir+month.Format("2006/01/"))
		objects, err := c.ListS3(ctx, pbclient.S3ListOptions{Prefix: prefix, Category: source.category, Limit: pbclient.MaxS3ListLimit})
		if err != nil {
			return nil, pbError(err)
		}
		for _, obj := range objects {
			name, ok := strings.CutPrefix(obj.Key, prefix)
			if !ok || obj.Category != source.category || !validObject(obj.Bucket, obj.Key) ||
				!domain.IsPortableFilename(name) || !strings.EqualFold(filepath.Ext(name), source.ext) {
				continue
			}
			add(ArchiveEntry{name: name, category: obj.Category, bucket: obj.Bucket, key: obj.Key, sha: obj.SHA256, size: obj.SizeBytes}, obj.UpdatedAt)
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].updated.After(rows[j].updated) })
	return rows, nil
}

func (p *PBRemote) ReadArchive(ctx context.Context, s Session, v ArchiveEntry) ([]byte, error) {
	if v.owner == "" || v.owner != s.UserID || v.server != s.ServerURL {
		return nil, ErrAuthNeeded
	}
	if v.record != "" {
		data, err := p.client(s).DownloadProtectedFile(ctx, pbclient.CollectionDeviceSnapshots, v.record, v.file)
		return data, pbError(err)
	}
	return p.DownloadS3(ctx, s, v.bucket, v.key)
}

func (e *Engine) DownloadArchive(ctx context.Context, entry ArchiveEntry) (string, error) {
	r, ok := e.remote.(archiveRemote)
	if !ok {
		return "", ErrUnsupported
	}
	return withSession(ctx, e, func(ctx context.Context, s Session) (string, error) {
		data, err := r.ReadArchive(ctx, s, entry)
		if err != nil {
			return "", err
		}
		return entry.save(e.dataDir, data)
	})
}

// Downloads are copies. Never replace a live database, backup, or previous copy.
func (v ArchiveEntry) save(dataDir string, data []byte) (string, error) {
	if !domain.IsPortableFilename(v.name) || int64(len(data)) != v.size || !strings.EqualFold(digest(data), v.sha) {
		return "", errors.New("archive checksum mismatch")
	}
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if err := root.Mkdir("downloads", 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	ext := filepath.Ext(v.name)
	for i := 1; i < 10000; i++ {
		name := v.name
		if i > 1 {
			name = fmt.Sprintf("%s_%d%s", strings.TrimSuffix(v.name, ext), i, ext)
		}
		dst := filepath.Join("downloads", name)
		f, err := root.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, err = f.Write(data)
		if err = errors.Join(err, f.Close()); err != nil {
			_ = root.Remove(dst)
			return "", err
		}
		return name, nil
	}
	return "", os.ErrExist
}
