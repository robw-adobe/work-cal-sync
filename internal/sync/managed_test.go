//go:build darwin

package sync

import (
	"bytes"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/djdead/work-cal-sync/pkg/eventkit"
)

// discardLogger returns a slog.Logger that throws away its output. Most of
// these tests don't care about log output and just want a non-nil logger
// to avoid spamming stderr.
func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// buildRawEvent is a small helper that produces a RawEvent from an
// eventkit.Event by routing through BuildVCalendar. Keeping the helper
// here means the tests exercise the same encoding path the sync engine
// will use in production.
func buildRawEvent(t *testing.T, ev eventkit.Event, uid, href, etag string) RawEvent {
	t.Helper()
	data, err := BuildVCalendar(ev, uid)
	if err != nil {
		t.Fatalf("BuildVCalendar: %v", err)
	}
	return RawEvent{Href: href, Data: data, ETag: etag}
}

// TestToManagedMap_KeysByWorkID confirms the happy path: several distinct
// events round-trip into a map keyed by their X-WORK-CAL-ID and each entry
// preserves the href, etag, UID, and modified timestamp.
func TestToManagedMap_KeysByWorkID(t *testing.T) {
	mod := time.Date(2024, 5, 15, 10, 0, 0, 0, time.UTC)
	events := []struct {
		extID, uid, href, etag string
	}{
		{"ek-1", "uid-1", "/cal/work/1.ics", "etag-1"},
		{"ek-2", "uid-2", "/cal/work/2.ics", "etag-2"},
		{"ek-3", "uid-3", "/cal/work/3.ics", "etag-3"},
	}

	raws := make([]RawEvent, 0, len(events))
	for _, e := range events {
		raws = append(raws, buildRawEvent(t, eventkit.Event{
			ExternalID:   e.extID,
			Title:        "Title " + e.extID,
			Start:        time.Date(2024, 5, 15, 9, 0, 0, 0, time.UTC),
			End:          time.Date(2024, 5, 15, 9, 30, 0, 0, time.UTC),
			LastModified: mod,
		}, e.uid, "", ""))
		raws[len(raws)-1].Href = e.href
		raws[len(raws)-1].ETag = e.etag
	}

	got, _ := ToManagedMap(raws, discardLogger())
	if len(got) != len(events) {
		t.Fatalf("len(map) = %d, want %d", len(got), len(events))
	}
	for _, e := range events {
		me, ok := got[e.extID]
		if !ok {
			t.Errorf("missing key %q", e.extID)
			continue
		}
		if me.Href != e.href {
			t.Errorf("%s: Href = %q, want %q", e.extID, me.Href, e.href)
		}
		if me.ETag != e.etag {
			t.Errorf("%s: ETag = %q, want %q", e.extID, me.ETag, e.etag)
		}
		if me.UID != e.uid {
			t.Errorf("%s: UID = %q, want %q", e.extID, me.UID, e.uid)
		}
		if me.WorkID != e.extID {
			t.Errorf("%s: WorkID = %q, want %q", e.extID, me.WorkID, e.extID)
		}
		if me.ModifiedUnix != mod.Unix() {
			t.Errorf("%s: ModifiedUnix = %d, want %d", e.extID, me.ModifiedUnix, mod.Unix())
		}
	}
}

