//go:build darwin

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// withNotifiedPath redirects notified.json reads and writes into a
// per-test temp directory. The returned path is where the production
// code will read from and write to for the duration of the test. The
// override is restored on cleanup so tests stay independent.
func withNotifiedPath(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "notified.json")
	prev := notifiedStatePathOverride
	notifiedStatePathOverride = p
	t.Cleanup(func() { notifiedStatePathOverride = prev })
	return p
}

// --- round-trip ---

func TestSaveLoad_RoundTrip(t *testing.T) {
	withNotifiedPath(t)

	want := &notifiedState{
		Version: notifiedStateVersion,
		Entries: []notifiedEntry{
			{ExternalID: "abc", MeetingStartUnix: 1779555600},
			{ExternalID: "def", MeetingStartUnix: 1779559200},
			{ExternalID: "ghi", MeetingStartUnix: 1779562800},
		},
	}

	if err := saveNotifiedState(want); err != nil {
		t.Fatalf("saveNotifiedState: %v", err)
	}

	got, err := loadNotifiedState()
	if err != nil {
		t.Fatalf("loadNotifiedState: %v", err)
	}

	if !reflect.DeepEqual(got, want) {
		t.Errorf("round-trip mismatch:\n got %#v\nwant %#v", got, want)
	}
	if got.Version != notifiedStateVersion {
		t.Errorf("Version after round-trip = %d, want %d", got.Version, notifiedStateVersion)
	}
}

func TestSaveNotifiedState_FilePermIsOwnerOnly(t *testing.T) {
	p := withNotifiedPath(t)

	s := &notifiedState{
		Version: notifiedStateVersion,
		Entries: []notifiedEntry{{ExternalID: "x", MeetingStartUnix: 1}},
	}
	if err := saveNotifiedState(s); err != nil {
		t.Fatalf("saveNotifiedState: %v", err)
	}

	info, err := os.Stat(p)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("notified.json mode = %v, want 0o600", got)
	}
}

func TestSaveNotifiedState_NoTempFilesLeftOnSuccess(t *testing.T) {
	p := withNotifiedPath(t)
	dir := filepath.Dir(p)

	s := &notifiedState{
		Version: notifiedStateVersion,
		Entries: []notifiedEntry{{ExternalID: "x", MeetingStartUnix: 1}},
	}
	if err := saveNotifiedState(s); err != nil {
		t.Fatalf("saveNotifiedState: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("leftover temp file after successful save: %s", e.Name())
		}
	}
}

// --- atomic write ---

// TestSaveNotifiedState_AtomicWrite_RenameFailure simulates a failure
// between the tmp-file write and the final rename: we put a directory
// at the destination path so os.Rename(file, dir) returns EISDIR. The
// contract is that the existing on-disk state at that path is
// untouched and no .tmp files are left behind.
func TestSaveNotifiedState_AtomicWrite_RenameFailure(t *testing.T) {
	p := withNotifiedPath(t)
	dir := filepath.Dir(p)

	// Place a directory exactly where notified.json would live. The
	// CreateTemp + Write + Close + Chmod steps succeed (the parent
	// dir is writable), but Rename onto an existing directory fails.
	if err := os.Mkdir(p, 0o700); err != nil {
		t.Fatalf("seed dir at destination path: %v", err)
	}
	// Drop a sentinel file inside so we can confirm the directory is
	// not silently replaced.
	sentinel := filepath.Join(p, "sentinel")
	if err := os.WriteFile(sentinel, []byte("UNTOUCHED"), 0o600); err != nil {
		t.Fatalf("write sentinel: %v", err)
	}

	next := &notifiedState{
		Version: notifiedStateVersion,
		Entries: []notifiedEntry{{ExternalID: "WOULD_REPLACE", MeetingStartUnix: 99999}},
	}
	if err := saveNotifiedState(next); err == nil {
		t.Fatal("saveNotifiedState should fail when destination is a directory")
	}

	// The existing thing at p must still be a directory with our
	// sentinel intact. The atomic-write contract was honoured.
	info, err := os.Stat(p)
	if err != nil {
		t.Fatalf("stat destination after failed save: %v", err)
	}
	if !info.IsDir() {
		t.Errorf("destination at %s is no longer a directory after failed save", p)
	}
	got, err := os.ReadFile(sentinel)
	if err != nil {
		t.Fatalf("read sentinel after failed save: %v", err)
	}
	if string(got) != "UNTOUCHED" {
		t.Errorf("sentinel content = %q, want UNTOUCHED (directory was modified)", got)
	}

	// And no .tmp files leaked into the parent directory: the
	// deferred cleanup in saveNotifiedState should have removed them.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir parent: %v", err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("leftover temp file after failed save: %s", e.Name())
		}
	}
}

