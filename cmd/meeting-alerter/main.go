//go:build darwin

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/djdead/work-cal-sync/internal/whenparse"
	"github.com/djdead/work-cal-sync/pkg/eventkit"
)

// main dispatches subcommands. The pattern intentionally mirrors
// cmd/work-cal-sync: a tiny switch over os.Args[1].
func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "setup":
		runSetup(os.Args[2:])
	case "watch":
		runWatch(os.Args[2:])
	case "list":
		runList(os.Args[2:])
	case "install":
		runInstall(os.Args[2:])
	case "uninstall":
		runUninstall(os.Args[2:])
	case "request-access":
		runRequestAccess(os.Args[2:])
	case "list-calendars-internal":
		runListCalendarsInternal(os.Args[2:])
	case "fetch-events-internal":
		runFetchEventsInternal(os.Args[2:])
	case "wait-for-change-internal":
		runWaitForChangeInternal(os.Args[2:])
	case "-h", "--help", "help":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "meeting-alerter: unknown subcommand %q\n\n", os.Args[1])
		printUsage()
		os.Exit(2)
	}
}

func printUsage() {
	const text = `meeting-alerter — macOS notifications a few minutes before each work meeting.

Usage:
  meeting-alerter [subcommand]

Subcommands:
  setup             interactive configuration wizard
  watch             run the alerter loop (typically launched by launchd or manually)
  list              one-shot: print meetings in a window (defaults to the configured horizon)
  install           schedule the watcher via launchd (runs setup if needed)
  uninstall         confirm, then remove the launchd job and config dir
  help, -h, --help  print this help text

Common flags:
  -v, --verbose     enable per-event debug logging
  -q, --quiet       suppress per-event logging

list-only flags:
  --minutes N                window of N minutes from now
  --when PHRASE              natural-language window (e.g. "today",
                             "next 3 days", "monday through friday",
                             "rest of the week")
  --day PHRASE               natural-language day or date (e.g. today,
                             tomorrow, monday, 2026-05-25)
  --from PHRASE              window start (natural-language or RFC3339)
  --to   PHRASE              window end (natural-language or RFC3339)

Bundled into a macOS .app at ~/Applications/meeting-alerter.app so EventKit
permission is attributed correctly. Without the bundle the watcher cannot
read your calendar. See the README for the build / install commands.
`
	fmt.Print(text)
}

// ── Config ────────────────────────────────────────────────────────────

// Config persists the user's choices from setup so subsequent runs can
// start without prompts. Stored as JSON at ~/.config/meeting-alerter/
// config.json with mode 0600 (no sensitive data, but matches the
// work-cal-sync convention).
type Config struct {
	WorkCalendarID    string `json:"work_calendar_id"`
	WorkCalendarName  string `json:"work_calendar_name"`
	LookaheadMinutes  int    `json:"lookahead_minutes"`
	NotifyBeforeMins  int    `json:"notify_before_minutes"`
}

func configPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "meeting-alerter", "config.json"), nil
}

func loadConfig() (*Config, error) {
	p, err := configPath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", p, err)
	}
	return &cfg, nil
}

func saveConfig(cfg *Config) error {
	p, err := configPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, data, 0o600)
}

// ── Logging ───────────────────────────────────────────────────────────

func extractVerbosity(args []string) (slog.Level, []string) {
	level := slog.LevelInfo
	out := args[:0]
	for _, a := range args {
		switch a {
		case "-v", "--verbose":
			level = slog.LevelDebug
		case "-q", "--quiet":
			level = slog.LevelInfo
		default:
			out = append(out, a)
		}
	}
	return level, out
}

func newLogger(level slog.Level) *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
}

// ── Subcommands ───────────────────────────────────────────────────────

