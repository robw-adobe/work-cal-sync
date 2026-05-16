//go:build darwin

package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/djdead/work-cal-sync/pkg/eventkit"
)

// EventKitFetcher fetches events from a macOS calendar by identifier over a
// time range. It mirrors the signature of eventkit.FetchEvents so the real
// implementation can be plugged in directly while tests substitute a fake.
type EventKitFetcher func(calendarID string, start, end time.Time) ([]eventkit.Event, error)

// CalDAVEventFetcher fetches every VEVENT-bearing resource from the
// configured CalDAV calendar collection. It mirrors the signature of
// CalDAVClient.FetchEvents so a configured client plugs straight in while
// tests substitute a fake that returns canned RawEvents.
type CalDAVEventFetcher func(ctx context.Context) ([]RawEvent, error)

// CalDAVEventPutter uploads (or replaces) a VCALENDAR resource at href and
// returns the server-assigned ETag. An empty href means "create at a new
// path"; the implementation chooses the path. Mirrors
// CalDAVClient.PutEvent so a configured client plugs in directly while
// tests substitute a fake.
type CalDAVEventPutter func(ctx context.Context, href string, data []byte) (string, error)

// CalDAVEventDeleter removes the VCALENDAR resource at href. The etag
// argument is forwarded as an If-Match precondition when non-empty.
// Mirrors CalDAVClient.DeleteEvent.
type CalDAVEventDeleter func(ctx context.Context, href, etag string) error

// Engine carries the dependencies the sync logic needs. The zero value is
// not useful: use NewEngine for a production engine, or construct one
// directly with stub dependencies in tests.
//
// Subsequent pieces of the sync pipeline (diff, logging) will attach
// themselves to this struct so the whole flow can be exercised without
// touching the real Calendar.app or a real CalDAV server.
type Engine struct {
	// Now returns the current time. Defaults to time.Now in NewEngine; tests
	// override it to make sync windows deterministic.
	Now func() time.Time
	// FetchEventKit fetches events from EventKit. Defaults to
	// eventkit.FetchEvents in NewEngine.
	FetchEventKit EventKitFetcher
	// FetchCalDAV fetches every event currently on the target CalDAV
	// calendar. NewEngine leaves this nil because it depends on a
	// per-deployment CalDAVClient with credentials and a target URL; the
	// caller is expected to construct a CalDAVClient and assign
	// client.FetchEvents to this field before invoking sync operations
	// that need it.
	FetchCalDAV CalDAVEventFetcher
	// PutCalDAV writes or replaces a VCALENDAR resource. NewEngine leaves
	// this nil for the same reason as FetchCalDAV: a real CalDAVClient is
	// required to PUT against a server. Tests substitute a fake.
	PutCalDAV CalDAVEventPutter
	// DeleteCalDAV removes a VCALENDAR resource. Likewise nil from
	// NewEngine; the caller wires it up.
	DeleteCalDAV CalDAVEventDeleter
	// Log receives structured log output from the engine. Defaults to
	// slog.Default in NewEngine. ToManagedMap-style helpers fall back to
	// slog.Default themselves when this is nil, so leaving it unset is
	// safe but undesirable.
	Log *slog.Logger
}

// NewEngine returns an Engine wired to time.Now, the real EventKit bridge,
// and slog.Default. FetchCalDAV must be set by the caller once a
// CalDAVClient has been constructed and pointed at the target calendar
// collection.
func NewEngine() *Engine {
	return &Engine{
		Now:           time.Now,
		FetchEventKit: eventkit.FetchEvents,
		Log:           slog.Default(),
	}
}

// SyncWindow returns the [start, end) time range the sync engine considers,
// based on cfg.DaysBack and cfg.DaysForward and the Engine's clock. The
// window is anchored at the current time rather than calendar-day
// boundaries; that matches the Python version and avoids surprises around
// timezone/DST boundaries near midnight.
func (e *Engine) SyncWindow(cfg *Config) (start, end time.Time) {
	now := e.Now()
	start = now.AddDate(0, 0, -cfg.DaysBack)
	end = now.AddDate(0, 0, cfg.DaysForward)
	return start, end
}

// FetchWorkEvents returns the events from the configured macOS work
// calendar that fall within the sync window. Returns a nil slice when the
// calendar is empty.
func (e *Engine) FetchWorkEvents(cfg *Config) ([]eventkit.Event, error) {
	if cfg == nil {
		return nil, errors.New("sync: cfg is nil")
	}
	if cfg.WorkCalendarID == "" {
		return nil, errors.New("sync: cfg.WorkCalendarID is empty")
	}
	if e.FetchEventKit == nil {
		return nil, errors.New("sync: FetchEventKit dependency is nil")
	}
	if e.Now == nil {
		return nil, errors.New("sync: Now dependency is nil")
	}

	start, end := e.SyncWindow(cfg)
	events, err := e.FetchEventKit(cfg.WorkCalendarID, start, end)
	if err != nil {
		return nil, fmt.Errorf("sync: fetch work events from %s: %w", cfg.WorkCalendarID, err)
	}
	return events, nil
}