// --- prune ---

func TestNotifiedState_Prune_DropsOnlyEntriesOlderThanOneHour(t *testing.T) {
	now := time.Date(2026, 5, 25, 12, 0, 0, 0, time.UTC)

	s := &notifiedState{
		Version: notifiedStateVersion,
		Entries: []notifiedEntry{
			{ExternalID: "two-hours-ago", MeetingStartUnix: now.Add(-2 * time.Hour).Unix()},
			{ExternalID: "exactly-one-hour-ago", MeetingStartUnix: now.Add(-time.Hour).Unix()},
			{ExternalID: "thirty-minutes-ago", MeetingStartUnix: now.Add(-30 * time.Minute).Unix()},
			{ExternalID: "five-minutes-ago", MeetingStartUnix: now.Add(-5 * time.Minute).Unix()},
			{ExternalID: "now", MeetingStartUnix: now.Unix()},
			{ExternalID: "in-one-hour", MeetingStartUnix: now.Add(time.Hour).Unix()},
		},
	}

	dropped := s.Prune(now)
	if dropped != 1 {
		t.Errorf("Prune returned %d, want 1", dropped)
	}

	// "two-hours-ago" should be the only one dropped. The 1h-old
	// entry sits exactly at the cutoff and the implementation uses a
	// strict `<` comparison, so it must be kept.
	wantIDs := []string{
		"exactly-one-hour-ago",
		"thirty-minutes-ago",
		"five-minutes-ago",
		"now",
		"in-one-hour",
	}
	gotIDs := make([]string, 0, len(s.Entries))
	for _, e := range s.Entries {
		gotIDs = append(gotIDs, e.ExternalID)
	}
	if !reflect.DeepEqual(gotIDs, wantIDs) {
		t.Errorf("kept entries = %v, want %v", gotIDs, wantIDs)
	}
}

func TestNotifiedState_Prune_NilOrEmptyIsNoOp(t *testing.T) {
	if got := (*notifiedState)(nil).Prune(time.Now()); got != 0 {
		t.Errorf("Prune on nil = %d, want 0", got)
	}

	s := &notifiedState{Version: notifiedStateVersion}
	if got := s.Prune(time.Now()); got != 0 {
		t.Errorf("Prune on empty = %d, want 0", got)
	}
	if s.Entries != nil && len(s.Entries) != 0 {
		t.Errorf("empty Entries should remain empty, got %v", s.Entries)
	}
}

// --- corrupt-file handling ---

func TestLoadNotifiedState_CorruptFileReturnsEmptyStateNoError(t *testing.T) {
	p := withNotifiedPath(t)

	if err := os.WriteFile(p, []byte("this is not { valid json"), 0o600); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}

	got, err := loadNotifiedState()
	if err != nil {
		t.Errorf("loadNotifiedState should swallow parse errors, got: %v", err)
	}
	if got == nil {
		t.Fatal("loadNotifiedState returned nil state")
	}
	if got.Version != notifiedStateVersion {
		t.Errorf("Version = %d, want %d (current writer version)", got.Version, notifiedStateVersion)
	}
	if len(got.Entries) != 0 {
		t.Errorf("Entries = %v, want empty", got.Entries)
	}
}

