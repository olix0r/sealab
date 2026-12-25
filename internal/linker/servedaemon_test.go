package linker

import (
	"context"
	"encoding/json"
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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// serveBody is the body of NewDaemon for a daemon in the realm a that serves
// names.
func serveBody(name string, serve ...string) string {
	return `{"name":"` + name + `","realm":"a","image":"img","args":["run"],"serve":["` + strings.Join(serve, `","`) + `"]}`
}

func jsonOf(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(data)
}

// bindAt binds NAME.sock in dir as a task does, with mode 0666, and answers
// each call with answer.
func bindAt(t *testing.T, dir, name, answer string) {
	t.Helper()
	p := filepath.Join(dir, name+".sock")
	ln, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	// The socket stays when the server closes, as that of a task does.
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	if err := os.Chmod(p, 0o666); err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, answer) })}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
}

// serveOf is the directory serve of the task.
func (d *daemonTest) serveOf(task string) string { return filepath.Join(d.dir, task, "serve") }

// callInbox calls inbox from a new task of the realm a.
func (d *daemonTest) callInbox() func() answer {
	d.t.Helper()
	c := socketCaller(socketOf(d.dir, spawnIn(d.t, d.root, `{"realm":"a","image":"img"}`)))
	return func() answer {
		d.t.Helper()
		return mustCall(d.t, c, "POST", "/inbox/Call", `{}`)
	}
}

func wantAnswer(t *testing.T, a answer, body string) {
	t.Helper()
	if a.status != http.StatusOK || string(a.body) != body {
		t.Fatalf("the call answers %d %s, want %s", a.status, a.body, body)
	}
}

func wantNoDirectory(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s is there: %v", path, err)
	}
}

// Each refusal of NewDaemon that serve causes, with its code.
func TestNewDaemonRefusesAServeThatBreaksARule(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.restart(t, map[string]map[string]any{f.a: {"own": map[string]string{"bot": "b/inbox", "kept": ""}}})
	root = rootCaller(f.l)
	callOK(t, root, taskSvc+"/NewDaemon", serveBody("first", "taken"))
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a","bind":{"/s/x":"/test.A"}}`)
	for _, c := range []struct {
		what, body string
		status     int
		code       string
	}{
		{"serve with cron", `{"name":"x1","realm":"a","image":"img","serve":["x"],"cron":"0 3 * * *"}`, http.StatusBadRequest, "invalid_argument"},
		{"a name twice", serveBody("x2", "x", "x"), http.StatusBadRequest, "invalid_argument"},
		{"no service name", serveBody("x3", "Bad Name"), http.StatusBadRequest, "invalid_argument"},
		{"an empty name", serveBody("x4", ""), http.StatusBadRequest, "invalid_argument"},
		{"a name that is read as a path of the system", serveBody("x5", "sealab.task"), http.StatusBadRequest, "invalid_argument"},
		{"a name that is read as a path of the telemetry service", serveBody("x6", "sealab.telemetry.read"), http.StatusBadRequest, "invalid_argument"},
		{"a name that the maker bound", serveBody("x7", "test.B"), http.StatusConflict, "already_exists"},
		{"an inward name", serveBody("x8", "bot"), http.StatusConflict, "already_exists"},
		{"a name that another daemon serves", serveBody("x9", "taken"), http.StatusConflict, "already_exists"},
		{"a name with a bind below it", serveBody("x10", "s"), http.StatusConflict, "already_exists"},
	} {
		wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/NewDaemon", c.body), c.status, c.code)
		if ds := callOK(t, root, taskSvc+"/ListDaemons", `{}`)["daemons"].([]any); len(ds) != 2 {
			t.Fatalf("after %s the daemons are %v, want the two of the fixture and the first", c.what, ds)
		}
	}
	// A name that nothing serves, in an inward name with the empty target, is
	// no clash: it is the same name.
	callOK(t, root, taskSvc+"/NewDaemon", serveBody("second", "kept"))
}

// The new names count toward the maxNames of the realm, with the names that its
// maker bound and its inward names.
func TestNewDaemonCountsItsNamesTowardTheBound(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	bind := map[string]string{}
	for i := 0; i < maxNames-4; i++ {
		bind[fmt.Sprintf("m%d", i)] = "test.B"
	}
	callOK(t, root, realmSvc+"/Bind", fmt.Sprintf(`{"realm":"a","bind":%s}`, jsonOf(bind)))
	if got := len(nameList(showOf(t, root, "a"))); got != maxNames-4+2 {
		t.Fatalf("a holds %d names", got)
	}
	// a holds 65 names: one more than the bound is refused.
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/NewDaemon", serveBody("over", "s1", "s2", "s3")), http.StatusBadRequest, "invalid_argument")
	callOK(t, root, taskSvc+"/NewDaemon", serveBody("fits", "s1", "s2"))
	if got := len(nameList(showOf(t, root, "a"))); got != maxNames {
		t.Fatalf("a holds %d names, want %d", got, maxNames)
	}
}