// runSetup is the interactive wizard. It uses the bundle to enumerate
// calendars (so TCC honors Calendar access) and writes the config file.
func runSetup(args []string) {
	level, _ := extractVerbosity(args)
	log := newLogger(level)

	existing, err := loadConfig()
	if err != nil {
		log.Error("setup: load existing config failed", "err", err)
		os.Exit(1)
	}

	cals, err := listCalendarsViaBundle()
	if err != nil {
		log.Error("setup: list calendars failed", "err", err)
		os.Exit(1)
	}
	if len(cals) == 0 {
		log.Error("setup: no Exchange/O365 calendars found",
			"hint", "add your work account in System Settings → Internet Accounts")
		os.Exit(1)
	}

	fmt.Println("\nWhich calendar should I watch?")
	defaultIdx := -1
	for i, c := range cals {
		marker := " "
		if existing != nil && c.Identifier == existing.WorkCalendarID {
			marker = "*"
			defaultIdx = i
		}
		fmt.Printf(" %s %d) %s  (%s)\n", marker, i+1, c.Title, c.SourceTitle)
	}
	pickIdx := promptInt("Enter number", defaultIdx+1, 1, len(cals))
	pick := cals[pickIdx-1]

	defaultLookahead := 60
	defaultNotify := 5
	if existing != nil {
		if existing.LookaheadMinutes > 0 {
			defaultLookahead = existing.LookaheadMinutes
		}
		if existing.NotifyBeforeMins > 0 {
			defaultNotify = existing.NotifyBeforeMins
		}
	}
	lookahead := promptInt("How many minutes ahead should I scan", defaultLookahead, 5, 24*60)
	notifyBefore := promptInt("How many minutes before each meeting to notify", defaultNotify, 0, lookahead)

	cfg := &Config{
		WorkCalendarID:   pick.Identifier,
		WorkCalendarName: pick.Title,
		LookaheadMinutes: lookahead,
		NotifyBeforeMins: notifyBefore,
	}
	if err := saveConfig(cfg); err != nil {
		log.Error("setup: save config failed", "err", err)
		os.Exit(1)
	}

	p, _ := configPath()
	fmt.Printf("\n✓ Config saved to %s\n", p)
	fmt.Println("Run `meeting-alerter watch` to start the alerter, or `meeting-alerter list` to preview upcoming meetings.")
}

// runList prints upcoming meetings within the configured horizon and
// exits. Useful for verifying the wizard picked the right calendar
// without committing to a long-running watcher.
//
// Flags:
//
//	--from PHRASE                            window start (natural-language or RFC3339)
//	--to   PHRASE                            window end   (natural-language or RFC3339)
//	--day  PHRASE                            shorthand for a single-day window
//	--when PHRASE                            full natural-language window
//	--minutes <N>                            window of N minutes from now
//
// Defaults to "now ... now+config.LookaheadMinutes" when no flags are
// passed. --when is mutually exclusive with every other window flag.
// --minutes cannot combine with --from/--to/--day. --from and --to
// must be supplied together. The natural-language grammar is the same
// for --when, --day, --from, and --to (see internal/whenparse for the
// full reference).
func runList(args []string) {
	level, args := extractVerbosity(args)
	log := newLogger(level)

	cfg := mustLoadConfig(log)

	start, end, err := parseListWindow(args, cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "list: %v\n\n", err)
		fmt.Fprintln(os.Stderr, listUsage)
		os.Exit(2)
	}

	events, err := fetchEventsViaBundle(cfg.WorkCalendarID, start, end)
	if err != nil {
		log.Error("list: fetch failed", "err", err)
		os.Exit(1)
	}
	sort.Slice(events, func(i, j int) bool { return events[i].Start.Before(events[j].Start) })

	if len(events) == 0 {
		fmt.Printf("No meetings between %s and %s.\n",
			start.Format("2006-01-02 15:04"),
			end.Format("2006-01-02 15:04"))
		return
	}
	fmt.Printf("Meetings between %s and %s:\n",
		start.Format("2006-01-02 15:04"),
		end.Format("2006-01-02 15:04"))

	// Group by local date so multi-day windows are easy to scan.
	var lastDate string
	for _, ev := range events {
		date := ev.Start.Local().Format("Mon 2006-01-02")
		if date != lastDate {
			fmt.Printf("\n%s\n", date)
			lastDate = date
		}
		timestr := ev.Start.Local().Format("15:04")
		if ev.AllDay {
			timestr = "all-day"
		}
		fmt.Printf("  %-7s — %s (%s)\n",
			timestr,
			displayTitle(ev.Title),
			displayLocation(ev.Location))
	}
}

const listUsage = `Usage:
  meeting-alerter list [flags]

Flags:
  --minutes N                window of N minutes from now
  --when PHRASE              natural-language window (e.g. "today",
                             "next 3 days", "monday through friday",
                             "rest of the week", "this week")
  --day PHRASE               natural-language day or date (e.g. today,
                             tomorrow, monday, 2026-05-25)
  --from PHRASE              window start (natural-language or RFC3339)
  --to   PHRASE              window end (natural-language or RFC3339)
  -v, --verbose              debug logging
  -q, --quiet                suppress per-event logging`

