package linker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// servingBody is the body of Spawn for a task in the realm that serves names.
func servingBody(realm string, serve ...string) string {
	return `{"realm":"` + realm + `","image":"img","serve":` + jsonOf(serve) + `}`
}

// serveTask binds NAME.sock in the directory serve of the task, as the task
// does, and answers each call with answersOK.
func (f *serveFixture) serveTask(t *testing.T, task, name string) *serverStandIn {
	t.Helper()
	s := &serverStandIn{}
	path := filepath.Join(f.dir, task, "serve", name+".sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.seen = append(s.seen, serverSeen{r.Method, r.URL.Path, r.Header.Get(service.ScopeHeader), r.Header.Clone()})
		s.mu.Unlock()
		answersOK.ServeHTTP(w, r)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return s
}

// callName calls NAME/Call from the task.
func (f *serveFixture) callName(t *testing.T, task, name string) answer {
	t.Helper()
	return mustCall(t, socketCaller(socketOf(f.dir, task)), "POST", "/"+name+"/Call", `{}`)
}

func started(fr *fakeRunner) int { return len(fr.started()) }

// sourceOfName returns the source that Show of the realm gives for name.
func sourceOfName(t *testing.T, c caller, realm, name string) string {
	t.Helper()
	for _, s := range showOf(t, c, realm)["services"].([]any) {
		if m := s.(map[string]any); m["name"] == name {
			source, _ := m["source"].(string)
			return source
		}
	}
	t.Fatalf("%s does not hold %s", realm, name)
	return ""
}

// holdStart blocks the first Start of the Runner until release runs.
func (f *serveFixture) holdStart() (entered <-chan string, release func()) {
	in, out := make(chan string, 1), make(chan struct{})
	held := false
	f.fr.mu.Lock()
	f.fr.onStart = func(s runner.StartInput) error {
		f.fr.mu.Lock()
		first := !held && s.Serve
		held = held || first
		f.fr.mu.Unlock()
		if first {
			in <- s.ID
			<-out
		}
		return nil
	}
	f.fr.mu.Unlock()
	return in, func() { close(out) }
}

// awaitStart waits for the held start, and fails the test when none comes.
func awaitStart(t *testing.T, entered <-chan string) {
	t.Helper()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("no serving task reached the Runner")
	}
}

// Spawn refuses a serve that breaks a rule of the serve of NewDaemon, and
// starts nothing.
func TestSpawnRefusesAServeThatBreaksARule(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.daemonLive(t, f.daemon)
	spawnIn(t, root, servingBody("a", strings.Repeat("x", maxServeName)))
	n := started(f.fr)
	for _, serve := range [][]string{{"x", "x"}, {"Bad Name"}, {""}, {"sealab.task"}, {"sealab.volume"}, {strings.Repeat("x", maxServeName+1)}} {
		a := mustCall(t, root, "POST", taskSvc+"/Spawn", servingBody("a", serve...))
		wantCodeOf(t, a, http.StatusBadRequest, "invalid_argument")
		if !strings.Contains(string(a.body), "serve gives") {
			t.Errorf("serve %q answers %s, want the rule of serve", serve, a.body)
		}
	}
	if started(f.fr) != n {
		t.Errorf("a refused serve started a task")
	}
}

