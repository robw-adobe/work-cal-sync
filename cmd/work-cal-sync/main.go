//go:build darwin

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/djdead/work-cal-sync/pkg/eventkit"
	"github.com/djdead/work-cal-sync/internal/sync"
)

// main dispatches to the appropriate subcommand based on os.Args[1].
//
// With no arguments, sync runs as the default action (this is the path
// launchd takes when invoking the binary on a schedule). Unknown first
// arguments are treated as flags to the sync command rather than errors,
// which keeps the door open for future sync-specific flags.
//
// Subcommand handlers are stubs at this stage; subsequent tasks fill in
// their implementations.
func main() {
	if len(os.Args) < 2 {
		runSync(nil)
		return
	}

	switch os.Args[1] {
	case "setup":
		runSetup(os.Args[2:])
	case "install":
		runInstall(os.Args[2:])
	case "uninstall":
		runUninstall(os.Args[2:])
	case "status":
		runStatus(os.Args[2:])
	case "request-access":
		runRequestAccess(os.Args[2:])
	case "list-calendars-internal":
		runListCalendarsInternal(os.Args[2:])
	case "fetch-events-internal":
		runFetchEventsInternal(os.Args[2:])
	case "-h", "--help", "help":
		printUsage()
	default:
		// Treat unknown args as flags to the sync command.
		runSync(os.Args[1:])
	}
}

// runSync executes a single sync pass. This is the path launchd takes when
// invoking the binary on its 15-minute schedule (no arguments).
//
// The args slice is currently ignored; it exists so future sync-specific
// flags can be parsed without changing the dispatcher in main. Logs go to
// stderr so launchd captures them to ~/Library/Logs/work-cal-sync.log.
//
// On any fatal condition this function calls os.Exit with a non-zero
// status. The engine itself emits the run summary via slog, so a
// successful exit is silent at the binary level.
func runSync(args []string) {
level, args := extractVerbosity(args)
	log := newLogger(level)
	_ = args

	cfg, err := sync.Load()
	if err != nil {
		log.Error("sync: load config failed", "err", err)
		os.Exit(1)
	}
	if cfg == nil {
		fmt.Fprintln(os.Stderr, "work-cal-sync: no config found. Run `work-cal-sync setup` first.")
		os.Exit(1)
	}

	password, err := sync.NewKeyringStore().Get(cfg.CalDAVUsername)
	if err != nil {
		log.Error("sync: read keychain password failed",
			"caldav_username", cfg.CalDAVUsername, "err", err)
		os.Exit(1)
	}

	client, err := sync.NewCalDAVClient(cfg.CalDAVServer, cfg.CalDAVUsername, password)
	if err != nil {
		log.Error("sync: build caldav client failed", "err", err)
		os.Exit(1)
	}
	client.SetCalendarURL(cfg.CalDAVCalendarURL)

	engine := sync.NewEngine()
	engine.Log = log
	engine.FetchCalDAV = client.FetchEvents
	engine.PutCalDAV = client.PutEvent
	engine.DeleteCalDAV = client.DeleteEvent

	// FetchEventKit must run inside the .app bundle (see
	// listCalendarsViaBundle for why). Replace the default direct call
	// with a bundle-routed one.
	engine.FetchEventKit = fetchEventsViaBundle

	ctx := context.Background()
	if _, err := engine.Sync(ctx, cfg); err != nil {
		log.Error("sync: failed", "err", err)
		os.Exit(1)
	}
}

// runRequestAccess invokes EventKit access request and exits. It is the
// path to call via `open -a work-cal-sync.app --args request-access`,
// which makes Launch Services attribute the request to the .app bundle
// (and its Info.plist) rather than the parent shell. Once permission is
// granted, subsequent invocations from any shell will inherit the
// already-granted state.
//
// Status code maps to authorization outcome:
//
//	0 — granted (FullAccess)
//	1 — request errored (logged to stderr)
//	2 — denied or otherwise unavailable (user clicked Don't Allow,
//	    or the system has the permission disabled)
//
// Use a long timeout (5 minutes) because the system dialog may sit
// behind other windows and the user needs time to find and click it.
func runRequestAccess(args []string) {
level, args := extractVerbosity(args)
	log := newLogger(level)
	_ = args

	statusBefore := eventkit.AuthorizationStatus()
	log.Info("request-access starting", "auth_status_before", statusBefore)

	granted, err := eventkit.RequestAccess(5 * time.Minute)
	if err != nil {
		log.Error("request-access: errored", "err", err)
		os.Exit(1)
	}

	statusAfter := eventkit.AuthorizationStatus()
	log.Info("request-access finished",
		"granted", granted,
		"auth_status_after", statusAfter)

	if !granted {
		os.Exit(2)
	}
}

