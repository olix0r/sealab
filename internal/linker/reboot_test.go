package linker

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// reboot does to the fake Runner and to the realm directory dir what a reboot
// of the host does: every slice and every unit is gone, and so is every
// directory on the tmpfs. The records stay, as on a disk.
func reboot(t *testing.T, fr *fakeRunner, dir string) {
	t.Helper()
	fr.mu.Lock()
	clear(fr.runs)
	clear(fr.paths)
	fr.makes, fr.calls = nil, nil
	fr.mu.Unlock()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range es {
		// A task's directory of secrets bars its owner from a removal.
		if err := removeDir(filepath.Join(dir, e.Name())); err != nil {
			t.Fatal(err)
		}
	}
}

// realmIDs returns the id of each realm that the root lists, by its name.
func realmIDs(t *testing.T, c caller) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, r := range callOK(t, c, realmSvc+"/List", `{}`)["realms"].([]any) {
		e := r.(map[string]any)
		out[e["name"].(string)] = e["id"].(string)
	}
	return out
}

// wantLost checks that the task id stays as a task that ended, which the
// Runner lost: Show, Wait and List give it stopped, with the reason lost and
// no exit status, its record says that it ended, and Output gives nothing, followed or not.
func wantLost(t *testing.T, l *Linker, c caller, id string) {
	t.Helper()
	for _, ep := range []string{"/Show", "/Wait"} {
		got := callOK(t, c, taskSvc+ep, `{"task":"`+id+`"}`)
		if got["state"] != runner.StateStopped || got["reason"] != reasonLost || got["exit_code"] != nil {
			t.Fatalf("%s of the lost task %s answered %v", ep, id, got)
		}
	}
	var inList bool
	for _, e := range callOK(t, c, taskSvc+"/List", `{}`)["tasks"].([]any) {
		if e := e.(map[string]any); e["id"] == id {
			inList = e["state"] == runner.StateStopped && e["reason"] == reasonLost
		}
	}
	if !inList {
		t.Fatalf("List does not give the lost task %s as stopped and lost", id)
	}
	if m := readRecordMap(t, l, id); m["ended"] != true {
		t.Fatalf("the record of the lost task %s is %v", id, m)
	}
	a := mustCall(t, c, "POST", taskSvc+"/Output", `{"task":"`+id+`"}`)
	if a.status != http.StatusOK || len(a.body) != 0 {
		t.Fatalf("Output of the lost task %s answered %d %q", id, a.status, a.body)
	}
	// A followed call gets the same empty answer, whole and with its length: it
	// does not wait, and it is not cut.
	a = mustCall(t, c, "POST", taskSvc+"/Output", `{"task":"`+id+`","follow":true}`)
	if a.status != http.StatusOK || len(a.body) != 0 || a.header.Get("Content-Length") != "0" {
		t.Fatalf("a followed Output of the lost task %s answered %d %q", id, a.status, a.body)
	}
	// A count that the command had before the loss gets the same answer, and
	// no error of truncation.
	a = mustCall(t, c, "POST", taskSvc+"/Output", `{"task":"`+id+`","follow":true,"from":5}`)
	if a.status != http.StatusOK || len(a.body) != 0 || a.header.Get("Content-Length") != "0" {
		t.Fatalf("a followed Output with from of the lost task %s answered %d %q", id, a.status, a.body)
	}
	// A negative count is refused as it is for a task that the Runner holds.
	wantCodeOf(t, mustCall(t, c, "POST", taskSvc+"/Output", `{"task":"`+id+`","from":-1}`), http.StatusBadRequest, "invalid_argument")
	// So is a stream that is neither stdout nor stderr, and a lost task gives
	// the empty answer for each of the two that exist.
	wantCodeOf(t, mustCall(t, c, "POST", taskSvc+"/Output", `{"task":"`+id+`","stream":"bogus"}`), http.StatusBadRequest, "invalid_argument")
	a = mustCall(t, c, "POST", taskSvc+"/Output", `{"task":"`+id+`","stream":"stderr"}`)
	if a.status != http.StatusOK || len(a.body) != 0 {
		t.Fatalf("Output of stderr of the lost task %s answered %d %q", id, a.status, a.body)
	}
}