// A task cannot put a server under a name that the tasks beside it call: a
// serve with no realm named is refused.
func TestASpawnWithServeAndNoRealmIsRefused(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.daemonLive(t, f.daemon)
	maker := startTask(t, root, spawning)
	beside := startTask(t, root, spawning)
	n := started(f.fr)
	inside := socketCaller(socketOf(f.dir, maker))
	a := mustCall(t, inside, "POST", taskSvc+"/Spawn", `{"image":"img","serve":["foo"]}`)
	wantCodeOf(t, a, http.StatusBadRequest, "invalid_argument")
	if !strings.Contains(string(a.body), "names a realm") {
		t.Errorf("the refusal is %s, want one that names the realm", a.body)
	}
	a = mustCall(t, root, "POST", taskSvc+"/Spawn", `{"image":"img","serve":["foo"]}`)
	wantCodeOf(t, a, http.StatusBadRequest, "invalid_argument")
	if started(f.fr) != n {
		t.Errorf("a refused serve started a task")
	}
	got, lacks := f.callName(t, beside, "foo"), f.callName(t, beside, "nothing")
	if got.status != lacks.status || got.status == http.StatusOK {
		t.Errorf("a task beside calls foo and gets %d %s, want what a name that the realm lacks gets, %d %s", got.status, got.body, lacks.status, lacks.body)
	}
}

// A start whose serve gives a name that the realm holds is refused, whatever
// kind the name is, and so is NewDaemon of a name that a live task serves.
func TestATakenNameRefusesTheStartOfAServingTask(t *testing.T) {
	f := newServeFixture(t)
	f.restart(t, map[string]map[string]any{f.a: {"own": map[string]string{"bot": "b/inbox", "kept": ""}}})
	root := rootCaller(f.l)
	f.daemonLive(t, f.daemon)
	callOK(t, root, taskSvc+"/NewDaemon", serveBody("first", "daemons"))
	spawnIn(t, root, servingBody("a", "tasks"))
	waitFor(t, func() bool { return started(f.fr) == 3 })
	n := started(f.fr)
	for _, name := range []string{"test.B", "bot", "daemons", "tasks"} {
		a := mustCall(t, root, "POST", taskSvc+"/Spawn", servingBody("a", "free", name))
		wantCodeOf(t, a, http.StatusConflict, "already_exists")
	}
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/NewDaemon", serveBody("second", "tasks")), http.StatusConflict, "already_exists")
	if started(f.fr) != n {
		t.Errorf("a refused start started a task")
	}
	if slices.Contains(nameList(showOf(t, root, "a")), "free") {
		t.Errorf("a refused start left the name free in a")
	}
	// A name that nothing serves, in an inward name with the empty target, is
	// no clash.
	spawnIn(t, root, servingBody("a", "kept"))
}

// Of two starts of one name at once, one alone passes: the start in flight
// holds the name.
func TestOfTwoStartsOfOneNameAtOnceOnePasses(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.daemonLive(t, f.daemon)
	entered, release := f.holdStart()
	first := make(chan answer, 1)
	go func() { first <- mustCall(t, root, "POST", taskSvc+"/Spawn", servingBody("a", "foo")) }()
	awaitStart(t, entered)
	second := mustCall(t, root, "POST", taskSvc+"/Spawn", servingBody("a", "foo"))
	daemon := mustCall(t, root, "POST", taskSvc+"/NewDaemon", serveBody("late", "foo"))
	release()
	wantCodeOf(t, second, http.StatusConflict, "already_exists")
	wantCodeOf(t, daemon, http.StatusConflict, "already_exists")
	if a := <-first; a.status != http.StatusOK {
		t.Fatalf("the first start answers %d %s", a.status, a.body)
	}
}