// A task of a daemon that serves has the directory serve of its own, with its
// mode, before the Linker asks the Runner for it. The daemon has none.
func TestATaskOfADaemonThatServesHasItsOwnDirectoryAndTheMount(t *testing.T) {
	f := newServeFixture(t)
	var mount os.FileInfo
	var mountErr error
	f.fr.mu.Lock()
	f.fr.onStart = func(in runner.StartInput) error {
		if in.Serve {
			mount, mountErr = os.Lstat(filepath.Join(f.dir, in.ID, "serve"))
		}
		return nil
	}
	f.fr.mu.Unlock()
	root := rootCaller(f.l)
	id := callOK(t, root, taskSvc+"/NewDaemon", serveBody("srv2", "inbox", "admin"))["id"].(string)
	wantNoDirectory(t, filepath.Join(f.dir, id, "serve"))
	shown := callOK(t, root, taskSvc+"/ShowDaemon", `{"daemon":"srv2","realm":"a"}`)
	if got := fmt.Sprint(shown["serve"]); got != "[inbox admin]" {
		t.Errorf("Show of the daemon gives serve %s", got)
	}
	if got := fmt.Sprint(callOK(t, root, taskSvc+"/ListDaemons", `{}`)["daemons"]); !strings.Contains(got, "serve:[inbox admin]") {
		t.Errorf("ListDaemons gives %s", got)
	}
	if got, _ := readRecordMap(t, f.l, id)["serve"].([]any); len(got) != 2 {
		t.Errorf("the record of the daemon holds serve %v", got)
	}
	waitFor(t, func() bool {
		f.fr.mu.Lock()
		defer f.fr.mu.Unlock()
		return (mount != nil || mountErr != nil) && len(f.fr.starts) == 2
	})
	f.fr.mu.Lock()
	defer f.fr.mu.Unlock()
	if mountErr != nil || !mount.IsDir() || mount.Mode().Perm() != 0o777 {
		t.Errorf("at the start of the task its directory serve is %v, %v; want a directory of mode 0777", mount, mountErr)
	}
	if i := slices.IndexFunc(f.fr.starts, func(s runner.StartInput) bool { return s.Serve }); i < 0 || len(f.fr.starts) != 2 {
		t.Errorf("the tasks started as %+v, want the task of the daemon that serves with serve, and the other without", f.fr.starts)
	}
}

// A daemon without names passes no serve and makes no directory.
func TestADaemonThatServesNothingMakesNoDirectoryAndNoMount(t *testing.T) {
	d := newDaemonTest(t)
	id := d.make("plain", "")
	ids := d.starts(1)
	if s := d.fr.started()[0]; s.Serve {
		t.Errorf("the task started as %+v, want no serve", s)
	}
	for _, p := range []string{filepath.Join(d.dir, id, "serve"), filepath.Join(d.dir, ids[0], "serve")} {
		if _, err := os.Lstat(p); err == nil {
			t.Errorf("%s exists", p)
		}
	}
	if got := d.show("plain")["serve"]; got != nil {
		t.Errorf("Show gives serve %v", got)
	}
}

// fillServe puts what a task may leave in the directory: a file, a directory
// with a file, and an empty directory of mode 0000. As root, also a directory
// of mode 0000 with a file in it.
func fillServe(t *testing.T, dir string) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(dir, "inbox.sock"), []byte("x"), 0o666))
	must(os.MkdirAll(filepath.Join(dir, "sub", "deep"), 0o755))
	must(os.WriteFile(filepath.Join(dir, "sub", "deep", "f"), []byte("x"), 0o600))
	must(os.Symlink("/", filepath.Join(dir, "link")))
	must(os.Mkdir(filepath.Join(dir, "closed"), 0))
	if os.Geteuid() == 0 {
		must(os.MkdirAll(filepath.Join(dir, "locked"), 0o755))
		must(os.WriteFile(filepath.Join(dir, "locked", "f"), []byte("x"), 0o600))
		must(os.Chmod(filepath.Join(dir, "locked"), 0))
	}
}