// runSetup runs the interactive configuration wizard. It loads any
// existing config (so the wizard can offer previous values as defaults),
// builds adapters around the EventKit and CalDAV packages, and delegates
// to sync.CompleteSetup which handles persistence and Keychain writes.
//
// On any error the cause is logged to stderr and the process exits 1.
func runSetup(args []string) {
level, args := extractVerbosity(args)
	log := newLogger(level)
	_ = args

	existing, err := sync.Load()
	if err != nil {
		log.Error("setup: load existing config failed", "err", err)
		os.Exit(1)
	}

	prompter := sync.NewPrompter(os.Stdin, os.Stdout)
	ek := eventKitAdapter{}
	dialer := caldavDialerAdapter{}
	keyring := sync.NewKeyringStore()

	if _, err := sync.CompleteSetup(prompter, existing, ek, dialer, keyring); err != nil {
		log.Error("setup: failed", "err", err)
		os.Exit(1)
	}

	fmt.Println("Setup complete. Run `work-cal-sync install` to schedule.")
}

// eventKitAdapter satisfies sync.EventKitProvider by delegating to the
// real EventKit bridge. Before listing calendars it explicitly requests
// EventKit access so the user gets a system permission prompt on first
// run; without this, macOS 14+ silently returns an empty list when the
// authorization status is NotDetermined and the binary appears to "not
// find any Exchange/O365 calendars" even when one is configured.
type eventKitAdapter struct{}

func (eventKitAdapter) ListExchangeCalendars() ([]eventkit.Calendar, error) {
	// macOS attaches Calendar access to the launch method, not the
	// binary path. Direct execs from a shell get attributed to the
	// shell (which has no grant). Launching via `open` against the
	// bundle in ~/Applications makes Launch Services attribute the
	// process to the .app's bundle id, which DOES have a grant. So
	// we delegate the actual EventKit call to a subprocess launched
	// that way and read the result back through a temp file.
	return listCalendarsViaBundle()
}

// caldavDialerAdapter satisfies sync.CalDAVDialer by constructing a fresh
// CalDAVClient per call and listing its calendars. A new client per
// dial-test keeps credentials scoped to the wizard's request and avoids
// keeping connections around between prompts.
type caldavDialerAdapter struct{}

func (caldavDialerAdapter) ListCalendars(ctx context.Context, serverURL, username, password string) ([]sync.CalendarInfo, error) {
	client, err := sync.NewCalDAVClient(serverURL, username, password)
	if err != nil {
		return nil, err
	}
	return client.ListCalendars(ctx)
}

