# Requirements Document

Spec: meeting-alerter and natural-language time windows

## Introduction

The `work-cal-sync` spec (`.kiro/specs/improve-setup/`) is complete: a Go binary plus macOS `.app` bundle that mirrors a work Exchange/O365 calendar to a CalDAV server every 15 minutes. Along the way we extracted the macOS EventKit bridge into a public package (`pkg/eventkit`) with a clean Go API and a change-notification facility (`ChangeCount` / `WaitForChange` / `ObserveChanges`).

This spec covers the next things built on top of that foundation:

1. **`meeting-alerter`** — a small CLI/`launchd` daemon that posts a macOS notification a configurable number of minutes before each upcoming meeting. Already scaffolded (`cmd/meeting-alerter/`), partially shipped, missing scheduling and persistent state.
2. **`internal/whenparse`** — a small natural-language time-window parser, used by `meeting-alerter list` and any other CLI flag that takes a time. Replaces the current minimum (`--from`, `--to`, `--day`, `--minutes`) with consistent grammar that handles English phrases like `tomorrow`, `next 3 days`, `3 days from now`, `this week`, `monday through friday`, `until friday`.

It also captures **future work** (TODO sections at the end) that we want to remember but aren't building yet:

- Repackaging this whole thing as a Kiro skill so the agent can drive setup, listing, and alerting through chat.
- Routing time-window phrases through an LLM as a conversation, instead of (or alongside) the hand-rolled grammar.

## Glossary

- **EventKit**: Apple's framework for reading/writing calendar data. Accessed from Go via a cgo bridge in `pkg/eventkit`.
- **TCC**: macOS Transparency, Consent, and Control — the privacy subsystem that gates Calendar access. Grants are tied to a signed `.app` bundle path, which is why both tools ship as bundles.
- **`.app` bundle**: A macOS application directory (`*.app/Contents/MacOS/...`) that TCC recognises as an identity for permission grants. CLIs in `~/bin` re-invoke through the bundle via `open` for any EventKit call.
- **`launchd`**: macOS init/scheduler. Both tools register a `LaunchAgent` plist to run on a schedule (sync) or stay resident (alerter).
- **`X-WORK-CAL-ID`**: Custom iCalendar property used to identify events that originated from the work calendar, so the sync engine can match work events to their CalDAV copies and the alerter can dedupe notifications.
- **CalDAV**: RFC 4791 calendar protocol. The sync target is a self-hosted CalDAV server (Radicale, Nextcloud, etc.).
- **`whenparse`**: This spec's natural-language time grammar. Returns either a single `time.Time` (instant) or a `(start, end)` pair (range).
- **Lookahead window**: How far into the future the alerter considers events. Default 60 minutes.
- **Notify-before window**: How many minutes before a meeting the alerter posts a notification. Default 5 minutes.
- **Sweep**: The alerter's periodic recheck (every 60 seconds) that supplements push notifications from EventKit, catching meetings that enter the lookahead window without an underlying EventKit change.

## Why now

Two reasons:

- The `--day` / `--from` / `--to` flags exist but each understands a slightly different syntax. Once you ship a tool that asks users for time windows, the question "what can I write here?" comes up immediately. A single grammar that all the flags understand is easier to document and easier to use.
- The alerter is genuinely useful as soon as the daemon piece is wired up. Several friction points (notification noise across restarts, lack of a `meeting-alerter install`) are small but real.

## Architecture summary

```text
┌─ Calendar.app ──── EventKit ────┐
│  (Exchange/O365)                │
└─────────────────────────────────┘
              │
              ▼
┌──────────── pkg/eventkit ──────────────────┐
│  RequestAccess / ListExchangeCalendars     │
│  FetchEvents / ChangeCount / WaitForChange │
│  ObserveChanges                            │
└────────────────────────────────────────────┘
       │                         │
       ▼                         ▼
┌─ work-cal-sync ─┐      ┌─ meeting-alerter ─┐
│ sync engine     │      │ watch loop        │
│ CalDAV client   │      │ list subcommand   │
│ wizard          │      │ wizard            │
└─────────────────┘      └────────────-──────┘
       │                         │
       ▼                         ▼
   CalDAV server          macOS Notification
   (iCloud, etc.)         Center (osascript)

         ▼                         ▼
       ┌─────────── internal/whenparse ─────────────┐
       │  ParseInstant / ParseRange                 │
       │  Used by --from / --to / --day / --when    │
       └────────────────────────────────────────────┘
```

Both tools ship as macOS `.app` bundles in `~/Applications` so TCC will grant Calendar access. The CLIs on `~/bin` fork through the bundles via `open` for any EventKit call. This is the same pattern from the `improve-setup` spec; reusing it for the alerter is by design.

## Requirements

### REQ-1: meeting-alerter `setup` wizard

