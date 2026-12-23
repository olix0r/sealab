package linker

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/service"
)

// endRun makes the fake's task of id end in state, with code when it is not
// nil, as the Runner lists it.
func endRun(fr *fakeRunner, id, state string, code *int) {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	a := fr.runs[id]
	a.run.State, a.run.ExitCode = state, code
	if runner.Ended(state) {
		a.run.Reason = "self"
	}
	fr.runs[id] = a
}

// listed reports whether the fake still holds a task of id.
func listed(fr *fakeRunner, id string) bool {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	_, ok := fr.runs[id]
	return ok
}

// linesOf returns the lines of buf whose msg is msg and whose realm is id.
func linesOf(t *testing.T, buf *lockedBuffer, msg, id string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range logLines(t, buf, msg) {
		if line["realm"] == id {
			out = append(out, line)
		}
	}
	return out
}

func reconciled(t *testing.T, l *Linker) {
	t.Helper()
	if err := l.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	l.cascade.Wait()
}

func TestATaskThatEndsStaysUntilItIsRemoved(t *testing.T) {
	fr := newFakeRunner()
	var log lockedBuffer
	l, dir := newTestLinker(t, fr, logTo(&log))
	root := rootCaller(l)
	newNamed(t, root, `{"name":"a"}`)
	id := spawnIn(t, root, `{"realm":"a","image":"img","label":"k"}`)
	endRun(fr, id, "failed", ptr(3))
	reconciled(t, l)
	// Its socket goes, and it can make no call.
	wantClosed(t, dir, id)
	l.mu.Lock()
	c := l.realms[id]
	live := c == nil || l.liveLocked(c)
	l.mu.Unlock()
	if live {
		t.Fatal("a task that ended is gone, or can still run a task")
	}
	// The Runner keeps it.
	if got := fr.stopped(); len(got) != 0 {
		t.Fatalf("the Runner stopped %v; a task that ended stays", got)
	}
	rec := readRecordMap(t, l, id)
	if rec["ended"] != true || rec["ended_at"] == nil || rec["closing"] == true {
		t.Fatalf("the record is %v, want ended with its time, and no intent to close", rec)
	}
	line := linesOf(t, &log, "task ended", id)
	if len(line) != 1 || line[0]["state"] != "failed" || line[0]["exit_code"] != float64(3) {
		t.Fatalf("the lines of the end are %v, want one with state failed and exit_code 3", line)
	}
	// A second reconcile changes nothing.
	reconciled(t, l)
	if got := fr.stopped(); len(got) != 0 {
		t.Fatalf("the Runner stopped %v after a second reconcile", got)
	}
	// Remove clears it.
	callOK(t, root, taskSvc+"/Remove", `{"realm":"a","task":"k"}`)
	if listed(fr, id) {
		t.Fatal("the ended task is still listed after the Remove")
	}
	if got := entries(t, l.state); !slices.Equal(got, []string{realmOfTaskRecord(t, l) + ".json"}) {
		t.Fatalf("the state directory holds %v", got)
	}
	removed := linesOf(t, &log, "task removed", id)
	if len(removed) != 1 || removed[0]["reason"] != "removed by root" {
		t.Fatalf("the lines of the removal are %v, want one with the reason \"removed by root\"", removed)
	}
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Remove", `{"task":"`+id+`"}`), http.StatusNotFound, service.NotFound)
}

// realmOfTaskRecord returns the id of the one realm that l holds.
func realmOfTaskRecord(t *testing.T, l *Linker) string {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	for id, c := range l.realms {
		if c.isRealm() {
			return id
		}
	}
	t.Fatal("no realm")
	return ""
}

