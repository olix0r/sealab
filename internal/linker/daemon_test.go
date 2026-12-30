package linker

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/cron"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// fakeClock is a clock that a test moves. A wait of the Linker ends when
// advance passes its time, and a test never sleeps for a delay.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	at      time.Time
	ch      chan time.Time
	stopped bool
	fired   bool
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) (<-chan time.Time, func() bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{at: c.now.Add(d), ch: make(chan time.Time, 1)}
	if d <= 0 {
		t.fired = true
		t.ch <- c.now
		return t.ch, func() bool { return false }
	}
	c.timers = append(c.timers, t)
	return t.ch, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		was := !t.stopped && !t.fired
		t.stopped = true
		return was
	}
}

// advance moves time by d, and ends each wait whose time has come.
func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	for _, t := range c.timers {
		if !t.stopped && !t.fired && !t.at.After(c.now) {
			t.fired = true
			t.ch <- c.now
		}
	}
}

// waiting returns the number of waits that have not ended.
func (c *fakeClock) waiting() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, t := range c.timers {
		if !t.stopped && !t.fired {
			n++
		}
	}
	return n
}

// waitWaits waits until n waits are open, which says that the loop of a daemon
// has done every step before them.
func (c *fakeClock) waitWaits(t *testing.T, n int) {
	t.Helper()
	waitFor(t, func() bool { return c.waiting() == n })
}

// daemonTest is a Linker with a clock that the test moves, and a realm "a"
// that holds the image word img.
type daemonTest struct {
	t    *testing.T
	fr   *fakeRunner
	clk  *fakeClock
	l    *Linker
	dir  string
	root caller
	log  *lockedBuffer
	opts []func(*Config)
}

// config applies the settings of the test to c.
func (d *daemonTest) config(c *Config) {
	c.clock = d.clk
	logTo(d.log)(c)
	for _, o := range d.opts {
		o(c)
	}
}

func newDaemonTest(t *testing.T, opts ...func(*Config)) *daemonTest {
	t.Helper()
	d := &daemonTest{t: t, fr: newFakeRunner(), clk: newFakeClock(), log: &lockedBuffer{}, opts: opts}
	d.l, d.dir = newTestLinker(t, d.fr, d.config)
	d.root = rootCaller(d.l)
	newNamed(t, d.root, `{"name":"a"}`)
	return d
}

// make makes the daemon name in realm a, with extra members of the body, and
// returns its id.
func (d *daemonTest) make(name, extra string) string {
	d.t.Helper()
	body := `{"name":"` + name + `","realm":"a","image":"img","args":["run"]` + extra + `}`
	return callOK(d.t, d.root, taskSvc+"/NewDaemon", body)["id"].(string)
}

func (d *daemonTest) show(name string) map[string]any {
	d.t.Helper()
	return callOK(d.t, d.root, taskSvc+"/ShowDaemon", `{"daemon":"`+name+`","realm":"a"}`)
}

func (d *daemonTest) call(endpoint, name string) map[string]any {
	d.t.Helper()
	return callOK(d.t, d.root, taskSvc+"/"+endpoint, `{"daemon":"`+name+`","realm":"a"}`)
}

// starts waits until the Runner has had n starts and each daemon has noted the
// last one of its own, and returns the ids of the tasks.
func (d *daemonTest) starts(n int) []string {
	d.t.Helper()
	waitFor(d.t, func() bool { return len(d.fr.started()) == n })
	// The Runner has a start before the daemon counts it. The loop holds
	// startMu until it has.
	d.l.mu.Lock()
	var runs []*daemonRun
	for _, c := range d.l.realms {
		if c.isDaemon() {
			runs = append(runs, c.run)
		}
	}
	d.l.mu.Unlock()
	for _, r := range runs {
		r.startMu.Lock()
		r.startMu.Unlock()
	}
	var ids []string
	for _, s := range d.fr.started() {
		ids = append(ids, s.ID)
	}
	return ids
}

// end ends the task id in the Runner and lets the Linker learn of it.
func (d *daemonTest) end(id, state string, code *int) {
	d.t.Helper()
	endRun(d.fr, id, state, code)
	if err := d.l.reconcile(context.Background()); err != nil {
		d.t.Fatal(err)
	}
}

// running returns the number of tasks that the Runner holds as running.
func (d *daemonTest) running() int {
	d.fr.mu.Lock()
	defer d.fr.mu.Unlock()
	n := 0
	for _, a := range d.fr.runs {
		if a.run.State == runner.StateRunning || a.run.State == runner.StateStarting {
			n++
		}
	}
	return n
}

// settle returns when the loop of the daemon has done every step that an
// event before the call called for: a kick that the loop has taken twice
// says that the step of the first is done.
func (d *daemonTest) settle(name string) {
	d.t.Helper()
	d.settleID(d.show(name)["id"].(string))
}

// settleID is settle for the daemon with the id.
func (d *daemonTest) settleID(id string) {
	d.t.Helper()
	d.l.mu.Lock()
	c := d.l.realms[id]
	d.l.mu.Unlock()
	for range 2 {
		c.run.kick <- struct{}{}
		waitFor(d.t, func() bool { return len(c.run.kick) == 0 })
	}
}

// held returns the number of tasks that the Runner holds, whatever their
// state.
func (d *daemonTest) held() int {
	d.fr.mu.Lock()
	defer d.fr.mu.Unlock()
	n := 0
	for _, a := range d.fr.runs {
		if a.run.State != runner.StateOpen {
			n++
		}
	}
	return n
}

// restart closes the Linker and makes a new one on the same directories, with
// a clock of its own.
func (d *daemonTest) restart() { d.restartAt(newFakeClock().now) }

// restartAt is restart with a clock that is at now.
func (d *daemonTest) restartAt(now time.Time) {
	d.t.Helper()
	// A Close that comes twice must not wait for the drains while the server
	// of the host's socket ends and adds one.
	if d.l.cascadeCtx.Err() != nil {
		awaitRoot(d.l)
	}
	d.l.Close()
	d.clk = newFakeClock()
	d.clk.now = now
	d.l = relink(d.t, d.fr, d.l, d.config)
	d.root = rootCaller(d.l)
}

