package pbclient

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// MaxDownloadBytes caps DownloadProtectedFile (largest protected field is 50 MiB).
const MaxDownloadBytes = 64 << 20

var sha256HexRe = regexp.MustCompile(`^[a-f0-9]{64}$`)

// recordFileJSON is the generic record shape returned by the records CRUD API.
type recordFileJSON struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	SHA256     string `json:"sha256"`
	File       string `json:"file"`
	DeviceID   string `json:"device_id"`
	SizeBytes  int64  `json:"size_bytes"`
	CreatedAt  string `json:"created_at"`
	UpdatedAt  string `json:"updated_at"`
	Collection string `json:"collectionName"`
}

type listResult struct {
	Items []recordFileJSON `json:"items"`
}

// filterQuote quotes a value for a PocketBase filter expression.
func filterQuote(v string) string {
	v = strings.ReplaceAll(v, `\`, `\\`)
	v = strings.ReplaceAll(v, `'`, `\'`)
	return "'" + v + "'"
}

func normalizeSHA(sha string) (string, error) {
	sha = strings.ToLower(strings.TrimSpace(sha))
	if sha != "" && !sha256HexRe.MatchString(sha) {
		return "", errors.New("pbclient: sha256 must be 64 lowercase hex chars")
	}
	return sha, nil
}

func safeUploadName(filename, fallback string) string {
	name := strings.TrimSpace(filepath.Base(strings.ReplaceAll(filename, `\`, "/")))
	if name == "" || name == "." || name == "/" {
		name = fallback
	}
	return name
}

func buildMultipart(fields [][2]string, fileField, filename string, data []byte) ([]byte, string, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, f := range fields {
		if err := w.WriteField(f[0], f[1]); err != nil {
			return nil, "", err
		}
	}
	part, err := w.CreateFormFile(fileField, filename)
	if err != nil {
		return nil, "", err
	}
	if _, err := part.Write(data); err != nil {
		return nil, "", err
	}
	if err := w.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), w.FormDataContentType(), nil
}

// UploadTemplate upserts a shw_templates record (unique per owner+kind+name)
// with the template bytes stored in its protected "file" field.
func (c *Client) UploadTemplate(ctx context.Context, kind, name, sha256Hex, filename string, data []byte) (TemplateMeta, error) {
	var out TemplateMeta
	if kind != TemplateKindPersonalMarkdown && kind != TemplateKindCompanyXLSX {
		return out, fmt.Errorf("pbclient: invalid template kind %q", kind)
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return out, errors.New("pbclient: template name is required")
	}
	if len(data) == 0 {
		return out, errors.New("pbclient: template data is empty")
	}
	sha, err := normalizeSHA(sha256Hex)
	if err != nil {
		return out, err
	}
	owner := c.UserID()
	if owner == "" {
		return out, ErrNotAuthenticated
	}

	base := "/api/collections/" + CollectionTemplates + "/records"

	// 1) look up an existing record (owner rules restrict the list anyway)
	q := url.Values{}
	q.Set("filter", "owner = "+filterQuote(owner)+" && kind = "+filterQuote(kind)+" && name = "+filterQuote(name))
	q.Set("perPage", "1")
	q.Set("skipTotal", "1")
	q.Set("fields", "id")
	var existing listResult
	if err := c.doJSON(ctx, http.MethodGet, base, q, nil, &existing, true, true); err != nil {
		return out, err
	}

	fields := [][2]string{{"kind", kind}, {"name", name}, {"sha256", sha}}
	method, path := http.MethodPost, base
	if len(existing.Items) > 0 && existing.Items[0].ID != "" {
		method, path = http.MethodPatch, base+"/"+url.PathEscape(existing.Items[0].ID)
	} else {
		fields = append([][2]string{{"owner", owner}}, fields...)
	}

	body, ctype, err := buildMultipart(fields, "file", safeUploadName(filename, "template.bin"), data)
	if err != nil {
		return out, fmt.Errorf("pbclient: build multipart: %w", err)
	}
	// Uploads are not auto-retried: a gateway timeout may hide a committed write.
	resp, err := c.do(ctx, request{method: method, path: path, body: body, contentType: ctype, auth: true})
	if err != nil {
		return out, err
	}
	var rec recordFileJSON
	if err := decodeJSON(resp, &rec, method, path); err != nil {
		return out, err
	}
	return TemplateMeta{
		ID:         rec.ID,
		Collection: CollectionTemplates,
		Kind:       rec.Kind,
		Name:       rec.Name,
		SHA256:     rec.SHA256,
		File:       rec.File,
		UpdatedAt:  pbTimeToRFC3339(rec.UpdatedAt),
	}, nil
}

// UploadDBSnapshot uploads a SQLite snapshot into shw_device_snapshots
// (the server keeps only the newest N per device).
func (c *Client) UploadDBSnapshot(ctx context.Context, deviceID, sha256Hex, filename string, data []byte) (SnapshotMeta, error) {
	var out SnapshotMeta
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return out, errors.New("pbclient: device id is required")
	}
	if len(data) == 0 {
		return out, errors.New("pbclient: snapshot data is empty")
	}
	sha, err := normalizeSHA(sha256Hex)
	if err != nil {
		return out, err
	}
	owner := c.UserID()
	if owner == "" {
		return out, ErrNotAuthenticated
	}

	fields := [][2]string{
		{"owner", owner},
		{"device_id", deviceID},
		{"sha256", sha},
		{"size_bytes", strconv.Itoa(len(data))},
	}
	body, ctype, err := buildMultipart(fields, "file", safeUploadName(filename, "snapshot.db"), data)
	if err != nil {
		return out, fmt.Errorf("pbclient: build multipart: %w", err)
	}
	path := "/api/collections/" + CollectionDeviceSnapshots + "/records"
	resp, err := c.do(ctx, request{method: http.MethodPost, path: path, body: body, contentType: ctype, auth: true})
	if err != nil {
		return out, err
	}
	var rec recordFileJSON
	if err := decodeJSON(resp, &rec, http.MethodPost, path); err != nil {
		return out, err
	}
	return SnapshotMeta{
		ID:         rec.ID,
		Collection: CollectionDeviceSnapshots,
		DeviceID:   rec.DeviceID,
		SHA256:     rec.SHA256,
		SizeBytes:  rec.SizeBytes,
		File:       rec.File,
		CreatedAt:  pbTimeToRFC3339(rec.CreatedAt),
	}, nil
}

// FileToken requests a short-lived protected-file token (POST /api/files/token).
func (c *Client) FileToken(ctx context.Context) (string, error) {
	var out struct {
		Token string `json:"token"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/files/token", nil, nil, &out, true, true); err != nil {
		return "", err
	}
	if out.Token == "" {
		return "", errors.New("pbclient: empty file token")
	}
	return out.Token, nil
}

// DownloadProtectedFile downloads a protected file using a fresh file token.
func (c *Client) DownloadProtectedFile(ctx context.Context, collection, recordID, filename string) ([]byte, error) {
	if collection == "" || recordID == "" || filename == "" {
		return nil, errors.New("pbclient: collection, record id and filename are required")
	}
	fileToken, err := c.FileToken(ctx)
	if err != nil {
		return nil, err
	}
	path := "/api/files/" + url.PathEscape(collection) + "/" + url.PathEscape(recordID) + "/" + url.PathEscape(filename)
	q := url.Values{}
	q.Set("token", fileToken)
	resp, err := c.do(ctx, request{method: http.MethodGet, path: path, query: q, retry: true, accept: "*/*"})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxDownloadBytes+1))
	if err != nil {
		return nil, fmt.Errorf("pbclient: download %s: %w", path, err)
	}
	if len(data) > MaxDownloadBytes {
		return nil, fmt.Errorf("pbclient: download %s exceeds %d bytes", path, MaxDownloadBytes)
	}
	return data, nil
}

// pbTimeToRFC3339 converts "2006-01-02 15:04:05.000Z" to RFC3339 (other inputs pass through).
func pbTimeToRFC3339(s string) string {
	if len(s) > 10 && s[10] == ' ' {
		return s[:10] + "T" + s[11:]
	}
	return s
}
