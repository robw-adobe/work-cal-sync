//go:build darwin

// Command work-cal-sync syncs work Exchange/O365 calendar events from
// macOS Calendar.app to a self-hosted CalDAV server.
//
// This package is macOS-only because it relies on the EventKit framework.
package main
