//go:build darwin

package sync

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// ValidateServerURL ensures rawURL is a usable CalDAV base URL.
// It must be parseable, have a scheme, and have a host. The scheme must
// be HTTPS unless the host is a loopback address (localhost, 127.0.0.1,
// or ::1).
func ValidateServerURL(rawURL string) error {
	if strings.TrimSpace(rawURL) == "" {
		return errors.New("url is required")
	}

	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid url: %w", err)
	}

	if u.Scheme == "" {
		return errors.New("url must include a scheme (https://...)")
	}
	if u.Host == "" {
		return errors.New("url must include a host")
	}

	switch strings.ToLower(u.Scheme) {
	case "https":
		return nil
	case "http":
		if isLoopbackHost(u.Hostname()) {
			return nil
		}
		return errors.New("http is only allowed for loopback hosts; use https or set host to localhost/127.0.0.1/::1")
	default:
		return fmt.Errorf("unsupported url scheme %q; use https", u.Scheme)
	}
}

// isLoopbackHost reports whether host is one of the loopback hostnames
// or addresses we accept for plain http: localhost, 127.0.0.1, or ::1.
func isLoopbackHost(host string) bool {
	switch strings.ToLower(host) {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}
