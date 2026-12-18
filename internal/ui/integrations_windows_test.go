package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/remote/pbclient"
)

func TestAttachmentNames(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"../outside", `..\outside`, `C:\outside`, "doc:stream", "NUL.txt", "doc.", "doc "} {
		payload, err := json.Marshal(pbclient.WatcherMatchPayload{S3Keys: []pbclient.WatcherS3Archive{{Key: "key", Filename: name}}})
		check(t, err)
		sig := domain.Signal{AttachmentKeys: []string{"key"}, PayloadJSON: string(payload)}
		// Reject remote paths before contacting the download service.
		if err := (&page{}).saveAttachments(t.Context(), sig, "bucket", dir); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
	path := filepath.Join(dir, "문서.txt")
	check(t, os.WriteFile(path, []byte("original"), 0600))
	out, err := createNew(path)
	check(t, err)
	check(t, out.Close())
	b, err := os.ReadFile(path)
	check(t, err)
	if string(b) != "original" || out.Name() != filepath.Join(dir, "문서_2.txt") {
		t.Fatal("attachment collision", out.Name(), string(b))
	}
}