// FetchManagedEvents pulls every event currently on the target CalDAV
// calendar via the configured CalDAVEventFetcher, parses each resource's
// X-WORK-CAL-ID metadata, and returns a map keyed by that work id so the
// diff stage can match macOS events against their CalDAV counterparts in
// O(1). A second return value lists managed events that were dropped as
// duplicates (same X-WORK-CAL-ID); callers should queue those for
// deletion to repair server-side state created by interrupted runs.
//
// Resources without an X-WORK-CAL-ID (events the user created directly in
// the target calendar) are skipped silently — work-cal-sync only manages
// the events it created. Unparseable resources log a warning and are
// likewise skipped so a single bad item can't abort the whole sync.
//
// A nil ctx is rejected eagerly to avoid the silent-pass behaviour of
// http.NewRequestWithContext when the fetcher is the real CalDAV client.
func (e *Engine) FetchManagedEvents(ctx context.Context) (map[string]ManagedEvent, []ManagedEvent, error) {
	if ctx == nil {
		return nil, nil, errors.New("sync: ctx is nil")
	}
	if e.FetchCalDAV == nil {
		return nil, nil, errors.New("sync: FetchCalDAV dependency is nil")
	}

	raws, err := e.FetchCalDAV(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("sync: fetch managed events: %w", err)
	}
	managed, dups := ToManagedMap(raws, e.Log)
	return managed, dups, nil
}

// ApplyResult records the per-action counts and error tally produced by
// Apply. It exists so callers (and the structured-logging step in task
// 7.4) can report progress without re-walking the input slices.
type ApplyResult struct {
	Created int
	Updated int
	Deleted int
	Errors  []error
}

// Apply executes the diff against the CalDAV server using the engine's
// PutCalDAV and DeleteCalDAV dependencies.
//
// Behaviour:
//   - For each event in diff.ToCreate, BuildVCalendar produces a fresh
//     VCALENDAR with a generated UID and PutCalDAV is called with an
//     empty href so the server (or the client helper) chooses a path.
//   - For each pair in diff.ToUpdate, BuildVCalendar reuses the existing
//     UID so the resource keeps its identity, and PutCalDAV is called
//     with the existing href to overwrite the same resource.
//   - For each entry in diff.ToDelete, DeleteCalDAV is called with the
//     stored href and ETag so a server-side change made between fetch and
//     apply can reject the delete via If-Match.
//
// Apply does not abort on the first error: every action is attempted, and
// the encountered errors are collected into ApplyResult.Errors so the
// caller can decide what to do with partial failures (one bad event
// shouldn't strand a hundred good ones). The counts in the result reflect
// only successful actions.
//
// A nil ctx, missing PutCalDAV (when there are creates or updates), or
// missing DeleteCalDAV (when there are deletes) is rejected eagerly.
func (e *Engine) Apply(ctx context.Context, diff DiffResult) (ApplyResult, error) {
	var res ApplyResult
	if ctx == nil {
		return res, errors.New("sync: ctx is nil")
	}
	needPut := len(diff.ToCreate) > 0 || len(diff.ToUpdate) > 0
	needDel := len(diff.ToDelete) > 0
	if needPut && e.PutCalDAV == nil {
		return res, errors.New("sync: PutCalDAV dependency is nil")
	}
	if needDel && e.DeleteCalDAV == nil {
		return res, errors.New("sync: DeleteCalDAV dependency is nil")
	}

	log := e.logger()
	totalActions := len(diff.ToCreate) + len(diff.ToUpdate) + len(diff.ToDelete)
	const progressEvery = 25
	progress := func(action string, n int) {
		if totalActions > progressEvery && n%progressEvery == 0 {
			log.Info("apply: progress",
				"action", action,
				"done", n,
				"total_actions", totalActions)
		}
	}

	for i, ev := range diff.ToCreate {
		data, err := BuildVCalendar(ev, "")
		if err != nil {
			wrapped := fmt.Errorf("sync: build create for %s: %w", ev.ExternalID, err)
			log.Error("apply: build create failed", "action", "create", "work_id", ev.ExternalID, "err", err)
			res.Errors = append(res.Errors, wrapped)
			continue
		}
		log.Debug("apply: create", "work_id", ev.ExternalID, "title", ev.Title)
		if _, err := e.PutCalDAV(ctx, "", data); err != nil {
			wrapped := fmt.Errorf("sync: create %s: %w", ev.ExternalID, err)
			log.Error("apply: create failed", "action", "create", "work_id", ev.ExternalID, "err", err)
			res.Errors = append(res.Errors, wrapped)
			continue
		}
		res.Created++
		progress("create", i+1)
	}

	for i, p := range diff.ToUpdate {
		data, err := BuildVCalendar(p.Work, p.Managed.UID)
		if err != nil {
			wrapped := fmt.Errorf("sync: build update for %s: %w", p.Work.ExternalID, err)
			log.Error("apply: build update failed", "action", "update", "work_id", p.Work.ExternalID, "href", p.Managed.Href, "err", err)
			res.Errors = append(res.Errors, wrapped)
			continue
		}
		log.Debug("apply: update", "work_id", p.Work.ExternalID, "title", p.Work.Title, "href", p.Managed.Href)
		if _, err := e.PutCalDAV(ctx, p.Managed.Href, data); err != nil {
			wrapped := fmt.Errorf("sync: update %s: %w", p.Work.ExternalID, err)
			log.Error("apply: update failed", "action", "update", "work_id", p.Work.ExternalID, "href", p.Managed.Href, "err", err)
			res.Errors = append(res.Errors, wrapped)
			continue
		}
		res.Updated++
		progress("update", i+1)
	}

	for i, m := range diff.ToDelete {
		log.Debug("apply: delete", "work_id", m.WorkID, "href", m.Href)
		if err := e.DeleteCalDAV(ctx, m.Href, m.ETag); err != nil {
			wrapped := fmt.Errorf("sync: delete %s: %w", m.WorkID, err)
			log.Error("apply: delete failed", "action", "delete", "work_id", m.WorkID, "href", m.Href, "err", err)
			res.Errors = append(res.Errors, wrapped)
			continue
		}
		res.Deleted++
		progress("delete", i+1)
	}

	return res, nil
}

