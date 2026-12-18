package windows

import (
	"encoding/binary"
	"path/filepath"
	"strings"

	"sinsulhardworker/internal/domain"
)

type StartupAdapter interface {
	domain.Startup
	Approved() (bool, error)
}

// StartupCommand is the Run value for exe: login startup always launches
// hidden in the tray.
func StartupCommand(exe string) string { return `"` + exe + `" --tray` }

// StartupCommander also reads the app-owned Run value, empty when missing,
// and this executable's path.
type StartupCommander interface {
	StartupAdapter
	Command() (value, exe string, err error)
}

// NormalizeStartup rewrites a Run value written by older builds, which may
// open the window at login, so that it launches in the tray. It never creates
// a missing value, never touches one for another executable and never
// re-enables one that Windows Startup Apps disabled.
func NormalizeStartup(s domain.AppSettings, adapter StartupCommander) error {
	if !s.StartupInitialized || !s.StartWithWindows {
		return nil
	}
	value, exe, err := adapter.Command()
	if err != nil || !legacyCommand(value, exe) {
		return err
	}
	ok, err := adapter.Approved()
	if err != nil || !ok {
		return err
	}
	return adapter.SetEnabled(true)
}

// legacyCommand reports whether value runs exe without --tray.
func legacyCommand(value, exe string) bool {
	value = strings.TrimSpace(value)
	var path, args string
	if rest, ok := strings.CutPrefix(value, `"`); ok {
		path, args, ok = strings.Cut(rest, `"`)
		if !ok {
			return false
		}
	} else {
		path, args, _ = strings.Cut(value, " ")
	}
	if path == "" || exe == "" || !strings.EqualFold(filepath.Clean(path), filepath.Clean(exe)) {
		return false
	}
	for _, arg := range strings.Fields(args) {
		if strings.EqualFold(arg, "--tray") {
			return false
		}
	}
	return true
}

// InitializeStartup runs once. Persist the returned settings after success.
// Never undo a user's decision in Windows Startup Apps.
func InitializeStartup(s *domain.AppSettings, adapter StartupAdapter) error {
	if s.StartupInitialized {
		return nil
	}
	if !s.StartWithWindows {
		s.StartupInitialized = true
		return nil
	}
	ok, err := adapter.Approved()
	if err != nil {
		return err
	}
	if !ok {
		s.StartWithWindows = false
		s.StartupInitialized = true
		return nil
	}
	return s.ApplyStartup(adapter, true)
}

func approved(data []byte) bool {
	if len(data) < 4 {
		return false
	}
	state := binary.LittleEndian.Uint32(data)
	return state == 2 || state == 6
}

func clampAxis(start, end, low, high int32) (int32, int32) {
	size := int64(end) - int64(start)
	if size <= 0 || size >= int64(high)-int64(low) {
		return low, high
	}
	start = max(low, min(start, high-int32(size)))
	return start, start + int32(size)
}
