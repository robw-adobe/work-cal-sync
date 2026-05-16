//go:build darwin

package sync

import (
	"time"

	"github.com/djdead/work-cal-sync/pkg/eventkit"
)

// DiffPair groups a work event with the managed CalDAV event it replaces.
// Apply uses this to PUT the new VCALENDAR bytes onto the existing href so
// a CalDAV update keeps its server-side identity (and therefore any
// subscribers' references to it) intact.
type DiffPair struct {
	Work    eventkit.Event
	Managed ManagedEvent
}

// DiffResult enumerates the three rsync-delete actions the sync engine
// will take during Apply: creates for events that exist on the macOS side
// but not on CalDAV, updates for events that exist on both but whose
// EventKit LastModified timestamp is newer than the X-WORK-CAL-MODIFIED
// recorded on the server, and deletes for managed events whose
// X-WORK-CAL-ID no longer appears in the macOS calendar.
//
// All slices are nil when empty; Apply tolerates nil slices.
type DiffResult struct {
	ToCreate []eventkit.Event
	ToUpdate []DiffPair
	ToDelete []ManagedEvent
}

// Diff compares the events fetched from EventKit against the map of
// managed events on the CalDAV server and returns the actions needed to
// bring CalDAV in line with EventKit.
//
// Matching is by ExternalID ↔ ManagedEvent.WorkID. An event is considered
// changed when its EventKit LastModified (in unix seconds) differs from
// the managed.ModifiedUnix recorded in the CalDAV X-WORK-CAL-MODIFIED
// property. Equality (==) is used rather than > so that any divergence in
// either direction triggers a re-upload — the macOS side is always the
// source of truth, so a clock skew or manual server edit that lowers the
// timestamp should still be corrected.
//
// REQ-2 calls this rsync-delete semantics: anything in managed that the
// macOS side no longer knows about ends up in ToDelete.
//
// Work events with an empty ExternalID are skipped: they cannot be tracked
// across syncs and would otherwise create duplicate CalDAV resources on
// every run.
// modifiedUnix returns the EventKit LastModified expressed as unix
// seconds, with the zero time mapped to 0 instead of the year-1
// negative epoch. This matches modifiedUnixString in ical.go (which
// stores "0" for the zero time) so a round trip through CalDAV does
// not appear to be a modification.
func modifiedUnix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func Diff(workEvents []eventkit.Event, managed map[string]ManagedEvent) DiffResult {
	var (
		toCreate []eventkit.Event
		toUpdate []DiffPair
	)
	seen := make(map[string]struct{}, len(workEvents))

	for _, ev := range workEvents {
		if ev.ExternalID == "" {
			continue
		}
		seen[ev.ExternalID] = struct{}{}
		me, ok := managed[ev.ExternalID]
		if !ok {
			toCreate = append(toCreate, ev)
			continue
		}
		if modifiedUnix(ev.LastModified) != me.ModifiedUnix {
			toUpdate = append(toUpdate, DiffPair{Work: ev, Managed: me})
		}
	}

	var toDelete []ManagedEvent
	for id, me := range managed {
		if _, kept := seen[id]; !kept {
			toDelete = append(toDelete, me)
		}
	}

	return DiffResult{
		ToCreate: toCreate,
		ToUpdate: toUpdate,
		ToDelete: toDelete,
	}
}
