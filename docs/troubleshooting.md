# Troubleshooting

Every problem we hit while building and using these tools, in roughly the order you're likely to hit them. The fix is in bold.

## Permissions and TCC

### "no Exchange/O365 calendars found"

You're running the bare CLI binary directly — `./work-cal-sync setup` from a fresh build path, not through the bundle. macOS attributes Calendar permission to **(bundle id + cdhash + launch method)**, and a bare binary has none of that. EventKit silently returns an empty calendar list rather than throwing an error.

**Fix:** install the bundle and let the wizard fork through it. `make install-app` puts `work-cal-sync.app` in `~/Applications`; `make install` puts the CLI on your `PATH`. The CLI internally uses `open` against the bundle for any EventKit call.

### "calendar access not granted" / immediate denial after a request

Two possible causes:

1. **Stderr is being attributed to a non-bundle parent.** If you see `RequestAccess returned: 0 (denied or timed out)` immediately, with no system dialog, the binary you ran does not have an Info.plist with `NSCalendarsFullAccessUsageDescription`. macOS 14+ silently rejects access requests from binaries without that key. **Fix:** make sure you're invoking the bundled binary (`~/Applications/work-cal-sync.app/Contents/MacOS/work-cal-sync`) or the CLI shim that forks through the bundle, not the bare `./work-cal-sync` from a fresh build root.

2. **You denied access earlier.** Open System Settings → Privacy & Security → Calendars and toggle the entry on. If it's not in the list, the bundle hasn't requested access yet — see "no system dialog appears" below.

### "RequestAccess timed out" with no system dialog

You correctly invoked the bundle (you can verify with `codesign -dvv ~/Applications/work-cal-sync.app | grep Format`, which should say `Format=app bundle with Mach-O ...`), and the bundle has the right Info.plist, but no dialog appears.

This usually means TCC is cache-confused. **Fix:**

```bash
tccutil reset Calendar tel.dead.work-cal-sync
tccutil reset Calendar tel.dead.meeting-alerter
```

