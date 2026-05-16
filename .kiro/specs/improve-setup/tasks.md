# Implementation Plan: Rewrite in Go with Improved Setup

## Overview

This plan reflects the as-built Go implementation that ships alongside the original Python `work-cal-sync.py`. It does **not** cover `cmd/meeting-alerter`, which is tracked in a separate spec.

The Go implementation is a single binary (`cmd/work-cal-sync`) plus a small diagnostic helper (`cmd/ekprobe`). Code is organized as:

- `pkg/eventkit/` — cgo bridge to EventKit.framework (exported because the diagnostic binary uses it too)
- `internal/sync/` — config, caldav, ical, keyring, plist, prompt, url, wizard, diff, managed, sync engine
- `cmd/work-cal-sync/main.go` — subcommand dispatch and bundle-routing helpers

The most important late-stage discovery was that macOS TCC will not grant Calendar access to a bare binary. Sync works only when the binary runs inside a code-signed `.app` bundle, launched via Launch Services. The bundle-routing subcommands (`request-access`, `list-calendars-internal`, `fetch-events-internal`) and the `make app` / `make install-app` targets exist for this reason.

## Tasks

- [x] 1. Project scaffolding
  - [x] 1.1 Initialize Go module: `github.com/djdead/work-cal-sync`
  - [x] 1.2 Create directory structure: `cmd/work-cal-sync/`, `cmd/ekprobe/`, `pkg/eventkit/`, `internal/sync/`
  - [x] 1.3 Create Makefile with `build`, `install`, `app`, `install-app`, `clean` targets
  - [x] 1.4 Add `.gitignore` for binaries, `.app` bundles, and build artifacts
  - [x] 1.5 Add build constraint `//go:build darwin` to all Go files

- [x] 2. EventKit cgo bridge (`pkg/eventkit/`)
  - [x] 2.1 ObjC bridge (`eventkit.m`, `eventkit.h`) with extern "C" entry points: request access, list calendars (filtered to Exchange/O365), fetch events in time range
  - [x] 2.2 Go layer (`eventkit.go`) with `Calendar` and `Event` structs, `RequestAccess`, `AuthorizationStatus`, `ListExchangeCalendars`, `FetchEvents`
  - [x] 2.3 Authorization flow with timeout
  - [x] 2.4 NSDate ↔ time.Time conversion
  - [x] 2.5 `Info.plist` with `NSCalendarsFullAccessUsageDescription` for the .app bundle

- [x] 3. Config (`internal/sync/config.go`)
  - [x] 3.1 `Load`, `Save`, `Path` helpers
  - [x] 3.2 Directory `0700`, file `0600`, atomic write via temp file + rename
  - [x] 3.3 `Config` struct with JSON tags including `work_calendar_id`

- [x] 4. CalDAV client (`internal/sync/caldav.go`, `ical.go`, `managed.go`)
  - [x] 4.1 Wrap `github.com/emersion/go-webdav` for connect, list calendars, fetch, create, update, delete
  - [x] 4.2 Build VCALENDAR/VEVENT via `github.com/emersion/go-ical` with `X-WORK-CAL-ID` and `X-WORK-CAL-MODIFIED` properties
  - [x] 4.3 Parse managed events from CalDAV into a map keyed by `X-WORK-CAL-ID`

- [x] 5. Sync engine (`internal/sync/sync.go`, `diff.go`)
  - [x] 5.1 Fetch work events from EventKit (via injected `FetchEventKit` hook so the main binary can route through the bundle)
  - [x] 5.2 Fetch managed events from CalDAV
  - [x] 5.3 Diff: create / update (by `X-WORK-CAL-MODIFIED`) / delete
  - [x] 5.4 Structured `slog` output with counts and per-event actions

- [x] 6. Wizard (`internal/sync/wizard.go`, `prompt.go`, `url.go`, `keyring.go`)
  - [x] 6.1 Interactive prompts via `Prompter` (stdin/stdout, password via terminal echo-off)
  - [x] 6.2 Numbered list selection helper
  - [x] 6.3 HTTPS validation (loopback hosts allowed)
  - [x] 6.4 Reuse-existing-values flow when config already present
  - [x] 6.5 Save config and store password via `github.com/zalando/go-keyring`

- [x] 7. launchd plist (`internal/sync/plist.go`)
  - [x] 7.1 Generate plist from a Go `text/template` string with XML escaping
  - [x] 7.2 `Generate`, `InstallPlist` (atomic), `LoadJob`, `UnloadJob` (idempotent), `RemovePlist` (idempotent), `PlistPath`, `Label`
  - [x] 7.3 Label `tel.dead.work-cal-sync.go` to coexist with the Python version
  - [x] 7.4 Plist values: `StartInterval=900`, `RunAtLoad=false`, `KeepAlive=false`, log to `~/Library/Logs/work-cal-sync.log`

