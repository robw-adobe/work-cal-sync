//go:build darwin

package main

import (
	"encoding/xml"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// plistDoc / plistDict mirror the subset of the launchd plist we want
// to assert on. The plist <dict> is a flat alternation of <key> /
// value elements, so we capture each kind of value separately and
// check positions by index against the keys list.
type plistDoc struct {
	XMLName xml.Name  `xml:"plist"`
	Dict    plistDict `xml:"dict"`
}

type plistDict struct {
	Inner string `xml:",innerxml"`
}

// withHome temporarily swaps $HOME so plistPath() and
// bundleBinaryPath() resolve into a temp directory rather than the
// user's real home.
func withHome(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("HOME", dir)
}

// withLaunchctl swaps in a fake runLaunchctl for the duration of a
// single test and records the calls it received.
func withLaunchctl(t *testing.T, fn func(args ...string) ([]byte, error)) *[][]string {
	t.Helper()
	calls := &[][]string{}
	prev := runLaunchctl
	runLaunchctl = func(args ...string) ([]byte, error) {
		dup := append([]string(nil), args...)
		*calls = append(*calls, dup)
		return fn(args...)
	}
	t.Cleanup(func() { runLaunchctl = prev })
	return calls
}

// --- generatePlist snapshot ---

func TestGeneratePlist_IsValidXML(t *testing.T) {
	out := generatePlist("/Users/me/Applications/meeting-alerter.app/Contents/MacOS/meeting-alerter",
		"/Users/me/Library/Logs/meeting-alerter.log")

	var doc plistDoc
	if err := xml.Unmarshal(out, &doc); err != nil {
		t.Fatalf("generatePlist output is not valid XML: %v\n---\n%s", err, out)
	}
	if doc.Dict.Inner == "" {
		t.Fatal("plist <dict> has no contents")
	}
}

func TestGeneratePlist_ContainsExpectedKeysAndValues(t *testing.T) {
	bundle := "/Users/me/Applications/meeting-alerter.app/Contents/MacOS/meeting-alerter"
	logPath := "/Users/me/Library/Logs/meeting-alerter.log"
	out := string(generatePlist(bundle, logPath))

	// Label uses the package-level constant.
	wants := []string{
		"<key>Label</key>",
		"<string>" + plistLabel + "</string>",
		"<key>ProgramArguments</key>",
		"<string>" + bundle + "</string>",
		"<string>watch</string>",
		"<key>RunAtLoad</key>",
		"<key>KeepAlive</key>",
		"<key>StandardOutPath</key>",
		"<string>" + logPath + "</string>",
		"<key>StandardErrorPath</key>",
	}
	for _, w := range wants {
		if !strings.Contains(out, w) {
			t.Errorf("generatePlist output missing %q\n---\n%s", w, out)
		}
	}
}

func TestGeneratePlist_ProgramArgumentsHasBundleBinaryThenWatch(t *testing.T) {
	bundle := "/opt/meeting-alerter.app/Contents/MacOS/meeting-alerter"
	out := string(generatePlist(bundle, "/tmp/ma.log"))

	idxBundle := strings.Index(out, "<string>"+bundle+"</string>")
	idxWatch := strings.Index(out, "<string>watch</string>")
	if idxBundle < 0 || idxWatch < 0 {
		t.Fatalf("ProgramArguments entries not found:\n%s", out)
	}
	if idxBundle > idxWatch {
		t.Errorf("expected bundle binary before 'watch' in ProgramArguments")
	}
}

func TestGeneratePlist_RunAtLoadAndKeepAliveAreTrue(t *testing.T) {
	out := string(generatePlist("/bin/ma", "/var/log/ma.log"))

	// Both keys must be followed by <true/>. Look for the key, then
	// the next non-whitespace tag should be <true/>.
	for _, key := range []string{"RunAtLoad", "KeepAlive"} {
		needle := "<key>" + key + "</key>"
		idx := strings.Index(out, needle)
		if idx < 0 {
			t.Errorf("missing key %s", key)
			continue
		}
		after := strings.TrimLeft(out[idx+len(needle):], " \t\r\n")
		if !strings.HasPrefix(after, "<true/>") {
			t.Errorf("%s should be <true/>, got prefix %q", key, firstLine(after))
		}
	}
}

func TestGeneratePlist_StdoutAndStderrPointAtSameLog(t *testing.T) {
	logPath := "/Users/me/Library/Logs/meeting-alerter.log"
	out := string(generatePlist("/bin/ma", logPath))

	for _, key := range []string{"StandardOutPath", "StandardErrorPath"} {
		needle := "<key>" + key + "</key>"
		idx := strings.Index(out, needle)
		if idx < 0 {
			t.Errorf("missing key %s", key)
			continue
		}
		after := strings.TrimLeft(out[idx+len(needle):], " \t\r\n")
		want := "<string>" + logPath + "</string>"
		if !strings.HasPrefix(after, want) {
			t.Errorf("%s value = %q, want %q", key, firstLine(after), want)
		}
	}
}

func TestGeneratePlist_EscapesXMLMetacharacters(t *testing.T) {
	// Use a path containing & and " — both must be XML-escaped so the
	// resulting plist parses cleanly.
	bundle := `/bin/Tom & "Jerry"/meeting-alerter`
	out := string(generatePlist(bundle, "/tmp/ma.log"))

	// Raw, unescaped values must NOT appear.
	if strings.Contains(out, "Tom & \"Jerry\"") {
		t.Errorf("ampersand/quotes in bundle path were not escaped:\n%s", out)
	}

	// Escaped forms MUST appear. html.EscapeString uses &amp; and
	// &#34; for ampersand and double-quote respectively.
	if !strings.Contains(out, "Tom &amp; ") {
		t.Errorf("expected &amp; in escaped output:\n%s", out)
	}
	if !strings.Contains(out, "&#34;Jerry&#34;") {
		t.Errorf("expected &#34;Jerry&#34; in escaped output:\n%s", out)
	}

	// Escaped output must still be valid XML.
	var doc plistDoc
	if err := xml.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("escaped plist is not valid XML: %v", err)
	}
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// --- plistPath / installPlist / removePlist round-trip ---

func TestPlistPath_UsesHomeAndLabel(t *testing.T) {
	dir := t.TempDir()
	withHome(t, dir)

	got, err := plistPath()
	if err != nil {
		t.Fatalf("plistPath: %v", err)
	}
	want := filepath.Join(dir, "Library", "LaunchAgents", plistLabel+".plist")
	if got != want {
		t.Errorf("plistPath = %q, want %q", got, want)
	}
}

func TestInstallRemove_RoundTrip(t *testing.T) {
	dir := t.TempDir()
	withHome(t, dir)

	data := generatePlist("/bin/ma", "/tmp/ma.log")
	if err := installPlist(data); err != nil {
		t.Fatalf("installPlist: %v", err)
	}

	p, err := plistPath()
	if err != nil {
		t.Fatalf("plistPath: %v", err)
	}

	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read installed plist: %v", err)
	}
	if string(got) != string(data) {
		t.Errorf("installed plist contents differ from generated bytes")
	}

	info, err := os.Stat(p)
	if err != nil {
		t.Fatalf("stat plist: %v", err)
	}
	if info.Mode().Perm() != plistFilePerm {
		t.Errorf("plist mode = %v, want %v", info.Mode().Perm(), plistFilePerm)
	}
	if plistFilePerm != 0o644 {
		t.Errorf("plistFilePerm = %v, want 0o644", plistFilePerm)
	}

	// First removePlist removes the file.
	if err := removePlist(); err != nil {
		t.Fatalf("removePlist: %v", err)
	}
	if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("plist still present after removePlist: %v", err)
	}

	// Re-running removePlist must be a no-op (idempotent).
	if err := removePlist(); err != nil {
		t.Errorf("second removePlist should be a no-op, got: %v", err)
	}
}