// runInstall installs (or re-installs) the launchd job that runs the
// sync on a 15-minute schedule.
//
// Steps, in order:
//  1. Resolve the absolute path of the running binary so launchd
//     invokes the same executable the user just ran.
//  2. Resolve the log path (~/Library/Logs/work-cal-sync.log).
//  3. If no config exists yet, run the setup wizard first (REQ-4:
//     "Triggers `setup` if no config exists").
//  4. Generate the plist with the resolved paths.
//  5. Unload any existing job with the same label, then install the
//     plist and load the job. Unload-before-load makes the operation
//     idempotent — re-running install to update the binary path is a
//     supported workflow (REQ-4).
//  6. Print a confirmation including the plist and log paths.
//
// On any fatal error the cause is logged and the process exits 1.
func runInstall(args []string) {
level, args := extractVerbosity(args)
	log := newLogger(level)
	_ = args

	// Resolve the absolute path of the running binary. EvalSymlinks
	// follows any symlink chain (e.g. ~/bin/work-cal-sync ->
	// /usr/local/bin/work-cal-sync) so launchd records a stable target
	// rather than the symlink itself.
	exe, err := os.Executable()
	if err != nil {
		log.Error("install: resolve executable path failed", "err", err)
		os.Exit(1)
	}
	binaryPath, err := filepath.EvalSymlinks(exe)
	if err != nil {
		log.Error("install: evaluate symlinks failed", "exe", exe, "err", err)
		os.Exit(1)
	}

	// Resolve the log path under ~/Library/Logs.
	home, err := os.UserHomeDir()
	if err != nil {
		log.Error("install: resolve home directory failed", "err", err)
		os.Exit(1)
	}
	logPath := filepath.Join(home, "Library", "Logs", "work-cal-sync.log")

	// If no config exists yet, run setup first so the scheduled job
	// has something to do once it fires.
	cfg, err := sync.Load()
	if err != nil {
		log.Error("install: load config failed", "err", err)
		os.Exit(1)
	}
	if cfg == nil {
		fmt.Println("No config found. Running setup first...")
		runSetup(nil)
	}

	// Render the plist for the resolved binary and log paths.
	data := sync.Generate(binaryPath, logPath)

	// Unload any existing job with the same label before loading the
	// new one. UnloadJob is idempotent (no-op if the plist or job is
	// missing), so this is safe on a first install too.
	if err := sync.UnloadJob(); err != nil {
		log.Error("install: unload existing job failed", "err", err)
		os.Exit(1)
	}

	if err := sync.InstallPlist(data); err != nil {
		log.Error("install: write plist failed", "err", err)
		os.Exit(1)
	}

	if err := sync.LoadJob(); err != nil {
		log.Error("install: load job failed", "err", err)
		os.Exit(1)
	}

	plistPath, err := sync.PlistPath()
	if err != nil {
		// Both InstallPlist and LoadJob already resolved this path,
		// so this is unlikely; fall back to a generic message.
		log.Error("install: resolve plist path failed", "err", err)
		os.Exit(1)
	}

	fmt.Println("Installed.")
	fmt.Printf("  plist: %s\n", plistPath)
	fmt.Printf("  log:   %s\n", logPath)
	fmt.Println("The job will run every 15 minutes. Use `work-cal-sync status` to verify.")
}

