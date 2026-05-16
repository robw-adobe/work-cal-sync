//go:build darwin

package eventkit

/*
#cgo CFLAGS: -fobjc-arc -x objective-c
#cgo LDFLAGS: -framework EventKit -framework Foundation -Wl,-sectcreate,__TEXT,__info_plist,${SRCDIR}/Info.plist

#include <stdlib.h>
#include "eventkit.h"
*/
import "C"

import (
	"context"
	"errors"
	"time"
	"unsafe"
)

// EKAuthorizationStatus values returned by AuthorizationStatus.
//
// These mirror the EKAuthorizationStatus enum from EventKit. Codify them
// here so callers don't sprinkle magic numbers when checking the result
// or when producing user-facing error messages.
//
// Note: the legacy EKAuthorizationStatusAuthorized (pre-macOS 14) and the
// modern EKAuthorizationStatusFullAccess (macOS 14+) share the same raw
// value of 3, so a single StatusFullAccess constant covers both.
const (
	StatusNotDetermined = 0
	StatusRestricted    = 1
	StatusDenied        = 2
	StatusFullAccess    = 3
	StatusWriteOnly     = 4
)

// ErrAccessTimeout is returned by RequestAccess when the system authorization
// prompt does not produce a decision within the caller-supplied timeout. It is
// distinct from a plain user denial, which returns (false, nil).
var ErrAccessTimeout = errors.New("eventkit: timed out waiting for EventKit access decision")

// Calendar describes an EventKit calendar surfaced through the bridge.
// Only fields the rest of the app needs are exposed.
type Calendar struct {
	Identifier  string
	Title       string
	SourceTitle string
}

// Event describes a single EventKit event. Times are in the system local
// time zone (NSDate is wall-clock here because EventKit returns absolute
// instants and we just unwrap them via Unix seconds). Missing/nil dates
// from EventKit are represented as the zero time.Time.
type Event struct {
	ExternalID   string
	Title        string
	Notes        string
	Location     string
	Start        time.Time
	End          time.Time
	LastModified time.Time
	AllDay       bool
}

// AuthorizationStatus returns the raw EKAuthorizationStatus value. Compare
// against the Status* constants in this package rather than literal ints.
//
// Typical use: surface a "Calendar access denied. Go to System Settings >
// Privacy & Security > Calendars" message when the result is StatusRestricted
// or StatusDenied, since RequestAccess cannot recover from those without
// the user changing the setting manually.
func AuthorizationStatus() int {
	return int(C.wcs_authorization_status())
}

// RequestAccess prompts the user for EventKit access, blocking up to timeout.
//
// Return values:
//   - (true,  nil)               full access granted
//   - (false, nil)               user denied or access otherwise unavailable
//   - (false, ErrAccessTimeout)  the timeout elapsed before any decision
//
// Callers that just want a granted/not-granted boolean can ignore the error
// for non-timeout cases; the error exists so a stuck prompt is distinguishable
// from a real denial.
func RequestAccess(timeout time.Duration) (bool, error) {
	granted := C.wcs_request_access(C.double(timeout.Seconds()))
	if granted != 0 {
		return true, nil
	}
	// The C bridge collapses "denied" and "timeout" into a 0 return value.
	// Disambiguate by checking the post-call status: a real prompt response
	// (allow/deny) moves the status off NotDetermined; a timeout leaves it
	// at StatusNotDetermined.
	if AuthorizationStatus() == StatusNotDetermined {
		return false, ErrAccessTimeout
	}
	return false, nil
}

// NSDate ↔ time.Time convention: the bridge marshals NSDate as a C double
// holding seconds since the unix epoch (NSDate's timeIntervalSince1970),
// preserving fractional seconds. A bridge value of exactly 0 means "no
// date" and maps to time.Time{} (and vice versa).

// unixToTime converts a unix-seconds double from the bridge to a time.Time,
// preserving sub-second precision down to nanoseconds.
func unixToTime(t C.double) time.Time {
	if t == 0 {
		return time.Time{}
	}
	f := float64(t)
	sec := int64(f)
	nsec := int64((f - float64(sec)) * 1e9)
	return time.Unix(sec, nsec)
}

// timeToUnixDouble converts a time.Time to a unix-seconds C.double for the
// bridge, preserving sub-second precision.
func timeToUnixDouble(t time.Time) C.double {
	return C.double(float64(t.Unix()) + float64(t.Nanosecond())/1e9)
}

