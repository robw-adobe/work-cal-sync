package whenparse

import (
	"fmt"
	"time"
)

// instantHandlers is the ordered dispatch chain ParseInstant walks.
// Each handler decides whether it recognises the token shape; the
// first one that claims the input wins. Adding a new handler is a
// one-line append. parseAbsolute lives at the end because it is the
// catch-all for raw-literal shapes that earlier handlers do not
// touch — putting it earlier would let it steal phrases that mix a
// literal with a keyword.
var instantHandlers = []instantHandler{
	parseNamedDay,
	parseRelativeDuration,
	parseNumberLeading,
	parseWeekday,
	parseAbsolute,
}

// rangeHandlers is the ordered dispatch chain ParseRange walks. Each
// handler decides whether it recognises the token shape; the first
// one that claims the input wins. New range handlers append to this
// slice as they ship. The order matters when two handlers might both
// claim the same token shape — early entries get first refusal — so
// place more specific handlers ahead of more permissive ones.
//
// parseWeekdayRange is listed before any general "through"-splitting
// composite logic because it owns the "<weekday> through <weekday>"
// shape: that variant promotes to the day after the second weekday,
// whereas the composite splitter would parse each side as an
// instant and stop at the bare midnight of the second weekday.
var rangeHandlers = []rangeHandler{
	parseWeekRange,
	parseRestOfWeek,
	parseWeekdayRange,
	parseRelativeDurationRange,
	parseUntil,
}

// ParseInstant turns an English phrase into a single point in time,
// resolved against now. Day-precision phrases (today, tomorrow,
// 2026-05-25, monday) snap to local midnight on that day. now's
// time.Location is used as the local timezone for every day-precision
// resolution.
//
// Returns a descriptive error including the input phrase when the
// input is not recognised.
func ParseInstant(phrase string, now time.Time) (time.Time, error) {
	tokens := tokenize(phrase)
	if len(tokens) == 0 {
		return time.Time{}, fmt.Errorf("whenparse: ParseInstant(%q): empty phrase", phrase)
	}
	t, err := parseInstantTokens(tokens, now)
	if err != nil {
		return time.Time{}, fmt.Errorf("whenparse: ParseInstant(%q): %w", phrase, err)
	}
	return t, nil
}

// parseInstantTokens runs the instantHandlers chain against an
// already-tokenized phrase. ParseInstant calls it after tokenizing,
// and ParseRange calls it both for the instant-promotion fallback
// and for each side of a composite split. Centralising the
// dispatch loop avoids re-tokenizing the same input in those cases.
//
// The returned error is bare (no "whenparse: ParseInstant(...)"
// envelope); callers wrap with their own context so the user sees
// which surface — instant or range — surfaced the failure.
func parseInstantTokens(tokens []token, now time.Time) (time.Time, error) {
	for _, h := range instantHandlers {
		t, matched, err := h(tokens, now)
		if !matched {
			continue
		}
		if err != nil {
			return time.Time{}, err
		}
		return t, nil
	}
	return time.Time{}, fmt.Errorf("unrecognized phrase")
}

// ParseRange turns an English phrase into a half-open [start, end)
// window. Single-instant phrases that are day-precision (today,
// tomorrow, yesterday, weekday names, YYYY-MM-DD, "in N days"…)
// promote to a 24-hour local-day window starting at the resolved
// midnight. Phrases that name a duration (next 3 days, this week)
// become spans of that duration. Composite "<instant> through
// <instant>" phrases — and the equivalent "<instant> to <instant>"
// shape when neither side begins with from / through / until —
// resolve each side via ParseInstant.
//
// Returns a descriptive error including the input phrase when the
// input is not recognised, when end is not strictly after start, or
// when a non-day-precision instant is supplied where a range is
// required.
func ParseRange(phrase string, now time.Time) (start, end time.Time, err error) {
	tokens := tokenize(phrase)
	if len(tokens) == 0 {
		return time.Time{}, time.Time{}, fmt.Errorf("whenparse: ParseRange(%q): empty phrase", phrase)
	}
	for _, h := range rangeHandlers {
		s, e, matched, herr := h(tokens, now)
		if !matched {
			continue
		}
		if herr != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("whenparse: ParseRange(%q): %w", phrase, herr)
		}
		return s, e, nil
	}
	if s, e, matched, cerr := parseComposite(tokens, now); matched {
		if cerr != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("whenparse: ParseRange(%q): %w", phrase, cerr)
		}
		return s, e, nil
	}
	// Fallback: if the phrase resolves to a single instant, promote
	// it to a 24-hour local-day window when it lands on local
	// midnight (today / tomorrow / yesterday / weekday names /
	// YYYY-MM-DD / "in N days"). Non-midnight instants are valid
	// ParseInstant inputs but ambiguous as ranges, so reject them
	// with a clear pointer rather than fabricate an arbitrary
	// window.
	if t, ierr := parseInstantTokens(tokens, now); ierr == nil {
		if t.Equal(localMidnight(t)) {
			return t, t.Add(24 * time.Hour), nil
		}
		return time.Time{}, time.Time{}, fmt.Errorf(
			"whenparse: ParseRange(%q): phrase resolves to a single instant, not a range",
			phrase,
		)
	}
	return time.Time{}, time.Time{}, fmt.Errorf("whenparse: ParseRange(%q): unrecognized phrase", phrase)
}
