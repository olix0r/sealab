package linker

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// quickRetries makes the pause between two tries of a stop short.
func quickRetries(c *Config) {
	c.retryFirst = 10 * time.Millisecond
	c.retryMax = 40 * time.Millisecond
}

func readRecordMap(t *testing.T, l *Linker, id string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(recordFile(l, id))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	bareRecord(t, m)
	return m
}

func setStopErr(fr *fakeRunner, err error) {
	fr.mu.Lock()
	fr.stopErr = err
	fr.mu.Unlock()
}

var errDown = service.Errorf(service.Unavailable, "the Runner cannot be reached")

// chain makes, for the host, the realm "chain" that holds the system's
// services, runs a task in it, and has that task make the realm "below" and
// run a task in it. It returns the four ids, top first.
func chain(t *testing.T, l *Linker, dir string) []string {
	t.Helper()
	root := rootCaller(l)
	x := newNamed(t, root, `{"name":"chain","bind":`+spawning+`}`)
	tk := spawnIn(t, root, `{"realm":"chain","image":"img"}`)
	inside := socketCaller(socketOf(dir, tk))
	y := newBelow(t, inside, `{"name":"below"}`)
	u := spawnIn(t, inside, `{"realm":"below","image":"img"}`)
	return []string{x, tk, y, u}
}

func removeOf(t *testing.T, c caller, realm string) answer {
	t.Helper()
	return mustCall(t, c, "POST", realmSvc+"/Remove", `{"realm":"`+realm+`"}`)
}

func TestARemovalIsOneStopAndOneRemoveOfTheRealm(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	ids := chain(t, l, dir)
	sibling := startTask(t, rootCaller(l), "")
	if out := callOK(t, rootCaller(l), realmSvc+"/Remove", `{"realm":"chain"}`); out["tasks_stopped"] != float64(2) || out["realms"] != float64(2) || out["done"] != true {
		t.Fatalf("Remove answered %v", out)
	}
	if got := fr.stopped(); !slices.Equal(got, []string{ids[0]}) {
		t.Fatalf("the Runner was asked to stop %v, want [%s] alone", got, ids[0])
	}
	if got := fr.removed(); !slices.Equal(got, []string{ids[0]}) {
		t.Fatalf("the Runner was asked to remove %v, want [%s] alone", got, ids[0])
	}
	for _, id := range ids {
		wantClosed(t, dir, id)
	}
	wantOpen(t, dir, sibling)
	if got := entries(t, l.state); !sameSet(got, []string{sibling + ".json", realmOfTask(t, l, sibling) + ".json"}) {
		t.Fatalf("the state directory holds %v", got)
	}
}

func TestAReconcileRemovesARealmThatTheRunnerDoesNotMakeAgainWithOneRemoval(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	ids := chain(t, l, dir)
	fr.lose(ids[0])
	l.reconcile(t.Context())
	l.cascade.Wait()
	for _, id := range ids {
		wantClosed(t, dir, id)
	}
	if got := fr.stopped(); !slices.Equal(got, []string{ids[0]}) {
		t.Fatalf("the Runner was asked to stop %v, want [%s] alone", got, ids[0])
	}
	if es := entries(t, l.state); len(es) != 0 {
		t.Fatalf("the state directory holds %v", es)
	}
}