// TestToManagedMap_SkipsEventsWithoutWorkID confirms that VCALENDARs we
// didn't author (no X-WORK-CAL-ID) are dropped from the map. Without this
// guard, the sync engine would treat foreign events as managed and delete
// them on the next pass.
func TestToManagedMap_SkipsEventsWithoutWorkID(t *testing.T) {
	const foreign = "BEGIN:VCALENDAR\r\n" +
		"VERSION:2.0\r\n" +
		"PRODID:-//someone-else//EN\r\n" +
		"BEGIN:VEVENT\r\n" +
		"UID:not-ours\r\n" +
		"DTSTAMP:20240515T120000Z\r\n" +
		"SUMMARY:User-created event\r\n" +
		"END:VEVENT\r\n" +
		"END:VCALENDAR\r\n"

	managed := buildRawEvent(t, eventkit.Event{
		ExternalID: "ek-managed",
		Title:      "Managed",
		Start:      time.Date(2024, 5, 15, 9, 0, 0, 0, time.UTC),
		End:        time.Date(2024, 5, 15, 9, 30, 0, 0, time.UTC),
	}, "uid-managed", "/cal/work/managed.ics", "etag-m")

	raws := []RawEvent{
		{Href: "/cal/work/foreign.ics", Data: []byte(foreign), ETag: "etag-f"},
		managed,
	}

	got, _ := ToManagedMap(raws, discardLogger())
	if len(got) != 1 {
		t.Fatalf("len(map) = %d, want 1 (foreign event should be skipped)", len(got))
	}
	if _, ok := got["ek-managed"]; !ok {
		t.Errorf("expected key ek-managed in map, got %v", got)
	}
}

// TestToManagedMap_DuplicateWorkIDLaterWins covers the duplicate-detection
// branch: two CalDAV resources with the same X-WORK-CAL-ID resolve to the
// one with the higher ModifiedUnix and the loser gets logged at info level.
func TestToManagedMap_DuplicateWorkIDLaterWins(t *testing.T) {
	const sharedID = "ek-dup"
	older := buildRawEvent(t, eventkit.Event{
		ExternalID:   sharedID,
		Title:        "Older",
		Start:        time.Date(2024, 5, 15, 9, 0, 0, 0, time.UTC),
		End:          time.Date(2024, 5, 15, 9, 30, 0, 0, time.UTC),
		LastModified: time.Date(2024, 5, 14, 8, 0, 0, 0, time.UTC),
	}, "uid-older", "/cal/work/older.ics", "etag-older")
	newer := buildRawEvent(t, eventkit.Event{
		ExternalID:   sharedID,
		Title:        "Newer",
		Start:        time.Date(2024, 5, 15, 9, 0, 0, 0, time.UTC),
		End:          time.Date(2024, 5, 15, 9, 30, 0, 0, time.UTC),
		LastModified: time.Date(2024, 5, 16, 8, 0, 0, 0, time.UTC),
	}, "uid-newer", "/cal/work/newer.ics", "etag-newer")

	// Capture log output so we can assert the duplicate message fires.
	var logBuf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))

	// Insert older first so we exercise the "candidate is newer than
	// existing" replacement branch.
	got, _ := ToManagedMap([]RawEvent{older, newer}, log)
	if len(got) != 1 {
		t.Fatalf("len(map) = %d, want 1", len(got))
	}
	winner, ok := got[sharedID]
	if !ok {
		t.Fatalf("missing key %q", sharedID)
	}
	if winner.Href != "/cal/work/newer.ics" {
		t.Errorf("winner.Href = %q, want /cal/work/newer.ics", winner.Href)
	}

	// Now flip the order; the existing-is-newer branch should also
	// produce the newer event and emit the same duplicate warning.
	logBuf.Reset()
	got, _ = ToManagedMap([]RawEvent{newer, older}, log)
	if winner, ok := got[sharedID]; !ok || winner.Href != "/cal/work/newer.ics" {
		t.Errorf("after flip, winner = %+v, want href /cal/work/newer.ics", winner)
	}

	if !strings.Contains(logBuf.String(), "duplicate managed events queued for deletion") {
		t.Errorf("expected duplicate summary in log, got:\n%s", logBuf.String())
	}
}

