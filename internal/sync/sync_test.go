//go:build darwin

package sync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/djdead/work-cal-sync/pkg/eventkit"
)

// fixedNow returns a clock function that always reports t. Used to make
// the sync window deterministic in tests.
func fixedNow(t time.Time) func() time.Time {
	return func() time.Time { return t }
}

func TestSyncWindow_BoundsRelativeToNow(t *testing.T) {
	now := time.Date(2024, 5, 15, 12, 30, 45, 0, time.UTC)
	e := &Engine{Now: fixedNow(now)}

	cfg := &Config{DaysBack: 7, DaysForward: 30}
	start, end := e.SyncWindow(cfg)

	wantStart := now.AddDate(0, 0, -7)
	wantEnd := now.AddDate(0, 0, 30)

	if !start.Equal(wantStart) {
		t.Errorf("start = %v, want %v", start, wantStart)
	}
	if !end.Equal(wantEnd) {
		t.Errorf("end = %v, want %v", end, wantEnd)
	}
}

func TestSyncWindow_ZeroDaysProducesPointWindow(t *testing.T) {
	// DaysBack=0 and DaysForward=0 is degenerate but valid; both bounds
	// should equal "now". Confirm we don't accidentally shift them.
	now := time.Date(2024, 5, 15, 12, 0, 0, 0, time.UTC)
	e := &Engine{Now: fixedNow(now)}

	start, end := e.SyncWindow(&Config{})
	if !start.Equal(now) || !end.Equal(now) {
		t.Errorf("got [%v, %v), want both %v for zero days", start, end, now)
	}
}

