package windows

import (
	"testing"

	"sinsulhardworker/internal/domain"
)

type fakeStartup struct {
	allowed bool
	writes  int
}

func (f *fakeStartup) Approved() (bool, error) { return f.allowed, nil }
func (f *fakeStartup) SetEnabled(bool) error   { f.writes++; return nil }
func TestStartupOnce(t *testing.T) {
	for _, allow := range []bool{true, false} {
		s := domain.Defaults()
		f := &fakeStartup{allowed: allow}
		for range 2 {
			if err := InitializeStartup(&s, f); err != nil {
				t.Fatal(err)
			}
		}
		if !s.StartupInitialized || s.StartWithWindows != allow || f.writes > 1 || (f.writes == 1) != allow {
			t.Fatal(s, f)
		}
		if err := s.ApplyStartup(f, false); err != nil {
			t.Fatal(err)
		}
		n := f.writes
		if err := InitializeStartup(&s, f); err != nil || f.writes != n || s.StartWithWindows {
			t.Fatal(err, s)
		}
	}
	if approved(nil) || approved([]byte{3, 0, 0, 0}) || !approved([]byte{2, 0, 0, 0}) {
		t.Fatal("approval state")
	}
}

func TestClamp(t *testing.T) {
	for _, v := range [][4]int32{{200, 300, -100, 0}, {-250, -150, -200, -100}, {-300, 1, -200, 0}, {-140, -80, -140, -80}} {
		a, b := clampAxis(v[0], v[1], -200, 0)
		if a != v[2] || b != v[3] {
			t.Fatal(v, a, b)
		}
	}
}
