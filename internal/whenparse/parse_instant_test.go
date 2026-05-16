package whenparse

import (
	"strings"
	"testing"
	"time"
)

// pinnedNow is the deterministic anchor every ParseInstant grammar
// case in this file resolves against: Wednesday, 20 May 2026 at 14:30
// local in America/Los_Angeles. Wednesday is mid-week so weekday
// arithmetic is symmetric in both directions, the non-UTC timezone
// catches any handler that accidentally resolves against UTC, and
// 14:30 leaves room for both "earlier today" and "later today" HH:MM
// cases without the math touching a day boundary.
func pinnedNow(t *testing.T) (now, midnight time.Time, loc *time.Location) {
	t.Helper()
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	now = time.Date(2026, 5, 20, 14, 30, 0, 0, loc)
	if now.Weekday() != time.Wednesday {
		t.Fatalf("test fixture drifted: pinned now is %s, want Wednesday", now.Weekday())
	}
	midnight = time.Date(2026, 5, 20, 0, 0, 0, 0, loc)
	return now, midnight, loc
}

// TestParseInstant_grammar exercises every shape the design's grammar
// reference lists for ParseInstant, plus the edge cases called out in
// task 2.4: weekday-already-passed-today, time-of-day clamps,
// today/tomorrow at HH:MM, and an RFC3339 round-trip. Every case
// resolves against the same pinned now so weekday math is
// deterministic and easy to read.
func TestParseInstant_grammar(t *testing.T) {
	now, midnight, loc := pinnedNow(t)

	// Helper for building a local time at a specific date+wall-clock.
	at := func(year int, month time.Month, day, hour, minute int) time.Time {
		return time.Date(year, month, day, hour, minute, 0, 0, loc)
	}

	cases := []struct {
		name string
		in   string
		want time.Time
	}{
		// ---- parseNamedDay ----
		{"now returns now verbatim", "now", now},
		{"today snaps to local midnight", "today", midnight},
		{"tomorrow is midnight + 24h", "tomorrow", midnight.Add(24 * time.Hour)},
		{"yesterday is midnight - 24h", "yesterday", midnight.Add(-24 * time.Hour)},

		// ---- parseRelativeDuration ("in N units") ----
		// Day/week values snap to local midnight on day +N.
		{"in 3 days snaps to midnight on day +3", "in 3 days", at(2026, 5, 23, 0, 0)},
		{"in 1 day singular form", "in 1 day", at(2026, 5, 21, 0, 0)},
		{"in 1 week is midnight + 7 days", "in 1 week", at(2026, 5, 27, 0, 0)},
		// Hour/minute values produce now + duration (no midnight snap).
		{"in 30 minutes is now + 30m", "in 30 minutes", now.Add(30 * time.Minute)},
		{"in 2 hours is now + 2h", "in 2 hours", now.Add(2 * time.Hour)},

		// ---- parseNumberLeading ("N units from now" / "ago") ----
		{"3 days from now matches in 3 days", "3 days from now", at(2026, 5, 23, 0, 0)},
		{"30 minutes from now is now + 30m", "30 minutes from now", now.Add(30 * time.Minute)},
		{"2 hours from now is now + 2h", "2 hours from now", now.Add(2 * time.Hour)},
		{"3 days ago is midnight on day -3", "3 days ago", at(2026, 5, 17, 0, 0)},
		{"30 minutes ago is now - 30m", "30 minutes ago", now.Add(-30 * time.Minute)},

		// ---- parseWeekday: bare weekday names ----
		// All weekday math is anchored at today's midnight (Wed
		// 2026-05-20). The rule "next occurrence at or after today"
		// means a Wednesday phrase resolves to today, not next week.
		{"sunday is the upcoming Sunday midnight", "sunday", at(2026, 5, 24, 0, 0)},
		{"monday is 5 days away from a Wednesday", "monday", at(2026, 5, 25, 0, 0)},
		{"tuesday is 6 days away from a Wednesday", "tuesday", at(2026, 5, 26, 0, 0)},
		{"wednesday on Wednesday resolves to today", "wednesday", midnight},
		{"thursday is tomorrow's midnight", "thursday", at(2026, 5, 21, 0, 0)},
		{"friday is two days out", "friday", at(2026, 5, 22, 0, 0)},
		{"saturday is three days out", "saturday", at(2026, 5, 23, 0, 0)},

		// ---- parseWeekday: "<weekday> at HH:MM" ----
		{"monday at 09:00 is next Monday morning", "monday at 09:00", at(2026, 5, 25, 9, 0)},
		{"friday at 17:30 is this Friday evening", "friday at 17:30", at(2026, 5, 22, 17, 30)},
		// Today is Wednesday, now is 14:30 — 10:00 already passed
		// today, so this advances one week per the design.
		{"wednesday at 10:00 advances one week when already passed", "wednesday at 10:00", at(2026, 5, 27, 10, 0)},
		// Today is Wednesday, now is 14:30 — 16:00 still ahead today,
		// so no advance.
		{"wednesday at 16:00 stays on today when still ahead", "wednesday at 16:00", at(2026, 5, 20, 16, 0)},

		// ---- parseWeekday: "today at HH:MM" / "tomorrow at HH:MM" ----
		// Design rule: "today at HH:MM" resolves to today's local
		// wall time, even if HH:MM is in the past relative to now.
		{"today at 09:00 stays in the past", "today at 09:00", at(2026, 5, 20, 9, 0)},
		{"today at 16:00 is later this afternoon", "today at 16:00", at(2026, 5, 20, 16, 0)},
		{"tomorrow at 09:00 is tomorrow morning", "tomorrow at 09:00", at(2026, 5, 21, 9, 0)},
		{"tomorrow at 23:59 is end of tomorrow", "tomorrow at 23:59", at(2026, 5, 21, 23, 59)},

		// ---- parseAbsolute ----
		{"YYYY-MM-DD is local midnight", "2026-05-25", at(2026, 5, 25, 0, 0)},
		{"YYYY-MM-DDTHH:MM is local wall time", "2026-05-25T14:00", at(2026, 5, 25, 14, 0)},
		{"YYYY-MM-DDTHH:MM:SS preserves seconds", "2026-05-25T14:00:30", time.Date(2026, 5, 25, 14, 0, 30, 0, loc)},
		{"YYYY-MM-DD HH:MM with space separator", "2026-05-25 14:00", at(2026, 5, 25, 14, 0)},

		// ---- Whitespace and case folding ----
		{"case-insensitive named day", "TODAY", midnight},
		{"case-insensitive weekday", "MONDAY", at(2026, 5, 25, 0, 0)},
		{"collapsed whitespace", "  in   3   days  ", at(2026, 5, 23, 0, 0)},
		{"mixed-case weekday at HH:MM", "Friday at 17:30", at(2026, 5, 22, 17, 30)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseInstant(tc.in, now)
			if err != nil {
				t.Fatalf("ParseInstant(%q): unexpected error %v", tc.in, err)
			}
			if !got.Equal(tc.want) {
				t.Fatalf("ParseInstant(%q)\n  got  %s\n  want %s",
					tc.in, got.Format(time.RFC3339), tc.want.Format(time.RFC3339))
			}
		})
	}
}