func entriesOf(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

// A call reaches the socket in the directory of the daemon's live task. Each
// task starts with an empty directory, and a task that ended has none.
func TestACallReachesTheSocketOfTheLiveTaskOfTheDaemon(t *testing.T) {
	d := newDaemonTest(t)
	id := d.make("srv", `,"serve":["inbox"]`)
	first := d.starts(1)[0]
	call := d.callInbox()
	bindAt(t, d.serveOf(first), "inbox", "first")
	wantAnswer(t, call(), "first")
	d.end(first, runner.StateExited, nil)
	d.clk.waitWaits(t, 1)
	wantNoDirectory(t, filepath.Join(d.dir, first))
	d.clk.advance(time.Second)
	second := d.starts(3)[2]
	if got := entriesOf(t, d.serveOf(second)); len(got) != 0 {
		t.Fatalf("the directory of the second task holds %v", got)
	}
	bindAt(t, d.serveOf(second), "inbox", "second")
	wantAnswer(t, call(), "second")
	wantNoDirectory(t, filepath.Join(d.dir, id, "serve"))
}

// Between two runs, and while the Runner starts the next task, a call answers
// that the server cannot be reached. For a stopped daemon it answers that no
// task serves the name.
func TestACallWithNoSocketToReachAnswersUnavailable(t *testing.T) {
	d := newDaemonTest(t)
	d.make("srv", `,"serve":["inbox"]`)
	first := d.starts(1)[0]
	call := d.callInbox()
	unreached := func(when, message string) {
		t.Helper()
		a := call()
		wantCodeOf(t, a, http.StatusServiceUnavailable, "unavailable")
		wantMessage(t, a, message)
	}
	// A process that the task left behind still listens.
	bindAt(t, d.serveOf(first), "inbox", "first")
	d.end(first, runner.StateExited, nil)
	d.clk.waitWaits(t, 1)
	unreached("between two runs", "the service cannot be reached")
	entered, release := make(chan string, 1), make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	// A test that fails holds no start: the Linker's Close waits for it.
	t.Cleanup(free)
	d.fr.mu.Lock()
	d.fr.onStart = func(in runner.StartInput) error {
		entered <- in.ID
		<-release
		return nil
	}
	d.fr.mu.Unlock()
	d.clk.advance(time.Second)
	second := <-entered
	unreached("during the start", "the service cannot be reached")
	bindAt(t, d.serveOf(second), "inbox", "second")
	wantAnswer(t, call(), "second")
	free()
	d.starts(3)
	d.fr.mu.Lock()
	d.fr.onStart = nil
	d.fr.mu.Unlock()
	d.call("StopDaemon", "srv")
	unreached("after the stop", goneServer)
}

// The Linker removes a task's directory when it accepts the stop, before the
// Runner ends the task. A call in between answers that the server cannot be
// reached, and after the stop the next task answers.
func TestACallWhileTheTaskOfTheDaemonStopsAnswersUnavailable(t *testing.T) {
	d := newDaemonTest(t)
	d.make("srv", `,"serve":["inbox"]`)
	first := d.starts(1)[0]
	call := d.callInbox()
	bindAt(t, d.serveOf(first), "inbox", "first")
	wantAnswer(t, call(), "first")
	entered, release := make(chan struct{}), make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	// A test that fails holds no stop: the Linker's Close waits for it.
	t.Cleanup(free)
	d.fr.mu.Lock()
	d.fr.beforeStop = func(id string) {
		if id == first {
			close(entered)
			<-release
		}
	}
	d.fr.mu.Unlock()
	stopped := make(chan error, 1)
	go func() {
		a, err := d.root("POST", taskSvc+"/Stop", `{"task":"`+first+`"}`)
		if err == nil && a.status != http.StatusOK {
			err = fmt.Errorf("Stop answers %d %s", a.status, a.body)
		}
		stopped <- err
	}()
	<-entered
	a := call()
	wantCodeOf(t, a, http.StatusServiceUnavailable, "unavailable")
	wantMessage(t, a, "the service cannot be reached")
	free()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		d.clk.advance(time.Second)
		return len(d.fr.started()) == 3
	})
	second := d.starts(3)[2]
	bindAt(t, d.serveOf(second), "inbox", "second")
	wantAnswer(t, call(), "second")
}

// The end of a task removes its directory, whatever the task left in serve.
func TestTheDirectoryOfATaskGoesWhateverItsServeHolds(t *testing.T) {
	for _, what := range []string{"files", "a closed serve"} {
		t.Run(what, func(t *testing.T) {
			if what == "a closed serve" && os.Geteuid() == 0 {
				t.Skip("root removes what a plain user cannot")
			}
			d := newDaemonTest(t)
			d.make("srv", `,"serve":["inbox"]`)
			id := d.starts(1)[0]
			fillServe(t, d.serveOf(id))
			if what == "a closed serve" {
				if err := os.Chmod(d.serveOf(id), 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.Chmod(d.serveOf(id), 0o700) })
			}
			d.end(id, runner.StateExited, nil)
			d.clk.waitWaits(t, 1)
			wantNoDirectory(t, filepath.Join(d.dir, id))
		})
	}
}

