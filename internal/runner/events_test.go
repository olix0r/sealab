package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

// These tests feed the Runner's event log with the changes that systemd's
// signals carry, in the order that systemd sends them for a task's unit:
// activating, active; at the end, the main process's status on the Service
// interface, then deactivating, then failed or inactive; at the unload of
// a clean exit, the removal of the unit; at a Remove, the removal of the
// slice.

const waitPath = "/" + ReadService + "/Wait"

// watched returns a Runner on a fake manager, ready as after its first
// reconcile, and its handler.
func watched(t *testing.T, size int) (*Runner, http.Handler, *fakeManager) {
	t.Helper()
	f := newFake()
	r := &Runner{Manager: f, Podman: "/usr/bin/podman", Realms: t.TempDir(), logSize: size}
	return r, service.Handler(r.Services()...), f
}

func unitOf(p string) string {
	return "sealab-realm" + strings.ReplaceAll(p, "/", "-") + serviceSuffix
}

func sliceUnitOf(p string) string {
	return "sealab-realm" + strings.ReplaceAll(p, "/", "-") + sliceSuffix
}

// runs feeds the changes of a task that starts and becomes running.
func runs(r *Runner, p string) {
	r.ev().apply(Change{Unit: unitOf(p), Active: "activating"})
	r.ev().apply(Change{Unit: unitOf(p), Active: "active"})
}

// ends feeds the changes of the end of a running task. code and status are
// ExecMainCode and ExecMainStatus.
func ends(r *Runner, p string, code, status int32, active string) {
	r.ev().apply(Change{Unit: unitOf(p), ExecCode: code, ExecStatus: status})
	r.ev().apply(Change{Unit: unitOf(p), Active: "deactivating"})
	r.ev().apply(Change{Unit: unitOf(p), Active: active})
}

// unloads feeds the removal of the task's unit and of its slice, as a Remove
// makes it.
func unloads(r *Runner, p string) {
	r.ev().apply(Change{Unit: unitOf(p), Active: "inactive"})
	r.ev().apply(Change{Unit: unitOf(p), Removed: true})
	r.ev().apply(Change{Unit: sliceUnitOf(p), Removed: true})
}

func waitAs(t *testing.T, h http.Handler, scope string, in WaitInput) WaitOutput {
	t.Helper()
	body, _ := json.Marshal(in)
	var out WaitOutput
	callAs(t, h, scope, waitPath, string(body), &out)
	return out
}

func showEvents(evs []Event) string {
	var b strings.Builder
	for _, e := range evs {
		fmt.Fprintf(&b, "{%s parent=%q label=%v %s", e.ID, e.Parent, deref(e.Label), e.State)
		if e.ExitCode != nil {
			fmt.Fprintf(&b, " exit=%d", *e.ExitCode)
		}
		if e.Reason != "" {
			fmt.Fprintf(&b, " reason=%s", e.Reason)
		}
		b.WriteString("} ")
	}
	return b.String()
}

func wantEvents(t *testing.T, got []Event, want ...Event) {
	t.Helper()
	if want == nil {
		want = []Event{}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("events\n got %s\nwant %s", showEvents(got), showEvents(want))
	}
}

func code(n int) *int { return &n }

func TestWaitGivesATasksStartAndItsEndWithItsStatus(t *testing.T) {
	r, h, _ := watched(t, 0)
	r.ev().expect(mustRealmPath(t, "/a"), label("work-a"))
	from := waitAs(t, h, "/", WaitInput{})
	runs(r, "/a")
	ends(r, "/a", cldExited, 3, "failed")
	out := waitAs(t, h, "/", WaitInput{Cursor: from.Cursor})
	wantEvents(t, out.Events,
		Event{ID: "a", Label: label("work-a"), State: "running"},
		Event{ID: "a", Label: label("work-a"), State: "failed", ExitCode: code(3), Reason: "self"})
	if out.Dropped != 0 {
		t.Fatalf("dropped %d", out.Dropped)
	}
	// The cursor of the answer is past both.
	if again := waitAs(t, h, "/", WaitInput{Cursor: out.Cursor}); len(again.Events) != 0 {
		t.Fatalf("the next call gave %s again", showEvents(again.Events))
	}
}

