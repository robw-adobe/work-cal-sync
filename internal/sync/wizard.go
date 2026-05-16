//go:build darwin

package sync

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/djdead/work-cal-sync/pkg/eventkit"
)

// EventKitProvider is the subset of the eventkit package the wizard
// depends on. Defining it as an interface lets tests inject a fake that
// returns canned calendars without touching Calendar.app.
type EventKitProvider interface {
	ListExchangeCalendars() ([]eventkit.Calendar, error)
}

// CalDAVDialer abstracts the "connect with these credentials and list
// calendars" step. Tests inject a fake; production wires this to a small
// adapter around CalDAVClient.
type CalDAVDialer interface {
	// ListCalendars connects to the given URL with the given
	// credentials and returns the calendars the principal can access.
	ListCalendars(ctx context.Context, serverURL, username, password string) ([]CalendarInfo, error)
}

// Default sync window when the user just hits Enter and no existing
// config supplies a different value. Mirrors the Python wizard.
const (
	defaultDaysBack    = 7
	defaultDaysForward = 90
)

// maxURLValidationAttempts is the number of times the wizard will
// re-prompt for a CalDAV server URL after a ValidateServerURL failure
// before giving up.
const maxURLValidationAttempts = 3

// RunSetup runs the interactive setup wizard. It uses the supplied
// Prompter for I/O, the existing config (or nil) to seed default
// values, and the EventKitProvider/CalDAVDialer interfaces to fetch
// calendar lists. It returns the new Config and the user-supplied
// CalDAV password (caller decides what to do with it — typically
// stash in Keychain).
func RunSetup(p *Prompter, existing *Config, ek EventKitProvider, dial CalDAVDialer) (*Config, string, error) {
	if p == nil {
		return nil, "", errors.New("wizard: prompter is required")
	}
	if ek == nil {
		return nil, "", errors.New("wizard: eventkit provider is required")
	}
	if dial == nil {
		return nil, "", errors.New("wizard: caldav dialer is required")
	}

	if existing == nil {
		printBanner(p, "work-cal-sync first-run setup")
	} else {
		printBanner(p, "work-cal-sync re-configuration")
	}

	// 1. Detect Exchange calendars and pick one.
	chosenEK, err := pickExchangeCalendar(p, existing, ek)
	if err != nil {
		return nil, "", err
	}

	// 2. CalDAV server URL with validation retries.
	serverURL, err := promptServerURL(p, existing)
	if err != nil {
		return nil, "", err
	}

	// 3. CalDAV username.
	username, err := promptUsername(p, existing)
	if err != nil {
		return nil, "", err
	}

	// 4. CalDAV password — always prompt fresh; we never display an
	// existing password.
	password, err := p.Password("CalDAV password: ")
	if err != nil {
		return nil, "", err
	}

	// 5. Connect, list calendars, pick one.
	chosenCal, err := pickCalDAVCalendar(p, existing, dial, serverURL, username, password)
	if err != nil {
		return nil, "", err
	}

	// 6. Sync window.
	daysBack, err := p.Int("How many days back to sync", existingDaysBack(existing))
	if err != nil {
		return nil, "", err
	}
	daysForward, err := p.Int("How many days forward to sync", existingDaysForward(existing))
	if err != nil {
		return nil, "", err
	}

	cfg := &Config{
		WorkCalendarID:    chosenEK.Identifier,
		WorkCalendarName:  chosenEK.Title,
		CalDAVServer:      serverURL,
		CalDAVUsername:    username,
		CalDAVCalendarURL: chosenCal.URL,
		DaysBack:          daysBack,
		DaysForward:       daysForward,
	}

	printSummary(p, cfg)
	return cfg, password, nil
}