func TestADaemonStartsATaskThatIsATaskOfItsOwn(t *testing.T) {
	d := newDaemonTest(t)
	id := d.make("live", `,"env":{"K":"v"}`)
	ids := d.starts(1)
	got := d.show("live")
	if got["state"] != daemonRunning || got["task"] != ids[0] || got["starts"] != float64(1) || got["id"] != id {
		t.Fatalf("the daemon is %v, want running with the task %s and 1 start", got, ids[0])
	}
	// The daemon is the parent of its task, in the Runner and in the Linker.
	d.fr.mu.Lock()
	taskPath, daemonPath := d.fr.paths[ids[0]], d.fr.paths[id]
	d.fr.mu.Unlock()
	if !daemonPath.Contains(taskPath) || taskPath.Last() != ids[0] || taskPath.Depth() != daemonPath.Depth()+1 {
		t.Fatalf("the task is at %s, and the daemon at %s", taskPath, daemonPath)
	}
	if s := d.fr.started()[0]; s.Image != "localhost/img" || s.Env["K"] != "v" || len(s.Args) != 1 || s.Args[0] != "run" {
		t.Fatalf("the task started as %+v", s)
	}
	// A task of a daemon is a task: Show names the daemon, and its id works
	// with every command.
	task := callOK(t, d.root, taskSvc+"/Show", `{"task":"`+ids[0]+`"}`)
	if task["daemon"] != "live" || task["state"] != runner.StateRunning {
		t.Fatalf("the task is %v", task)
	}
	list := callOK(t, d.root, taskSvc+"/List", `{}`)
	if e := list["tasks"].([]any)[0].(map[string]any); e["below"] != id || e["id"] != ids[0] {
		t.Fatalf("the task in the list is %v, want it below the daemon %s", e, id)
	}
	if ds := list["daemons"].([]any); len(ds) != 1 || ds[0].(map[string]any)["id"] != id {
		t.Fatalf("the daemons in the list are %v", ds)
	}
	realm := callOK(t, d.root, realmSvc+"/Show", `{"realm":"a"}`)
	if ds := realm["daemons"].([]any); len(ds) != 1 || ds[0].(map[string]any)["name"] != "live" {
		t.Fatalf("the realm shows the daemons %v", ds)
	}
	// A stop of the task by its id ends that run, and the daemon starts the
	// next after its wait.
	callOK(t, d.root, taskSvc+"/Stop", `{"task":"`+ids[0]+`"}`)
	d.clk.waitWaits(t, 1)
	if got := d.show("live"); got["state"] != daemonWaiting || got["last_state"] != runner.StateStopped {
		t.Fatalf("after a stop of its task the daemon is %v", got)
	}
	d.clk.advance(time.Second)
	if ids := d.starts(2); ids[1] == ids[0] {
		t.Fatalf("the second start has the id of the first")
	}
}

func TestEachDaemonHoldsTheBoundOnItsEndedTasksApart(t *testing.T) {
	d := newDaemonTest(t)
	d.make("one", "")
	d.make("two", "")
	d.starts(2)
	var oldest string
	for i := range maxEndedInRealm + 2 {
		id := d.show("one")["task"].(string)
		if i == 0 {
			oldest = id
		}
		d.end(id, runner.StateExited, ptr(0))
		d.clk.waitWaits(t, 1)
		d.clk.advance(daemonDelayMax)
		d.starts(3 + i)
	}
	// The second daemon ended no task, and one daemon's tasks push out no
	// task of the other.
	d.end(d.show("two")["task"].(string), runner.StateExited, ptr(0))
	list := callOK(t, d.root, taskSvc+"/List", `{"realm":"a"}`)
	ended := map[string]int{}
	for _, e := range list["tasks"].([]any) {
		e := e.(map[string]any)
		if e["state"] == runner.StateExited {
			ended[e["daemon"].(string)]++
		}
	}
	if ended["one"] != maxEndedInRealm || ended["two"] != 1 {
		t.Fatalf("the ended tasks by daemon are %v, want %d of one and 1 of two", ended, maxEndedInRealm)
	}
	if a := mustCall(t, d.root, "POST", taskSvc+"/Show", `{"task":"`+oldest+`"}`); a.status != 404 {
		t.Fatalf("the oldest ended task of the daemon stays: answer %d", a.status)
	}
}

func TestTheDelayDoublesToAMinuteAndStartsAgainAfterALongRun(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", "")
	n := 1
	id := d.starts(n)[n-1]
	want := []time.Duration{1, 2, 4, 8, 16, 32, 60, 60}
	for _, w := range want {
		w *= time.Second
		if w > daemonDelayMax {
			w = daemonDelayMax
		}
		d.clk.advance(time.Second) // a run that is shorter than a minute
		d.end(id, runner.StateFailed, ptr(1))
		d.clk.waitWaits(t, 1)
		got := d.show("live")
		next, _ := time.Parse(time.RFC3339, got["next_at"].(string))
		if got["state"] != daemonWaiting || !next.Equal(d.clk.Now().Add(w)) {
			t.Fatalf("after run %d the daemon is %v, want a wait of %v from %v", n, got, w, d.clk.Now())
		}
		d.clk.advance(w - time.Millisecond)
		if len(d.fr.started()) != n {
			t.Fatalf("a task started before the wait of %v ended", w)
		}
		d.clk.advance(time.Millisecond)
		n++
		id = d.starts(n)[n-1]
	}
	// A run of a minute makes the next wait one second again.
	d.clk.advance(time.Minute)
	d.end(id, runner.StateExited, ptr(0))
	d.clk.waitWaits(t, 1)
	got := d.show("live")
	next, _ := time.Parse(time.RFC3339, got["next_at"].(string))
	if !next.Equal(d.clk.Now().Add(time.Second)) {
		t.Fatalf("after a run of a minute the daemon is %v, want a wait of one second", got)
	}
}

func TestAStartThatFailsCountsAsARunThatFailed(t *testing.T) {
	d := newDaemonTest(t)
	d.fr.onStart = func(runner.StartInput) error { return service.Errorf(service.InvalidArgument, "the image is gone") }
	d.make("live", "")
	d.clk.waitWaits(t, 1)
	got := d.show("live")
	if got["state"] != daemonWaiting || got["last_state"] != runner.StateFailed || got["starts"] != nil && got["starts"] != float64(0) {
		t.Fatalf("after a start that failed the daemon is %v", got)
	}
	// The next wait is twice as long.
	d.clk.advance(time.Second)
	d.clk.waitWaits(t, 1)
	next, _ := time.Parse(time.RFC3339, d.show("live")["next_at"].(string))
	if !next.Equal(d.clk.Now().Add(2 * time.Second)) {
		t.Fatalf("the second wait ends at %v, now is %v", next, d.clk.Now())
	}
	d.fr.mu.Lock()
	d.fr.onStart = nil
	d.fr.mu.Unlock()
	d.clk.advance(2 * time.Second)
	d.starts(3)
	if got := d.show("live"); got["state"] != daemonRunning || got["starts"] != float64(1) {
		t.Fatalf("after a start that passed the daemon is %v", got)
	}
}

func TestARestartOfTheLinkerKeepsTheTaskThatRuns(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", "")
	ids := d.starts(1)
	d.restart()
	// The restart starts nothing: the task that runs is kept. When it ends,
	// one task follows after the wait, and the loop has done every step
	// before it waits.
	if got := d.show("live"); got["state"] != daemonRunning || got["task"] != ids[0] {
		t.Fatalf("after the restart the daemon is %v", got)
	}
	d.settle("live")
	d.end(ids[0], runner.StateExited, ptr(0))
	d.clk.waitWaits(t, 1)
	if n := len(d.fr.started()); n != 1 {
		t.Fatalf("the restart started a task beside the one that runs: %d starts", n)
	}
	if len(d.fr.stopped()) != 0 {
		t.Fatalf("the restart stopped %v", d.fr.stopped())
	}
	d.clk.advance(time.Second)
	d.starts(2)
	if got := d.show("live"); got["starts"] != float64(2) {
		t.Fatalf("the daemon is %v", got)
	}
}

func TestATaskThatEndedWhileTheLinkerWasAwayIsFollowedByOneStart(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", "")
	ids := d.starts(1)
	d.l.Close()
	endRun(d.fr, ids[0], runner.StateFailed, ptr(3))
	d.restart()
	// The first try after a start of the Linker has no wait.
	d.starts(2)
	got := d.show("live")
	if got["state"] != daemonRunning || got["last_state"] != runner.StateFailed || got["last_exit_code"] != float64(3) {
		t.Fatalf("the daemon is %v", got)
	}
	d.end(d.fr.started()[1].ID, runner.StateExited, ptr(0))
	d.clk.waitWaits(t, 1)
	if n := len(d.fr.started()); n != 2 {
		t.Fatalf("the restart started %d tasks, want 2 in all", n)
	}
	if d.running() != 0 {
		t.Fatalf("%d tasks run, want none", d.running())
	}
}