// A unit that exits with status 0 is unloaded about 100 ms later, so the
// status must come from the signal, and the event outlives the unit and the
// removal of the task.
func TestACleanExitIsExitedWithStatus0AndOutlivesItsUnit(t *testing.T) {
	r, h, _ := watched(t, 0)
	from := waitAs(t, h, "/", WaitInput{})
	runs(r, "/a")
	ends(r, "/a", cldExited, 0, "inactive")
	unloads(r, "/a")
	out := waitAs(t, h, "/", WaitInput{Cursor: from.Cursor})
	wantEvents(t, out.Events, Event{ID: "a", State: "running"}, Event{ID: "a", State: "exited", ExitCode: code(0), Reason: "self"},
		Event{ID: "a", State: "removed"})
}

// A kill of the main process by a signal has no exit status.
func TestAKillBySignalIsFailedWithNoStatus(t *testing.T) {
	r, h, _ := watched(t, 0)
	from := waitAs(t, h, "/", WaitInput{})
	runs(r, "/a")
	ends(r, "/a", 2, 9, "failed")
	out := waitAs(t, h, "/", WaitInput{Cursor: from.Cursor})
	wantEvents(t, out.Events, Event{ID: "a", State: "running"}, Event{ID: "a", State: "failed", Reason: "self"})
}

// A task that podman cannot start fails without ever running.
func TestATaskThatCannotStartFailsWithPodmansStatus(t *testing.T) {
	r, h, _ := watched(t, 0)
	from := waitAs(t, h, "/", WaitInput{})
	r.ev().apply(Change{Unit: unitOf("/a"), Active: "activating"})
	r.ev().apply(Change{Unit: unitOf("/a"), ExecCode: cldExited, ExecStatus: 125})
	r.ev().apply(Change{Unit: unitOf("/a"), Active: "failed"})
	out := waitAs(t, h, "/", WaitInput{Cursor: from.Cursor})
	wantEvents(t, out.Events, Event{ID: "a", State: "failed", ExitCode: code(125), Reason: "self"})
}

// A kill ends the task with status 137, as a stop does, and the removal that
// follows is one event more; the reset and the unload of the unit make none.
func TestAKillIsOneFailedEventAndTheRemovalOneMore(t *testing.T) {
	r, h, _ := watched(t, 0)
	runs(r, "/a")
	from := waitAs(t, h, "/", WaitInput{})
	ends(r, "/a", cldExited, 137, "failed")
	unloads(r, "/a")
	out := waitAs(t, h, "/", WaitInput{Cursor: from.Cursor})
	wantEvents(t, out.Events, Event{ID: "a", State: "failed", ExitCode: code(137), Reason: "self"}, Event{ID: "a", State: "removed"})
}

func TestWaitFromNowGivesNoEarlierEvent(t *testing.T) {
	r, h, _ := watched(t, 0)
	runs(r, "/a")
	out := waitAs(t, h, "/", WaitInput{})
	wantEvents(t, out.Events)
	if out.Cursor == "" || out.Dropped != 0 {
		t.Fatalf("answer %+v", out)
	}
}

func TestWaitIgnoresUnitsThatAreNotRealms(t *testing.T) {
	r, h, _ := watched(t, 0)
	from := waitAs(t, h, "/", WaitInput{})
	for _, u := range []string{"sealab-linker.service", "sealab-realm.slice", "home.mount", "sealab-realm-A.service"} {
		r.ev().apply(Change{Unit: u, Active: "activating"})
		r.ev().apply(Change{Unit: u, Active: "active"})
	}
	wantEvents(t, waitAs(t, h, "/", WaitInput{Cursor: from.Cursor}).Events)
}

func TestWaitHoldsTheCallUntilAnEventAndAnswersAtOnce(t *testing.T) {
	r, h, _ := watched(t, 0)
	from := waitAs(t, h, "/", WaitInput{})
	go func() {
		time.Sleep(100 * time.Millisecond)
		runs(r, "/a")
	}()
	start := time.Now()
	out := waitAs(t, h, "/", WaitInput{Cursor: from.Cursor, TimeoutSeconds: 10})
	if took := time.Since(start); took < 90*time.Millisecond || took > 2*time.Second {
		t.Fatalf("the answer came after %v", took)
	}
	wantEvents(t, out.Events, Event{ID: "a", State: "running"})
}

