//go:build darwin

package sync

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPath_ReturnsExpectedLocation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	got, err := Path()
	if err != nil {
		t.Fatalf("Path() error: %v", err)
	}
	want := filepath.Join(home, ".config", "work-cal-sync", "config.json")
	if got != want {
		t.Errorf("Path() = %q, want %q", got, want)
	}
}

func TestLoad_ReturnsNilWhenFileMissing(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if cfg != nil {
		t.Errorf("Load() = %+v, want nil for missing file", cfg)
	}
}

func TestSaveLoad_RoundTrip(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	want := &Config{
		WorkCalendarID:    "cal-id-123",
		WorkCalendarName:  "Work",
		CalDAVServer:      "https://caldav.example.com",
		CalDAVUsername:    "user@example.com",
		CalDAVCalendarURL: "https://caldav.example.com/calendars/user/work/",
		DaysBack:          7,
		DaysForward:       30,
	}
	if err := Save(want); err != nil {
		t.Fatalf("Save() error: %v", err)
	}

	got, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if got == nil {
		t.Fatal("Load() returned nil after Save()")
	}
	if *got != *want {
		t.Errorf("round-trip mismatch:\n got = %+v\nwant = %+v", *got, *want)
	}
}

func TestSave_EnforcesPermissions(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	if err := Save(&Config{DaysBack: 1, DaysForward: 1}); err != nil {
		t.Fatalf("Save() error: %v", err)
	}

	p, err := Path()
	if err != nil {
		t.Fatalf("Path() error: %v", err)
	}

	dirInfo, err := os.Stat(filepath.Dir(p))
	if err != nil {
		t.Fatalf("stat dir: %v", err)
	}
	if got := dirInfo.Mode().Perm(); got != DirPerm {
		t.Errorf("dir perm = %o, want %o", got, DirPerm)
	}

	fileInfo, err := os.Stat(p)
	if err != nil {
		t.Fatalf("stat file: %v", err)
	}
	if got := fileInfo.Mode().Perm(); got != FilePerm {
		t.Errorf("file perm = %o, want %o", got, FilePerm)
	}
}

func TestSave_OverwritesExistingDirWithLooserPerms(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	// Pre-create the directory with overly-loose permissions to confirm
	// Save() tightens them via os.Chmod.
	dir := filepath.Join(home, ".config", "work-cal-sync")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := Save(&Config{DaysBack: 7, DaysForward: 30}); err != nil {
		t.Fatalf("Save() error: %v", err)
	}

	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat dir: %v", err)
	}
	if got := info.Mode().Perm(); got != DirPerm {
		t.Errorf("dir perm = %o, want %o", got, DirPerm)
	}
}
