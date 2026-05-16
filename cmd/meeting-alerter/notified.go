//go:build darwin

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

// Persisted notification state for `watch`.
//
// The file lives at ~/.config/meeting-alerter/notified.json and tracks
// which meetings the watcher has already alerted on, keyed by the
// EventKit external id. Restarting the daemon with the file in place
// stops the watcher from re-firing alerts for meetings that are still
// inside the lookahead window. See REQ-6 in the spec for the contract.
//
// The schema is intentionally versioned so we can extend it later
// (snooze state, suppress-after timestamps, etc.) without breaking
// existing files. The current writer always emits Version 1.

const notifiedStateVersion = 1

// pruneCutoff is how far back into the past an entry is kept before
// Prune drops it. One hour matches the design's "don't grow unbounded"
// requirement while still tolerating a meeting that ran long.
const pruneCutoff = time.Hour

// notifiedStatePathOverride is set by tests to redirect reads and
// writes away from the user's real config directory. Production code
// leaves it empty so resolveNotifiedStatePath falls back to the
// per-user location under $HOME.
var notifiedStatePathOverride string

// notifiedState is the on-disk shape of notified.json. Entries is a
// list rather than a map so the JSON is stable in diff-friendly order
// and tests can compare snapshots without sorting.
type notifiedState struct {
	Version int              `json:"version"`
	Entries []notifiedEntry  `json:"entries"`
}

// notifiedEntry records that we have already posted a notification for
// the meeting identified by ExternalID, whose start instant is
// MeetingStartUnix (seconds since the epoch). Storing the start lets
// Prune drop entries whose meeting is well in the past without needing
// to consult EventKit again.
type notifiedEntry struct {
	ExternalID       string `json:"external_id"`
	MeetingStartUnix int64  `json:"meeting_start_unix"`
}

// resolveNotifiedStatePath returns the path notified.json should be
// read from and written to. Tests override the package-level variable
// to redirect the location; production reads $HOME.
func resolveNotifiedStatePath() (string, error) {
	if notifiedStatePathOverride != "" {
		return notifiedStatePathOverride, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".config", "meeting-alerter", "notified.json"), nil
}

// loadNotifiedState reads the persisted notification state. A missing
// file is not an error — the watcher simply starts with an empty
// state. A malformed file is also not fatal: we log a warning and
// start fresh, so the user's only loss is "every still-upcoming
// meeting alerts again". This is consistent with the design's "worst
// case on corruption: ignore the file and start fresh" guidance.
func loadNotifiedState() (*notifiedState, error) {
	p, err := resolveNotifiedStatePath()
	if err != nil {
		return nil, err
	}
	empty := &notifiedState{Version: notifiedStateVersion}

	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return empty, nil
		}
		return nil, fmt.Errorf("read notified state %s: %w", p, err)
	}
	var s notifiedState
	if err := json.Unmarshal(data, &s); err != nil {
		slog.Warn("notified state: parse failed; starting fresh",
			"path", p, "err", err)
		return empty, nil
	}
	if s.Version == 0 {
		s.Version = notifiedStateVersion
	}
	return &s, nil
}

// saveNotifiedState writes the state atomically: marshal indented,
// write to a sibling .tmp file, fsync-by-rename. The destination
// permissions are 0600 because the file lives under the user's config
// dir and only the owning user should read it. The directory is
// created with 0700 so Save works on a fresh machine.
func saveNotifiedState(s *notifiedState) error {
	if s == nil {
		return errors.New("save notified state: state is nil")
	}
	p, err := resolveNotifiedStatePath()
	if err != nil {
		return err
	}
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create notified state dir %s: %w", dir, err)
	}

	if s.Version == 0 {
		s.Version = notifiedStateVersion
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("encode notified state: %w", err)
	}

	tmp, err := os.CreateTemp(dir, "notified-*.json.tmp")
	if err != nil {
		return fmt.Errorf("create temp notified state: %w", err)
	}
	tmpPath := tmp.Name()
	// Best-effort cleanup if anything below fails before the rename.
	// After a successful rename the remove is a harmless no-op.
	defer func() { _ = os.Remove(tmpPath) }()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp notified state %s: %w", tmpPath, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp notified state %s: %w", tmpPath, err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return fmt.Errorf("chmod temp notified state %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, p); err != nil {
		return fmt.Errorf("rename temp notified state to %s: %w", p, err)
	}
	return nil
}

// Has reports whether the given external id has already been
// notified.
func (s *notifiedState) Has(id string) bool {
	if s == nil {
		return false
	}
	for _, e := range s.Entries {
		if e.ExternalID == id {
			return true
		}
	}
	return false
}

// Mark records that id has been notified, with the meeting starting
// at start. If id is already in the state, the start time is updated
// rather than duplicated — this matters when a meeting moves and gets
// re-notified inside the same watch lifetime.
func (s *notifiedState) Mark(id string, start time.Time) {
	if s == nil {
		return
	}
	startUnix := start.Unix()
	for i := range s.Entries {
		if s.Entries[i].ExternalID == id {
			s.Entries[i].MeetingStartUnix = startUnix
			return
		}
	}
	s.Entries = append(s.Entries, notifiedEntry{
		ExternalID:       id,
		MeetingStartUnix: startUnix,
	})
}

// Prune drops entries whose meeting started more than pruneCutoff (one
// hour) before now. Returns the number of entries that were removed
// so callers can log when the file shrinks. Prune is a no-op when the
// state is nil or empty.
func (s *notifiedState) Prune(now time.Time) int {
	if s == nil || len(s.Entries) == 0 {
		return 0
	}
	threshold := now.Add(-pruneCutoff).Unix()
	kept := s.Entries[:0]
	dropped := 0
	for _, e := range s.Entries {
		if e.MeetingStartUnix < threshold {
			dropped++
			continue
		}
		kept = append(kept, e)
	}
	s.Entries = kept
	return dropped
}
