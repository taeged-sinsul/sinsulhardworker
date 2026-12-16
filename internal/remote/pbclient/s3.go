package pbclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// S3 bridge limits mirrored from server/pocketbase/pb_hooks/shw_s3.pb.js.
const (
	// MaxS3UploadBytes is the largest object accepted by POST /api/shw/s3/upload.
	MaxS3UploadBytes = 50 << 20
	// MaxS3KeyLength is the longest accepted object key.
	MaxS3KeyLength = 1024
	// DefaultS3ListLimit / MaxS3ListLimit bound GET /api/shw/s3/list.
	DefaultS3ListLimit = 200
	MaxS3ListLimit     = 1000
)

// S3 object categories accepted by shw_s3_objects.
const (
	S3CategoryJournal     = "journal"
	S3CategoryReport      = "report"
	S3CategoryManagedFile = "managed_file"
	S3CategoryAttachment  = "attachment"
	S3CategoryOther       = "other"
)

var (
	s3BucketRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)
	idLikeRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:\-]{0,127}$`)
)

// S3Object is an entry of the caller's shw_s3_objects index. The bytes live in
// the server's built-in S3 bucket store; the client never sees storage keys.
type S3Object struct {
	ID          string `json:"id"`
	Bucket      string `json:"bucket"`
	Key         string `json:"key"`
	Category    string `json:"category"`
	Filename    string `json:"filename"`
	ContentType string `json:"contentType"`
	SizeBytes   int64  `json:"sizeBytes"`
	SHA256      string `json:"sha256"`
	EntityUID   string `json:"entityUid"`
	CreatedAt   string `json:"createdAt"`
	UpdatedAt   string `json:"updatedAt"`
}

// S3UploadRequest describes an upload. Bucket "" uses the server default
// (SHW_S3_BUCKET or "shw-archive"); Category "" means "other"; SHA256, when
// set, is verified by the server.
type S3UploadRequest struct {
	Bucket      string
	Key         string
	Category    string
	EntityUID   string
	Filename    string
	ContentType string
	SHA256      string
	Data        []byte
}

// S3ListOptions filters ListS3. Zero values mean "no filter" / server default limit.
type S3ListOptions struct {
	Bucket   string
	Prefix   string
	Category string
	Limit    int
}

// S3Download is the result of DownloadS3.
type S3Download struct {
	Data        []byte
	ContentType string
	Filename    string
	// SHA256 is the server-recorded digest ("" when unknown).
	SHA256 string
}

// ValidateS3Key applies the same object key rules as the server: relative
// "a/b/c" paths whose segments are non-empty, do not start with ".", and
// contain no "\", ":" or control characters.
func ValidateS3Key(key string) error {
	if key == "" || len(key) > MaxS3KeyLength {
		return errors.New("pbclient: invalid S3 object key")
	}
	for _, r := range key {
		if r == '\\' || r == ':' || r < 0x20 || r == 0x7f {
			return errors.New("pbclient: invalid S3 object key")
		}
	}
	for _, seg := range strings.Split(key, "/") {
		if seg == "" || strings.HasPrefix(seg, ".") || len(seg) > 255 || strings.TrimSpace(seg) != seg {
			return errors.New("pbclient: invalid S3 object key")
		}
	}
	return nil
}

func validateBucket(bucket string) error {
	if bucket != "" && !s3BucketRe.MatchString(bucket) {
		return fmt.Errorf("pbclient: invalid bucket name %q", bucket)
	}
	return nil
}

func validS3Category(c string) bool {
	switch c {
	case "", S3CategoryJournal, S3CategoryReport, S3CategoryManagedFile, S3CategoryAttachment, S3CategoryOther:
		return true
	}
	return false
}

// UploadS3 stores data at (bucket, key) through the authenticated S3 bridge.
// Re-uploading the same key overwrites it atomically, so the call is retried
// on transient failures.
func (c *Client) UploadS3(ctx context.Context, req S3UploadRequest) (S3Object, error) {
	var out S3Object
	if err := validateBucket(req.Bucket); err != nil {
		return out, err
	}
	if err := ValidateS3Key(req.Key); err != nil {
		return out, err
	}
	if !validS3Category(req.Category) {
		return out, fmt.Errorf("pbclient: invalid S3 category %q", req.Category)
	}
	if req.EntityUID != "" && !idLikeRe.MatchString(req.EntityUID) {
		return out, errors.New("pbclient: invalid entity uid")
	}
	if len(req.Data) > MaxS3UploadBytes {
		return out, fmt.Errorf("pbclient: object is %d bytes (max %d)", len(req.Data), MaxS3UploadBytes)
	}
	sha, err := normalizeSHA(req.SHA256)
	if err != nil {
		return out, err
	}

	filename := safeUploadName(req.Filename, safeUploadName(req.Key, "object.bin"))
	fields := [][2]string{{"key", req.Key}}
	if req.Bucket != "" {
		fields = append(fields, [2]string{"bucket", req.Bucket})
	}
	if req.Category != "" {
		fields = append(fields, [2]string{"category", req.Category})
	}
	if req.EntityUID != "" {
		fields = append(fields, [2]string{"entityUid", req.EntityUID})
	}
	fields = append(fields, [2]string{"filename", filename})
	if ct := strings.TrimSpace(req.ContentType); ct != "" {
		fields = append(fields, [2]string{"contentType", ct})
	}
	if sha != "" {
		fields = append(fields, [2]string{"sha256", sha})
	}

	body, ctype, err := buildMultipart(fields, "file", filename, req.Data)
	if err != nil {
		return out, fmt.Errorf("pbclient: build multipart: %w", err)
	}
	const path = "/api/shw/s3/upload"
	resp, err := c.do(ctx, request{method: http.MethodPost, path: path, body: body, contentType: ctype, auth: true, retry: true})
	if err != nil {
		return out, err
	}
	err = decodeJSON(resp, &out, http.MethodPost, path)
	return out, err
}

// ListS3 lists the caller's indexed objects, newest first.
func (c *Client) ListS3(ctx context.Context, opts S3ListOptions) ([]S3Object, error) {
	if err := validateBucket(opts.Bucket); err != nil {
		return nil, err
	}
	if !validS3Category(opts.Category) {
		return nil, fmt.Errorf("pbclient: invalid S3 category %q", opts.Category)
	}
	q := url.Values{}
	if opts.Bucket != "" {
		q.Set("bucket", opts.Bucket)
	}
	if opts.Prefix != "" {
		q.Set("prefix", opts.Prefix)
	}
	if opts.Category != "" {
		q.Set("category", opts.Category)
	}
	if opts.Limit > 0 {
		q.Set("limit", strconv.Itoa(min(opts.Limit, MaxS3ListLimit)))
	}
	var out struct {
		Items []S3Object `json:"items"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/shw/s3/list", q, nil, &out, true, true); err != nil {
		return nil, err
	}
	if out.Items == nil {
		out.Items = []S3Object{}
	}
	return out.Items, nil
}

// DownloadS3 downloads an object the caller owns. bucket "" uses the server default.
func (c *Client) DownloadS3(ctx context.Context, bucket, key string) (S3Download, error) {
	var out S3Download
	if err := validateBucket(bucket); err != nil {
		return out, err
	}
	if err := ValidateS3Key(key); err != nil {
		return out, err
	}
	q := url.Values{}
	if bucket != "" {
		q.Set("bucket", bucket)
	}
	q.Set("key", key)
	const path = "/api/shw/s3/download"
	resp, err := c.do(ctx, request{method: http.MethodGet, path: path, query: q, auth: true, retry: true, accept: "*/*"})
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxS3UploadBytes+1))
	if err != nil {
		return out, fmt.Errorf("pbclient: download %s: %w", path, err)
	}
	if len(data) > MaxS3UploadBytes {
		return out, fmt.Errorf("pbclient: download %s exceeds %d bytes", path, MaxS3UploadBytes)
	}
	out.Data = data
	out.ContentType = resp.Header.Get("Content-Type")
	out.SHA256 = strings.ToLower(strings.TrimSpace(resp.Header.Get("X-SHW-SHA256")))
	if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil {
		out.Filename = params["filename"]
	}
	return out, nil
}
