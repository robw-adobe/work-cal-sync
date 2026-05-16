# Implementation Plan: meeting-alerter and natural-language time windows

## Overview

Convert the feature design into a series of prompts for a code-generation LLM that will implement each step with incremental progress. Make sure that each prompt builds on the previous prompts, and ends with wiring things together. There should be no hanging or orphaned code that isn't integrated into a previous step. Focus ONLY on tasks that involve writing, modifying, or testing code.

The work splits cleanly into three groups:

1. Build `internal/whenparse` (REQ-5) as a self-contained package with `ParseInstant` and `ParseRange`, then wire it into `cmd/meeting-alerter/list` so the existing `--from`/`--to`/`--day` flags accept the new grammar and a new `--when` flag is recognised.
2. Add persisted notification state to `meeting-alerter watch` (REQ-6) so restarts don't re-fire alerts for meetings still in the lookahead window.
3. Add `meeting-alerter install` and `uninstall` subcommands (REQ-4) that generate, load, and remove the launchd plist, mirroring the pattern in `internal/sync/plist.go`.

REQ-1, REQ-2, REQ-3, REQ-7 are already implemented per the requirements doc; this plan only covers the remaining gaps.

## Tasks

- [x] 1. Scaffold `internal/whenparse` and build the input pipeline
  - [x] 1.1 Create the package skeleton
    - Create `internal/whenparse/whenparse.go` with the package doc, public `ParseInstant(phrase string, now time.Time) (time.Time, error)` and `ParseRange(phrase string, now time.Time) (start, end time.Time, err error)` signatures returning a sentinel "not implemented" error
    - Create `internal/whenparse/doc.go` describing the grammar's scope, the `now`-injection contract, and the Sunday-week convention
    - _Requirements: REQ-5 (public API contract; case-insensitive; descriptive error)_

  - [x] 1.2 Implement `normalize` and `tokenize`
    - Add `normalize(s string) string` (lower-case, collapse whitespace, replace `thru`→`through`, `&`→`and`)
    - Add `tokenize(s string) []token` recognising compound tokens (`YYYY-MM-DD`, `HH:MM`, RFC3339, integer literals, bare words)
    - Define an internal `token` struct with `kind` and `value` fields covering: word, number, date, time, datetime, RFC3339, punctuation
    - _Requirements: REQ-5 (case-insensitive, whitespace collapse, recognise existing local-time formats)_

  - [x] 1.3 Write unit tests for `normalize` and `tokenize`
    - Cover whitespace collapsing, case folding, synonym substitution, compound-token recognition, mixed punctuation
    - _Requirements: REQ-5 (case-insensitive, whitespace collapse)_

- [x] 2. Implement instant handlers in `whenparse`
  - [x] 2.1 Implement `parseNamedDay` and `parseAbsolute`, plus `ParseInstant` dispatch
    - `parseNamedDay`: `now` (current instant), `today`/`tomorrow`/`yesterday` (snap to local midnight)
    - `parseAbsolute`: RFC3339, `2006-01-02T15:04:05`, `2006-01-02T15:04`, `2006-01-02 15:04`, `2006-01-02` (local midnight)
    - Wire dispatch in `ParseInstant` so unknown phrases return an error including the input string
    - _Requirements: REQ-5 (instant-handler contract; existing local-time formats; descriptive error)_

  - [x] 2.2 Implement `parseRelativeDuration` and `parseNumberLeading` for instants
    - `in N {minutes,hours,days,weeks}`: day/week values snap to local midnight on day +N; hour/minute values produce now + duration
    - `N {minutes,hours,days,weeks} from now`: same semantics as `in N …`
    - `N {minutes,hours,days,weeks} ago`: mirror of `from now`, going backward
    - Reject range-only forms (e.g. `next 3 days`) with a clear error explaining they're valid for `ParseRange` only
    - _Requirements: REQ-5 (`in N …`, `N … from now`, `N … ago`; "3 days from now" snaps to midnight on day +3)_

  - [x] 2.3 Implement `parseWeekday` for instants
    - Bare weekday names (`monday`…`sunday`) resolve to local midnight on the next occurrence at or after today
    - `<weekday> at HH:MM` resolves to that wall time on the next occurrence; if today is that weekday but `HH:MM` has already passed, advance one week
    - `today at HH:MM` and `tomorrow at HH:MM` resolve to that local wall time
    - _Requirements: REQ-5 (weekday names; "weekday at HH:MM"; "today at HH:MM"; "tomorrow at HH:MM")_

  - [x] 2.4 Write table-driven unit tests for `ParseInstant`
    - Pin `now` to a fixed local Wednesday; cover every example in the design's grammar reference plus edge cases (weekday already passed today, time-of-day clamps, RFC3339 round-trip)
    - Assert the error path returns a message containing the input phrase
    - _Requirements: REQ-5 (`ParseInstant` acceptance criteria; descriptive errors)_