func TestWaitAnswersNoEventWhenItsTimePasses(t *testing.T) {
	_, h, _ := watched(t, 0)
	from := waitAs(t, h, "/", WaitInput{})
	start := time.Now()
	out := waitAs(t, h, "/", WaitInput{Cursor: from.Cursor, TimeoutSeconds: 1})
	if took := time.Since(start); took < time.Second || took > 3*time.Second {
		t.Fatalf("the answer came after %v, want 1 s", took)
	}
	wantEvents(t, out.Events)
	if out.Dropped != 0 || out.Cursor == "" {
		t.Fatalf("answer %+v", out)
	}
}

func TestWaitEndsWhenTheClientGoesAway(t *testing.T) {
	_, h, _ := watched(t, 0)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		req := servicetest.NewRequest("/", "POST", waitPath, `{"timeout_seconds":60}`).WithContext(ctx)
		h.ServeHTTP(&discard{header: http.Header{}}, req)
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the handler did not end when the client went away")
	}
}

type discard struct{ header http.Header }

func (d *discard) Header() http.Header         { return d.header }
func (d *discard) Write(b []byte) (int, error) { return len(b), nil }
func (d *discard) WriteHeader(int)             {}

func TestWaitAnswersHeldCallsWhenTheRunnerCloses(t *testing.T) {
	r, h, _ := watched(t, 0)
	done := make(chan WaitOutput)
	go func() { done <- waitAs(t, h, "/", WaitInput{TimeoutSeconds: 60}) }()
	time.Sleep(50 * time.Millisecond)
	r.Close()
	select {
	case out := <-done:
		wantEvents(t, out.Events)
	case <-time.After(2 * time.Second):
		t.Fatal("a held call did not answer when the Runner closed")
	}
}

func TestWaitRefusesATimeoutOutOfBounds(t *testing.T) {
	_, h, _ := watched(t, 0)
	for _, body := range []string{`{"timeout_seconds":61}`, `{"timeout_seconds":-1}`, `{"timeout_seconds":1.5}`} {
		wantCode(t, call(t, h, waitPath, body, nil), service.InvalidArgument)
	}
	call(t, h, waitPath, `{"timeout_seconds":0}`, &WaitOutput{})
}

// tree2 feeds a tree of tasks: /a (work-a), /a/c below it (sleep-c), and /b
// (work-b).
func tree2(r *Runner) {
	r.ev().expect(mustRealmPath(nil, "/a"), label("work-a"))
	r.ev().expect(mustRealmPath(nil, "/a/c"), label("sleep-c"))
	r.ev().expect(mustRealmPath(nil, "/b"), label("work-b"))
	runs(r, "/a")
	runs(r, "/b")
	runs(r, "/a/c")
}

func TestWaitSeesOnlyTheScopeAndAParentOnlyInIt(t *testing.T) {
	r, h, _ := watched(t, 0)
	fromRoot := waitAs(t, h, "/", WaitInput{})
	fromA := waitAs(t, h, "/a", WaitInput{})
	fromB := waitAs(t, h, "/b", WaitInput{})
	fromC := waitAs(t, h, "/a/c", WaitInput{})
	tree2(r)
	ends(r, "/a/c", cldExited, 4, "failed")
	unloads(r, "/a/c")

	c := []Event{
		{ID: "c", Parent: "a", Label: label("sleep-c"), State: "running"},
		{ID: "c", Parent: "a", Label: label("sleep-c"), State: "failed", ExitCode: code(4), Reason: "self"},
		{ID: "c", Parent: "a", Label: label("sleep-c"), State: "removed"},
	}
	wantEvents(t, waitAs(t, h, "/", WaitInput{Cursor: fromRoot.Cursor}).Events,
		Event{ID: "a", Label: label("work-a"), State: "running"},
		Event{ID: "b", Label: label("work-b"), State: "running"}, c[0], c[1], c[2])
	wantEvents(t, waitAs(t, h, "/a", WaitInput{Cursor: fromA.Cursor}).Events,
		Event{ID: "a", Label: label("work-a"), State: "running"}, c[0], c[1], c[2])
	wantEvents(t, waitAs(t, h, "/b", WaitInput{Cursor: fromB.Cursor}).Events,
		Event{ID: "b", Label: label("work-b"), State: "running"})
	// The task itself sees no parent above its scope.
	wantEvents(t, waitAs(t, h, "/a/c", WaitInput{Cursor: fromC.Cursor}).Events,
		Event{ID: "c", Label: label("sleep-c"), State: "running"},
		Event{ID: "c", Label: label("sleep-c"), State: "failed", ExitCode: code(4), Reason: "self"},
		Event{ID: "c", Label: label("sleep-c"), State: "removed"})
}

