package linker

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// showOf returns Show of the realm ref for c, as maps.
func showOf(t *testing.T, c caller, ref string) map[string]any {
	t.Helper()
	return callOK(t, c, realmSvc+"/Show", `{"realm":"`+ref+`"}`)
}

// messageOf returns the message of an answer that is an error.
func messageOf(a answer) string {
	var e service.Error
	json.Unmarshal(a.body, &e)
	return e.Message
}

// A name that is bound again leads to its new source, and a realm below that
// holds the name through it follows.
func TestANameBoundAgainReachesItsNewSourceFromARealmBelow(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) { c.Services = namesTable() })
	root := rootCaller(l)
	newNamed(t, root, `{"name":"a","bind":{"anthropic.cheap":"`+serviceA+`"}}`)
	newNamed(t, root, `{"name":"a/b","bind":{"anthropic":"anthropic.cheap"}}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a","bind":{"anthropic.cheap":"test.B"}}`)
	c := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"a/b","image":"img"}`)))
	if got := pathSeen(t, mustCall(t, c, "POST", "/anthropic/Call", `{}`)); got != "/test.B/Call" {
		t.Fatalf("the service saw the path %s, want /test.B/Call", got)
	}
}

// A change that is no addition is refused while a task of the realm or of a
// realm below it runs, and the answer names the task. An added name is taken.
func TestAChangeIsRefusedWhileATaskRunsAndAnAddedNameIsNot(t *testing.T) {
	for _, realm := range []string{"grow", "grow/low"} {
		fr := newFakeRunner()
		l, _ := newTestLinker(t, fr, func(c *Config) { c.Services = namesTable() })
		root := rootCaller(l)
		newNamed(t, root, `{"name":"grow","cpu_max":1000}`)
		newNamed(t, root, `{"name":"grow/low"}`)
		id := spawnIn(t, root, `{"realm":"`+realm+`","image":"img","label":"build"}`)
		before := showOf(t, root, "grow")
		a := mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"grow","cpu_max":2500}`)
		wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
		for _, part := range []string{id, "build", "the realm " + realm} {
			if !strings.Contains(messageOf(a), part) {
				t.Errorf("the task in %s: the refusal %q lacks %q", realm, messageOf(a), part)
			}
		}
		if after := showOf(t, root, "grow"); !jsonEqual(before, after) {
			t.Fatalf("Show changed:\n%v\n%v", before, after)
		}
		if n := len(fr.limited()); n != 0 {
			t.Fatalf("the Runner got %d Limits", n)
		}
		callOK(t, root, realmSvc+"/Bind", `{"realm":"grow","bind":["`+serviceA+`"]}`)
		if got := showOf(t, root, "grow")["services"]; len(got.([]any)) != 1 {
			t.Fatalf("the added name is not there: %v", got)
		}
	}
}

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// exact gives the realm what New with the same members would give: names,
// images, volumes, environment and working directory go, and a realm directly
// below the root gets the default limits. The realm keeps the volumes that it
// owns, the realms below it and its ended tasks.
func TestExactDropsWhatTheCallDoesNotNameAndKeepsTheRest(t *testing.T) {
	fr := volumeRunner("team.src")
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	dev := newNamed(t, root, `{"name":"dev","bind":["sealab.realm","sealab.task","sealab.volume"],"volumes":["team.src:src"],"env":{"A":"1"},"workdir":"/vol/src","memory_max":1073741824,"processes_max":100,"cpu_max":2000}`)
	task := spawnIn(t, root, `{"realm":"dev","image":"img"}`)
	volumeOf(t, socketCaller(socketOf(dir, task)), "New", `{"name":"own"}`)
	newNamed(t, root, `{"name":"dev/sub","images":{}}`)
	endRun(fr, task, runner.StateExited, nil)
	reconciled(t, l)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"dev","exact":true}`)
	got := showOf(t, root, "dev")
	for _, k := range []string{"services", "images", "volumes", "env", "workdir", "cpu_max"} {
		if v, ok := got[k]; ok && len(v.([]any)) != 0 {
			t.Errorf("Show still gives %s: %v", k, v)
		}
	}
	if got["memory_max"] != float64(runner.DefaultMemoryMax) || got["processes_max"] != float64(defaultProcesses) {
		t.Errorf("the limits are %v and %v, want the defaults of New", got["memory_max"], got["processes_max"])
	}
	if got["id"] != dev || !jsonEqual(got["owned"], []string{"own"}) || len(got["realms"].([]any)) != 1 || len(got["tasks"].([]any)) != 1 {
		t.Errorf("the realm lost its id, its volumes, its realms below or its tasks: %v", got)
	}
	last := fr.limited()[len(fr.limited())-1]
	if last != (runner.LimitInput{ID: dev, MemoryMax: runner.DefaultMemoryMax, ProcessesMax: defaultProcesses}) {
		t.Errorf("the Runner got %+v", last)
	}
}

// exact refuses a name that leaves a realm below with a name that leads
// nowhere, and the answer names that realm. Nothing changes.
func TestAChangeThatLeavesARealmBelowWithNothingToReachIsRefused(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, func(c *Config) { c.Services = namesTable() })
	root := rootCaller(l)
	newNamed(t, root, `{"name":"a","bind":{"n":"`+serviceA+`","m":"test.B"}}`)
	newNamed(t, root, `{"name":"a/b","bind":["n"]}`)
	before := showOf(t, root, "a")
	a := mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"a","exact":true,"bind":{"m":"test.B"},"images":{"img":"img"}}`)
	wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
	if !strings.Contains(messageOf(a), "a/b") {
		t.Errorf("the refusal %q does not name the realm below", messageOf(a))
	}
	if after := showOf(t, root, "a"); !jsonEqual(before, after) {
		t.Fatalf("Show changed:\n%v\n%v", before, after)
	}
	// The realm above may drop a name that no realm below holds.
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a","exact":true,"bind":{"n":"`+serviceA+`"},"images":{"img":"img"}}`)
}