// parseListWindow turns the list-subcommand args into a [start,end)
// window. Returns the configured default when no flags are present.
func parseListWindow(args []string, cfg *Config) (time.Time, time.Time, error) {
	return parseListWindowAt(args, cfg, time.Now())
}

// parseListWindowAt is parseListWindow with an explicit "now". Pulled
// out so tests can pin time without monkey-patching the clock.
func parseListWindowAt(args []string, cfg *Config, now time.Time) (time.Time, time.Time, error) {
	// Default: now ... now + cfg.LookaheadMinutes.
	defaultStart := now
	defaultEnd := now.Add(time.Duration(cfg.LookaheadMinutes) * time.Minute)

	var (
		fromStr, toStr, dayStr, whenStr string
		minutes                         int
		hasMinutes, hasWhen             bool
	)

	// Pull off recognized flags. Anything left over is an error so
	// users notice typos rather than silently getting the default.
	i := 0
	for i < len(args) {
		a := args[i]
		switch {
		case a == "--from" && i+1 < len(args):
			fromStr = args[i+1]
			i += 2
		case strings.HasPrefix(a, "--from="):
			fromStr = strings.TrimPrefix(a, "--from=")
			i++
		case a == "--to" && i+1 < len(args):
			toStr = args[i+1]
			i += 2
		case strings.HasPrefix(a, "--to="):
			toStr = strings.TrimPrefix(a, "--to=")
			i++
		case a == "--day" && i+1 < len(args):
			dayStr = args[i+1]
			i += 2
		case strings.HasPrefix(a, "--day="):
			dayStr = strings.TrimPrefix(a, "--day=")
			i++
		case a == "--when" && i+1 < len(args):
			whenStr = args[i+1]
			hasWhen = true
			i += 2
		case strings.HasPrefix(a, "--when="):
			whenStr = strings.TrimPrefix(a, "--when=")
			hasWhen = true
			i++
		case a == "--minutes" && i+1 < len(args):
			n, err := strconv.Atoi(args[i+1])
			if err != nil {
				return time.Time{}, time.Time{}, fmt.Errorf("--minutes must be an integer, got %q", args[i+1])
			}
			minutes = n
			hasMinutes = true
			i += 2
		case strings.HasPrefix(a, "--minutes="):
			n, err := strconv.Atoi(strings.TrimPrefix(a, "--minutes="))
			if err != nil {
				return time.Time{}, time.Time{}, fmt.Errorf("--minutes must be an integer, got %q", a)
			}
			minutes = n
			hasMinutes = true
			i++
		default:
			return time.Time{}, time.Time{}, fmt.Errorf("unknown flag %q", a)
		}
	}

	// --when specifies a complete range; nothing else can compose
	// with it without the user being explicit.
	if hasWhen {
		if fromStr != "" || toStr != "" || dayStr != "" || hasMinutes {
			return time.Time{}, time.Time{}, errors.New("--when cannot be combined with --from/--to/--day/--minutes")
		}
		return whenparse.ParseRange(whenStr, now)
	}

	// --minutes wins over --from/--to/--day when present; nothing
	// else can compose with it without the user being explicit.
	if hasMinutes {
		if minutes <= 0 {
			return time.Time{}, time.Time{}, fmt.Errorf("--minutes must be positive, got %d", minutes)
		}
		if fromStr != "" || toStr != "" || dayStr != "" {
			return time.Time{}, time.Time{}, errors.New("--minutes cannot be combined with --from/--to/--day")
		}
		return now, now.Add(time.Duration(minutes) * time.Minute), nil
	}

	if dayStr != "" {
		if fromStr != "" || toStr != "" {
			return time.Time{}, time.Time{}, errors.New("--day cannot be combined with --from or --to")
		}
		return whenparse.ParseRange(dayStr, now)
	}

	if fromStr == "" && toStr == "" {
		return defaultStart, defaultEnd, nil
	}
	if fromStr == "" || toStr == "" {
		return time.Time{}, time.Time{}, errors.New("--from and --to must be supplied together")
	}
	start, err := whenparse.ParseInstant(fromStr, now)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("--from: %w", err)
	}
	end, err := whenparse.ParseInstant(toStr, now)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("--to: %w", err)
	}
	if !end.After(start) {
		return time.Time{}, time.Time{}, errors.New("--to must be after --from")
	}
	return start, end, nil
}

