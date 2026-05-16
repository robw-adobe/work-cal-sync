package whenparse

import "time"

// rangeHandler is the signature shared by every handler in the
// ParseRange dispatch chain. matched reports whether this handler
// claimed the input — the dispatcher uses that bit to decide whether
// to fall through to the next handler or surface a parse error from
// this one. err is only meaningful when matched is true; an
// unmatched handler returns the zero values.
type rangeHandler func(tokens []token, now time.Time) (start, end time.Time, matched bool, err error)

// mostRecentSunday returns local midnight on the most recent Sunday
// at or before t. When t falls on a Sunday, it returns midnight of
// that same day (delta of 0). The arithmetic is
// `((weekday - Sunday) + 7) % 7` days back from local midnight, so
// the result is always within the seven days ending at t inclusive.
//
// This is the anchor for every Sunday-start week computation in the
// package; centralising it here keeps the convention in one place.
func mostRecentSunday(t time.Time) time.Time {
	mid := localMidnight(t)
	delta := (int(mid.Weekday()) - int(time.Sunday) + 7) % 7
	return mid.AddDate(0, 0, -delta)
}

// parseWeekRange handles the three two-word phrases that name a
// whole week: "this week", "next week", and "last week". Week
// boundaries are Sunday-start (US default), so the windows are
//
//	this week → [mostRecentSunday(now), mostRecentSunday(now)+7d)
//	next week → [mostRecentSunday(now)+7d, mostRecentSunday(now)+14d)
//	last week → [mostRecentSunday(now)-7d, mostRecentSunday(now))
//
// Anything that is not exactly two tokens of the right shape, or
// whose first word is something other than this/next/last, is left
// for the next handler.
func parseWeekRange(tokens []token, now time.Time) (time.Time, time.Time, bool, error) {
	if len(tokens) != 2 || tokens[0].kind != tokWord || tokens[1].kind != tokWord {
		return time.Time{}, time.Time{}, false, nil
	}
	if tokens[1].value != "week" {
		return time.Time{}, time.Time{}, false, nil
	}
	sunday := mostRecentSunday(now)
	switch tokens[0].value {
	case "this":
		return sunday, sunday.AddDate(0, 0, 7), true, nil
	case "next":
		return sunday.AddDate(0, 0, 7), sunday.AddDate(0, 0, 14), true, nil
	case "last":
		return sunday.AddDate(0, 0, -7), sunday, true, nil
	}
	return time.Time{}, time.Time{}, false, nil
}

// parseRestOfWeek handles "rest of the week" and "rest of this
// week", both of which produce the half-open interval
// `[now, next Sunday 00:00)`. The half-open shape is deliberate: it
// keeps the last day of the week fully included without any
// off-by-one juggling that a closed interval would require, and it
// matches the rest of the package's range conventions.
//
// Both phrases are exactly four words, so the shape check is rigid:
// any input that is not four word-tokens, or whose first/second/last
// words are wrong, falls through to the next handler. The third
// slot accepts either "the" or "this".
func parseRestOfWeek(tokens []token, now time.Time) (time.Time, time.Time, bool, error) {
	if len(tokens) != 4 {
		return time.Time{}, time.Time{}, false, nil
	}
	for _, tok := range tokens {
		if tok.kind != tokWord {
			return time.Time{}, time.Time{}, false, nil
		}
	}
	if tokens[0].value != "rest" || tokens[1].value != "of" || tokens[3].value != "week" {
		return time.Time{}, time.Time{}, false, nil
	}
	if tokens[2].value != "the" && tokens[2].value != "this" {
		return time.Time{}, time.Time{}, false, nil
	}
	end := mostRecentSunday(now).AddDate(0, 0, 7)
	return now, end, true, nil
}