// TestToManagedMap_BadDataSkipped confirms unparseable bytes log a warning
// and are skipped without panicking. The well-formed entry following them
// must still appear in the resulting map.
func TestToManagedMap_BadDataSkipped(t *testing.T) {
	good := buildRawEvent(t, eventkit.Event{
		ExternalID: "ek-good",
		Title:      "Good",
		Start:      time.Date(2024, 5, 15, 9, 0, 0, 0, time.UTC),
		End:        time.Date(2024, 5, 15, 9, 30, 0, 0, time.UTC),
	}, "uid-good", "/cal/work/good.ics", "etag-good")

	bad := []RawEvent{
		{Href: "/cal/work/empty.ics", Data: []byte(""), ETag: "etag-empty"},
		{Href: "/cal/work/garbage.ics", Data: []byte("not a calendar"), ETag: "etag-garbage"},
		{Href: "/cal/work/truncated.ics", Data: []byte("BEGIN:VCALENDAR\r\n"), ETag: "etag-trunc"},
	}

	var logBuf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))

	raws := append([]RawEvent{}, bad...)
	raws = append(raws, good)

	got, _ := ToManagedMap(raws, log)
	if len(got) != 1 {
		t.Fatalf("len(map) = %d, want 1 (only the good event)", len(got))
	}
	if _, ok := got["ek-good"]; !ok {
		t.Errorf("expected key ek-good in map, got %v", got)
	}
	if !strings.Contains(logBuf.String(), "skipping unparseable CalDAV event") {
		t.Errorf("expected warning about unparseable event in log, got:\n%s", logBuf.String())
	}
}

// TestToManagedMap_NilLoggerUsesDefault confirms the nil-logger fallback
// works without panicking. The function should silently substitute
// slog.Default() rather than crash, since callers may pass nil for
// brevity in simple cases.
func TestToManagedMap_NilLoggerUsesDefault(t *testing.T) {
	good := buildRawEvent(t, eventkit.Event{
		ExternalID: "ek-x",
		Title:      "X",
		Start:      time.Date(2024, 5, 15, 9, 0, 0, 0, time.UTC),
		End:        time.Date(2024, 5, 15, 9, 30, 0, 0, time.UTC),
	}, "uid-x", "/cal/work/x.ics", "etag-x")

	got, _ := ToManagedMap([]RawEvent{good}, nil)
	if len(got) != 1 {
		t.Fatalf("len(map) = %d, want 1", len(got))
	}
	if _, ok := got["ek-x"]; !ok {
		t.Errorf("expected key ek-x in map")
	}
}

// TestToManagedMap_ReturnsDuplicates confirms the second return value
// surfaces the loser of each X-WORK-CAL-ID collision so the caller can
// queue them for deletion. Prior versions only logged about the
// duplicate without acting on it, leaving server-side cruft to
// accumulate across interrupted runs.
func TestToManagedMap_ReturnsDuplicates(t *testing.T) {
	const sharedID = "ek-dup-1"

	older := buildRawEvent(t, eventkit.Event{
		ExternalID:   sharedID,
		Title:        "older copy",
		LastModified: time.Unix(1000, 0),
		Start:        time.Date(2024, 5, 15, 9, 0, 0, 0, time.UTC),
		End:          time.Date(2024, 5, 15, 9, 30, 0, 0, time.UTC),
	}, "uid-older", "/cal/work/older.ics", "etag-older")
	newer := buildRawEvent(t, eventkit.Event{
		ExternalID:   sharedID,
		Title:        "newer copy",
		LastModified: time.Unix(2000, 0),
		Start:        time.Date(2024, 5, 15, 9, 0, 0, 0, time.UTC),
		End:          time.Date(2024, 5, 15, 9, 30, 0, 0, time.UTC),
	}, "uid-newer", "/cal/work/newer.ics", "etag-newer")

	got, dups := ToManagedMap([]RawEvent{older, newer}, discardLogger())
	if len(got) != 1 {
		t.Fatalf("len(map) = %d, want 1", len(got))
	}
	if len(dups) != 1 {
		t.Fatalf("len(dups) = %d, want 1", len(dups))
	}
	if dups[0].Href != "/cal/work/older.ics" {
		t.Errorf("dup href = %q, want /cal/work/older.ics", dups[0].Href)
	}
}