func TestFetchWorkEvents_PassesWindowAndID(t *testing.T) {
	now := time.Date(2024, 5, 15, 9, 0, 0, 0, time.UTC)
	cfg := &Config{
		WorkCalendarID: "cal-id-xyz",
		DaysBack:       2,
		DaysForward:    5,
	}

	want := []eventkit.Event{
		{ExternalID: "evt-1", Title: "Standup"},
		{ExternalID: "evt-2", Title: "Design review"},
	}

	var gotID string
	var gotStart, gotEnd time.Time
	fetcher := func(id string, start, end time.Time) ([]eventkit.Event, error) {
		gotID = id
		gotStart = start
		gotEnd = end
		return want, nil
	}

	e := &Engine{Now: fixedNow(now), FetchEventKit: fetcher}
	got, err := e.FetchWorkEvents(cfg)
	if err != nil {
		t.Fatalf("FetchWorkEvents error: %v", err)
	}

	if gotID != cfg.WorkCalendarID {
		t.Errorf("calendar id = %q, want %q", gotID, cfg.WorkCalendarID)
	}
	if !gotStart.Equal(now.AddDate(0, 0, -2)) {
		t.Errorf("start = %v, want %v", gotStart, now.AddDate(0, 0, -2))
	}
	if !gotEnd.Equal(now.AddDate(0, 0, 5)) {
		t.Errorf("end = %v, want %v", gotEnd, now.AddDate(0, 0, 5))
	}
	if len(got) != len(want) {
		t.Fatalf("got %d events, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("event[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestFetchWorkEvents_PropagatesFetcherError(t *testing.T) {
	wantErr := errors.New("permission denied")
	e := &Engine{
		Now: fixedNow(time.Now()),
		FetchEventKit: func(string, time.Time, time.Time) ([]eventkit.Event, error) {
			return nil, wantErr
		},
	}
	cfg := &Config{WorkCalendarID: "cal-id", DaysBack: 1, DaysForward: 1}

	_, err := e.FetchWorkEvents(cfg)
	if err == nil {
		t.Fatal("FetchWorkEvents() returned nil error, want wrapped fetcher error")
	}
	if !errors.Is(err, wantErr) {
		t.Errorf("err = %v, want chain to include %v", err, wantErr)
	}
}

func TestFetchWorkEvents_NilSliceWhenEmpty(t *testing.T) {
	e := &Engine{
		Now: fixedNow(time.Now()),
		FetchEventKit: func(string, time.Time, time.Time) ([]eventkit.Event, error) {
			return nil, nil
		},
	}
	cfg := &Config{WorkCalendarID: "cal-id", DaysBack: 1, DaysForward: 1}

	got, err := e.FetchWorkEvents(cfg)
	if err != nil {
		t.Fatalf("FetchWorkEvents error: %v", err)
	}
	if got != nil {
		t.Errorf("got %v, want nil slice", got)
	}
}

func TestFetchWorkEvents_RejectsBadInputs(t *testing.T) {
	good := &Engine{
		Now: time.Now,
		FetchEventKit: func(string, time.Time, time.Time) ([]eventkit.Event, error) {
			return nil, nil
		},
	}

	cases := []struct {
		name string
		eng  *Engine
		cfg  *Config
	}{
		{
			name: "nil cfg",
			eng:  good,
			cfg:  nil,
		},
		{
			name: "empty calendar id",
			eng:  good,
			cfg:  &Config{WorkCalendarID: "", DaysBack: 1, DaysForward: 1},
		},
		{
			name: "nil fetcher",
			eng:  &Engine{Now: time.Now, FetchEventKit: nil},
			cfg:  &Config{WorkCalendarID: "cal-id"},
		},
		{
			name: "nil clock",
			eng: &Engine{Now: nil, FetchEventKit: func(string, time.Time, time.Time) ([]eventkit.Event, error) {
				return nil, nil
			}},
			cfg: &Config{WorkCalendarID: "cal-id"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.eng.FetchWorkEvents(tc.cfg); err == nil {
				t.Error("expected error, got nil")
			}
		})
	}
}

func TestNewEngine_WiresDefaults(t *testing.T) {
	e := NewEngine()
	if e.Now == nil {
		t.Error("NewEngine().Now is nil")
	}
	if e.FetchEventKit == nil {
		t.Error("NewEngine().FetchEventKit is nil")
	}
	if e.Log == nil {
		t.Error("NewEngine().Log is nil")
	}
	// FetchCalDAV/PutCalDAV/DeleteCalDAV are intentionally left nil —
	// see the field docs on Engine.
	if e.FetchCalDAV != nil {
		t.Error("NewEngine().FetchCalDAV should be nil; caller wires the CalDAV client")
	}
	if e.PutCalDAV != nil {
		t.Error("NewEngine().PutCalDAV should be nil; caller wires the CalDAV client")
	}
	if e.DeleteCalDAV != nil {
		t.Error("NewEngine().DeleteCalDAV should be nil; caller wires the CalDAV client")
	}
	// Sanity check: clock returns something close to time.Now.
	delta := time.Since(e.Now())
	if delta < 0 {
		delta = -delta
	}
	if delta > time.Second {
		t.Errorf("NewEngine().Now drifted from time.Now by %v", delta)
	}
}

// fakeCalDAVFetcher returns a CalDAVEventFetcher that records the context
// it was called with and returns the canned events/err. Useful for
// asserting that FetchManagedEvents threads its arguments correctly.
func fakeCalDAVFetcher(events []RawEvent, err error, ctxOut *context.Context) CalDAVEventFetcher {
	return func(ctx context.Context) ([]RawEvent, error) {
		if ctxOut != nil {
			*ctxOut = ctx
		}
		return events, err
	}
}

func TestFetchManagedEvents_TypicalCase(t *testing.T) {
	mod := time.Date(2024, 5, 15, 10, 0, 0, 0, time.UTC)
	specs := []struct {
		extID, uid, href, etag string
	}{
		{"ek-1", "uid-1", "/cal/work/1.ics", "etag-1"},
		{"ek-2", "uid-2", "/cal/work/2.ics", "etag-2"},
	}
	raws := make([]RawEvent, 0, len(specs))
	for _, s := range specs {
		data, err := BuildVCalendar(eventkit.Event{
			ExternalID:   s.extID,
			Title:        "T " + s.extID,
			Start:        time.Date(2024, 5, 15, 9, 0, 0, 0, time.UTC),
			End:          time.Date(2024, 5, 15, 9, 30, 0, 0, time.UTC),
			LastModified: mod,
		}, s.uid)
		if err != nil {
			t.Fatalf("BuildVCalendar: %v", err)
		}
		raws = append(raws, RawEvent{Href: s.href, Data: data, ETag: s.etag})
	}

	var gotCtx context.Context
	e := &Engine{
		Now:         time.Now,
		FetchCalDAV: fakeCalDAVFetcher(raws, nil, &gotCtx),
	}

	ctx := context.Background()
	got, _, err := e.FetchManagedEvents(ctx)
	if err != nil {
		t.Fatalf("FetchManagedEvents error: %v", err)
	}
	if gotCtx != ctx {
		t.Errorf("fetcher received different ctx than passed in")
	}
	if len(got) != len(specs) {
		t.Fatalf("len(map) = %d, want %d", len(got), len(specs))
	}
	for _, s := range specs {
		me, ok := got[s.extID]
		if !ok {
			t.Errorf("missing key %q", s.extID)
			continue
		}
		if me.Href != s.href || me.ETag != s.etag || me.UID != s.uid || me.WorkID != s.extID {
			t.Errorf("entry for %s = %+v, want href=%q etag=%q uid=%q workID=%q",
				s.extID, me, s.href, s.etag, s.uid, s.extID)
		}
		if me.ModifiedUnix != mod.Unix() {
			t.Errorf("%s: ModifiedUnix = %d, want %d", s.extID, me.ModifiedUnix, mod.Unix())
		}
	}
}

func TestFetchManagedEvents_SkipsEventsWithoutWorkID(t *testing.T) {
	const foreign = "BEGIN:VCALENDAR\r\n" +
		"VERSION:2.0\r\n" +
		"PRODID:-//someone-else//EN\r\n" +
		"BEGIN:VEVENT\r\n" +
		"UID:not-ours\r\n" +
		"DTSTAMP:20240515T120000Z\r\n" +
		"SUMMARY:User-created event\r\n" +
		"END:VEVENT\r\n" +
		"END:VCALENDAR\r\n"

	managedData, err := BuildVCalendar(eventkit.Event{
		ExternalID: "ek-managed",
		Title:      "Managed",
		Start:      time.Date(2024, 5, 15, 9, 0, 0, 0, time.UTC),
		End:        time.Date(2024, 5, 15, 9, 30, 0, 0, time.UTC),
	}, "uid-managed")
	if err != nil {
		t.Fatalf("BuildVCalendar: %v", err)
	}

	raws := []RawEvent{
		{Href: "/cal/work/foreign.ics", Data: []byte(foreign), ETag: "etag-f"},
		{Href: "/cal/work/managed.ics", Data: managedData, ETag: "etag-m"},
	}

	e := &Engine{
		Now:         time.Now,
		FetchCalDAV: fakeCalDAVFetcher(raws, nil, nil),
		Log:         discardLogger(),
	}

	got, _, err := e.FetchManagedEvents(context.Background())
	if err != nil {
		t.Fatalf("FetchManagedEvents error: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("len(map) = %d, want 1 (foreign event must be skipped)", len(got))
	}
	if _, ok := got["ek-managed"]; !ok {
		t.Errorf("expected key ek-managed in map, got %v", got)
	}
}

func TestFetchManagedEvents_PropagatesFetcherError(t *testing.T) {
	wantErr := errors.New("connection refused")
	e := &Engine{
		Now:         time.Now,
		FetchCalDAV: fakeCalDAVFetcher(nil, wantErr, nil),
	}

	got, _, err := e.FetchManagedEvents(context.Background())
	if err == nil {
		t.Fatal("FetchManagedEvents returned nil error, want wrapped fetcher error")
	}
	if !errors.Is(err, wantErr) {
		t.Errorf("err = %v, want chain to include %v", err, wantErr)
	}
	if got != nil {
		t.Errorf("got map %v, want nil on error", got)
	}
}

// TestFetchManagedEvents_BadEventDataLogged confirms unparseable bytes do
// not abort the whole fetch: the engine logs a warning and continues.
// Aborting on a single corrupt resource would let one bad event on the
// server permanently break sync.
func TestFetchManagedEvents_BadEventDataLogged(t *testing.T) {
	good, err := BuildVCalendar(eventkit.Event{
		ExternalID: "ek-good",
		Title:      "Good",
		Start:      time.Date(2024, 5, 15, 9, 0, 0, 0, time.UTC),
		End:        time.Date(2024, 5, 15, 9, 30, 0, 0, time.UTC),
	}, "uid-good")
	if err != nil {
		t.Fatalf("BuildVCalendar: %v", err)
	}

	raws := []RawEvent{
		{Href: "/cal/work/garbage.ics", Data: []byte("not a calendar"), ETag: "etag-g"},
		{Href: "/cal/work/good.ics", Data: good, ETag: "etag-good"},
	}

	var logBuf bytes.Buffer
	e := &Engine{
		Now:         time.Now,
		FetchCalDAV: fakeCalDAVFetcher(raws, nil, nil),
		Log:         slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn})),
	}

	got, _, err := e.FetchManagedEvents(context.Background())
	if err != nil {
		t.Fatalf("FetchManagedEvents error: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("len(map) = %d, want 1 (only the good event)", len(got))
	}
	if _, ok := got["ek-good"]; !ok {
		t.Errorf("expected key ek-good in map, got %v", got)
	}
	if !strings.Contains(logBuf.String(), "skipping unparseable CalDAV event") {
		t.Errorf("expected warning about unparseable event, got:\n%s", logBuf.String())
	}
}

func TestFetchManagedEvents_EmptyCalendar(t *testing.T) {
	e := &Engine{
		Now:         time.Now,
		FetchCalDAV: fakeCalDAVFetcher(nil, nil, nil),
		Log:         discardLogger(),
	}

	got, _, err := e.FetchManagedEvents(context.Background())
	if err != nil {
		t.Fatalf("FetchManagedEvents error: %v", err)
	}
	if got == nil {
		t.Fatal("FetchManagedEvents returned nil map, want empty non-nil map")
	}
	if len(got) != 0 {
		t.Errorf("len(map) = %d, want 0", len(got))
	}
}

func TestFetchManagedEvents_RejectsBadInputs(t *testing.T) {
	cases := []struct {
		name string
		eng  *Engine
		ctx  context.Context
	}{
		{
			name: "nil ctx",
			eng:  &Engine{FetchCalDAV: fakeCalDAVFetcher(nil, nil, nil)},
			ctx:  nil,
		},
		{
			name: "nil fetcher",
			eng:  &Engine{FetchCalDAV: nil},
			ctx:  context.Background(),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := tc.eng.FetchManagedEvents(tc.ctx); err == nil {
				t.Error("expected error, got nil")
			}
		})
	}
}

// jsonLogger returns a slog.Logger that writes JSON records to buf so
// tests can decode each line and assert on individual keys/values.
func jsonLogger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// parseLogLines splits buf into JSON records keyed by the log message.
// When two records share a message the later one wins; that's fine for
// these tests because each message we care about appears exactly once.
func parseLogLines(t *testing.T, buf *bytes.Buffer) map[string]map[string]any {
	t.Helper()
	out := make(map[string]map[string]any)
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("parse log line %q: %v", line, err)
		}
		msg, _ := rec["msg"].(string)
		out[msg] = rec
	}
	return out
}

