//go:build darwin

package sync

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/djdead/work-cal-sync/pkg/eventkit"
)

// fakeEventKit returns a fixed list of Exchange/O365 calendars so the
// wizard tests don't need access to Calendar.app.
type fakeEventKit struct {
	cals []eventkit.Calendar
	err  error
}

func (f *fakeEventKit) ListExchangeCalendars() ([]eventkit.Calendar, error) {
	return f.cals, f.err
}

// fakeDialer returns a fixed list of CalDAV calendars and records the
// credentials it was called with so tests can assert the wizard passed
// the right values.
type fakeDialer struct {
	cals []CalendarInfo
	err  error

	gotURL  string
	gotUser string
	gotPass string
}

func (f *fakeDialer) ListCalendars(_ context.Context, serverURL, username, password string) ([]CalendarInfo, error) {
	f.gotURL = serverURL
	f.gotUser = username
	f.gotPass = password
	return f.cals, f.err
}

// twoExchangeCalendars and twoCalDAVCalendars are the canned fixtures
// used across the wizard tests. Two entries each is enough to exercise
// "pick by number" and "default by match" behavior without overcomplicating
// the input scripts.
func twoExchangeCalendars() []eventkit.Calendar {
	return []eventkit.Calendar{
		{Identifier: "ek-id-1", Title: "Work", SourceTitle: "user@corp.example"},
		{Identifier: "ek-id-2", Title: "Personal", SourceTitle: "user@corp.example"},
	}
}

func twoCalDAVCalendars() []CalendarInfo {
	return []CalendarInfo{
		{Name: "Work Mirror", URL: "https://cal.example.com/calendars/user/work/"},
		{Name: "Other", URL: "https://cal.example.com/calendars/user/other/"},
	}
}

// scriptedPrompter wires NewPrompter with canned input/output and a
// password reader that returns a fixed string. It centralizes test
// plumbing so each scenario only has to describe its actual input.
func scriptedPrompter(input, password string) (*Prompter, *bytes.Buffer) {
	out := &bytes.Buffer{}
	p := NewPrompter(strings.NewReader(input), out)
	p.WithPasswordReader(func(string) (string, error) { return password, nil })
	return p, out
}

func TestRunSetup_FirstRun(t *testing.T) {
	// Input script (one line per prompt the wizard issues):
	//   1                        – pick Exchange calendar 1
	//   https://cal.example.com  – CalDAV server URL
	//   alice                    – CalDAV username
	//   1                        – pick CalDAV calendar 1
	//   <enter>                  – accept default daysBack
	//   <enter>                  – accept default daysForward
	input := strings.Join([]string{
		"1",
		"https://cal.example.com",
		"alice",
		"1",
		"",
		"",
	}, "\n") + "\n"

	p, out := scriptedPrompter(input, "s3cret")
	ek := &fakeEventKit{cals: twoExchangeCalendars()}
	dial := &fakeDialer{cals: twoCalDAVCalendars()}

	cfg, pw, err := RunSetup(p, nil, ek, dial)
	if err != nil {
		t.Fatalf("RunSetup() error: %v", err)
	}
	if cfg == nil {
		t.Fatal("RunSetup() returned nil config")
	}

	want := Config{
		WorkCalendarID:    "ek-id-1",
		WorkCalendarName:  "Work",
		CalDAVServer:      "https://cal.example.com",
		CalDAVUsername:    "alice",
		CalDAVCalendarURL: "https://cal.example.com/calendars/user/work/",
		DaysBack:          defaultDaysBack,
		DaysForward:       defaultDaysForward,
	}
	if *cfg != want {
		t.Errorf("RunSetup() cfg = %+v, want %+v", *cfg, want)
	}
	if pw != "s3cret" {
		t.Errorf("RunSetup() password = %q, want %q", pw, "s3cret")
	}

	// The dialer should have received the URL/username/password the
	// user typed.
	if dial.gotURL != "https://cal.example.com" || dial.gotUser != "alice" || dial.gotPass != "s3cret" {
		t.Errorf("dialer credentials = (%q, %q, %q), want (https://cal.example.com, alice, s3cret)",
			dial.gotURL, dial.gotUser, dial.gotPass)
	}

	if !strings.Contains(out.String(), "first-run setup") {
		t.Errorf("expected first-run banner, got %q", out.String())
	}
}

