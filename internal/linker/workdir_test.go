package linker

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/service"
)

// startedWorkdir returns the working directory of the last task that the
// Runner started.
func startedWorkdir(t *testing.T, fr *fakeRunner) string {
	t.Helper()
	starts := fr.started()
	if len(starts) == 0 {
		t.Fatal("the Runner started no task")
	}
	return starts[len(starts)-1].Workdir
}

func wantWorkdir(t *testing.T, what string, fr *fakeRunner, want string) {
	t.Helper()
	if got := startedWorkdir(t, fr); got != want {
		t.Fatalf("%s starts in %q, want %q", what, got, want)
	}
}

// Each task of a realm starts in the realm's working directory when it gives
// none: a task that runs in the realm, and a task that such a task runs with
// no realm named. A task's own working directory wins. It is the task's alone.
// A task that it runs with no realm named does not inherit its working
// directory. The child in this test gives no working directory of its own, so
// it starts in the realm's. The record holds the realm's, so a task
// after a restart starts there too, and Show gives it. GET / does not give
// it, as it gives none of the environment.
func TestEachTaskOfARealmStartsInItsWorkingDirectory(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	dev := newNamed(t, root, `{"name":"dev","bind":["sealab.task"],"workdir":"/vol/src/ws"}`)
	id := spawnIn(t, root, `{"realm":"dev","image":"img"}`)
	wantWorkdir(t, "a task of the realm", fr, "/vol/src/ws")
	own := spawnIn(t, root, `{"realm":"dev","image":"img","workdir":"/vol/src/other"}`)
	wantWorkdir(t, "a task with its own workdir", fr, "/vol/src/other")
	spawnIn(t, socketCaller(socketOf(dir, id)), `{"image":"img"}`)
	wantWorkdir(t, "a task that a task ran with no realm named", fr, "/vol/src/ws")
	spawnIn(t, socketCaller(socketOf(dir, own)), `{"image":"img"}`)
	wantWorkdir(t, "a task that a task with its own workdir ran", fr, "/vol/src/ws")
	shown := callOK(t, root, realmSvc+"/Show", `{"realm":"dev"}`)
	if shown["workdir"] != "/vol/src/ws" {
		t.Fatalf("Show gives the workdir %v", shown["workdir"])
	}
	if rec := readRecordMap(t, l, dev); rec["workdir"] != "/vol/src/ws" {
		t.Fatalf("the record holds the workdir %v", rec["workdir"])
	}
	var got struct{ Realm map[string]any }
	if err := json.Unmarshal(mustCall(t, socketCaller(socketOf(dir, id)), "GET", "/", "").body, &got); err != nil || got.Realm == nil || got.Realm["workdir"] != nil {
		t.Fatalf("GET / of a task gives the realm %v, %v", got.Realm, err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l2 := relink(t, fr, l, nil)
	spawnIn(t, rootCaller(l2), `{"realm":"dev","image":"img"}`)
	wantWorkdir(t, "a task after a restart", fr, "/vol/src/ws")
}

// A realm below gets no working directory from the realm above: its maker
// gives its own, as it gives its environment. A realm with none gives the
// Runner no working directory for a task that gives none.
func TestARealmBelowGetsNoWorkingDirectoryFromAbove(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"dev","bind":["sealab.realm","sealab.task"],"workdir":"/vol/src"}`)
	task := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"dev","image":"img"}`)))
	newBelow(t, task, `{"name":"bare"}`)
	spawnIn(t, task, `{"realm":"bare","image":"img"}`)
	wantWorkdir(t, "a task of a realm below with no workdir", fr, "")
	newBelow(t, task, `{"name":"own","workdir":"/vol/src/own"}`)
	spawnIn(t, task, `{"realm":"own","image":"img"}`)
	wantWorkdir(t, "a task of a realm below with a workdir", fr, "/vol/src/own")
	newNamed(t, root, `{"name":"dev/kid"}`)
	spawnIn(t, root, `{"realm":"dev/kid","image":"img"}`)
	wantWorkdir(t, "a task of dev/kid", fr, "")
}

// A working directory has the Runner's rule, at New and at Spawn, and a call
// that breaks it gets invalid_argument, with nothing made and nothing
// started. A Bind checks it as New does.
func TestAWorkingDirectoryIsCheckedAtNewAndAtSpawn(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	bad := []string{"work", "/work/", "/a/../b", "/a//b", "/tmp/ws", "/run/sealab", "/dev/shm/x", "/a\u0000b", "/" + strings.Repeat("a", runner.MaxWorkdir)}
	for _, w := range bad {
		raw, _ := json.Marshal(w)
		a := mustCall(t, root, "POST", realmSvc+"/New", `{"name":"dev","workdir":`+string(raw)+`}`)
		wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
	}
	if m := fr.made(); len(m) != 0 {
		t.Fatalf("the Runner made %+v", m)
	}
	newNamed(t, root, `{"name":"dev","workdir":"/"}`)
	for _, w := range bad {
		raw, _ := json.Marshal(w)
		a := mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"dev","image":"img","workdir":`+string(raw)+`}`)
		wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
	}
	if s := fr.started(); len(s) != 0 {
		t.Fatalf("the Runner started %+v", s)
	}
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"dev","bind":["`+serviceA+`"],"workdir":"/tmp/x"}`), http.StatusBadRequest, service.InvalidArgument)
	spawnIn(t, root, `{"realm":"dev","image":"img"}`)
	wantWorkdir(t, "a task of dev after the refused Bind", fr, "/")
}