(`tccutil` will say "no such bundle identifier" if there was no record — that's fine, the next launch will trigger the dialog cleanly.)

### "Applications that have requested access to your calendars will appear here."

The Calendars pane is showing this empty-list message and there's no `+` button. **There is no manual add path on modern macOS.** An app has to *successfully* request access via the EventKit API before it can be in this list. A bare CLI tool can't do that. **Fix:** run the bundle.

### Re-prompted for Calendar access on every rebuild

Bundle was signed ad-hoc (`codesign --sign -`). TCC tracks **(bundle id + cdhash)**, and the cdhash changes every build. **Fix:** sign with a stable Apple Development identity. The Makefile auto-detects one from your keychain. If you see ad-hoc signing in `make app` output, run:

```bash
security find-identity -p codesigning -v
```

If at least one `Apple Development:` row appears, the auto-detect works on next `make app`. If none, open Xcode → Settings → Accounts and add your Apple ID; that creates the dev cert.

## CalDAV

### `401 Unauthorized` against iCloud

You're using your Apple ID password instead of an [app-specific password](https://account.apple.com). **Fix:** generate one (Sign-In and Security → App-Specific Passwords) and re-run `work-cal-sync setup`. iCloud requires an app-specific password for any third-party CalDAV client when 2FA is on, which is everyone these days.

### `400 Bad Request: invalid path '/http:/host/...'`

The CalDAV client was passing an absolute calendar URL to a method that expected a server-relative path. **Fixed in current code** (see `internal/sync/caldav.go::calendarPath`). If you're seeing it on a stale build, `git pull && make install-app && make install`.

### `404 Not Found` on `<calendar-data>` from iCloud

iCloud responds to a CalDAV REPORT on an empty calendar with a 207 multistatus where the per-property status is 404 — meaning "no data" rather than "error". The earlier code path (using `go-webdav`'s `QueryCalendar`) treated property-level 404s as fatal. **Fixed** with a hand-rolled REPORT in `internal/sync/caldav.go::FetchEvents` that tolerates the iCloud response shape.

### "ical: failed to encode property value: contains a CR or LF"

Real-world Outlook events have CRLF in the meeting body / DESCRIPTION. The earlier code path passed those through unescaped to go-ical, which refused to encode them. **Fixed** with `internal/sync/ical.go::sanitizeText`, which normalises to LF and emits the RFC 5545 `\n` escape directly via `setRawText` (bypassing go-ical's value-escaping path that would have double-escaped).

### Hundreds of `duplicate X-WORK-CAL-ID on CalDAV server` log lines

You ran sync against a calendar that already accumulated duplicates from earlier interrupted runs. The current engine treats each duplicate as a queue-for-deletion, prints a single `duplicate managed events queued for deletion count=N` summary at INFO, and removes the duplicates as part of the same sync run. After one full sync the duplicates are gone and subsequent syncs are quiet.

If you'd rather start clean: delete the destination calendar in `Calendar.app`, recreate it, re-run `work-cal-sync setup` to pick the new URL, then sync.

### Sync reports `created=0 updated=N deleted=0` repeatedly

The `N` is the same on every run. Cause: events with no EventKit `lastModifiedDate` were comparing the year-1 negative epoch (`time.Time{}.Unix() == -62135596800`) against the persisted `0` — never equal, always queueing an update. **Fixed** in `internal/sync/diff.go::modifiedUnix`, which now normalises both sides through a "zero time → zero" helper.

## Operational

### `meeting-alerter list` says `bundle: exit status 1 (stderr: )`

`open -W` raced the bundle and its kqueue setup failed. Recent macOS versions return non-zero in this case even though the bundle exited cleanly. **Fixed** by treating a populated result file as proof of success regardless of `open`'s exit code (`runViaBundleWithResult` in `cmd/meeting-alerter/main.go`).

If you see this with `work-cal-sync` instead, it has the same fix path (`runViaBundle` in `cmd/work-cal-sync/main.go`).

### `Unable to block on application (GetProcessPID() returned …)`

`open -W` complaining about the same race as above. The CLI ignores it now, but the message is printed by `open` directly to your terminal — there's no good way to suppress it without losing real `open` errors. Cosmetic only.

### Sync output looks like it's hung after `diff computed`

It's not — the `Apply` step is doing N HTTP PUTs against a remote server. iCloud is ~200–500 ms per PUT, so a sync with 388 creates can take 60+ seconds. The default log level on a TTY is DEBUG, which gives you a per-event line for each one; otherwise you'll only see `apply: progress action=... done=25 total_actions=388` every 25 ops.

Pass `-v` to force per-event lines, `-q` to suppress them and just see the summaries.

### The launchd job runs but nothing happens

Check the log: `tail -f ~/Library/Logs/work-cal-sync.log`. If you see no output at all, the job isn't running — `work-cal-sync status` shows the launchctl state. If you see errors, they go in this log.

Common cause: the binary path baked into the plist is now wrong because you re-installed the binary somewhere else. **Fix:** `work-cal-sync install` re-resolves the binary path via `os.Executable()` and rewrites the plist.

### Many duplicate notifications from `meeting-alerter`

`watch` keeps a per-process `notified` map that prevents repeated alerts. If you've been Ctrl-C-ing and restarting `watch`, the in-memory state resets each time and any meeting still in the window can re-fire.

If that becomes annoying, persist the map to a small JSON file. Reasonable shape:

```json
{
  "notified": {
    "<X-WORK-CAL-ID>": "2026-05-20T13:00Z"
  }
}
```

Read on startup, write on each notification, prune entries whose timestamps are in the past. Happy to add this if you want it.

## Build and codesign

### `invalid flag in #cgo LDFLAGS: -sectcreate`

cgo's flag whitelist doesn't include `-sectcreate`. The codebase uses `-Wl,-sectcreate,...,...,...` instead, which goes through the linker driver and is allowed. If you see this error, your build is hitting the old form — `git pull` and rebuild.

### `codesign … TeamIdentifier=not set`

You're signing ad-hoc and didn't notice. The Makefile picks the first `Apple Development:` cert from `security find-identity` automatically. To pin one explicitly:

```bash
make app CODESIGN_IDENTITY="Apple Development: you@example.com (XXXXXXXXXX)"
```

To check what the build actually used:

```bash
codesign -dvv ~/Applications/work-cal-sync.app
```

`Authority=Apple Development: …` and `TeamIdentifier=…` should both be populated.

### `Format=bundle` instead of `Format=app bundle`

The Info.plist is missing `CFBundlePackageType=APPL` and/or `CFBundleExecutable`. The Makefile fixes this for the `meeting-alerter` bundle (whose Info.plist is shared with `work-cal-sync` and patched via `plutil -replace`). If you've been hand-editing the plist, make sure both keys are present.

## Diagnostics

`cmd/ekprobe` is a standalone diagnostic that asks for EventKit permission and dumps every calendar with its source type. It's useful when "no calendars found" turns out to be a permission issue, not a code issue:

```bash
go build -o ekprobe ./cmd/ekprobe
./ekprobe
```

The output tells you the current authorization status, whether the access request succeeded, and the source type of each calendar EventKit can see. Source type 1 (`Exchange`) is what `work-cal-sync` filters for; Adobe O365 reports as type 1.

If the Adobe / O365 calendar isn't appearing under sourceType=1, the wizard's filter would drop it. Tell us in an issue — the filter is intentionally narrow but it can be loosened.

## Where to look next

- For a complete end-to-end walkthrough: [user-guide.md](user-guide.md).
- For a deeper look at how the parts fit: [architecture.md](architecture.md).