// A removal whose stop fails leaves the intent in the record and everything
// closed, and the Linker tries again until the Runner answers.
func TestAFailedRemovalIsRecordedAndTriedAgain(t *testing.T) {
	fr := newFakeRunner()
	var log lockedBuffer
	l, dir := newTestLinker(t, fr, func(c *Config) {
		quickRetries(c)
		logTo(&log)(c)
	})
	ids := chain(t, l, dir)
	setStopErr(fr, errDown)
	if out := callOK(t, rootCaller(l), realmSvc+"/Remove", `{"realm":"chain"}`); out["done"] != false {
		t.Fatalf("Remove answered %v", out)
	}
	for _, id := range ids {
		wantClosed(t, dir, id)
	}
	if m := readRecordMap(t, l, ids[0]); m["closing"] != true {
		t.Fatalf("the record of %s is %v, want the intent to close", ids[0], m)
	}
	// The records below stay until the removal lands.
	var want []string
	for _, id := range ids {
		want = append(want, id+".json")
	}
	if got := entries(t, l.state); !sameSet(got, want) {
		t.Fatalf("the state directory holds %v", got)
	}
	// The realm is gone for its maker, and its name is free.
	wantCodeOf(t, removeOf(t, rootCaller(l), ids[0]), http.StatusNotFound, service.NotFound)
	waitFor(t, func() bool { return len(fr.stopped()) >= 4 })
	if n := len(logLines(t, &log, "the Runner did not remove what goes; the Linker tries again")); n < 3 {
		t.Fatalf("%d lines of a failed try, want at least 3", n)
	}
	setStopErr(fr, nil)
	waitFor(t, func() bool { return len(entries(t, l.state)) == 0 })
	for _, id := range fr.stopped() {
		if id != ids[0] {
			t.Fatalf("the Runner was asked to stop %v; every try is a stop of %s", fr.stopped(), ids[0])
		}
	}
	if lines := logLines(t, &log, "removed in the Runner"); len(lines) != 1 || lines[0]["realm"] != ids[0] {
		t.Fatalf("removed lines: %v", lines)
	}
}

// A stop that the Runner answers with not_found has landed: the task is gone.
func TestARemovalThatFindsNothingLands(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, quickRetries)
	a := startTask(t, rootCaller(l), "")
	realm := realmOfTask(t, l, a)
	fr.forget(realm)
	fr.forget(a)
	if out := callOK(t, rootCaller(l), realmSvc+"/Remove", `{"realm":"`+realm+`"}`); out["done"] != true {
		t.Fatalf("Remove answered %v", out)
	}
	wantClosed(t, dir, a)
	if es := entries(t, l.state); len(es) != 0 {
		t.Fatalf("the state directory holds %v", es)
	}
}

func TestThePauseBetweenTriesGrowsToItsBound(t *testing.T) {
	var got []time.Duration
	p := time.Second
	for range 8 {
		got = append(got, p)
		p = nextPause(p, 30*time.Second)
	}
	want := []time.Duration{1, 2, 4, 8, 16, 30, 30, 30}
	for i := range want {
		want[i] *= time.Second
	}
	if !slices.Equal(got, want) {
		t.Fatalf("pauses %v, want %v", got, want)
	}
}

// A record with the intent to remove is never served again, also after a
// restart, and the next Linker finishes the removal.
func TestARestartFinishesAPendingRemoval(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, quickRetries)
	ids := chain(t, l1, dir)
	sibling := startTask(t, rootCaller(l1), "")
	setStopErr(fr, errDown)
	if out := callOK(t, rootCaller(l1), realmSvc+"/Remove", `{"realm":"chain"}`); out["done"] != false {
		t.Fatalf("Remove answered %v", out)
	}
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}

	var log lockedBuffer
	l2 := relink(t, fr, l1, func(c *Config) {
		quickRetries(c)
		logTo(&log)(c)
	})
	for _, id := range ids {
		wantClosed(t, dir, id)
	}
	wantOpen(t, dir, sibling)
	if lines := logLines(t, &log, "task restored"); len(lines) != 1 || lines[0]["realm"] != sibling {
		t.Fatalf("task restored lines: %v", lines)
	}
	if lines := logLines(t, &log, "removal resumed"); len(lines) != 1 || lines[0]["realm"] != ids[0] {
		t.Fatalf("removal resumed lines: %v", lines)
	}
	wantCodeOf(t, removeOf(t, rootCaller(l2), "chain"), http.StatusNotFound, service.NotFound)
	n := len(fr.stopped())
	waitFor(t, func() bool { return len(fr.stopped()) > n+1 })
	setStopErr(fr, nil)
	waitFor(t, func() bool {
		return sameSet(entries(t, l2.state), []string{sibling + ".json", realmOfTask(t, l2, sibling) + ".json"})
	})
	for _, id := range fr.stopped() {
		if id != ids[0] {
			t.Fatalf("the Runner was asked to stop %v; every try is a stop of %s", fr.stopped(), ids[0])
		}
	}
}

