# Requirements Document

## Introduction

`work-cal-sync` copies work Exchange/O365 calendar events from macOS Calendar.app to a self-hosted CalDAV server. This document captures the as-built Go rewrite that runs alongside the original Python implementation. The original Python script (`work-cal-sync.py`) and bash installer (`setup.sh`) are preserved in the repository for users who prefer not to install Go, but the Go implementation is the recommended path.

A separate spec (`meeting-alerter`) covers an unrelated tool that shares the EventKit bridge but is otherwise independent. Meeting-alerter is **out of scope** for this document; only the calendar sync tool and its diagnostic helper are described here.

## Glossary

- **CalDAV**: RFC 4791 calendar protocol used to talk to self-hosted servers like Radicale, Nextcloud, and Baikal.
- **EventKit**: macOS framework for reading and writing local calendar data, including calendars synced from Exchange/O365 accounts configured in **System Settings → Internet Accounts**.
- **launchd**: macOS service manager. A LaunchAgent plist runs the sync binary on a 15-minute schedule.
- **TCC**: Apple's Transparency, Consent, and Control privacy subsystem. Calendar access permissions are recorded against a process's **bundle id**, not its binary path, which is why this tool ships as a `.app` bundle rather than a bare binary.
- **`.app` bundle**: macOS application directory layout (`Foo.app/Contents/Info.plist`, `Foo.app/Contents/MacOS/Foo`). Required so TCC honors the Calendar permission grant.
- **Loopback host**: `localhost`, `127.0.0.1`, or `::1`. The wizard allows plain HTTP for these only.
- **Managed event**: A CalDAV event created by this tool, identified by the custom iCalendar properties `X-WORK-CAL-ID` and `X-WORK-CAL-MODIFIED`.

## Architecture (as built)

Go module: `github.com/djdead/work-cal-sync`

```text
cmd/
  work-cal-sync/         main binary: sync, setup, install, uninstall, status,
                         plus hidden bundle-routing subcommands
  ekprobe/               diagnostic helper for verifying EventKit access
pkg/
  eventkit/              cgo bridge to EventKit.framework + Info.plist used
                         by the .app bundle
internal/
  sync/                  config, caldav, ical, keyring, plist, prompt, url,
                         wizard, diff, managed, sync engine
work-cal-sync.app/       built .app bundle (gitignored, produced by `make app`)
work-cal-sync.py         preserved Python implementation
setup.sh                 preserved Python installer
tel.dead.work-cal-sync.plist   preserved Python launchd template
```

The Python implementation continues to work. The Go implementation uses a different launchd label (`tel.dead.work-cal-sync.go`) so both can be installed without conflict during migration, though they should not point at the same CalDAV calendar.

## Requirements

### REQ-1: Single binary with subcommands

- **What**: One Go binary at `cmd/work-cal-sync/` that handles `sync`, `setup`, `install`, `uninstall`, and `status` via subcommands.
- **Why**: Simpler to build, distribute, and document than multiple binaries for a tool of this size.
- **Acceptance criteria**:
  - Default invocation (no args) runs sync; this is the path launchd takes.
  - `setup`, `install`, `uninstall`, `status` are public subcommands.
  - `help`, `-h`, `--help` print usage to stdout and exit 0.
  - Unknown args are passed through to the sync command rather than rejected (forward-compat for sync flags).

### REQ-2: Bundle-routing subcommands

- **What**: Hidden subcommands (`request-access`, `list-calendars-internal`, `fetch-events-internal`) exist so the main binary can re-invoke itself inside the `.app` bundle to perform EventKit work, then read results back through a temp file.
- **Why**: macOS attaches Calendar (TCC) permissions to a bundle id, but only honors them when the process is launched via Launch Services (`open -a Foo.app`). A direct shell exec of the binary inside the bundle is attributed to the shell, not the bundle, and silently returns no calendars. Routing through `open -W -n -a … --args …` makes Launch Services attribute the work to the bundle.
- **Acceptance criteria**:
  - `request-access` calls `eventkit.RequestAccess` and exits 0/1/2 (granted/error/denied).
  - `list-calendars-internal <result-path>` writes the calendar list as JSON.
  - `fetch-events-internal <result-path> <calendar-id> <start-unix> <end-unix>` writes events as JSON.
  - These subcommands are not advertised in `help` output.
  - The main binary's `setup` and default `sync` paths use bundle-routed helpers (`listCalendarsViaBundle`, `fetchEventsViaBundle`) when running outside the bundle.