func TestTheWatchEndsATaskWhoseEndTheRunnerReports(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, watching)
	root := rootCaller(l)
	a := startTask(t, root, "")
	b := startTask(t, root, "")
	holding(t, fr)
	endRun(fr, a, "exited", ptr(0))
	fr.emit(runner.Event{ID: a, State: "exited", ExitCode: ptr(0), Reason: "self"})
	waitClosed(t, dir, a)
	wantOpen(t, dir, b)
	if shown := callOK(t, root, taskSvc+"/Show", `{"task":"`+a+`"}`); shown["state"] != "exited" || shown["exit_code"] != float64(0) {
		t.Fatalf("the ended task shows %v", shown)
	}
	if !listed(fr, a) {
		t.Fatal("the Runner no longer holds the ended task")
	}
}

// Each task that a task ran with no realm named ends with it, and stays. A
// realm that it made belongs to the realm that it is in, and stays, with the
// task that it ran in that realm.
func TestEverythingThatATaskStartedEndsWithIt(t *testing.T) {
	fr := newFakeRunner()
	var log lockedBuffer
	l, dir := newTestLinker(t, fr, func(c *Config) { quickRetries(c); logTo(&log)(c) })
	root := rootCaller(l)
	a := startTask(t, root, spawning)
	ra := realmOfTask(t, l, a)
	sa := socketCaller(socketOf(dir, a))
	b := spawnIn(t, sa, `{"image":"img"}`)
	g := spawnIn(t, socketCaller(socketOf(dir, b)), `{"image":"img"}`)
	made := newBelow(t, sa, `{"name":"made"}`)
	k := spawnIn(t, sa, `{"realm":"made","image":"img"}`)
	sibling := startTask(t, root, "")

	endRun(fr, a, "failed", ptr(5))
	reconciled(t, l)
	for _, id := range []string{a, b, g} {
		wantClosed(t, dir, id)
	}
	wantOpen(t, dir, sibling)
	wantOpen(t, dir, k)
	if !exists(dir, made) {
		t.Fatal("the realm that a made went with a")
	}
	// One stop of a ends what runs below it, and nothing is removed.
	if got := fr.stopped(); !slices.Equal(got, []string{a}) {
		t.Fatalf("the Runner stopped %v, want [%s]", got, a)
	}
	if got := fr.removed(); len(got) != 0 {
		t.Fatalf("the Runner removed %v", got)
	}
	for _, id := range []string{a, b, g} {
		if !listed(fr, id) {
			t.Errorf("the task %s is gone; it ended and stays", id)
		}
		if shown := callOK(t, root, taskSvc+"/Show", `{"task":"`+id+`"}`); !runner.Ended(shown["state"].(string)) {
			t.Errorf("the task %s shows %v", id, shown)
		}
	}
	if shown := callOK(t, root, taskSvc+"/Show", `{"task":"`+k+`"}`); shown["state"] != runner.StateRunning || shown["realm"] != realmName(t, l, ra)+"/made" {
		t.Fatalf("the task in the realm that a made shows %v", shown)
	}
	// The host removes a, and what a ran goes with it.
	callOK(t, root, taskSvc+"/Remove", `{"task":"`+a+`"}`)
	for _, id := range []string{a, b, g} {
		if listed(fr, id) {
			t.Errorf("the task %s is still listed after the removal of a", id)
		}
	}
	if got := entries(t, l.state); !sameSet(got, []string{sibling + ".json", realmOfTask(t, l, sibling) + ".json", ra + ".json", made + ".json", k + ".json"}) {
		t.Fatalf("the state directory holds %v", got)
	}
}

// realmName returns the name of the realm id as the host writes it.
func realmName(t *testing.T, l *Linker, id string) string {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.realms[id].fullName()
}