// runWatch is the alerter loop. It reacts to EventKit's
// store-changed notification (no polling) and additionally re-checks
// every minute so meetings that simply "arrive in the window" trigger
// notifications even when nothing on the calendar has changed.
//
// State (which events have already been notified for) is persisted to
// ~/.config/meeting-alerter/notified.json (REQ-6). The watcher reads
// it on startup so a launchd-driven restart inside the lookahead
// window doesn't re-fire alerts the user already saw, writes after
// every notification, and prunes stale entries each sweep so the file
// can't grow without bound.
func runWatch(args []string) {
	level, _ := extractVerbosity(args)
	log := newLogger(level)
	cfg := mustLoadConfig(log)

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	notify := time.Duration(cfg.NotifyBeforeMins) * time.Minute
	horizon := time.Duration(cfg.LookaheadMinutes) * time.Minute

	// Load persisted notification state up front so the first check()
	// can see what we've already notified for. A read failure here is
	// fatal: it usually means $HOME is misconfigured, and silently
	// starting fresh would re-notify every meeting in the window.
	// (Missing-file and parse-error cases are handled inside
	// loadNotifiedState and return an empty state, not an error.)
	state, err := loadNotifiedState()
	if err != nil {
		log.Error("watch: load notified state failed", "err", err)
		os.Exit(1)
	}
	log.Info("watch: state loaded", "entries", len(state.Entries))

	tick := time.NewTicker(60 * time.Second)
	defer tick.Stop()

	// changeCh is signalled whenever EventKit reports a change. Use
	// the bundle-routed waiter (see runWaitForChangeInternal) so
	// permission is granted via Launch Services.
	changeCh := make(chan struct{}, 1)
	go func() {
		for ctx.Err() == nil {
			if err := waitForChangeViaBundle(30 * time.Second); err != nil {
				log.Debug("watch: wait-for-change errored", "err", err)
				time.Sleep(5 * time.Second)
				continue
			}
			select {
			case changeCh <- struct{}{}:
			default:
			}
		}
	}()

	check := func() {
		now := time.Now()
		// Drop entries whose meeting is well past so the file can't
		// grow unbounded over a long-running watcher. Done first so
		// the rest of the sweep (and the post-notification save)
		// works against a trimmed state.
		if dropped := state.Prune(now); dropped > 0 {
			log.Info("watch: state pruned", "dropped", dropped)
		}
		end := now.Add(horizon)
		events, err := fetchEventsViaBundle(cfg.WorkCalendarID, now, end)
		if err != nil {
			log.Error("watch: fetch failed", "err", err)
			return
		}
		log.Debug("watch: scanned", "events", len(events), "now", now)
		for _, ev := range events {
			if state.Has(ev.ExternalID) {
				continue
			}
			until := time.Until(ev.Start)
			if until <= notify && until > -1*time.Minute {
				postNotification(ev, until, log)
				state.Mark(ev.ExternalID, ev.Start)
				// A failed save means the next restart may
				// re-notify this meeting — annoying but not
				// dangerous, so log and keep going rather than
				// bailing on the whole sweep.
				if err := saveNotifiedState(state); err != nil {
					log.Warn("watch: save notified state failed",
						"err", err, "work_id", ev.ExternalID)
				}
			}
		}
	}

	check()
	log.Info("watch: started",
		"calendar", cfg.WorkCalendarName,
		"lookahead_minutes", cfg.LookaheadMinutes,
		"notify_before_minutes", cfg.NotifyBeforeMins)

	for {
		select {
		case <-ctx.Done():
			log.Info("watch: shutting down")
			return
		case <-tick.C:
			check()
		case <-changeCh:
			log.Debug("watch: EventKit reported change; re-scanning")
			check()
		}
	}
}