// The names of a task count toward the bound on the names of its realm.
func TestTheNamesOfATaskCountTowardTheBound(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	bind := map[string]string{}
	for i := 0; i < maxNames-3; i++ {
		bind[fmt.Sprintf("m%d", i)] = "test.B"
	}
	callOK(t, root, realmSvc+"/Bind", fmt.Sprintf(`{"realm":"a","bind":%s}`, jsonOf(bind)))
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Spawn", servingBody("a", "x", "y")), http.StatusBadRequest, "invalid_argument")
	spawnIn(t, root, servingBody("a", "x"))
	if got := len(nameList(showOf(t, root, "a"))); got != maxNames {
		t.Fatalf("a holds %d names, want %d", got, maxNames)
	}
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"a","bind":{"z":"test.B"}}`), http.StatusBadRequest, "invalid_argument")
}

// A name is a name of the task's realm from the accept of the start: the
// realm lends it, and a call before the task binds answers unavailable.
func TestTheNameOfATaskInItsStartIsAName(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.daemonLive(t, f.daemon)
	caller := spawnIn(t, root, `{"realm":"a","image":"img"}`)
	entered, release := f.holdStart()
	made := make(chan answer, 1)
	go func() { made <- mustCall(t, root, "POST", taskSvc+"/Spawn", servingBody("a", "foo")) }()
	awaitStart(t, entered)
	before := f.callName(t, caller, "foo")
	below := mustCall(t, root, "POST", realmSvc+"/New", `{"name":"a/sub","bind":["foo"]}`)
	release()
	<-made
	wantCodeOf(t, before, http.StatusServiceUnavailable, "unavailable")
	if below.status != http.StatusOK {
		t.Errorf("New of a realm below with foo answers %d %s", below.status, below.body)
	}
}

// A start that the Runner refuses leaves no name in the realm.
func TestAServingTaskThatFailsToStartLeavesNoName(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.daemonLive(t, f.daemon)
	f.fr.mu.Lock()
	f.fr.onStart = func(s runner.StartInput) error {
		if s.Serve {
			return service.Errorf(service.InvalidArgument, "the fake refuses")
		}
		return nil
	}
	f.fr.mu.Unlock()
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Spawn", servingBody("a", "foo")), http.StatusBadRequest, "invalid_argument")
	if slices.Contains(nameList(showOf(t, root, "a")), "foo") {
		t.Errorf("a holds foo after a start that failed")
	}
}

// A name that a realm directly below takes during the start of a task stays
// when the start fails, as a name that nothing serves, also after a restart. A
// later task serves it again.
func TestAFailedStartKeepsTheNameThatARealmBelowTook(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.daemonLive(t, f.daemon)
	in, out := make(chan struct{}), make(chan struct{})
	f.fr.mu.Lock()
	f.fr.onStart = func(s runner.StartInput) error {
		if !s.Serve {
			return nil
		}
		close(in)
		<-out
		return service.Errorf(service.InvalidArgument, "the fake refuses")
	}
	f.fr.mu.Unlock()
	made := make(chan answer, 1)
	go func() { made <- mustCall(t, root, "POST", taskSvc+"/Spawn", servingBody("a", "foo")) }()
	select {
	case <-in:
	case <-time.After(5 * time.Second):
		t.Fatal("no serving task reached the Runner")
	}
	newNamed(t, root, `{"name":"a/c","bind":["foo"]}`)
	close(out)
	wantCodeOf(t, <-made, http.StatusBadRequest, "invalid_argument")
	f.fr.mu.Lock()
	f.fr.onStart = nil
	f.fr.mu.Unlock()
	f.restart(t, nil)
	root = rootCaller(f.l)
	if got := sourceOfName(t, root, "a", "foo"); got != NothingServes {
		t.Errorf("the source of foo is %q", got)
	}
	inC := spawnIn(t, root, `{"realm":"a/c","image":"img"}`)
	wantCodeOf(t, f.callName(t, inC, "foo"), http.StatusServiceUnavailable, "unavailable")
	task := spawnIn(t, root, servingBody("a", "foo"))
	f.serveTask(t, task, "foo")
	wantAnswer(t, f.callName(t, inC, "foo"), `{"ok":true}`)
}

// A call of a task's name dials NAME.sock in the task's directory serve, with
// the served name, the path of the caller and the facts of the task's realm.
func TestACallReachesTheSocketOfAServingTask(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.daemonLive(t, f.daemon)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a","attrs":{"`+FactsAttr+`":"enabled"}}`)
	task := spawnIn(t, root, servingBody("a", "foo"))
	below := newNamed(t, root, `{"name":"a/c","bind":["foo"]}`)
	if !slices.ContainsFunc(f.fr.started(), func(s runner.StartInput) bool { return s.ID == task && s.Serve }) {
		t.Fatalf("the Runner started no task %s with serve", task)
	}
	inA, inC := spawnIn(t, root, `{"realm":"a","image":"img"}`), spawnIn(t, root, `{"realm":"a/c","image":"img"}`)
	wantCodeOf(t, f.callName(t, inA, "foo"), http.StatusServiceUnavailable, "unavailable")
	s := f.serveTask(t, task, "foo")
	wantAnswer(t, f.callName(t, inA, "foo"), `{"ok":true}`)
	wantAnswer(t, f.callName(t, inC, "foo"), `{"ok":true}`)
	calls := s.calls()
	if len(calls) != 2 || calls[0].path != "/foo/Call" {
		t.Fatalf("the server got %v", calls)
	}
	if calls[0].scope == calls[1].scope || !strings.Contains(calls[1].scope, below) {
		t.Errorf("the server got the scopes %q and %q", calls[0].scope, calls[1].scope)
	}
	h, ok := f.l.serverCall(token(f.a, "foo"), nil).(*serverCall)
	if !ok || h.task != task || h.key != (serveKey{f.a, "foo"}) || !h.facts {
		t.Errorf("the call is %+v", h)
	}
}

