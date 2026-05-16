//go:build darwin

package sync

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/djdead/work-cal-sync/pkg/eventkit"
	"github.com/emersion/go-ical"
)

// TestBuildVCalendarRoundTrip builds a VCALENDAR from a representative
// EventKit event and parses it back, asserting that the X- properties and
// UID survive the encode/decode cycle. This is the most important guarantee
// for the sync engine: the work ID and modified timestamp must be readable
// from CalDAV resources written by BuildVCalendar.
func TestBuildVCalendarRoundTrip(t *testing.T) {
	ev := eventkit.Event{
		ExternalID:   "ek-external-id-123",
		Title:        "Standup",
		Notes:        "Daily sync\nwith line break",
		Location:     "Zoom",
		Start:        time.Date(2024, 5, 15, 9, 0, 0, 0, time.UTC),
		End:          time.Date(2024, 5, 15, 9, 30, 0, 0, time.UTC),
		LastModified: time.Date(2024, 5, 14, 12, 0, 0, 0, time.UTC),
	}
	const wantUID = "uid-1234"

	data, err := BuildVCalendar(ev, wantUID)
	if err != nil {
		t.Fatalf("BuildVCalendar: %v", err)
	}

	gotID, gotMod, gotUID, err := ParseVCalendar(data)
	if err != nil {
		t.Fatalf("ParseVCalendar: %v", err)
	}
	if gotID != ev.ExternalID {
		t.Errorf("workID = %q, want %q", gotID, ev.ExternalID)
	}
	if gotMod != ev.LastModified.Unix() {
		t.Errorf("modifiedUnix = %d, want %d", gotMod, ev.LastModified.Unix())
	}
	if gotUID != wantUID {
		t.Errorf("uid = %q, want %q", gotUID, wantUID)
	}
}

// TestBuildVCalendarEmptyTitle confirms the Python "(No title)" fallback
// is preserved. The wizard and sync engine rely on this default so events
// without a subject still render usefully on the CalDAV side.
func TestBuildVCalendarEmptyTitle(t *testing.T) {
	ev := eventkit.Event{
		ExternalID: "id",
		Start:      time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC),
		End:        time.Date(2024, 1, 1, 13, 0, 0, 0, time.UTC),
	}
	data, err := BuildVCalendar(ev, "uid-empty")
	if err != nil {
		t.Fatalf("BuildVCalendar: %v", err)
	}
	if !bytes.Contains(data, []byte("SUMMARY:(No title)")) {
		t.Errorf("expected SUMMARY:(No title) in output, got:\n%s", data)
	}
}

// TestBuildVCalendarAllDay verifies that all-day events use DATE values
// (no time component). RFC 5545 §3.6.1 requires this for events that span
// whole days; without it, CalDAV clients render them at midnight UTC in
// the local time zone and they appear on the wrong day.
func TestBuildVCalendarAllDay(t *testing.T) {
	ev := eventkit.Event{
		ExternalID: "id-allday",
		Title:      "Conference",
		Start:      time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC),
		End:        time.Date(2024, 6, 3, 0, 0, 0, 0, time.UTC),
		AllDay:     true,
	}
	data, err := BuildVCalendar(ev, "uid-allday")
	if err != nil {
		t.Fatalf("BuildVCalendar: %v", err)
	}

	cal, err := ical.NewDecoder(bytes.NewReader(data)).Decode()
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	events := cal.Events()
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}
	dtstart := events[0].Props.Get(ical.PropDateTimeStart)
	if dtstart == nil {
		t.Fatal("missing DTSTART")
	}
	if dtstart.ValueType() != ical.ValueDate {
		t.Errorf("DTSTART value type = %q, want %q (all-day events must be DATE)",
			dtstart.ValueType(), ical.ValueDate)
	}
	// Sanity: DATE values are 8 chars (YYYYMMDD), with no "T".
	if strings.Contains(dtstart.Value, "T") {
		t.Errorf("DTSTART value %q contains a time component, want DATE only",
			dtstart.Value)
	}
}

// TestParseVCalendarBadInput confirms that obviously non-iCal bytes cause
// ParseVCalendar to return an error rather than silently returning zero
// values. Missing X- properties are not errors (covered separately), but
// undecodable input should be surfaced.
func TestParseVCalendarBadInput(t *testing.T) {
	cases := [][]byte{
		[]byte(""),
		[]byte("not a calendar at all"),
		[]byte("BEGIN:VCALENDAR\r\n"), // truncated, missing END
	}
	for i, data := range cases {
		if _, _, _, err := ParseVCalendar(data); err == nil {
			t.Errorf("case %d: ParseVCalendar succeeded on bad input %q, want error", i, data)
		}
	}
}