// logger returns e.Log when set, falling back to slog.Default so callers
// can rely on a non-nil logger without each method having to guard.
func (e *Engine) logger() *slog.Logger {
	if e.Log != nil {
		return e.Log
	}
	return slog.Default()
}

// Sync orchestrates a full sync cycle: fetch from EventKit, fetch managed
// events from CalDAV, compute the diff, and apply the resulting actions.
// It threads e.Log through each step so an operator inspecting the
// launchd log gets a clear picture of what the run did:
//
//   - "sync starting"  with work_calendar_id, days_back, days_forward,
//     sync_window_start, sync_window_end
//   - "diff computed"  with creates, updates, deletes
//   - per-action error logs from Apply (also collected into the result)
//   - "sync complete"  with created, updated, deleted, errors
//
// Sync does not return Apply's collected errors as the top-level error;
// partial failures are surfaced through ApplyResult.Errors. A non-nil
// error from Sync indicates the run could not even produce a diff
// (missing dependency, fetch failure, nil cfg/ctx).
func (e *Engine) Sync(ctx context.Context, cfg *Config) (ApplyResult, error) {
	var zero ApplyResult
	if ctx == nil {
		return zero, errors.New("sync: ctx is nil")
	}
	if cfg == nil {
		return zero, errors.New("sync: cfg is nil")
	}

	log := e.logger()
	start, end := e.SyncWindow(cfg)
	log.Info("sync starting",
		"work_calendar_id", cfg.WorkCalendarID,
		"days_back", cfg.DaysBack,
		"days_forward", cfg.DaysForward,
		"sync_window_start", start,
		"sync_window_end", end,
	)

	work, err := e.FetchWorkEvents(cfg)
	if err != nil {
		log.Error("sync: fetch work events failed", "err", err)
		return zero, err
	}

	managed, dups, err := e.FetchManagedEvents(ctx)
	if err != nil {
		log.Error("sync: fetch managed events failed", "err", err)
		return zero, err
	}

	diff := Diff(work, managed)
	// Append duplicate managed events to the deletion queue so a sync
	// run also repairs server-side duplication (e.g. from interrupted
	// previous runs).
	if len(dups) > 0 {
		diff.ToDelete = append(diff.ToDelete, dups...)
	}
	log.Info("diff computed",
		"work_events", len(work),
		"managed_events", len(managed),
		"creates", len(diff.ToCreate),
		"updates", len(diff.ToUpdate),
		"deletes", len(diff.ToDelete),
	)

	res, err := e.Apply(ctx, diff)
	if err != nil {
		log.Error("sync: apply failed", "err", err)
		return res, err
	}

	log.Info("sync complete",
		"created", res.Created,
		"updated", res.Updated,
		"deleted", res.Deleted,
		"errors", len(res.Errors),
	)
	return res, nil
}
