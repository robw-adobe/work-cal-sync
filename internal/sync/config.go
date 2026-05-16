//go:build darwin

package sync

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Config holds the persistent settings for work-cal-sync. It is stored as
// JSON at the path returned by Path().
type Config struct {
	WorkCalendarID    string `json:"work_calendar_id"`
	WorkCalendarName  string `json:"work_calendar_name"`
	CalDAVServer      string `json:"caldav_server"`
	CalDAVUsername    string `json:"caldav_username"`
	CalDAVCalendarURL string `json:"caldav_calendar_url"`
	DaysBack          int    `json:"days_back"`
	DaysForward       int    `json:"days_forward"`
}

// File-system permissions for the config directory and file. The directory
// is restricted to the user (0700) and the file likewise (0600) since it
// is a per-user configuration file that lives under the user's home.
const (
	DirPerm  os.FileMode = 0o700
	FilePerm os.FileMode = 0o600
)

// Path returns the absolute path to the config file:
//
//	~/.config/work-cal-sync/config.json
//
// It returns an error if the user's home directory cannot be determined.
func Path() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".config", "work-cal-sync", "config.json"), nil
}

// Load reads and decodes the config file. If the file does not exist it
// returns (nil, nil) so callers can treat that as a "first run" signal
// without ambiguity.
func Load() (*Config, error) {
	p, err := Path()
	if err != nil {
		return nil, err
	}

	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read config %s: %w", p, err)
	}

	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("decode config %s: %w", p, err)
	}
	return &cfg, nil
}

// Save writes the config to disk atomically. It ensures the parent
// directory exists with mode DirPerm, writes the JSON (indented with two
// spaces) to a temp file in the same directory, sets the file mode to
// FilePerm, and renames it over the destination so a crash mid-write
// cannot leave behind a partial file.
func Save(cfg *Config) error {
	if cfg == nil {
		return errors.New("save config: cfg is nil")
	}

	p, err := Path()
	if err != nil {
		return err
	}
	dir := filepath.Dir(p)

	if err := os.MkdirAll(dir, DirPerm); err != nil {
		return fmt.Errorf("create config dir %s: %w", dir, err)
	}
	// MkdirAll does not adjust permissions when the directory already
	// exists, so chmod explicitly to enforce DirPerm.
	if err := os.Chmod(dir, DirPerm); err != nil {
		return fmt.Errorf("chmod config dir %s: %w", dir, err)
	}

	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("encode config: %w", err)
	}

	tmp, err := os.CreateTemp(dir, "config-*.json.tmp")
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	tmpPath := tmp.Name()
	// Best-effort cleanup: if anything below fails before the rename, the
	// temp file is removed. After a successful rename, removal is a no-op.
	defer func() { _ = os.Remove(tmpPath) }()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp config %s: %w", tmpPath, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp config %s: %w", tmpPath, err)
	}
	if err := os.Chmod(tmpPath, FilePerm); err != nil {
		return fmt.Errorf("chmod temp config %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, p); err != nil {
		return fmt.Errorf("rename temp config to %s: %w", p, err)
	}
	return nil
}