// After a reboot, the Linker makes again in the Runner each realm that its
// records hold, with its id, its name, its limits and its place below its
// parent, parents first, and restores it, with its directory. No task comes
// back: each stays, ended and lost, with its record, and nothing starts it.
func TestARealmComesBackAfterAReboot(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, quickRetries)
	root := rootCaller(l1)
	top := newNamed(t, root, `{"name":"top","bind":`+spawning+`,"memory_max":1073741824,"processes_max":256,"cpu_max":2500}`)
	tk := spawnIn(t, root, `{"realm":"top","image":"img","label":"maker"}`)
	low := newBelow(t, socketCaller(socketOf(dir, tk)), `{"name":"low","bind":["/`+TaskService+`"]}`)
	inLow := spawnIn(t, root, `{"realm":"top/low","image":"img"}`)
	ended := spawnIn(t, root, `{"realm":"top","image":"img"}`)
	endRun(fr, ended, "exited", ptr(0))
	if err := l1.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}

	reboot(t, fr, dir)
	var log lockedBuffer
	l2 := relink(t, fr, l1, func(c *Config) { quickRetries(c); logTo(&log)(c) })
	root = rootCaller(l2)

	want := []runner.MakeInput{
		{ID: top, Label: ptr("top"), MemoryMax: 1 << 30, ProcessesMax: 256, CPUMax: 2500},
		{ID: low, Label: ptr("low")},
	}
	got := fr.made()
	if len(got) != len(want) {
		t.Fatalf("the Runner made %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i].ID != want[i].ID || *got[i].Label != *want[i].Label || got[i].MemoryMax != want[i].MemoryMax || got[i].ProcessesMax != want[i].ProcessesMax || got[i].CPUMax != want[i].CPUMax {
			t.Fatalf("make %d is %+v, want %+v", i, got[i], want[i])
		}
	}
	var scopes []string
	for _, c := range fr.callLog() {
		if strings.HasPrefix(c, "Make") {
			scopes = append(scopes, c)
		}
		if strings.HasPrefix(c, "Start") {
			t.Fatalf("the restore started a task: %q", c)
		}
	}
	if !slices.Equal(scopes, []string{"Make / " + top, "Make /" + top + " " + low}) {
		t.Fatalf("the Makes were %q", scopes)
	}
	if ids := realmIDs(t, root); len(ids) != 2 || ids["top"] != top || ids["top/low"] != low {
		t.Fatalf("the root lists %v", ids)
	}
	show := callOK(t, root, realmSvc+"/Show", `{"realm":"top"}`)
	if show["memory_max"] != float64(1<<30) || show["processes_max"] != float64(256) || len(show["services"].([]any)) != 2 {
		t.Fatalf("Show of top answered %v", show)
	}
	for _, id := range []string{top, low} {
		if info, err := os.Lstat(filepath.Join(dir, id)); err != nil || !info.IsDir() {
			t.Fatalf("the directory of the realm %s is not there again: %v", id, err)
		}
	}
	if lines := logLines(t, &log, "realm made again"); len(lines) != 2 {
		t.Fatalf("realm made again lines: %v", lines)
	}
	// No task comes back: each stays as a task that ended, with no socket.
	for _, id := range []string{tk, inLow, ended} {
		wantClosed(t, dir, id)
		wantLost(t, l2, root, id)
	}
	if es := entries(t, l2.state); len(es) != 5 {
		t.Fatalf("the state directory holds %v", es)
	}
	// A new task runs in each, and a lost task is removed as any task that
	// ended.
	spawnIn(t, root, `{"realm":"top","image":"img"}`)
	spawnIn(t, root, `{"realm":"top/low","image":"img"}`)
	callOK(t, root, taskSvc+"/Remove", `{"task":"`+ended+`"}`)
	if _, err := os.Lstat(recordFile(l2, ended)); err == nil {
		t.Fatal("the record of the removed lost task stays")
	}
	// The removal of the realm takes every record.
	callOK(t, root, realmSvc+"/Remove", `{"realm":"top"}`)
	waitFor(t, func() bool { return len(entries(t, l2.state)) == 0 })
}

// A removal that was recorded and did not land before the reboot lands after
// it: the realm does not come back, its records go, and the realms below it
// are not made again.
func TestARemovalCutShortByARebootLandsAfterIt(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, quickRetries)
	root := rootCaller(l1)
	top := newNamed(t, root, `{"name":"top"}`)
	low := newNamed(t, root, `{"name":"top/low"}`)
	kept := newNamed(t, root, `{"name":"kept"}`)
	spawnIn(t, root, `{"realm":"top","image":"img"}`)
	fr.mu.Lock()
	fr.notDone = true
	fr.mu.Unlock()
	if out := callOK(t, root, realmSvc+"/Remove", `{"realm":"top"}`); out["done"] != false {
		t.Fatalf("the Remove answered %v", out)
	}
	l1.Close()

	reboot(t, fr, dir)
	fr.mu.Lock()
	fr.notDone = false
	fr.mu.Unlock()
	l2 := relink(t, fr, l1, quickRetries)
	for _, in := range fr.made() {
		if in.ID == top || in.ID == low {
			t.Fatalf("the Runner made the removed realm %s again", in.ID)
		}
	}
	if ids := realmIDs(t, rootCaller(l2)); len(ids) != 1 || ids["kept"] != kept {
		t.Fatalf("the root lists %v", ids)
	}
	waitFor(t, func() bool {
		es := entries(t, l2.state)
		return len(es) == 1 && es[0] == kept+recordSuffix
	})
}