// CompleteSetup runs the wizard, persists the resulting Config to disk,
// and stores the user-supplied CalDAV password in the keyring under
// KeyringService keyed by cfg.CalDAVUsername. It is the single entry
// point the CLI's `setup` subcommand should call so config persistence
// and keyring writes stay in lockstep.
//
// On success it returns the saved Config. Any error from RunSetup,
// Save, or the keyring write is surfaced unchanged so the caller can
// distinguish (e.g.) a wizard cancellation from a Keychain failure.
func CompleteSetup(p *Prompter, existing *Config, ek EventKitProvider, dial CalDAVDialer, ks KeyringStore) (*Config, error) {
	if p == nil {
		return nil, errors.New("wizard: prompter is required")
	}
	if ks == nil {
		return nil, errors.New("wizard: keyring store is required")
	}

	cfg, password, err := RunSetup(p, existing, ek, dial)
	if err != nil {
		return nil, err
	}

	if err := Save(cfg); err != nil {
		return nil, fmt.Errorf("wizard: save config: %w", err)
	}
	cfgPath, err := Path()
	if err != nil {
		return nil, fmt.Errorf("wizard: resolve config path: %w", err)
	}
	if _, err := fmt.Fprintf(p.out, "✓ Config saved to %s\n", cfgPath); err != nil {
		return nil, err
	}

	if err := ks.Set(cfg.CalDAVUsername, password); err != nil {
		return nil, fmt.Errorf("wizard: store password in keyring: %w", err)
	}
	if _, err := fmt.Fprintln(p.out, "✓ Password saved to macOS Keychain"); err != nil {
		return nil, err
	}

	return cfg, nil
}

// pickExchangeCalendar lists Exchange/O365 calendars and asks the user to
// pick one, defaulting to the previously-configured calendar (by ID) when
// it still exists.
func pickExchangeCalendar(p *Prompter, existing *Config, ek EventKitProvider) (eventkit.Calendar, error) {
	var zero eventkit.Calendar

	if _, err := fmt.Fprintln(p.out); err != nil {
		return zero, err
	}
	if _, err := fmt.Fprintln(p.out, "Detecting Exchange/O365 calendars in Calendar.app..."); err != nil {
		return zero, err
	}

	cals, err := ek.ListExchangeCalendars()
	if err != nil {
		return zero, fmt.Errorf("wizard: list Exchange calendars: %w", err)
	}
	if len(cals) == 0 {
		return zero, errors.New("wizard: no Exchange/O365 calendars found in Calendar.app; add your work account via System Settings > Internet Accounts first")
	}

	defIdx := -1
	if existing != nil && existing.WorkCalendarID != "" {
		for i, c := range cals {
			if c.Identifier == existing.WorkCalendarID {
				defIdx = i
				break
			}
		}
	}

	return pickWithDefault(p, "Which calendar contains your work events?", cals, func(c eventkit.Calendar) string {
		return fmt.Sprintf("%s  (%s)", c.Title, c.SourceTitle)
	}, defIdx)
}

// promptServerURL asks for the CalDAV server URL, seeded with
// existing.CalDAVServer if non-empty. It re-prompts up to
// maxURLValidationAttempts times when ValidateServerURL rejects the
// input.
func promptServerURL(p *Prompter, existing *Config) (string, error) {
	if _, err := fmt.Fprintln(p.out); err != nil {
		return "", err
	}

	var lastErr error
	for attempt := 0; attempt < maxURLValidationAttempts; attempt++ {
		var (
			s   string
			err error
		)
		if existing != nil && existing.CalDAVServer != "" {
			s, err = p.LineDefault("CalDAV server URL (e.g. https://cal.example.com)", existing.CalDAVServer)
		} else {
			s, err = p.Line("CalDAV server URL (e.g. https://cal.example.com): ")
		}
		if err != nil {
			return "", err
		}
		if verr := ValidateServerURL(s); verr != nil {
			lastErr = verr
			if _, werr := fmt.Fprintf(p.out, "  Invalid URL: %v. Try again.\n", verr); werr != nil {
				return "", werr
			}
			continue
		}
		return s, nil
	}
	if lastErr == nil {
		lastErr = errors.New("invalid url")
	}
	return "", fmt.Errorf("wizard: invalid CalDAV server URL after %d attempts: %w", maxURLValidationAttempts, lastErr)
}

// promptUsername asks for the CalDAV username, seeded with
// existing.CalDAVUsername when non-empty.
func promptUsername(p *Prompter, existing *Config) (string, error) {
	if existing != nil && existing.CalDAVUsername != "" {
		return p.LineDefault("CalDAV username", existing.CalDAVUsername)
	}
	return p.Line("CalDAV username: ")
}