### REQ-3: `.app` bundle distribution

- **What**: The Go binary is shipped as a code-signed macOS `.app` bundle at `~/Applications/work-cal-sync.app`.
- **Why**: TCC will not grant Calendar access to a bare binary, and a stable code-signing identity prevents TCC from treating each rebuild as a new app and re-prompting.
- **Acceptance criteria**:
  - `make app` produces `work-cal-sync.app/` with `Contents/MacOS/work-cal-sync`, `Contents/Info.plist` (with `NSCalendarsFullAccessUsageDescription`), and `Contents/PkgInfo`.
  - The bundle is signed with `codesign --identifier tel.dead.work-cal-sync` using a developer identity (defaults to the first `Apple Development:` identity in the keychain; falls back to ad-hoc `-` if none).
  - `make install-app` copies the bundle to `~/Applications/work-cal-sync.app`.
  - Bundle-routing helpers in the main binary look for the bundle in `~/Applications` first, then `/Applications`, and fail with a clear "run `make install-app`" message if neither exists.

### REQ-4: Sync logic

- **What**: Sync work events to a CalDAV server using rsync-delete semantics.
- **Why**: Keep the CalDAV calendar an exact mirror of the work calendar inside the configured time window.
- **Acceptance criteria**:
  - Reads work events via the EventKit bridge (`pkg/eventkit`).
  - Writes to CalDAV via `github.com/emersion/go-webdav` and `github.com/emersion/go-ical`.
  - Each managed VEVENT carries `X-WORK-CAL-ID` (EventKit external id) and `X-WORK-CAL-MODIFIED` (Unix seconds).
  - Diff produces three sets: create (in work, not in CalDAV), update (in both, work modified later), delete (in CalDAV, not in work).
  - Sync window is `[now - DaysBack, now + DaysForward]` from config.
  - Logs counts and per-event actions via `log/slog`.

### REQ-5: Setup subcommand

- **What**: `work-cal-sync setup` runs the interactive configuration wizard.
- **Why**: Co-locating with the sync binary lets the wizard reuse the same EventKit and CalDAV code paths.
- **Acceptance criteria**:
  - Lists Exchange/O365 calendars via the bundle-routed EventKit helper.
  - Prompts for CalDAV server URL, username, password (password via terminal echo-off).
  - Rejects URLs that aren't `https://` unless the host is loopback (`localhost`, `127.0.0.1`, `::1`).
  - Lists calendars from the CalDAV server for selection.
  - Prompts for `DaysBack` (default 7) and `DaysForward` (default 90).
  - Saves config to `~/.config/work-cal-sync/config.json` with directory `0700` and file `0600`.
  - Saves password to macOS Keychain via `github.com/zalando/go-keyring` (service `work-cal-sync`, account = CalDAV username).
  - When config already exists, current values are shown as defaults and Enter keeps them.

### REQ-6: Install subcommand

- **What**: `work-cal-sync install` installs the launchd plist and loads the job.
- **Why**: Users shouldn't write plists by hand or remember `launchctl` syntax.
- **Acceptance criteria**:
  - Resolves the running binary path with `os.Executable` and `filepath.EvalSymlinks`.
  - If no config exists, runs `setup` first.
  - Generates the plist from an in-code Go template (no external files); fields: `Label`, `BinaryPath`, `LogPath`.
  - Plist label: `tel.dead.work-cal-sync.go` (distinct from Python version).
  - Plist location: `~/Library/LaunchAgents/tel.dead.work-cal-sync.go.plist`.
  - Plist values: `StartInterval=900`, `RunAtLoad=false`, `KeepAlive=false`, stdout and stderr redirected to `~/Library/Logs/work-cal-sync.log`.
  - Atomic write: temp file in same directory, rename over destination.
  - Idempotent: unloads any existing job before loading, so re-running is safe.

### REQ-7: Uninstall subcommand

- **What**: `work-cal-sync uninstall` removes the launchd plist and config.
- **Why**: Users shouldn't have to remember multiple manual cleanup commands.
- **Acceptance criteria**:
  - Lists what will be removed and asks for y/n confirmation (default `no`).
  - Unloads the launchd job (idempotent: succeeds even if not loaded).
  - Removes the plist file (idempotent on missing file).
  - Removes the entire `~/.config/work-cal-sync/` directory.
  - Does **not** remove the binary (user may have installed via `go install`, Homebrew, copy, etc.).
  - Does **not** delete the Keychain entry; instead prints the `security delete-generic-password -s work-cal-sync -a <user>` command.
  - Failures during removal are logged but don't abort the rest of the uninstall.

