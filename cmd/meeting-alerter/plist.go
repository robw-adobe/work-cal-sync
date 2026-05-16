//go:build darwin

package main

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

// plistLabel is the launchd label for the meeting-alerter watcher
// daemon. Distinct from the work-cal-sync labels so the two tools can
// coexist on the same machine and be managed independently.
const plistLabel = "tel.dead.meeting-alerter"

// plistTemplate renders the launchd plist for the watcher. Unlike
// work-cal-sync (which runs every 15 minutes via StartInterval), the
// alerter is a long-running daemon: RunAtLoad=true plus KeepAlive=true
// means launchd starts it as soon as the agent is loaded and respawns
// it if it ever exits. ProgramArguments points at the bundle's
// embedded binary so EventKit attributes Calendar access to the
// signed .app, not to the bare CLI on $PATH.
//
// Every templated value passes through `html.EscapeString` so values
// like `Tom & Jerry.app` don't break the XML — same defensive choice as
// internal/sync/plist.go.
const plistTemplate = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>{{.Label | xml}}</string>

	<key>ProgramArguments</key>
	<array>
		<string>{{.BundleBinary | xml}}</string>
		<string>watch</string>
	</array>

	<key>RunAtLoad</key>
	<true/>

	<key>KeepAlive</key>
	<true/>

	<key>StandardOutPath</key>
	<string>{{.LogPath | xml}}</string>

	<key>StandardErrorPath</key>
	<string>{{.LogPath | xml}}</string>
</dict>
</plist>
`

// compiledPlistTemplate is parsed once at init so generatePlist is a
// pure formatter at call time and any template error surfaces during
// development rather than at runtime.
var compiledPlistTemplate = template.Must(
	template.New("plist").Funcs(template.FuncMap{
		"xml": html.EscapeString,
	}).Parse(plistTemplate),
)

// generatePlist renders the launchd plist that runs `meeting-alerter
// watch` from the bundle binary at bundleBinary, redirecting stdout
// and stderr to logPath. XML metacharacters in either argument are
// escaped, so callers can pass paths containing `&`, `<`, etc.
//
// The template and its data shape are fixed at compile time, so
// rendering can't fail at runtime; we panic in the impossible case
// that it does because that signals a programming error.
func generatePlist(bundleBinary, logPath string) []byte {
	data := struct {
		Label        string
		BundleBinary string
		LogPath      string
	}{
		Label:        plistLabel,
		BundleBinary: bundleBinary,
		LogPath:      logPath,
	}

	var buf bytes.Buffer
	if err := compiledPlistTemplate.Execute(&buf, data); err != nil {
		panic("meeting-alerter: render plist template: " + err.Error())
	}
	return buf.Bytes()
}

// plistPath returns the absolute path where the launchd plist lives:
// ~/Library/LaunchAgents/tel.dead.meeting-alerter.plist. Surfaced as
// its own function so install/uninstall (and tests) share one source
// of truth.
func plistPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, "Library", "LaunchAgents", plistLabel+".plist"), nil
}

// bundleBinaryPath returns the absolute path to the meeting-alerter
// binary inside the installed .app bundle. It mirrors findBundlePath's
// search order — `~/Applications/meeting-alerter.app` first, then
// `/Applications/meeting-alerter.app` — and fails with a clear,
// actionable message when neither exists.
//
// We deliberately keep the search lookup independent from
// findBundlePath: the install/uninstall flow needs the binary path
// (Contents/MacOS/...), while the bundle-routed EventKit helpers need
// the .app directory. Sharing the search logic via a small private
// helper would be possible but adds no real benefit.
func bundleBinaryPath() (string, error) {
	const binaryRel = "Contents/MacOS/meeting-alerter"

	if home, err := os.UserHomeDir(); err == nil {
		bundle := filepath.Join(home, "Applications", "meeting-alerter.app")
		if _, err := os.Stat(bundle); err == nil {
			return filepath.Join(bundle, binaryRel), nil
		}
	}

	bundle := filepath.Join("/Applications", "meeting-alerter.app")
	if _, err := os.Stat(bundle); err == nil {
		return filepath.Join(bundle, binaryRel), nil
	}

	return "", fmt.Errorf(
		"meeting-alerter.app not found in ~/Applications or /Applications. " +
			"Run `make install-meeting-alerter` first.")
}

