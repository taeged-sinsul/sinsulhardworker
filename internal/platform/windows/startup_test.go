package windows

import (
	"errors"
	"testing"

	"sinsulhardworker/internal/domain"
)

// fakeStartup keeps the app-owned Run value in memory.
type fakeStartup struct {
	allowed bool
	writes  int
	exe     string
	value   string
	err     error
}

func (f *fakeStartup) Approved() (bool, error) { return f.allowed, nil }
func (f *fakeStartup) SetEnabled(enabled bool) error {
	f.writes++
	f.value = ""
	if enabled {
		f.value = StartupCommand(f.exe)
	}
	return nil
}
func (f *fakeStartup) Command() (string, string, error) { return f.value, f.exe, f.err }

const testExe = `C:\Users\테스트\AppData\Local\Programs\SinsulHardWorker\SinsulHardWorker.exe`

func TestStartupDefaultsWriteNothing(t *testing.T) {
	for _, allow := range []bool{true, false} {
		s := domain.Defaults()
		f := &fakeStartup{allowed: allow, exe: testExe}
		for range 2 {
			if err := InitializeStartup(&s, f); err != nil {
				t.Fatal(err)
			}
			if err := NormalizeStartup(s, f); err != nil {
				t.Fatal(err)
			}
		}
		if !s.StartupInitialized || s.StartWithWindows || f.writes != 0 || f.value != "" {
			t.Fatal(s, f)
		}
	}
}

func TestStartupOnce(t *testing.T) {
	for _, allow := range []bool{true, false} {
		s := domain.Defaults()
		// Settings saved by an older build that enabled startup by default.
		s.StartWithWindows = true
		f := &fakeStartup{allowed: allow, exe: testExe}
		for range 2 {
			if err := InitializeStartup(&s, f); err != nil {
				t.Fatal(err)
			}
		}
		if !s.StartupInitialized || s.StartWithWindows != allow || f.writes > 1 || (f.writes == 1) != allow {
			t.Fatal(s, f)
		}
		if allow && f.value != StartupCommand(testExe) {
			t.Fatal(f.value)
		}
		if err := s.ApplyStartup(f, false); err != nil {
			t.Fatal(err)
		}
		n := f.writes
		if err := InitializeStartup(&s, f); err != nil || f.writes != n || s.StartWithWindows || f.value != "" {
			t.Fatal(err, s)
		}
	}
	if approved(nil) || approved([]byte{3, 0, 0, 0}) || !approved([]byte{2, 0, 0, 0}) {
		t.Fatal("approval state")
	}
}

func TestStartupCommand(t *testing.T) {
	if got := StartupCommand(testExe); got != `"`+testExe+`" --tray` {
		t.Fatal(got)
	}
	s := domain.Defaults()
	f := &fakeStartup{allowed: true, exe: testExe}
	if err := s.ApplyStartup(f, true); err != nil || f.value != `"`+testExe+`" --tray` || legacyCommand(f.value, testExe) {
		t.Fatal(err, f.value)
	}
}

func TestNormalizeLegacyStartup(t *testing.T) {
	enabled := domain.Defaults()
	enabled.StartWithWindows, enabled.StartupInitialized = true, true
	bare := `"` + testExe + `"`
	for _, tc := range []struct {
		name     string
		settings domain.AppSettings
		allowed  bool
		value    string
		want     string
	}{
		{"legacy bare command", enabled, true, bare, StartupCommand(testExe)},
		{"legacy other flag", enabled, true, bare + " --updated", StartupCommand(testExe)},
		{"legacy unquoted", enabled, true, testExe, StartupCommand(testExe)},
		{"legacy case", enabled, true, `"` + `c:\users\테스트\appdata\local\programs\sinsulhardworker\sinsulhardworker.exe"`, StartupCommand(testExe)},
		{"already tray", enabled, true, StartupCommand(testExe), StartupCommand(testExe)},
		{"missing", enabled, true, "", ""},
		{"disabled in Startup Apps", enabled, false, bare, bare},
		{"other executable", enabled, true, `"C:\Other\SinsulHardWorker.exe"`, `"C:\Other\SinsulHardWorker.exe"`},
		{"broken quote", enabled, true, `"` + testExe, `"` + testExe},
		{"startup off", domain.AppSettings{StartupInitialized: true}, true, bare, bare},
		{"not initialized", domain.AppSettings{StartWithWindows: true}, true, bare, bare},
	} {
		f := &fakeStartup{allowed: tc.allowed, exe: testExe, value: tc.value}
		if err := NormalizeStartup(tc.settings, f); err != nil {
			t.Fatal(tc.name, err)
		}
		if f.value != tc.want || (f.writes == 1) != (tc.value != tc.want) || f.writes > 1 {
			t.Errorf("%s: value %q, %d writes", tc.name, f.value, f.writes)
		}
	}
	f := &fakeStartup{allowed: true, exe: testExe, value: bare, err: errors.New("registry")}
	if err := NormalizeStartup(enabled, f); err == nil || f.writes != 0 {
		t.Fatal("read error", err, f.writes)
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