// ListExchangeCalendars returns the Exchange/O365 calendars EventKit knows
// about, with the bridge's birthdays/holidays exclusion already applied.
// Returns a nil slice (and nil error) when no calendars match.
func ListExchangeCalendars() ([]Calendar, error) {
	var n C.int
	cArr := C.wcs_list_exchange_calendars(&n)
	if cArr == nil {
		return nil, nil
	}
	defer C.wcs_free_calendars(cArr, n)

	count := int(n)
	if count == 0 {
		return nil, nil
	}

	cs := unsafe.Slice(cArr, count)
	out := make([]Calendar, count)
	for i := 0; i < count; i++ {
		out[i] = Calendar{
			Identifier:  C.GoString(cs[i].identifier),
			Title:       C.GoString(cs[i].title),
			SourceTitle: C.GoString(cs[i].sourceTitle),
		}
	}
	return out, nil
}

// FetchEvents returns events in the given calendar between start and end
// (inclusive of start, exclusive of end as far as EventKit's predicate is
// concerned). Returns a nil slice when the calendar is unknown or empty.
func FetchEvents(calendarID string, start, end time.Time) ([]Event, error) {
	cID := C.CString(calendarID)
	defer C.free(unsafe.Pointer(cID))

	var n C.int
	cArr := C.wcs_fetch_events(
		cID,
		timeToUnixDouble(start),
		timeToUnixDouble(end),
		&n,
	)
	if cArr == nil {
		return nil, nil
	}
	defer C.wcs_free_events(cArr, n)

	count := int(n)
	if count == 0 {
		return nil, nil
	}

	es := unsafe.Slice(cArr, count)
	out := make([]Event, count)
	for i := 0; i < count; i++ {
		out[i] = Event{
			ExternalID:   C.GoString(es[i].externalIdentifier),
			Title:        C.GoString(es[i].title),
			Notes:        C.GoString(es[i].notes),
			Location:     C.GoString(es[i].location),
			Start:        unixToTime(es[i].startUnix),
			End:          unixToTime(es[i].endUnix),
			LastModified: unixToTime(es[i].lastModifiedUnix),
			AllDay:       es[i].isAllDay != 0,
		}
	}
	return out, nil
}

// ── Change notifications ──────────────────────────────────────────────

// ChangeCount returns the number of EKEventStoreChangedNotification
// events seen since this process started. The counter starts at zero
// and only ever increases. Callers can use the value as a snapshot to
// pass to WaitForChange or to detect changes via simple polling.
//
// Idempotent: calling this for the first time also installs the
// underlying notification observer.
func ChangeCount() uint64 {
	return uint64(C.wcs_change_count())
}

// WaitForChange blocks until the change counter advances past
// lastSeen, or until timeout elapses. Returns the new counter value
// when notified, or the unchanged counter value on timeout.
//
// Pass timeout <= 0 to wait forever.
//
// Typical usage:
//
//	last := eventkit.ChangeCount()
//	for {
//	    last = eventkit.WaitForChange(last, 0)
//	    // re-fetch and react to the change
//	}
//
// WaitForChange is safe to call from any goroutine. Multiple
// concurrent waiters are supported; each will be woken on the next
// change.
func WaitForChange(lastSeen uint64, timeout time.Duration) uint64 {
	secs := timeout.Seconds()
	if timeout <= 0 {
		secs = 0
	}
	return uint64(C.wcs_wait_for_change(C.ulonglong(lastSeen), C.double(secs)))
}

// ObserveChanges starts a goroutine that calls fn whenever EventKit
// posts a store-changed notification. The goroutine exits when ctx is
// cancelled. fn is invoked synchronously on the goroutine, so a
// long-running fn will delay the next dispatch — wrap your work in a
// goroutine of its own if it might be slow.
//
// Use this when you want push-style updates and don't need to manage
// the polling loop yourself.
func ObserveChanges(ctx context.Context, fn func()) {
	if fn == nil {
		return
	}
	go func() {
		last := ChangeCount()
		for {
			// Use a moderate timeout so cancellation is responsive even
			// if no changes ever arrive.
			next := WaitForChange(last, 5*time.Second)
			if ctx.Err() != nil {
				return
			}
			if next > last {
				last = next
				fn()
			}
		}
	}()
}
