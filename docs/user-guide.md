# User guide

This is the end-to-end walkthrough for both tools in this repo:

- `work-cal-sync` — copies your work Exchange/O365 calendar to a CalDAV server.
- `meeting-alerter` — pops a macOS notification a few minutes before each upcoming meeting.

They share an underlying EventKit bridge (`pkg/eventkit`) but are otherwise independent. Install whichever you need — most people will want both.

If you hit any of the friction points along the way, see [troubleshooting.md](troubleshooting.md). For the why-does-it-work-this-way story, see [architecture.md](architecture.md).

## Prerequisites

- **macOS 13 (Ventura) or later**, Apple Silicon or Intel.
- **Your work Exchange/O365 account** added in **System Settings → Internet Accounts**, with Calendars enabled. If you can see your work calendar in `Calendar.app`, you're set.
- **Go 1.22+** and **Xcode Command Line Tools**:

  ```bash
  brew install go              # if you don't already have it
  xcode-select --install        # if you don't already have CLT
  ```

- **An Apple Development code-signing identity** in your login keychain. Open Xcode → Settings → Accounts and add your Apple ID, or use any `Apple Development:` cert that `security find-identity -p codesigning -v` reports. Without this, macOS re-prompts for Calendar access on every rebuild because ad-hoc-signed binaries get a fresh code hash each time.

## Install both tools

One-time. Replace any prior install (Python script, earlier Go build) before doing this so you start clean.

```bash
git clone https://github.com/djdead/work-cal-sync.git
cd work-cal-sync

make install-app                  # builds work-cal-sync.app, copies to ~/Applications
make install                      # builds the work-cal-sync CLI, copies to ~/bin

make install-app-meeting-alerter  # builds meeting-alerter.app
make install-meeting-alerter      # builds the meeting-alerter CLI
```

Make sure `~/bin` is on your `PATH`:

```bash
echo $PATH | tr : '\n' | grep -q "$HOME/bin" || echo 'export PATH="$HOME/bin:$PATH"' >> ~/.zshrc
```

Reload your shell, then verify:

```bash
work-cal-sync help
meeting-alerter help
```

The first run of either tool will trigger a one-time macOS Calendar-access prompt. Click **OK**. Because both bundles are code-signed with a stable identity, you only see this once per bundle.

## Using `work-cal-sync`

### Pick your destination CalDAV calendar

You need a dedicated calendar on your CalDAV server before you start. Don't reuse your personal calendar — even though only events tagged with `X-WORK-CAL-ID` are touched, mixing 100+ work events into your personal view is unpleasant.

**iCloud:**

1. Open `Calendar.app`.
2. **File → New Calendar → in iCloud → "Work Mirror"** (or whatever you prefer).
3. Wait a few seconds for it to sync to iCloud.

**Other CalDAV servers (Radicale, Nextcloud, Baikal, etc.):** create the calendar through whatever admin UI your server provides.

### Get your CalDAV credentials