// runUninstall reverses what `install` did: unloads the launchd job,
// removes the plist, and deletes the config directory. It does NOT
// remove the binary itself (the user may have installed it via
// `go install`, Homebrew, or by copying it into place — we don't know
// where it lives) and it does NOT touch the Keychain entry; instead it
// prints the `security delete-generic-password` command the user can
// run, since deleting Keychain entries can prompt for the user's login
// password and we'd rather make that an explicit choice (REQ-5).
//
// Steps, in order:
//  1. Resolve the plist and config-directory paths and load the config
//     (if any) so we can show the user exactly what will be removed
//     and so we know which Keychain account to mention at the end.
//  2. Print the removal plan and ask for y/n confirmation. Default is
//     "no" — uninstall is destructive enough that an accidental Enter
//     should not wipe the config.
//  3. Unload the launchd job. UnloadJob is idempotent (no-op if the
//     plist or job is missing) so this is safe even if `install` was
//     never run.
//  4. Remove the plist file.
//  5. Remove the entire config directory (~/.config/work-cal-sync/).
//     We use os.RemoveAll on the directory rather than just the
//     config file so any stray files (e.g. an editor's swap file) get
//     cleaned up too.
//  6. Print the Keychain removal command, suffixed with the username
//     when known.
//
// Failures during steps 3–5 are reported but don't abort the
// uninstall: the user expects "remove everything" to do its best even
// if individual pieces are missing.
func runUninstall(args []string) {
level, args := extractVerbosity(args)
	log := newLogger(level)
	_ = args

	// Resolve paths up front so the confirmation message is accurate.
	plistPath, err := sync.PlistPath()
	if err != nil {
		log.Error("uninstall: resolve plist path failed", "err", err)
		os.Exit(1)
	}
	configPath, err := sync.Path()
	if err != nil {
		log.Error("uninstall: resolve config path failed", "err", err)
		os.Exit(1)
	}
	configDir := filepath.Dir(configPath)

	// Load config (best-effort) so we can name the Keychain account at
	// the end. A missing or unreadable config is not fatal — the user
	// may be cleaning up after a partial install.
	cfg, cfgErr := sync.Load()
	if cfgErr != nil {
		log.Warn("uninstall: load config failed; continuing", "err", cfgErr)
	}

	// Show the user exactly what will be removed.
	fmt.Println("This will remove the following:")
	fmt.Printf("  launchd plist: %s\n", plistPath)
	fmt.Printf("  config dir:    %s\n", configDir)
	fmt.Println("It will NOT remove:")
	fmt.Println("  - the work-cal-sync binary itself")
	fmt.Println("  - the macOS Keychain entry (a command will be printed at the end)")
	fmt.Println()

	prompter := sync.NewPrompter(os.Stdin, os.Stdout)
	ok, err := prompter.Confirm("Continue?", false)
	if err != nil {
		log.Error("uninstall: read confirmation failed", "err", err)
		os.Exit(1)
	}
	if !ok {
		fmt.Println("Aborted.")
		return
	}

	// Unload the launchd job. Idempotent: returns nil if the plist or
	// job is missing.
	if err := sync.UnloadJob(); err != nil {
		log.Warn("uninstall: unload launchd job failed; continuing", "err", err)
	} else {
		fmt.Println("Unloaded launchd job.")
	}

	// Remove the plist file.
	if err := sync.RemovePlist(); err != nil {
		log.Warn("uninstall: remove plist failed; continuing", "err", err)
	} else {
		fmt.Printf("Removed plist: %s\n", plistPath)
	}

	// Remove the config directory.
	if err := os.RemoveAll(configDir); err != nil {
		log.Warn("uninstall: remove config dir failed; continuing",
			"path", configDir, "err", err)
	} else {
		fmt.Printf("Removed config dir: %s\n", configDir)
	}

	// Print the Keychain removal command. We suffix it with the
	// username when we know it; otherwise we leave a placeholder.
	account := "<your-caldav-username>"
	if cfg != nil && cfg.CalDAVUsername != "" {
		account = cfg.CalDAVUsername
	}
	fmt.Println()
	fmt.Println("To remove the Keychain entry, run:")
	fmt.Printf("  security delete-generic-password -s %s -a %s\n",
		sync.KeyringService, account)
}

// runStatus reports the current install/config/launchd state. It prints
// three sections, separated by blank lines, in this order:
//
//  1. Config: the path to the config file and its contents (the Config
//     struct has no password field, so dumping it as pretty JSON is
//     safe). If the config is missing, an informational message is
//     printed and the next sections still run — a missing config does
//     not prevent the user from inspecting launchd or log state.
//
//  2. Launchd: the output of `launchctl list <label>`. launchctl exits
//     non-zero with a "Could not find service" message when the job is
//     not loaded; we translate that into a friendly "not loaded"
//     line. Any other launchctl error is reported but does not abort
//     the command.
//
//  3. Log: the last ~20 lines of ~/Library/Logs/work-cal-sync.log. A
//     missing log file is treated as "no log yet" rather than an
//     error, since the file is created by launchd on first run.
//
// All errors are reported to stdout (next to the section they belong
// to) rather than stderr, so users get a single coherent dump.
// runStatus does not call os.Exit on partial failures — the goal is to
// show whatever state we *can* observe.
func runStatus(args []string) {
level, args := extractVerbosity(args)
	log := newLogger(level)
	_ = args

	printConfigStatus(log)
	fmt.Println()
	printLaunchdStatus(log)
	fmt.Println()
	printLogTail(log, statusLogTailLines)
}

// statusLogTailLines is the number of trailing log lines `status`
// prints. Per design.md ("last ~20 lines"), 20 is enough to spot
// recent run summaries without flooding the terminal.
const statusLogTailLines = 20