// plistDirPerm is the file mode for the LaunchAgents directory.
// launchd needs to read it, so 0o755 is the conventional choice.
const plistDirPerm os.FileMode = 0o755

// plistFilePerm is the file mode for the installed plist. launchd
// needs to read it; the file contains no secrets so 0o644 is
// appropriate.
const plistFilePerm os.FileMode = 0o644

// installPlist writes data (typically the output of generatePlist) to
// plistPath() with appropriate permissions. The write is atomic: data
// goes to a sibling temp file in the same directory which is renamed
// over the destination, so launchd never sees a partial plist.
//
// installPlist creates ~/Library/LaunchAgents if it doesn't already
// exist and overwrites any existing plist at the destination —
// re-running install to update the bundle path is the expected use
// case.
func installPlist(data []byte) error {
	p, err := plistPath()
	if err != nil {
		return err
	}
	dir := filepath.Dir(p)

	if err := os.MkdirAll(dir, plistDirPerm); err != nil {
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
	if err := os.Chmod(tmpPath, plistFilePerm); err != nil {
		return fmt.Errorf("chmod temp plist %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, p); err != nil {
		return fmt.Errorf("rename temp plist to %s: %w", p, err)
	}
	return nil
}

// removePlist deletes the installed plist file. It is idempotent: a
// missing file returns nil. Removing the file is independent of
// whether the job is currently loaded; callers that want a clean
// uninstall should call unloadJob first.
func removePlist() error {
	p, err := plistPath()
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove plist %s: %w", p, err)
	}
	return nil
}

// runLaunchctl is the hook used by loadJob and unloadJob to invoke
// launchctl(1). Tests replace this with a stub so they can run without
// touching the user's launchd state. The default implementation shells
// out to launchctl and captures combined stdout+stderr output so
// callers can include it in error messages and the not-loaded-message
// detection.
//
// We deliberately keep this independent of internal/sync's
// runLaunchctl: the two CLIs should be able to ship and be tested in
// isolation, even though the helper looks the same. Copying the
// not-loaded-message detection below has the same motivation.
var runLaunchctl = func(args ...string) ([]byte, error) {
	cmd := exec.Command("launchctl", args...)
	return cmd.CombinedOutput()
}

// loadJob runs `launchctl load <plist>` to register the launchd job.
// It is not idempotent on its own (launchctl errors if the job is
// already loaded); callers that want re-runnable installs should call
// unloadJob first.
func loadJob() error {
	p, err := plistPath()
	if err != nil {
		return err
	}
	out, runErr := runLaunchctl("load", p)
	if runErr != nil {
		return fmt.Errorf("launchctl load %s: %w (output=%q)",
			p, runErr, strings.TrimSpace(string(out)))
	}
	return nil
}

// unloadJob runs `launchctl unload <plist>`. It is idempotent: if the
// plist file is missing or the job is not currently loaded, unloadJob
// returns nil. Other failures are surfaced with the launchctl output
// for context.
func unloadJob() error {
	p, err := plistPath()
	if err != nil {
		return err
	}
	// If the plist doesn't exist, there's nothing for launchctl to
	// unload — and launchctl would error with "No such file or
	// directory". Short-circuit to keep the happy path quiet.
	if _, err := os.Stat(p); errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	out, runErr := runLaunchctl("unload", p)
	if runErr == nil {
		return nil
	}
	if isNotLoadedMessage(string(out)) {
		return nil
	}
	return fmt.Errorf("launchctl unload %s: %w (output=%q)",
		p, runErr, strings.TrimSpace(string(out)))
}

// isNotLoadedMessage reports whether a launchctl error message
// indicates the job simply wasn't loaded — the case unloadJob
// swallows. launchctl's wording has varied between macOS versions, so
// we match a handful of common phrases case-insensitively. Copied
// verbatim from internal/sync/plist.go so the two CLIs evolve
// independently.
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