### REQ-8: Status subcommand

- **What**: `work-cal-sync status` shows current state.
- **Why**: Quick way to verify configuration and recent activity without opening multiple files.
- **Acceptance criteria**:
  - Prints config path and pretty-printed JSON contents (no password — `Config` has no password field).
  - Prints launchd state by running `launchctl list <label>`; "not loaded" is reported as state, not as an error.
  - Prints the last 20 lines of `~/Library/Logs/work-cal-sync.log`; missing file reports "not found", empty file reports "empty".
  - Does not exit non-zero on partial failures; the goal is to dump whatever state can be observed.

### REQ-9: Logging and verbosity

- **What**: All subcommands emit `log/slog` text to stderr with consistent format.
- **Why**: launchd captures stderr to the log file; consistent format makes the log readable.
- **Acceptance criteria**:
  - Default level: `Debug` when stderr is a terminal (interactive runs), `Info` otherwise (launchd runs).
  - `-v` / `--verbose` forces `Debug`. `-q` / `--quiet` forces `Info`.
  - Verbosity flags are accepted by every subcommand and stripped before further parsing.
  - TTY detection uses `golang.org/x/term`.

### REQ-10: Keychain integration

- **What**: Store and retrieve the CalDAV password via the macOS Keychain.
- **Why**: Avoid plaintext credentials on disk and avoid hand-written cgo against `Security.framework`.
- **Acceptance criteria**:
  - Uses `github.com/zalando/go-keyring`.
  - Service: `work-cal-sync`. Account: the CalDAV username from config.
  - `KeyringStore.Get`, `Set`, `Delete` wrap the library so call sites are testable.
  - Setup writes/updates the password; sync reads it; uninstall does not touch it (REQ-7).

### REQ-11: Build and distribution

- **What**: A Makefile drives the build, bundle, codesign, and install workflow.
- **Why**: A single command (`make install-app`) gets the user from clone to working install.
- **Acceptance criteria**:
  - `make build` produces `./work-cal-sync` (a bare binary, useful for `go vet`/tests).
  - `make install` copies the binary to `~/bin/work-cal-sync`.
  - `make app` produces a code-signed `work-cal-sync.app/` bundle.
  - `make install-app` installs the bundle to `~/Applications/`.
  - `make clean` removes both binaries and both bundles.
  - `CODESIGN_IDENTITY` env/var override is supported, with auto-detection and ad-hoc fallback.
  - `go install github.com/djdead/work-cal-sync/cmd/work-cal-sync@latest` works for users who only want the bare binary; they will still need `make install-app` from a clone for full Calendar access.

### REQ-12: Diagnostic helper

- **What**: `cmd/ekprobe` is a small standalone binary that exercises the EventKit bridge.
- **Why**: TCC issues are common during install; a focused tool makes diagnosing access problems quicker than poking at the main binary.
- **Acceptance criteria**:
  - Lives at `cmd/ekprobe/` with its own `main.go` and ObjC bridge (`probe.m`).
  - Reports authorization status, requests access, and lists Exchange/O365 calendars.
  - Documented in `docs/troubleshooting.md`.

### REQ-13: Preserve Python implementation

- **What**: Keep the Python script and bash installer in the repo for users who prefer them.
- **Why**: This is a fork; not every user wants Go. Both implementations should remain functional.
- **Acceptance criteria**:
  - `work-cal-sync.py`, `setup.sh`, and `tel.dead.work-cal-sync.plist` remain in the repo root.
  - README describes both options and recommends the Go version as the default.
  - Different launchd labels (`tel.dead.work-cal-sync` Python, `tel.dead.work-cal-sync.go` Go) so both can be installed simultaneously, with a documented warning not to point both at the same CalDAV calendar.

## Non-requirements (out of scope)

- The `meeting-alerter` tool (`cmd/meeting-alerter/`). Covered by a separate spec.
- Cross-platform support. macOS-only due to EventKit.
- GUI or menu bar app.
- Two-way sync (CalDAV → work).
- Attendee/RSVP data.
- Recurring event exceptions beyond what `go-ical` handles natively.
- Backward-compatible config format with the Python version. The Go version starts fresh and adds `work_calendar_id` for stable identification across renames.
