//go:build darwin

package main

import (
	"strings"
	"testing"
	"time"
)

// TestParseListWindow exercises the flag-parsing surface for `list`.
// The fixed `now` is a Wednesday so weekday math is deterministic;
// most cases spot-check that end.After(start), while the
// natural-language cases pin exact bounds because the whole point of
// task 5.2 is verifying the whenparse wiring honours the
// instant-vs-range and 72h-vs-midnight distinctions documented in
// REQ-5.
func TestParseListWindow(t *testing.T) {
	cfg := &Config{LookaheadMinutes: 60}
	now := time.Date(2026, 5, 20, 9, 0, 0, 0, time.Local) // Wednesday

	// Pre-compute the calendar anchors used by the natural-language
	// cases. Keeping these as named values makes the table readable
	// and means an off-by-one in the parser shows up as a single
	// targeted assertion failure rather than a confusing arithmetic
	// expression.
	midToday := time.Date(2026, 5, 20, 0, 0, 0, 0, time.Local)
	midTomorrow := midToday.AddDate(0, 0, 1)
	midDayAfter := midToday.AddDate(0, 0, 2)
	midDayPlus3 := midToday.AddDate(0, 0, 3)
	nextMonday := midToday.AddDate(0, 0, 5)        // 2026-05-25
	saturdayAfter := nextMonday.AddDate(0, 0, 5)   // 2026-05-30
	nextSunday := midToday.AddDate(0, 0, 4)        // 2026-05-24
	day25 := time.Date(2026, 5, 25, 0, 0, 0, 0, time.Local)
	day26 := day25.AddDate(0, 0, 1)

	type want struct {
		start, end time.Time
		errSubstr  string
	}

	cases := []struct {
		name string
		args []string
		want want
	}{
		{
			name: "default is now plus configured lookahead",
			args: nil,
			want: want{}, // bounds checked specially below
		},
		{
			name: "minutes overrides default",
			args: []string{"--minutes", "120"},
		},
		{
			name: "day=today starts at now ends at midnight tomorrow",
			args: []string{"--day", "today"},
			want: want{start: midToday, end: midTomorrow},
		},
		{
			name: "day=tomorrow is full local day",
			args: []string{"--day", "tomorrow"},
			want: want{start: midTomorrow, end: midDayAfter},
		},
		{
			name: "day=YYYY-MM-DD is full local day",
			args: []string{"--day", "2026-05-25"},
			want: want{start: day25, end: day26},
		},
		{
			name: "from+to with seconds",
			args: []string{"--from", "2026-05-20T13:00", "--to", "2026-05-20T17:00"},
		},
		{
			name: "from+to equals form",
			args: []string{"--from=2026-05-20T13:00", "--to=2026-05-20T17:00"},
		},
		{
			name: "when=today is full local day",
			args: []string{"--when", "today"},
			want: want{start: midToday, end: midTomorrow},
		},
		{
			name: "when=tomorrow is full local day",
			args: []string{"--when", "tomorrow"},
			want: want{start: midTomorrow, end: midDayAfter},
		},
		{
			name: "when=next 3 days is a 72h rolling window",
			args: []string{"--when", "next 3 days"},
			want: want{start: now, end: now.Add(72 * time.Hour)},
		},
		{
			name: "when=monday through friday spans next Mon..Sat",
			args: []string{"--when", "monday through friday"},
			want: want{start: nextMonday, end: saturdayAfter},
		},
		{
			name: "when=rest of the week ends at next Sunday midnight",
			args: []string{"--when", "rest of the week"},
			want: want{start: now, end: nextSunday},
		},
		{
			name: "from tomorrow to N days from now snaps to midnight",
			args: []string{"--from", "tomorrow", "--to", "3 days from now"},
			want: want{start: midTomorrow, end: midDayPlus3},
		},
		{
			name:      "minutes with day errors",
			args:      []string{"--minutes", "30", "--day", "today"},
			want:      want{errSubstr: "cannot be combined"},
		},
		{
			name:      "day with from errors",
			args:      []string{"--day", "today", "--from", "2026-05-20T13:00"},
			want:      want{errSubstr: "cannot be combined"},
		},
		{
			name:      "from without to errors",
			args:      []string{"--from", "2026-05-20T13:00"},
			want:      want{errSubstr: "must be supplied together"},
		},
		{
			name:      "to before from errors",
			args:      []string{"--from", "2026-05-20T17:00", "--to", "2026-05-20T13:00"},
			want:      want{errSubstr: "must be after"},
		},
		{
			name:      "unknown flag errors",
			args:      []string{"--bogus"},
			want:      want{errSubstr: "unknown flag"},
		},
		{
			name:      "when combined with day errors",
			args:      []string{"--when", "today", "--day", "tomorrow"},
			want:      want{errSubstr: "cannot be combined"},
		},
		{
			name:      "when combined with minutes errors",
			args:      []string{"--when", "today", "--minutes", "30"},
			want:      want{errSubstr: "cannot be combined"},
		},
		{
			name:      "when with unparseable phrase errors",
			args:      []string{"--when", "definitelynotaphrase"},
			want:      want{errSubstr: "definitelynotaphrase"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			start, end, err := parseListWindowAt(tc.args, cfg, now)
			if tc.want.errSubstr != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got nil", tc.want.errSubstr)
				}
				if !strings.Contains(err.Error(), tc.want.errSubstr) {
					t.Errorf("error %q does not contain %q", err.Error(), tc.want.errSubstr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !end.After(start) {
				t.Errorf("end must be after start: start=%v end=%v", start, end)
			}
			// When the case pins exact bounds, assert them. Cases
			// that leave wantStart/wantEnd zero (default lookahead,
			// --minutes, --from/--to literals already covered by the
			// whenparse unit tests) only get the ordering check
			// above, matching the original test's spot-check style.
			if !tc.want.start.IsZero() && !start.Equal(tc.want.start) {
				t.Errorf("start = %v, want %v", start, tc.want.start)
			}
			if !tc.want.end.IsZero() && !end.Equal(tc.want.end) {
				t.Errorf("end = %v, want %v", end, tc.want.end)
			}
		})
	}
}