func TestAnEndedTaskGoesWithItsRealm(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"a"}`)
	k := spawnIn(t, root, `{"realm":"a","image":"img"}`)
	endRun(fr, k, "failed", ptr(6))
	reconciled(t, l)
	if out := callOK(t, root, realmSvc+"/Remove", `{"realm":"a"}`); out["tasks_removed"] != float64(1) || out["tasks_stopped"] != float64(0) {
		t.Fatalf("Remove answered %v", out)
	}
	if listed(fr, k) {
		t.Fatal("the ended task is still listed")
	}
	if es := entries(t, l.state); len(es) != 0 {
		t.Fatalf("the state directory holds %v", es)
	}
}

// A Spawn in flight when the task that runs it ends is removed when it lands.
func TestASpawnInFlightWhenItsTaskEndsIsRemovedWhenItLands(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, quickRetries)
	a := startTask(t, rootCaller(l), spawning)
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
		r, _ := socketCaller(socketOf(dir, a))("POST", taskSvc+"/Spawn", `{"image":"img"}`)
		done <- r
	}()
	<-entered
	inner := fr.started()[1].ID
	endRun(fr, a, "exited", ptr(0))
	reconciled(t, l)
	close(release)
	<-done
	// The caller's socket went with its end, so the answer can come before
	// the Spawn lands.
	waitFor(t, func() bool { return slices.Contains(fr.removed(), inner) })
	wantClosed(t, dir, inner)
}

// An ended task that the Runner no longer holds stays, lost: its end in the
// Runner is gone with its unit, and the record holds no state.
func TestAnEndedTaskThatTheRunnerNoLongerHoldsStaysLost(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	k := startTask(t, rootCaller(l), "")
	endRun(fr, k, "exited", ptr(0))
	reconciled(t, l)
	fr.forget(k)
	reconciled(t, l)
	wantLost(t, l, rootCaller(l), k)
}

func TestARestartKeepsAnEndedTask(t *testing.T) {
	fr := newFakeRunner()
	l1, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l1)
	newNamed(t, root, `{"name":"a"}`)
	k := spawnIn(t, root, `{"realm":"a","image":"img","label":"k"}`)
	endRun(fr, k, "failed", ptr(7))
	reconciled(t, l1)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	l2 := relink(t, fr, l1, nil)
	if shown := callOK(t, rootCaller(l2), taskSvc+"/Show", `{"realm":"a","task":"k"}`); shown["id"] != k || shown["state"] != "failed" {
		t.Fatalf("the restored task shows %v", shown)
	}
	l2.mu.Lock()
	c := l2.realms[k]
	ended := c != nil && c.ended
	l2.mu.Unlock()
	if !ended {
		t.Fatal("the restored task is not ended")
	}
	if got := fr.stopped(); len(got) != 0 {
		t.Fatalf("the restore stopped %v", got)
	}
}

func TestARestartEndsATaskThatEndedMeanwhile(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l1)
	a := startTask(t, root, spawning)
	b := spawnIn(t, socketCaller(socketOf(dir, a)), `{"image":"img"}`)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	endRun(fr, a, "exited", ptr(0))
	l2 := relink(t, fr, l1, quickRetries)
	l2.cascade.Wait()
	for _, id := range []string{a, b} {
		wantClosed(t, dir, id)
		if m := readRecordMap(t, l2, id); m["ended"] != true {
			t.Fatalf("the record of %s is %v, want ended", id, m)
		}
	}
	// b ran below a, which ended, so b ends with it: the restore stops it.
	if got := fr.stopped(); !slices.Equal(got, []string{b}) {
		t.Fatalf("the restore stopped %v, want [%s]", got, b)
	}
	if shown := callOK(t, rootCaller(l2), taskSvc+"/Show", `{"task":"`+b+`"}`); shown["state"] != runner.StateStopped {
		t.Fatalf("b shows %v", shown)
	}
}

// When the host holds its bound of ended tasks and one more task ends, the
// ended task of the host that ended first goes, in whatever realm it is, as
// a realm drops its own oldest at its bound. A Spawn is not refused for the
// bound.
func TestAHostAtTheBoundOfEndedTasksDropsTheOldest(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, func(c *Config) { c.MaxEnded = 2; quickRetries(c) })
	root := rootCaller(l)
	newNamed(t, root, `{"name":"a"}`)
	newNamed(t, root, `{"name":"b"}`)
	var ids []string
	for _, realm := range []string{"a", "b", "b"} {
		id := spawnIn(t, root, `{"realm":"`+realm+`","image":"img"}`)
		endRun(fr, id, "exited", ptr(0))
		reconciled(t, l)
		ids = append(ids, id)
	}
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Show", `{"task":"`+ids[0]+`"}`), http.StatusNotFound, service.NotFound)
	for _, id := range ids[1:] {
		callOK(t, root, taskSvc+"/Show", `{"task":"`+id+`"}`)
	}
	if listed(fr, ids[0]) {
		t.Fatalf("the Runner still holds %s, which the bound dropped", ids[0])
	}
	// At the bound, a Spawn is made.
	spawnIn(t, root, `{"realm":"a","image":"img"}`)
}

// The removal of an ended task counts toward the cap on live realms and
// tasks until the Runner confirms it. With a Runner whose stop fails and
// whose start works, a caller that ends and removes tasks in a loop reaches
// the cap.
func TestARemovalOfAnEndedTaskThatHasNotLandedCountsTowardTheCap(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, func(c *Config) { c.MaxRealms = 3; quickRetries(c) })
	root := rootCaller(l)
	newNamed(t, root, `{"name":"a"}`)
	setStopErr(fr, errDown)
	for range 2 {
		id := spawnIn(t, root, `{"realm":"a","image":"img"}`)
		endRun(fr, id, "exited", ptr(0))
		// Not reconciled: it waits for the removals, which do not land.
		if err := l.reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		mustCall(t, root, "POST", taskSvc+"/Remove", `{"task":"`+id+`"}`)
	}
	r := mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"a","image":"img"}`)
	wantCodeOf(t, r, http.StatusServiceUnavailable, service.Unavailable)
	// Once the removals land, they count no more.
	setStopErr(fr, nil)
	waitFor(t, func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.closing == 0
	})
	spawnIn(t, root, `{"realm":"a","image":"img"}`)
}