// A Run in a realm that is being removed is refused, and the Runner never
// sees it.
func TestARunThatArrivesWhileItsRealmGoesIsRefused(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, quickRetries)
	x := newNamed(t, rootCaller(l), `{"name":"x"}`)
	l.mu.Lock()
	c := l.realms[x]
	l.mu.Unlock()

	// The Runner holds the stop of x, so x stays closing.
	stopping, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	fr.mu.Lock()
	fr.beforeStop = func(string) {
		once.Do(func() { close(stopping) })
		<-release
	}
	fr.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		removeOf(t, rootCaller(l), "x")
	}()
	<-stopping
	n := len(fr.started())
	cc := &child{id: newID(), parent: c, rec: record{ID: "t"}, held: c.held, served: make(chan struct{})}
	cc.dir = filepath.Join(l.dir, cc.id)
	if _, err := l.launch(context.Background(), nil, cc, nil, func(context.Context) error { return nil }); err == nil {
		t.Fatal("a Run below a realm that goes succeeded")
	} else if e, ok := err.(*service.Error); !ok || e.Code != service.Unavailable {
		t.Fatalf("a Run below a realm that goes: %v", err)
	}
	if got := len(fr.started()); got != n {
		t.Fatalf("the Runner got %d starts, want %d", got, n)
	}
	if es := entries(t, dir); len(es) != 0 {
		t.Fatalf("the realm directory holds %v", es)
	}
	close(release)
	<-done
}

// A Spawn that was in flight when its realm went is removed when it lands, with
// the intent in its record first.
func TestASpawnInFlightWhenItsRealmGoesIsRemovedWhenItLands(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, quickRetries)
	x := newNamed(t, rootCaller(l), `{"name":"x"}`)
	entered, release := make(chan struct{}), make(chan struct{})
	fr.mu.Lock()
	fr.onStart = func(runner.StartInput) error {
		close(entered)
		<-release
		return nil
	}
	fr.mu.Unlock()
	done := make(chan answer)
	go func() {
		r, _ := rootCaller(l)("POST", taskSvc+"/Spawn", `{"realm":"x","image":"img","label":"late"}`)
		done <- r
	}()
	<-entered
	inner := fr.started()[0].ID
	if out := callOK(t, rootCaller(l), realmSvc+"/Remove", `{"realm":"x"}`); out["realms"] != float64(1) {
		t.Fatalf("Remove answered %v", out)
	}
	// The record of the task in flight stays: its task may yet start.
	if got := entries(t, l.state); !slices.Equal(got, []string{inner + ".json"}) {
		t.Fatalf("the state directory holds %v", got)
	}
	var sawIntent bool
	fr.mu.Lock()
	fr.beforeStop = func(id string) {
		if id == inner {
			data, _ := os.ReadFile(recordFile(l, inner))
			var m map[string]any
			json.Unmarshal(data, &m)
			sawIntent = m["closing"] == true
		}
	}
	fr.mu.Unlock()
	close(release)
	wantCodeOf(t, <-done, http.StatusServiceUnavailable, service.Unavailable)
	waitFor(t, func() bool { return slices.Contains(fr.stopped(), inner) })
	waitFor(t, func() bool { return len(entries(t, l.state)) == 0 })
	wantClosed(t, dir, inner)
	wantClosed(t, dir, x)
	if !sawIntent {
		t.Fatal("the record held no intent to close when the Runner was asked to stop the task")
	}
}

// The sockets of every task below a realm that goes close before the
// Runner's stop begins.
func TestEveryTaskBelowARealmThatGoesClosesBeforeTheStop(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	ids := chain(t, l, dir)
	var reachable []string
	fr.mu.Lock()
	fr.beforeStop = func(string) {
		for _, id := range ids {
			if conn, err := net.Dial("unix", socketOf(dir, id)); err == nil {
				conn.Close()
				reachable = append(reachable, id)
			}
		}
	}
	fr.mu.Unlock()
	callOK(t, rootCaller(l), realmSvc+"/Remove", `{"realm":"chain"}`)
	if len(reachable) != 0 {
		t.Fatalf("the sockets of %v still accepted connections when the Runner began the stop", reachable)
	}
}