// A limit that Bind changes is set on the realm's slice, and the next task
// gets it.
func TestAChangedCPUMaxReachesTheRunnerAndTheNextStart(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	dev := newNamed(t, root, `{"name":"dev","cpu_max":1000}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"dev","cpu_max":2500}`)
	if got := fr.limited(); len(got) != 1 || got[0].ID != dev || got[0].CPUMax != 2500 || got[0].MemoryMax != runner.DefaultMemoryMax {
		t.Fatalf("the Runner got %+v", got)
	}
	spawnIn(t, root, `{"realm":"dev","image":"img"}`)
	if got := fr.started()[0].CPUMax; got != 2500 {
		t.Fatalf("the task got cpu_max %d", got)
	}
}

// A Limit that fails leaves the realm as it was, and the Linker sets the old
// limits again.
func TestABindWhoseLimitFailsChangesNothing(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"dev","cpu_max":1000}`)
	before := showOf(t, root, "dev")
	fr.mu.Lock()
	fr.limitErr = service.Errorf(service.Unavailable, "the Runner is away")
	fr.mu.Unlock()
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"dev","cpu_max":2500,"bind":["`+serviceA+`"]}`), http.StatusServiceUnavailable, service.Unavailable)
	if after := showOf(t, root, "dev"); !jsonEqual(before, after) {
		t.Fatalf("Show changed:\n%v\n%v", before, after)
	}
	if got := fr.limited(); len(got) != 2 || got[1].CPUMax != 1000 {
		t.Fatalf("the Runner got %+v, want the new limits and then the old", got)
	}
}

// A record that cannot be written leaves the realm as it was, and the old
// limits go back to the slice.
func TestABindThatCannotBeRecordedSetsTheOldLimitsBack(t *testing.T) {
	fr := newFakeRunner()
	store := &refusing{ops: []string{"write"}}
	l, _ := newTestLinker(t, fr, store.config)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"dev","cpu_max":1000}`)
	before := showOf(t, root, "dev")
	store.on.Store(true)
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"dev","cpu_max":2500}`), http.StatusInternalServerError, service.Internal)
	if after := showOf(t, root, "dev"); !jsonEqual(before, after) {
		t.Fatalf("Show changed:\n%v\n%v", before, after)
	}
	if got := fr.limited(); len(got) != 2 || got[0].CPUMax != 2500 || got[1].CPUMax != 1000 {
		t.Fatalf("the Runner got %+v, want the new limits and then the old", got)
	}
}

// A restart gives the changed realm.
func TestARestoreAfterAChangeGivesTheChangedRealm(t *testing.T) {
	fr := volumeRunner("team.src")
	l1, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l1)
	newNamed(t, root, `{"name":"dev","bind":["`+serviceA+`"],"cpu_max":1000,"env":{"A":"1","B":"2"}}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"dev","bind":["`+TaskService+`"],"volumes":["team.src:src:ro"],"env":{"B":"3"},"workdir":"/vol/src","cpu_max":2500}`)
	before := showOf(t, root, "dev")
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	l2 := relink(t, fr, l1, nil)
	after := showOf(t, rootCaller(l2), "dev")
	if !jsonEqual(before, after) {
		t.Fatalf("Show after a restart:\n%v\n%v", before, after)
	}
	if env := after["env"].(map[string]any); env["A"] != "1" || env["B"] != "3" || after["workdir"] != "/vol/src" || after["cpu_max"] != float64(2500) {
		t.Fatalf("the realm is %v", after)
	}
}