func TestNoServiceTakesKeep(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"a"}`)
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"a","image":"img","keep":true}`), http.StatusBadRequest, service.InvalidArgument)
	for _, svc := range []string{RealmService, TaskService} {
		if d := string(mustCall(t, root, "GET", "/"+svc, "").body); strings.Contains(d, "keep") {
			t.Fatalf("the description of %s speaks of keep", svc)
		}
	}
}

// A watch event that ends a task whose start is in flight leaves its socket
// serving: a call after the event lands.
func TestAnEndEventOfATaskStartingLeavesItsSocketServing(t *testing.T) {
	fr := newFakeRunner()
	var dir string
	var before, after answer
	var l *Linker
	fr.onStart = func(in runner.StartInput) error {
		sock := socketCaller(socketOf(dir, in.ID))
		before, _ = sock("GET", "/", "")
		l.ended(runner.Event{ID: in.ID, State: "exited"})
		after, _ = sock("GET", "/", "")
		return nil
	}
	l, dir = newTestLinker(t, fr, nil)
	startTask(t, rootCaller(l), spawning)
	if before.status != http.StatusOK || after.status != http.StatusOK {
		t.Fatalf("the calls got %d %s and %d %s", before.status, before.body, after.status, after.body)
	}
}

func TestATaskThatEndsKeepsItsKindForAReaderWithoutTheLock(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"a"}`)
	id := spawnIn(t, root, `{"realm":"a","image":"img","label":"k"}`)
	l.mu.Lock()
	c := l.realms[id]
	l.mu.Unlock()
	if c == nil {
		t.Fatal("the task is not in the Linker")
	}
	// isRealm, inRealm and the reads of Parent run without l.mu. The
	// write of the end must leave IsRealm and Parent alone, or the race
	// detector reports a race with these reads.
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := l.endTask(c, "ended by the test", nil, false); err != nil {
			t.Error(err)
		}
	}()
	for running := true; running; {
		select {
		case <-done:
			running = false
		default:
		}
		if c.isRealm() || c.inRealm() == nil || parentDiffers(c.rec.Parent, runner.Task{Parent: c.rec.Parent}) {
			t.Fatal("a task that ends changes its kind or its parent")
		}
	}
	rec := readRecordMap(t, l, id)
	if rec["ended"] != true {
		t.Fatalf("the record is %v, want ended", rec)
	}
}