// A restore removes the directory of a task that ended while no Linker ran,
// also when the task closed its serve.
func TestARestoreRemovesTheDirectoryOfATaskThatClosedItsServe(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes what a plain user cannot")
	}
	d := newDaemonTest(t)
	d.make("srv", `,"serve":["inbox"]`)
	id := d.starts(1)[0]
	fillServe(t, d.serveOf(id))
	if err := os.Chmod(d.serveOf(id), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(d.serveOf(id), 0o700) })
	if err := d.l.Close(); err != nil {
		t.Fatal(err)
	}
	endRun(d.fr, id, runner.StateExited, nil)
	d.restart()
	wantNoDirectory(t, filepath.Join(d.dir, id))
}

// isStopOf matches the Runner's Stop of the task id in the call log.
func isStopOf(id string) func(string) bool {
	return func(call string) bool { return strings.HasPrefix(call, "Stop ") && strings.HasSuffix(call, " "+id) }
}

// oldForm leaves what a Linker that gave each daemon one directory serve leaves:
// that directory, with a socket and a directory that the task made.
func oldForm(t *testing.T, d *daemonTest, daemon string) string {
	t.Helper()
	shared := filepath.Join(d.dir, daemon, "serve")
	if err := os.MkdirAll(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	fillServe(t, shared)
	if err := os.Remove(filepath.Join(shared, "inbox.sock")); err != nil {
		t.Fatal(err)
	}
	bindAt(t, shared, "inbox", "old")
	return shared
}

// A task of a daemon that runs at a restore with the daemon's directory serve
// has its socket there. The Linker stops it, removes the directory, and starts
// a task with a directory of its own. No task starts while a Stop fails.
func TestARestoreOfTheOldFormReplacesTheTaskThatRuns(t *testing.T) {
	d := newDaemonTest(t)
	id := d.make("srv", `,"serve":["inbox"]`)
	first := d.starts(1)[0]
	if err := d.l.Close(); err != nil {
		t.Fatal(err)
	}
	shared := oldForm(t, d, id)
	d.fr.mu.Lock()
	d.fr.stopErr = service.Errorf(service.Unavailable, "the Runner is away")
	d.fr.mu.Unlock()
	d.restart()
	waitFor(t, func() bool { return slices.ContainsFunc(d.fr.callLog(), isStopOf(first)) })
	if n := len(d.fr.started()); n != 1 {
		t.Fatalf("the Runner had %d starts while the old task runs", n)
	}
	d.fr.mu.Lock()
	d.fr.stopErr = nil
	d.fr.mu.Unlock()
	// The next start waits as after any run, when the stop lands late.
	waitFor(t, func() bool {
		d.clk.advance(time.Second)
		return len(d.fr.started()) == 2
	})
	second := d.starts(2)[1]
	wantNoDirectory(t, shared)
	call := d.callInbox()
	bindAt(t, d.serveOf(second), "inbox", "new")
	wantAnswer(t, call(), "new")
}

// The daemon's directory serve goes at a restore also when no task of the
// daemon runs.
func TestARestoreOfTheOldFormRemovesTheDirectoryOfADaemonWithNoTask(t *testing.T) {
	d := newDaemonTest(t)
	id := d.make("srv", `,"serve":["inbox"]`)
	d.starts(1)
	d.call("StopDaemon", "srv")
	if err := d.l.Close(); err != nil {
		t.Fatal(err)
	}
	shared := oldForm(t, d, id)
	d.restart()
	waitFor(t, func() bool {
		_, err := os.Lstat(shared)
		return errors.Is(err, os.ErrNotExist)
	})
}

// serveBelow makes a daemon in a that serves inbox and other, and a realm a/c
// below a that holds inbox.
func serveBelow(t *testing.T, f *serveFixture) (root caller, daemon, c string) {
	t.Helper()
	root = rootCaller(f.l)
	daemon = callOK(t, root, taskSvc+"/NewDaemon", serveBody("srv2", "inbox", "other"))["id"].(string)
	c = newNamed(t, root, `{"name":"a/c"}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a/c","bind":{"inbox":"inbox"}}`)
	return root, daemon, c
}

// A name that a realm below holds stays when its daemon goes, with the empty
// target; a name that none holds goes with it.
func TestRemoveDaemonKeepsANameThatARealmBelowHolds(t *testing.T) {
	f := newServeFixture(t)
	root, _, c := serveBelow(t, f)
	if got := nameList(showOf(t, root, "a")); !slices.Contains(got, "inbox") || !slices.Contains(got, "other") {
		t.Fatalf("a holds %v, want the served names among them", got)
	}
	callOK(t, root, taskSvc+"/RemoveDaemon", `{"daemon":"srv2","realm":"a"}`)
	got := nameList(showOf(t, root, "a"))
	if !slices.Contains(got, "inbox") || slices.Contains(got, "other") {
		t.Errorf("after the removal a holds %v, want inbox kept and other gone", got)
	}
	own, _ := readRecordMap(t, f.l, f.a)["own"].(map[string]any)
	if v, ok := own["inbox"]; !ok || v != "" || len(own) != 1 {
		t.Errorf("the record of a holds the inward names %v, want inbox with the empty target", own)
	}
	if !slices.Contains(nameList(showOf(t, root, "a/c")), "inbox") {
		t.Errorf("the realm below lost inbox")
	}
	// The realm below keeps the name through a restart, and the name answers
	// unavailable.
	f.restart(t, nil)
	root = rootCaller(f.l)
	id := spawnIn(t, root, `{"realm":"a/c","image":"img"}`)
	a := mustCall(t, socketCaller(socketOf(f.dir, id)), "POST", "/inbox/Call", `{}`)
	wantCodeOf(t, a, http.StatusServiceUnavailable, "unavailable")
	_ = c
}

// The daemon that serves the kept name again gets no already_exists, and the
// entry and the served name count once.
func TestNewDaemonServesAKeptNameAgainAndItCountsOnce(t *testing.T) {
	f := newServeFixture(t)
	root, _, _ := serveBelow(t, f)
	callOK(t, root, taskSvc+"/RemoveDaemon", `{"daemon":"srv2","realm":"a"}`)
	// a holds 2 names of its maker and the kept one: fill it to the bound.
	bind := map[string]string{}
	for i := 0; i < maxNames-3; i++ {
		bind[fmt.Sprintf("m%d", i)] = "test.B"
	}
	callOK(t, root, realmSvc+"/Bind", fmt.Sprintf(`{"realm":"a","bind":%s}`, jsonOf(bind)))
	if got := len(nameList(showOf(t, root, "a"))); got != maxNames {
		t.Fatalf("a holds %d names, want %d", got, maxNames)
	}
	callOK(t, root, taskSvc+"/NewDaemon", serveBody("again", "inbox"))
	got := nameList(showOf(t, root, "a"))
	if len(got) != maxNames || strings.Count(strings.Join(got, " "), "inbox") != 1 {
		t.Errorf("a holds %d names %v, want inbox once", len(got), got)
	}
	// The name goes with the daemon that now serves it alone.
	callOK(t, root, taskSvc+"/RemoveDaemon", `{"daemon":"again","realm":"a"}`)
	if !slices.Contains(nameList(showOf(t, root, "a")), "inbox") {
		t.Errorf("the realm below holds inbox, and a lost it")
	}
}

// A daemon that is held at a restore keeps its names in its realm, for a Bind
// and for the count.
func TestAHeldDaemonKeepsItsNamesInItsRealm(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	held := callOK(t, root, taskSvc+"/NewDaemon", `{"name":"held","realm":"a/b","image":"img","serve":["y"]}`)["id"].(string)
	f.restart(t, map[string]map[string]any{
		f.daemon: {"serve": []string{"x"}},
		held:     {"cron": "bad cron"},
	})
	root = rootCaller(f.l)
	if ds := callOK(t, root, taskSvc+"/ListDaemons", `{}`)["daemons"].([]any); len(ds) != 1 {
		t.Fatalf("the daemons are %v, want the one that restores", ds)
	}
	if got := nameList(showOf(t, root, "a/b")); !slices.Contains(got, "y") || !slices.Contains(got, "x") {
		t.Fatalf("a/b holds %v, want x and y", got)
	}
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"a/b","bind":{"y":"test.B"}}`), http.StatusConflict, "already_exists")
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/NewDaemon", `{"name":"other","realm":"a/b","image":"img","serve":["y"]}`), http.StatusConflict, "already_exists")
}

// A restore refuses an inward name whose target is neither empty nor a path,
// and holds the realm. The form does not tell where the served name is, so a
// part before the last can be a served name with any part of a path.
func TestARestoreRefusesAnInwardTargetOfAnotherForm(t *testing.T) {
	for target, ok := range map[string]bool{"": true, "b/inbox": true, "nonsense": false, "B/inbox": true, "b/": false, "/inbox": false, "b/in/box": true, "b//box": false, "b/In/box": true, "b/..": false} {
		f := newServeFixture(t)
		f.restart(t, map[string]map[string]any{f.a: {"own": map[string]string{"bot": target}}})
		a := mustCall(t, rootCaller(f.l), "POST", realmSvc+"/Show", `{"realm":"a"}`)
		if ok != (a.status == http.StatusOK) {
			t.Errorf("a restore with the target %q answers %d %s, want held: %v", target, a.status, a.body, !ok)
		}
	}
}

// An exact Bind drops an inward name with the empty target only when no daemon
// of the realm serves it and no realm directly below holds it.
func TestAnExactBindDropsAnEmptyTargetOnlyWhenNothingServesOrHoldsIt(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	callOK(t, root, taskSvc+"/NewDaemon", serveBody("srv2", "e1"))
	c := newNamed(t, root, `{"name":"a/c"}`)
	// StopDaemon returns when the task has ended. A restore of a record that
	// says stopped ends it later, and the Bind is refused while it runs.
	callOK(t, root, taskSvc+"/StopDaemon", `{"daemon":"srv","realm":"a/b"}`)
	callOK(t, root, taskSvc+"/StopDaemon", `{"daemon":"srv2","realm":"a"}`)
	f.restart(t, map[string]map[string]any{
		f.a: {"own": map[string]string{"e1": "", "e2": "", "e3": ""}},
		c:   {"services": map[string]string{"e2": "e2"}},
	})
	root = rootCaller(f.l)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a","exact":true,"cpu_max":1000,"images":{"img":"img"},"bind":["`+serviceA+`"]}`)
	got := nameList(showOf(t, root, "a"))
	for name, want := range map[string]bool{"e1": true, "e2": true, "e3": false} {
		if slices.Contains(got, name) != want {
			t.Errorf("after the exact Bind a holds %v: %s kept is %v, want %v", got, name, !want, want)
		}
	}
}