// A cursor says nothing about tasks outside the scope: it is sealed, and two
// cursors of one scope differ by chance alone, whether or not anything
// happened elsewhere. Neither the events nor dropped show the activity of
// another subtree, also when it overflows the log.
func TestACursorAndDroppedSayNothingOfTasksOutsideTheScope(t *testing.T) {
	r, h, _ := watched(t, 8)
	tree2(r)
	b1 := waitAs(t, h, "/b", WaitInput{})
	b2 := waitAs(t, h, "/b", WaitInput{})
	for i := range 40 {
		p := fmt.Sprintf("/a/n%d", i)
		runs(r, p)
		ends(r, p, cldExited, 1, "failed")
	}
	b3 := waitAs(t, h, "/b", WaitInput{Cursor: b1.Cursor})
	if len(b3.Events) != 0 || b3.Dropped != 0 {
		t.Fatalf("work-b after 80 events of work-a: %+v", b3)
	}
	cursors := []string{b1.Cursor, b2.Cursor, b3.Cursor}
	for i, c := range cursors {
		if len(c) != len(b1.Cursor) {
			t.Fatalf("cursor %d has %d bytes, and the first %d", i, len(c), len(b1.Cursor))
		}
		for _, d := range cursors[i+1:] {
			if c == d {
				t.Fatalf("two cursors are equal: %s", c)
			}
		}
	}
	// The same calls in a Runner where nothing happened elsewhere give the
	// same shape of answer.
	_, h2, _ := watched(t, 8)
	q := waitAs(t, h2, "/b", WaitInput{})
	q = waitAs(t, h2, "/b", WaitInput{Cursor: q.Cursor})
	if len(q.Events) != 0 || q.Dropped != 0 || len(q.Cursor) != len(b3.Cursor) {
		t.Fatalf("a quiet Runner: %+v", q)
	}
}

func TestDroppedCountsTheScopesEventsThatTheLogNoLongerHolds(t *testing.T) {
	r, h, _ := watched(t, 8)
	fromA := waitAs(t, h, "/a", WaitInput{})
	fromRoot := waitAs(t, h, "/", WaitInput{})
	runs(r, "/a")
	// 1 event of /a, then 20 of /x, then 3 of /a: the log holds the last 8.
	for i := range 10 {
		p := fmt.Sprintf("/x%d", i)
		runs(r, p)
		ends(r, p, cldExited, 0, "inactive")
	}
	for _, p := range []string{"/a/b", "/a/c", "/a/d"} {
		runs(r, p)
	}
	a := waitAs(t, h, "/a", WaitInput{Cursor: fromA.Cursor})
	if a.Dropped != 1 || len(a.Events) != 3 {
		t.Fatalf("/a: dropped %d, events %s; want 1 and 3", a.Dropped, showEvents(a.Events))
	}
	root := waitAs(t, h, "/", WaitInput{Cursor: fromRoot.Cursor})
	if root.Dropped != 16 || len(root.Events) != 8 {
		t.Fatalf("/: dropped %d, events %d; want 16 and 8", root.Dropped, len(root.Events))
	}
	// A dropped count answers at once, and only once.
	if again := waitAs(t, h, "/a", WaitInput{Cursor: a.Cursor}); again.Dropped != 0 {
		t.Fatalf("dropped %d again", again.Dropped)
	}
}

