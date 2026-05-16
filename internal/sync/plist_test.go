//go:build darwin

package sync

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// plistDoc mirrors the subset of the launchd plist we want to assert on
// in tests. The XML Plist <dict> is decoded as alternating <key> /
// value elements, so we capture the key-value pairs in order.
type plistDoc struct {
	XMLName xml.Name  `xml:"plist"`
	Dict    plistDict `xml:"dict"`
}

type plistDict struct {
	Keys     []string  `xml:"key"`
	Strings  []string  `xml:"string"`
	Integers []int     `xml:"integer"`
	Trues    []xmlBool `xml:"true"`
	Falses   []xmlBool `xml:"false"`
}

type xmlBool struct{}

func TestGenerate_IsValidXML(t *testing.T) {
	out := Generate("/usr/local/bin/work-cal-sync", "/Users/me/Library/Logs/work-cal-sync.log")

	var doc plistDoc
	if err := xml.Unmarshal(out, &doc); err != nil {
		t.Fatalf("Generate output is not valid XML: %v\n---\n%s", err, out)
	}
	if len(doc.Dict.Keys) == 0 {
		t.Fatal("plist <dict> has no <key> entries")
	}
}

func TestGenerate_ContainsExpectedKeys(t *testing.T) {
	out := string(Generate("/opt/work-cal-sync", "/tmp/wcs.log"))

	wants := []string{
		"<key>Label</key>",
		"<string>tel.dead.work-cal-sync.go</string>",
		"<key>ProgramArguments</key>",
		"<string>/opt/work-cal-sync</string>",
		"<key>StartInterval</key>",
		"<integer>900</integer>",
		"<key>RunAtLoad</key>",
		"<false/>",
		"<key>KeepAlive</key>",
		"<key>StandardOutPath</key>",
		"<string>/tmp/wcs.log</string>",
		"<key>StandardErrorPath</key>",
	}
	for _, w := range wants {
		if !strings.Contains(out, w) {
			t.Errorf("Generate output missing %q\n---\n%s", w, out)
		}
	}
}

func TestGenerate_RunAtLoadAndKeepAliveAreFalse(t *testing.T) {
	out := string(Generate("/bin/wcs", "/var/log/wcs.log"))

	// Both keys must be followed by <false/> rather than <true/>. We
	// look for the substring `<key>NAME</key>\n\t<false/>` rather than
	// just any false element so a stray <false/> elsewhere doesn't
	// satisfy the assertion.
	for _, key := range []string{"RunAtLoad", "KeepAlive"} {
		needle := "<key>" + key + "</key>"
		idx := strings.Index(out, needle)
		if idx < 0 {
			t.Errorf("missing key %s", key)
			continue
		}
		after := out[idx+len(needle):]
		// The next non-whitespace tag should be <false/>.
		trimmed := strings.TrimLeft(after, " \t\r\n")
		if !strings.HasPrefix(trimmed, "<false/>") {
			t.Errorf("%s should be <false/>, got prefix %q", key, firstLine(trimmed))
		}
	}
}

func TestGenerate_StartIntervalIs900(t *testing.T) {
	out := string(Generate("/bin/wcs", "/var/log/wcs.log"))

	needle := "<key>StartInterval</key>"
	idx := strings.Index(out, needle)
	if idx < 0 {
		t.Fatal("missing StartInterval key")
	}
	after := strings.TrimLeft(out[idx+len(needle):], " \t\r\n")
	want := "<integer>900</integer>"
	if !strings.HasPrefix(after, want) {
		t.Errorf("StartInterval value = %q, want %q", firstLine(after), want)
	}
}

func TestGenerate_EscapesXMLMetacharacters(t *testing.T) {
	// A path containing & and < must come out escaped, not raw.
	out := string(Generate("/bin/Tom & Jerry", "/tmp/<log>.log"))

	if strings.Contains(out, "/bin/Tom & Jerry") {
		t.Errorf("ampersand in binary path was not escaped:\n%s", out)
	}
	if strings.Contains(out, "<log>.log") {
		t.Errorf("angle brackets in log path were not escaped:\n%s", out)
	}
	if !strings.Contains(out, "/bin/Tom &amp; Jerry") {
		t.Errorf("expected &amp; in escaped output:\n%s", out)
	}
	if !strings.Contains(out, "&lt;log&gt;.log") {
		t.Errorf("expected &lt;...&gt; in escaped output:\n%s", out)
	}

	// Escaped output must still be valid XML.
	var doc plistDoc
	if err := xml.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("escaped plist is not valid XML: %v", err)
	}
}