func TestRunSetup_ReusesExistingValues(t *testing.T) {
	existing := &Config{
		WorkCalendarID:    "ek-id-2",
		WorkCalendarName:  "Personal",
		CalDAVServer:      "https://old.example.com",
		CalDAVUsername:    "olduser",
		CalDAVCalendarURL: "https://cal.example.com/calendars/user/other/",
		DaysBack:          14,
		DaysForward:       30,
	}

	// Press Enter at every prompt to keep the existing values. There are
	// six interactive prompts: Exchange pick, server URL, username,
	// CalDAV pick, daysBack, daysForward.
	input := strings.Repeat("\n", 6)

	p, out := scriptedPrompter(input, "newpass")
	ek := &fakeEventKit{cals: twoExchangeCalendars()}
	dial := &fakeDialer{cals: twoCalDAVCalendars()}

	cfg, pw, err := RunSetup(p, existing, ek, dial)
	if err != nil {
		t.Fatalf("RunSetup() error: %v", err)
	}

	want := Config{
		WorkCalendarID:    "ek-id-2",
		WorkCalendarName:  "Personal",
		CalDAVServer:      "https://old.example.com",
		CalDAVUsername:    "olduser",
		CalDAVCalendarURL: "https://cal.example.com/calendars/user/other/",
		DaysBack:          14,
		DaysForward:       30,
	}
	if *cfg != want {
		t.Errorf("RunSetup() cfg = %+v, want %+v", *cfg, want)
	}
	if pw != "newpass" {
		t.Errorf("RunSetup() password = %q, want %q", pw, "newpass")
	}

	written := out.String()
	// The re-config banner should appear, not the first-run one.
	if !strings.Contains(written, "re-configuration") {
		t.Errorf("expected re-configuration banner, got:\n%s", written)
	}
	if strings.Contains(written, "first-run setup") {
		t.Errorf("did not expect first-run banner in re-config flow:\n%s", written)
	}
	// Existing values must surface in the prompt output so the user can
	// see what hitting Enter will keep.
	for _, want := range []string{
		"https://old.example.com", // server URL default
		"olduser",                 // username default
		"[default 14]",            // daysBack default
		"[default 30]",            // daysForward default
	} {
		if !strings.Contains(written, want) {
			t.Errorf("expected prompt output to contain %q, got:\n%s", want, written)
		}
	}
}

func TestRunSetup_ReusesExistingValues_DaysBackZeroFallsBackToWizardDefault(t *testing.T) {
	// An existing config with DaysBack/Forward == 0 (e.g. a partially-
	// migrated config) should fall back to the wizard's built-in
	// defaults rather than offering 0 as the default.
	existing := &Config{
		WorkCalendarID:    "ek-id-1",
		CalDAVServer:      "https://old.example.com",
		CalDAVUsername:    "olduser",
		CalDAVCalendarURL: "https://cal.example.com/calendars/user/work/",
	}
	input := strings.Repeat("\n", 6)

	p, out := scriptedPrompter(input, "x")
	ek := &fakeEventKit{cals: twoExchangeCalendars()}
	dial := &fakeDialer{cals: twoCalDAVCalendars()}

	cfg, _, err := RunSetup(p, existing, ek, dial)
	if err != nil {
		t.Fatalf("RunSetup() error: %v", err)
	}
	if cfg.DaysBack != defaultDaysBack || cfg.DaysForward != defaultDaysForward {
		t.Errorf("days = (%d, %d), want (%d, %d)", cfg.DaysBack, cfg.DaysForward, defaultDaysBack, defaultDaysForward)
	}
	if !strings.Contains(out.String(), "[default 7]") || !strings.Contains(out.String(), "[default 90]") {
		t.Errorf("expected wizard defaults in prompt output, got:\n%s", out.String())
	}
}

func TestRunSetup_ServerURLValidationRetries(t *testing.T) {
	// First URL fails ValidateServerURL (plain http on a non-loopback
	// host); the wizard should reprompt and accept the second.
	input := strings.Join([]string{
		"1",                       // exchange pick
		"http://nope.example.com", // bad URL
		"https://cal.example.com", // valid URL
		"alice",                   // username
		"1",                       // caldav pick
		"",                        // daysBack default
		"",                        // daysForward default
	}, "\n") + "\n"

	p, out := scriptedPrompter(input, "s3cret")
	ek := &fakeEventKit{cals: twoExchangeCalendars()}
	dial := &fakeDialer{cals: twoCalDAVCalendars()}

	cfg, _, err := RunSetup(p, nil, ek, dial)
	if err != nil {
		t.Fatalf("RunSetup() error: %v", err)
	}
	if cfg.CalDAVServer != "https://cal.example.com" {
		t.Errorf("CalDAVServer = %q, want https://cal.example.com", cfg.CalDAVServer)
	}
	if !strings.Contains(out.String(), "Invalid URL") {
		t.Errorf("expected validation retry message, got:\n%s", out.String())
	}
}

