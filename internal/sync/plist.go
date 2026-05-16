//go:build darwin

package sync

import (
	"bytes"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"text/template"
)

// plistLabel is the launchd label for the Go implementation. It is
// intentionally distinct from the Python implementation's label
// (`tel.dead.work-cal-sync`) so the two versions can coexist on the
// same machine during migration.
const plistLabel = "tel.dead.work-cal-sync.go"

// PlistDirPerm is the file mode for the LaunchAgents directory. launchd
// needs to read it, so 0o755 is the conventional choice.
const PlistDirPerm os.FileMode = 0o755

// PlistFilePerm is the file mode for the installed plist. launchd needs
// to read it; the file contains no secrets so 0o644 is appropriate.
const PlistFilePerm os.FileMode = 0o644

// plistTemplate is the source template used by Generate. The template
// executes against a struct with Label, BinaryPath, and LogPath fields;
// each field is passed through the `xml` template function so callers
// don't have to pre-escape values containing XML metacharacters.
//
// Configuration choices (per design.md):
//   - StartInterval: 900 (run every 15 minutes)
//   - RunAtLoad:     false (defer first run to the interval)
//   - KeepAlive:     false (one-shot per interval, not a daemon)
const plistTemplate = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>{{.Label | xml}}</string>

	<key>ProgramArguments</key>
	<array>
		<string>{{.BinaryPath | xml}}</string>
	</array>

	<key>StartInterval</key>
	<integer>900</integer>

	<key>RunAtLoad</key>
	<false/>

	<key>KeepAlive</key>
	<false/>

	<key>StandardOutPath</key>
	<string>{{.LogPath | xml}}</string>

	<key>StandardErrorPath</key>
	<string>{{.LogPath | xml}}</string>