- [x] 3. Implement range handlers in `whenparse`
  - [x] 3.1 Implement `parseWeekRange` and `parseRestOfWeek`
    - `this week`: `[most recent Sunday 00:00, next Sunday 00:00)` (Sun-start)
    - `next week`: the following Sunday→Sunday window
    - `last week`: the prior Sunday→Sunday window
    - `rest of the week` / `rest of this week`: `[now, next Sunday 00:00)` (the half-open interval keeps the last day fully included)
    - _Requirements: REQ-5 (`this/next/last week`; `rest of the week`; Sunday-start)_

  - [x] 3.2 Implement range forms of `parseRelativeDuration` and `parseUntil`
    - `next N {minutes,hours,days,weeks}`: `[now, now + N units)`
    - `last N {minutes,hours,days,weeks}`: `[now − N units, now)`
    - `until <weekday>`: `[now, end of next occurrence of that weekday)`
    - `until <date>`: `[now, end of that local day)`
    - `until <named day>` (today/tomorrow): `[now, end of that day)`
    - _Requirements: REQ-5 (`next/last N units`; `until <weekday>`; `until <date>`)_

  - [x] 3.3 Implement weekday ranges and composite handling, then wire `ParseRange`
    - `<weekday>` alone: full local day window
    - `<weekday> through <weekday>`: clamp forward across the same week so end is the start of the day after the second weekday
    - Composite `<instant> through <instant>` (and `<instant> to <instant>` when neither side is `from`/`through`/`until`): split, recursively parse each side via `ParseInstant`, return `[left, right)`; error when `right` is not after `left`
    - Promote any single-instant phrase that is day-precision (today/tomorrow/yesterday/weekday/YYYY-MM-DD) to a 24-hour local-day window when used in `ParseRange`
    - Ensure `ParseRange` dispatches to all the handlers above and falls back to instant-promotion for non-range phrases
    - _Requirements: REQ-5 (composite `<instant> through <instant>`; `<weekday> through <weekday>`; instant→24-hour-window promotion)_

  - [x] 3.4 Write table-driven unit tests for `ParseRange`
    - Cover every example in the design's grammar reference: `today`/`tomorrow` as ranges, `next 3 days` (72h), `in 3 days`/`3 days from now` (24-hour window on day +3), `this week`/`next week`/`last week`, `rest of the week`, `monday through friday`, `until friday`, `2026-05-25` as a full day, composite `tomorrow through friday`, and the error path for `tomorrow through yesterday`
    - Pin `now` to a fixed local Wednesday so weekday math is deterministic
    - _Requirements: REQ-5 (`ParseRange` acceptance criteria; "3 days from now" vs "next 3 days" distinction)_

- [x] 4. Checkpoint - `internal/whenparse` complete
  - Ensure all tests pass, ask the user if questions arise.