func TestApply_LogsPerActionErrors(t *testing.T) {
	diff := DiffResult{
		ToCreate: []eventkit.Event{makeWork("ek-create", 1)},
		ToUpdate: []DiffPair{{
			Work:    makeWork("ek-update", 2),
			Managed: makeManaged("ek-update", 1),
		}},
		ToDelete: []ManagedEvent{makeManaged("ek-delete", 1)},
	}

	putErr := errors.New("put kaboom")
	delErr := errors.New("del kaboom")
	putFn := func(_ context.Context, href string, _ []byte) (string, error) {
		return "", putErr
	}
	delFn := func(_ context.Context, _, _ string) error {
		return delErr
	}

	var buf bytes.Buffer
	e := &Engine{
		Now:          time.Now,
		PutCalDAV:    putFn,
		DeleteCalDAV: delFn,
		Log:          jsonLogger(&buf),
	}

	res, err := e.Apply(context.Background(), diff)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(res.Errors) != 3 {
		t.Fatalf("len(res.Errors) = %d, want 3", len(res.Errors))
	}

	// Walk every JSON line and tally action errors. We can't key by msg
	// because three records share "apply: ... failed" prefixes with
	// different actions.
	var creates, updates, deletes int
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("parse log line %q: %v", line, err)
		}
		// The Apply loop now also emits DEBUG records for each
		// per-event "apply: create / update / delete" attempt. We're
		// only counting failures here, so skip non-ERROR lines.
		if rec["level"] != "ERROR" {
			continue
		}
		switch rec["action"] {
		case "create":
			creates++
			if rec["work_id"] != "ek-create" {
				t.Errorf("create log work_id = %v, want ek-create", rec["work_id"])
			}
		case "update":
			updates++
			if rec["work_id"] != "ek-update" {
				t.Errorf("update log work_id = %v, want ek-update", rec["work_id"])
			}
		case "delete":
			deletes++
			if rec["work_id"] != "ek-delete" {
				t.Errorf("delete log work_id = %v, want ek-delete", rec["work_id"])
			}
		default:
			t.Errorf("unexpected action %v in log line: %s", rec["action"], line)
		}
	}
	if creates != 1 || updates != 1 || deletes != 1 {
		t.Errorf("per-action error counts = create:%d update:%d delete:%d, want 1/1/1",
			creates, updates, deletes)
	}
}