// TestParseVCalendarMissingProps verifies that missing X-WORK-CAL-ID and
// X-WORK-CAL-MODIFIED produce zero-valued returns instead of errors. The
// sync engine uses this behaviour to detect events on the CalDAV server
// that were not created by work-cal-sync (and should therefore be skipped).
func TestParseVCalendarMissingProps(t *testing.T) {
	const minimal = "BEGIN:VCALENDAR\r\n" +
		"VERSION:2.0\r\n" +
		"PRODID:-//test//EN\r\n" +
		"BEGIN:VEVENT\r\n" +
		"UID:only-uid\r\n" +
		"DTSTAMP:20240515T120000Z\r\n" +
		"END:VEVENT\r\n" +
		"END:VCALENDAR\r\n"

	id, mod, uid, err := ParseVCalendar([]byte(minimal))
	if err != nil {
		t.Fatalf("ParseVCalendar: %v", err)
	}
	if id != "" {
		t.Errorf("workID = %q, want empty", id)
	}
	if mod != 0 {
		t.Errorf("modifiedUnix = %d, want 0", mod)
	}
	if uid != "only-uid" {
		t.Errorf("uid = %q, want %q", uid, "only-uid")
	}
}

// TestBuildVCalendarZeroModified confirms the Python sentinel: a zero
// LastModified time renders as "0", not as a stringified large negative
// year-1 unix timestamp. This is what the Python implementation emits and
// what ParseVCalendar expects to round-trip cleanly.
func TestBuildVCalendarZeroModified(t *testing.T) {
	ev := eventkit.Event{
		ExternalID: "id",
		Title:      "Some event",
		Start:      time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC),
		End:        time.Date(2024, 1, 1, 13, 0, 0, 0, time.UTC),
	}
	data, err := BuildVCalendar(ev, "uid")
	if err != nil {
		t.Fatalf("BuildVCalendar: %v", err)
	}
	if !bytes.Contains(data, []byte("X-WORK-CAL-MODIFIED:0")) {
		t.Errorf("expected X-WORK-CAL-MODIFIED:0, got:\n%s", data)
	}
}

// TestBuildVCalendar_MultilineNotes covers the regression where Outlook
// /Exchange events carrying CRLF inside DESCRIPTION made BuildVCalendar
// fail with "ical: failed to encode property value: contains a CR or LF".
// All variants of vertical whitespace must round-trip through encode and
// decode cleanly, with the parsed DESCRIPTION rejoining the original
// lines using LF.
func TestBuildVCalendar_MultilineNotes(t *testing.T) {
	cases := []struct {
		name  string
		notes string
	}{
		{"crlf", "line one\r\nline two\r\nline three"},
		{"lf", "line one\nline two\nline three"},
		{"cr", "line one\rline two\rline three"},
		{"mixed", "one\r\ntwo\nthree\rfour"},
		{"trailing crlf", "single\r\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev := eventkit.Event{
				ExternalID: "id-multiline-" + tc.name,
				Title:      "Subj",
				Notes:      tc.notes,
				Start:      time.Date(2024, 5, 15, 9, 0, 0, 0, time.UTC),
				End:        time.Date(2024, 5, 15, 9, 30, 0, 0, time.UTC),
			}
			data, err := BuildVCalendar(ev, "")
			if err != nil {
				t.Fatalf("BuildVCalendar with %s notes: %v", tc.name, err)
			}

			cal, err := ical.NewDecoder(bytes.NewReader(data)).Decode()
			if err != nil {
				t.Fatalf("decode round-trip: %v", err)
			}
			events := cal.Events()
			if len(events) != 1 {
				t.Fatalf("got %d events, want 1", len(events))
			}
			desc, _ := events[0].Props.Text(ical.PropDescription)
			// After decoding, RFC 5545's "\\n" should turn back into
			// LF. We don't require CRLF preservation — RFC 5545
			// canonicalises to LF.
			lfNotes := strings.ReplaceAll(strings.ReplaceAll(tc.notes, "\r\n", "\n"), "\r", "\n")
			if desc != lfNotes {
				t.Errorf("decoded DESCRIPTION = %q, want %q", desc, lfNotes)
			}
		})
	}
}

// TestBuildVCalendar_MultilineSummaryAndLocation guards against the same
// CR/LF bug for SUMMARY and LOCATION. Outlook events have been seen with
// embedded newlines in titles (rare) and locations (when an address has
// been pasted with line breaks).
func TestBuildVCalendar_MultilineSummaryAndLocation(t *testing.T) {
	ev := eventkit.Event{
		ExternalID: "id-newlines-everywhere",
		Title:      "Multi\r\nLine\r\nTitle",
		Location:   "123 Main St\r\nSuite 100\r\nAnytown, USA",
		Notes:      "body line 1\r\nbody line 2",
		Start:      time.Date(2024, 5, 15, 9, 0, 0, 0, time.UTC),
		End:        time.Date(2024, 5, 15, 9, 30, 0, 0, time.UTC),
	}
	data, err := BuildVCalendar(ev, "")
	if err != nil {
		t.Fatalf("BuildVCalendar: %v", err)
	}
	cal, err := ical.NewDecoder(bytes.NewReader(data)).Decode()
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	events := cal.Events()
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}
	got := events[0]
	for prop, want := range map[string]string{
		ical.PropSummary:     "Multi\nLine\nTitle",
		ical.PropLocation:    "123 Main St\nSuite 100\nAnytown, USA",
		ical.PropDescription: "body line 1\nbody line 2",
	} {
		v, _ := got.Props.Text(prop)
		if v != want {
			t.Errorf("%s = %q, want %q", prop, v, want)
		}
	}
}
