package whenparse

import (
	"fmt"
	"strconv"
	"time"
)

// rangeUnitDuration converts a canonical duration unit (as returned
// by durationUnit) into a time.Duration. Unlike applyOffset, the
// range form treats every unit as an exact duration — "next 3 days"
// means 72 hours from now, not midnight-to-midnight on day +3, per
// REQ-5's distinction between instant ("3 days from now" snaps to
// midnight) and range ("next 3 days" is a 72-hour window).
//
// An unrecognised unit (programmer error — durationUnit should have
// rejected it already) returns 0 and false so callers can decline to
// claim the input.
func rangeUnitDuration(unit string) (time.Duration, bool) {
	switch unit {
	case "minute":
		return time.Minute, true
	case "hour":
		return time.Hour, true
	case "day":
		return 24 * time.Hour, true
	case "week":
		return 7 * 24 * time.Hour, true
	}
	return 0, false
}

// parseRelativeDurationRange handles the three-token shapes
// "next N <unit>" and "last N <unit>" where <unit> is one of the
// four duration keywords (minutes, hours, days, weeks). The result
// is a half-open interval whose width is exactly N units treated as
// a wall-clock duration:
//
//	next 3 days     → [now, now + 72h)
//	next 4 hours    → [now, now + 4h)
//	next 30 minutes → [now, now + 30m)
//	last 2 weeks    → [now - 14d, now)
//
// Day and week values intentionally do NOT snap to local midnight
// here — that's the instant form's job. A user asking for "next 3
// days" gets a 72-hour rolling window from this moment, which is
// what the design's grammar reference specifies.
//
// Anything that isn't exactly three tokens of the right shape, or
// whose first word isn't "next"/"last", is left for the next
// handler.
func parseRelativeDurationRange(tokens []token, now time.Time) (time.Time, time.Time, bool, error) {
	if len(tokens) != 3 {
		return time.Time{}, time.Time{}, false, nil
	}
	if tokens[0].kind != tokWord || tokens[1].kind != tokNumber || tokens[2].kind != tokWord {
		return time.Time{}, time.Time{}, false, nil
	}
	leader := tokens[0].value
	if leader != "next" && leader != "last" {
		return time.Time{}, time.Time{}, false, nil
	}
	unit, ok := durationUnit(tokens[2].value)
	if !ok {
		return time.Time{}, time.Time{}, false, nil
	}
	dur, ok := rangeUnitDuration(unit)
	if !ok {
		return time.Time{}, time.Time{}, false, nil
	}
	n, err := strconv.Atoi(tokens[1].value)
	if err != nil {
		return time.Time{}, time.Time{}, true, fmt.Errorf("invalid number %q in %q: %w", tokens[1].value, leader, err)
	}
	span := time.Duration(n) * dur
	if leader == "next" {
		return now, now.Add(span), true, nil
	}
	return now.Add(-span), now, true, nil
}

// parseUntil handles two-token phrases led by the word "until":
//
//	until today       → [now, end of today)        end = midnight+24h
//	until tomorrow    → [now, end of tomorrow)     end = midnight+48h
//	until <weekday>   → [now, end of next occurrence of that weekday)
//	                    If today is the named weekday, that's end of
//	                    today (midnight+24h). Otherwise it's the next
//	                    occurrence's midnight + 24h.
//	until <date>      → [now, end of that local day) (date midnight+24h)
//
// "Until" with a bare RFC3339 / datetime literal is intentionally
// not handled here — those phrases name a specific instant the
// caller can already supply via the composite "<instant> through
// <instant>" form. Keeping until tied to day-precision endpoints
// matches the design's grammar reference.
//
// Anything that isn't a two-token phrase whose first word is "until"
// is left for the next handler.
func parseUntil(tokens []token, now time.Time) (time.Time, time.Time, bool, error) {
	if len(tokens) != 2 {
		return time.Time{}, time.Time{}, false, nil
	}
	if tokens[0].kind != tokWord || tokens[0].value != "until" {
		return time.Time{}, time.Time{}, false, nil
	}
	tok := tokens[1]
	switch tok.kind {
	case tokWord:
		switch tok.value {
		case "today":
			return now, localMidnight(now).Add(24 * time.Hour), true, nil
		case "tomorrow":
			return now, localMidnight(now).Add(48 * time.Hour), true, nil
		}
		if wd, ok := weekdayNames[tok.value]; ok {
			target := nextWeekdayOnOrAfter(localMidnight(now), wd)
			return now, target.Add(24 * time.Hour), true, nil
		}
		return time.Time{}, time.Time{}, true, fmt.Errorf("unknown day %q after \"until\"", tok.value)
	case tokDate:
		parsed, err := time.ParseInLocation("2006-01-02", tok.value, now.Location())
		if err != nil {
			return time.Time{}, time.Time{}, true, fmt.Errorf("invalid date %q after \"until\": %w", tok.value, err)
		}
		return now, parsed.Add(24 * time.Hour), true, nil
	}
	return time.Time{}, time.Time{}, true, fmt.Errorf("unsupported value after \"until\": %q", tok.value)
}
