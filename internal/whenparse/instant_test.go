package whenparse

import (
	"strings"
	"testing"
	"time"
)

// TestParseInstant_dispatch is a thin sanity check that ParseInstant
// reaches each of the task 2.1 handlers and surfaces a descriptive
// error for unrecognised phrases. The comprehensive grammar coverage
// lives in task 2.4's table-driven suite; this file only confirms
// the dispatch wiring works for the shapes 2.1 added.
func TestParseInstant_dispatch(t *testing.T) {
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	// Pinned to a Wednesday afternoon so day-precision phrases have
	// predictable outputs.
	now := time.Date(2026, 5, 20, 14, 30, 0, 0, loc)
	midnight := time.Date(2026, 5, 20, 0, 0, 0, 0, loc)
	rfcWant, _ := time.Parse(time.RFC3339, "2026-05-25T14:00:30-07:00")

	cases := []struct {
		name string
		in   string
		want time.Time
	}{
		{"now returns now verbatim", "now", now},
		{"case-insensitive", "NOW", now},
		{"whitespace tolerant", "  today  ", midnight},
		{"today snaps to local midnight", "today", midnight},
		{"tomorrow is midnight + 24h", "tomorrow", midnight.Add(24 * time.Hour)},
		{"yesterday is midnight - 24h", "yesterday", midnight.Add(-24 * time.Hour)},
		{"bare date", "2026-05-25", time.Date(2026, 5, 25, 0, 0, 0, 0, loc)},
		{"datetime with seconds", "2026-05-25T14:00:30", time.Date(2026, 5, 25, 14, 0, 30, 0, loc)},
		{"datetime without seconds", "2026-05-25T14:00", time.Date(2026, 5, 25, 14, 0, 0, 0, loc)},
		{"datetime with space separator", "2026-05-25 14:00", time.Date(2026, 5, 25, 14, 0, 0, 0, loc)},
		{"RFC3339 with offset", "2026-05-25T14:00:30-07:00", rfcWant},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseInstant(tc.in, now)
			if err != nil {
				t.Fatalf("ParseInstant(%q): unexpected error %v", tc.in, err)
			}
			if !got.Equal(tc.want) {
				t.Fatalf("ParseInstant(%q) = %s, want %s", tc.in, got.Format(time.RFC3339), tc.want.Format(time.RFC3339))
			}
		})
	}

	t.Run("unrecognised phrase mentions input", func(t *testing.T) {
		bogus := "definitelynotaphrase"
		_, err := ParseInstant(bogus, now)
		if err == nil {
			t.Fatalf("ParseInstant(%q): expected error, got nil", bogus)
		}
		if !strings.Contains(err.Error(), bogus) {
			t.Fatalf("ParseInstant(%q) error %q does not mention input phrase", bogus, err.Error())
		}
	})

	t.Run("empty phrase is an error", func(t *testing.T) {
		_, err := ParseInstant("   ", now)
		if err == nil {
			t.Fatalf("ParseInstant(empty): expected error, got nil")
		}
	})
}