func TestARebootIsFollowedByOneStart(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", `,"env":{"K":"v"}`)
	d.starts(1)
	d.l.Close()
	reboot(t, d.fr, d.dir)
	d.restart()
	d.starts(2)
	got := d.show("live")
	if got["state"] != daemonRunning || got["starts"] != float64(2) || got["last_state"] != runner.StateStopped {
		t.Fatalf("after the reboot the daemon is %v", got)
	}
	if s := d.fr.started()[1]; s.Env["K"] != "v" || s.Image != "localhost/img" {
		t.Fatalf("the record gave the start %+v", s)
	}
	// The realm and the daemon are made again, the realm first.
	var made []string
	for _, c := range d.fr.callLog() {
		if strings.HasPrefix(c, "Make ") {
			made = append(made, c)
		}
	}
	if len(made) != 2 || !strings.HasPrefix(made[0], "Make / ") || strings.HasPrefix(made[1], "Make / ") {
		t.Fatalf("the Runner made %q", made)
	}
}

func TestAStopIsFinalUntilAStart(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", "")
	ids := d.starts(1)
	// The stop is in the record before the Runner stops anything.
	var recorded bool
	d.fr.beforeStop = func(id string) {
		recorded = readRecordMap(t, d.l, d.show("live")["id"].(string))["stopped"] == true
	}
	if got := d.call("StopDaemon", "live"); got["done"] != true {
		t.Fatalf("the stop answered %v", got)
	}
	if !recorded {
		t.Fatalf("the stop was not in the record when the Runner stopped the task")
	}
	if d.running() != 0 {
		t.Fatalf("a task runs after the stop")
	}
	d.clk.advance(time.Hour)
	d.settle("live")
	if n := len(d.fr.started()); n != 1 || d.running() != 0 {
		t.Fatalf("after the stop, %d starts and %d running tasks", n, d.running())
	}
	// A stop and a start that change nothing are no error.
	d.call("StopDaemon", "live")
	got := d.show("live")
	if got["state"] != daemonStopped || got["task"] != nil {
		t.Fatalf("the daemon is %v", got)
	}
	d.restart()
	d.fr.mu.Lock()
	d.fr.beforeStop = nil
	d.fr.mu.Unlock()
	if got := d.show("live"); got["state"] != daemonStopped {
		t.Fatalf("after a restart the stopped daemon is %v", got)
	}
	// A start comes with no wait.
	if got := d.call("StartDaemon", "live"); got["state"] == daemonStopped {
		t.Fatalf("StartDaemon answered %v", got)
	}
	if n := len(d.starts(2)); n != 2 || d.fr.started()[1].ID == ids[0] {
		t.Fatalf("the start gave %v", d.fr.started())
	}
	d.call("StartDaemon", "live")
	d.call("StartDaemon", "live")
	d.clk.advance(time.Hour)
	d.call("StopDaemon", "live")
	d.clk.advance(time.Hour)
	d.settle("live")
	if n := len(d.fr.started()); n != 2 || d.running() != 0 {
		t.Fatalf("%d starts, and %d tasks run", n, d.running())
	}
}

func TestAStopOfADaemonThatWaitsServesIt(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", "")
	ids := d.starts(1)
	d.end(ids[0], runner.StateExited, ptr(0))
	d.clk.waitWaits(t, 1)
	d.call("StopDaemon", "live")
	d.clk.advance(time.Hour)
	d.settle("live")
	if n := len(d.fr.started()); n != 1 {
		t.Fatalf("a stopped daemon that waited started a task: %d starts", n)
	}
	d.call("StartDaemon", "live")
	// Exactly one task follows: the wait that the stop served is gone.
	d.starts(2)
	d.end(d.fr.started()[1].ID, runner.StateExited, ptr(0))
	d.clk.waitWaits(t, 1)
	if n := len(d.fr.started()); n != 2 {
		t.Fatalf("%d starts, want 2", n)
	}
}

func TestAStopThatMeetsTheEndOfTheTaskLeavesNothingRunning(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", "")
	ids := d.starts(1)
	// The task ends by itself while the stop is in the Runner.
	d.fr.beforeStop = func(id string) { d.end(id, runner.StateExited, ptr(0)) }
	d.call("StopDaemon", "live")
	d.clk.advance(time.Hour)
	d.settle("live")
	if n := len(d.fr.started()); n != 1 {
		t.Fatalf("%d starts after a stop that met the end of the task", n)
	}
	d.call("StartDaemon", "live")
	d.starts(2)
	d.call("StopDaemon", "live")
	d.clk.advance(time.Hour)
	d.settle("live")
	if n := len(d.fr.started()); n != 2 || d.running() != 0 {
		t.Fatalf("%d starts and %d running tasks, after a stop that met the end of %s", n, d.running(), ids[0])
	}
}

func TestAStopThatMeetsTheNextStartLeavesNothingRunning(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", "")
	ids := d.starts(1)
	d.end(ids[0], runner.StateExited, ptr(0))
	d.clk.waitWaits(t, 1)
	// The next start is in the Runner when the stop comes.
	in, release := make(chan struct{}), make(chan struct{})
	d.fr.mu.Lock()
	d.fr.onStart = func(runner.StartInput) error {
		close(in)
		<-release
		return nil
	}
	d.fr.mu.Unlock()
	d.clk.advance(time.Second)
	<-in
	stopped := make(chan map[string]any)
	go func() { stopped <- d.call("StopDaemon", "live") }()
	// The stop has recorded itself and waits for the start.
	waitFor(t, func() bool { return readRecordMap(t, d.l, d.show("live")["id"].(string))["stopped"] == true })
	close(release)
	if got := <-stopped; got["done"] != true {
		t.Fatalf("the stop answered %v", got)
	}
	d.starts(2)
	// The start that the stop met made its task, and the stop ended it.
	waitFor(t, func() bool { return d.held() == 2 })
	d.clk.advance(time.Hour)
	d.settle("live")
	if d.running() != 0 {
		t.Fatalf("%d tasks run after the stop", d.running())
	}
	if got := d.show("live"); got["state"] != daemonStopped {
		t.Fatalf("the daemon is %v", got)
	}
}