// The name of a task goes when the task ends, but for a name that a realm
// below holds, which stays as one that nothing serves. A second task serves it
// again. The ended task serves nothing, though its record stays.
func TestTheNameOfATaskGoesWhenTheTaskEnds(t *testing.T) {
	for how, end := range map[string]func(t *testing.T, f *serveFixture, root caller, task string){
		"a stop": func(t *testing.T, f *serveFixture, root caller, task string) {
			callOK(t, root, taskSvc+"/Stop", `{"task":"`+task+`"}`)
		},
		"an exit": func(t *testing.T, f *serveFixture, root caller, task string) {
			code := 0
			endRun(f.fr, task, "exited", &code)
			if err := f.l.reconcile(context.Background()); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(how, func(t *testing.T) {
			f := newServeFixture(t)
			root := rootCaller(f.l)
			f.daemonLive(t, f.daemon)
			task := spawnIn(t, root, servingBody("a", "held", "free"))
			newNamed(t, root, `{"name":"a/c","bind":["held"]}`)
			inC := spawnIn(t, root, `{"realm":"a/c","image":"img"}`)
			end(t, f, root, task)
			names := nameList(showOf(t, root, "a"))
			if !slices.Contains(names, "held") || slices.Contains(names, "free") {
				t.Fatalf("after the end a holds %v, want held and not free", names)
			}
			if got := sourceOfName(t, root, "a", "held"); got != NothingServes {
				t.Errorf("the source of held is %q", got)
			}
			wantCodeOf(t, f.callName(t, inC, "held"), http.StatusServiceUnavailable, "unavailable")
			if got := callOK(t, root, taskSvc+"/Show", `{"task":"`+task+`"}`)["serve"]; jsonOf(got) != `["held","free"]` {
				t.Errorf("the ended task shows serve %s", jsonOf(got))
			}
			again := spawnIn(t, root, servingBody("a", "held"))
			f.serveTask(t, again, "held")
			wantAnswer(t, f.callName(t, inC, "held"), `{"ok":true}`)
			// The realm below restores with the name of an ended task.
			callOK(t, root, taskSvc+"/Stop", `{"task":"`+again+`"}`)
			f.restores(t, "a/c", "after the end of a task that served a name that a/c holds")
		})
	}
}

// A serving task that runs through a restart of the Linker keeps its names,
// and calls reach it.
func TestAServingTaskKeepsItsNamesThroughARestart(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.daemonLive(t, f.daemon)
	task := spawnIn(t, root, servingBody("a", "foo"))
	newNamed(t, root, `{"name":"a/c","bind":["foo"]}`)
	inC := spawnIn(t, root, `{"realm":"a/c","image":"img"}`)
	f.restart(t, nil)
	root = rootCaller(f.l)
	if !slices.Contains(nameList(showOf(t, root, "a")), "foo") {
		t.Fatalf("a lost foo at the restart")
	}
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Spawn", servingBody("a", "foo")), http.StatusConflict, "already_exists")
	f.serveTask(t, task, "foo")
	wantAnswer(t, f.callName(t, inC, "foo"), `{"ok":true}`)
}

// A serving task that ended while no Linker ran serves nothing, and a realm
// below that holds its name restores, also after one more restart.
func TestAServingTaskThatEndedWhileTheLinkerWasAwayLeavesItsNameToTheRealmBelow(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.daemonLive(t, f.daemon)
	task := spawnIn(t, root, servingBody("a", "held", "free"))
	newNamed(t, root, `{"name":"a/c","bind":["held"]}`)
	code := 0
	endRun(f.fr, task, "exited", &code)
	for range 2 {
		f.restart(t, nil)
		root = rootCaller(f.l)
		names := nameList(showOf(t, root, "a"))
		if !slices.Contains(names, "held") || slices.Contains(names, "free") {
			t.Fatalf("a holds %v, want held and not free", names)
		}
		if !slices.Contains(nameList(showOf(t, root, "a/c")), "held") {
			t.Fatalf("a/c lost held")
		}
	}
}

// An attached task serves as a detached one does.
func TestRunServes(t *testing.T) {
	f := newServeFixture(t)
	socket := filepath.Join(t.TempDir(), "root.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(f.l.Root(), nil)
	go srv.Serve(f.l.Listener(ln))
	t.Cleanup(func() { srv.Close() })
	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	go io.WriteString(pw, servingBody("a", "foo")+"\n")
	resp := runCall(t, socket, pr)
	id := resp.Header.Get(TaskHeader)
	if resp.StatusCode != http.StatusOK || id == "" {
		t.Fatalf("Run answers %d", resp.StatusCode)
	}
	if !slices.Contains(nameList(showOf(t, rootCaller(f.l), "a")), "foo") {
		t.Errorf("a does not hold foo")
	}
	if _, err := os.Stat(filepath.Join(f.dir, id, "serve")); err != nil {
		t.Errorf("the task has no directory serve: %v", err)
	}
	if !slices.ContainsFunc(f.fr.started(), func(s runner.StartInput) bool { return s.ID == id && s.Serve }) {
		t.Errorf("the start of Run got no serve")
	}
}

// Show of the realm gives the source of a task's name as the task, and Show of
// the task its names.
func TestShowGivesTheTaskThatServesAName(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	task := spawnIn(t, root, servingBody("a", "foo"))
	if got := sourceOfName(t, root, "a", "foo"); got != "task "+task {
		t.Errorf("the source is %q, want task %s", got, task)
	}
	if got := callOK(t, root, taskSvc+"/Show", `{"task":"`+task+`"}`)["serve"]; jsonOf(got) != `["foo"]` {
		t.Errorf("Show of the task gives serve %s", jsonOf(got))
	}
	if got, ok := callOK(t, root, taskSvc+"/Wait", `{"task":"`+task+`"}`)["serve"]; ok {
		t.Errorf("Wait of the task gives serve %s", jsonOf(got))
	}
}

// The name goes when a stop is accepted, before the stop lands: a call of it
// finds nothing, and another task may serve it.
func TestTheNameOfATaskGoesWhenAStopIsAccepted(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.daemonLive(t, f.daemon)
	inA := spawnIn(t, root, `{"realm":"a","image":"img"}`)
	task := spawnIn(t, root, servingBody("a", "foo"))
	f.fr.mu.Lock()
	f.fr.notDone = true
	f.fr.mu.Unlock()
	if out := callOK(t, root, taskSvc+"/Stop", `{"task":"`+task+`"}`); out["done"] != false {
		t.Fatalf("Stop answered %v", out)
	}
	wantCodeOf(t, f.callName(t, inA, "foo"), http.StatusNotFound, "not_found")
	if slices.Contains(nameList(showOf(t, root, "a")), "foo") {
		t.Errorf("a holds foo after the accept of the stop")
	}
	spawnIn(t, root, servingBody("a", "foo"))
	f.fr.mu.Lock()
	f.fr.notDone = false
	f.fr.mu.Unlock()
}

// A task that a daemon starts serves the daemon's names, and takes none of its
// own: its record holds none, and the realm gives the daemon as the source.
func TestATaskOfADaemonTakesNoNamesOfItsOwn(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	callOK(t, root, taskSvc+"/NewDaemon", serveBody("srv2", "foo"))
	waitFor(t, func() bool { return started(f.fr) == 2 })
	i := slices.IndexFunc(f.fr.started(), func(s runner.StartInput) bool { return s.Serve })
	id := f.fr.started()[i].ID
	waitFor(t, func() bool { return sourceOfName(t, root, "a", "foo") == "daemon srv2" })
	if got, ok := readRecordMap(t, f.l, id)["serve"]; ok {
		t.Errorf("the record of the daemon's task holds serve %v", got)
	}
}

// A Remove can find the task ended before the Linker has seen the end. The
// names then go as at an end.
func TestARemoveOfAServingTaskKeepsANameThatARealmBelowHolds(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.daemonLive(t, f.daemon)
	task := spawnIn(t, root, servingBody("a", "held", "free"))
	newNamed(t, root, `{"name":"a/c","bind":["held"]}`)
	code := 0
	endRun(f.fr, task, "exited", &code)
	callOK(t, root, taskSvc+"/Remove", `{"task":"`+task+`"}`)
	names := nameList(showOf(t, root, "a"))
	if !slices.Contains(names, "held") || slices.Contains(names, "free") {
		t.Errorf("a holds %v, want held and not free", names)
	}
	f.restores(t, "a/c", "after Remove of a task that served a name that a/c holds")
}

// A serving task that reconcile holds keeps its names in its realm: a Bind of
// one of them in the realm is refused.
func TestReconcileThatHoldsAServingTaskKeepsItsNames(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	task := spawnIn(t, root, servingBody("a", "foo"))
	f.fr.set(task, runAnswer{run: runner.Task{ID: task, Parent: "zzzzzzzz", State: "running"}})
	if err := f.l.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"a","bind":{"foo":"test.B"}}`), http.StatusConflict, "already_exists")
	// A restart holds the task again, and keeps the name.
	f.restart(t, nil)
	wantCodeOf(t, mustCall(t, rootCaller(f.l), "POST", realmSvc+"/Bind", `{"realm":"a","bind":{"foo":"test.B"}}`), http.StatusConflict, "already_exists")
}

// A start whose record cannot be written leaves no name in the realm, though
// the Runner never heard of the task.
func TestAServingTaskWhoseRecordCannotBeWrittenLeavesNoName(t *testing.T) {
	f := newServeFixture(t)
	var on atomic.Bool
	f.restartHooked(t, nil, func(c *Config) {
		c.storeFault = func(op, _ string) error {
			if on.Load() && op == "write" {
				return errors.New("no space left on device")
			}
			return nil
		}
	})
	root := rootCaller(f.l)
	on.Store(true)
	if a := mustCall(t, root, "POST", taskSvc+"/Spawn", servingBody("a", "foo")); a.status == http.StatusOK {
		t.Fatalf("Spawn answers %d %s", a.status, a.body)
	}
	if slices.Contains(nameList(showOf(t, root, "a")), "foo") {
		t.Errorf("a holds foo after a start that failed")
	}
}

// A Stop that cannot record the end of a serving task changes no record of the
// realm, and the task serves on.
func TestAStopThatFailsChangesNoRecordOfTheRealm(t *testing.T) {
	f := newServeFixture(t)
	var on atomic.Bool
	var task atomic.Value
	task.Store("")
	f.restartHooked(t, nil, func(c *Config) {
		c.storeFault = func(op, id string) error {
			if on.Load() && op == "write" && id == task.Load() {
				return errors.New("no space left on device")
			}
			return nil
		}
	})
	root := rootCaller(f.l)
	task.Store(spawnIn(t, root, servingBody("a", "foo")))
	newNamed(t, root, `{"name":"a/c","bind":["foo"]}`)
	before := readRecordMap(t, f.l, f.a)["own"]
	on.Store(true)
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Stop", `{"task":"`+task.Load().(string)+`"}`), http.StatusInternalServerError, "internal")
	if after := readRecordMap(t, f.l, f.a)["own"]; !reflect.DeepEqual(before, after) {
		t.Errorf("the inward names in the record of a went from %v to %v", before, after)
	}
	if got := sourceOfName(t, root, "a", "foo"); got != "task "+task.Load().(string) {
		t.Errorf("the source of foo is %q", got)
	}
}

// An inward name, of a realm or of the root, may lead to a name that a task
// serves. It answers unavailable between two such tasks, and a restart keeps it.
func TestAnInwardNameLeadsToTheNameOfATask(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.daemonLive(t, f.daemon)
	newNamed(t, root, `{"name":"a/c"}`)
	inA := spawnIn(t, root, `{"realm":"a","image":"img"}`)
	task := spawnIn(t, root, servingBody("a/c", "foo"))
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a","bind":{"in":"c/foo"}}`)
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"top":"a/c/foo"}}`)
	served := func() {
		t.Helper()
		wantAnswer(t, f.callName(t, inA, "in"), `{"ok":true}`)
		wantAnswer(t, mustCall(t, rootCaller(f.l), "POST", "/top/Call", `{}`), `{"ok":true}`)
	}
	f.serveTask(t, task, "foo")
	served()
	callOK(t, root, taskSvc+"/Stop", `{"task":"`+task+`"}`)
	wantCodeOf(t, f.callName(t, inA, "in"), http.StatusServiceUnavailable, "unavailable")
	wantCodeOf(t, mustCall(t, root, "POST", "/top/Call", `{}`), http.StatusServiceUnavailable, "unavailable")
	f.serveTask(t, spawnIn(t, root, servingBody("a/c", "foo")), "foo")
	served()
	f.restart(t, nil)
	served()
}

// A Stop and a Remove that cannot write, into the realm's record, a name that a
// realm below holds are refused, and the realm keeps the name.
func TestAStopAndARemoveThatCannotKeepANameAreRefused(t *testing.T) {
	for _, verb := range []string{"Stop", "Remove"} {
		t.Run(verb, func(t *testing.T) {
			f := newServeFixture(t)
			var on atomic.Bool
			f.restartHooked(t, nil, func(c *Config) {
				c.storeFault = func(op, id string) error {
					if on.Load() && op == "write" && id == f.a {
						return errors.New("no space left on device")
					}
					return nil
				}
			})
			root := rootCaller(f.l)
			task := spawnIn(t, root, servingBody("a", "foo"))
			newNamed(t, root, `{"name":"a/c","bind":["foo"]}`)
			if verb == "Remove" {
				// The task ended, and the Linker has not seen the end.
				code := 0
				endRun(f.fr, task, "exited", &code)
			}
			on.Store(true)
			wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/"+verb, `{"task":"`+task+`"}`), http.StatusInternalServerError, "internal")
			if got := sourceOfName(t, root, "a", "foo"); got != "task "+task {
				t.Errorf("the source of foo is %q", got)
			}
			on.Store(false)
			callOK(t, root, taskSvc+"/"+verb, `{"task":"`+task+`"}`)
			f.restores(t, "a/c", "after "+verb+" of a task that served a name that a/c holds")
		})
	}
}