// postNotification displays a macOS Notification Center banner for the
// given event using osascript. We use the system's built-in
// AppleScript bridge rather than pulling in a notification library
// because it has no dependencies and works on every macOS version this
// tool supports.
func postNotification(ev eventkit.Event, until time.Duration, log *slog.Logger) {
	title := fmt.Sprintf("Meeting in %d min", int(until.Round(time.Minute).Minutes()))
	body := displayTitle(ev.Title)
	if loc := strings.TrimSpace(ev.Location); loc != "" {
		body = body + " — " + loc
	}
	// AppleScript string escaping: backslash and double quote.
	esc := func(s string) string {
		s = strings.ReplaceAll(s, `\`, `\\`)
		s = strings.ReplaceAll(s, `"`, `\"`)
		return s
	}
	script := fmt.Sprintf(`display notification "%s" with title "%s"`, esc(body), esc(title))
	cmd := exec.Command("osascript", "-e", script)
	if err := cmd.Run(); err != nil {
		log.Error("watch: notification failed", "err", err, "title", title, "body", body)
		return
	}
	log.Info("watch: notified",
		"work_id", ev.ExternalID,
		"title", body,
		"start", ev.Start,
		"in_minutes", int(until.Round(time.Minute).Minutes()))
}

// ── install / uninstall ───────────────────────────────────────────────

// alerterLogPath is where launchd's stdout/stderr for the watcher are
// captured. Matches the design's "{{.LogPath}} is
// ~/Library/Logs/meeting-alerter.log". Centralised so install,
// uninstall, and any future status command resolve it the same way.
func alerterLogPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, "Library", "Logs", "meeting-alerter.log"), nil
}

// runInstall registers (or re-registers) the launchd watcher job.
//
// The flow is:
//
//  1. If no config exists, run the setup wizard first so the scheduled
//     watcher has something to do once it starts (REQ-4: "install
//     triggers setup when needed").
//  2. Resolve the bundle binary path. The plist points at the bundle
//     so the launchd-spawned process inherits the .app's TCC identity
//     for Calendar access.
//  3. Render the plist for that binary path and the standard log
//     path.
//  4. Unload any existing job, install the new plist, then load the
//     job. Unload-before-load makes the operation idempotent —
//     re-running install to update the bundle path is a supported
//     workflow (REQ-4: "Idempotent").
//  5. Print the resulting plist path and log path so the user knows
//     where to look.
//
// On any fatal error the cause is logged and the process exits 1.
func runInstall(args []string) {
	level, _ := extractVerbosity(args)
	log := newLogger(level)

	// If no config exists yet, run setup first. Surfacing the
	// existing-config error here (rather than swallowing it) keeps
	// install honest about why setup is or isn't being invoked.
	cfg, err := loadConfig()
	if err != nil {
		log.Error("install: load config failed", "err", err)
		os.Exit(1)
	}
	if cfg == nil {
		fmt.Println("No config found. Running setup first...")
		runSetup(nil)
	}

	binaryPath, err := bundleBinaryPath()
	if err != nil {
		log.Error("install: resolve bundle binary path failed", "err", err)
		os.Exit(1)
	}

	logPath, err := alerterLogPath()
	if err != nil {
		log.Error("install: resolve log path failed", "err", err)
		os.Exit(1)
	}

	data := generatePlist(binaryPath, logPath)

	// Unload any existing job before reinstalling. unloadJob is
	// idempotent (no-op if the plist or job is missing), so this is
	// safe on a first install too.
	if err := unloadJob(); err != nil {
		log.Error("install: unload existing job failed", "err", err)
		os.Exit(1)
	}
	if err := installPlist(data); err != nil {
		log.Error("install: write plist failed", "err", err)
		os.Exit(1)
	}
	if err := loadJob(); err != nil {
		log.Error("install: load job failed", "err", err)
		os.Exit(1)
	}

	p, err := plistPath()
	if err != nil {
		// Both installPlist and loadJob already resolved this path
		// without error, so reaching here is unlikely; fall back to a
		// generic message rather than panicking.
		log.Error("install: resolve plist path failed", "err", err)
		os.Exit(1)
	}

	fmt.Println("Installed.")
	fmt.Printf("  plist: %s\n", p)
	fmt.Printf("  log:   %s\n", logPath)
	fmt.Println("The watcher will start now and respawn if it ever exits.")
}

