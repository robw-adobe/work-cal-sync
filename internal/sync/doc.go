//go:build darwin

// Package sync implements the calendar sync engine, configuration,
// CalDAV client, setup wizard, and launchd plist management for
// work-cal-sync.
//
// This package is macOS-only because it depends on the eventkit package
// and on launchd for scheduling.
package sync