- **What**: `meeting-alerter setup` prompts the user for a calendar, lookahead window in minutes, and notify-before window in minutes.
- **Why**: Same low-friction first-run pattern as `work-cal-sync setup`.
- **Acceptance criteria**:
  - Lists Exchange/O365 calendars from EventKit (via the bundle).
  - Prompts for `lookahead_minutes` (default 60).
  - Prompts for `notify_before_minutes` (default 5).
  - Persists `~/.config/meeting-alerter/config.json` with mode `0600`.
  - Re-running shows current values as defaults.
- **Status**: Built.

### REQ-2: `meeting-alerter list`

- **What**: Print upcoming meetings in a configurable window. Default is the user's configured lookahead from now.
- **Why**: Confidence check after `setup`; quick day-glance utility.
- **Acceptance criteria**:
  - Default window is `[now, now + lookahead_minutes)`.
  - Accepts the natural-language flags described in REQ-5.
  - Groups output by local date when the window spans multiple days.
  - Marks all-day events as such.
- **Status**: Built with the existing `--from`/`--to`/`--day`/`--minutes` flags. NL upgrade pending (REQ-5).

### REQ-3: `meeting-alerter watch`

- **What**: Long-running daemon that posts a macOS notification a configurable number of minutes before each upcoming meeting.
- **Why**: The whole point of the tool.
- **Acceptance criteria**:
  - Reacts to `EKEventStoreChangedNotification` (push) plus a 60-second sweep (covers events that just enter the window with no underlying change).
  - Notifies each meeting at most once per `watch` lifetime.
  - Posts via `osascript display notification` (no external library dependency).
  - Logs structured events: `watch: started`, `watch: notified`, `watch: shutting down`.
- **Status**: Built.

### REQ-4: `meeting-alerter install` / `uninstall`

- **What**: Subcommands that schedule the watcher under `launchd` and tear it down cleanly.
- **Why**: Right now users have to write the plist by hand. Same convenience `work-cal-sync install` provides.
- **Acceptance criteria**:
  - `install` resolves the absolute path of the running CLI binary, generates a plist with `KeepAlive=true` and `RunAtLoad=true`, writes it to `~/Library/LaunchAgents/tel.dead.meeting-alerter.plist`, loads the job. Idempotent.
  - `install` triggers `setup` if no config exists.
  - `uninstall` confirms with the user, unloads the job, removes the plist, removes `~/.config/meeting-alerter/`. Does not remove the bundle, the binary, or events on the calendar.
  - The plist points at the bundle path (`~/Applications/meeting-alerter.app/Contents/MacOS/meeting-alerter`) rather than the bare CLI, so the launchd-spawned process inherits the right TCC attribution.
- **Status**: Not built. The user-guide currently documents a hand-written plist as a workaround.

### REQ-5: Natural-language time windows (`internal/whenparse`)

- **What**: A small, hand-rolled English-grammar parser that converts user-supplied phrases into either a `time.Time` (instant) or a `(start, end)` range. Used by `meeting-alerter list`'s `--from`/`--to`/`--day`/`--when` flags, and ready to be used by future flags in any tool in this repo.
- **Why**: The current flag set requires the user to remember three different syntaxes (RFC3339, `today`/`tomorrow`/YYYY-MM-DD, integer minutes). One grammar everywhere is easier to document and to use. Examples we want to support:
  - `meeting-alerter list --when "today"`
  - `meeting-alerter list --when "next 3 days"`
  - `meeting-alerter list --from tomorrow --to "three days from now"`
  - `meeting-alerter list --when "monday through friday"`
  - `meeting-alerter list --when "rest of the week"`
- **Why hand-roll, not a library**: `github.com/markusmobius/go-dateparser` only handles single instants (it returns one `time.Time` per parse) and adds ~2–3 MB of locale data. Range and composite phrases would still need a custom layer on top. Hand-rolling a small grammar tailored to the known phrase set is tighter and dependency-free.
- **Acceptance criteria**:
  - `ParseInstant(phrase, now) (time.Time, error)` handles: `now`, `today`, `tomorrow`, `yesterday`, `in N {minutes,hours,days,weeks}`, `N {minutes,hours,days,weeks} from now`, `N {minutes,hours,days,weeks} ago`, the seven weekday names (next occurrence, snapped to local-midnight), `today at HH:MM`, `tomorrow at HH:MM`, `<weekday> at HH:MM`, full RFC3339, and the existing local-time formats `YYYY-MM-DD`, `YYYY-MM-DDTHH:MM`, `YYYY-MM-DD HH:MM`.
  - `ParseRange(phrase, now) (start, end time.Time, err error)` handles: any instant from above (resolved to a 24-hour local-day window when the input is day-precision), `today`, `tomorrow`, `yesterday`, `next N {minutes,hours,days,weeks}`, `last N {minutes,hours,days,weeks}`, `this week`, `next week`, `last week`, `rest of the week`, `<weekday>` (full day), `<weekday> through <weekday>` (range across the same week, clamped forward), `until <weekday>` and `until <date>` (now → end of that day), and composite `<instant> through <instant>`.
  - "3 days from now" resolves to the **24-hour local-day window** starting at midnight on day +3 (per the conversation that led here). "Next 3 days" resolves to a **72-hour window from now**.
  - Week boundary: Sunday-start (US default).
  - Phrases are case-insensitive. Whitespace is collapsed.
  - Unrecognized input returns a descriptive error including the input string.
  - Comprehensive table-driven tests.