func TestInstallPlist_CreatesLaunchAgentsDirectory(t *testing.T) {
	dir := t.TempDir()
	withHome(t, dir)

	la := filepath.Join(dir, "Library", "LaunchAgents")
	if _, err := os.Stat(la); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("LaunchAgents dir should not pre-exist: %v", err)
	}

	if err := installPlist([]byte("data")); err != nil {
		t.Fatalf("installPlist: %v", err)
	}
	if _, err := os.Stat(la); err != nil {
		t.Errorf("expected LaunchAgents dir created: %v", err)
	}
}

// --- loadJob / unloadJob with stubbed runLaunchctl ---

// fakeExitError is a non-nil error returned alongside fake launchctl
// output to simulate a failing exec.Command. The exec.ExitError type
// requires an os.ProcessState we can't easily fake, but loadJob /
// unloadJob only care that the error is non-nil.
type fakeExitError struct{ msg string }

func (e *fakeExitError) Error() string { return e.msg }

func TestLoadJob_InvokesLaunchctlLoad(t *testing.T) {
	dir := t.TempDir()
	withHome(t, dir)
	calls := withLaunchctl(t, func(args ...string) ([]byte, error) {
		return nil, nil
	})

	if err := loadJob(); err != nil {
		t.Fatalf("loadJob: %v", err)
	}
	if len(*calls) != 1 {
		t.Fatalf("expected 1 launchctl call, got %d", len(*calls))
	}
	got := (*calls)[0]
	p, _ := plistPath()
	if len(got) != 2 || got[0] != "load" || got[1] != p {
		t.Errorf("launchctl args = %v, want [load %s]", got, p)
	}
}

