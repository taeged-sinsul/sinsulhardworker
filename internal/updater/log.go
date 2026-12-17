package updater

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const maxLogSize = 1 << 20

// Diagnostics are best effort and never block installation on a log error.
func (c Client) logf(format string, args ...any) {
	if c.LogPath == "" || os.MkdirAll(filepath.Dir(c.LogPath), 0700) != nil {
		return
	}
	line := fmt.Sprintf("%s %.1024s\n", time.Now().Format(time.RFC3339), fmt.Sprintf(format, args...))
	mode := os.O_APPEND
	if info, err := os.Lstat(c.LogPath); err == nil {
		if !info.Mode().IsRegular() {
			return
		}
		// Windows append-only handles cannot truncate an existing file.
		if info.Size()+int64(len(line)) > maxLogSize {
			mode = os.O_TRUNC
		}
	}
	f, err := os.OpenFile(c.LogPath, mode|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(line)
}

func (c Client) logResult(action string, err error) {
	switch {
	case err == nil:
		c.logf("%s succeeded", action)
	case errors.Is(err, context.Canceled):
		c.logf("%s canceled", action)
	case errors.Is(err, ErrVersion):
		c.logf("%s: %v", action, err)
	default:
		c.logf("%s failed: %v", action, err)
	}
}