func TestLoadNotifiedState_MissingFileReturnsEmptyStateNoError(t *testing.T) {
	withNotifiedPath(t) // path does not exist on disk yet

	got, err := loadNotifiedState()
	if err != nil {
		t.Errorf("loadNotifiedState on missing file: %v", err)
	}
	if got == nil {
		t.Fatal("loadNotifiedState returned nil state")
	}
	if got.Version != notifiedStateVersion {
		t.Errorf("Version = %d, want %d", got.Version, notifiedStateVersion)
	}
	if len(got.Entries) != 0 {
		t.Errorf("Entries = %v, want empty", got.Entries)
	}
}

// LoadNotifiedState defaults Version to notifiedStateVersion when the
// on-disk file omits the field (or stores a zero). This protects
// readers that skipped past v1 from confusing a missing field with a
// brand-new state.
func TestLoadNotifiedState_DefaultsVersionWhenZero(t *testing.T) {
	p := withNotifiedPath(t)

	// Hand-craft a JSON file with no version field.
	raw, _ := json.Marshal(map[string]any{
		"entries": []notifiedEntry{{ExternalID: "x", MeetingStartUnix: 42}},
	})
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatalf("write versionless file: %v", err)
	}

	got, err := loadNotifiedState()
	if err != nil {
		t.Fatalf("loadNotifiedState: %v", err)
	}
	if got.Version != notifiedStateVersion {
		t.Errorf("Version = %d, want %d (defaulted)", got.Version, notifiedStateVersion)
	}
	if len(got.Entries) != 1 || got.Entries[0].ExternalID != "x" {
		t.Errorf("Entries = %v, want one entry id=x", got.Entries)
	}
}

// --- Has / Mark ---

func TestNotifiedState_HasAndMark(t *testing.T) {
	s := &notifiedState{Version: notifiedStateVersion}

	if s.Has("alpha") {
		t.Errorf("fresh state should not contain alpha")
	}

	start := time.Date(2026, 5, 25, 9, 30, 0, 0, time.UTC)
	s.Mark("alpha", start)

	if !s.Has("alpha") {
		t.Errorf("Has(alpha) after Mark = false, want true")
	}
	if len(s.Entries) != 1 || s.Entries[0].MeetingStartUnix != start.Unix() {
		t.Errorf("first Mark produced unexpected entries: %+v", s.Entries)
	}

	// Re-marking the same id with a new start time updates in place
	// rather than appending a duplicate.
	newStart := start.Add(15 * time.Minute)
	s.Mark("alpha", newStart)
	if len(s.Entries) != 1 {
		t.Errorf("re-Mark added a duplicate, len=%d", len(s.Entries))
	}
	if s.Entries[0].MeetingStartUnix != newStart.Unix() {
		t.Errorf("MeetingStartUnix after re-Mark = %d, want %d",
			s.Entries[0].MeetingStartUnix, newStart.Unix())
	}

	// Marking a different id appends.
	s.Mark("beta", start)
	if len(s.Entries) != 2 {
		t.Errorf("Mark(beta) should append, len=%d", len(s.Entries))
	}
}

func TestNotifiedState_HasOnNilStateIsFalse(t *testing.T) {
	if (*notifiedState)(nil).Has("x") {
		t.Errorf("Has on nil state should be false")
	}
}

// --- save/load via the public API preserves entries through rename ---

// Sanity check: after a save followed by a load, the JSON on disk
// contains the version field and one entry per Mark call. This guards
// against silent encoder regressions.
func TestSaveNotifiedState_OnDiskJSONShape(t *testing.T) {
	p := withNotifiedPath(t)

	s := &notifiedState{}
	s.Mark("evt-1", time.Unix(1700000000, 0))
	s.Mark("evt-2", time.Unix(1700003600, 0))

	if err := saveNotifiedState(s); err != nil {
		t.Fatalf("saveNotifiedState: %v", err)
	}

	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read file: %v", err)
	}
	var decoded notifiedState
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode written file: %v", err)
	}
	if decoded.Version != notifiedStateVersion {
		t.Errorf("on-disk version = %d, want %d", decoded.Version, notifiedStateVersion)
	}
	if len(decoded.Entries) != 2 {
		t.Errorf("on-disk entries = %d, want 2", len(decoded.Entries))
	}
}