**iCloud:** you must use an [app-specific password](https://account.apple.com), not your Apple ID password. Apple → Sign-In and Security → App-Specific Passwords → Generate Password. Name it `work-cal-sync`. Copy the 16-character string.

**Other servers:** use whatever account you set up.

### Run setup

```bash
work-cal-sync setup
```

The wizard asks you, in order:

1. **Which calendar contains your work events?** A numbered list of Exchange/O365 calendars from your Internet Accounts. Pick the main work one (typically `Calendar` under your work account name).
2. **CalDAV server URL.** For iCloud: `https://caldav.icloud.com`. For other servers: whatever URL they gave you. Must be HTTPS unless on `localhost`.
3. **CalDAV username.** For iCloud: your full Apple ID email.
4. **CalDAV password.** Hidden input. For iCloud: the app-specific password from above.
5. **Pick the target CalDAV calendar.** A numbered list pulled live from the server. Pick your dedicated work-mirror calendar.
6. **Sync window** — days back / days forward. Defaults are 7 / 90; press Enter to accept.

Setup writes:

- `~/.config/work-cal-sync/config.json` (mode 0600) with everything except the password.
- The password into your macOS Keychain under service `work-cal-sync`, account = your CalDAV username.

### First sync (manual, to verify)

```bash
work-cal-sync
```

You'll see structured logs. The interesting lines:

```
INFO sync starting work_calendar_id=… days_back=7 days_forward=90 sync_window_start=… sync_window_end=…
INFO diff computed work_events=388 managed_events=0 creates=388 updates=0 deletes=0
INFO apply: progress action=create done=25 total_actions=388
…
INFO sync complete created=388 updated=0 deleted=0 errors=0
```

Open your destination calendar in `Calendar.app`. Work events should be there.

If you run the sync a second time immediately:

```bash
work-cal-sync
# diff computed creates=0 updates=0 deletes=0
# sync complete created=0 updated=0 deleted=0 errors=0
```

That's the steady state. The configuration is working.

### Schedule it (launchd)

```bash
work-cal-sync install
```

This generates `~/Library/LaunchAgents/tel.dead.work-cal-sync.go.plist` from a built-in template, points it at the binary you ran from, and loads the job. From here, your work calendar mirrors every 15 minutes. Output goes to `~/Library/Logs/work-cal-sync.log`.

Idempotent: re-run `install` after upgrading the binary (`make install`) so the plist points at the new path.

### Day-to-day

```bash
work-cal-sync status      # config (sans password), launchd state, last 20 log lines
work-cal-sync             # force a manual sync (e.g. after a meeting was just cancelled)
work-cal-sync setup       # change the CalDAV server, target calendar, or window
```

Verbose logging:

```bash
work-cal-sync             # default DEBUG when stderr is a TTY
work-cal-sync -q          # only INFO summaries; useful for grepping log files
```

### Uninstall

```bash
work-cal-sync uninstall
```

Removes the launchd job, plist, and config dir. Prints the `security delete-generic-password` command for the Keychain entry. **Does not** delete events already on your CalDAV server, the binary, or the bundle. To finish the cleanup:

```bash
security delete-generic-password -s work-cal-sync -a <your-caldav-username>
rm ~/bin/work-cal-sync
rm -rf ~/Applications/work-cal-sync.app
```

## Using `meeting-alerter`

### Setup

```bash
meeting-alerter setup
```

Three questions:

1. **Which calendar should I watch?** Same calendar list as `work-cal-sync` — pick the one with your real work meetings.
2. **How many minutes ahead should I scan?** Default 60. The watcher only knows about meetings inside this window. Larger window = fewer surprises but more EventKit work per cycle. 60 is fine for most people.
3. **How many minutes before each meeting to notify?** Default 5.

Config lands at `~/.config/meeting-alerter/config.json`. No password — there's nothing sensitive.

### Preview your meetings

`list` prints meetings in a window. Default window is the configured lookahead from now:

```bash
meeting-alerter list
```

Override the window with flags:

```bash
meeting-alerter list --minutes 240                       # next 4 hours
meeting-alerter list --day today                         # rest of today
meeting-alerter list --day tomorrow                      # all of tomorrow
meeting-alerter list --day 2026-05-25                    # specific day, full local day
meeting-alerter list --from 2026-05-20T13:00 \
                    --to   2026-05-20T17:00              # explicit window
```

Output groups by local date, marks all-day events, and shows location when the event has one:

```
Meetings between 2026-05-20 09:00 and 2026-05-20 18:00:

Mon 2026-05-20
  09:30   — Standup (Zoom)
  11:00   — Design review (no location)
  14:00   — 1:1 with Alice (Adobe SJ)
  all-day — On-call rotation (no location)
```

This is the easiest way to sanity-check that you picked the right calendar in `setup`.

### Watch

```bash
meeting-alerter watch
```

Long-running. Posts a macOS notification a few minutes before each meeting starts. Reacts to two triggers:

- A 60-second sweep timer (so meetings that simply enter the window get noticed without anything having changed).
- An `EKEventStoreChangedNotification` from EventKit (so a meeting added or moved on the Exchange side fires immediately, no polling delay).

Each meeting is notified at most once per `watch` lifetime. The state is in-memory; restart the watcher and any future meeting in the window becomes fair game again. In normal operation `watch` runs for days at a stretch, so this isn't typically an issue.

To stop: Ctrl-C.

### Scheduling `watch` automatically

There's no `meeting-alerter install` subcommand yet, but you can run it under launchd by hand. Save this as `~/Library/LaunchAgents/tel.dead.meeting-alerter.plist`:

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>tel.dead.meeting-alerter</string>
    <key>ProgramArguments</key>
    <array>
        <string>/Users/YOU/bin/meeting-alerter</string>
        <string>watch</string>
    </array>
    <key>RunAtLoad</key>
    <true/>
    <key>KeepAlive</key>
    <true/>
    <key>StandardOutPath</key>
    <string>/Users/YOU/Library/Logs/meeting-alerter.log</string>
    <key>StandardErrorPath</key>
    <string>/Users/YOU/Library/Logs/meeting-alerter.log</string>
</dict>
</plist>
```

Replace `/Users/YOU` with your actual home, then:

```bash
launchctl load ~/Library/LaunchAgents/tel.dead.meeting-alerter.plist
```

`KeepAlive=true` (rather than the 15-minute interval `work-cal-sync` uses) because `watch` is a long-running daemon, not a periodic one-shot. macOS restarts it if it ever crashes.

If you'd like a `meeting-alerter install` subcommand that does this automatically, ask and I'll add it.

### Uninstall

```bash
launchctl unload ~/Library/LaunchAgents/tel.dead.meeting-alerter.plist 2>/dev/null
rm -f ~/Library/LaunchAgents/tel.dead.meeting-alerter.plist
rm -rf ~/.config/meeting-alerter
rm -f ~/bin/meeting-alerter
rm -rf ~/Applications/meeting-alerter.app
```

## Coexistence with the preserved Python implementation

The Python implementation is preserved at the repo root (`work-cal-sync.py`, `setup.sh`) for users who don't want a Go toolchain. It's functionally equivalent to the Go version but is no longer the recommended path.

Both can be installed at the same time. They use different launchd labels:

- Python: `tel.dead.work-cal-sync`
- Go: `tel.dead.work-cal-sync.go`

so the launchd jobs don't collide.

⚠️ **Do not point both implementations at the same destination CalDAV calendar.** They each claim ownership of events via the `X-WORK-CAL-ID` property. Running them simultaneously against the same calendar produces churn, duplicates, and unexpected deletes. To run them side-by-side (e.g. for a comparison), use **different destination calendars**.

The Keychain entry is shared between the two (same service name, `work-cal-sync`), so storing the password once works for either. The `~/.config/work-cal-sync/config.json` file is also shared but the formats differ — running `setup` on the Go version overwrites the Python config. Back it up if you want to be able to switch back.

### Migrating from Python to Go

```bash
# 1. Stop the Python launchd job so it can't race with the Go one.
launchctl unload ~/Library/LaunchAgents/tel.dead.work-cal-sync.plist

# 2. Install the Go version.
cd /path/to/work-cal-sync
make install-app && make install

# 3. Re-run setup. The Go format diverges from Python's, so the old
#    config is overwritten — re-enter your CalDAV URL, username, and
#    password when prompted. The Keychain entry is reused.
work-cal-sync setup

# 4. Schedule the Go launchd job. It uses a different label, so the
#    Python plist remains on disk but stays unloaded.
work-cal-sync install

# 5. Optional cleanup once you're confident the Go version works.
rm ~/Library/LaunchAgents/tel.dead.work-cal-sync.plist
rm ~/bin/work-cal-sync.py
```

## Tested combinations

- macOS 15 Sequoia, M4 Pro
- Source: Exchange Online (Adobe O365 tenant)
- Destinations: iCloud, Radicale 3.x

Other CalDAV servers that follow RFC 4791 should work. Please open an issue if you test against another.