// runUninstall reverses what install did. It confirms with the user,
// unloads the job, removes the plist, and deletes the config dir.
//
// Per REQ-4 it deliberately does NOT touch:
//
//   - the .app bundle in ~/Applications (the user installed it via
//     `make install-meeting-alerter`; uninstall is not the right tool
//     to remove it)
//   - the meeting-alerter binary on $PATH (we have no idea where the
//     user put it — go install, Homebrew, or manual copy)
//   - the watcher's log file at ~/Library/Logs/meeting-alerter.log
//     (users may want to keep it for debugging)
//   - any events on the calendar itself
//
// Confirmation defaults to "no" — uninstall is destructive enough that
// an accidental Enter key should not wipe the config. A non-TTY stdin
// (piped input, scripted run) is also treated as "no" unless the user
// explicitly types `y`/`yes`.
//
// Failures during the unload/remove steps are reported but do not
// abort the uninstall: the user expects "remove everything" to do its
// best even if individual pieces are missing.
func runUninstall(args []string) {
	level, _ := extractVerbosity(args)
	log := newLogger(level)

	// Resolve the paths up front so the confirmation message tells
	// the user exactly what will go away.
	p, err := plistPath()
	if err != nil {
		log.Error("uninstall: resolve plist path failed", "err", err)
		os.Exit(1)
	}
	cfgPath, err := configPath()
	if err != nil {
		log.Error("uninstall: resolve config path failed", "err", err)
		os.Exit(1)
	}
	configDir := filepath.Dir(cfgPath)

	fmt.Println("This will remove the following:")
	fmt.Printf("  launchd plist: %s\n", p)
	fmt.Printf("  config dir:    %s\n", configDir)
	fmt.Println("It will NOT remove:")
	fmt.Println("  - the meeting-alerter.app bundle")
	fmt.Println("  - the meeting-alerter binary on your PATH")
	fmt.Println("  - the watcher log at ~/Library/Logs/meeting-alerter.log")
	fmt.Println("  - any events on your calendar")
	fmt.Println()

	if !confirmUninstall(os.Stdin, os.Stdout) {
		fmt.Println("Aborted.")
		return
	}

	if err := unloadJob(); err != nil {
		log.Warn("uninstall: unload launchd job failed; continuing", "err", err)
	} else {
		fmt.Println("Unloaded launchd job.")
	}

	if err := removePlist(); err != nil {
		log.Warn("uninstall: remove plist failed; continuing", "err", err)
	} else {
		fmt.Printf("Removed plist: %s\n", p)
	}

	// Removing the directory rather than just config.json sweeps up
	// notified.json (REQ-6 state) and any future siblings without a
	// per-file dance. We deliberately use os.RemoveAll so a missing
	// directory is a no-op.
	if err := os.RemoveAll(configDir); err != nil {
		log.Warn("uninstall: remove config dir failed; continuing",
			"path", configDir, "err", err)
	} else {
		fmt.Printf("Removed config dir: %s\n", configDir)
	}
}

// confirmUninstall reads a [y/N] confirmation from in. Returns true
// only when the user explicitly types y/yes (case-insensitive).
//
// When stdin is not a terminal (piped or redirected input) the answer
// still has to be an explicit y/yes — there's no implicit "yes" from a
// non-interactive run. EOF and any other answer are treated as "no",
// matching the [y/N] convention.
func confirmUninstall(in io.Reader, out io.Writer) bool {
	prompt := "Continue? [y/N]: "
	if _, err := fmt.Fprint(out, prompt); err != nil {
		return false
	}

	// bufio.NewReader handles both interactive and piped input
	// uniformly; uninstall is simple enough not to need a richer
	// Prompter (see internal/sync/prompt.go for that pattern).
	reader := bufio.NewReader(in)
	line, err := reader.ReadString('\n')
	if err != nil && line == "" {
		// EOF on a non-interactive stdin → treat as "no", same as if
		// the user had hit Enter at the prompt.
		return false
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	default:
		return false
	}
}

// ── Helpers ───────────────────────────────────────────────────────────

func mustLoadConfig(log *slog.Logger) *Config {
	cfg, err := loadConfig()
	if err != nil {
		log.Error("load config failed", "err", err)
		os.Exit(1)
	}
	if cfg == nil {
		fmt.Fprintln(os.Stderr, "meeting-alerter: no config found. Run `meeting-alerter setup` first.")
		os.Exit(1)
	}
	return cfg
}

func displayTitle(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "(no title)"
	}
	return s
}

func displayLocation(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "no location"
	}
	if len(s) > 60 {
		return s[:57] + "…"
	}
	return s
}

// promptInt asks for an integer in [min,max] with a default. Falls back
// to the default on empty input or non-numeric. Three retries on invalid
// input, then panics — interactive wizards aren't meant to be scripted.
func promptInt(prompt string, def, minVal, maxVal int) int {
	for attempt := 0; attempt < 3; attempt++ {
		fmt.Printf("%s [default %d]: ", prompt, def)
		var line string
		_, _ = fmt.Scanln(&line)
		line = strings.TrimSpace(line)
		if line == "" {
			return def
		}
		n, err := strconv.Atoi(line)
		if err != nil || n < minVal || n > maxVal {
			fmt.Printf("  Please enter a number between %d and %d.\n", minVal, maxVal)
			continue
		}
		return n
	}
	fmt.Fprintln(os.Stderr, "too many invalid attempts")
	os.Exit(2)
	return 0
}

