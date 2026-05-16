# Design: Rewrite in Go with Improved Setup

## Overview
A single Go binary with subcommands that replaces the Python+bash setup. The Python implementation stays in the repo as an alternative.

## Project layout

```
work-cal-sync/
├── cmd/work-cal-sync/
│   └── main.go              # Entry point: subcommand dispatch
├── internal/
│   ├── eventkit/            # cgo bindings to EventKit.framework
│   │   ├── eventkit.go
│   │   └── eventkit.m
│   └── sync/                # Everything else: config, caldav, wizard, plist, sync logic
│       ├── config.go
│       ├── caldav.go
│       ├── wizard.go
│       ├── plist.go
│       └── sync.go
├── go.mod
├── go.sum
├── Makefile
├── README.md
├── work-cal-sync.py         # Preserved Python implementation
├── setup.sh                 # Preserved Python installer
└── tel.dead.work-cal-sync.plist  # Preserved Python plist template
```

Two internal packages: `eventkit` (isolated because of cgo) and `sync` (everything else). If `sync` grows large enough to warrant splitting later, that's easy.

## Key design decisions

### Single binary, subcommands via standard library `flag` or a small library
- For a handful of subcommands, `flag.NewFlagSet` per subcommand is enough
- Avoid pulling in `cobra`/`urfave/cli` unless the surface grows
- Root `main.go` dispatches on `os.Args[1]` to the appropriate handler

### cgo only for EventKit
- EventKit has no Go binding and no REST surface, so cgo is required
- Thin ObjC bridge in `eventkit.m` with extern "C" functions
- Go side defines structs and calls bridge functions
- Keychain uses `github.com/zalando/go-keyring` instead of custom cgo

### CalDAV via go-webdav + go-ical
- `github.com/emersion/go-webdav` for CalDAV protocol
- `github.com/emersion/go-ical` for VCALENDAR/VEVENT generation and parsing
- Custom properties (`X-WORK-CAL-ID`, `X-WORK-CAL-MODIFIED`) attached to VEVENT for tracking

### Config
- Path: `~/.config/work-cal-sync/config.json`
- Permissions: directory `0700`, file `0600`
- Format:
  ```go
  type Config struct {
      WorkCalendarID    string `json:"work_calendar_id"`
      WorkCalendarName  string `json:"work_calendar_name"`
      CalDAVServer      string `json:"caldav_server"`
      CalDAVUsername    string `json:"caldav_username"`
      CalDAVCalendarURL string `json:"caldav_calendar_url"`
      DaysBack          int    `json:"days_back"`
      DaysForward       int    `json:"days_forward"`
  }
  ```
  Stores both the calendar ID (stable) and the name (for display).

### HTTPS validation
- A small helper checks the parsed URL: scheme must be `https`, OR host must be `localhost`/`127.0.0.1`/`::1`
- No `--allow-http` flag; loopback exception covers the legitimate case

### launchd plist
- Generated from a Go string template at install time
- Plist label: `tel.dead.work-cal-sync.go` (different from Python version's `tel.dead.work-cal-sync` so they can coexist during migration)
- Path: `~/Library/LaunchAgents/tel.dead.work-cal-sync.go.plist`
- `RunAtLoad=false`, `StartInterval=900`, `KeepAlive=false`
- Log to `~/Library/Logs/work-cal-sync.log`

### Status command
- Reads config (no password)
- Runs `launchctl list tel.dead.work-cal-sync.go` to check job status
- Tails last ~20 lines of the log file

## Subcommand dispatch (sketch)

```go
func main() {
    if len(os.Args) < 2 {
        runSync()
        return
    }
    switch os.Args[1] {
    case "setup":     runSetup(os.Args[2:])
    case "install":   runInstall(os.Args[2:])
    case "uninstall": runUninstall(os.Args[2:])
    case "status":    runStatus(os.Args[2:])
    case "-h", "--help", "help":
        printUsage()
    default:
        // Treat unknown args as flags to the sync command
        runSync()
    }
}
```

## Dependencies

| Dependency | Purpose |
|-----------|---------|
| `github.com/emersion/go-webdav` | CalDAV client |
| `github.com/emersion/go-ical` | iCalendar parsing/generation |
| `github.com/zalando/go-keyring` | macOS Keychain |
| Standard library + cgo | EventKit bridge |

## Build

- `go build ./cmd/work-cal-sync` produces the binary
- `go install github.com/<owner>/work-cal-sync/cmd/work-cal-sync@latest` for users
- Makefile targets: `build`, `install` (local copy to `~/bin/`), `clean`
- Min Go version: 1.22
- Requires Xcode Command Line Tools for cgo

## Coexistence with Python version

- Different launchd label means both can be installed without conflict
- README will warn against running both pointed at the same CalDAV calendar (they'd fight over the same events)
- A user migrating from Python would: stop the Python launchd job, run `work-cal-sync setup`, run `work-cal-sync install`

## Risks and mitigations

| Risk | Mitigation |
|------|-----------|
| EventKit cgo bridge complexity | Keep ObjC layer to data extraction only; all logic in Go |
| `go-webdav` edge cases vs Python `caldav` | Test against Radicale; document supported servers |
| Users accidentally run both implementations | Different plist labels + README warning |
