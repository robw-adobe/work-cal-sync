//go:build darwin

package sync

import (
	"context"
	"errors"
	"sort"
	"testing"
	"time"

	"github.com/djdead/work-cal-sync/pkg/eventkit"
)

// makeWork is a small helper that builds an EventKit event with the
// minimum fields the diff cares about.
func makeWork(extID string, modUnix int64) eventkit.Event {
	return eventkit.Event{
		ExternalID:   extID,
		Title:        "T " + extID,
		Start:        time.Date(2024, 5, 15, 9, 0, 0, 0, time.UTC),
		End:          time.Date(2024, 5, 15, 9, 30, 0, 0, time.UTC),
		LastModified: time.Unix(modUnix, 0),
	}
}

// makeManaged builds a ManagedEvent with the fields the diff inspects.
func makeManaged(extID string, modUnix int64) ManagedEvent {
	return ManagedEvent{
		Href:         "/cal/work/" + extID + ".ics",
		ETag:         "etag-" + extID,
		UID:          "uid-" + extID,
		WorkID:       extID,
		ModifiedUnix: modUnix,
	}
}

func TestDiff_ClassifiesCreateUpdateDelete(t *testing.T) {
	work := []eventkit.Event{
		makeWork("ek-create", 1000), // not in managed → create
		makeWork("ek-same", 2000),   // unchanged → no-op
		makeWork("ek-change", 3000), // modified differs → update
	}
	managed := map[string]ManagedEvent{
		"ek-same":   makeManaged("ek-same", 2000),
		"ek-change": makeManaged("ek-change", 2999), // older modified
		"ek-stale":  makeManaged("ek-stale", 1234),  // gone from EventKit → delete
	}

	got := Diff(work, managed)

	if len(got.ToCreate) != 1 || got.ToCreate[0].ExternalID != "ek-create" {
		t.Errorf("ToCreate = %+v, want one entry for ek-create", got.ToCreate)
	}
	if len(got.ToUpdate) != 1 ||
		got.ToUpdate[0].Work.ExternalID != "ek-change" ||
		got.ToUpdate[0].Managed.WorkID != "ek-change" {
		t.Errorf("ToUpdate = %+v, want one pair for ek-change", got.ToUpdate)
	}
	if len(got.ToDelete) != 1 || got.ToDelete[0].WorkID != "ek-stale" {
		t.Errorf("ToDelete = %+v, want one entry for ek-stale", got.ToDelete)
	}
}

func TestDiff_NoChangesProducesEmptyResult(t *testing.T) {
	work := []eventkit.Event{
		makeWork("a", 100),
		makeWork("b", 200),
	}
	managed := map[string]ManagedEvent{
		"a": makeManaged("a", 100),
		"b": makeManaged("b", 200),
	}
	got := Diff(work, managed)
	if len(got.ToCreate) != 0 || len(got.ToUpdate) != 0 || len(got.ToDelete) != 0 {
		t.Errorf("expected empty diff, got %+v", got)
	}
}

func TestDiff_AllCreatesWhenManagedEmpty(t *testing.T) {
	work := []eventkit.Event{makeWork("a", 1), makeWork("b", 2)}
	got := Diff(work, map[string]ManagedEvent{})

	if len(got.ToCreate) != 2 {
		t.Fatalf("ToCreate len = %d, want 2", len(got.ToCreate))
	}
	if len(got.ToUpdate) != 0 || len(got.ToDelete) != 0 {
		t.Errorf("expected only creates, got update=%v delete=%v", got.ToUpdate, got.ToDelete)
	}
}