// printConfigStatus prints the config path and contents (no password —
// the Config struct contains none).
func printConfigStatus(log *slog.Logger) {
	configPath, err := sync.Path()
	if err != nil {
		log.Error("status: resolve config path failed", "err", err)
		return
	}

	fmt.Println("Config:")
	fmt.Printf("  path: %s\n", configPath)

	cfg, err := sync.Load()
	if err != nil {
		fmt.Printf("  error reading config: %v\n", err)
		return
	}
	if cfg == nil {
		fmt.Println("  (not found — run `work-cal-sync setup` to create one)")
		return
	}

	data, err := json.MarshalIndent(cfg, "  ", "  ")
	if err != nil {
		// MarshalIndent on a plain struct can't realistically fail,
		// but report it just in case rather than panicking.
		fmt.Printf("  error formatting config: %v\n", err)
		return
	}
	// Indent the first line to match the rest of the section's
	// indentation. MarshalIndent only indents subsequent lines.
	fmt.Printf("  %s\n", string(data))
}

// printLaunchdStatus prints the output of `launchctl list <label>`. A
// non-zero exit from launchctl with a "not found" message is treated
// as "not loaded" rather than an error.
func printLaunchdStatus(log *slog.Logger) {
	label := sync.Label()
	fmt.Println("Launchd:")
	fmt.Printf("  label: %s\n", label)

	cmd := exec.Command("launchctl", "list", label)
	var sout, serr bytes.Buffer
	cmd.Stdout = &sout
	cmd.Stderr = &serr
	err := cmd.Run()

	if err != nil {
		// launchctl(1) prints "Could not find service" to stdout and
		// exits 113 when the label isn't loaded. Older macOS releases
		// use slightly different wording, so match a few variants.
		combined := strings.ToLower(sout.String() + "\n" + serr.String())
		switch {
		case strings.Contains(combined, "could not find service"),
			strings.Contains(combined, "no such process"),
			strings.Contains(combined, "not loaded"):
			fmt.Println("  state: not loaded")
			return
		}
		fmt.Printf("  error running launchctl: %v\n", err)
		if msg := strings.TrimSpace(sout.String()); msg != "" {
			fmt.Printf("  stdout: %s\n", msg)
		}
		if msg := strings.TrimSpace(serr.String()); msg != "" {
			fmt.Printf("  stderr: %s\n", msg)
		}
		return
	}

	fmt.Println("  state: loaded")
	out := strings.TrimRight(sout.String(), "\n")
	if out == "" {
		return
	}
	// Indent the launchctl output so it visually nests under "state".
	for _, line := range strings.Split(out, "\n") {
		fmt.Printf("  %s\n", line)
	}
}

// printLogTail prints the last n lines of the launchd log file. A
// missing log file is treated as "no log yet" rather than an error;
// the file is created by launchd on the first run.
func printLogTail(log *slog.Logger, n int) {
	home, err := os.UserHomeDir()
	if err != nil {
		log.Error("status: resolve home directory failed", "err", err)
		return
	}
	logPath := filepath.Join(home, "Library", "Logs", "work-cal-sync.log")

	fmt.Printf("Log (last %d lines):\n", n)
	fmt.Printf("  path: %s\n", logPath)

	data, err := os.ReadFile(logPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			fmt.Println("  (not found — launchd creates this on first run)")
			return
		}
		fmt.Printf("  error reading log: %v\n", err)
		return
	}
	if len(data) == 0 {
		fmt.Println("  (empty)")
		return
	}

	// Trim a single trailing newline so the split doesn't produce an
	// empty final element. Lines beyond that are preserved.
	trimmed := strings.TrimRight(string(data), "\n")
	lines := strings.Split(trimmed, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	for _, line := range lines {
		fmt.Printf("  %s\n", line)
	}
}

// printUsage prints the root command help text to stdout. `--help` is a
// normal use of the binary (not an error), so output goes to stdout
// rather than stderr. Per REQ-1 the text must list every subcommand.
func printUsage() {
	const text = `work-cal-sync syncs work Exchange/O365 calendar events to a CalDAV server.

Usage:
  work-cal-sync [subcommand] [-v]

Subcommands:
  (none)            run a sync now
  setup             interactive configuration wizard
  install           schedule the sync via launchd (runs setup if needed)
  uninstall         remove the launchd job and config
  status            show config, launchd job state, and recent log lines
  help, -h, --help  print this help text

Flags:
  -v, --verbose     enable per-event debug logging. Implied when stderr is a
                    terminal; pass --quiet to suppress.
  -q, --quiet       force INFO-level logging even on a terminal.
`
	fmt.Print(text)
}