// A task that outlives the Linker keeps its socket through a restore, and calls
// reach it.
func TestARestoreKeepsTheSocketOfATaskThatStillRuns(t *testing.T) {
	d := newDaemonTest(t)
	d.make("srv", `,"serve":["inbox"]`)
	id := d.starts(1)[0]
	bindAt(t, d.serveOf(id), "inbox", "kept")
	d.restart()
	d.settle("srv")
	wantAnswer(t, d.callInbox()(), "kept")
	if n := len(d.fr.started()); n != 2 {
		t.Errorf("the Runner had %d starts, want the task of the daemon and the caller", n)
	}
}

// A kept name that a daemon serves again goes with that daemon when no realm
// below holds it any more.
func TestRemoveDaemonDropsAKeptNameThatNoRealmBelowHoldsNow(t *testing.T) {
	f := newServeFixture(t)
	root, _, _ := serveBelow(t, f)
	callOK(t, root, taskSvc+"/RemoveDaemon", `{"daemon":"srv2","realm":"a"}`)
	callOK(t, root, taskSvc+"/NewDaemon", serveBody("again", "inbox"))
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a/c","exact":true,"bind":[]}`)
	if slices.Contains(nameList(showOf(t, root, "a/c")), "inbox") {
		t.Fatalf("a/c holds inbox after the exact Bind")
	}
	callOK(t, root, taskSvc+"/RemoveDaemon", `{"daemon":"again","realm":"a"}`)
	if got := nameList(showOf(t, root, "a")); slices.Contains(got, "inbox") {
		t.Errorf("a holds %v, want inbox gone with its daemon", got)
	}
	if own, _ := readRecordMap(t, f.l, f.a)["own"].(map[string]any); len(own) != 0 {
		t.Errorf("the record of a holds the inward names %v, want none", own)
	}
}