func TestDiff_AllDeletesWhenWorkEmpty(t *testing.T) {
	managed := map[string]ManagedEvent{
		"a": makeManaged("a", 1),
		"b": makeManaged("b", 2),
	}
	got := Diff(nil, managed)

	if len(got.ToDelete) != 2 {
		t.Fatalf("ToDelete len = %d, want 2", len(got.ToDelete))
	}
	if len(got.ToCreate) != 0 || len(got.ToUpdate) != 0 {
		t.Errorf("expected only deletes, got create=%v update=%v", got.ToCreate, got.ToUpdate)
	}
	// Map iteration order is unspecified, so sort the deletes by WorkID
	// before asserting membership.
	ids := []string{got.ToDelete[0].WorkID, got.ToDelete[1].WorkID}
	sort.Strings(ids)
	if ids[0] != "a" || ids[1] != "b" {
		t.Errorf("ToDelete WorkIDs = %v, want [a b]", ids)
	}
}

// TestDiff_UpdateTriggeredEvenWhenServerNewer confirms the diff treats
// any divergence between EventKit's LastModified and the server-recorded
// X-WORK-CAL-MODIFIED as an update, not just "EventKit is newer". The
// macOS calendar is the source of truth, so a server-side timestamp drift
// must still be corrected on the next sync.
func TestDiff_UpdateTriggeredEvenWhenServerNewer(t *testing.T) {
	work := []eventkit.Event{makeWork("a", 100)}
	managed := map[string]ManagedEvent{
		"a": makeManaged("a", 999), // server newer than EventKit
	}
	got := Diff(work, managed)
	if len(got.ToUpdate) != 1 || got.ToUpdate[0].Work.ExternalID != "a" {
		t.Errorf("expected update for a, got %+v", got.ToUpdate)
	}
}

// TestDiff_SkipsWorkEventsWithoutExternalID makes sure events EventKit
// hands us without an external identifier are dropped instead of being
// re-created on every sync.
func TestDiff_SkipsWorkEventsWithoutExternalID(t *testing.T) {
	work := []eventkit.Event{
		{ExternalID: "", Title: "no id"},
		makeWork("a", 1),
	}
	managed := map[string]ManagedEvent{
		"a": makeManaged("a", 1),
	}
	got := Diff(work, managed)
	if len(got.ToCreate) != 0 || len(got.ToUpdate) != 0 || len(got.ToDelete) != 0 {
		t.Errorf("expected empty diff (id-less event ignored, a unchanged), got %+v", got)
	}
}

// fakePutter records each PUT call and returns canned ETags so tests can
// assert how Apply drives its dependency.
type fakePutter struct {
	calls []putCall
	err   error
}
type putCall struct {
	href string
	data []byte
}

func (f *fakePutter) Put(_ context.Context, href string, data []byte) (string, error) {
	// Copy the data slice so later test assertions aren't fooled by a
	// caller reusing the same buffer.
	cp := make([]byte, len(data))
	copy(cp, data)
	f.calls = append(f.calls, putCall{href: href, data: cp})
	if f.err != nil {
		return "", f.err
	}
	return "etag-" + href, nil
}

// fakeDeleter records each DELETE call.
type fakeDeleter struct {
	calls []deleteCall
	err   error
}
type deleteCall struct {
	href string
	etag string
}

func (f *fakeDeleter) Delete(_ context.Context, href, etag string) error {
	f.calls = append(f.calls, deleteCall{href: href, etag: etag})
	return f.err
}