// A make that fails at the restore with any error but invalid_argument, as
// from a Runner that cannot be reached or a systemd that refuses a unit,
// retires no realm: the realm is restored with its record, and below it the
// realms below it, and a Spawn in it makes them again, parents first.
func TestAMakeThatFailsAtTheRestoreRetiresNoRealm(t *testing.T) {
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{
		{errDown, http.StatusServiceUnavailable, service.Unavailable},
		{service.Errorf(service.Internal, "systemd refuses the unit"), http.StatusInternalServerError, service.Internal},
	} {
		fr := newFakeRunner()
		fr.admits = true
		l1, dir := newTestLinker(t, fr, quickRetries)
		top := newNamed(t, rootCaller(l1), `{"name":"top","bind":`+spawning+`}`)
		low := newNamed(t, rootCaller(l1), `{"name":"top/low"}`)
		l1.Close()

		reboot(t, fr, dir)
		fr.mu.Lock()
		fr.makeErr = c.err
		fr.mu.Unlock()
		l2 := relink(t, fr, l1, quickRetries)
		if ids := realmIDs(t, rootCaller(l2)); ids["top"] != top || ids["top/low"] != low {
			t.Fatalf("the root lists %v", ids)
		}
		if es := entries(t, l1.state); !sameSet(es, []string{top + recordSuffix, low + recordSuffix}) {
			t.Fatalf("the state directory holds %v", es)
		}
		wantCodeOf(t, mustCall(t, rootCaller(l2), "POST", taskSvc+"/Spawn", `{"realm":"top/low","image":"img"}`), c.status, c.code)
		fr.mu.Lock()
		fr.makeErr = nil
		fr.makes = nil
		fr.mu.Unlock()
		spawnIn(t, rootCaller(l2), `{"realm":"top/low","image":"img"}`)
		if got := fr.made(); len(got) != 2 || got[0].ID != top || got[1].ID != low {
			t.Fatalf("the Spawn made %+v", got)
		}
	}
}

// A Spawn in a realm whose slice went within the boot, as at a stop of the
// slices by hand, finds the realm gone in the Runner: the Linker makes it
// again, with the realms above it, and the task starts.
func TestASpawnInARealmThatTheRunnerLostMakesItAgain(t *testing.T) {
	fr := newFakeRunner()
	fr.admits = true
	l, _ := newTestLinker(t, fr, quickRetries)
	root := rootCaller(l)
	top := newNamed(t, root, `{"name":"top","bind":`+spawning+`,"memory_max":1073741824}`)
	low := newNamed(t, root, `{"name":"top/low"}`)
	fr.forget(top)
	fr.forget(low)
	tk := spawnIn(t, root, `{"realm":"top/low","image":"img"}`)
	if !listed(fr, top) || !listed(fr, low) || !listed(fr, tk) {
		t.Fatalf("the Runner lists none of %s, %s and %s: %v", top, low, tk, fr.callLog())
	}
	made := fr.made()
	if len(made) != 4 || made[2].ID != top || made[2].MemoryMax != 1<<30 || made[3].ID != low {
		t.Fatalf("the Runner made %+v", made)
	}
}

// A realm whose names no longer pass the checks does not come back: the
// Runner does not make it again.
func TestARealmWhoseNamesFailTheChecksIsNotMadeAgain(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, quickRetries)
	top := newNamed(t, rootCaller(l1), `{"name":"top","bind":["/`+serviceA+`"]}`)
	l1.Close()
	m := readRecordMap(t, l1, top)
	m["services"] = map[string]any{"no//path": serviceA}
	writeRecordMap(t, l1, top, m)

	reboot(t, fr, dir)
	l2 := relink(t, fr, l1, quickRetries)
	if got := fr.made(); len(got) != 0 {
		t.Fatalf("the Runner made %+v", got)
	}
	if ids := realmIDs(t, rootCaller(l2)); len(ids) != 0 {
		t.Fatalf("the root lists %v", ids)
	}
}

