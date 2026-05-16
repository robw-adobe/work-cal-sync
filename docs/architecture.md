# Architecture

This document explains how `work-cal-sync` is put together: the pieces, the data flow, the macOS permission model, and the wire formats. If you want to write your own tool that reads work events from macOS Calendar.app — for example, an upcoming-meeting alerter — the [Reusing the EventKit pieces](#reusing-the-eventkit-pieces) section at the bottom is the part to read.

## High level

```
┌─────────────────────┐                      ┌──────────────────────┐
│  Calendar.app       │ ──── EventKit ────▶  │  work-cal-sync.app   │
│  Exchange/O365      │                      │  (macOS bundle)      │
└─────────────────────┘                      │                      │
                                             │  ┌─ EventKit cgo ───┐ │
                                             │  ├─ Wizard / config ┤ │
                                             │  ├─ CalDAV client ──┤ │
                                             │  ├─ Diff engine ────┤ │
                                             │  └─ Sync logger ────┘ │
                                             └──────────┬───────────┘
                                                        │ HTTPS (CalDAV)
                                                        ▼
                                              ┌──────────────────┐
                                              │  CalDAV server   │
                                              │  (iCloud /       │
                                              │   Radicale /     │
                                              │   Nextcloud /    │
                                              │   Baikal …)      │
                                              └──────────────────┘
```

A 15-minute `launchd` job invokes the binary. It reads the configured Exchange/O365 calendar from EventKit, fetches everything currently on the target CalDAV calendar, computes a three-way diff, and publishes the changes back to CalDAV.

## Components

### `cmd/work-cal-sync` — main binary

Single Go binary with subcommand dispatch in `main.go`:

| Subcommand | Purpose |
|---|---|
| (no arg) | Run a single sync. Path used by `launchd`. |
| `setup` | Interactive wizard that writes config and stores password in Keychain. |
| `install` | Generate launchd plist, write it to `~/Library/LaunchAgents`, load the job. |
| `uninstall` | Confirm, unload, remove plist + config. Prints Keychain removal command. |
| `status` | Show config (no password), `launchctl list` output, last 20 log lines. |
| `request-access` | Internal helper. Used once via `open` to make TCC attribute Calendar access to the bundle. |
| `list-calendars-internal` | Internal helper. Same purpose, called by setup to list Exchange/O365 calendars from inside the bundle. |
| `fetch-events-internal` | Internal helper. Same purpose, called per sync to fetch events. |

The three `*-internal` subcommands exist solely to work around macOS permission attribution. See [TCC and the bundle](#tcc-and-the-bundle).

Flags: `-v` / `--verbose` enables per-event debug logs. `-q` / `--quiet` suppresses them. The default level is DEBUG when stderr is a terminal, INFO otherwise — interactive runs are chatty, `launchd` log files stay tidy.

### `pkg/eventkit/` — Objective-C bridge

A thin Objective-C bridge to Apple's EventKit framework. The Go side uses `cgo` to call three C entry points exported from `eventkit.m`:

| C function | Returns |
|---|---|
| `wcs_authorization_status()` | Current TCC status: NotDetermined / Restricted / Denied / FullAccess / WriteOnly. |
| `wcs_request_access(timeoutSeconds)` | Triggers the macOS permission dialog. Blocks up to `timeout`. |
| `wcs_list_exchange_calendars(&n)` | Returns calendars where `EKCalendar.source.sourceType == EKSourceTypeExchange`. Skips holidays and birthdays. |
| `wcs_fetch_events(calID, startUnix, endUnix, &n)` | Returns events in the given calendar over the given window. Skips events with no `calendarItemExternalIdentifier` (those can't be tracked across syncs). |

The bridge:

- Uses a single `EKEventStore` shared via `dispatch_once` so permission state is stable.
- Marshals Objective-C strings as `strdup`'d UTF-8 C strings; the Go side calls `C.GoString` and `wcs_free_*` to deallocate.
- Marshals `NSDate` ↔ `time.Time` as a `double` of unix seconds, with `0` representing "no date".
- Treats older `requestAccessToEntityType:` and modern `requestFullAccessToEventsWithCompletion:` (macOS 14+) as interchangeable via `respondsToSelector:`.

The Info.plist embedded into the binary (via `-Wl,-sectcreate`) declares `NSCalendarsFullAccessUsageDescription`. Without that, macOS silently rejects the permission request even from a bundle.

### `internal/sync/` — everything else

This is most of the code. Each file is a single responsibility:

| File | What it does |
|---|---|
| `config.go` | `Config` struct + `Load()` / `Save()` / `Path()` helpers. JSON file at `~/.config/work-cal-sync/config.json`, mode `0600`, parent `0700`. |
| `keyring.go` | `KeyringStore` interface wrapping `github.com/zalando/go-keyring`. Service name `work-cal-sync`, account = CalDAV username. |
| `prompt.go` | Bufio-based interactive prompts: line input, password (no echo via `golang.org/x/term`), defaults, integer prompts with retries, generic numbered-list picker. |
| `url.go` | URL validation: must be HTTPS unless host is `localhost`/`127.0.0.1`/`::1`. |
| `wizard.go` | Sequence the wizard: pick Exchange calendar → CalDAV server URL → username → password → pick CalDAV calendar → days back/forward. Persists via `CompleteSetup`. |
| `caldav.go` | CalDAV client: `ListCalendars`, `FetchEvents` (hand-rolled REPORT to handle iCloud quirks), `PutEvent`, `DeleteEvent`. |
| `ical.go` | Build a `VCALENDAR`/`VEVENT` from an `eventkit.Event`. Custom `X-WORK-CAL-ID` and `X-WORK-CAL-MODIFIED` properties. RFC 5545 text escaping. |
| `managed.go` | Parse a CalDAV `RawEvent` slice into `map[X-WORK-CAL-ID]ManagedEvent`. Returns duplicate losers separately so the engine can clean them up. |
| `diff.go` | Compare EventKit events against the managed map. Produces `ToCreate` / `ToUpdate` / `ToDelete` slices. |
| `sync.go` | The `Engine` that wires everything together. `Sync(ctx, cfg)` is the entry point. |
| `plist.go` | Generate the launchd plist from a Go template. `InstallPlist`, `LoadJob`, `UnloadJob`, `RemovePlist`. |

### `cmd/ekprobe` — diagnostic tool

A standalone binary that asks for EventKit permission and dumps every calendar with its source type. Used during development when "no calendars found" turns out to be a TCC issue, not a code issue. Not part of the user-facing product.

## Data flow

A single sync run, end to end:

```
launchd timer fires
  → exec ~/Applications/work-cal-sync.app/Contents/MacOS/work-cal-sync
    → load ~/.config/work-cal-sync/config.json
    → keyring.Get("work-cal-sync", username) → password
    → fork child via `open` for EventKit fetch (TCC requires this — see below)
        ↳ child: EKEventStore.events(matching: predicate(calendar, start, end))
        ↳ child: JSON-encode []eventkit.Event → temp file
        ↳ parent: read temp file, json.Unmarshal
    → CalDAVClient.FetchEvents(targetCalendarURL)
        ↳ REPORT request, REPORT response → []RawEvent
        ↳ ToManagedMap → (managed map, duplicate losers)
    → Diff(workEvents, managed) → DiffResult
    → append duplicates to DiffResult.ToDelete
    → for each create:    PUT /<random>.ics (BuildVCalendar(ev, ""))
      for each update:    PUT <existing href>  (BuildVCalendar(ev, existingUID))
      for each delete:    DELETE <href> If-Match <etag>
    → log summary
```

Two notable details:

**Why fork via `open` for the EventKit fetch.** When you exec a binary directly from a shell, macOS attributes the process to the parent shell for TCC purposes. Direct `./work-cal-sync.app/Contents/MacOS/work-cal-sync` ⟹ "this is a child of Terminal", and Terminal has no Calendar grant. Launching via `open work-cal-sync.app` ⟹ Launch Services attaches the bundle's identity, and the bundle has the grant. The parent process still drives the wizard interactively; only the EventKit fetch (which touches Calendar) runs through the `open`-launched child.

**Why hand-rolled CalDAV REPORT.** `go-webdav`'s `caldav.Client.QueryCalendar` treats any property-level `404` as fatal. iCloud responds to a REPORT on an empty calendar with a 207 multistatus where the `<calendar-data>` property has status 404 — meaning "no data" rather than "error". Our hand-rolled REPORT in `caldav.go` tolerates that response and returns an empty slice.

## TCC and the bundle

macOS Transparency, Consent, and Control attaches Calendar permission to the **bundle id + signing identity**, and only honors it when the process was launched by Launch Services (`open Foo.app`). Bare CLI binaries cannot acquire Calendar access; only an `.app` bundle with `NSCalendarsFullAccessUsageDescription` in its Info.plist can.

`make app` produces:

```
work-cal-sync.app/
  Contents/
    Info.plist        — declares the bundle id, NSCalendarsFullAccessUsageDescription
    PkgInfo           — "APPL????" so Launch Services indexes the directory as a real app
    MacOS/work-cal-sync   — the same binary as `make build`
    _CodeSignature/   — produced by codesign
```

Signing is done with an Apple Development certificate from the local keychain so TCC keeps the grant across rebuilds. Ad-hoc signing (`codesign --sign -`) re-prompts every build because the cdhash changes. The Makefile auto-detects an Apple Development identity; override with `CODESIGN_IDENTITY="Apple Development: you (TEAMID)"`.

## Wire formats

### Config

`~/.config/work-cal-sync/config.json` (mode 0600):

```json
{
  "work_calendar_id": "987A751B-C453-4B3F-A95E-E2F7898935CE",
  "work_calendar_name": "Calendar",
  "caldav_server": "https://caldav.icloud.com",
  "caldav_username": "you@example.com",
  "caldav_calendar_url": "https://caldav.icloud.com/<userid>/calendars/<calid>/",
  "days_back": 7,
  "days_forward": 90
}
```

The password is in the Keychain under service `work-cal-sync`, account = `caldav_username`.

### iCalendar properties on managed events

Every `VEVENT` we PUT carries:

- `UID` — random 32-hex-char identifier (preserved across updates).
- `DTSTAMP` — required by RFC 5545; set to `time.Now().UTC()`.
- `SUMMARY`, `DTSTART`, `DTEND`, `LOCATION`, `DESCRIPTION` — standard properties.
- `X-WORK-CAL-ID` — the EventKit event's `calendarItemExternalIdentifier`. This is how we match events across syncs and detect what's already on the server.
- `X-WORK-CAL-MODIFIED` — unix timestamp of the EventKit `lastModifiedDate`, or `0` when EventKit has none. Comparison key for "did this event change since the last sync".

A managed event always has both X- properties. A user-created event in the same calendar has neither, and the sync engine ignores it.

### Diff semantics

For each EventKit event with a non-empty external id:

- if no managed event has that id → **create**
- if a managed event with that id exists and `EventKit.LastModified.Unix() != managed.ModifiedUnix` → **update**
- otherwise → no-op

For each managed event whose id no longer appears in EventKit → **delete**.

Duplicate managed events (same `X-WORK-CAL-ID`) keep the higher `ModifiedUnix` and queue the loser(s) for deletion. This repairs server state after an interrupted run.

## Reusing the EventKit pieces

`pkg/eventkit` is a public Go package — anything outside this repo can `go get github.com/djdead/work-cal-sync/pkg/eventkit` and use it. It exposes:

```go
package eventkit

type Calendar struct {
    Identifier  string
    Title       string
    SourceTitle string
}

type Event struct {
    ExternalID   string    // calendarItemExternalIdentifier
    Title        string    // EKEvent.title
    Notes        string    // EKEvent.notes
    Location     string    // EKEvent.location
    Start        time.Time // EKEvent.startDate
    End          time.Time // EKEvent.endDate
    LastModified time.Time // EKEvent.lastModifiedDate
    AllDay       bool      // EKEvent.isAllDay
}

// Permissions
func AuthorizationStatus() int
func RequestAccess(timeout time.Duration) (granted bool, err error)

// Reads
func ListExchangeCalendars() ([]Calendar, error)
func FetchEvents(calendarID string, start, end time.Time) ([]Event, error)

// Change notifications
func ChangeCount() uint64
func WaitForChange(lastSeen uint64, timeout time.Duration) uint64
func ObserveChanges(ctx context.Context, fn func())
```

`ObserveChanges` starts a goroutine that calls `fn()` whenever EventKit posts an `EKEventStoreChangedNotification`. The Objective-C side uses a pthread mutex+condvar so the notification can come from EventKit's arbitrary worker thread without thread-safety issues on the Go side. `ChangeCount` and `WaitForChange` give you the same signal as discrete primitives if you'd rather drive your own loop.

You will need a real `.app` bundle to get past TCC. A bare CLI binary cannot prompt for Calendar access on macOS 14+. Your tool will need:

- An Info.plist with `NSCalendarsFullAccessUsageDescription`
- Embedded into the binary via `-Wl,-sectcreate __TEXT __info_plist <plist>`
- A real bundle directory under `~/Applications` with the binary at `Contents/MacOS/<name>` and a `PkgInfo` file
- Signed with a stable identity (Apple Development cert from your keychain works)
- Launched via `open` from Launch Services so TCC attributes correctly

The full pattern is implemented in `cmd/work-cal-sync/main.go` and a more focused example in `cmd/meeting-alerter/main.go`. The latter is also a complete reusable scaffold for any "react when EventKit changes" tool.

### Worked example: `cmd/meeting-alerter`

The repo includes a meeting-alerter CLI that uses the same EventKit pieces to post a macOS notification a few minutes before each upcoming meeting. It demonstrates:

- Importing `pkg/eventkit` from a separate command.
- The same bundle / TCC pattern as work-cal-sync (its own `.app`, its own bundle id `tel.dead.meeting-alerter`, its own Calendar permission grant).
- Push-style updates via the bundle-routed `wait-for-change-internal` subcommand, plus a 60-second sweep timer for events that just enter the alert window without anything having changed.
- A minimal config wizard (calendar pick + lookahead minutes + notify-before minutes).
- macOS Notification Center banners via `osascript display notification`, no external libraries.

`make install-app-meeting-alerter && make install-meeting-alerter` builds the bundle, installs it to `~/Applications`, and copies the CLI to `~/bin`. From there:

```bash
meeting-alerter setup    # pick calendar, set lookahead/notify-before
meeting-alerter list     # one-shot: show upcoming meetings in the horizon
meeting-alerter watch    # long-running: post notifications as meetings approach
```