func TestApply_DispatchesAllThreeKinds(t *testing.T) {
	work := []eventkit.Event{
		makeWork("ek-create", 1000),
		makeWork("ek-change", 3000),
	}
	create := work[0]
	updatePair := DiffPair{
		Work:    work[1],
		Managed: makeManaged("ek-change", 2999),
	}
	deleteMe := makeManaged("ek-stale", 1234)
	diff := DiffResult{
		ToCreate: []eventkit.Event{create},
		ToUpdate: []DiffPair{updatePair},
		ToDelete: []ManagedEvent{deleteMe},
	}

	put := &fakePutter{}
	del := &fakeDeleter{}
	e := &Engine{
		Now:          time.Now,
		PutCalDAV:    put.Put,
		DeleteCalDAV: del.Delete,
	}

	res, err := e.Apply(context.Background(), diff)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if res.Created != 1 || res.Updated != 1 || res.Deleted != 1 {
		t.Errorf("counts = create:%d update:%d delete:%d, want 1/1/1",
			res.Created, res.Updated, res.Deleted)
	}
	if len(res.Errors) != 0 {
		t.Errorf("res.Errors = %v, want empty", res.Errors)
	}

	if len(put.calls) != 2 {
		t.Fatalf("put calls = %d, want 2", len(put.calls))
	}
	// First call is the create: empty href, fresh VCALENDAR.
	if put.calls[0].href != "" {
		t.Errorf("create href = %q, want empty (server picks path)", put.calls[0].href)
	}
	// Second call is the update: targets the existing managed href and
	// reuses the managed UID so the resource keeps its identity.
	if put.calls[1].href != updatePair.Managed.Href {
		t.Errorf("update href = %q, want %q", put.calls[1].href, updatePair.Managed.Href)
	}
	gotID, _, gotUID, perr := ParseVCalendar(put.calls[1].data)
	if perr != nil {
		t.Fatalf("ParseVCalendar(update payload): %v", perr)
	}
	if gotID != "ek-change" {
		t.Errorf("update X-WORK-CAL-ID = %q, want ek-change", gotID)
	}
	if gotUID != updatePair.Managed.UID {
		t.Errorf("update UID = %q, want %q (reuse managed UID)", gotUID, updatePair.Managed.UID)
	}

	if len(del.calls) != 1 {
		t.Fatalf("delete calls = %d, want 1", len(del.calls))
	}
	if del.calls[0].href != deleteMe.Href || del.calls[0].etag != deleteMe.ETag {
		t.Errorf("delete call = %+v, want href=%q etag=%q",
			del.calls[0], deleteMe.Href, deleteMe.ETag)
	}
}

func TestApply_EmptyDiffNoCalls(t *testing.T) {
	put := &fakePutter{}
	del := &fakeDeleter{}
	// PutCalDAV/DeleteCalDAV deliberately left nil to confirm Apply
	// doesn't demand them when there's nothing to do.
	e := &Engine{Now: time.Now}

	res, err := e.Apply(context.Background(), DiffResult{})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if res.Created != 0 || res.Updated != 0 || res.Deleted != 0 || len(res.Errors) != 0 {
		t.Errorf("expected zero result, got %+v", res)
	}
	if len(put.calls) != 0 || len(del.calls) != 0 {
		t.Errorf("unexpected calls: put=%v del=%v", put.calls, del.calls)
	}
}

// TestApply_CollectsErrorsAndContinues confirms a failing put or delete
// doesn't strand the rest of the diff. Each successful action still
// increments its counter; failures land in res.Errors.
func TestApply_CollectsErrorsAndContinues(t *testing.T) {
	work := []eventkit.Event{
		makeWork("ek-1", 100),
		makeWork("ek-2", 200),
	}
	diff := DiffResult{
		ToCreate: []eventkit.Event{work[0], work[1]},
		ToDelete: []ManagedEvent{
			makeManaged("ek-d1", 1),
			makeManaged("ek-d2", 2),
		},
	}

	putErr := errors.New("server boom")
	delErr := errors.New("server splat")

	// Put fails on the first call, succeeds on the second.
	putCount := 0
	putFn := func(_ context.Context, href string, data []byte) (string, error) {
		putCount++
		if putCount == 1 {
			return "", putErr
		}
		return "etag", nil
	}
	// Delete fails on the second call, succeeds on the first.
	delCount := 0
	delFn := func(_ context.Context, href, etag string) error {
		delCount++
		if delCount == 2 {
			return delErr
		}
		return nil
	}

	e := &Engine{Now: time.Now, PutCalDAV: putFn, DeleteCalDAV: delFn}
	res, err := e.Apply(context.Background(), diff)
	if err != nil {
		t.Fatalf("Apply returned err = %v, want nil (errors are collected, not returned)", err)
	}
	if res.Created != 1 {
		t.Errorf("Created = %d, want 1 (one of two creates succeeded)", res.Created)
	}
	if res.Deleted != 1 {
		t.Errorf("Deleted = %d, want 1 (one of two deletes succeeded)", res.Deleted)
	}
	if len(res.Errors) != 2 {
		t.Fatalf("len(Errors) = %d, want 2", len(res.Errors))
	}
	// Confirm the wrapped errors include the underlying server failures.
	if !errors.Is(res.Errors[0], putErr) {
		t.Errorf("Errors[0] = %v, want chain to include %v", res.Errors[0], putErr)
	}
	if !errors.Is(res.Errors[1], delErr) {
		t.Errorf("Errors[1] = %v, want chain to include %v", res.Errors[1], delErr)
	}
}

