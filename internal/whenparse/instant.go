package whenparse

import (
	"fmt"
	"strings"
	"time"
)

// instantHandler is the signature shared by every handler in the
// ParseInstant dispatch chain. matched reports whether this handler
// claimed the input — the dispatcher uses that bit to decide whether
// to fall through to the next handler or surface a parse error from
// this one. err is only meaningful when matched is true; an
// unmatched handler returns the zero values.
type instantHandler func(tokens []token, now time.Time) (t time.Time, matched bool, err error)

// parseNamedDay handles the four bare keywords that name a single
// instant: "now", "today", "tomorrow", "yesterday". "now" returns the
// caller's now verbatim; the other three snap to local midnight on
// the day they refer to. Anything longer than one word, or one word
// that is not in this set, is left for the next handler.
func parseNamedDay(tokens []token, now time.Time) (time.Time, bool, error) {
	if len(tokens) != 1 || tokens[0].kind != tokWord {
		return time.Time{}, false, nil
	}
	switch tokens[0].value {
	case "now":
		return now, true, nil
	case "today":
		return localMidnight(now), true, nil
	case "tomorrow":
		return localMidnight(now).Add(24 * time.Hour), true, nil
	case "yesterday":
		return localMidnight(now).Add(-24 * time.Hour), true, nil
	}
	return time.Time{}, false, nil
}

// parseAbsolute handles the supported absolute timestamp shapes: full
// RFC3339 plus the local-time shorthands YYYY-MM-DD,
// YYYY-MM-DDTHH:MM, YYYY-MM-DDTHH:MM:SS, and YYYY-MM-DD HH:MM. The
// lexer lower-cases its input, so the canonical RFC3339 'T' and 'Z'
// arrive here as 't' and 'z'; we upper-case them before handing the
// string to time.Parse so the standard layouts match. The local-time
// shorthands are parsed with time.ParseInLocation using now's
// location, so the user's wall time resolves in the user's timezone
// rather than UTC.
func parseAbsolute(tokens []token, now time.Time) (time.Time, bool, error) {
	if len(tokens) != 1 {
		return time.Time{}, false, nil
	}
	tok := tokens[0]
	switch tok.kind {
	case tokRFC3339:
		// time.RFC3339 demands upper-case T and Z; the lexer preserved
		// the rest of the string verbatim, so a simple replace gives
		// the canonical form.
		s := strings.ReplaceAll(tok.value, "t", "T")
		s = strings.ReplaceAll(s, "z", "Z")
		parsed, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return time.Time{}, true, fmt.Errorf("whenparse: invalid RFC3339 timestamp %q: %w", tok.value, err)
		}
		return parsed, true, nil
	case tokDateTime:
		// The lexer accepts variants with and without seconds, joined
		// by either 't' or a single space. Upper-case the 't' (if any)
		// so the standard layouts apply, then try them in decreasing
		// specificity until one matches.
		s := strings.Replace(tok.value, "t", "T", 1)
		layouts := []string{
			"2006-01-02T15:04:05",
			"2006-01-02T15:04",
			"2006-01-02 15:04",
		}
		for _, layout := range layouts {
			if parsed, err := time.ParseInLocation(layout, s, now.Location()); err == nil {
				return parsed, true, nil
			}
		}
		return time.Time{}, true, fmt.Errorf("whenparse: invalid datetime literal %q", tok.value)
	case tokDate:
		parsed, err := time.ParseInLocation("2006-01-02", tok.value, now.Location())
		if err != nil {
			return time.Time{}, true, fmt.Errorf("whenparse: invalid date literal %q: %w", tok.value, err)
		}
		return parsed, true, nil
	}
	return time.Time{}, false, nil
}

// localMidnight returns 00:00:00 on the local calendar day of t,
// preserving t's location. Used by every day-precision handler so the
// resolution rule lives in exactly one place.
func localMidnight(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location())
}