func TestSync_LogsStartDiffAndCompletionWithCounts(t *testing.T) {
	now := time.Date(2024, 5, 15, 12, 0, 0, 0, time.UTC)
	cfg := &Config{
		WorkCalendarID: "cal-xyz",
		DaysBack:       3,
		DaysForward:    7,
	}

	// One create (no managed counterpart), one update (modified
	// differs), one delete (managed without a work counterpart).
	work := []eventkit.Event{
		makeWork("ek-create", 1000),
		makeWork("ek-update", 3000),
	}
	managedRaw := func(extID string, modUnix int64) RawEvent {
		data, err := BuildVCalendar(eventkit.Event{
			ExternalID:   extID,
			Title:        "T " + extID,
			Start:        now,
			End:          now.Add(30 * time.Minute),
			LastModified: time.Unix(modUnix, 0),
		}, "uid-"+extID)
		if err != nil {
			t.Fatalf("BuildVCalendar: %v", err)
		}
		return RawEvent{Href: "/cal/" + extID + ".ics", Data: data, ETag: "etag-" + extID}
	}
	managed := []RawEvent{
		managedRaw("ek-update", 2999), // older modified -> update
		managedRaw("ek-delete", 1234), // not in work -> delete
	}

	put := &fakePutter{}
	del := &fakeDeleter{}

	var buf bytes.Buffer
	e := &Engine{
		Now: fixedNow(now),
		FetchEventKit: func(id string, _, _ time.Time) ([]eventkit.Event, error) {
			if id != cfg.WorkCalendarID {
				t.Errorf("FetchEventKit called with id %q, want %q", id, cfg.WorkCalendarID)
			}
			return work, nil
		},
		FetchCalDAV:  fakeCalDAVFetcher(managed, nil, nil),
		PutCalDAV:    put.Put,
		DeleteCalDAV: del.Delete,
		Log:          jsonLogger(&buf),
	}

	res, err := e.Sync(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if res.Created != 1 || res.Updated != 1 || res.Deleted != 1 {
		t.Errorf("counts = create:%d update:%d delete:%d, want 1/1/1",
			res.Created, res.Updated, res.Deleted)
	}
	if len(res.Errors) != 0 {
		t.Errorf("res.Errors = %v, want empty", res.Errors)
	}

	logs := parseLogLines(t, &buf)

	startRec, ok := logs["sync starting"]
	if !ok {
		t.Fatalf("missing 'sync starting' log; got: %v", logs)
	}
	if startRec["work_calendar_id"] != cfg.WorkCalendarID {
		t.Errorf("sync starting work_calendar_id = %v, want %v",
			startRec["work_calendar_id"], cfg.WorkCalendarID)
	}
	// JSON numbers decode as float64.
	if got, want := startRec["days_back"], float64(cfg.DaysBack); got != want {
		t.Errorf("sync starting days_back = %v, want %v", got, want)
	}
	if got, want := startRec["days_forward"], float64(cfg.DaysForward); got != want {
		t.Errorf("sync starting days_forward = %v, want %v", got, want)
	}
	if startRec["sync_window_start"] == nil || startRec["sync_window_end"] == nil {
		t.Errorf("sync starting missing window bounds; got %+v", startRec)
	}

	diffRec, ok := logs["diff computed"]
	if !ok {
		t.Fatalf("missing 'diff computed' log; got: %v", logs)
	}
	if got, want := diffRec["creates"], float64(1); got != want {
		t.Errorf("diff computed creates = %v, want %v", got, want)
	}
	if got, want := diffRec["updates"], float64(1); got != want {
		t.Errorf("diff computed updates = %v, want %v", got, want)
	}
	if got, want := diffRec["deletes"], float64(1); got != want {
		t.Errorf("diff computed deletes = %v, want %v", got, want)
	}

	doneRec, ok := logs["sync complete"]
	if !ok {
		t.Fatalf("missing 'sync complete' log; got: %v", logs)
	}
	if got, want := doneRec["created"], float64(1); got != want {
		t.Errorf("sync complete created = %v, want %v", got, want)
	}
	if got, want := doneRec["updated"], float64(1); got != want {
		t.Errorf("sync complete updated = %v, want %v", got, want)
	}
	if got, want := doneRec["deleted"], float64(1); got != want {
		t.Errorf("sync complete deleted = %v, want %v", got, want)
	}
	if got, want := doneRec["errors"], float64(0); got != want {
		t.Errorf("sync complete errors = %v, want %v", got, want)
	}
}

func TestSync_PropagatesFetchErrors(t *testing.T) {
	cfg := &Config{WorkCalendarID: "cal-xyz", DaysBack: 1, DaysForward: 1}

	t.Run("work fetch fails", func(t *testing.T) {
		fetchErr := errors.New("eventkit boom")
		e := &Engine{
			Now: time.Now,
			FetchEventKit: func(string, time.Time, time.Time) ([]eventkit.Event, error) {
				return nil, fetchErr
			},
			FetchCalDAV: fakeCalDAVFetcher(nil, nil, nil),
			Log:         discardLogger(),
		}
		_, err := e.Sync(context.Background(), cfg)
		if !errors.Is(err, fetchErr) {
			t.Errorf("err = %v, want chain to include %v", err, fetchErr)
		}
	})

	t.Run("managed fetch fails", func(t *testing.T) {
		fetchErr := errors.New("caldav boom")
		e := &Engine{
			Now: time.Now,
			FetchEventKit: func(string, time.Time, time.Time) ([]eventkit.Event, error) {
				return nil, nil
			},
			FetchCalDAV: fakeCalDAVFetcher(nil, fetchErr, nil),
			Log:         discardLogger(),
		}
		_, err := e.Sync(context.Background(), cfg)
		if !errors.Is(err, fetchErr) {
			t.Errorf("err = %v, want chain to include %v", err, fetchErr)
		}
	})
}

func TestSync_RejectsBadInputs(t *testing.T) {
	e := &Engine{
		Now: time.Now,
		FetchEventKit: func(string, time.Time, time.Time) ([]eventkit.Event, error) {
			return nil, nil
		},
		FetchCalDAV: fakeCalDAVFetcher(nil, nil, nil),
		Log:         discardLogger(),
	}
	if _, err := e.Sync(nil, &Config{WorkCalendarID: "x"}); err == nil {
		t.Error("nil ctx: expected error, got nil")
	}
	if _, err := e.Sync(context.Background(), nil); err == nil {
		t.Error("nil cfg: expected error, got nil")
	}
}