func TestGenerate_StdoutAndStderrPointAtSameLog(t *testing.T) {
	logPath := "/Users/me/Library/Logs/work-cal-sync.log"
	out := string(Generate("/bin/wcs", logPath))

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

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// --- PlistPath / Install / Load / Unload / Remove ---

// withHome temporarily swaps HOME so PlistPath resolves into a temp
// directory, isolating tests from the user's real LaunchAgents folder.
func withHome(t *testing.T, dir string) {
	t.Helper()
	prev, hadPrev := os.LookupEnv("HOME")
	if err := os.Setenv("HOME", dir); err != nil {
		t.Fatalf("set HOME: %v", err)
	}
	t.Cleanup(func() {
		if hadPrev {
			_ = os.Setenv("HOME", prev)
		} else {
			_ = os.Unsetenv("HOME")
		}
	})
}

// withLaunchctl swaps in a fake runLaunchctl for the duration of a
// single test and records the calls it received.
func withLaunchctl(t *testing.T, fn func(args ...string) (string, string, error)) *[][]string {
	t.Helper()
	calls := &[][]string{}
	prev := runLaunchctl
	runLaunchctl = func(args ...string) (string, string, error) {
		dup := append([]string(nil), args...)
		*calls = append(*calls, dup)
		return fn(args...)
	}
	t.Cleanup(func() { runLaunchctl = prev })
	return calls
}

func TestPlistPath_UsesHomeAndLabel(t *testing.T) {
	dir := t.TempDir()
	withHome(t, dir)

	got, err := PlistPath()
	if err != nil {
		t.Fatalf("PlistPath: %v", err)
	}
	want := filepath.Join(dir, "Library", "LaunchAgents", "tel.dead.work-cal-sync.go.plist")
	if got != want {
		t.Errorf("PlistPath = %q, want %q", got, want)
	}
}

func TestLabel_IsExpected(t *testing.T) {
	if Label() != "tel.dead.work-cal-sync.go" {
		t.Errorf("Label() = %q, want %q", Label(), "tel.dead.work-cal-sync.go")
	}
}

func TestInstall_WritesFileWithCorrectPermissions(t *testing.T) {
	dir := t.TempDir()
	withHome(t, dir)

	data := Generate("/usr/local/bin/work-cal-sync", "/tmp/wcs.log")
	if err := InstallPlist(data); err != nil {
		t.Fatalf("InstallPlist: %v", err)
	}

	p, _ := PlistPath()
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read installed plist: %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Errorf("installed plist contents differ from generated bytes")
	}

	info, err := os.Stat(p)
	if err != nil {
		t.Fatalf("stat plist: %v", err)
	}
	if info.Mode().Perm() != PlistFilePerm {
		t.Errorf("plist mode = %v, want %v", info.Mode().Perm(), PlistFilePerm)
	}
}

func TestInstall_OverwritesExistingFile(t *testing.T) {
	dir := t.TempDir()
	withHome(t, dir)

	if err := InstallPlist([]byte("first")); err != nil {
		t.Fatalf("first InstallPlist: %v", err)
	}
	if err := InstallPlist([]byte("second")); err != nil {
		t.Fatalf("second InstallPlist: %v", err)
	}

	p, _ := PlistPath()
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read plist: %v", err)
	}
	if string(got) != "second" {
		t.Errorf("plist contents = %q, want %q", got, "second")
	}
}

func TestInstall_CreatesLaunchAgentsDirectory(t *testing.T) {
	dir := t.TempDir()
	withHome(t, dir)

	// Sanity check: dir does not exist yet.
	la := filepath.Join(dir, "Library", "LaunchAgents")
	if _, err := os.Stat(la); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("LaunchAgents dir should not pre-exist: %v", err)
	}

	if err := InstallPlist([]byte("data")); err != nil {
		t.Fatalf("InstallPlist: %v", err)
	}
	if _, err := os.Stat(la); err != nil {
		t.Errorf("expected LaunchAgents dir created: %v", err)
	}
}

func TestLoad_InvokesLaunchctlLoad(t *testing.T) {
	dir := t.TempDir()
	withHome(t, dir)
	calls := withLaunchctl(t, func(args ...string) (string, string, error) {
		return "", "", nil
	})

	if err := LoadJob(); err != nil {
		t.Fatalf("LoadJob: %v", err)
	}
	if len(*calls) != 1 {
		t.Fatalf("expected 1 launchctl call, got %d", len(*calls))
	}
	got := (*calls)[0]
	p, _ := PlistPath()
	want := []string{"load", p}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("launchctl args = %v, want %v", got, want)
	}
}

