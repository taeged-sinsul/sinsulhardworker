package pbclient

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
)

// ListSnapshots reads the signed-in user's retained backups without bootstrapping
// a device or touching the sync cursor.
func (c *Client) ListSnapshots(ctx context.Context) ([]SnapshotMeta, error) {
	owner := c.UserID()
	if owner == "" {
		return nil, ErrNotAuthenticated
	}
	var rows []SnapshotMeta
	for page := 1; ; page++ {
		var result struct {
			Items []struct {
				recordFileJSON
				Owner string `json:"owner"`
			} `json:"items"`
			TotalPages int `json:"totalPages"`
		}
		q := url.Values{
			"filter":  {"owner = " + filterQuote(owner)},
			"sort":    {"-created_at,-id"},
			"page":    {strconv.Itoa(page)},
			"perPage": {"100"},
		}
		if err := c.doJSON(ctx, http.MethodGet, "/api/collections/"+CollectionDeviceSnapshots+"/records", q, nil, &result, true, true); err != nil {
			return nil, err
		}
		for _, r := range result.Items {
			if r.Owner != owner {
				continue
			}
			rows = append(rows, SnapshotMeta{
				ID: r.ID, Collection: CollectionDeviceSnapshots, DeviceID: r.DeviceID,
				File: r.File, SHA256: r.SHA256, SizeBytes: r.SizeBytes, CreatedAt: pbTimeToRFC3339(r.CreatedAt),
			})
		}
		if page >= result.TotalPages || len(result.Items) == 0 {
			return rows, nil
		}
	}
}