// Without exact a volume is set by its name and a variable by its key, and
// nothing is taken away. A volume that the realm owns by that name is refused.
func TestBindSetsVolumesAndVariablesByNameAndRefusesAnOwnedName(t *testing.T) {
	fr := volumeRunner("team.src", "team.cache")
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"dev","bind":["sealab.realm","sealab.task","sealab.volume"],"volumes":["team.src:src","team.cache:cache"],"env":{"A":"1"}}`)
	task := spawnIn(t, root, `{"realm":"dev","image":"img"}`)
	volumeOf(t, socketCaller(socketOf(dir, task)), "New", `{"name":"own"}`)
	endRun(fr, task, runner.StateExited, nil)
	reconciled(t, l)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"dev","volumes":["team.cache:src:ro"],"env":{"B":"2"}}`)
	got := showVolumes(t, root, "dev")
	if len(got) != 2 || got[0].Name != "cache" || got[1].Name != "src" || got[1].Source != "team.cache" || got[1].Mode != "ro" {
		t.Fatalf("the volumes are %+v", got)
	}
	if env := showOf(t, root, "dev")["env"]; !jsonEqual(env, map[string]string{"A": "1", "B": "2"}) {
		t.Fatalf("the environment is %v", env)
	}
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"dev","volumes":["team.src:own"]}`), http.StatusConflict, service.AlreadyExists)
}

// A call that gives nothing is refused, and one that changes nothing is not.
func TestABindThatChangesNothingIsNoError(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"dev","bind":["`+serviceA+`"],"cpu_max":1000}`)
	spawnIn(t, root, `{"realm":"dev","image":"img"}`)
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"dev"}`), http.StatusBadRequest, service.InvalidArgument)
	before := showOf(t, root, "dev")
	callOK(t, root, realmSvc+"/Bind", `{"realm":"dev","bind":["`+serviceA+`"],"cpu_max":1000,"images":{"img":"img"}}`)
	if after := showOf(t, root, "dev"); !jsonEqual(before, after) {
		t.Fatalf("Show changed:\n%v\n%v", before, after)
	}
	if n := len(fr.limited()); n != 0 {
		t.Fatalf("the Runner got %d Limits", n)
	}
}

// holdLimit makes the Limit of the fake that sets cpu hold until the test
// closes release. It closes entered when the Limit arrives.
func holdLimit(fr *fakeRunner, cpu uint64) (entered chan struct{}, release func()) {
	entered, gate := make(chan struct{}), make(chan struct{})
	fr.mu.Lock()
	defer fr.mu.Unlock()
	fr.onLimit = func(in runner.LimitInput) {
		if in.CPUMax == cpu {
			close(entered)
			<-gate
		}
	}
	return entered, func() { close(gate) }
}

// A Bind that changes a limit holds the realm's limits until its work ends:
// another Bind that changes a limit is unavailable, and a Bind that adds a
// name is taken. The slice keeps the limits of the Bind that took.
func TestABindThatChangesALimitHoldsTheLimitsOfTheRealmUntilItEnds(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, func(c *Config) { c.Services = namesTable() })
	root := rootCaller(l)
	newNamed(t, root, `{"name":"dev","cpu_max":1000}`)
	entered, release := holdLimit(fr, 2500)
	first := make(chan answer)
	go func() { first <- mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"dev","cpu_max":2500}`) }()
	<-entered
	a := mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"dev","cpu_max":3000}`)
	wantCodeOf(t, a, http.StatusServiceUnavailable, service.Unavailable)
	if !strings.Contains(messageOf(a), "changed during the call") {
		t.Errorf("the answer %q does not say that the realm changed", messageOf(a))
	}
	callOK(t, root, realmSvc+"/Bind", `{"realm":"dev","bind":["`+serviceA+`"]}`)
	release()
	if a := <-first; a.status != http.StatusOK {
		t.Fatalf("the first Bind answered %d %s", a.status, a.body)
	}
	if got := showOf(t, root, "dev")["cpu_max"]; got != float64(2500) {
		t.Errorf("the realm has cpu_max %v, want 2500", got)
	}
	if got := fr.limited(); len(got) != 1 || got[0].CPUMax != 2500 {
		t.Errorf("the Runner got %+v, want one Limit of 2500", got)
	}
	// The mark ends with the Bind: a later change of a limit is taken.
	callOK(t, root, realmSvc+"/Bind", `{"realm":"dev","cpu_max":3000}`)
}

// A removal of the realm during the Limit of a Bind wins: the Bind answers as
// for no realm, writes no record and sets no limit back.
func TestARemoveDuringTheLimitOfABindWins(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"dev","cpu_max":1000}`)
	entered, release := holdLimit(fr, 2500)
	first := make(chan answer)
	go func() { first <- mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"dev","cpu_max":2500}`) }()
	<-entered
	removeOf(t, root, "dev")
	release()
	wantCodeOf(t, <-first, http.StatusNotFound, service.NotFound)
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Show", `{"realm":"dev"}`), http.StatusNotFound, service.NotFound)
	if es := entries(t, l.state); len(es) != 0 {
		t.Errorf("the state directory holds %v after the removal", es)
	}
	if got := fr.limited(); len(got) != 1 {
		t.Errorf("the Runner got %+v, want the Limit of the Bind alone", got)
	}
}

// A change that leaves a realm below with a word of an image that leads
// nowhere is refused, and the answer names that realm. Nothing changes.
func TestAChangeThatLeavesARealmBelowWithAnImageThatLeadsNowhereIsRefused(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	giveRoot(t, root, `"images":{"other":"localhost/other"}`)
	newNamed(t, root, `{"name":"a","images":{"img":"img","other":"other"}}`)
	newNamed(t, root, `{"name":"a/b","images":{"o":"other"}}`)
	before := showOf(t, root, "a")
	a := mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"a","exact":true,"images":{"img":"img"}}`)
	wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
	if !strings.Contains(messageOf(a), "a/b") {
		t.Errorf("the refusal %q does not name the realm below", messageOf(a))
	}
	if after := showOf(t, root, "a"); !jsonEqual(before, after) {
		t.Fatalf("Show changed:\n%v\n%v", before, after)
	}
}