// A realm that a restore held still holds its names, so a daemon that serves
// one keeps it in its realm when the daemon goes.
func TestRemoveDaemonKeepsANameThatAHeldRealmBelowHolds(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	callOK(t, root, taskSvc+"/NewDaemon", serveBody("srv2", "inbox"))
	c := newNamed(t, root, `{"name":"a/c"}`)
	f.restart(t, map[string]map[string]any{
		c: {"name": "Bad Name", "services": map[string]string{"inbox": "inbox"}},
	})
	root = rootCaller(f.l)
	if got := mustCall(t, root, "POST", realmSvc+"/Show", `{"realm":"a/c"}`); got.status == http.StatusOK {
		t.Fatalf("the realm with a bad name restores: %s", got.body)
	}
	callOK(t, root, taskSvc+"/RemoveDaemon", `{"daemon":"srv2","realm":"a"}`)
	own, _ := readRecordMap(t, f.l, f.a)["own"].(map[string]any)
	if v, ok := own["inbox"]; !ok || v != "" {
		t.Errorf("the record of a holds the inward names %v, want inbox with the empty target", own)
	}
}

// A realm below that binds a name while a serving daemon is in the Runner's
// Make binds a name that nothing serves, when the Make fails. The realm holds no
// name of a daemon that is starting.
func TestServingDaemonThatFailsToStartLeavesNoNameInItsRealm(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	entered, release := make(chan struct{}), make(chan struct{})
	f.fr.mu.Lock()
	f.fr.onMake = func(in runner.MakeInput) {
		if in.Label != nil && *in.Label == "ghost" {
			close(entered)
			<-release
		}
	}
	f.fr.mu.Unlock()
	made := make(chan answer, 1)
	go func() { made <- mustCall(t, root, "POST", taskSvc+"/NewDaemon", serveBody("ghost", "foo")) }()
	<-entered
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a","bind":{"zz":"test.B"}}`)
	f.fr.mu.Lock()
	f.fr.makeErr = service.Errorf(service.InvalidArgument, "the fake refuses")
	f.fr.mu.Unlock()
	close(release)
	wantCodeOf(t, <-made, http.StatusBadRequest, "invalid_argument")
	f.fr.mu.Lock()
	f.fr.makeErr = nil
	f.fr.mu.Unlock()
	if a := mustCall(t, root, "POST", realmSvc+"/New", `{"name":"a/sub","bind":["foo"]}`); a.status == http.StatusOK {
		f.restores(t, "a/sub", "New of a/sub with foo answered 200 after the daemon that serves foo failed to be made")
	}
}