// pickCalDAVCalendar connects to the server, lists calendars, and asks
// the user to pick one. The previously-configured calendar URL (if it
// still appears in the list) becomes the default.
func pickCalDAVCalendar(p *Prompter, existing *Config, dial CalDAVDialer, serverURL, username, password string) (CalendarInfo, error) {
	var zero CalendarInfo

	if _, err := fmt.Fprintln(p.out); err != nil {
		return zero, err
	}
	if _, err := fmt.Fprintln(p.out, "Connecting to CalDAV server and listing calendars..."); err != nil {
		return zero, err
	}

	cals, err := dial.ListCalendars(context.Background(), serverURL, username, password)
	if err != nil {
		return zero, fmt.Errorf("wizard: list CalDAV calendars: %w", err)
	}
	if len(cals) == 0 {
		return zero, errors.New("wizard: no calendars found on the CalDAV server; create a target calendar first")
	}

	defIdx := -1
	if existing != nil && existing.CalDAVCalendarURL != "" {
		for i, c := range cals {
			if c.URL == existing.CalDAVCalendarURL {
				defIdx = i
				break
			}
		}
	}

	return pickWithDefault(p, "Which CalDAV calendar should work events be copied into?", cals, func(c CalendarInfo) string {
		return fmt.Sprintf("%s  (%s)", c.Name, c.URL)
	}, defIdx)
}

// existingDaysBack returns existing.DaysBack when set to a positive
// value, otherwise the wizard default.
func existingDaysBack(existing *Config) int {
	if existing != nil && existing.DaysBack > 0 {
		return existing.DaysBack
	}
	return defaultDaysBack
}

// existingDaysForward returns existing.DaysForward when set to a
// positive value, otherwise the wizard default.
func existingDaysForward(existing *Config) int {
	if existing != nil && existing.DaysForward > 0 {
		return existing.DaysForward
	}
	return defaultDaysForward
}

// pickWithDefault is like Pick but allows a default option. When defIdx
// is >= 0 and < len(options), the user may press Enter to accept it; the
// chosen entry is also marked with an asterisk in the printed list.
func pickWithDefault[T any](p *Prompter, prompt string, options []T, labelFn func(T) string, defIdx int) (T, error) {
	var zero T
	if len(options) == 0 {
		return zero, errors.New("pickWithDefault: no options provided")
	}

	if _, err := fmt.Fprintln(p.out); err != nil {
		return zero, err
	}
	if _, err := fmt.Fprintln(p.out, prompt); err != nil {
		return zero, err
	}
	for i, opt := range options {
		marker := " "
		if i == defIdx {
			marker = "*"
		}
		if _, err := fmt.Fprintf(p.out, " %s %d) %s\n", marker, i+1, labelFn(opt)); err != nil {
			return zero, err
		}
	}

	var promptText string
	if defIdx >= 0 && defIdx < len(options) {
		promptText = fmt.Sprintf("Enter number [default %d]: ", defIdx+1)
	} else {
		promptText = "Enter number: "
	}

	const maxAttempts = 3
	for attempt := 0; attempt < maxAttempts; attempt++ {
		s, err := p.Line(promptText)
		if err != nil {
			return zero, err
		}
		if s == "" && defIdx >= 0 && defIdx < len(options) {
			return options[defIdx], nil
		}
		if n, err := strconv.Atoi(s); err == nil && n >= 1 && n <= len(options) {
			return options[n-1], nil
		}
		if _, werr := fmt.Fprintf(p.out, "  Please enter a number between 1 and %d.\n", len(options)); werr != nil {
			return zero, werr
		}
	}
	return zero, fmt.Errorf("no valid selection after %d attempts", maxAttempts)
}

// printBanner writes a small framed title to p.out so the user can tell
// they entered the setup wizard rather than a normal sync run.
func printBanner(p *Prompter, title string) {
	fmt.Fprintln(p.out)
	fmt.Fprintln(p.out, "╔══════════════════════════════════════════╗")
	fmt.Fprintf(p.out, "║  %-38s  ║\n", title)
	fmt.Fprintln(p.out, "╚══════════════════════════════════════════╝")
}

// printSummary echoes the chosen settings (sans password) so the user can
// verify the wizard captured what they intended.
func printSummary(p *Prompter, cfg *Config) {
	fmt.Fprintln(p.out)
	fmt.Fprintln(p.out, "Setup summary:")
	fmt.Fprintf(p.out, "  Work calendar:    %s (%s)\n", cfg.WorkCalendarName, cfg.WorkCalendarID)
	fmt.Fprintf(p.out, "  CalDAV server:    %s\n", cfg.CalDAVServer)
	fmt.Fprintf(p.out, "  CalDAV username:  %s\n", cfg.CalDAVUsername)
	fmt.Fprintf(p.out, "  Target calendar:  %s\n", cfg.CalDAVCalendarURL)
	fmt.Fprintf(p.out, "  Sync window:      %d days back, %d days forward\n", cfg.DaysBack, cfg.DaysForward)
}