</dict>
</plist>
`

// compiledPlistTemplate is parsed once at package init so Generate is a
// pure formatter at call time and any template error surfaces during
// development rather than at runtime.
var compiledPlistTemplate = template.Must(
	template.New("plist").Funcs(template.FuncMap{
		"xml": html.EscapeString,
	}).Parse(plistTemplate),
)

// Generate renders the launchd plist for the work-cal-sync Go binary.
//
// binaryPath is the absolute path to the `work-cal-sync` executable
// (typically obtained via os.Executable). logPath is the file launchd
// should redirect stdout and stderr to (typically
// ~/Library/Logs/work-cal-sync.log resolved to an absolute path by the
// caller). XML metacharacters in either argument are escaped, so values
// like `Tom & Jerry` are safe to embed.
//
// The template and its inputs are fixed at compile time, so rendering
// cannot fail at runtime; Generate panics in the impossible case that
// it does, since that would indicate a programming error.
func Generate(binaryPath, logPath string) []byte {
	data := struct {
		Label      string
		BinaryPath string
		LogPath    string
	}{
		Label:      plistLabel,
		BinaryPath: binaryPath,
		LogPath:    logPath,
	}

	var buf bytes.Buffer
	if err := compiledPlistTemplate.Execute(&buf, data); err != nil {
		// The template is parsed at init and the data shape is fixed,
		// so Execute returning an error here means a developer broke
		// the template. Fail loudly rather than silently.
		panic("plist: render template: " + err.Error())
	}
	return buf.Bytes()
}

// PlistPath returns the absolute path where the launchd plist is
// installed: ~/Library/LaunchAgents/<label>.plist. Other commands (e.g.
// status) need this path to query launchctl, so it's exported.
func PlistPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, "Library", "LaunchAgents", plistLabel+".plist"), nil
}

// Label returns the launchd label used by this binary. Exposed so the
// status subcommand can pass it to `launchctl list`.
func Label() string { return plistLabel }

// InstallPlist writes data (typically the output of Generate) to PlistPath
// with appropriate permissions. The write is atomic: data goes to a
// sibling temp file which is renamed over the destination, so launchd
// never sees a partial plist.
//
// InstallPlist creates ~/Library/LaunchAgents if it doesn't already
// exist and overwrites any existing plist at the destination —
// re-running install to update the binary path is the expected use
// case.
func InstallPlist(data []byte) error {
	p, err := PlistPath()
	if err != nil {
		return err
	}
	dir := filepath.Dir(p)

	if err := os.MkdirAll(dir, PlistDirPerm); err != nil {
		return fmt.Errorf("create LaunchAgents dir %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, "plist-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp plist in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	// Best-effort cleanup: if anything below fails before the rename,
	// the temp file is removed. After a successful rename, the temp
	// file no longer exists and Remove returns ErrNotExist (ignored).
	defer func() { _ = os.Remove(tmpPath) }()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp plist %s: %w", tmpPath, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp plist %s: %w", tmpPath, err)
	}
	if err := os.Chmod(tmpPath, PlistFilePerm); err != nil {
		return fmt.Errorf("chmod temp plist %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, p); err != nil {
		return fmt.Errorf("rename temp plist to %s: %w", p, err)
	}
	return nil
}

// runLaunchctl is the hook used by Load and Unload to invoke
// launchctl(1). Tests replace this with a stub so they can run without
// touching the user's launchd state. The default implementation shells
// out to /usr/bin/env launchctl and captures stdout and stderr so
// callers can include them in error messages.
var runLaunchctl = defaultRunLaunchctl

func defaultRunLaunchctl(args ...string) (stdout, stderr string, err error) {
	cmd := exec.Command("launchctl", args...)
	var sout, serr bytes.Buffer
	cmd.Stdout = &sout
	cmd.Stderr = &serr
	err = cmd.Run()
	return sout.String(), serr.String(), err
}

// LoadJob runs `launchctl load <plist>` to register the launchd job.
// It is not idempotent on its own (launchctl errors if the job is
// already loaded); callers that want re-runnable installs should call
// UnloadJob first.
func LoadJob() error {
	p, err := PlistPath()
	if err != nil {
		return err
	}
	sout, serr, runErr := runLaunchctl("load", p)
	if runErr != nil {
		return fmt.Errorf("launchctl load %s: %w (stdout=%q stderr=%q)",
			p, runErr, strings.TrimSpace(sout), strings.TrimSpace(serr))
	}
	return nil
}

// UnloadJob runs `launchctl unload <plist>`. It is idempotent: if the
// plist file is missing or the job is not currently loaded, UnloadJob
// returns nil. Other failures are surfaced with stdout/stderr context.
func UnloadJob() error {
	p, err := PlistPath()
	if err != nil {
		return err
	}
	// If the plist doesn't exist, there's nothing for launchctl to
	// unload — and launchctl would error with "No such file or
	// directory". Short-circuit to keep the happy path quiet.
	if _, err := os.Stat(p); errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	sout, serr, runErr := runLaunchctl("unload", p)
	if runErr == nil {
		return nil
	}
	if isNotLoadedMessage(sout + "\n" + serr) {
		return nil
	}
	return fmt.Errorf("launchctl unload %s: %w (stdout=%q stderr=%q)",
		p, runErr, strings.TrimSpace(sout), strings.TrimSpace(serr))
}

// RemovePlist deletes the installed plist file. It is idempotent:
// missing file returns nil. Removing the file is independent of whether
// the job is currently loaded; callers that want a clean uninstall
// should call UnloadJob first.
func RemovePlist() error {
	p, err := PlistPath()
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove plist %s: %w", p, err)
	}
	return nil
}

// isNotLoadedMessage reports whether a launchctl error message
// indicates the job simply wasn't loaded — the case Unload swallows.
// launchctl's wording has varied between macOS versions, so we match a
// handful of common phrases case-insensitively.
func isNotLoadedMessage(s string) bool {
	s = strings.ToLower(s)
	switch {
	case strings.Contains(s, "could not find specified service"):
		return true
	case strings.Contains(s, "no such process"):
		return true
	case strings.Contains(s, "not loaded"):
		return true
	case strings.Contains(s, "service is not loaded"):
		return true
	}
	return false
}