func TestLoad_PropagatesError(t *testing.T) {
	dir := t.TempDir()
	withHome(t, dir)
	withLaunchctl(t, func(args ...string) (string, string, error) {
		return "", "boom", &exec.ExitError{}
	})

	err := LoadJob()
	if err == nil {
		t.Fatal("LoadJob: expected error, got nil")
	}
	if !strings.Contains(err.Error(), "launchctl load") {
		t.Errorf("error should mention launchctl load: %v", err)
	}
}

func TestUnload_NoPlistIsNoOp(t *testing.T) {
	dir := t.TempDir()
	withHome(t, dir)
	calls := withLaunchctl(t, func(args ...string) (string, string, error) {
		t.Fatalf("launchctl should not be invoked when plist is missing")
		return "", "", nil
	})

	if err := UnloadJob(); err != nil {
		t.Errorf("UnloadJob with missing plist: %v", err)
	}
	if len(*calls) != 0 {
		t.Errorf("expected no launchctl calls, got %d", len(*calls))
	}
}

func TestUnload_InvokesLaunchctlUnloadWhenPlistExists(t *testing.T) {
	dir := t.TempDir()
	withHome(t, dir)
	if err := InstallPlist([]byte("data")); err != nil {
		t.Fatalf("InstallPlist: %v", err)
	}
	calls := withLaunchctl(t, func(args ...string) (string, string, error) {
		return "", "", nil
	})

	if err := UnloadJob(); err != nil {
		t.Fatalf("UnloadJob: %v", err)
	}
	if len(*calls) != 1 || (*calls)[0][0] != "unload" {
		t.Errorf("expected unload call, got %v", *calls)
	}
}

func TestUnload_SwallowsNotLoadedError(t *testing.T) {
	dir := t.TempDir()
	withHome(t, dir)
	if err := InstallPlist([]byte("data")); err != nil {
		t.Fatalf("InstallPlist: %v", err)
	}
	withLaunchctl(t, func(args ...string) (string, string, error) {
		return "", "Could not find specified service", &exec.ExitError{}
	})

	if err := UnloadJob(); err != nil {
		t.Errorf("UnloadJob should swallow 'not loaded' errors, got: %v", err)
	}
}

func TestUnload_ReturnsOtherErrors(t *testing.T) {
	dir := t.TempDir()
	withHome(t, dir)
	if err := InstallPlist([]byte("data")); err != nil {
		t.Fatalf("InstallPlist: %v", err)
	}
	withLaunchctl(t, func(args ...string) (string, string, error) {
		return "", "permission denied", &exec.ExitError{}
	})

	err := UnloadJob()
	if err == nil {
		t.Fatal("UnloadJob: expected error for unrelated launchctl failure")
	}
	if !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("error should include launchctl stderr: %v", err)
	}
}

func TestRemove_DeletesPlist(t *testing.T) {
	dir := t.TempDir()
	withHome(t, dir)
	if err := InstallPlist([]byte("data")); err != nil {
		t.Fatalf("InstallPlist: %v", err)
	}

	if err := RemovePlist(); err != nil {
		t.Fatalf("RemovePlist: %v", err)
	}
	p, _ := PlistPath()
	if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("plist still present after RemovePlist: %v", err)
	}
}

func TestRemove_MissingFileIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	withHome(t, dir)

	if err := RemovePlist(); err != nil {
		t.Errorf("RemovePlist on missing file should be nil, got %v", err)
	}
	// Running it again should still be a no-op.
	if err := RemovePlist(); err != nil {
		t.Errorf("second RemovePlist: %v", err)
	}
}

func TestIsNotLoadedMessage_KnownPhrases(t *testing.T) {
	cases := map[string]bool{
		"Could not find specified service":             true,
		"launchctl: no such process":                   true,
		"Service is not loaded":                        true,
		"some other unrelated error":                   false,
		"":                                             false,
		"Bootstrap failed: 5: Input/output error":      false,
		"NOT LOADED":                                   true, // case-insensitive
	}
	for msg, want := range cases {
		if got := isNotLoadedMessage(msg); got != want {
			t.Errorf("isNotLoadedMessage(%q) = %v, want %v", msg, got, want)
		}
	}
}
