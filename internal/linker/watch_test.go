package linker

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/service"
)

// watching turns on the Linker's watch of the Runner, with a short hold.
func watching(c *Config) {
	c.noWatch = false
	c.waitHold = 1
	c.watchPause = 10 * time.Millisecond
}

func exists(dir, id string) bool {
	_, err := os.Lstat(filepath.Join(dir, id))
	return err == nil
}

// waitClosed waits until the realm id is closed.
func waitClosed(t *testing.T, dir, id string) {
	t.Helper()
	waitFor(t, func() bool { return !exists(dir, id) })
	wantClosed(t, dir, id)
}

// holding waits until the Linker holds a Wait with a cursor, which is after
// its first listing.
func holding(t *testing.T, fr *fakeRunner) {
	t.Helper()
	waitFor(t, func() bool {
		return slices.ContainsFunc(fr.callLog(), func(c string) bool { return strings.HasPrefix(c, "Wait / ") && !strings.HasSuffix(c, " 0") })
	})
}

func TestTheLinkerEndsATaskWhenTheRunnerReportsItsEnd(t *testing.T) {
	fr := newFakeRunner()
	var log lockedBuffer
	l, dir := newTestLinker(t, fr, func(c *Config) { watching(c); logTo(&log)(c) })
	root := rootCaller(l)
	ended := startTask(t, root, "")
	running := startTask(t, root, "")
	holding(t, fr)
	fr.emit(runner.Event{ID: running, State: "running"})
	start := time.Now()
	endRun(fr, ended, "failed", ptr(3))
	fr.emit(runner.Event{ID: ended, State: "failed", ExitCode: ptr(3), Reason: "self"})
	waitClosed(t, dir, ended)
	if took := time.Since(start); took > time.Second {
		t.Fatalf("the task ended %v after the event", took)
	}
	wantOpen(t, dir, running)
	lines := linesOf(t, &log, "task ended", ended)
	if len(lines) != 1 || lines[0]["state"] != "failed" || lines[0]["exit_code"] != float64(3) || lines[0]["reason"] != "the task failed" {
		t.Fatalf("the lines of the end: %v", lines)
	}
}

// The Linker takes a cursor before it lists, so that no end between the list
// and the first held Wait is lost; then it holds Wait, and asks the Runner
// nothing else while nothing happens.
func TestTheLinkerTakesACursorThenListsThenHoldsWait(t *testing.T) {
	fr := newFakeRunner()
	newTestLinker(t, fr, watching)
	holding(t, fr)
	time.Sleep(1500 * time.Millisecond)
	calls := fr.callLog()
	// The first List is the restore's.
	if len(calls) < 4 || !slices.Equal(calls[:4], []string{"List /", "Wait / 0", "List /", "Wait / 1"}) {
		t.Fatalf("calls %q", calls)
	}
	for _, c := range calls[4:] {
		if c != "Wait / 1" {
			t.Fatalf("a quiet Linker called %q: %q", c, calls)
		}
	}
}

func TestDroppedEventsMakeTheLinkerListAndReconcile(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, watching)
	gone := startTask(t, rootCaller(l), "")
	failed := startTask(t, rootCaller(l), "")
	kept := startTask(t, rootCaller(l), "")
	holding(t, fr)
	fr.forget(gone)
	endRun(fr, failed, "failed", ptr(137))
	fr.mu.Lock()
	lists := fr.lists
	fr.mu.Unlock()
	fr.drop()
	waitClosed(t, dir, gone)
	waitClosed(t, dir, failed)
	wantOpen(t, dir, kept)
	fr.mu.Lock()
	defer fr.mu.Unlock()
	if fr.lists != lists+1 {
		t.Fatalf("the Linker listed %d times after the drop, want once", fr.lists-lists)
	}
}

// While the Runner cannot be reached nothing ends; when it answers again, the
// Linker lists and ends what ended meanwhile.
func TestTheLinkerListsWhenTheRunnerAnswersAgain(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, watching)
	a := startTask(t, rootCaller(l), "")
	b := startTask(t, rootCaller(l), "")
	holding(t, fr)
	fr.failWaits(service.Errorf(service.Unavailable, "the Runner cannot be reached"))
	endRun(fr, a, "exited", ptr(0))
	n := fr.waitCount()
	waitFor(t, func() bool { return fr.waitCount() > n+2 })
	wantOpen(t, dir, a)
	fr.failWaits(nil)
	waitClosed(t, dir, a)
	wantOpen(t, dir, b)
}

// A cursor that the Runner refuses, as after a defect, makes the Linker start
// from now, and list.
func TestARefusedCursorMakesTheLinkerStartAgainAndList(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, watching)
	a := startTask(t, rootCaller(l), "")
	holding(t, fr)
	fr.failWaits(service.Errorf(service.InvalidArgument, "the cursor is not one that Wait gave"))
	fr.forget(a)
	n := fr.waitCount()
	waitFor(t, func() bool { return fr.waitCount() > n })
	fr.failWaits(nil)
	waitClosed(t, dir, a)
}

// A task can end before the Runner's Start returns to the Linker, and so
// before the task enters the Linker's realms. The task still ends.
func TestATaskThatEndsBeforeItsSpawnReturnsEnds(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, watching)
	holding(t, fr)
	newNamed(t, rootCaller(l), `{"name":"a"}`)
	var id string
	fr.mu.Lock()
	defer fr.mu.Unlock()
	fr.onStart = func(in runner.StartInput) error {
		id = in.ID
		fr.emit(runner.Event{ID: in.ID, State: "failed", ExitCode: ptr(125)})
		// The event reaches the Linker before Start returns.
		waitFor(t, func() bool {
			l.mu.Lock()
			defer l.mu.Unlock()
			_, ok := l.early[in.ID]
			return ok
		})
		return nil
	}
	fr.mu.Unlock()
	got := spawnIn(t, rootCaller(l), `{"realm":"a","image":"img"}`)
	fr.mu.Lock()
	if got != id {
		t.Fatalf("Spawn returned %s, and the Runner saw %s", got, id)
	}
	waitClosed(t, dir, id)
	l.mu.Lock()
	ended := l.realms[id] != nil && l.realms[id].ended
	l.mu.Unlock()
	if !ended {
		t.Fatal("the task did not end")
	}
}

func TestAnEventOfATaskThatIsNoOnesChangesNothing(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, watching)
	a := startTask(t, rootCaller(l), "")
	holding(t, fr)
	fr.emit(runner.Event{ID: "zzzzzzzz", State: "failed"})
	fr.emit(runner.Event{ID: a, State: "running"})
	time.Sleep(100 * time.Millisecond)
	wantOpen(t, dir, a)
	if got := fr.stopped(); len(got) != 0 {
		t.Fatalf("stops %v", got)
	}
}

func TestCloseEndsAHeldWait(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, func(c *Config) { watching(c); c.waitHold = 60 })
	holding(t, fr)
	start := time.Now()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("Close took %v with a Wait held", took)
	}
}

func TestTheHoldIsTheLongestThatTheRunnerAllows(t *testing.T) {
	if waitHold != runner.MaxWaitSeconds {
		t.Fatalf("the Linker holds Wait for %d s, and the Runner allows %d", waitHold, runner.MaxWaitSeconds)
	}
}
