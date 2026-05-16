package whenparse

import (
	"strings"
	"testing"
	"time"
)

// TestParseRange_grammar exercises every shape the design's grammar
// reference lists for ParseRange, anchored at the same pinned now
// the ParseInstant tests use (Wednesday 2026-05-20 14:30 in
// America/Los_Angeles). Anchoring on a Wednesday keeps weekday
// arithmetic symmetric in both directions, and the non-UTC location
// catches any handler that accidentally resolves against UTC.
//
// Key REQ-5 distinction exercised here: "next 3 days" is a 72-hour
// rolling window from now (no midnight snap), while "in 3 days" and
// "3 days from now" snap to a 24-hour window starting at midnight on
// day +3 — same head/tail of the calendar even though the second
// shape is an instant promoted to a range.
func TestParseRange_grammar(t *testing.T) {
	// Discard the midnight return: the table below builds its own
	// dates via mid()/at(), so we only need now and loc.
	now, _, loc := pinnedNow(t)

	// at builds a local time at a specific date+wall-clock; mid is
	// the same shape with the time zeroed (so `[mid(d), mid(d+1))`
	// is the canonical 24-hour local-day window).
	at := func(year int, month time.Month, day, hour, minute int) time.Time {
		return time.Date(year, month, day, hour, minute, 0, 0, loc)
	}
	mid := func(year int, month time.Month, day int) time.Time {
		return at(year, month, day, 0, 0)
	}

	cases := []struct {
		name      string
		in        string
		wantStart time.Time
		wantEnd   time.Time
	}{
		// ---- Day-precision instants promote to a 24-hour window ----
		// today / tomorrow / yesterday all land on local midnight in
		// ParseInstant, so the range fallback widens them to a full
		// local day.
		{"today is the local 24-hour window", "today", mid(2026, 5, 20), mid(2026, 5, 21)},
		{"tomorrow is the next local 24-hour window", "tomorrow", mid(2026, 5, 21), mid(2026, 5, 22)},
		{"yesterday is the prior local 24-hour window", "yesterday", mid(2026, 5, 19), mid(2026, 5, 20)},

		// ---- Bare weekday and absolute date promote to a 24-hour window ----
		// "monday" resolves to midnight on the next Monday at-or-after
		// today; "2026-05-25" resolves to local midnight on that date.
		// Both are day-precision, so ParseRange widens them to one day.
		{"bare weekday promotes to next occurrence", "monday", mid(2026, 5, 25), mid(2026, 5, 26)},
		{"YYYY-MM-DD promotes to local 24-hour window", "2026-05-25", mid(2026, 5, 25), mid(2026, 5, 26)},

		// ---- "next/last N units" — exact-duration windows ----
		// REQ-5 distinction: "next 3 days" is a 72-hour rolling
		// window, NOT the calendar days +1/+2/+3.
		{"next 3 days is a 72h rolling window", "next 3 days", now, now.Add(72 * time.Hour)},
		{"next 4 hours is a 4h window", "next 4 hours", now, now.Add(4 * time.Hour)},
		{"next 30 minutes is a 30m window", "next 30 minutes", now, now.Add(30 * time.Minute)},
		{"last 2 weeks is now-14d to now", "last 2 weeks", now.Add(-14 * 24 * time.Hour), now},

		// ---- "in N <unit>" / "N <unit> from now" — instant promotion ----
		// REQ-5 distinction: these snap to midnight on day +N and
		// promote to the 24-hour window on that day. So "in 3 days"
		// from a Wednesday is the calendar day +3 (Saturday 5/23),
		// not now+72h.
		{"in 3 days is the day-+3 24h window", "in 3 days", mid(2026, 5, 23), mid(2026, 5, 24)},
		{"3 days from now mirrors in 3 days", "3 days from now", mid(2026, 5, 23), mid(2026, 5, 24)},

		// ---- Sunday-start week windows ----
		// pinnedNow is Wed 2026-05-20; the most recent Sunday is
		// 2026-05-17. Anchoring this here makes the boundaries
		// readable in the test rather than buried in arithmetic.
		{"this week is Sun..next Sun", "this week", mid(2026, 5, 17), mid(2026, 5, 24)},
		{"next week is Sun(+7)..Sun(+14)", "next week", mid(2026, 5, 24), mid(2026, 5, 31)},
		{"last week is Sun(-7)..Sun", "last week", mid(2026, 5, 10), mid(2026, 5, 17)},

		// ---- "rest of the week" / "rest of this week" ----
		// Half-open [now, next Sunday 00:00). Both phrasings produce
		// the same window so users can pick whichever reads more
		// naturally without changing semantics.
		{"rest of the week starts at now", "rest of the week", now, mid(2026, 5, 24)},
		{"rest of this week is the same shape", "rest of this week", now, mid(2026, 5, 24)},

		// ---- Weekday ranges ----
		// "<weekday> through <weekday>" is owned by the dedicated
		// handler (it advances past the named end weekday); the
		// composite splitter would otherwise stop at the second
		// weekday's bare midnight and clip the range short.
		{"monday through friday spans Mon..Sat", "monday through friday", mid(2026, 5, 25), mid(2026, 5, 30)},
		{"monday through monday is a single day", "monday through monday", mid(2026, 5, 25), mid(2026, 5, 26)},

		// ---- "until <…>" forms ----
		// Each "until" target resolves to the END of the local day
		// it names, expressed as midnight of the next day. The start
		// is now, so the window is [now, end of day).
		{"until friday ends at end-of-Friday", "until friday", now, mid(2026, 5, 23)},
		{"until 2026-05-25 ends at end-of-that-day", "until 2026-05-25", now, mid(2026, 5, 26)},
		{"until today ends at end-of-today", "until today", now, mid(2026, 5, 21)},
		{"until tomorrow ends at end-of-tomorrow", "until tomorrow", now, mid(2026, 5, 22)},

		// ---- Composite "<instant> through <instant>" / "<instant> to <instant>" ----
		// Each side is parsed via ParseInstant, then the half-open
		// interval is [left, right). "to" is only honoured when
		// neither side begins with from/through/until, so plain
		// "tomorrow to friday" stays a composite.
		{"composite tomorrow through friday", "tomorrow through friday", mid(2026, 5, 21), mid(2026, 5, 22)},
		{"composite tomorrow to friday matches through", "tomorrow to friday", mid(2026, 5, 21), mid(2026, 5, 22)},

		// ---- Case folding & whitespace ----
		// ParseRange tokenises through the same lexer as
		// ParseInstant, so case and whitespace handling should be
		// equivalent. A single sample in each axis is enough to
		// catch a regression in the dispatch wiring.
		{"case-insensitive named day", "TODAY", mid(2026, 5, 20), mid(2026, 5, 21)},
		{"collapsed whitespace in next-N-days", "  next   3   days  ", now, now.Add(72 * time.Hour)},
	}

	// Validates: Requirements REQ-5 (ParseRange acceptance criteria;
	// "3 days from now" vs "next 3 days" distinction).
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
			// Half-open windows must always have end strictly after
			// start; a regression that flipped the order would otherwise
			// pass the equality checks above only by accident.
			if !gotEnd.After(gotStart) {
				t.Fatalf("ParseRange(%q) produced empty/inverted window: [%s, %s)",
					tc.in, gotStart.Format(time.RFC3339), gotEnd.Format(time.RFC3339))
			}
		})
	}
}