// ── Bundle-routed EventKit helpers ────────────────────────────────────
//
// macOS attributes Calendar access by Launch-Services launch, not by
// binary path. So when the foreground CLI needs an EventKit call we
// fork a child via `open meeting-alerter.app --args
// list-calendars-internal /tmp/result.json` and read the JSON result
// back. This is identical to the pattern in cmd/work-cal-sync.

func findBundlePath() string {
	home, err := os.UserHomeDir()
	if err == nil {
		p := filepath.Join(home, "Applications", "meeting-alerter.app")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	p := filepath.Join("/Applications", "meeting-alerter.app")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return ""
}

func runViaBundle(args []string, stdoutPath, stderrPath string) error {
	bundle := findBundlePath()
	if bundle == "" {
		return errors.New(
			"meeting-alerter.app not found in ~/Applications or /Applications. " +
				"Run `make install-meeting-alerter` first.")
	}
	openArgs := []string{
		"-W", "-n", "-a", bundle,
		"--stdout", stdoutPath,
		"--stderr", stderrPath,
		"--args",
	}
	openArgs = append(openArgs, args...)
	cmd := exec.Command("open", openArgs...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// runViaBundleWithResult runs the bundle and treats success as either:
//   - `open` exiting 0, OR
//   - `open` exiting non-zero but the bundle having written to
//     resultPath (a non-empty file).
//
// The dual check works around `open -W`'s race: when the bundle
// finishes before `open` can install its kqueue listener, recent macOS
// versions print "Unable to block on applications" and return 1, even
// though the bundle exited cleanly. Treating a populated resultPath as
// proof of success is more robust than parsing `open`'s message.
func runViaBundleWithResult(args []string, resultPath, stdoutPath, stderrPath string) error {
	runErr := runViaBundle(args, stdoutPath, stderrPath)
	if runErr == nil {
		return nil
	}
	if info, statErr := os.Stat(resultPath); statErr == nil && info.Size() > 0 {
		// Bundle succeeded; `open` just lost the race to attach.
		return nil
	}
	return runErr
}

func listCalendarsViaBundle() ([]eventkit.Calendar, error) {
	resultPath, stdoutPath, stderrPath, cleanup := mkTempPaths()
	defer cleanup()

	if err := runViaBundleWithResult(
		[]string{"list-calendars-internal", resultPath},
		resultPath, stdoutPath, stderrPath,
	); err != nil {
		errBytes, _ := os.ReadFile(stderrPath)
		return nil, fmt.Errorf("bundle: %w (stderr: %s)", err, strings.TrimSpace(string(errBytes)))
	}
	data, err := os.ReadFile(resultPath)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, nil
	}
	var out []eventkit.Calendar
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func fetchEventsViaBundle(calendarID string, start, end time.Time) ([]eventkit.Event, error) {
	resultPath, stdoutPath, stderrPath, cleanup := mkTempPaths()
	defer cleanup()

	args := []string{
		"fetch-events-internal", resultPath,
		calendarID,
		strconv.FormatInt(start.Unix(), 10),
		strconv.FormatInt(end.Unix(), 10),
	}
	if err := runViaBundleWithResult(args, resultPath, stdoutPath, stderrPath); err != nil {
		errBytes, _ := os.ReadFile(stderrPath)
		return nil, fmt.Errorf("bundle: %w (stderr: %s)", err, strings.TrimSpace(string(errBytes)))
	}
	data, err := os.ReadFile(resultPath)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, nil
	}
	var out []eventkit.Event
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// waitForChangeViaBundle delegates to the bundle's
// wait-for-change-internal subcommand, which blocks inside the bundle
// until EventKit reports a change. It returns when the bundle exits
// (either due to a change or a timeout).
func waitForChangeViaBundle(timeout time.Duration) error {
	resultPath, stdoutPath, stderrPath, cleanup := mkTempPaths()
	defer cleanup()

	args := []string{
		"wait-for-change-internal",
		resultPath,
		strconv.FormatFloat(timeout.Seconds(), 'f', 3, 64),
	}
	if err := runViaBundleWithResult(args, resultPath, stdoutPath, stderrPath); err != nil {
		errBytes, _ := os.ReadFile(stderrPath)
		return fmt.Errorf("bundle: %w (stderr: %s)", err, strings.TrimSpace(string(errBytes)))
	}
	return nil
}

func mkTempPaths() (resultPath, stdoutPath, stderrPath string, cleanup func()) {
	r, _ := os.CreateTemp("", "ma-result-*.json")
	resultPath = r.Name()
	_ = r.Close()
	o, _ := os.CreateTemp("", "ma-stdout-*")
	stdoutPath = o.Name()
	_ = o.Close()
	e, _ := os.CreateTemp("", "ma-stderr-*")
	stderrPath = e.Name()
	_ = e.Close()
	cleanup = func() {
		os.Remove(resultPath)
		os.Remove(stdoutPath)
		os.Remove(stderrPath)
	}
	return
}

// ── Internal subcommands (run inside the bundle) ──────────────────────

// runRequestAccess pops the macOS Calendar permission dialog. Only used
// once after the bundle is first installed.
func runRequestAccess(args []string) {
	level, _ := extractVerbosity(args)
	log := newLogger(level)
	log.Info("request-access starting", "auth_status_before", eventkit.AuthorizationStatus())
	granted, err := eventkit.RequestAccess(5 * time.Minute)
	if err != nil {
		log.Error("request-access errored", "err", err)
		os.Exit(1)
	}
	log.Info("request-access finished", "granted", granted, "auth_status_after", eventkit.AuthorizationStatus())
	if !granted {
		os.Exit(2)
	}
}

func runListCalendarsInternal(args []string) {
	level, args := extractVerbosity(args)
	log := newLogger(level)
	if len(args) < 1 {
		log.Error("list-calendars-internal: result path required")
		os.Exit(2)
	}
	resultPath := args[0]
	if granted, err := eventkit.RequestAccess(60 * time.Second); err != nil || !granted {
		log.Error("list-calendars-internal: access not granted", "err", err)
		os.Exit(2)
	}
	cals, err := eventkit.ListExchangeCalendars()
	if err != nil {
		log.Error("list-calendars-internal: list failed", "err", err)
		os.Exit(1)
	}
	data, _ := json.Marshal(cals)
	if err := os.WriteFile(resultPath, data, 0o600); err != nil {
		log.Error("list-calendars-internal: write failed", "err", err)
		os.Exit(1)
	}
}

func runFetchEventsInternal(args []string) {
	level, args := extractVerbosity(args)
	log := newLogger(level)
	if len(args) < 4 {
		log.Error("fetch-events-internal: requires resultPath calID startUnix endUnix")
		os.Exit(2)
	}
	resultPath := args[0]
	calID := args[1]
	startUnix, _ := strconv.ParseInt(args[2], 10, 64)
	endUnix, _ := strconv.ParseInt(args[3], 10, 64)
	if granted, err := eventkit.RequestAccess(60 * time.Second); err != nil || !granted {
		log.Error("fetch-events-internal: access not granted", "err", err)
		os.Exit(2)
	}
	events, err := eventkit.FetchEvents(calID, time.Unix(startUnix, 0), time.Unix(endUnix, 0))
	if err != nil {
		log.Error("fetch-events-internal: fetch failed", "err", err)
		os.Exit(1)
	}
	data, _ := json.Marshal(events)
	if err := os.WriteFile(resultPath, data, 0o600); err != nil {
		log.Error("fetch-events-internal: write failed", "err", err)
		os.Exit(1)
	}
}

// runWaitForChangeInternal blocks until EventKit reports a change or
// the timeout elapses, then exits. The watcher loop in the parent CLI
// invokes this through the bundle so the change observer runs with the
// bundle's TCC identity.
func runWaitForChangeInternal(args []string) {
	level, args := extractVerbosity(args)
	log := newLogger(level)
	if len(args) < 2 {
		log.Error("wait-for-change-internal: requires resultPath timeoutSeconds")
		os.Exit(2)
	}
	resultPath := args[0]
	timeoutSecs, _ := strconv.ParseFloat(args[1], 64)
	if granted, err := eventkit.RequestAccess(60 * time.Second); err != nil || !granted {
		log.Error("wait-for-change-internal: access not granted", "err", err)
		os.Exit(2)
	}
	last := eventkit.ChangeCount()
	next := eventkit.WaitForChange(last, time.Duration(timeoutSecs*float64(time.Second)))
	// We don't need to convey *what* changed back across the process
	// boundary — the parent simply re-fetches when this returns. Touch
	// the result file so callers can distinguish a clean exit from a
	// crash.
	_ = os.WriteFile(resultPath, []byte(strconv.FormatUint(next, 10)), 0o600)
}
