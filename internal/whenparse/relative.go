package whenparse

import (
	"fmt"
	"strconv"
	"time"
)

// durationUnit recognises the four supported duration keywords and
// returns the canonical singular form. Singular and plural arrive
// pre-folded by the lexer's case normalisation. Unknown words return
// ("", false) so the caller can fall through to the next handler
// rather than emit an error.
func durationUnit(value string) (string, bool) {
	switch value {
	case "minute", "minutes":
		return "minute", true
	case "hour", "hours":
		return "hour", true
	case "day", "days":
		return "day", true
	case "week", "weeks":
		return "week", true
	}
	return "", false
}

// applyOffset applies n units of the given canonical duration unit
// to now, in the direction indicated by forward. Day and week values
// snap to local midnight per REQ-5 ("3 days from now" → midnight on
// day +3); hour and minute values produce now ± exact duration.
//
// The signature assumes unit has already been validated by
// durationUnit; an unrecognised unit is a programmer error and falls
// through to a no-op return of now.
func applyOffset(now time.Time, n int, unit string, forward bool) time.Time {
	sign := 1
	if !forward {
		sign = -1
	}
	switch unit {
	case "minute":
		return now.Add(time.Duration(sign*n) * time.Minute)
	case "hour":
		return now.Add(time.Duration(sign*n) * time.Hour)
	case "day":
		// AddDate handles DST correctly for date-only resolution,
		// which is what we want when snapping to local midnight.
		return localMidnight(now).AddDate(0, 0, sign*n)
	case "week":
		return localMidnight(now).AddDate(0, 0, sign*n*7)
	}
	return now
}

// parseRelativeDuration handles the leading-keyword shapes "in N
// units", "next N units", and "last N units". Only "in" produces a
// single instant: day and week values snap to local midnight on day
// (or week) +N, hour and minute values resolve to now + duration.
//
// "next" and "last" are range-only forms (e.g. "next 3 days" means
// the [now, now+72h) span). We match them here only so we can return
// a clear error pointing the caller at ParseRange, rather than let
// the dispatcher fall through to parseAbsolute and surface a generic
// "unrecognized phrase" message.
func parseRelativeDuration(tokens []token, now time.Time) (time.Time, bool, error) {
	if len(tokens) != 3 {
		return time.Time{}, false, nil
	}
	if tokens[0].kind != tokWord || tokens[1].kind != tokNumber || tokens[2].kind != tokWord {
		return time.Time{}, false, nil
	}
	leader := tokens[0].value
	if leader != "in" && leader != "next" && leader != "last" {
		return time.Time{}, false, nil
	}
	unit, ok := durationUnit(tokens[2].value)
	if !ok {
		// Some other "in <number> <word>" shape we do not recognise;
		// let the dispatcher try the remaining handlers.
		return time.Time{}, false, nil
	}
	n, err := strconv.Atoi(tokens[1].value)
	if err != nil {
		return time.Time{}, true, fmt.Errorf("invalid number %q in %q: %w", tokens[1].value, leader, err)
	}
	if leader != "in" {
		phrase := leader + " " + tokens[1].value + " " + tokens[2].value
		return time.Time{}, true, fmt.Errorf("%q is a range; use ParseRange instead", phrase)
	}
	return applyOffset(now, n, unit, true), true, nil
}

// parseNumberLeading handles the trailing-keyword shapes "N units
// from now" (forward) and "N units ago" (backward). Both produce a
// single instant with the same day/week-snap and hour/minute-add
// rules as parseRelativeDuration's "in" form.
func parseNumberLeading(tokens []token, now time.Time) (time.Time, bool, error) {
	// "<N> <unit> from now" — 4 tokens.
	if len(tokens) == 4 {
		if tokens[0].kind != tokNumber || tokens[1].kind != tokWord ||
			tokens[2].kind != tokWord || tokens[3].kind != tokWord {
			return time.Time{}, false, nil
		}
		if tokens[2].value != "from" || tokens[3].value != "now" {
			return time.Time{}, false, nil
		}
		unit, ok := durationUnit(tokens[1].value)
		if !ok {
			return time.Time{}, false, nil
		}
		n, err := strconv.Atoi(tokens[0].value)
		if err != nil {
			return time.Time{}, true, fmt.Errorf("invalid number %q: %w", tokens[0].value, err)
		}
		return applyOffset(now, n, unit, true), true, nil
	}
	// "<N> <unit> ago" — 3 tokens.
	if len(tokens) == 3 {
		if tokens[0].kind != tokNumber || tokens[1].kind != tokWord || tokens[2].kind != tokWord {
			return time.Time{}, false, nil
		}
		if tokens[2].value != "ago" {
			return time.Time{}, false, nil
		}
		unit, ok := durationUnit(tokens[1].value)
		if !ok {
			return time.Time{}, false, nil
		}
		n, err := strconv.Atoi(tokens[0].value)
		if err != nil {
			return time.Time{}, true, fmt.Errorf("invalid number %q: %w", tokens[0].value, err)
		}
		return applyOffset(now, n, unit, false), true, nil
	}
	return time.Time{}, false, nil
}