func TestApply_RejectsBadInputs(t *testing.T) {
	put := func(_ context.Context, _ string, _ []byte) (string, error) { return "", nil }
	del := func(_ context.Context, _, _ string) error { return nil }

	cases := []struct {
		name string
		eng  *Engine
		ctx  context.Context
		diff DiffResult
	}{
		{
			name: "nil ctx",
			eng:  &Engine{PutCalDAV: put, DeleteCalDAV: del},
			ctx:  nil,
			diff: DiffResult{ToCreate: []eventkit.Event{makeWork("a", 1)}},
		},
		{
			name: "missing PutCalDAV with creates",
			eng:  &Engine{DeleteCalDAV: del},
			ctx:  context.Background(),
			diff: DiffResult{ToCreate: []eventkit.Event{makeWork("a", 1)}},
		},
		{
			name: "missing PutCalDAV with updates",
			eng:  &Engine{DeleteCalDAV: del},
			ctx:  context.Background(),
			diff: DiffResult{ToUpdate: []DiffPair{{Work: makeWork("a", 2), Managed: makeManaged("a", 1)}}},
		},
		{
			name: "missing DeleteCalDAV with deletes",
			eng:  &Engine{PutCalDAV: put},
			ctx:  context.Background(),
			diff: DiffResult{ToDelete: []ManagedEvent{makeManaged("a", 1)}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.eng.Apply(tc.ctx, tc.diff); err == nil {
				t.Error("expected error, got nil")
			}
		})
	}
}

// TestDiff_ZeroLastModifiedRoundTrips covers the regression where
// EventKit events with no recorded LastModified (e.g. older Exchange
// events Outlook never re-touched) showed up as "modified" on every
// run forever.
//
// The bug: BuildVCalendar serialises the zero time as "0" in the
// X-WORK-CAL-MODIFIED property, so the parsed managed event has
// ModifiedUnix == 0. But time.Time{}.Unix() returns the year-1
// negative epoch (-62135596800), so the original Diff comparison
// `ev.LastModified.Unix() != me.ModifiedUnix` was -62135596800 != 0,
// always truthy, always queueing an update. Diff now normalises both
// sides through modifiedUnix(), which maps the zero time to 0.
func TestDiff_ZeroLastModifiedRoundTrips(t *testing.T) {
	work := []eventkit.Event{
		{
			ExternalID:   "ek-no-modified",
			Title:        "Old event with no modified date",
			LastModified: time.Time{},
		},
	}
	managed := map[string]ManagedEvent{
		"ek-no-modified": {
			Href:         "/cal/work/x.ics",
			UID:          "uid-x",
			WorkID:       "ek-no-modified",
			ModifiedUnix: 0, // matches what BuildVCalendar persists
		},
	}
	got := Diff(work, managed)
	if len(got.ToUpdate) != 0 {
		t.Errorf("expected no updates for round-tripped zero LastModified, got %d: %+v",
			len(got.ToUpdate), got.ToUpdate)
	}
	if len(got.ToCreate) != 0 || len(got.ToDelete) != 0 {
		t.Errorf("expected empty diff, got %+v", got)
	}
}