// While the Linker runs, a realm that the Runner no longer lists is made
// again at a reconcile, as at a start: the record says what is so. Its tasks
// end, lost, and stay.
func TestAReconcileMakesAgainARealmThatTheRunnerLost(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, quickRetries)
	root := rootCaller(l)
	top := newNamed(t, root, `{"name":"top","bind":`+spawning+`}`)
	tk := spawnIn(t, root, `{"realm":"top","image":"img"}`)
	low := newBelow(t, socketCaller(socketOf(dir, tk)), `{"name":"low"}`)
	fr.mu.Lock()
	fr.makes = nil
	fr.mu.Unlock()
	fr.forget(top)
	fr.forget(tk)
	fr.forget(low)
	if err := l.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := fr.made(); len(got) != 2 || got[0].ID != top || got[1].ID != low {
		t.Fatalf("the Runner made %+v", got)
	}
	if ids := realmIDs(t, root); ids["top"] != top || ids["top/low"] != low {
		t.Fatalf("the root lists %v", ids)
	}
	waitClosed(t, dir, tk)
	wantLost(t, l, root, tk)
	spawnIn(t, root, `{"realm":"top/low","image":"img"}`)
}

// A Remove that lands while a reconcile makes its realm again leaves nothing
// in the Runner: the make does not bring back a realm whose removal began.
func TestARemovalDuringAMakeAgainLeavesNothingInTheRunner(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, quickRetries)
	root := rootCaller(l)
	top := newNamed(t, root, `{"name":"top"}`)
	fr.forget(top)
	fr.mu.Lock()
	fr.onMake = func(in runner.MakeInput) {
		if in.ID == top {
			callOK(t, root, realmSvc+"/Remove", `{"realm":"top"}`)
		}
	}
	fr.mu.Unlock()
	if err := l.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if listed(fr, top) {
		t.Fatal("the Runner holds a realm that was removed during its make")
	}
	waitFor(t, func() bool { return len(entries(t, l.state)) == 0 })
}

func writeRecordMap(t *testing.T, l *Linker, id string, m map[string]any) {
	t.Helper()
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recordFile(l, id), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A reconcile whose make of a lost realm fails with an error other than
// invalid_argument keeps the realm and reports the error, so that the watch
// lists and reconciles again; a make that then passes ends the error.
func TestAReconcileReportsAMakeThatFailed(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, quickRetries)
	top := newNamed(t, rootCaller(l), `{"name":"top"}`)
	fr.forget(top)
	fr.mu.Lock()
	fr.makeErr = errDown
	fr.mu.Unlock()
	if err := l.reconcile(t.Context()); err == nil {
		t.Fatal("a reconcile whose make failed reported success")
	}
	if ids := realmIDs(t, rootCaller(l)); ids["top"] != top {
		t.Fatalf("the root lists %v", ids)
	}
	fr.mu.Lock()
	fr.makeErr = nil
	fr.mu.Unlock()
	if err := l.reconcile(t.Context()); err != nil || !listed(fr, top) {
		t.Fatalf("the reconcile after the Runner answers again: %v, and the Runner lists top: %v", err, listed(fr, top))
	}
}

// Each write and each removal of a record is synced, the file and then the
// state directory, before the call that made it answers: a record outlives
// the host, and a crash of the host must leave the record that a New, a Spawn,
// an end or a Remove answered for.
func TestARecordIsSyncedBeforeTheCallAnswers(t *testing.T) {
	var (
		mu     sync.Mutex
		synced []string
	)
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, func(c *Config) {
		c.synced = func(path string) {
			mu.Lock()
			defer mu.Unlock()
			synced = append(synced, path)
		}
	})
	take := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := synced
		synced = nil
		return out
	}
	// wantSynced checks that the record of id was written in a file of its
	// own name, synced, and that the state directory was synced after it.
	wantSynced := func(what, id string, file bool) {
		t.Helper()
		got := take()
		i := slices.Index(got, l.state)
		if i < 0 || file && (i == 0 || !strings.HasPrefix(filepath.Base(got[i-1]), "."+id+recordSuffix+".")) {
			t.Fatalf("%s synced %q", what, got)
		}
	}
	root := rootCaller(l)
	// The start of the Linker wrote the checks of the root's images.
	take()
	newNamed(t, root, `{"name":"top"}`)
	top := idsOf(t, l)[0]
	wantSynced("New", top, true)
	tk := spawnIn(t, root, `{"realm":"top","image":"img"}`)
	wantSynced("Spawn", tk, true)
	callOK(t, root, taskSvc+"/Stop", `{"task":"`+tk+`"}`)
	wantSynced("Stop", tk, true)
	callOK(t, root, taskSvc+"/Remove", `{"task":"`+tk+`"}`)
	wantSynced("Remove of a task", tk, false)
}

// idsOf returns the ids of l's realms and tasks.
func idsOf(t *testing.T, l *Linker) []string {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for id := range l.realms {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}