func TestLoadJob_PropagatesError(t *testing.T) {
	dir := t.TempDir()
	withHome(t, dir)
	withLaunchctl(t, func(args ...string) ([]byte, error) {
		return []byte("permission denied"), &fakeExitError{msg: "exit status 1"}
	})

	err := loadJob()
	if err == nil {
		t.Fatal("loadJob: expected error, got nil")
	}
	if !strings.Contains(err.Error(), "launchctl load") {
		t.Errorf("error should mention launchctl load: %v", err)
	}
	if !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("error should include launchctl output: %v", err)
	}
}

func TestUnloadJob_NoPlistIsNoOp(t *testing.T) {
	dir := t.TempDir()
	withHome(t, dir)
	calls := withLaunchctl(t, func(args ...string) ([]byte, error) {
		t.Fatalf("launchctl should not be invoked when plist is missing")
		return nil, nil
	})

	if err := unloadJob(); err != nil {
		t.Errorf("unloadJob with missing plist: %v", err)
	}
	if len(*calls) != 0 {
		t.Errorf("expected no launchctl calls, got %d", len(*calls))
	}
}

func TestUnloadJob_InvokesLaunchctlUnloadWhenPlistExists(t *testing.T) {
	dir := t.TempDir()
	withHome(t, dir)
	if err := installPlist([]byte("data")); err != nil {
		t.Fatalf("installPlist: %v", err)
	}
	calls := withLaunchctl(t, func(args ...string) ([]byte, error) {
		return nil, nil
	})

	if err := unloadJob(); err != nil {
		t.Fatalf("unloadJob: %v", err)
	}
	if len(*calls) != 1 {
		t.Fatalf("expected 1 launchctl call, got %d", len(*calls))
	}
	got := (*calls)[0]
	p, _ := plistPath()
	if len(got) != 2 || got[0] != "unload" || got[1] != p {
		t.Errorf("launchctl args = %v, want [unload %s]", got, p)
	}
}

func TestUnloadJob_SwallowsNotLoadedVariants(t *testing.T) {
	// All four wording variants documented in the implementation
	// notes: launchctl's exact phrasing has shifted over the macOS
	// versions and unloadJob must treat all of them as success.
	notLoadedMessages := []string{
		"Could not find specified service",
		"No such process",
		"Service is not loaded",
		"service is not loaded",
	}

	for _, msg := range notLoadedMessages {
		t.Run(msg, func(t *testing.T) {
			dir := t.TempDir()
			withHome(t, dir)
			if err := installPlist([]byte("data")); err != nil {
				t.Fatalf("installPlist: %v", err)
			}
			withLaunchctl(t, func(args ...string) ([]byte, error) {
				return []byte(msg), &fakeExitError{msg: "exit status 1"}
			})

			if err := unloadJob(); err != nil {
				t.Errorf("unloadJob should swallow %q, got: %v", msg, err)
			}
		})
	}
}

func TestUnloadJob_ReturnsOtherErrors(t *testing.T) {
	dir := t.TempDir()
	withHome(t, dir)
	if err := installPlist([]byte("data")); err != nil {
		t.Fatalf("installPlist: %v", err)
	}
	withLaunchctl(t, func(args ...string) ([]byte, error) {
		return []byte("permission denied"), &fakeExitError{msg: "exit status 1"}
	})

	err := unloadJob()
	if err == nil {
		t.Fatal("unloadJob: expected error for unrelated launchctl failure")
	}
	if !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("error should include launchctl output: %v", err)
	}
}