func TestARemovalOfADaemonOrItsRealmTakesItsTasks(t *testing.T) {
	d := newDaemonTest(t)
	id := d.make("live", "")
	d.starts(1)
	got := d.call("RemoveDaemon", "live")
	if got["tasks_stopped"] != float64(1) || got["done"] != true {
		t.Fatalf("the removal answered %v", got)
	}
	if !contains(d.fr.removed(), id) {
		t.Fatalf("the Runner removed %v, not the daemon %s", d.fr.removed(), id)
	}
	if a := mustCall(t, d.root, "POST", taskSvc+"/ShowDaemon", `{"daemon":"live","realm":"a"}`); a.status != 404 {
		t.Fatalf("the removed daemon answered %d", a.status)
	}
	if ts := callOK(t, d.root, taskSvc+"/List", `{}`)["tasks"].([]any); len(ts) != 0 {
		t.Fatalf("the tasks of the removed daemon stay: %v", ts)
	}
	// Its loop ends, and its name is free.
	d.clk.advance(time.Hour)
	d.make("live", "")
	d.starts(2)
	// The removal of the realm takes the daemons below it.
	second := d.show("live")["id"].(string)
	callOK(t, d.root, realmSvc+"/Remove", `{"realm":"a"}`)
	if listed(d.fr, second) {
		t.Fatalf("the Runner holds the daemon %s after the removal of its realm", second)
	}
	if ds := callOK(t, d.root, taskSvc+"/ListDaemons", `{}`)["daemons"].([]any); len(ds) != 0 {
		t.Fatalf("the daemons are %v after the removal of the realm", ds)
	}
	d.clk.advance(time.Hour)
	if n := len(d.fr.started()); n != 2 {
		t.Fatalf("%d starts after the removals", n)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func TestAChangeOfTheRealmIsRefusedWhileTheTaskOfADaemonRuns(t *testing.T) {
	d := newDaemonTest(t)
	newNamed(t, d.root, `{"name":"a/b"}`)
	body := `{"name":"live","realm":"a/b","image":"img"}`
	callOK(t, d.root, taskSvc+"/NewDaemon", body)
	d.starts(1)
	for _, realm := range []string{"a", "a/b"} {
		a := mustCall(t, d.root, "POST", realmSvc+"/Bind", `{"realm":"`+realm+`","memory_max":268435456}`)
		wantCodeOf(t, a, 400, "invalid_argument")
		if !strings.Contains(string(a.body), "daemon live") {
			t.Fatalf("the refusal for %s does not name the daemon: %s", realm, a.body)
		}
	}
	// A change that adds a name is taken.
	callOK(t, d.root, realmSvc+"/Bind", `{"realm":"a","bind":["/`+serviceA+`"]}`)
	callOK(t, d.root, realmSvc+"/Bind", `{"realm":"a/b","bind":["/`+serviceA+`"]}`)
	callOK(t, d.root, taskSvc+"/StopDaemon", `{"daemon":"live","realm":"a/b"}`)
	callOK(t, d.root, realmSvc+"/Bind", `{"realm":"a","memory_max":268435456}`)
}

func TestADaemonHoldsWhatItsRealmHolds(t *testing.T) {
	d := newDaemonTest(t)
	callOK(t, d.root, realmSvc+"/Bind", `{"realm":"a","env":{"A":"realm","B":"realm"},"bind":["/`+serviceA+`"]}`)
	d.make("live", `,"env":{"B":"daemon"}`)
	ids := d.starts(1)
	s := d.fr.started()[0]
	if s.Env["A"] != "realm" || s.Env["B"] != "daemon" {
		t.Fatalf("the task's environment is %v", s.Env)
	}
	if got := heldNames(t, socketCaller(socketOf(d.dir, ids[0]))); len(got) != 1 || got[0] != serviceA {
		t.Fatalf("the task holds %v, want the names of its realm", got)
	}
	// The daemon has no names or limits of its own.
	var made runner.MakeInput
	for _, m := range d.fr.made() {
		if m.Label != nil && *m.Label == "live" {
			made = m
		}
	}
	if made.MemoryMax != 0 || made.ProcessesMax != 0 || made.CPUMax != 0 {
		t.Fatalf("the daemon was made with limits: %+v", made)
	}
}

func TestADaemonShowGivesTheUsageOfTheSlice(t *testing.T) {
	d := newDaemonTest(t)
	id := d.make("live", "")
	d.starts(1)
	mem := uint64(4096)
	d.fr.mu.Lock()
	a := d.fr.runs[id]
	a.run.MemoryBytes = &mem
	d.fr.runs[id] = a
	d.fr.mu.Unlock()
	got := callOK(t, d.root, taskSvc+"/ShowDaemon", `{"daemon":"live","realm":"a","usage":true}`)
	if got["memory_bytes"] != float64(4096) {
		t.Fatalf("the daemon shows %v", got)
	}
	if got := d.show("live"); got["memory_bytes"] != nil {
		t.Fatalf("a show with no usage gives %v", got)
	}
}

func TestADaemonNameIsUniqueInItsRealmAndClashesWithNoLabel(t *testing.T) {
	d := newDaemonTest(t)
	newNamed(t, d.root, `{"name":"b"}`)
	spawnIn(t, d.root, `{"realm":"a","image":"img","label":"live"}`)
	d.make("live", "")
	wantCodeOf(t, mustCall(t, d.root, "POST", taskSvc+"/NewDaemon", `{"name":"live","realm":"a","image":"img"}`), 409, "already_exists")
	callOK(t, d.root, taskSvc+"/NewDaemon", `{"name":"live","realm":"b","image":"img"}`)
	for _, name := range []string{"Live", "a/b", "1x", ""} {
		b, _ := json.Marshal(map[string]string{"name": name, "realm": "a", "image": "img"})
		wantCodeOf(t, mustCall(t, d.root, "POST", taskSvc+"/NewDaemon", string(b)), 400, "invalid_argument")
	}
	// A realm is always named.
	wantCodeOf(t, mustCall(t, d.root, "POST", taskSvc+"/NewDaemon", `{"name":"x","image":"img"}`), 400, "invalid_argument")
}

func TestOnlyTheMakerOfTheRealmActsOnItsDaemon(t *testing.T) {
	d := newDaemonTest(t)
	newNamed(t, d.root, `{"name":"team","bind":`+spawning+`}`)
	newNamed(t, d.root, `{"name":"other","bind":`+spawning+`}`)
	mine := socketCaller(socketOf(d.dir, spawnIn(t, d.root, `{"realm":"team","image":"img","args":["x"]}`)))
	theirs := socketCaller(socketOf(d.dir, spawnIn(t, d.root, `{"realm":"other","image":"img","args":["x"]}`)))
	// A task makes a realm below its own, and a daemon in it.
	newWordsBelow(t, mine, `{"name":"sub","bind":`+spawning+`}`, "img")
	callOK(t, mine, taskSvc+"/NewDaemon", `{"name":"live","realm":"sub","image":"img"}`)
	callOK(t, mine, taskSvc+"/ShowDaemon", `{"daemon":"live","realm":"sub"}`)
	// Its own realm is no realm that it made.
	wantCodeOf(t, mustCall(t, mine, "POST", taskSvc+"/NewDaemon", `{"name":"mine","realm":"team","image":"img"}`), 404, "not_found")
	// Every other caller gets not_found, as for a task.
	for _, ep := range []string{"ShowDaemon", "StopDaemon", "StartDaemon", "RemoveDaemon"} {
		wantCodeOf(t, mustCall(t, theirs, "POST", taskSvc+"/"+ep, `{"daemon":"live","realm":"sub"}`), 404, "not_found")
		wantCodeOf(t, mustCall(t, theirs, "POST", taskSvc+"/"+ep, `{"daemon":"live","realm":"team/sub"}`), 404, "not_found")
	}
	if ds := callOK(t, theirs, taskSvc+"/ListDaemons", `{}`)["daemons"].([]any); len(ds) != 0 {
		t.Fatalf("another realm lists %v", ds)
	}
	if ds := callOK(t, mine, taskSvc+"/ListDaemons", `{}`)["daemons"].([]any); len(ds) != 1 {
		t.Fatalf("the maker lists %v", ds)
	}
	callOK(t, mine, taskSvc+"/StopDaemon", `{"daemon":"live","realm":"sub"}`)
	callOK(t, mine, taskSvc+"/RemoveDaemon", `{"daemon":"live","realm":"sub"}`)
}

// A task of a daemon is a task of its realm for a caller that names the realm.
func TestEachEndpointOfATaskTakesADaemonTaskWithItsRealm(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", "")
	id := d.starts(1)[0]
	body := `{"task":"` + id + `","realm":"a"}`
	if got := callOK(t, d.root, taskSvc+"/Show", body); got["daemon"] != "live" {
		t.Fatalf("Show with the realm gives %v", got)
	}
	callOK(t, d.root, taskSvc+"/Stop", body)
	callOK(t, d.root, taskSvc+"/Wait", `{"task":"`+id+`","realm":"a","timeout_seconds":5}`)
	if a := mustCall(t, d.root, "POST", taskSvc+"/Output", body); a.status != http.StatusOK {
		t.Fatalf("Output with the realm answers %d %s", a.status, a.body)
	}
	callOK(t, d.root, taskSvc+"/Remove", body)
}

// A task that a task of a daemon runs with no realm named ends with it.
func TestATaskThatATaskOfADaemonRanEndsWithIt(t *testing.T) {
	d := newDaemonTest(t)
	newNamed(t, d.root, `{"name":"t","bind":`+spawning+`}`)
	callOK(t, d.root, taskSvc+"/NewDaemon", `{"name":"live","realm":"t","image":"img","args":["run"]}`)
	outer := d.starts(1)[0]
	inner := spawnIn(t, socketCaller(socketOf(d.dir, outer)), `{"image":"img"}`)
	d.end(outer, "failed", ptr(1))
	waitFor(t, func() bool {
		s := callOK(t, d.root, taskSvc+"/Show", `{"task":"`+inner+`"}`)["state"].(string)
		return runner.Ended(s)
	})
}

// A start that the Runner answers with unavailable may have made a task: the
// removal of it has not landed, and the daemon starts no other meanwhile.
func TestADaemonStartsNoTaskWhileTheRemovalOfAHalfMadeTaskHasNotLanded(t *testing.T) {
	d := newDaemonTest(t, quickRetries)
	d.fr.mu.Lock()
	d.fr.onStart = func(runner.StartInput) error {
		return service.Errorf(service.Unavailable, "the Runner cannot be reached")
	}
	d.fr.removeErr = errDown
	d.fr.mu.Unlock()
	d.make("live", "")
	waitFor(t, func() bool { return d.show("live")["last_state"] == runner.StateFailed })
	d.clk.advance(time.Second)
	d.settle("live")
	if n := len(d.fr.started()); n != 1 {
		t.Fatalf("the daemon started %d tasks while the removal of the first had not landed", n)
	}
	d.fr.mu.Lock()
	d.fr.onStart, d.fr.removeErr = nil, nil
	d.fr.mu.Unlock()
	// The landing of the removal wakes the loop.
	d.starts(2)
}

// A task that a task of a daemon ran with no realm named is a task of the
// daemon: the next run waits for its stop, and the landing of the stop starts
// the next run.
func TestADaemonWaitsForTheStopOfEachTaskBelowIt(t *testing.T) {
	d := newDaemonTest(t, quickRetries)
	newNamed(t, d.root, `{"name":"t","bind":`+spawning+`}`)
	id := callOK(t, d.root, taskSvc+"/NewDaemon", `{"name":"live","realm":"t","image":"img","args":["run"]}`)["id"].(string)
	outer := d.starts(1)[0]
	inner := spawnIn(t, socketCaller(socketOf(d.dir, outer)), `{"image":"img"}`)
	d.fr.mu.Lock()
	d.fr.notDone = true
	d.fr.mu.Unlock()
	endRun(d.fr, outer, runner.StateExited, ptr(0))
	if err := d.l.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	d.clk.advance(time.Hour)
	d.settleID(id)
	// The Runner has had two starts: the task of the daemon and the task below it.
	if n := len(d.fr.started()); n != 2 {
		t.Fatalf("the Runner had %d starts while the stop of %s had not landed", n, inner)
	}
	got := callOK(t, d.root, taskSvc+"/ShowDaemon", `{"daemon":"live","realm":"t"}`)
	if got["state"] != daemonRunning || got["task"] != inner {
		t.Fatalf("the daemon is %v, want running with the task %s", got, inner)
	}
	d.fr.mu.Lock()
	d.fr.notDone = false
	d.fr.mu.Unlock()
	d.starts(3)
}

// A task below the daemon's task is still starting when the daemon's task
// ends, and its start then fails: the end of that start wakes the loop, for
// nothing else would.
func TestAStartBelowTheLastRunThatFailsWakesTheDaemon(t *testing.T) {
	for _, code := range []string{service.InvalidArgument, service.Unavailable} {
		t.Run(code, func(t *testing.T) {
			d := newDaemonTest(t, quickRetries)
			newNamed(t, d.root, `{"name":"t","bind":`+spawning+`}`)
			id := callOK(t, d.root, taskSvc+"/NewDaemon", `{"name":"live","realm":"t","image":"img","args":["run"]}`)["id"].(string)
			outer := d.starts(1)[0]
			in, release := make(chan struct{}), make(chan struct{})
			d.fr.mu.Lock()
			d.fr.onStart = func(runner.StartInput) error {
				close(in)
				<-release
				return service.Errorf(code, "no start")
			}
			d.fr.mu.Unlock()
			inner := socketCaller(socketOf(d.dir, outer))
			answered := make(chan struct{})
			go func() {
				defer close(answered)
				inner("POST", taskSvc+"/Spawn", `{"image":"img"}`)
			}()
			<-in
			d.end(outer, runner.StateExited, ptr(0))
			d.clk.advance(time.Hour)
			d.settleID(id)
			if n := len(d.fr.started()); n != 2 {
				t.Fatalf("the Runner had %d starts while the second was in flight", n)
			}
			d.fr.mu.Lock()
			d.fr.onStart = nil
			d.fr.mu.Unlock()
			close(release)
			d.starts(3)
			<-answered
		})
	}
}

// A crash between the record of a stop and the stop of the task leaves a task
// that runs below a stopped daemon: the Linker that starts next stops it, and
// tries again until the stop has landed.
func TestARestartStopsATaskThatRunsBelowAStoppedDaemon(t *testing.T) {
	d := newDaemonTest(t, quickRetries)
	id := d.make("live", "")
	ids := d.starts(1)
	d.l.mu.Lock()
	rec := d.l.realms[id].rec
	rec.Stopped = true
	err := d.l.writeRecord(rec)
	d.l.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	setStopErr(d.fr, errDown)
	d.restart()
	waitFor(t, func() bool { return len(d.fr.stopped()) >= 2 })
	if d.running() != 1 {
		t.Fatalf("the Runner does not answer, and %d tasks run", d.running())
	}
	setStopErr(d.fr, nil)
	waitFor(t, func() bool { return d.running() == 0 })
	if n := len(d.fr.started()); n != 1 {
		t.Fatalf("%d starts, after the stop of %s", n, ids[0])
	}
	d.settle("live")
	if got := d.show("live"); got["state"] != daemonStopped || got["task"] != nil {
		t.Fatalf("the daemon is %v", got)
	}
}

// While the stop of a task has not landed, the answer about a stopped daemon
// names the task.
func TestAStoppedDaemonShowsTheTaskWhoseStopHasNotLanded(t *testing.T) {
	d := newDaemonTest(t, quickRetries)
	d.make("live", "")
	ids := d.starts(1)
	d.fr.mu.Lock()
	d.fr.notDone = true
	d.fr.mu.Unlock()
	if got := d.call("StopDaemon", "live"); got["done"] != false {
		t.Fatalf("the stop answered %v", got)
	}
	got := d.show("live")
	if got["state"] != daemonStopped || got["task"] != ids[0] {
		t.Fatalf("the daemon is %v, want stopped with the task %s", got, ids[0])
	}
	list := callOK(t, d.root, taskSvc+"/ListDaemons", `{}`)["daemons"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["task"] != ids[0] {
		t.Fatalf("the list is %v", list)
	}
	d.fr.mu.Lock()
	d.fr.notDone = false
	d.fr.mu.Unlock()
	waitFor(t, func() bool { return d.show("live")["task"] == nil })
}

// A daemon's tasks may be at the greatest depth, whatever its realm holds, and
// no deeper.
func TestNewDaemonRefusesByTheDepthOfTheTasks(t *testing.T) {
	d := newDaemonTest(t)
	// name is a chain of realms that hold spawn, down to depth 13. plain
	// and full are at depth 14, and below is at depth 15.
	name := "c"
	newNamed(t, d.root, `{"name":"c","bind":`+spawning+`}`)
	for range runner.MaxDepth - 4 {
		name += "/r"
		newNamed(t, d.root, `{"name":"`+name+`","bind":`+spawning+`}`)
	}
	plain, full := name+"/plain", name+"/full"
	below := plain + "/below"
	newNamed(t, d.root, `{"name":"`+plain+`"}`)
	newNamed(t, d.root, `{"name":"`+below+`"}`)
	newNamed(t, d.root, `{"name":"`+full+`","bind":`+spawning+`}`)
	callOK(t, d.root, taskSvc+"/NewDaemon", `{"name":"live","realm":"`+plain+`","image":"img"}`)
	callOK(t, d.root, realmSvc+"/Bind", `{"realm":"`+plain+`","bind":`+spawning+`}`)
	callOK(t, d.root, taskSvc+"/NewDaemon", `{"name":"x","realm":"`+full+`","image":"img"}`)
	d.starts(2)
	a := mustCall(t, d.root, "POST", taskSvc+"/NewDaemon", `{"name":"x","realm":"`+below+`","image":"img"}`)
	wantCodeOf(t, a, 400, service.InvalidArgument)
	wantMessage(t, a, "the realm is 15 levels below the root, and the tasks of a daemon in it would be 17, and the greatest depth is 16")
}

// A restore refuses a realm and a daemon that are too deep, and nothing by what
// a realm holds. The records that are too deep are written by hand: no call
// makes one.
func TestARestoreRefusesByDepthAlone(t *testing.T) {
	d := newDaemonTest(t)
	name := "c"
	newNamed(t, d.root, `{"name":"c","bind":`+spawning+`}`)
	for range runner.MaxDepth - 3 {
		name += "/r"
		newNamed(t, d.root, `{"name":"`+name+`","bind":`+spawning+`}`)
	}
	// name is at depth 14, deep at depth 15.
	deep := newNamed(t, d.root, `{"name":"`+name+`/deep","bind":`+spawning+`}`)
	moved := newNamed(t, d.root, `{"name":"`+name+`/moved"}`)
	daemon := callOK(t, d.root, taskSvc+"/NewDaemon", `{"name":"live","realm":"`+name+`","image":"img"`+cronEvery5+`}`)["id"].(string)
	d.l.Close()
	for _, id := range []string{moved, daemon} {
		b, err := os.ReadFile(recordFile(d.l, id))
		if err != nil {
			t.Fatal(err)
		}
		var rec map[string]any
		if err := json.Unmarshal(b, &rec); err != nil {
			t.Fatal(err)
		}
		rec["parent"] = deep
		if b, err = json.Marshal(rec); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(recordFile(d.l, id), b, 0o600); err != nil {
			t.Fatal(err)
		}
		d.fr.forget(id)
	}
	d.restart()
	d.l.mu.Lock()
	defer d.l.mu.Unlock()
	if c := d.l.realms[deep]; c == nil || !c.held.has(keyShown(RealmService)) || !c.held.has(keyShown(TaskService)) {
		t.Errorf("the realm at depth 15 that holds both services did not restore")
	}
	if d.l.realms[moved] != nil {
		t.Errorf("a realm at depth 16 restored")
	}
	if d.l.realms[daemon] != nil {
		t.Errorf("a daemon whose tasks would be at depth 17 restored")
	}
}

// cronEvery5 is the member of NewDaemon that gives a schedule of every five
// minutes. The fake clock begins at 03:04:05.
const cronEvery5 = `,"cron":"*/5 * * * *"`

// nextAt returns the time that show gives for the next start.
func (d *daemonTest) nextAt(name string) time.Time {
	d.t.Helper()
	got := d.show(name)
	next, err := time.Parse(time.RFC3339, got["next_at"].(string))
	if got["state"] != daemonWaiting || err != nil {
		d.t.Fatalf("the daemon is %v, want one that waits", got)
	}
	return next
}

func clockAt(h, m, s int) time.Time { return time.Date(2030, 1, 2, h, m, s, 0, time.UTC) }

func TestNewDaemonWithCronStartsNoTaskAndShowsTheNextTime(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", cronEvery5)
	d.clk.waitWaits(t, 1)
	d.settle("live")
	if n := len(d.fr.started()); n != 0 {
		t.Fatalf("daemon new started %d tasks", n)
	}
	got := d.show("live")
	if got["cron"] != "*/5 * * * *" || !d.nextAt("live").Equal(clockAt(3, 5, 0)) {
		t.Fatalf("the daemon is %v, want its expression and the next time 03:05", got)
	}
	list := callOK(t, d.root, taskSvc+"/ListDaemons", `{}`)["daemons"].([]any)[0].(map[string]any)
	if list["cron"] != "*/5 * * * *" || list["next_at"] == nil {
		t.Fatalf("the list gives %v", list)
	}
}

func TestADaemonWithCronStartsATaskAtAMatchingTime(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", cronEvery5)
	d.clk.waitWaits(t, 1)
	d.clk.advance(55 * time.Second) // 03:05:00
	d.starts(1)
	d.end(d.fr.started()[0].ID, runner.StateExited, ptr(0))
	d.clk.waitWaits(t, 1)
	// The wait of the other daemons does not apply: the next start is a
	// matching time, and not a second later.
	if got := d.nextAt("live"); !got.Equal(clockAt(3, 10, 0)) {
		t.Fatalf("the next start is %v, want 03:10", got)
	}
	d.clk.advance(5 * time.Minute)
	d.starts(2)
}

func TestTimesThatPassDuringOneTaskGiveOneStart(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", cronEvery5)
	d.clk.waitWaits(t, 1)
	d.clk.advance(55 * time.Second)
	id := d.starts(1)[0]
	d.clk.advance(12 * time.Minute) // 03:17: the times 03:10 and 03:15 pass
	d.settle("live")
	if n := len(d.fr.started()); n != 1 {
		t.Fatalf("a time came while a task ran, and %d tasks started", n)
	}
	d.end(id, runner.StateExited, ptr(0))
	id = d.starts(2)[1]
	d.end(id, runner.StateExited, ptr(0))
	d.clk.waitWaits(t, 1)
	if n := len(d.fr.started()); n != 2 {
		t.Fatalf("the two times gave %d starts, want 2 in all", n)
	}
	if got := d.nextAt("live"); !got.Equal(clockAt(3, 20, 0)) {
		t.Fatalf("the next start is %v, want 03:20", got)
	}
}

func TestAFailureDoesNotMoveTheCronSchedule(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", cronEvery5)
	d.clk.waitWaits(t, 1)
	d.clk.advance(55 * time.Second)
	id := d.starts(1)[0]
	d.clk.advance(time.Second)
	d.end(id, runner.StateFailed, ptr(1))
	d.clk.waitWaits(t, 1)
	if got := d.nextAt("live"); !got.Equal(clockAt(3, 10, 0)) {
		t.Fatalf("after a failure the next start is %v, want 03:10", got)
	}
	d.clk.advance(2 * time.Second) // the wait of other daemons would have ended
	d.settle("live")
	if n := len(d.fr.started()); n != 1 {
		t.Fatalf("a task started after the wait of a daemon with no cron: %d starts", n)
	}
}

// A start that fails ran no task, so it does not serve its time: the daemon
// tries again after the wait of the other daemons, until a start passes. A
// monthly daemon must not lose its month to one error of the Runner.
func TestACronStartThatFailsTriesAgainAfterAWait(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", cronEvery5)
	d.clk.waitWaits(t, 1)
	d.fr.mu.Lock()
	d.fr.onStart = func(runner.StartInput) error { return service.Errorf(service.InvalidArgument, "the image is gone") }
	d.fr.mu.Unlock()
	d.clk.advance(55 * time.Second) // 03:05:00
	d.clk.waitWaits(t, 1)
	if got := d.show("live"); got["last_state"] != runner.StateFailed || !d.nextAt("live").Equal(clockAt(3, 5, 1)) {
		t.Fatalf("after a start that failed the daemon is %v, want a wait to 03:05:01", got)
	}
	d.clk.advance(time.Second)
	d.clk.waitWaits(t, 1)
	if got := d.nextAt("live"); !got.Equal(clockAt(3, 5, 3)) {
		t.Fatalf("after a second start that failed the next start is %v, want 03:05:03", got)
	}
	d.fr.mu.Lock()
	d.fr.onStart = nil
	d.fr.mu.Unlock()
	d.clk.advance(2 * time.Second)
	id := d.starts(3)[2]
	if got := d.show("live"); got["state"] != daemonRunning || got["starts"] != float64(1) {
		t.Fatalf("after a start that passed the daemon is %v", got)
	}
	d.end(id, runner.StateExited, ptr(0))
	d.clk.waitWaits(t, 1)
	if got := d.nextAt("live"); !got.Equal(clockAt(3, 10, 0)) {
		t.Fatalf("after the run the next start is %v, want 03:10", got)
	}
}

// After a start that failed, a restart of the Linker finds the time unserved
// and starts one task at once.
func TestACronTimeWhoseStartFailedIsServedAfterARestart(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", cronEvery5)
	d.clk.waitWaits(t, 1)
	d.fr.mu.Lock()
	d.fr.onStart = func(runner.StartInput) error { return service.Errorf(service.Unavailable, "the Runner is away") }
	d.fr.mu.Unlock()
	d.clk.advance(55 * time.Second) // 03:05:00
	d.clk.waitWaits(t, 1)
	d.fr.mu.Lock()
	d.fr.onStart = nil
	d.fr.mu.Unlock()
	d.restartAt(d.clk.Now())
	d.starts(2)
}

func TestACronDaemonThatMissedATimeStartsOnceAfterARestart(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", cronEvery5)
	d.clk.waitWaits(t, 1)
	d.clk.advance(55 * time.Second)
	d.end(d.starts(1)[0], runner.StateExited, ptr(0))
	d.clk.waitWaits(t, 1)
	// The times 03:10 and 03:15 pass while the Linker is away.
	d.restartAt(clockAt(3, 17, 0))
	id := d.starts(2)[1]
	d.end(id, runner.StateExited, ptr(0))
	d.clk.waitWaits(t, 1)
	if got := d.nextAt("live"); !got.Equal(clockAt(3, 20, 0)) {
		t.Fatalf("after the catch-up the next start is %v, want 03:20", got)
	}
	// It is once: a next restart before 03:20 starts nothing.
	d.restartAt(clockAt(3, 19, 0))
	d.clk.waitWaits(t, 1)
	d.settle("live")
	if n := len(d.fr.started()); n != 2 {
		t.Fatalf("a restart with no time missed started a task: %d starts", n)
	}
}

func TestARebootStartsACronDaemonOnlyWhenItMissedATime(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", cronEvery5)
	d.clk.waitWaits(t, 1)
	d.clk.advance(55 * time.Second)
	d.starts(1)
	d.l.Close()
	reboot(t, d.fr, d.dir)
	d.restartAt(clockAt(3, 7, 0))
	d.clk.waitWaits(t, 1)
	d.settle("live")
	if n := len(d.fr.started()); n != 1 {
		t.Fatalf("a reboot with no time missed started a task: %d starts", n)
	}
	if got := d.nextAt("live"); !got.Equal(clockAt(3, 10, 0)) {
		t.Fatalf("after the reboot the next start is %v, want 03:10", got)
	}
	d.l.Close()
	reboot(t, d.fr, d.dir)
	d.restartAt(clockAt(3, 12, 0))
	d.starts(2)
}

func TestAStoppedCronDaemonMissesNoTime(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", cronEvery5)
	d.clk.waitWaits(t, 1)
	d.call("StopDaemon", "live")
	d.clk.advance(time.Hour)
	d.restartAt(clockAt(4, 4, 5))
	d.settle("live")
	if n := len(d.fr.started()); n != 0 {
		t.Fatalf("a stopped daemon started %d tasks", n)
	}
	// A start with now begins a task, and the times that passed during the
	// stop give no second one.
	callOK(t, d.root, taskSvc+"/StartDaemon", `{"daemon":"live","realm":"a","now":true}`)
	id := d.starts(1)[0]
	d.end(id, runner.StateExited, ptr(0))
	d.clk.waitWaits(t, 1)
	d.settle("live")
	if n := len(d.fr.started()); n != 1 {
		t.Fatalf("%d tasks started, want 1", n)
	}
	if got := d.nextAt("live"); !got.Equal(clockAt(4, 5, 0)) {
		t.Fatalf("the next start is %v, want 04:05", got)
	}
}

func TestADaemonWithoutCronGivesNoExpressionAndStartsAtOnce(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", "")
	d.starts(1)
	if _, ok := d.show("live")["cron"]; ok {
		t.Fatalf("a daemon with no cron shows one: %v", d.show("live"))
	}
	raw, err := os.ReadFile(recordFile(d.l, d.show("live")["id"].(string)))
	if err != nil || strings.Contains(string(raw), "cron") {
		t.Fatalf("the record of a daemon with no cron holds cron: %v %s", err, raw)
	}
}

func TestNewDaemonRefusesAnExpressionThatItNames(t *testing.T) {
	d := newDaemonTest(t)
	for expr, field := range map[string]string{"61 * * * *": "minute", "* * * * 7": "day of the week", "@daily": "five fields", "* * * jan *": "month"} {
		a := mustCall(t, d.root, "POST", taskSvc+"/NewDaemon", `{"name":"x","realm":"a","image":"img","cron":"`+expr+`"}`)
		wantCodeOf(t, a, 400, "invalid_argument")
		if !strings.Contains(string(a.body), field) {
			t.Errorf("the refusal of %q does not name %q: %s", expr, field, a.body)
		}
	}
}

func TestACronDaemonWithNoNextTimeDoesNotStart(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", cronEvery5)
	d.clk.waitWaits(t, 1)
	id := d.show("live")["id"].(string)
	d.l.mu.Lock()
	c := d.l.realms[id]
	c.run.sched = &cron.Schedule{} // matches no time
	d.l.mu.Unlock()
	act, until := d.l.daemonStep(c, false)
	d.l.mu.Lock()
	out := d.l.daemonOut(nil, c)
	d.l.mu.Unlock()
	if act != daemonWait || !until.IsZero() {
		t.Fatalf("daemonStep = %v, %v; want a wait with no time", act, until)
	}
	if out.State != daemonWaiting || !out.NextAt.IsZero() {
		t.Fatalf("Show gives %v with next_at %v; want waiting with no next_at", out.State, out.NextAt)
	}
}

func TestACronDaemonAtTheLastMatchOfNineYearsStartsNoTask(t *testing.T) {
	d := newDaemonTest(t)
	d.clk.now = time.Date(2043, 2, 1, 0, 0, 0, 0, time.UTC)
	d.make("live", `,"cron":"0 0 */31 2 0"`)
	d.clk.waitWaits(t, 1)
	d.settle("live")
	if n := len(d.fr.started()); n != 0 {
		t.Fatalf("the daemon started %d tasks, and its next time is in 2054", n)
	}
	if got := d.nextAt("live"); !got.Equal(time.Date(2054, 2, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("next_at = %v, want 2054-02-01", got)
	}
}

func TestShowOfADaemonGivesTheImageThatAStartUsesNow(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", "")
	id := d.starts(1)[0]
	d.call("StopDaemon", "live")
	d.end(id, runner.StateStopped, nil)
	giveRoot(t, d.root, `"images":{"img3":"localhost/other"}`)
	callOK(t, d.root, realmSvc+"/Bind", `{"realm":"a","images":{"img":"img3"}}`)
	if got := d.show("live")["image"]; got != "localhost/other" {
		t.Fatalf("Show gives the image %v, want localhost/other", got)
	}
	if got := callOK(t, d.root, taskSvc+"/ListDaemons", `{}`)["daemons"].([]any)[0].(map[string]any)["image"]; got != "localhost/other" {
		t.Fatalf("List gives the image %v, want localhost/other", got)
	}
	d.call("StartDaemon", "live")
	d.starts(2)
	if got := d.fr.started()[1].Image; got != "localhost/other" {
		t.Fatalf("the start sent the image %v, want localhost/other", got)
	}
}

func TestShowOfADaemonWhoseWordIsNotHeldGivesNoImageAndAStartFails(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", "")
	id := d.starts(1)[0]
	d.call("StopDaemon", "live")
	d.end(id, runner.StateStopped, nil)
	giveRoot(t, d.root, `"images":{"other":"localhost/other"}`)
	callOK(t, d.root, realmSvc+"/Bind", `{"realm":"a","exact":true,"images":{"other":"other"}}`)
	if got := d.show("live")["image"]; got != "" {
		t.Fatalf("Show gives the image %v, want none", got)
	}
	if got := callOK(t, d.root, taskSvc+"/ListDaemons", `{}`)["daemons"].([]any)[0].(map[string]any)["image"]; got != "" {
		t.Fatalf("List gives the image %v, want none", got)
	}
	d.call("StartDaemon", "live")
	waitFor(t, func() bool { return d.show("live")["last_state"] == runner.StateFailed })
	if n := len(d.fr.started()); n != 1 {
		t.Fatalf("%d tasks started, want only the first", n)
	}
}

// A StopDaemon whose record cannot be written, as on a full disk, stops the
// task of the daemon in the Runner all the same, starts no task after it
// while this Linker runs, and says that the record failed.
func TestAStopOfADaemonThatCannotBeRecordedStopsItsTask(t *testing.T) {
	store := &refusing{ops: []string{"write"}}
	d := newDaemonTest(t, store.config)
	d.make("live", "")
	ids := d.starts(1)
	store.on.Store(true)
	a := mustCall(t, d.root, "POST", taskSvc+"/StopDaemon", `{"daemon":"live","realm":"a"}`)
	wantCodeOf(t, a, http.StatusInternalServerError, service.Internal)
	wantSays(t, messageOf(a), "daemon live is stopped", "cannot record", "starts it again")
	if got := d.fr.stopped(); !slices.Equal(got, ids) {
		t.Fatalf("the Runner was asked to stop %v, want %v", got, ids)
	}
	// The end comes from the Runner, and the daemon starts no task after it.
	store.on.Store(false)
	d.end(ids[0], "stopped", nil)
	d.settle("live")
	if got := d.show("live")["state"]; got != "stopped" {
		t.Errorf("the daemon is %v, want stopped", got)
	}
	if n := len(d.fr.started()); n != 1 {
		t.Errorf("the Runner had %d starts, want 1", n)
	}
}

// A StopDaemon that cannot write, and whose stop has not landed, says so: the
// task runs still.
func TestAStopOfADaemonThatCannotBeRecordedAndHasNotLandedSaysSo(t *testing.T) {
	store := &refusing{ops: []string{"write"}}
	d := newDaemonTest(t, store.config)
	d.make("live", "")
	d.starts(1)
	store.on.Store(true)
	setNotDone(d.fr, true)
	a := mustCall(t, d.root, "POST", taskSvc+"/StopDaemon", `{"daemon":"live","realm":"a"}`)
	wantCodeOf(t, a, http.StatusInternalServerError, service.Internal)
	wantSays(t, messageOf(a), "daemon live is being stopped, and the stop has not landed", "cannot record")
}

// A StopDaemon after one whose record could not be written writes the stop,
// also when the task ended meanwhile: the record on the disk holds it, and the
// next Linker starts no task. While the record cannot be written, each
// StopDaemon says so.
func TestAStopOfADaemonThatWasNotRecordedIsRecordedByTheNextStop(t *testing.T) {
	store := &refusing{ops: []string{"write"}}
	d := newDaemonTest(t, store.config)
	id := d.make("live", "")
	ids := d.starts(1)
	store.on.Store(true)
	wantCodeOf(t, mustCall(t, d.root, "POST", taskSvc+"/StopDaemon", `{"daemon":"live","realm":"a"}`), http.StatusInternalServerError, service.Internal)
	// The task ends while no write lands, so no write of its end carries the stop.
	d.end(ids[0], "stopped", nil)
	d.settle("live")
	a := mustCall(t, d.root, "POST", taskSvc+"/StopDaemon", `{"daemon":"live","realm":"a"}`)
	wantCodeOf(t, a, http.StatusInternalServerError, service.Internal)
	wantSays(t, messageOf(a), "daemon live is stopped", "cannot record", "starts it again")
	store.on.Store(false)
	d.call("StopDaemon", "live")
	if got := readRecordMap(t, d.l, id)["stopped"]; got != true {
		t.Errorf("the record of the daemon holds stopped %v, want true", got)
	}
	d.restart()
	if got := d.show("live")["state"]; got != daemonStopped {
		t.Errorf("after a restart the daemon is %v, want stopped", got)
	}
	if n := len(d.fr.started()); n != 1 {
		t.Errorf("the Runner had %d starts, want 1", n)
	}
}

// A Remove of a realm whose record cannot be written stops no daemon of the
// realm, and says so: when the Linker can write again, the daemon starts its
// next task.
func TestARemoveThatCannotBeRecordedSaysThatItsDaemonsStartAgain(t *testing.T) {
	store := &refusing{ops: []string{"write", "remove"}}
	d := newDaemonTest(t, store.config)
	d.make("live", "")
	ids := d.starts(1)
	store.on.Store(true)
	a := removeOf(t, d.root, "a")
	wantCodeOf(t, a, http.StatusInternalServerError, service.Internal)
	wantSays(t, messageOf(a), "the realm is not removed, and its daemons start tasks again when the Linker can write: remove it then")
	store.on.Store(false)
	d.end(ids[0], "stopped", nil)
	d.clk.waitWaits(t, 1)
	d.clk.advance(time.Second)
	d.starts(2)
	if got := d.show("live")["state"]; got != daemonRunning {
		t.Errorf("the daemon is %v, want running", got)
	}
}