// At its start the Linker removes each task that the Runner lists and that has
// no record, top-most first.
func TestATaskWithNoRecordIsRemovedAtStart(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, nil)
	kept := startTask(t, rootCaller(l1), "")
	keptRealm := realmOfTask(t, l1, kept)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	// Two tasks that no record names: x, and y below it.
	fr.set("x0000000", runAnswer{run: runner.Task{ID: "x0000000", Label: ptr("stray"), State: "running"}})
	fr.set("y0000000", runAnswer{run: runner.Task{ID: "y0000000", Parent: "x0000000", State: "running"}})
	fr.set("a0000000", runAnswer{run: runner.Task{ID: "a0000000", State: "exited"}})
	fr.mu.Lock()
	fr.paths["x0000000"] = mustPath("/x0000000")
	fr.paths["y0000000"] = mustPath("/x0000000/y0000000")
	fr.mu.Unlock()

	// A task with no record that a direct call to the Runner started has a
	// realm directory, which the Runner needs.
	if err := os.Mkdir(filepath.Join(dir, "x0000000"), 0o711); err != nil {
		t.Fatal(err)
	}
	var log lockedBuffer
	l2 := relink(t, fr, l1, logTo(&log))
	waitFor(t, func() bool { return len(logLines(t, &log, "removed what no record names")) >= 2 })
	l2.cascade.Wait()
	stopped := fr.stopped()
	if !slices.Contains(stopped, "x0000000") || !slices.Contains(stopped, "a0000000") || slices.Contains(stopped, kept) {
		t.Fatalf("the Runner was asked to stop %v", stopped)
	}
	if i := slices.Index(stopped, "y0000000"); i >= 0 && slices.Index(stopped, "x0000000") > i {
		t.Fatalf("the stops came in the order %v; the top-most comes first", stopped)
	}
	for _, line := range logLines(t, &log, "removed what no record names") {
		if line["realm"] == "x0000000" && line["label"] != "stray" {
			t.Fatalf("the line of x has the label %v", line["label"])
		}
	}
	wantOpen(t, dir, kept)
	if got := entries(t, dir); !sameSet(got, []string{kept, keptRealm}) {
		t.Fatalf("the realm directory holds %v", got)
	}
	if listed(fr, "x0000000") || listed(fr, "y0000000") || !listed(fr, kept) {
		t.Fatalf("the Runner holds %v", fr.callLog())
	}
}

// The search for tasks with no record waits for the Runner, and the root
// realm is served meanwhile.
func TestTheSearchForTasksWithNoRecordWaitsForTheRunner(t *testing.T) {
	fr := newFakeRunner()
	fr.listErr = errDown
	fr.set("x0000000", runAnswer{run: runner.Task{ID: "x0000000", State: "running"}})
	var log lockedBuffer
	l, _ := newTestLinker(t, fr, func(c *Config) {
		quickRetries(c)
		logTo(&log)(c)
	})
	if a := mustCall(t, rootCaller(l), "GET", "/", ""); a.status != http.StatusOK {
		t.Fatalf("GET / answered %d", a.status)
	}
	waitFor(t, func() bool {
		fr.mu.Lock()
		defer fr.mu.Unlock()
		return fr.lists >= 3
	})
	fr.mu.Lock()
	fr.listErr = nil
	fr.mu.Unlock()
	waitFor(t, func() bool { return slices.Equal(fr.stopped(), []string{"x0000000"}) })
}

// refusing is a store that refuses each operation that ops names, while on is
// set.
type refusing struct {
	on  atomic.Bool
	ops []string
}

var errFull = errors.New("no space left on device")

func (r *refusing) fault(op, id string) error {
	if r.on.Load() && slices.Contains(r.ops, op) {
		return errFull
	}
	return nil
}

func (r *refusing) config(c *Config) { c.storeFault = r.fault }