// A change that leaves a realm below with a volume that leads nowhere is
// refused, and the answer names that realm. Nothing changes.
func TestAChangeThatLeavesARealmBelowWithAVolumeThatLeadsNowhereIsRefused(t *testing.T) {
	fr := volumeRunner("team.src")
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"a","volumes":["team.src:src"]}`)
	newNamed(t, root, `{"name":"a/b","volumes":["src:src"]}`)
	before := showOf(t, root, "a")
	a := mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"a","exact":true}`)
	wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
	if !strings.Contains(messageOf(a), "a/b") {
		t.Errorf("the refusal %q does not name the realm below", messageOf(a))
	}
	if after := showOf(t, root, "a"); !jsonEqual(before, after) {
		t.Fatalf("Show changed:\n%v\n%v", before, after)
	}
}

// A change that is no addition is refused while a task starts, and while the
// stop of a task is pending. The fakes hold a task in each state: onStart
// holds a Start, and notDone leaves a stop that has not landed.
func TestAChangeIsRefusedWhileATaskStartsAndWhileAStopIsPending(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, quickRetries)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"grow","cpu_max":1000}`)
	entered, release := make(chan struct{}), make(chan struct{})
	fr.mu.Lock()
	fr.onStart = func(runner.StartInput) error {
		close(entered)
		<-release
		return nil
	}
	fr.mu.Unlock()
	spawned := make(chan string)
	go func() { spawned <- spawnIn(t, root, `{"realm":"grow","image":"img"}`) }()
	<-entered
	l.mu.Lock()
	n := len(l.launching)
	l.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d tasks are launching, want 1", n)
	}
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"grow","cpu_max":2500}`), http.StatusBadRequest, service.InvalidArgument)
	close(release)
	id := <-spawned
	fr.mu.Lock()
	fr.onStart = nil
	fr.mu.Unlock()

	setNotDone(fr, true)
	if out := callOK(t, root, taskSvc+"/Stop", `{"task":"`+id+`"}`); out["done"] != false {
		t.Fatalf("Stop answered %v", out)
	}
	l.mu.Lock()
	pending := l.realms[id] != nil && l.realms[id].stopPending
	l.mu.Unlock()
	if !pending {
		t.Fatal("the stop of the task is not pending")
	}
	a := mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"grow","cpu_max":2500}`)
	wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
	if !strings.Contains(messageOf(a), id) {
		t.Errorf("the refusal %q does not name the task", messageOf(a))
	}
	setNotDone(fr, false)
	waitFor(t, func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return len(l.liveTasksLocked(l.realms[id].parent)) == 0
	})
	callOK(t, root, realmSvc+"/Bind", `{"realm":"grow","cpu_max":2500}`)
}

// makeOfB runs do inside the Runner's Make of the realm that is labeled b.
func makeOfB(fr *fakeRunner, do func()) {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	fr.onMake = func(in runner.MakeInput) {
		if in.Label != nil && *in.Label == "b" {
			do()
		}
	}
}

// A realm that is being made follows a Bind of the realm above: a Bind that
// would take away a name of the new realm is refused, and the call names it.
func TestABindThatWouldTakeANameFromARealmBeingMadeIsRefused(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, func(c *Config) { c.Services = namesTable() })
	root := rootCaller(l)
	newNamed(t, root, `{"name":"a","bind":{"n":"`+serviceA+`","m":"test.B"}}`)
	var a answer
	makeOfB(fr, func() {
		a = mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"a","exact":true,"bind":{"m":"test.B"}}`)
	})
	newNamed(t, root, `{"name":"a/b","bind":["n"]}`)
	wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
	if !strings.Contains(messageOf(a), "a/b") {
		t.Errorf("the refusal %q does not name a/b", messageOf(a))
	}
	if got := showOf(t, root, "a")["services"]; len(got.([]any)) != 2 {
		t.Fatalf("Show of a holds %v, want n and m", got)
	}
}