// TestParseRange_grammar_errors covers every error path the design
// calls out for ParseRange: a composite whose end is at or before
// its start, a non-day-precision instant offered as a range, and
// empty / whitespace / bogus phrases. Each assertion that the input
// phrase is echoed back is deliberate — REQ-5 requires descriptive
// errors so users can tell which phrase the parser rejected.
func TestParseRange_grammar_errors(t *testing.T) {
	now, _, _ := pinnedNow(t)

	t.Run("composite tomorrow through yesterday is rejected", func(t *testing.T) {
		// end = today midnight, start = tomorrow midnight, so end is
		// 24h BEFORE start. The composite handler must reject this
		// rather than silently produce a negative-length window.
		phrase := "tomorrow through yesterday"
		_, _, err := ParseRange(phrase, now)
		if err == nil {
			t.Fatalf("expected error for %q, got nil", phrase)
		}
		if !strings.Contains(err.Error(), phrase) {
			t.Fatalf("error %q does not mention input phrase %q", err.Error(), phrase)
		}
	})

	t.Run("non-midnight instant now is rejected", func(t *testing.T) {
		// "now" resolves to a single instant that is NOT local
		// midnight, so the day-precision promotion declines and
		// ParseRange must surface a clear pointer instead of
		// fabricating an arbitrary window.
		_, _, err := ParseRange("now", now)
		if err == nil {
			t.Fatalf("expected error for \"now\", got nil")
		}
		if !strings.Contains(err.Error(), "now") {
			t.Fatalf("error %q does not mention input phrase \"now\"", err.Error())
		}
	})

	t.Run("empty phrase errors", func(t *testing.T) {
		_, _, err := ParseRange("", now)
		if err == nil {
			t.Fatalf("expected error for empty phrase, got nil")
		}
	})

	t.Run("whitespace-only phrase errors", func(t *testing.T) {
		_, _, err := ParseRange("   \t  ", now)
		if err == nil {
			t.Fatalf("expected error for whitespace-only phrase, got nil")
		}
	})

	t.Run("bogus phrase mentions input", func(t *testing.T) {
		bogus := "definitelynotaphrase"
		_, _, err := ParseRange(bogus, now)
		if err == nil {
			t.Fatalf("expected error for %q, got nil", bogus)
		}
		if !strings.Contains(err.Error(), bogus) {
			t.Fatalf("error %q does not mention input %q", err.Error(), bogus)
		}
	})

	t.Run("multi-word bogus phrase mentions input", func(t *testing.T) {
		bogus := "the third quarter of next year"
		_, _, err := ParseRange(bogus, now)
		if err == nil {
			t.Fatalf("expected error for %q, got nil", bogus)
		}
		if !strings.Contains(err.Error(), bogus) {
			t.Fatalf("error %q does not mention input %q", err.Error(), bogus)
		}
	})
}
