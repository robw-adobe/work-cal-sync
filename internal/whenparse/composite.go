package whenparse

import (
	"fmt"
	"time"
)

// parseWeekdayRange handles the three-token shape
// "<weekday> through <weekday>". Both endpoints anchor to the next
// occurrence of the named weekday, so the window starts at local
// midnight on that next-occurrence day. The end is the start of the
// day AFTER the second weekday, expressed as
//
//	end = start + ((endWeekday - startWeekday + 7) % 7 + 1) * 24h
//
// which keeps the span inside a single Sunday-to-Sunday week and
// fully includes the named end day. For example, on a Wednesday the
// phrase "monday through friday" resolves to
// `[next Mon 00:00, next Sat 00:00)` — the same Mon→Fri week
// containing both endpoints. The bare single-token "<weekday>" case
// is left to ParseRange's instant-promotion fallback (parseWeekday
// returns midnight on the next occurrence, which promotes cleanly
// to a 24-hour window).
//
// Anything that isn't exactly three tokens of the right shape, or
// whose middle word isn't "through", is left for the next handler.
func parseWeekdayRange(tokens []token, now time.Time) (time.Time, time.Time, bool, error) {
	if len(tokens) != 3 {
		return time.Time{}, time.Time{}, false, nil
	}
	if tokens[0].kind != tokWord || tokens[1].kind != tokWord || tokens[2].kind != tokWord {
		return time.Time{}, time.Time{}, false, nil
	}
	if tokens[1].value != "through" {
		return time.Time{}, time.Time{}, false, nil
	}
	startWD, ok := weekdayNames[tokens[0].value]
	if !ok {
		return time.Time{}, time.Time{}, false, nil
	}
	endWD, ok := weekdayNames[tokens[2].value]
	if !ok {
		return time.Time{}, time.Time{}, false, nil
	}
	start := nextWeekdayOnOrAfter(localMidnight(now), startWD)
	// (endWD - startWD + 7) % 7 lands on the same-week offset; the
	// extra +1 day promotes the half-open interval past the named
	// end weekday so the range fully includes it.
	offset := (int(endWD)-int(startWD)+7)%7 + 1
	end := start.AddDate(0, 0, offset)
	return start, end, true, nil
}

// parseComposite handles "<instant> through <instant>" and the
// "<instant> to <instant>" shape when neither side begins with one
// of the range-leader words (from / through / until). Each side is
// parsed via parseInstantTokens, and the result is the half-open
// interval `[left, right)`. When right is not strictly after left,
// returns a descriptive error rather than fabricating an empty or
// negative window.
//
// matched is true when the splitter recognises the phrase shape but
// the surrounding parse failed (e.g. one side could not be parsed,
// or right ≤ left); in that case err carries the diagnosis. matched
// is false when the phrase contains no recognisable composite
// separator at all, leaving the caller free to try other strategies
// (instant promotion, etc.).
func parseComposite(tokens []token, now time.Time) (time.Time, time.Time, bool, error) {
	sepIdx, sepWord := findCompositeSeparator(tokens)
	if sepIdx < 0 {
		return time.Time{}, time.Time{}, false, nil
	}
	left := tokens[:sepIdx]
	right := tokens[sepIdx+1:]
	if len(left) == 0 || len(right) == 0 {
		return time.Time{}, time.Time{}, true,
			fmt.Errorf("composite %q is missing one side", sepWord)
	}
	start, err := parseInstantTokens(left, now)
	if err != nil {
		return time.Time{}, time.Time{}, true,
			fmt.Errorf("left side of %q: %w", sepWord, err)
	}
	end, err := parseInstantTokens(right, now)
	if err != nil {
		return time.Time{}, time.Time{}, true,
			fmt.Errorf("right side of %q: %w", sepWord, err)
	}
	if !end.After(start) {
		return time.Time{}, time.Time{}, true,
			fmt.Errorf("end (%s) is not after start (%s)",
				end.Format(time.RFC3339), start.Format(time.RFC3339))
	}
	return start, end, true, nil
}

// findCompositeSeparator scans tokens for the splitter word that
// makes the phrase a composite range. "through" is always a valid
// separator. "to" only counts when the phrase doesn't already begin
// with one of the range-leader words (from / through / until) — that
// way phrases like "from monday to friday" or "until tuesday" stay
// claimed by their dedicated handlers (or by the leader rule) rather
// than being shredded into instants. When neither separator is
// present, sepIdx is -1.
//
// The first matching position wins so a phrase like "tomorrow
// through friday through saturday" resolves left-to-right; we don't
// try to be clever about nested composites because none of the
// supported phrases require it.
func findCompositeSeparator(tokens []token) (int, string) {
	for i, tok := range tokens {
		if tok.kind != tokWord {
			continue
		}
		if tok.value == "through" {
			return i, "through"
		}
	}
	if len(tokens) > 0 && tokens[0].kind == tokWord {
		switch tokens[0].value {
		case "from", "through", "until":
			return -1, ""
		}
	}
	for i, tok := range tokens {
		if tok.kind != tokWord {
			continue
		}
		if tok.value == "to" {
			return i, "to"
		}
	}
	return -1, ""
}