- [x] 8. `.app` bundle and bundle routing
  - [x] 8.1 `make app` produces a code-signed `work-cal-sync.app/` with `Contents/Info.plist`, `Contents/MacOS/work-cal-sync`, `Contents/PkgInfo`
  - [x] 8.2 `make install-app` copies bundle to `~/Applications/`
  - [x] 8.3 `CODESIGN_IDENTITY` auto-detected (first `Apple Development:`) with ad-hoc `-` fallback
  - [x] 8.4 Hidden subcommands `request-access`, `list-calendars-internal`, `fetch-events-internal` for in-bundle execution
  - [x] 8.5 `findBundlePath`, `runViaBundle`, `listCalendarsViaBundle`, `fetchEventsViaBundle` helpers in main; results returned via JSON in temp files
  - [x] 8.6 Clear error message when bundle is missing ("Run `make install-app` to install the bundle")

- [x] 9. Main entry point (`cmd/work-cal-sync/main.go`)
  - [x] 9.1 Subcommand dispatch on `os.Args[1]`; unknown args fall through to sync
  - [x] 9.2 No-arg default: run sync (the launchd path)
  - [x] 9.3 `setup`: load existing config, run wizard with bundle-routed EventKit and CalDAV adapters
  - [x] 9.4 `install`: resolve binary path, run setup if no config, generate + install plist, unload-then-load for idempotence
  - [x] 9.5 `uninstall`: confirm (default no), unload, remove plist, remove config dir, print Keychain removal command
  - [x] 9.6 `status`: print config (no password), launchd state, last 20 log lines
  - [x] 9.7 `help` / `-h` / `--help`: print usage to stdout
  - [x] 9.8 `-v` / `-q` verbosity flags with TTY-aware default via `golang.org/x/term`
  - [x] 9.9 Centralized `slog` text logger to stderr

- [x] 10. Diagnostic helper (`cmd/ekprobe/`)
  - [x] 10.1 `main.go` and ObjC bridge (`probe.m`)
  - [x] 10.2 Reports auth status, requests access, lists Exchange/O365 calendars

- [x] 11. Tests
  - [x] 11.1 Unit tests for config, caldav, diff, ical, keyring, managed, plist, prompt, url, wizard, sync, main
  - [x] 11.2 Test hooks: `runLaunchctl` is a package var so tests can stub launchctl
  - [x] 11.3 `Engine` exposes injectable `FetchEventKit`, `FetchCalDAV`, `PutCalDAV`, `DeleteCalDAV` for table tests

- [x] 12. Documentation
  - [x] 12.1 `README.md` updated with both Python and Go install paths
  - [x] 12.2 `docs/architecture.md` describes the bundle-routing approach and module layout
  - [x] 12.3 `docs/user-guide.md` walks through setup → install → status
  - [x] 12.4 `docs/troubleshooting.md` covers TCC issues and `ekprobe` usage
  - [x] 12.5 Migration note for Python users (stop Python launchd job, then `setup` + `install`)

- [ ] 13. Verification and release
  - [x] 13.1 `go build ./cmd/work-cal-sync` succeeds
  - [ ] 13.2 `go vet ./...` clean across the whole module
  - [x] 13.3 Manual test: install, setup, run sync, status, uninstall against a local Radicale instance
  - [ ] 13.4 Tag a v0.1.0 release once verification is green

## Task Dependency Graph

Tasks are organized into waves. Tasks in the same wave can be executed in parallel; later waves depend on earlier ones.

```json
{
  "waves": [
    {
      "wave": 1,
      "tasks": [1],
      "description": "Scaffolding before any code"
    },
    {
      "wave": 2,
      "tasks": [2, 3, 4],
      "description": "Foundational packages: EventKit bridge, config, CalDAV client (parallel)"
    },
    {
      "wave": 3,
      "tasks": [5, 6, 7],
      "description": "Sync engine, wizard, launchd plist (parallel; depend on wave 2)"
    },
    {
      "wave": 4,
      "tasks": [8],
      "description": "App bundle and bundle-routing helpers (depend on EventKit bridge from wave 2)"
    },
    {
      "wave": 5,
      "tasks": [9],
      "description": "Main entry point ties wizard, plist, sync, and bundle routing into subcommands"
    },
    {
      "wave": 6,
      "tasks": [10, 11],
      "description": "Diagnostic helper and tests (parallel; both depend on wave 5)"
    },
    {
      "wave": 7,
      "tasks": [12],
      "description": "Documentation"
    },
    {
      "wave": 8,
      "tasks": [13],
      "description": "Final verification and release"
    }
  ]
}
```

## Notes

- The Python implementation (`work-cal-sync.py`, `setup.sh`, `tel.dead.work-cal-sync.plist`) stays in the repo unchanged. Both versions coexist via different launchd labels (`tel.dead.work-cal-sync` for Python, `tel.dead.work-cal-sync.go` for Go).
- cgo is required for the EventKit bridge. Keychain access uses `github.com/zalando/go-keyring` instead of a custom Security.framework bridge.
- TCC requires a code-signed `.app` bundle with `NSCalendarsFullAccessUsageDescription`. Running the bare binary works for `setup`, `install`, and `status`, but EventKit-touching paths re-invoke the bundle via Launch Services.
- Subcommand dispatch uses standard library only (no `cobra` / `urfave-cli`).
- `cmd/meeting-alerter/` is **out of scope** for this spec; it is tracked separately at `.kiro/specs/meeting-alerter/`.
- Status legend: `[x]` complete, `[-]` in progress, `[ ]` not started.
