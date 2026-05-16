# work-cal-sync

Sync your work Exchange/O365 calendar from macOS Calendar.app to a CalDAV server (iCloud, Radicale, Nextcloud, Baikal, etc.).

If you want your work appointments to show up in your personal calendar setup — without giving a third-party SaaS access to your data — this is for you. macOS already speaks Exchange/O365 via your Internet Account, so this tool just bridges the two locally on your Mac.

> **macOS-only.** Depends on Apple's EventKit framework. Does not run on Linux, Windows, or in CI.

For a deeper explanation of the components, data flow, macOS permissions, and how to reuse the EventKit pieces in your own tools, see [docs/architecture.md](docs/architecture.md).

## How it works

- Reads your Exchange/O365 calendar via **EventKit** — the same framework macOS Calendar.app uses. No Exchange credentials live in the tool; macOS handles authentication via your Internet Account.
- Writes to a dedicated calendar on your CalDAV server.
- Syncs with `rsync --delete` semantics: creates new events, updates changed ones, deletes cancelled ones.
- Runs every 15 minutes via **launchd**. No need to keep Calendar.app open.

## Requirements

- macOS 13 (Ventura) or later, Apple Silicon or Intel
- Your work Exchange/O365 account added in **System Settings → Internet Accounts**
- A CalDAV server with a dedicated calendar for work events
- Go 1.22+ and Xcode Command Line Tools (for the cgo bridge to EventKit)
- An Apple Development code-signing identity in your keychain. If you don't already have one, the easiest way to get one is to open Xcode → Settings → Accounts and add your Apple ID. Without this, macOS re-prompts for Calendar access on every rebuild.

## Installation

This repo ships **two implementations** of the same tool. Most people will want the Go version:

