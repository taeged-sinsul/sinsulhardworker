package windows

import (
	"encoding/binary"

	"sinsulhardworker/internal/domain"
)

type StartupAdapter interface {
	domain.Startup
	Approved() (bool, error)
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
