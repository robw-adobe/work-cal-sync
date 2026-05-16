// Package whenparse turns short English phrases describing time
// windows into either a single point in time (an "instant") or a
// half-open [start, end) range. It is used by the meeting-alerter CLI
// to power the --from, --to, --day, and --when flags, and is intended
// to be reusable by any other flag in this repo that takes a time.
//
// # Scope
//
// The grammar is intentionally narrow and English-only. It covers the
// phrase set documented in the meeting-alerter spec (REQ-5):
//
//   - Named instants: now, today, tomorrow, yesterday.
//   - Relative durations: "in N {minutes,hours,days,weeks}",
//     "N {minutes,hours,days,weeks} from now",
//     "N {minutes,hours,days,weeks} ago",
//     "next N …", "last N …".
//   - Weekdays: bare weekday names, "<weekday> at HH:MM",
//     "<weekday> through <weekday>".
//   - Week ranges: "this week", "next week", "last week",
//     "rest of the week".
//   - Open-ended ranges: "until <weekday>", "until <date>",
//     "until <named day>".
//   - Composites: "<instant> through <instant>".
//   - Absolute timestamps: full RFC3339, plus the local-time formats
//     YYYY-MM-DD, YYYY-MM-DDTHH:MM, and YYYY-MM-DD HH:MM.
//
// Phrases are case-insensitive and tolerant of collapsed whitespace.
// Unrecognized input returns a descriptive error including the input
// string. Anything outside this set is deliberately not supported;
// the spec's TODO-2 covers the LLM fallback that would handle the
// long tail.
//
// # The now-injection contract
//
// Every public function takes the current time as an explicit
// parameter. The package never reads the wall clock itself. This
// keeps tests deterministic (pin now to a fixed local Wednesday and
// every weekday-relative phrase has a predictable answer) and lets
// callers feed in a synthesized time when wiring the parser into
// non-real-time contexts. now's location (time.Location) is the
// timezone all day-precision phrases resolve against, so callers
// should pass a now in the user's local timezone.
//
// # Sunday-week convention
//
// Week boundaries are Sunday-start (US default). "this week" is the
// half-open interval [most recent Sunday 00:00, the following Sunday
// 00:00); "next week" and "last week" shift that interval by seven
// days. "rest of the week" is [now, the following Sunday 00:00).
// The half-open shape keeps the last day of the week fully included
// without the off-by-one juggling a closed interval would require.
package whenparse
