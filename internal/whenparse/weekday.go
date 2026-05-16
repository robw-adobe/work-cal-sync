package whenparse

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// weekdayNames maps the seven English weekday words the parser
// recognises onto the standard library's time.Weekday constants. The
// lexer lower-cases its input, so all keys are lower case here. Map
// lookups double as a membership test for "is this token a weekday
// name", letting parseWeekday cleanly delegate single-word inputs to
// the bare-weekday branch.
var weekdayNames = map[string]time.Weekday{
	"sunday":    time.Sunday,
	"monday":    time.Monday,
	"tuesday":   time.Tuesday,
	"wednesday": time.Wednesday,
	"thursday":  time.Thursday,
	"friday":    time.Friday,
	"saturday":  time.Saturday,
}

// parseWeekday handles the day-anchored instant phrases that name a
// weekday or use `today`/`tomorrow` together with a wall-clock time:
//
//	monday                        → midnight on the next Monday at-or-after today
//	monday at 14:00               → that Monday's wall clock at 14:00; if today
//	                                is Monday and 14:00 has already passed,
//	                                advance one week
//	today at 14:00                → today's local 14:00 (even if past)
//	tomorrow at 14:00             → tomorrow's local 14:00
//
// `today` and `tomorrow` as bare single-word phrases are claimed
// earlier by parseNamedDay; this handler only sees them in the
// three-token `<word> at HH:MM` shape, so there is no overlap.
func parseWeekday(tokens []token, now time.Time) (time.Time, bool, error) {
	switch len(tokens) {
	case 1:
		return parseBareWeekday(tokens, now)
	case 3:
		return parseDayAtTime(tokens, now)
	}
	return time.Time{}, false, nil
}

// parseBareWeekday resolves a single weekday word to local midnight
// on the next occurrence at or after today. If today already is the
// named weekday, today's midnight wins — "monday" on a Monday means
// today, not seven days from now.
func parseBareWeekday(tokens []token, now time.Time) (time.Time, bool, error) {
	if tokens[0].kind != tokWord {
		return time.Time{}, false, nil
	}
	wd, ok := weekdayNames[tokens[0].value]
	if !ok {
		return time.Time{}, false, nil
	}
	target := nextWeekdayOnOrAfter(localMidnight(now), wd)
	return target, true, nil
}

// parseDayAtTime resolves the three-token `<day> at HH:MM` shape,
// where `<day>` is either a weekday name or one of the bare keywords
// `today`/`tomorrow`. The middle token must literally be the word
// `at`; anything else is left for later handlers.
//
// For weekdays, the rule mirrors parseBareWeekday but anchors to the
// requested wall time. The one wrinkle is the "already passed"
// check: when today is the named weekday and `now` has crossed the
// requested HH:MM, the result advances by seven days so the user
// never gets a result in the past.
func parseDayAtTime(tokens []token, now time.Time) (time.Time, bool, error) {
	if tokens[0].kind != tokWord || tokens[1].kind != tokWord || tokens[2].kind != tokTime {
		return time.Time{}, false, nil
	}
	if tokens[1].value != "at" {
		return time.Time{}, false, nil
	}
	hour, minute, err := parseHHMM(tokens[2].value)
	if err != nil {
		return time.Time{}, true, err
	}
	loc := now.Location()
	day := tokens[0].value
	switch day {
	case "today":
		base := localMidnight(now)
		return time.Date(base.Year(), base.Month(), base.Day(), hour, minute, 0, 0, loc), true, nil
	case "tomorrow":
		base := localMidnight(now).Add(24 * time.Hour)
		return time.Date(base.Year(), base.Month(), base.Day(), hour, minute, 0, 0, loc), true, nil
	}
	wd, ok := weekdayNames[day]
	if !ok {
		return time.Time{}, false, nil
	}
	target := nextWeekdayOnOrAfter(localMidnight(now), wd)
	target = time.Date(target.Year(), target.Month(), target.Day(), hour, minute, 0, 0, loc)
	// "If today is that weekday but HH:MM has already passed, advance
	// one week." We compare to now rather than midnight because the
	// HH:MM is wall-clock time on today's date.
	if now.Weekday() == wd && !target.After(now) {
		target = target.Add(7 * 24 * time.Hour)
	}
	return target, true, nil
}

// nextWeekdayOnOrAfter returns midnight on the soonest day whose
// weekday matches wd, starting from base (which must already be a
// midnight). Same-day wins: if base.Weekday() == wd, base itself is
// returned. The arithmetic uses ((wd - base.Weekday()) + 7) % 7 so
// the result is always in [0,6] days ahead.
func nextWeekdayOnOrAfter(base time.Time, wd time.Weekday) time.Time {
	delta := (int(wd) - int(base.Weekday()) + 7) % 7
	return base.Add(time.Duration(delta) * 24 * time.Hour)
}

// parseHHMM splits an HH:MM token (the lexer already validated the
// shape) into integer hour and minute, rejecting out-of-range values
// the lexer's regex allows. The lexer accepts 1–2 digit hours and
// always 2-digit minutes, so we only have to bounds-check here.
func parseHHMM(s string) (hour, minute int, err error) {
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("whenparse: invalid time %q", s)
	}
	hour, err = strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, fmt.Errorf("whenparse: invalid hour in %q: %w", s, err)
	}
	minute, err = strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0, fmt.Errorf("whenparse: invalid minute in %q: %w", s, err)
	}
	if hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return 0, 0, fmt.Errorf("whenparse: time %q out of range", s)
	}
	return hour, minute, nil
}
