package whenparse

import (
	"strings"
	"testing"
	"time"
)

// TestParseRange_smoke is a lightweight wiring check for task 3.3.
// The comprehensive table-driven coverage lives in task 3.4; this
// file only confirms that the composite splitter, weekday-range
// handler, and instant-promotion fallback are reachable through
// ParseRange and produce the expected windows.
func TestParseRange_smoke(t *testing.T) {
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	now := time.Date(2026, 5, 20, 14, 30, 0, 0, loc) // Wednesday
	at := func(year int, month time.Month, day int) time.Time {
		return time.Date(year, month, day, 0, 0, 0, 0, loc)
	}

	cases := []struct {
		name      string
		in        string
		wantStart time.Time
		wantEnd   time.Time
	}{
		// Bare weekday: instant-promotion fallback gives a
		// 24-hour window at the next occurrence's midnight.
		{"bare weekday promotes to local day", "monday", at(2026, 5, 25), at(2026, 5, 26)},
		{"weekday on same day promotes to today", "wednesday", at(2026, 5, 20), at(2026, 5, 21)},
		// today / tomorrow / yesterday should also promote.
		{"today promotes to local day", "today", at(2026, 5, 20), at(2026, 5, 21)},
		{"tomorrow promotes to next day", "tomorrow", at(2026, 5, 21), at(2026, 5, 22)},
		{"yesterday promotes to previous day", "yesterday", at(2026, 5, 19), at(2026, 5, 20)},
		// YYYY-MM-DD bare date.
		{"bare date promotes to local day", "2026-05-25", at(2026, 5, 25), at(2026, 5, 26)},
		// Weekday range: end is the start of the day AFTER Friday.
		{"monday through friday spans the week", "monday through friday", at(2026, 5, 25), at(2026, 5, 30)},
		{"weekday range single day", "monday through monday", at(2026, 5, 25), at(2026, 5, 26)},
		// Composite mixed shapes.
		{"composite tomorrow through friday", "tomorrow through friday", at(2026, 5, 21), at(2026, 5, 22)},
		{"composite via to keyword", "tomorrow to friday", at(2026, 5, 21), at(2026, 5, 22)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotStart, gotEnd, err := ParseRange(tc.in, now)
			if err != nil {
				t.Fatalf("ParseRange(%q): unexpected error %v", tc.in, err)
			}
			if !gotStart.Equal(tc.wantStart) {
				t.Fatalf("ParseRange(%q) start\n  got  %s\n  want %s",
					tc.in, gotStart.Format(time.RFC3339), tc.wantStart.Format(time.RFC3339))
			}
			if !gotEnd.Equal(tc.wantEnd) {
				t.Fatalf("ParseRange(%q) end\n  got  %s\n  want %s",
					tc.in, gotEnd.Format(time.RFC3339), tc.wantEnd.Format(time.RFC3339))
			}
		})
	}
}

// TestParseRange_errors confirms the error paths surfaced by the
// 3.3 work: a non-day-precision instant must be rejected, a
// composite with end ≤ start must error, and unrecognized phrases
// must mention the input.
func TestParseRange_errors(t *testing.T) {
	loc, _ := time.LoadLocation("America/Los_Angeles")
	now := time.Date(2026, 5, 20, 14, 30, 0, 0, loc)

	t.Run("now alone is rejected as a range", func(t *testing.T) {
		// "now" resolves to a non-midnight instant, so range
		// promotion declines and we expect a clear error.
		_, _, err := ParseRange("now", now)
		if err == nil {
			t.Fatalf("expected error for \"now\", got nil")
		}
	})

	t.Run("rfc3339 mid-day instant is rejected as a range", func(t *testing.T) {
		_, _, err := ParseRange("2026-05-25T14:00:30-07:00", now)
		if err == nil {
			t.Fatalf("expected error for non-midnight instant, got nil")
		}
	})

	t.Run("composite with end before start errors", func(t *testing.T) {
		_, _, err := ParseRange("tomorrow through yesterday", now)
		if err == nil {
			t.Fatalf("expected error for inverted composite, got nil")
		}
		if !strings.Contains(err.Error(), "tomorrow through yesterday") {
			t.Fatalf("error %q does not mention input phrase", err.Error())
		}
	})

	t.Run("unrecognized phrase mentions input", func(t *testing.T) {
		bogus := "definitelynotaphrase"
		_, _, err := ParseRange(bogus, now)
		if err == nil {
			t.Fatalf("expected error for %q, got nil", bogus)
		}
		if !strings.Contains(err.Error(), bogus) {
			t.Fatalf("error %q does not mention input %q", err.Error(), bogus)
		}
	})
}