// TestParseInstant_RFC3339RoundTrip verifies that parsing the output
// of time.RFC3339 formatting recovers an equivalent instant. This is
// the "RFC3339 round-trip" edge case called out in task 2.4. We use
// time.Time.Equal rather than == because RFC3339 carries a fixed
// offset rather than the original time.Location pointer.
func TestParseInstant_RFC3339RoundTrip(t *testing.T) {
	now, _, loc := pinnedNow(t)

	samples := []time.Time{
		now, // 2026-05-20T14:30 PT
		time.Date(2026, 5, 25, 9, 0, 0, 0, loc),
		time.Date(2026, 12, 31, 23, 59, 59, 0, loc),
		time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	for _, sample := range samples {
		t.Run(sample.Format(time.RFC3339), func(t *testing.T) {
			got, err := ParseInstant(sample.Format(time.RFC3339), now)
			if err != nil {
				t.Fatalf("round-trip parse: %v", err)
			}
			if !got.Equal(sample) {
				t.Fatalf("round-trip mismatch\n  got  %s\n  want %s",
					got.Format(time.RFC3339), sample.Format(time.RFC3339))
			}
		})
	}
}

// TestParseInstant_errors covers the error paths called out in task
// 2.4: a bogus phrase must surface the input verbatim, empty or
// whitespace-only input must error, and the range-only forms ("next
// N units", "last N units") must point the caller at ParseRange so
// they understand why an instant call was rejected.
func TestParseInstant_errors(t *testing.T) {
	now, _, _ := pinnedNow(t)

	t.Run("bogus phrase mentions input", func(t *testing.T) {
		bogus := "definitelynotaphrase"
		_, err := ParseInstant(bogus, now)
		if err == nil {
			t.Fatalf("expected error for %q, got nil", bogus)
		}
		if !strings.Contains(err.Error(), bogus) {
			t.Fatalf("error %q does not mention input phrase %q", err.Error(), bogus)
		}
	})

	t.Run("multi-word bogus phrase mentions input", func(t *testing.T) {
		bogus := "the third week of the next month"
		_, err := ParseInstant(bogus, now)
		if err == nil {
			t.Fatalf("expected error for %q, got nil", bogus)
		}
		if !strings.Contains(err.Error(), bogus) {
			t.Fatalf("error %q does not mention input phrase %q", err.Error(), bogus)
		}
	})

	t.Run("empty phrase errors", func(t *testing.T) {
		_, err := ParseInstant("", now)
		if err == nil {
			t.Fatalf("expected error for empty phrase, got nil")
		}
	})

	t.Run("whitespace-only phrase errors", func(t *testing.T) {
		_, err := ParseInstant("   \t  ", now)
		if err == nil {
			t.Fatalf("expected error for whitespace-only phrase, got nil")
		}
	})

	// "next 3 days" and "last 2 weeks" are valid ParseRange phrases
	// but not ParseInstant phrases. parseRelativeDuration claims them
	// so it can return a clear pointer to ParseRange instead of a
	// generic "unrecognized phrase" message — the error text should
	// reflect that.
	t.Run("next N units rejected with range hint", func(t *testing.T) {
		phrase := "next 3 days"
		_, err := ParseInstant(phrase, now)
		if err == nil {
			t.Fatalf("expected error for %q, got nil", phrase)
		}
		msg := err.Error()
		if !strings.Contains(msg, phrase) {
			t.Fatalf("error %q does not mention input phrase %q", msg, phrase)
		}
		if !strings.Contains(strings.ToLower(msg), "range") &&
			!strings.Contains(msg, "ParseRange") {
			t.Fatalf("error %q should mention range / ParseRange", msg)
		}
	})

	t.Run("last N units rejected with range hint", func(t *testing.T) {
		phrase := "last 2 weeks"
		_, err := ParseInstant(phrase, now)
		if err == nil {
			t.Fatalf("expected error for %q, got nil", phrase)
		}
		msg := err.Error()
		if !strings.Contains(strings.ToLower(msg), "range") &&
			!strings.Contains(msg, "ParseRange") {
			t.Fatalf("error %q should mention range / ParseRange", msg)
		}
	})
}