func TestRunSetup_ServerURLValidationGivesUpAfterMaxAttempts(t *testing.T) {
	// Three bad URLs in a row should cause the wizard to surface an
	// error rather than keep re-prompting forever.
	input := strings.Join([]string{
		"1",                  // exchange pick
		"not a url",          // bad
		"http://example.com", // bad (non-loopback http)
		"ftp://example.com",  // bad (unsupported scheme)
	}, "\n") + "\n"

	p, _ := scriptedPrompter(input, "s3cret")
	ek := &fakeEventKit{cals: twoExchangeCalendars()}
	dial := &fakeDialer{cals: twoCalDAVCalendars()}

	if _, _, err := RunSetup(p, nil, ek, dial); err == nil {
		t.Fatal("RunSetup() expected error after 3 bad URLs, got nil")
	}
}

func TestRunSetup_ErrorsWhenNoExchangeCalendars(t *testing.T) {
	p, _ := scriptedPrompter("\n", "x")
	ek := &fakeEventKit{cals: nil}
	dial := &fakeDialer{cals: twoCalDAVCalendars()}

	_, _, err := RunSetup(p, nil, ek, dial)
	if err == nil {
		t.Fatal("RunSetup() expected error when no Exchange calendars, got nil")
	}
	if !strings.Contains(err.Error(), "Exchange") {
		t.Errorf("expected Exchange-calendar error, got %v", err)
	}
}

func TestRunSetup_ErrorsWhenEventKitFails(t *testing.T) {
	p, _ := scriptedPrompter("\n", "x")
	ek := &fakeEventKit{err: errors.New("permission denied")}
	dial := &fakeDialer{cals: twoCalDAVCalendars()}

	_, _, err := RunSetup(p, nil, ek, dial)
	if err == nil {
		t.Fatal("RunSetup() expected error when ListExchangeCalendars fails, got nil")
	}
}

func TestRunSetup_ErrorsWhenDialerFails(t *testing.T) {
	input := strings.Join([]string{
		"1",
		"https://cal.example.com",
		"alice",
	}, "\n") + "\n"

	p, _ := scriptedPrompter(input, "s3cret")
	ek := &fakeEventKit{cals: twoExchangeCalendars()}
	dial := &fakeDialer{err: errors.New("auth failed")}

	_, _, err := RunSetup(p, nil, ek, dial)
	if err == nil {
		t.Fatal("RunSetup() expected error when ListCalendars fails, got nil")
	}
}

func TestCompleteSetup_PersistsConfigAndPassword(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	// Same script as TestRunSetup_FirstRun: pick first calendar, supply
	// URL/username, pick first CalDAV calendar, accept default sync
	// window.
	input := strings.Join([]string{
		"1",
		"https://cal.example.com",
		"alice",
		"1",
		"",
		"",
	}, "\n") + "\n"

	p, out := scriptedPrompter(input, "s3cret")
	ek := &fakeEventKit{cals: twoExchangeCalendars()}
	dial := &fakeDialer{cals: twoCalDAVCalendars()}
	ks := newFakeKeyringStore()

	cfg, err := CompleteSetup(p, nil, ek, dial, ks)
	if err != nil {
		t.Fatalf("CompleteSetup() error: %v", err)
	}
	if cfg == nil {
		t.Fatal("CompleteSetup() returned nil config")
	}

	// Saved config should round-trip through Load() and equal what
	// CompleteSetup returned.
	loaded, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if loaded == nil {
		t.Fatal("Load() returned nil after CompleteSetup")
	}
	if *loaded != *cfg {
		t.Errorf("loaded config differs from returned:\n loaded = %+v\nreturned = %+v", *loaded, *cfg)
	}

	// Keyring should have the username → password mapping.
	got, err := ks.Get(cfg.CalDAVUsername)
	if err != nil {
		t.Fatalf("ks.Get(%q) error: %v", cfg.CalDAVUsername, err)
	}
	if got != "s3cret" {
		t.Errorf("ks.Get(%q) = %q, want %q", cfg.CalDAVUsername, got, "s3cret")
	}

	// Confirmation lines should be printed to the prompter's output.
	written := out.String()
	if !strings.Contains(written, "✓ Config saved to") {
		t.Errorf("expected config-saved confirmation, got:\n%s", written)
	}
	if !strings.Contains(written, "✓ Password saved to macOS Keychain") {
		t.Errorf("expected keychain confirmation, got:\n%s", written)
	}
}