// A New below a realm that binds a name of a daemon that RemoveDaemon closes
// makes a realm that a restart holds. The held set of the realm changes in the
// step that closes the daemon.
func TestNewBelowARealmDuringRemoveDaemonBindsNoNameThatGoes(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	d := callOK(t, root, taskSvc+"/NewDaemon", serveBody("srv2", "foo"))["id"].(string)
	hs := f.restartHooked(t, nil, nil)
	root = rootCaller(f.l)
	var made answer
	hs.at("daemon removed", d, func() {
		made = mustCall(t, root, "POST", realmSvc+"/New", `{"name":"a/sub","bind":["foo"]}`)
	})
	callOK(t, root, taskSvc+"/RemoveDaemon", `{"daemon":"srv2","realm":"a"}`)
	if made.status == 0 {
		t.Fatal("the hook did not run")
	}
	if made.status == http.StatusOK {
		f.restores(t, "a/sub", "New of a/sub with foo answered 200 during RemoveDaemon of the daemon that served foo, and no realm below held it before")
	}
}

// A daemon that reconcile holds keeps the names that it serves in its realm: a
// Bind of one of them in the realm is refused, or the realm restores.
func TestReconcileThatHoldsAServingDaemonKeepsItsNames(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	d := callOK(t, root, taskSvc+"/NewDaemon", serveBody("srv2", "foo"))["id"].(string)
	f.fr.set(d, runAnswer{run: runner.Task{ID: d, Parent: "zzzzzzzz", State: runner.StateOpen}})
	if err := f.l.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if ds := callOK(t, root, taskSvc+"/ListDaemons", `{"realm":"a"}`)["daemons"].([]any); len(ds) != 1 {
		t.Fatalf("after the reconcile the daemons are %v, want only srv in a/b", ds)
	}
	if a := mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"a","bind":{"foo":"test.B"}}`); a.status == http.StatusOK {
		f.restores(t, "a", "Bind of foo in a answered 200 after reconcile held the daemon that serves foo")
	}
}

// A serving daemon that reconcile retires keeps, as RemoveDaemon does, the name
// that a realm below holds, and the realm below restores.
func TestReconcileThatRetiresAServingDaemonKeepsANameThatARealmBelowHolds(t *testing.T) {
	f := newServeFixture(t)
	_, d, _ := serveBelow(t, f)
	f.fr.set(d, runAnswer{run: runner.Task{ID: d, Parent: f.a, State: runner.StateRunning}})
	if err := f.l.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		f.l.mu.Lock()
		defer f.l.mu.Unlock()
		return f.l.realms[d] == nil
	})
	f.restores(t, "a/c", "reconcile retired the daemon that serves inbox, which a/c holds")
}

// A RemoveDaemon that cannot write the intent of the daemon answers internal
// and changes nothing, the record of the realm too.
func TestRemoveDaemonThatFailsChangesNoRecordOfTheRealm(t *testing.T) {
	f := newServeFixture(t)
	_, d, _ := serveBelow(t, f)
	var on atomic.Bool
	f.restartHooked(t, nil, func(c *Config) {
		c.storeFault = func(op, id string) error {
			if on.Load() && op == "write" && id == d {
				return errors.New("no space left on device")
			}
			return nil
		}
	})
	root := rootCaller(f.l)
	before := readRecordMap(t, f.l, f.a)["own"]
	on.Store(true)
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/RemoveDaemon", `{"daemon":"srv2","realm":"a"}`), http.StatusInternalServerError, "internal")
	if after := readRecordMap(t, f.l, f.a)["own"]; !reflect.DeepEqual(before, after) {
		t.Errorf("RemoveDaemon answered internal, and the inward names in the record of a went from %v to %v", before, after)
	}
}

// A directory of mode 0000 that a task leaves in serve stops neither the next
// start of the daemon nor the removal of its directory.
func TestDirectoryOfModeZeroInServeWedgesNoDaemon(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes what a plain user cannot")
	}
	dt := newDaemonTest(t)
	id := dt.make("srv", `,"serve":["inbox"]`)
	ids := dt.starts(1)
	locked := filepath.Join(dt.serveOf(ids[0]), "locked")
	if err := os.Mkdir(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "f"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o700) })
	dt.end(ids[0], runner.StateExited, nil)
	dt.clk.waitWaits(t, 1)
	dt.clk.advance(time.Second)
	waitFor(t, func() bool { return len(dt.fr.started()) == 2 })
	dt.call("RemoveDaemon", "srv")
	if _, err := os.Lstat(filepath.Join(dt.dir, id)); err == nil {
		t.Errorf("after RemoveDaemon the directory of the daemon is still there")
	}
}

// holdMake blocks the Runner's Make of the daemon with the label until the
// function that it returns runs, and returns the channel that closes when the
// Make is in.
func (f *serveFixture) holdMake(label string) (entered <-chan struct{}, release func()) {
	in, out := make(chan struct{}), make(chan struct{})
	f.fr.mu.Lock()
	f.fr.onMake = func(m runner.MakeInput) {
		if m.Label != nil && *m.Label == label {
			close(in)
			<-out
		}
	}
	f.fr.mu.Unlock()
	return in, func() { close(out) }
}

// A Bind of a name that a daemon in its start serves is refused, as when the
// daemon serves it. The realm holds the name once, and a restart restores it.
func TestBindOfANameThatADaemonInItsStartServesIsRefused(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	entered, release := f.holdMake("ghost")
	made := make(chan answer, 1)
	go func() { made <- mustCall(t, root, "POST", taskSvc+"/NewDaemon", serveBody("ghost", "foo")) }()
	<-entered
	a := mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"a","bind":{"foo":"test.B"}}`)
	release()
	if got := <-made; got.status != http.StatusOK {
		t.Fatalf("NewDaemon answers %d %s", got.status, got.body)
	}
	wantCodeOf(t, a, http.StatusConflict, "already_exists")
	f.restores(t, "a", "after Bind of foo, which a daemon in its start serves")
}