// A removal that cannot write its intent is not begun, and its record stays:
// the Remove fails with internal, and the realm stays with its task, which the
// Linker serves until the Runner says that it ended. So does a Stop of a task
// whose end cannot be written. A Remove after the store writes again removes
// the realm. TestAStopThatCannotBeRecordedStopsInTheRunner holds what the
// Runner is asked.
func TestARemovalOrAStopThatCannotBeRecordedFails(t *testing.T) {
	fr := newFakeRunner()
	store := &refusing{ops: []string{"write"}}
	l, dir := newTestLinker(t, fr, store.config)
	root := rootCaller(l)
	n := newNamed(t, root, `{"name":"n"}`)
	tk := spawnIn(t, root, `{"realm":"n","image":"img"}`)
	store.on.Store(true)
	wantCodeOf(t, removeOf(t, root, "n"), http.StatusInternalServerError, service.Internal)
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Stop", `{"task":"`+tk+`"}`), http.StatusInternalServerError, service.Internal)
	if rec := readRecordMap(t, l, n); rec["closing"] != nil {
		t.Fatalf("the record of %s is %v", n, rec)
	}
	wantOpen(t, dir, tk)
	store.on.Store(false)
	spawnIn(t, root, `{"realm":"n","image":"img"}`)
	callOK(t, root, realmSvc+"/Remove", `{"realm":"n"}`)
	wantClosed(t, dir, tk)
}

// A record is written once its rename lands. A sync of the state directory
// that fails after it does not refuse the Remove: the record in place holds
// the intent, and the next Linker would finish the removal, so this one
// finishes it now.
func TestARemovalWhoseIntentIsInPlaceGoesOn(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	n := newNamed(t, root, `{"name":"n"}`)
	tk := spawnIn(t, root, `{"realm":"n","image":"img"}`)
	// With no read, os.Open of the directory fails, and its sync with it;
	// a temporary file and a rename in it pass.
	if err := os.Chmod(l.state, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(l.state, 0o700) })
	a := removeOf(t, root, "n")
	if _, err := os.Stat(recordFile(l, n)); err == nil && readRecordMap(t, l, n)["closing"] == true && a.status != http.StatusOK {
		t.Fatalf("the Remove answered %d %s, and the record of %s holds the intent", a.status, a.body, n)
	}
	wantCodeOf(t, a, http.StatusOK, "")
	wantClosed(t, dir, tk)
}

// A realm that is being removed counts toward the cap on live realms and
// tasks until its stop lands: a removal that waits out a grace period frees no
// place, so a maker cannot hold more tasks than the cap by removing realms and
// making new ones.
func TestARealmThatGoesCountsTowardTheCapUntilItsStopLands(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, func(c *Config) { c.MaxRealms = 3 })
	root := rootCaller(l)
	n := newNamed(t, root, `{"name":"n"}`)
	spawnIn(t, root, `{"realm":"n","image":"img"}`)
	spawnIn(t, root, `{"realm":"n","image":"img"}`)
	stopping := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	t.Cleanup(free)
	fr.mu.Lock()
	fr.beforeStop = func(id string) {
		if id == n {
			close(stopping)
			<-release
		}
	}
	fr.mu.Unlock()
	done := make(chan answer)
	go func() { done <- removeOf(t, root, "n") }()
	<-stopping
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"m"}`), http.StatusServiceUnavailable, service.Unavailable)
	free()
	if a := <-done; a.status != http.StatusOK {
		t.Fatalf("Remove answered %d %s", a.status, a.body)
	}
	newNamed(t, root, `{"name":"m"}`)
	spawnIn(t, root, `{"realm":"m","image":"img"}`)
	spawnIn(t, root, `{"realm":"m","image":"img"}`)
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"m","image":"img"}`), http.StatusServiceUnavailable, service.Unavailable)
}

