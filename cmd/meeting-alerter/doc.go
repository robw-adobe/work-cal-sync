//go:build darwin

// Command meeting-alerter watches your work Exchange/O365 calendar via
// EventKit and posts a macOS notification a configurable number of
// minutes before each upcoming meeting.
//
// It reuses pkg/eventkit (the same EventKit bridge work-cal-sync uses)
// and is meant as a worked example of building your own EventKit-aware
// CLI. The structure mirrors work-cal-sync: a single Go binary
// distributed as a macOS .app bundle so TCC will grant Calendar access,
// configured via an interactive wizard, scheduled by launchd or run
// manually as a daemon.
//
// This package is macOS-only because EventKit is.
package main