|                  | [Go (recommended)](#go-recommended)        | [Python (preserved)](#python-preserved)    |
| ---------------- | ------------------------------------------ | ------------------------------------------ |
| Distribution     | macOS `.app` bundle + CLI binary           | Script + `pip` dependencies                |
| Install via      | `make install-app && make install`         | `setup.sh` (clones repo)                   |
| Toolchain needed | Go 1.22+, Xcode CLT, codesign identity     | Python 3.11+                               |
| Subcommands      | `setup`, `install`, `uninstall`, `status`  | Wizard runs on first use                   |
| Status           | Active, recommended for new users          | Preserved for users who prefer Python      |

The two implementations use different launchd labels, so they can coexist on the same machine — but you should not point them at the same target CalDAV calendar. See [Coexistence](#coexistence).

## Go (recommended)

The Go build produces two artifacts that work together:

- `work-cal-sync.app` — a macOS application bundle installed to `~/Applications`. macOS Calendar permission is granted to this bundle, not to the CLI binary, because TCC only honors Calendar grants for processes launched via Launch Services.
- `work-cal-sync` — a CLI binary on your `PATH` that you actually invoke (`work-cal-sync setup`, etc.). When the CLI needs to touch EventKit, it forks a child via `open` against the bundle so the OS attributes the call correctly.

You need both. `make install-app` installs the bundle; `make install` installs the CLI.

### Install (Go)

```bash
git clone https://github.com/djdead/work-cal-sync.git
cd work-cal-sync
make install-app    # builds and installs work-cal-sync.app to ~/Applications
make install        # builds and installs the CLI to ~/bin/work-cal-sync
```

Make sure `~/bin` is on your `PATH`:

```bash
export PATH="$HOME/bin:$PATH"
```

Verify:

```bash
work-cal-sync help
```

The first time you run any subcommand that touches EventKit (`setup`, no-arg sync), macOS will pop up a "work-cal-sync would like to access your calendars" dialog. Click **OK**. The grant persists across rebuilds because `make app` signs the bundle with a stable Apple Development identity from your keychain.

### Subcommands

The CLI dispatches on its first argument. Paths used by every subcommand:

- Bundle: `~/Applications/work-cal-sync.app`
- CLI: `~/bin/work-cal-sync` (or wherever your `make install` target lives)
- Config: `~/.config/work-cal-sync/config.json` (mode `0600`)
- Plist: `~/Library/LaunchAgents/tel.dead.work-cal-sync.go.plist`
- Log: `~/Library/Logs/work-cal-sync.log`
- Keychain service: `work-cal-sync` (account is your CalDAV username)

#### `work-cal-sync` (no arguments) — run a sync

Runs a single sync and exits. This is what `launchd` invokes every 15 minutes once the job is installed.

- **When to use**: rarely by hand — you'll usually let `launchd` drive it. Run manually to test config changes or trigger an immediate sync.
- **Behavior**: loads `config.json`, reads the password from Keychain, fetches events from your work calendar via EventKit (forking through the bundle), fetches managed events from your CalDAV calendar, then creates / updates / deletes events to match.
- **Side effects**: creates, modifies, and deletes events on the target CalDAV calendar. Only events tagged with `X-WORK-CAL-ID` are touched, so user-created events in the same calendar are left alone — but in practice the target should be a dedicated calendar.
- **Flags**: `-v` / `--verbose` enables per-event debug logs. `-q` / `--quiet` suppresses them. The default level is DEBUG when stderr is a terminal, INFO when not — interactive runs are chatty, `launchd` log files are tidy.

#### `work-cal-sync setup` — interactive wizard

- **When to use**: first-time configuration, or when you want to change the CalDAV server, target calendar, credentials, or sync window.
- **Behavior**:
  1. Detects Exchange/O365 calendars from your macOS Internet Accounts and prompts you to pick one.
  2. Prompts for CalDAV server URL (HTTPS required, except for loopback hosts), username, and password.
  3. Connects to the server, lists calendars, prompts you to pick the target.
  4. Prompts for sync window in days back / days forward (defaults: 7 / 90).
  5. Writes config to `~/.config/work-cal-sync/config.json` and password to Keychain.
- **Side effects**: creates / overwrites the config file and Keychain entry. Does not touch `launchd` or your calendars.
- **Re-running**: shows current values as defaults; press Enter to keep each one. The password is always re-prompted.

#### `work-cal-sync install` — schedule via launchd

- **When to use**: after `setup` (or as a shortcut — `install` will run `setup` first if no config exists), or to re-install after upgrading the binary so the plist points at the new path.
- **Behavior**:
  1. If no config exists, runs `setup` first.
  2. Resolves the absolute path of the running binary via `os.Executable()`.
  3. Generates `~/Library/LaunchAgents/tel.dead.work-cal-sync.go.plist` from a built-in template.
  4. Loads the launchd job. Idempotent — safe to run again.
- **Side effects**: writes the plist and registers a `launchd` agent under your user. The job runs every 15 minutes; output goes to `~/Library/Logs/work-cal-sync.log`.

#### `work-cal-sync uninstall` — clean up

- **When to use**: when you're done with the tool, or before switching to a different install location.
- **Behavior**: lists what will be removed, asks for `y/n`, then unloads the launchd job, removes the plist, removes `~/.config/work-cal-sync/`. Prints the `security delete-generic-password` command for clearing the Keychain entry yourself.
- **Not touched**: the binary, the bundle (in `~/Applications`), the Keychain entry, or events already on your CalDAV server.

#### `work-cal-sync status` — health check

Prints config (without the password), launchd job state via `launchctl list`, and the last 20 lines of the log file. Read-only.

#### `work-cal-sync help` / `-h` / `--help`

Prints usage and the list of subcommands.

### Migrating from the Python version

1. **Stop the Python launchd job first** so it can't race with the Go job:

   ```bash
   launchctl unload ~/Library/LaunchAgents/tel.dead.work-cal-sync.plist
   ```

2. **Install the Go bundle and CLI** as above.

3. **Run `work-cal-sync setup`.** Re-enter your CalDAV URL, username, and password. The Go config format diverges from the Python version's, so the old config is overwritten.

4. **Run `work-cal-sync install`** to schedule the Go launchd job. It uses a different label (`tel.dead.work-cal-sync.go`) so the Python plist remains on disk but unloaded.

5. **Optional cleanup** once the Go version is working:

   ```bash
   rm ~/Library/LaunchAgents/tel.dead.work-cal-sync.plist
   rm ~/bin/work-cal-sync.py
   ```

   The Keychain entry can stay — both versions use the same service name (`work-cal-sync`), so it's reused.

### Coexistence

Both implementations can be installed at once: their launchd labels differ.

- Python: `tel.dead.work-cal-sync`
- Go: `tel.dead.work-cal-sync.go`

**⚠️ Do not point both at the same CalDAV calendar.** Each version claims ownership of events via the `X-WORK-CAL-ID` property. Running them against the same destination calendar produces churn, duplicates, and unexpected deletes. To run them side-by-side (e.g. to A/B compare), use **different target CalDAV calendars**. Reading from the same Exchange source is fine.

The Keychain entry and config file path are shared between the two — running `setup` on one will overwrite the other's config. Back up the file if you need to switch back.

## Python (preserved)

The original Python implementation lives at the repo root for users who prefer not to install Go:

- `work-cal-sync.py` — the sync script
- `setup.sh` — the installer and first-run wizard

It's functionally equivalent to the Go version but no longer the recommended path for new installs.

```bash
git clone https://github.com/djdead/work-cal-sync.git
cd work-cal-sync
./setup.sh
```

`setup.sh` installs Python dependencies (`pyobjc-framework-EventKit`, `caldav`, `keyring`), copies the script to `~/bin/`, runs the interactive setup wizard, and installs a `launchd` job that syncs every 15 minutes.

To reconfigure: `rm ~/.config/work-cal-sync/config.json && python3 ~/bin/work-cal-sync.py`.

To uninstall:

```bash
launchctl unload ~/Library/LaunchAgents/tel.dead.work-cal-sync.plist
rm ~/Library/LaunchAgents/tel.dead.work-cal-sync.plist
rm ~/bin/work-cal-sync.py
rm -rf ~/.config/work-cal-sync
```

## Tested combinations

- macOS 15 Sequoia, M4 Pro
- Exchange Online (Adobe O365 tenant) as the source
- Targets: iCloud (`https://caldav.icloud.com`) with an app-specific password, Radicale 3.x for local testing

Other CalDAV servers that follow RFC 4791 should work. Please open an issue if you test against another server.

### iCloud notes

- Use an [app-specific password](https://account.apple.com), not your Apple ID password.
- Create a fresh **iCloud calendar** for the destination. Don't pick your existing personal calendar — even though only `X-WORK-CAL-ID`-tagged events are touched, mixing 100+ work events into your personal view is unpleasant.
- iCloud's CalDAV is quirky in subtle ways (host sharding, empty-calendar 404s for the `calendar-data` property). The CalDAV client handles these.

## Why not just use gSyncIt / CalDAVconnect / etc.?

- **gSyncIt** is Windows-only and syncs via Google Calendar as an intermediary.
- **CalDAVconnect** and similar cloud services route your calendar data through third-party servers — a non-starter if you self-host specifically to control your data.
- **Outlook CalDAV Synchronizer** is Windows-only and dead on new Outlook.
- **macOS Calendar.app** can display both your Exchange and CalDAV calendars simultaneously, but has no built-in way to copy events between accounts.

## Limitations

- **One-way only** — work → CalDAV. Changes made on the CalDAV side are overwritten on the next sync.
- **No attendee/RSVP data** — EventKit exposes attendees but they are not currently written to CalDAV events.
- **Exchange Online only** — EWS/on-premises Exchange is not tested but may work since macOS abstracts the protocol.
- **EWS deprecation** — Microsoft is deprecating EWS for Exchange Online. This tool uses EventKit (not EWS directly), so it should be unaffected as long as macOS continues to support Exchange accounts natively.

## Building your own EventKit-based tool

The `pkg/eventkit` package is a public Go wrapper around the parts of EventKit needed to list calendars, fetch events, and observe changes. It's safe to import from outside this repo.

A worked example lives in `cmd/meeting-alerter`: a small CLI that watches your calendar and posts a macOS notification a configurable number of minutes before each upcoming meeting. To build and install it:

```bash
make install-app-meeting-alerter   # macOS .app bundle for TCC permission
make install-meeting-alerter       # CLI binary on ~/bin
meeting-alerter setup              # pick the calendar + lookahead/notify-before minutes
meeting-alerter list               # one-shot: print upcoming meetings
meeting-alerter watch              # long-running watcher; reacts to EventKit changes via NSNotificationCenter
```

The alerter doubles as a scaffold for any tool that wants to react to calendar changes. See [docs/architecture.md](docs/architecture.md#reusing-the-eventkit-pieces) for the package API and the bundle pattern your tool will need to satisfy macOS TCC.

## Contributing

PRs welcome. Known areas for improvement:

- Attendee/organizer fields
- Recurring event exception handling
- Configurable sync interval
- A `--dry-run` flag
- Two-way sync (the diff engine could go either direction)