- [x] 5. Wire `whenparse` into `meeting-alerter list`
  - [x] 5.1 Add `--when` flag and replace `parseDayWindow` / `parseFlexibleTime`
    - Extend the flag-extraction loop in `parseListWindowAt` to recognise `--when`/`--when=`
    - Reject `--when` combined with `--from`/`--to`/`--day`/`--minutes`
    - Route `--when` and `--day` through `whenparse.ParseRange`; route `--from`/`--to` through `whenparse.ParseInstant`
    - Keep `--minutes` as the integer-only shortcut (no parser involvement) and the no-flags default of `[now, now + LookaheadMinutes)`
    - Delete the now-unused `parseDayWindow` and `parseFlexibleTime` helpers
    - Update the inline `listUsage` string and `printUsage` to document the new `--when` flag and the natural-language phrases
    - _Requirements: REQ-2 (NL flags); REQ-5 (single grammar across `--from`/`--to`/`--day`/`--when`)_

  - [x] 5.2 Extend `TestParseListWindow` for natural-language phrases
    - Add cases for `--when "today"`, `--when "tomorrow"`, `--when "next 3 days"`, `--when "monday through friday"`, `--when "rest of the week"`, `--from tomorrow --to "three days from now"`
    - Add error cases: `--when` combined with another window flag, unparseable phrase
    - Confirm existing `--day today` / `--day tomorrow` / `--day YYYY-MM-DD` cases still pass through the new code path unchanged
    - _Requirements: REQ-2 (NL flags); REQ-5 (acceptance criteria via the CLI surface)_

- [x] 6. Persisted notification state for `watch`
  - [x] 6.1 Add a state-file module in `cmd/meeting-alerter`
    - Create `cmd/meeting-alerter/notified.go` with a `notifiedState` struct (`Version int`, `Entries []notifiedEntry{ExternalID string; MeetingStartUnix int64}`)
    - `loadNotifiedState() (*notifiedState, error)`: read `~/.config/meeting-alerter/notified.json`, return empty state when the file is missing, return empty state with a warning log when the file fails to parse
    - `saveNotifiedState(s *notifiedState) error`: marshal with indent, write atomically (sibling `*.tmp` then `os.Rename`), mode `0600`
    - `(s *notifiedState) Has(id string) bool`, `(s *notifiedState) Mark(id string, start time.Time)`, `(s *notifiedState) Prune(now time.Time)` (drop entries with `MeetingStartUnix < now − 1h`)
    - _Requirements: REQ-6 (state file location, schema, atomic write, prune rule)_

  - [x] 6.2 Replace the in-memory `notified` map in `runWatch` with the persisted state
    - Load state on `watch` startup before the first `check()` call
    - In `check()`, replace `notified[ev.ExternalID]` lookups with `state.Has(ev.ExternalID)`, replace assignment with `state.Mark(...)` followed by `saveNotifiedState(state)` (atomic write happens inside save)
    - Call `state.Prune(now)` at the top of each sweep so the file does not grow unbounded
    - Remove the now-redundant `knownToFuture` garbage-collection helper
    - Log a `watch: state loaded` line on startup (entry count) and a `watch: state pruned` line when entries are dropped
    - _Requirements: REQ-3 (single notification per meeting per watch lifetime — now persistent); REQ-6 (read on startup, write after each notification, prune each sweep)_

  - [x] 6.3 Write unit tests for the state module
    - Round-trip save/load via a temp directory (override `configPath` or use a constructor that takes an explicit path)
    - Atomic-write behaviour: simulate failure between tmp write and rename, assert the existing file is untouched
    - Prune: build a state with mixed past and future `MeetingStartUnix`, prune at a fixed `now`, assert only the past-by-more-than-1-hour entries are dropped
    - Corrupt-file handling: write invalid JSON, assert load returns an empty state without error
    - _Requirements: REQ-6 (atomic write, prune rule, version field)_

- [x] 7. Checkpoint - `watch` state persistence complete
  - Ensure all tests pass, ask the user if questions arise.