func TestAnAnswerHoldsAtMostItsBoundOfEventsAndTheCursorGoesOn(t *testing.T) {
	r, h, _ := watched(t, 2*maxAnswerEvents)
	from := waitAs(t, h, "/", WaitInput{})
	n := maxAnswerEvents + 10
	for i := range n {
		runs(r, fmt.Sprintf("/r%d", i))
	}
	first := waitAs(t, h, "/", WaitInput{Cursor: from.Cursor})
	second := waitAs(t, h, "/", WaitInput{Cursor: first.Cursor})
	if len(first.Events) != maxAnswerEvents || len(second.Events) != 10 || first.Dropped+second.Dropped != 0 {
		t.Fatalf("answers of %d and %d events, dropped %d and %d", len(first.Events), len(second.Events), first.Dropped, second.Dropped)
	}
	if second.Events[9].ID != fmt.Sprintf("r%d", n-1) {
		t.Fatalf("the last event is %s", second.Events[9].ID)
	}
}

func TestAForeignOrMalformedCursorIsInvalid(t *testing.T) {
	_, h, _ := watched(t, 0)
	a := waitAs(t, h, "/a", WaitInput{})
	// A cursor whose sealed part is changed. A change of the epoch, near
	// the start, would read as a cursor of an earlier Runner.
	flip := []byte(a.Cursor)
	if flip[40] == 'A' {
		flip[40] = 'B'
	} else {
		flip[40] = 'A'
	}
	for _, c := range []string{a.Cursor, "x", a.Cursor[:len(a.Cursor)-1], a.Cursor + "A", string(flip), "Ag" + a.Cursor[2:]} {
		body, _ := json.Marshal(WaitInput{Cursor: c})
		w := callAs(t, h, "/b", waitPath, string(body), nil)
		wantCode(t, w, service.InvalidArgument)
		if c == a.Cursor {
			// The answer for another scope's cursor is the answer for
			// a cursor that no Runner gave.
			wantSame := callAs(t, h, "/b", waitPath, `{"cursor":"x"}`, nil)
			if w.Body.String() != wantSame.Body.String() {
				t.Fatalf("a foreign cursor answers %s, and a malformed one %s", w.Body, wantSame.Body)
			}
		}
	}
	// A cursor that a part of the scope gave is foreign too.
	b := waitAs(t, h, "/a/b", WaitInput{})
	wantCode(t, callAs(t, h, "/a", waitPath, `{"cursor":"`+b.Cursor+`"}`, nil), service.InvalidArgument)
}

func TestACursorOfAnEarlierRunnerGetsDroppedAndAFreshCursorAtOnce(t *testing.T) {
	_, h1, _ := watched(t, 0)
	old := waitAs(t, h1, "/a", WaitInput{})
	r2, h2, _ := watched(t, 0)
	start := time.Now()
	out := waitAs(t, h2, "/a", WaitInput{Cursor: old.Cursor, TimeoutSeconds: 30})
	if time.Since(start) > time.Second || out.Dropped != 1 || len(out.Events) != 0 {
		t.Fatalf("answer %+v after %v", out, time.Since(start))
	}
	runs(r2, "/a")
	wantEvents(t, waitAs(t, h2, "/a", WaitInput{Cursor: out.Cursor}).Events, Event{ID: "a", State: "running"})
}

// fakeWatcher stands in for systemd's signals. Each Watch gives a new
// channel, which the test feeds and closes. Sync puts its mark behind what
// the test has fed.
type fakeWatcher struct {
	mu      sync.Mutex
	chans   chan chan Change
	watches int
	// last is the channel of the latest Watch.
	last chan Change
	// gate, when set, holds the next Watch until it closes, so that a
	// test can change the fake manager before the Runner lists it.
	gate chan struct{}
}

func newFakeWatcher() *fakeWatcher { return &fakeWatcher{chans: make(chan chan Change, 8)} }