// A realm that is being made holds the new source of a name that a Bind of
// the realm above binds again.
func TestARealmBeingMadeReachesTheNewSourceOfANameBoundAgain(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, func(c *Config) { c.Services = namesTable() })
	root := rootCaller(l)
	newNamed(t, root, `{"name":"a","bind":{"n":"`+serviceA+`"}}`)
	var a answer
	makeOfB(fr, func() {
		a = mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"a","bind":{"n":"test.B"}}`)
	})
	newNamed(t, root, `{"name":"a/b","bind":["n"]}`)
	if a.status != http.StatusOK {
		t.Fatalf("the Bind answered %d %s", a.status, a.body)
	}
	c := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"a/b","image":"img"}`)))
	if got := pathSeen(t, mustCall(t, c, "POST", "/n/Call", `{}`)); got != "/test.B/Call" {
		t.Fatalf("the service saw the path %s, want /test.B/Call", got)
	}
}

// New reads where the paths of its source lead through each realm above, and
// the root. A change of one of them before the new realm begins refuses New.
func TestNewIsRefusedWhenARealmFartherAboveChangesDuringTheCall(t *testing.T) {
	// The Bind of top makes /q/vol of mid lead to the volume service, and
	// changes nothing of mid. leaf would hold it with no realm service.
	var during func()
	l, _ := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.checked = func() {
			if during != nil {
				during()
			}
		}
	})
	root := rootCaller(l)
	newNamed(t, root, `{"name":"team"}`)
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/team":"./team"}}`)
	newNamed(t, root, `{"name":"top","bind":{"/r":"/sys/realm","/p":"/team"}}`)
	newNamed(t, root, `{"name":"top/mid","bind":{"/q":"/p","/m":"/r"}}`)
	during = func() {
		during = nil
		callOK(t, root, realmSvc+"/Bind", `{"realm":"top","bind":{"/p/vol":"/sys/volume"}}`)
	}
	a := mustCall(t, root, "POST", realmSvc+"/New", `{"name":"top/mid/leaf","bind":{"/v":"/q/vol"}}`)
	wantCodeOf(t, a, http.StatusServiceUnavailable, service.Unavailable)
	wantSays(t, messageOf(a), "a realm above, or the root, changed during the call")
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Show", `{"realm":"top/mid/leaf"}`), http.StatusNotFound, service.NotFound)
}

// A call that gives two volumes with one name is refused, whether or not the
// realm holds a volume of the name.
func TestABindWithTwoVolumesOfOneNameIsRefused(t *testing.T) {
	fr := newFakeRunner()
	fr.volumes = []string{"v1", "v2"}
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"new"}`)
	newNamed(t, root, `{"name":"held","volumes":["v1:data"]}`)
	for _, ref := range []string{"new", "held"} {
		a := mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"`+ref+`","volumes":["v1:data:rw","v2:data:ro"]}`)
		wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
		wantSays(t, messageOf(a), "two volumes named data")
	}
}