- **Status**: Not built. This is the headline new feature.

### REQ-6: Persisted notification state (`meeting-alerter watch`)

- **What**: `watch` persists which meetings it has already alerted on, keyed by `X-WORK-CAL-ID`, so restarting the daemon doesn't re-fire alerts for meetings still in the window.
- **Why**: Right now the `notified` map is in-memory only. A `launchctl unload && load` cycle re-alerts every still-upcoming meeting.
- **Acceptance criteria**:
  - State file at `~/.config/meeting-alerter/notified.json`.
  - Stores a map of `external_id → meeting_start_unix`.
  - Read on startup; write atomically after each notification (tmp file + rename).
  - Pruned on each sweep: drop entries whose `meeting_start_unix` is more than 1 hour in the past, so the file doesn't grow unbounded.
- **Status**: Not built. The trade-off here is small — most users won't restart the daemon often — so this is lower priority than REQ-4 and REQ-5.

### REQ-7: Documentation

- **What**: User guide and architecture doc cover both tools end to end, plus a troubleshooting doc that captures the gotchas we hit.
- **Acceptance criteria**:
  - `docs/user-guide.md`: end-to-end install, setup, day-to-day, uninstall for both tools, plus a coexistence-with-Python section.
  - `docs/architecture.md`: components, data flow, TCC model, wire formats, package surface, instructions for reusing `pkg/eventkit` in third-party tools.
  - `docs/troubleshooting.md`: every TCC, CalDAV, sync, and build problem we hit, with the fix.
  - The README is a lean entry point that links to the three docs.
- **Status**: Built.

## Non-requirements (out of scope)

- Localizing the natural-language parser to anything other than English. The phrase set is intentionally English-only; a future LLM-based variant (see TODOs) would be the place to add multilingual support.
- Two-way sync. Same as the original `work-cal-sync` spec.
- A GUI or menu-bar app for either tool.
- Phone-side alerting (the macOS-only constraint inherits from EventKit).
- Recurring-event exception handling beyond what EventKit already returns. Both tools deliberately treat each event-instance EventKit reports as opaque.

## TODO (future work, not in this spec)

These are recorded so we don't forget them. Each is its own follow-up effort.

### TODO-1: Repackage as a Kiro skill

Wrap `work-cal-sync` and `meeting-alerter` as a Kiro skill so the agent can drive them through chat. Rough sketch:

- **Skill surface**: a single skill named `calendar-tools` exposing functions like `list_meetings(window)`, `next_meeting()`, `sync_now()`, `silence_meeting(id, minutes)`, `setup_status()`.
- **Backing implementation**: the skill calls the existing CLIs via `exec`, parsing their structured (slog) output. No new EventKit work; the bundles already grant access correctly.
- **Where the skill lives**: `~/.kiro/skills/calendar-tools/` or workspace-scoped at `.kiro/skills/calendar-tools/`. POWER.md describes the skill; `commands/` directory contains shell wrappers; an MCP server (optional) exposes the same surface programmatically.
- **Why**: it's the natural endpoint for the natural-language work. Once the agent can answer "what's on my calendar tomorrow afternoon?" by calling `list_meetings`, the user never has to remember the flag syntax.

### TODO-2: AI-driven time conversation

Once the hand-rolled `whenparse` is in place, optionally also support an LLM-driven mode for time windows:

- **Trigger**: a `--when` value the hand-rolled parser cannot handle, or an explicit `--ai` flag, or always when running inside a Kiro skill.
- **Behaviour**: send the phrase plus the current time and locale to a small LLM (could be a local model via Ollama for privacy, or whatever the surrounding system is configured to use), expect a JSON response of the shape:

  ```json
  {"start": "2026-05-25T13:00:00-07:00", "end": "2026-05-25T17:00:00-07:00",
   "interpretation": "Monday afternoon (1 PM to 5 PM local)"}
  ```

  Echo the `interpretation` back to the user so they can confirm the agent guessed right.
- **Conversation**: when the LLM is uncertain ("monday afternoon" — whose definition of afternoon?), have it ask a clarifying question rather than guessing. The CLI prints the question, reads a one-line answer, and re-queries the model with the additional context.
- **Why this comes later**: the hand-rolled grammar covers 95% of the realistic phrase set with deterministic, fast, dependency-free behaviour. The LLM path is only worth it for the long-tail phrases the grammar can't cover, and only if we're already inside a chat-driven UI (which is the Kiro skill case in TODO-1). Doing both lets the deterministic path stay fast and only burn tokens when the user writes something unusual.
- **Privacy note**: the prompt only ever needs the user-supplied phrase plus the current local time. No calendar contents leave the machine.