// extractVerbosity scans args for -v/-q flags, removes them from args,
// and returns the chosen slog level along with the cleaned slice.
//
// Default: if stderr is a terminal, Debug. Otherwise Info. -v forces
// Debug, -q forces Info regardless of TTY. The TTY default keeps the
// launchd-driven sync quiet (only INFO summaries) while making
// interactive runs verbose enough to show progress.
func extractVerbosity(args []string) (slog.Level, []string) {
	level := slog.LevelInfo
	if term.IsTerminal(int(os.Stderr.Fd())) {
		level = slog.LevelDebug
	}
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

// newLogger constructs a slog logger emitting text to stderr at the
// given level. Centralised so every subcommand uses the same format
// and respects -v/-q.
func newLogger(level slog.Level) *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
}

// ── EventKit-via-bundle helpers ────────────────────────────────────────
//
// macOS attaches Calendar (TCC) permissions to a bundle id, but only
// honors them when the process was launched via Launch Services (e.g.
// `open Foo.app`). A plain exec from a shell of the binary inside
// Foo.app/Contents/MacOS/foo gets attributed to the shell — same
// binary, different attribution, no permission. To work around that
// for interactive subcommands like `setup`, we call the EventKit
// pieces of the work in a child process launched through `open`, and
// pass the result back via a temp JSON file.