- [x] 8. `meeting-alerter install` / `uninstall`
  - [x] 8.1 Create the plist generator
    - Create `cmd/meeting-alerter/plist.go` with a `text/template`-based `generatePlist(bundleBinary, logPath string) []byte`
    - Use the launchd label `tel.dead.meeting-alerter` (matches the design)
    - Set `RunAtLoad=true`, `KeepAlive=true`; `ProgramArguments` is `[bundleBinary, "watch"]`
    - Set `StandardOutPath`/`StandardErrorPath` to `logPath`
    - XML-escape every templated value via `html.EscapeString` (mirror `internal/sync/plist.go`)
    - Add `plistPath() (string, error)` returning `~/Library/LaunchAgents/tel.dead.meeting-alerter.plist`
    - Add `bundleBinaryPath() (string, error)` returning `~/Applications/meeting-alerter.app/Contents/MacOS/meeting-alerter`, falling back to `/Applications/...` like `findBundlePath` does, and erroring with a clear "run `make install-meeting-alerter` first" message when neither exists
    - _Requirements: REQ-4 (plist points at the bundle path; KeepAlive/RunAtLoad; label)_

  - [x] 8.2 Implement install/uninstall helpers (file + launchctl)
    - In the same file, add `installPlist(data []byte) error` (atomic write into `~/Library/LaunchAgents`, mode `0644`, dir mode `0755`)
    - Add `removePlist() error` (idempotent — missing file is not an error)
    - Add `loadJob() error` and `unloadJob() error` invoking `launchctl load|unload <plist>`; `unloadJob` returns nil when the plist is missing or the job is "not loaded" (copy the not-loaded-message detection from `internal/sync/plist.go` so the two CLIs stay independent)
    - Plumb a `runLaunchctl` package-level var so tests can stub it
    - _Requirements: REQ-4 (idempotent install; clean unload)_

  - [x] 8.3 Add `runInstall` / `runUninstall` subcommands and dispatch
    - `runInstall(args)`: trigger `runSetup` when no config exists; resolve the bundle binary path; render the plist; `unloadJob()` then `installPlist(data)` then `loadJob()` so re-running install is idempotent; print the resulting plist path and the log path on success
    - `runUninstall(args)`: prompt the user with a `[y/N]` confirmation; on yes, call `unloadJob()`, `removePlist()`, then `os.RemoveAll(~/.config/meeting-alerter/)`; do **not** touch the bundle, the binary, or the log file
    - Add `case "install":` and `case "uninstall":` to the `main` switch and document both in `printUsage`
    - _Requirements: REQ-4 (install triggers setup when needed; uninstall confirms then removes plist and config; preserves bundle, binary, calendar)_

  - [x] 8.4 Write unit tests for the plist generator and launchctl plumbing
    - Snapshot test for `generatePlist`: assert label, `ProgramArguments` array contents, `RunAtLoad`/`KeepAlive` values, log path placement, XML-escaping of an input containing `&` and `"`
    - Stub `runLaunchctl` and assert `loadJob`/`unloadJob` invoke the right arguments and that `unloadJob` swallows the "not loaded" error variants
    - Round-trip `installPlist` + `removePlist` against a temp `HOME` directory; assert the file ends at mode `0644` and that re-running `removePlist` is a no-op
    - _Requirements: REQ-4 (idempotent install; clean unload)_

- [x] 9. Final checkpoint - Ensure all tests pass
  - Ensure all tests pass, ask the user if questions arise.
  - Run `go vet ./...` and `go test ./...` from the repo root and confirm both are clean.

## Notes

- All tasks in this plan are required, including the test tasks. Tests ship alongside the production code they cover and must pass before each checkpoint.
- Each task references the requirement it satisfies for traceability back to `requirements.md`.
- The design has no "Correctness Properties" section, so this plan uses table-driven unit tests rather than property-based tests. The deterministic-`now` injection in `whenparse` makes the table tests fully reproducible without any randomness layer.
- `internal/whenparse` lands first (tasks 1–4) because both the `list` wiring and any future flag in this repo depend on it. Persistent state (task 6) and `install`/`uninstall` (task 8) are independent of the parser and of each other; they are sequenced separately so each can ship as a standalone change if needed.
- Out of scope per the requirements doc: localising the parser, the LLM `--ai` mode (TODO-2), and the Kiro-skill wrapper (TODO-1). These are deliberately not in the dependency graph.

## Task Dependency Graph

```json
{
  "waves": [
    { "id": 0, "tasks": ["1.1", "6.1", "8.1"] },
    { "id": 1, "tasks": ["1.2", "8.2"] },
    { "id": 2, "tasks": ["1.3", "2.1", "8.3"] },
    { "id": 3, "tasks": ["2.2", "2.3", "8.4"] },
    { "id": 4, "tasks": ["2.4", "3.1", "3.2"] },
    { "id": 5, "tasks": ["3.3"] },
    { "id": 6, "tasks": ["3.4", "5.1"] },
    { "id": 7, "tasks": ["5.2", "6.2"] },
    { "id": 8, "tasks": ["6.3"] }
  ]
}
```
