//go:build darwin

package sync

import (
	"log/slog"
)

// ManagedEvent represents an event on the CalDAV server that was previously
// created by work-cal-sync (i.e., it has an X-WORK-CAL-ID property). The
// diff stage uses these as the "what's already there" side of the rsync-
// delete computation.
type ManagedEvent struct {
	Href         string
	ETag         string
	UID          string
	WorkID       string
	ModifiedUnix int64
}

// ToManagedMap converts a slice of RawEvents into a map keyed by the
// X-WORK-CAL-ID property value, along with a list of "loser" hrefs:
// resources that share an X-WORK-CAL-ID with a kept event and are
// therefore duplicates that should be deleted from the server. The
// engine appends these to the diff's ToDelete so a sync run repairs the
// state by removing duplicates instead of just logging about them.
//
// Behaviour:
//   - Events that fail to parse log a warning and are skipped.
//   - Events without an X-WORK-CAL-ID are skipped silently.
//   - When two events share an X-WORK-CAL-ID, the one with the higher
//     ModifiedUnix wins. The losing event's href + etag is added to the
//     duplicates slice. A debug-level line records the choice.
//   - A single info-level summary is emitted at the end when any
//     duplicates were found, so operators see the cleanup activity at
//     the default log level without per-event spam.
//
// A nil logger is replaced with slog.Default() so callers don't have
// to construct one for simple cases.
func ToManagedMap(raw []RawEvent, log *slog.Logger) (map[string]ManagedEvent, []ManagedEvent) {
	if log == nil {
		log = slog.Default()
	}

	out := make(map[string]ManagedEvent, len(raw))
	var duplicates []ManagedEvent
	for _, r := range raw {
		workID, modifiedUnix, uid, err := ParseVCalendar(r.Data)
		if err != nil {
			log.Warn("skipping unparseable CalDAV event",
				"href", r.Href,
				"err", err,
			)
			continue
		}
		if workID == "" {
			// Not one of ours; leave it alone.
			continue
		}

		candidate := ManagedEvent{
			Href:         r.Href,
			ETag:         r.ETag,
			UID:          uid,
			WorkID:       workID,
			ModifiedUnix: modifiedUnix,
		}

		if existing, ok := out[workID]; ok {
			winner := candidate
			loser := existing
			if existing.ModifiedUnix >= candidate.ModifiedUnix {
				winner = existing
				loser = candidate
			}
			log.Debug("duplicate X-WORK-CAL-ID on CalDAV server; keeping later event",
				"work_id", workID,
				"kept_href", winner.Href,
				"kept_modified_unix", winner.ModifiedUnix,
				"discarded_href", loser.Href,
				"discarded_modified_unix", loser.ModifiedUnix,
			)
			duplicates = append(duplicates, loser)
			out[workID] = winner
			continue
		}
		out[workID] = candidate
	}

	if len(duplicates) > 0 {
		log.Info("duplicate managed events queued for deletion",
			"count", len(duplicates))
	}

	return out, duplicates
}