// The service tells a caller what serve refuses, and calls what it answers in
// serve names, which a label need not be a service name to be one of.
func TestTheDescriptionsOfServeSayThatALabelIsAName(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	type property struct {
		Description string
		Items       struct {
			Properties map[string]struct{ Description string }
		}
	}
	var d struct {
		Endpoints []struct {
			Name         string
			Description  string
			OutputSchema struct{ Properties map[string]property }
		}
	}
	if err := json.Unmarshal(mustCall(t, rootCaller(l), "GET", "/"+TaskService, "").body, &d); err != nil {
		t.Fatal(err)
	}
	const refused = "a name in serve that is neither a label nor a service name, has more than 84 bytes, is read as a path of the system, such as sealab.task, or appears twice"
	got, want := map[string]string{}, map[string]string{
		"Spawn":       refused,
		"NewDaemon":   refused,
		"Show":        "The names that the task's Run or Spawn gave to serve.",
		"ListDaemons": "The names that the daemon serves, as NewDaemon took them.",
	}
	for _, e := range d.Endpoints {
		switch e.Name {
		case "Spawn", "NewDaemon":
			got[e.Name] = e.Description
		case "Show":
			got[e.Name] = e.OutputSchema.Properties["serve"].Description
		case "ListDaemons":
			got[e.Name] = e.OutputSchema.Properties["daemons"].Items.Properties["serve"].Description
		}
	}
	for name, sentence := range want {
		if !strings.Contains(got[name], sentence) {
			t.Errorf("%s does not say %q:\n%s", name, sentence, got[name])
		}
	}
}