// findBundlePath returns the absolute path to work-cal-sync.app, or
// "" if no installed bundle is found. ~/Applications wins over
// /Applications when both exist.
func findBundlePath() string {
	home, err := os.UserHomeDir()
	if err == nil {
		p := filepath.Join(home, "Applications", "work-cal-sync.app")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	p := filepath.Join("/Applications", "work-cal-sync.app")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return ""
}

// runViaBundle invokes the work-cal-sync.app bundle via `open -W -n`
// with the given args appended after `--args`. The child process's
// stdout and stderr are written to the supplied paths; the caller is
// responsible for cleaning them up. The function blocks until the
// child exits (because of `-W`).
func runViaBundle(args []string, stdoutPath, stderrPath string) error {
	bundle := findBundlePath()
	if bundle == "" {
		return errors.New(
			"work-cal-sync.app not found in ~/Applications or /Applications. " +
				"Run `make install-app` to install the bundle, then re-run.")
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

// listCalendarsViaBundle launches the bundle to run the
// list-calendars-internal subcommand, then reads the JSON-encoded
// calendar list back from the temp file the child wrote.
func listCalendarsViaBundle() ([]eventkit.Calendar, error) {
	resultFile, err := os.CreateTemp("", "wcs-cals-*.json")
	if err != nil {
		return nil, fmt.Errorf("create result temp: %w", err)
	}
	resultPath := resultFile.Name()
	_ = resultFile.Close()
	defer os.Remove(resultPath)

	stdoutFile, err := os.CreateTemp("", "wcs-stdout-*")
	if err != nil {
		return nil, err
	}
	stdoutPath := stdoutFile.Name()
	_ = stdoutFile.Close()
	defer os.Remove(stdoutPath)

	stderrFile, err := os.CreateTemp("", "wcs-stderr-*")
	if err != nil {
		return nil, err
	}
	stderrPath := stderrFile.Name()
	_ = stderrFile.Close()
	defer os.Remove(stderrPath)

	if err := runViaBundle(
		[]string{"list-calendars-internal", resultPath},
		stdoutPath, stderrPath,
	); err != nil {
		errBytes, _ := os.ReadFile(stderrPath)
		return nil, fmt.Errorf("bundle: %w (stderr: %s)", err, strings.TrimSpace(string(errBytes)))
	}

	data, err := os.ReadFile(resultPath)
	if err != nil {
		return nil, fmt.Errorf("read bundle result: %w", err)
	}
	if len(data) == 0 {
		errBytes, _ := os.ReadFile(stderrPath)
		return nil, fmt.Errorf("bundle returned no calendars (stderr: %s)", strings.TrimSpace(string(errBytes)))
	}

	var out []eventkit.Calendar
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("decode bundle result: %w", err)
	}
	return out, nil
}

// fetchEventsViaBundle is the bundle-routed variant of
// eventkit.FetchEvents, suitable for use as Engine.FetchEventKit.
func fetchEventsViaBundle(calendarID string, start, end time.Time) ([]eventkit.Event, error) {
	resultFile, err := os.CreateTemp("", "wcs-events-*.json")
	if err != nil {
		return nil, err
	}
	resultPath := resultFile.Name()
	_ = resultFile.Close()
	defer os.Remove(resultPath)

	stdoutFile, _ := os.CreateTemp("", "wcs-stdout-*")
	stdoutPath := stdoutFile.Name()
	_ = stdoutFile.Close()
	defer os.Remove(stdoutPath)

	stderrFile, _ := os.CreateTemp("", "wcs-stderr-*")
	stderrPath := stderrFile.Name()
	_ = stderrFile.Close()
	defer os.Remove(stderrPath)

	args := []string{
		"fetch-events-internal",
		resultPath,
		calendarID,
		strconv.FormatInt(start.Unix(), 10),
		strconv.FormatInt(end.Unix(), 10),
	}
	if err := runViaBundle(args, stdoutPath, stderrPath); err != nil {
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

// runListCalendarsInternal is the worker side of listCalendarsViaBundle.
// It runs inside the .app bundle (Launch Services attributes it to the
// bundle's id, so TCC honors the Calendar grant). It calls EventKit
// directly, then JSON-encodes the result to args[0].
func runListCalendarsInternal(args []string) {
	level, args := extractVerbosity(args)
	log := newLogger(level)
	if len(args) < 1 {
		log.Error("list-calendars-internal: result path required")
		os.Exit(2)
	}
	resultPath := args[0]

	granted, err := eventkit.RequestAccess(60 * time.Second)
	if err != nil {
		log.Error("list-calendars-internal: request access errored", "err", err)
		os.Exit(1)
	}
	if !granted {
		log.Error("list-calendars-internal: access denied")
		os.Exit(2)
	}

	cals, err := eventkit.ListExchangeCalendars()
	if err != nil {
		log.Error("list-calendars-internal: list failed", "err", err)
		os.Exit(1)
	}

	data, err := json.Marshal(cals)
	if err != nil {
		log.Error("list-calendars-internal: marshal failed", "err", err)
		os.Exit(1)
	}
	if err := os.WriteFile(resultPath, data, 0o600); err != nil {
		log.Error("list-calendars-internal: write result failed", "err", err)
		os.Exit(1)
	}
}

// runFetchEventsInternal is the worker side of fetchEventsViaBundle.
// args = [resultPath, calendarID, startUnix, endUnix].
func runFetchEventsInternal(args []string) {
	level, args := extractVerbosity(args)
	log := newLogger(level)
	if len(args) < 4 {
		log.Error("fetch-events-internal: requires resultPath calID startUnix endUnix")
		os.Exit(2)
	}
	resultPath := args[0]
	calendarID := args[1]
	startUnix, err := strconv.ParseInt(args[2], 10, 64)
	if err != nil {
		log.Error("fetch-events-internal: invalid start", "err", err)
		os.Exit(2)
	}
	endUnix, err := strconv.ParseInt(args[3], 10, 64)
	if err != nil {
		log.Error("fetch-events-internal: invalid end", "err", err)
		os.Exit(2)
	}

	granted, err := eventkit.RequestAccess(60 * time.Second)
	if err != nil {
		log.Error("fetch-events-internal: request access errored", "err", err)
		os.Exit(1)
	}
	if !granted {
		log.Error("fetch-events-internal: access denied")
		os.Exit(2)
	}

	events, err := eventkit.FetchEvents(calendarID, time.Unix(startUnix, 0), time.Unix(endUnix, 0))
	if err != nil {
		log.Error("fetch-events-internal: fetch failed", "err", err)
		os.Exit(1)
	}

	data, err := json.Marshal(events)
	if err != nil {
		log.Error("fetch-events-internal: marshal failed", "err", err)
		os.Exit(1)
	}
	if err := os.WriteFile(resultPath, data, 0o600); err != nil {
		log.Error("fetch-events-internal: write result failed", "err", err)
		os.Exit(1)
	}
}