func (w *fakeWatcher) Watch(ctx context.Context, _ func(unit string) bool) (Subscription, error) {
	ch := make(chan Change, 64)
	w.mu.Lock()
	w.watches++
	gate := w.gate
	w.gate = nil
	w.mu.Unlock()
	if gate != nil {
		<-gate
	}
	w.mu.Lock()
	w.last = ch
	w.mu.Unlock()
	w.chans <- ch
	sync := func(ctx context.Context) (err error) {
		// A test closes the channel to break the subscription; the
		// mark then has nowhere to go.
		defer func() {
			if recover() != nil {
				err = errors.New("the subscription ended")
			}
		}()
		select {
		case ch <- Change{Synced: true}:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return Subscription{Changes: ch, Sync: sync}, nil
}

// startRunner starts r as the command runner does: it watches.
func startRunner(ctx context.Context, t *testing.T, r *Runner) {
	t.Helper()
	go r.Watch(ctx)
}

func (w *fakeWatcher) next(t *testing.T) chan Change {
	t.Helper()
	select {
	case ch := <-w.chans:
		return ch
	case <-time.After(5 * time.Second):
		t.Fatal("the Runner did not subscribe")
		return nil
	}
}

func waitUntil(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("the condition did not come to hold")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Wait answers unavailable until the first listing after the subscription:
// a cursor from before it could miss an end that happened before the
// Runner subscribed. The first listing makes no event.
func TestWaitIsUnavailableUntilTheRunnerHasListedOnceAndThatListingMakesNoEvent(t *testing.T) {
	f := newFake()
	w := newFakeWatcher()
	r := &Runner{Manager: f, Realms: t.TempDir(), Watcher: w}
	h := service.Handler(r.Services()...)
	f.add("/a", "sealab task", "active")
	f.add("/b", "sealab task", "failed")
	wantCode(t, call(t, h, waitPath, `{}`, nil), service.Unavailable)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Watch(ctx)
	ch := w.next(t)
	var from WaitOutput
	waitUntil(t, func() bool { return call(t, h, waitPath, `{}`, nil).Code == http.StatusOK })
	from = waitAs(t, h, "/", WaitInput{})
	wantEvents(t, waitAs(t, h, "/", WaitInput{Cursor: from.Cursor}).Events)
	// The listing told the Runner of /a, which now ends.
	ch <- Change{Unit: unitOf("/a"), ExecCode: cldExited, ExecStatus: 2}
	ch <- Change{Unit: unitOf("/a"), Active: "failed"}
	out := waitAs(t, h, "/", WaitInput{Cursor: from.Cursor, TimeoutSeconds: 5})
	wantEvents(t, out.Events, Event{ID: "a", State: "failed", ExitCode: code(2), Reason: "self"})
}

// A unit that a Start makes is inactive until its start job runs, and
// systemd sends that state too. When the Start falls between a subscription
// and its listing, that signal waits in the subscription while the listing
// shows the unit starting, and the Runner applies it after the listing. It is
// not an end: the task that fails later is failed, and not exited with status
// 0. This holds for the first listing of a Runner and for the listing after a
// reload of systemd.
func TestTheInactiveStateOfAUnitBeforeItsStartIsNotAnEndAfterAListing(t *testing.T) {
	for _, after := range []string{"the first listing", "a reload"} {
		t.Run(after, func(t *testing.T) {
			f := newFake()
			m := &listHook{fakeManager: f}
			w := newFakeWatcher()
			r := &Runner{Manager: m, Realms: t.TempDir(), Watcher: w}
			h := service.Handler(r.Services()...)
			// starts makes the task's slice and unit as a Start does,
			// while the Runner lists, and puts the signals that systemd
			// sent of them into the subscription before the listing.
			starts := func(units []Unit) []Unit {
				ch := w.latest()
				if ch == nil {
					return units
				}
				slice := Unit{Name: sliceUnitOf("/a"), Description: "sealab task", Active: "active"}
				unit := Unit{Name: unitOf("/a"), Description: "sealab task", Active: "activating", Job: "start"}
				f.units[slice.Name], f.units[unit.Name] = slice, unit
				ch <- Change{Unit: slice.Name, Active: "active"}
				ch <- Change{Unit: unit.Name, Active: "inactive"}
				ch <- Change{Unit: unit.Name, Active: "activating"}
				m.during = nil
				return append(units, slice, unit)
			}
			yes, no := true, false
			if after == "the first listing" {
				m.set(starts)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go r.Watch(ctx)
			ch := w.next(t)
			waitUntil(t, func() bool { return call(t, h, waitPath, `{}`, nil).Code == http.StatusOK })
			if after == "a reload" {
				ch <- Change{Reloading: &yes}
				m.set(starts)
				ch <- Change{Reloading: &no}
			}
			waitUntil(t, func() bool {
				m.mu.Lock()
				defer m.mu.Unlock()
				return m.during == nil
			})
			from := waitAs(t, h, "/", WaitInput{})

			// The container fails with status 3.
			m.mu.Lock()
			f.units[unitOf("/a")] = Unit{Name: unitOf("/a"), Description: "sealab task", Active: "failed", ExitCode: code(3)}
			m.mu.Unlock()
			ch <- Change{Unit: unitOf("/a"), Active: "active"}
			ch <- Change{Unit: unitOf("/a"), ExecCode: cldExited, ExecStatus: 3}
			ch <- Change{Unit: unitOf("/a"), Active: "failed"}

			var evs []Event
			cursor := from.Cursor
			deadline := time.Now().Add(5 * time.Second)
			for !slices.ContainsFunc(evs, func(e Event) bool { return Ended(e.State) }) && time.Now().Before(deadline) {
				out := waitAs(t, h, "/", WaitInput{Cursor: cursor, TimeoutSeconds: 1})
				evs = append(evs, out.Events...)
				cursor = out.Cursor
			}
			var a Task
			callAs(t, h, "/", "/"+ReadService+"/Get", `{"id":"a"}`, &a)
			if a.State != StateFailed || a.ExitCode == nil || *a.ExitCode != 3 {
				t.Errorf("Get gives %s, want failed with exit status 3", show(a))
			}
			wantEvents(t, evs,
				Event{ID: "a", State: StateRunning},
				Event{ID: "a", State: StateFailed, ExitCode: code(3), Reason: ReasonSelf})
		})
	}
}

// After the subscription breaks, the Runner subscribes again and lists:
// what changed in between becomes an event, and what it cannot know
// becomes a count of dropped events, in the scope of the task.
func TestAfterTheSubscriptionBreaksTheRunnerListsAndReconciles(t *testing.T) {
	f := newFake()
	w := newFakeWatcher()
	r := &Runner{Manager: f, Realms: t.TempDir(), Watcher: w}
	h := service.Handler(r.Services()...)
	for _, p := range []string{"/a", "/b", "/c", "/d", "/e"} {
		f.add(p, `sealab task "`+p[1:]+`"`, "active")
	}
	f.add("/f", "sealab task", "failed")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Watch(ctx)
	ch := w.next(t)
	waitUntil(t, func() bool { return call(t, h, waitPath, `{}`, nil).Code == http.StatusOK })
	from := waitAs(t, h, "/", WaitInput{})
	fromD := waitAs(t, h, "/d", WaitInput{})
	gate := make(chan struct{})
	w.mu.Lock()
	w.gate = gate
	w.mu.Unlock()
	close(ch)

	// While no one listens: /a fails, /b exits and is unloaded, its slice
	// stays; /d is stopped and removed; /g starts; /h starts and fails. /c
	// and /e do not change, and /f stays failed.
	one := 1
	f.units[unitOf("/a")] = Unit{Name: unitOf("/a"), Description: `sealab task "a"`, Active: "failed", ExitCode: &one}
	delete(f.units, unitOf("/b"))
	delete(f.units, unitOf("/d"))
	delete(f.units, sliceUnitOf("/d"))
	f.add("/g", "sealab task", "active")
	f.add("/h", "sealab task", "failed")
	two := 2
	f.units[unitOf("/h")] = Unit{Name: unitOf("/h"), Description: "sealab task", Active: "failed", ExitCode: &two}
	close(gate)
	w.next(t)

	out := waitAs(t, h, "/", WaitInput{Cursor: from.Cursor, TimeoutSeconds: 5})
	if out.Dropped != 1 {
		t.Fatalf("dropped %d, want 1 for the unseen end of d", out.Dropped)
	}
	got := map[string]Event{}
	for _, e := range out.Events {
		got[e.ID] = e
	}
	want := map[string]Event{
		"a": {ID: "a", Label: label("a"), State: "failed", ExitCode: code(1), Reason: "self"},
		"b": {ID: "b", Label: label("b"), State: "exited", ExitCode: code(0), Reason: "self"},
		"d": {ID: "d", Label: label("d"), State: "removed"},
		"g": {ID: "g", State: "running"},
		"h": {ID: "h", State: "failed", ExitCode: code(2), Reason: "self"},
	}
	if !reflect.DeepEqual(got, want) || len(out.Events) != len(want) {
		t.Fatalf("events after the reconnect: %s", showEvents(out.Events))
	}
	if d := waitAs(t, h, "/d", WaitInput{Cursor: fromD.Cursor}); d.Dropped != 1 || len(d.Events) != 1 || d.Events[0].State != "removed" {
		t.Fatalf("the scope of d: %+v", d)
	}
	if e := waitAs(t, h, "/e", WaitInput{}); e.Dropped != 0 {
		t.Fatalf("the scope of e: %+v", e)
	}
}

func TestStartGivesTheEventsOfATaskItsLabel(t *testing.T) {
	r, h, _ := watched(t, 0)
	mkdirs(t, r.Realms, "k3v9x2ma")
	from := waitAs(t, h, "/", WaitInput{})
	call(t, h, "/"+WriteService+"/Start", `{"id":"k3v9x2ma","image":"localhost/i","label":"sleep-c"}`, &startOutput{})
	runs(r, "/k3v9x2ma")
	wantEvents(t, waitAs(t, h, "/", WaitInput{Cursor: from.Cursor}).Events, Event{ID: "k3v9x2ma", Label: label("sleep-c"), State: "running"})
}

func mustRealmPath(t *testing.T, s string) service.RealmPath {
	p, err := service.ParseRealmPath(s)
	if err != nil {
		panic(err)
	}
	return p
}

func mkdirs(t *testing.T, dir string, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if err := os.Mkdir(filepath.Join(dir, id), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

// A reload of systemd unloads every unit and loads it again, and systemd
// sends UnitRemoved for each, between its signals Reloading true and
// Reloading false. A task that runs, and a task that ended, are not removed
// by it, and make no event. A slice that a reload did not load again is gone,
// and its task makes the event removed after the reload.
func TestAReloadOfSystemdRemovesNoTask(t *testing.T) {
	f := newFake()
	w := newFakeWatcher()
	r := &Runner{Manager: f, Realms: t.TempDir(), Watcher: w}
	h := service.Handler(r.Services()...)
	f.add("/a", `sealab task "a"`, "active")
	f.add("/b", `sealab task "b"`, "")
	f.add("/c", `sealab task "c"`, "failed")
	f.add("/d", `sealab task "d"`, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Watch(ctx)
	ch := w.next(t)
	waitUntil(t, func() bool { return call(t, h, waitPath, `{}`, nil).Code == http.StatusOK })
	from := waitAs(t, h, "/", WaitInput{})
	yes, no := true, false
	ch <- Change{Reloading: &yes}
	for _, p := range []string{"/a", "/b", "/c", "/d"} {
		ch <- Change{Unit: unitOf(p), Removed: true}
		ch <- Change{Unit: sliceUnitOf(p), Removed: true}
	}
	ch <- Change{Unit: unitOf("/a"), Active: "active"}
	// The slice of /d is gone at the end of the reload.
	delete(f.units, sliceUnitOf("/d"))
	ch <- Change{Reloading: &no}
	out := waitAs(t, h, "/", WaitInput{Cursor: from.Cursor, TimeoutSeconds: 5})
	wantEvents(t, out.Events, Event{ID: "d", Label: label("d"), State: "removed"})
	for id, want := range map[string]string{"a": "running", "b": "exited", "c": "failed"} {
		var got Task
		callAs(t, h, "/", "/sealab.runner.Read/Get", `{"id":"`+id+`"}`, &got)
		if got.State != want {
			t.Errorf("after the reload, task %s is %q, want %q", id, got.State, want)
		}
	}
	wantCode(t, call(t, h, "/sealab.runner.Read/Get", `{"id":"d"}`, nil), service.NotFound)
}