// A task whose stop has not landed counts toward the cap until it lands, and
// a task that ended does not.
func TestATaskThatStopsCountsTowardTheCapUntilItsStopLandsAndAnEndedOneDoesNot(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, func(c *Config) {
		c.MaxRealms = 2
		quickRetries(c)
	})
	root := rootCaller(l)
	newNamed(t, root, `{"name":"n"}`)
	tk := spawnIn(t, root, `{"realm":"n","image":"img"}`)
	fr.mu.Lock()
	fr.notDone = true
	fr.mu.Unlock()
	if out := callOK(t, root, taskSvc+"/Stop", `{"task":"`+tk+`"}`); out["done"] != false {
		t.Fatalf("Stop answered %v", out)
	}
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"n","image":"img"}`), http.StatusServiceUnavailable, service.Unavailable)
	fr.mu.Lock()
	fr.notDone = false
	fr.mu.Unlock()
	waitFor(t, func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.liveCountLocked(nil) == 1
	})
	spawnIn(t, root, `{"realm":"n","image":"img"}`)
}

// A removal that a restore resumes counts toward the cap until its stop lands.
func TestARemovalThatARestoreResumesCountsTowardTheCap(t *testing.T) {
	fr := newFakeRunner()
	l1, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l1)
	x := newNamed(t, root, `{"name":"x"}`)
	spawnIn(t, root, `{"realm":"x","image":"img"}`)
	setNotDone(fr, true)
	if out := callOK(t, root, realmSvc+"/Remove", `{"realm":"x"}`); out["done"] != false {
		t.Fatalf("the Remove answered %v", out)
	}
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	setNotDone(fr, false)
	release := make(chan struct{})
	fr.mu.Lock()
	fr.beforeStop = func(id string) {
		if id == x {
			<-release
		}
	}
	fr.mu.Unlock()
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	l2 := relink(t, fr, l1, func(c *Config) { c.MaxRealms = 2 })
	t.Cleanup(free)
	wantCodeOf(t, mustCall(t, rootCaller(l2), "POST", realmSvc+"/New", `{"name":"y"}`), http.StatusServiceUnavailable, service.Unavailable)
	free()
	l2.cascade.Wait()
	newNamed(t, rootCaller(l2), `{"name":"y"}`)
	newNamed(t, rootCaller(l2), `{"name":"z"}`)
}

func setNotDone(fr *fakeRunner, notDone bool) {
	fr.mu.Lock()
	fr.notDone = notDone
	fr.mu.Unlock()
}

// A task whose stop has not landed, in a realm whose removal has not landed,
// counts once toward the cap: the realm and the task are two of three, and a
// third fits.
func TestATaskWhoseStopAndRemovalHaveNotLandedCountsOnce(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, func(c *Config) {
		quickRetries(c)
		c.MaxRealms = 3
	})
	root := rootCaller(l)
	id := startTask(t, root, "")
	setNotDone(fr, true)
	if out := callOK(t, root, taskSvc+"/Stop", `{"task":"`+id+`"}`); out["done"] != false {
		t.Fatalf("Stop answered %v", out)
	}
	if a := removeTasksRealm(t, l, root, id); a.status != http.StatusOK || !strings.Contains(string(a.body), `"done":false`) {
		t.Fatalf("Remove answered %d %s", a.status, a.body)
	}
	newNamed(t, root, `{"name":"third"}`)
}

// A task that is held, because its record and the Runner differ on its
// parent, is not stopped by its id: the Runner's task may be another's. A stop
// that began before the hold and has not landed stops trying.
func TestAStopThatHasNotLandedStopsTryingWhenItsTaskIsHeld(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, quickRetries)
	root := rootCaller(l)
	id := startTask(t, root, "")
	setNotDone(fr, true)
	if out := callOK(t, root, taskSvc+"/Stop", `{"task":"`+id+`"}`); out["done"] != false {
		t.Fatalf("Stop answered %v", out)
	}
	setParent(fr, id, "zzzzzzzz")
	if err := l.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	stopsOf := func() int { return strings.Count(strings.Join(fr.stopped(), " "), id) }
	before := stopsOf()
	time.Sleep(300 * time.Millisecond)
	// One try may have been in flight at the hold.
	if after := stopsOf(); after > before+1 {
		t.Fatalf("the Runner received %d Stops of the held task %s after the hold", after-before, id)
	}
}

// A removal that the Linker begins itself and whose intent cannot be written
// removes the record, and the record of each child below with it. A Linker
// that starts before the Runner's removal landed then holds no record of a
// child whose parent has none: it stops what the Runner still lists, and holds
// nothing.
func TestAClosingThatCannotBeRecordedLeavesNoRecordBelow(t *testing.T) {
	fr := newFakeRunner()
	store := &refusing{ops: []string{"write"}}
	l, _ := newTestLinker(t, fr, store.config)
	root := rootCaller(l)
	n := newNamed(t, root, `{"name":"n"}`)
	tk := spawnIn(t, root, `{"realm":"n","image":"img"}`)
	// The Runner's removal does not land while this Linker runs.
	fr.mu.Lock()
	fr.stopErr = service.Errorf(service.Unavailable, "the Runner is away")
	fr.mu.Unlock()
	l.mu.Lock()
	c := l.realms[n]
	l.mu.Unlock()
	store.on.Store(true)
	l.closeLater(c, "the test removes it")
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{n, tk} {
		if _, err := os.Stat(recordFile(l, id)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the record of %s stays: %v", id, err)
		}
	}
	fr.mu.Lock()
	fr.stopErr = nil
	fr.mu.Unlock()
	var log lockedBuffer
	relink(t, fr, l, logTo(&log))
	if held := logLines(t, &log, "held: the Linker serves it and what is below it no more, and stops and removes nothing of them; their records stay"); len(held) != 0 {
		t.Errorf("the next Linker holds %v", held)
	}
	waitFor(t, func() bool { return slices.Contains(fr.stopped(), n) })
}

// A state directory with no record, of a realm or of the root, is no order to
// remove what the Runner holds: the directory can be another one than that of
// the Linker before. The start removes nothing and names what it found, also
// when the Runner answers only later.
func TestAStartWithNoRecordRemovesNothingThatTheRunnerHolds(t *testing.T) {
	const msg = "the state directory holds no record, and the Runner holds realms or tasks: the start removes none of them"
	for name, down := range map[string]bool{"the Runner answers": false, "the Runner answers later": true} {
		fr := newFakeRunner()
		if down {
			fr.listErr = errDown
		}
		fr.set("x0000000", runAnswer{run: runner.Task{ID: "x0000000", State: runner.StateOpen}})
		fr.set("y0000000", runAnswer{run: runner.Task{ID: "y0000000", Parent: "x0000000", State: "running"}})
		state := filepath.Join(shortDir(t), "state")
		if err := os.Mkdir(state, 0o700); err != nil {
			t.Fatal(err)
		}
		// With a file in it, newLinkerAt writes no record of the root.
		if err := os.WriteFile(filepath.Join(state, "note"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		var log lockedBuffer
		l, err := newLinkerAt(t, fr, shortDir(t), state, func(c *Config) {
			quickRetries(c)
			logTo(&log)(c)
		})
		if err != nil {
			t.Fatal(err)
		}
		if down {
			waitFor(t, func() bool {
				fr.mu.Lock()
				defer fr.mu.Unlock()
				return fr.lists >= 2
			})
			fr.mu.Lock()
			fr.listErr = nil
			fr.mu.Unlock()
		}
		waitFor(t, func() bool { return len(logLines(t, &log, msg)) == 1 })
		l.cascade.Wait()
		if lines := logLines(t, &log, msg); !reflect.DeepEqual(lines[0]["found"], []any{"/x0000000", "/x0000000/y0000000"}) {
			t.Errorf("%s: the line names %v", name, lines[0]["found"])
		}
		for _, call := range fr.callLog() {
			if strings.HasPrefix(call, "Stop ") || strings.HasPrefix(call, "Remove ") {
				t.Errorf("%s: the Runner was asked: %s", name, call)
			}
		}
	}
}

// A Stop of a task and a Remove of a realm whose record cannot be written, as
// on a full disk, stop the tasks in the Runner all the same, and say that the
// record failed. They change no record and nothing that the Linker holds: each
// task ends as one that ended by itself, when the Runner says so. The realm
// stays, with the volumes that it owns.
func TestAStopThatCannotBeRecordedStopsInTheRunner(t *testing.T) {
	fr := newFakeRunner()
	store := &refusing{ops: []string{"write", "remove"}}
	l, _ := newTestLinker(t, fr, store.config)
	root := rootCaller(l)
	n := newNamed(t, root, `{"name":"n"}`)
	tk := spawnIn(t, root, `{"realm":"n","image":"img"}`)
	other := spawnIn(t, root, `{"realm":"n","image":"img"}`)
	before := readRecordMap(t, l, n)
	store.on.Store(true)

	a := mustCall(t, root, "POST", taskSvc+"/Stop", `{"task":"`+tk+`"}`)
	wantCodeOf(t, a, http.StatusInternalServerError, service.Internal)
	wantSays(t, messageOf(a), "task "+tk+" is stopped", "cannot record")
	if got := fr.stopped(); !slices.Equal(got, []string{tk}) {
		t.Fatalf("after the Stop, the Runner was asked to stop %v, want %v", got, []string{tk})
	}
	a = removeOf(t, root, "n")
	wantCodeOf(t, a, http.StatusInternalServerError, service.Internal)
	wantSays(t, messageOf(a), "each task of realm n is stopped", "the realm is not removed", "cannot record")
	if got := fr.stopped(); !slices.Equal(got, []string{tk, n}) {
		t.Fatalf("after the Remove, the Runner was asked to stop %v, want %v", got, []string{tk, n})
	}
	for _, call := range fr.callLog() {
		if strings.HasPrefix(call, "Remove ") {
			t.Errorf("the Runner was asked: %s", call)
		}
	}
	if rec := readRecordMap(t, l, n); !jsonEqual(rec, before) {
		t.Errorf("the record of %s went from %v to %v", n, before, rec)
	}
	// The ends come from the Runner, as each end does.
	if err := l.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, id := range []string{tk, other} {
		if c := l.realms[id]; c == nil || !c.ended {
			t.Errorf("the task %s has not ended in the Linker", id)
		}
	}
	if l.realms[n] == nil {
		t.Errorf("the realm %s is gone", n)
	}
}

// A Stop of a task and a Remove of a realm that cannot write, and whose stop
// has not landed, say so: the tasks run still.
func TestAStopThatCannotBeRecordedAndHasNotLandedSaysSo(t *testing.T) {
	fr := newFakeRunner()
	store := &refusing{ops: []string{"write", "remove"}}
	l, _ := newTestLinker(t, fr, store.config)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"n"}`)
	tk := spawnIn(t, root, `{"realm":"n","image":"img"}`)
	store.on.Store(true)
	setNotDone(fr, true)

	a := mustCall(t, root, "POST", taskSvc+"/Stop", `{"task":"`+tk+`"}`)
	wantCodeOf(t, a, http.StatusInternalServerError, service.Internal)
	wantSays(t, messageOf(a), "task "+tk+" is being stopped, and the stop has not landed", "cannot record")
	a = removeOf(t, root, "n")
	wantCodeOf(t, a, http.StatusInternalServerError, service.Internal)
	wantSays(t, messageOf(a), "each task of realm n is being stopped, and the stop has not landed", "cannot record")
}

// A task that the Runner no longer holds ends, lost, and is stopped in the
// Runner, also when the record of its end cannot be written.
func TestALostTaskWhoseEndCannotBeRecordedEnds(t *testing.T) {
	fr := newFakeRunner()
	store := &refusing{ops: []string{"write"}}
	l, _ := newTestLinker(t, fr, store.config)
	newNamed(t, rootCaller(l), `{"name":"n"}`)
	tk := spawnIn(t, rootCaller(l), `{"realm":"n","image":"img"}`)
	store.on.Store(true)
	fr.forget(tk)
	if err := l.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	l.mu.Lock()
	ended := l.realms[tk] != nil && l.realms[tk].ended
	l.mu.Unlock()
	if !ended {
		t.Errorf("the task %s has not ended in the Linker", tk)
	}
	waitFor(t, func() bool { return slices.Contains(fr.stopped(), tk) })
}
