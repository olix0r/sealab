package linker

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// states returns the state of the one daemon of realm a as each call that
// gives it: ShowDaemon, ListDaemons, List of the tasks, Show of the realm and
// StartDaemon, which changes nothing for a daemon that is not stopped.
func (d *daemonTest) states(name string) map[string]any {
	d.t.Helper()
	first := func(out map[string]any) any {
		return out["daemons"].([]any)[0].(map[string]any)["state"]
	}
	out := map[string]any{
		"ShowDaemon":  d.show(name)["state"],
		"ListDaemons": first(callOK(d.t, d.root, taskSvc+"/ListDaemons", `{}`)),
		"List":        first(callOK(d.t, d.root, taskSvc+"/List", `{}`)),
		"realm Show":  first(callOK(d.t, d.root, realmSvc+"/Show", `{"realm":"a"}`)),
	}
	if out["ShowDaemon"] != daemonStopped {
		out["StartDaemon"] = d.call("StartDaemon", name)["state"]
	}
	return out
}

// wantStates fails for each call that does not give the daemon the state want.
func (d *daemonTest) wantStates(name, want string) {
	d.t.Helper()
	for call, state := range d.states(name) {
		if state != want {
			d.t.Errorf("%s gives the state %v, want %s", call, state, want)
		}
	}
}

// holdStarts makes each Start of the Runner wait for the function that it
// returns, and returns the error of fail then.
func (d *daemonTest) holdStarts(fail error) (release func()) {
	held := make(chan struct{})
	d.fr.mu.Lock()
	d.fr.onStart = func(runner.StartInput) error { <-held; return fail }
	d.fr.mu.Unlock()
	release = sync.OnceFunc(func() { close(held) })
	d.t.Cleanup(release)
	return release
}

// setRun makes the Runner give the task id the state.
func (d *daemonTest) setRun(id, state string) {
	d.fr.mu.Lock()
	defer d.fr.mu.Unlock()
	a := d.fr.runs[id]
	a.run.State = state
	d.fr.runs[id] = a
}

func TestADaemonIsStartingUntilTheStartOfItsTaskReturns(t *testing.T) {
	d := newDaemonTest(t)
	release := d.holdStarts(nil)
	d.make("live", "")
	waitFor(t, func() bool { return len(d.fr.started()) == 1 })
	d.wantStates("live", "starting")
	if got := d.show("live"); got["task"] != d.fr.started()[0].ID || got["next_at"] != nil {
		t.Errorf("the starting daemon is %v, want its task and no next_at", got)
	}
	release()
	// A wait for the daemon goes through starting, and ends.
	waitFor(t, func() bool { return d.show("live")["state"] == daemonRunning })
	d.wantStates("live", daemonRunning)
}

// The Runner's Start returns before the container runs.
func TestADaemonIsStartingWhileTheRunnerStartsItsTask(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", "")
	id := d.starts(1)[0]
	d.setRun(id, runner.StateStarting)
	d.wantStates("live", "starting")
	d.setRun(id, runner.StateRunning)
	d.wantStates("live", daemonRunning)

	// A Runner that was read before it had the task does not hold it.
	d.fr.mu.Lock()
	a := d.fr.runs[id]
	delete(d.fr.runs, id)
	d.fr.mu.Unlock()
	if got := d.show("live")["state"]; got != "starting" {
		t.Errorf("with a task that the Runner does not hold the state is %v, want starting", got)
	}
	d.fr.mu.Lock()
	d.fr.runs[id] = a
	d.fr.mu.Unlock()

	// A stop that has not landed is not a start.
	d.setRun(id, runner.StateStarting)
	d.fr.mu.Lock()
	d.fr.notDone = true
	d.fr.mu.Unlock()
	callOK(t, d.root, taskSvc+"/Stop", `{"task":"`+id+`"}`)
	if got := d.show("live")["state"]; got != daemonRunning {
		t.Errorf("with a stop that has not landed the state is %v, want running", got)
	}
}

func TestAStoppedDaemonStaysStoppedWhileItsTaskStarts(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", "")
	id := d.starts(1)[0]
	d.setRun(id, runner.StateStarting)
	d.fr.mu.Lock()
	d.fr.notDone = true
	d.fr.mu.Unlock()
	d.call("StopDaemon", "live")
	d.wantStates("live", daemonStopped)
}

func TestADaemonIsStartingAfterAFailedStartAndItsWait(t *testing.T) {
	for name, extra := range map[string]string{"no schedule": "", "cron": `,"cron":"* * * * *"`} {
		t.Run(name, func(t *testing.T) {
			d := newDaemonTest(t)
			d.fr.onStart = func(runner.StartInput) error { return errors.New("no image") }
			d.make("live", extra)
			if extra != "" {
				d.clk.waitWaits(t, 1)
				d.clk.advance(time.Minute)
			}
			waitFor(t, func() bool { return d.show("live")["last_state"] == runner.StateFailed })
			d.clk.waitWaits(t, 1)
			d.wantStates("live", daemonWaiting)
			release := d.holdStarts(nil)
			d.clk.advance(time.Minute)
			waitFor(t, func() bool { return len(d.fr.started()) == 2 })
			d.wantStates("live", "starting")
			if got := d.show("live"); got["last_state"] != runner.StateFailed || got["next_at"] != nil {
				t.Errorf("the starting daemon is %v, want the failed last run and no next_at", got)
			}
			release()
			waitFor(t, func() bool { return d.show("live")["state"] == daemonRunning })
		})
	}
}

// Show and List say that they cannot read the state. A StartDaemon has
// done its work by then, and does not claim that the task runs.
func TestADaemonWhoseTaskCannotBeReadIsNotRunning(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", "")
	d.starts(1)
	d.fr.mu.Lock()
	d.fr.listErr = service.Errorf(service.Unavailable, "down")
	d.fr.mu.Unlock()
	for _, call := range []struct{ endpoint, body string }{
		{"/ShowDaemon", `{"daemon":"live","realm":"a"}`},
		{"/ListDaemons", `{}`},
	} {
		if a := mustCall(t, d.root, "POST", taskSvc+call.endpoint, call.body); a.status != 503 {
			t.Errorf("%s answers %d, want 503", call.endpoint, a.status)
		}
	}
	if got := d.call("StartDaemon", "live")["state"]; got != "starting" {
		t.Errorf("StartDaemon gives the state %v, want starting", got)
	}
}

// A NewDaemon has made the daemon before it reads the task, so it answers.
func TestNewDaemonAnswersWhenItsTaskCannotBeRead(t *testing.T) {
	d := newDaemonTest(t)
	d.fr.mu.Lock()
	d.fr.listErr = service.Errorf(service.Unavailable, "down")
	d.fr.mu.Unlock()
	a := mustCall(t, d.root, "POST", taskSvc+"/NewDaemon", `{"name":"live","realm":"a","image":"img","args":["run"]}`)
	if a.status != 200 {
		t.Fatalf("NewDaemon answers %d, want 200", a.status)
	}
	got := a.body
	d.fr.mu.Lock()
	d.fr.listErr = nil
	d.fr.mu.Unlock()
	if want := `"id":"` + d.show("live")["id"].(string) + `"`; !strings.Contains(string(got), want) {
		t.Errorf("NewDaemon answers %s, want it to hold %s", got, want)
	}
}

// The answer that a change makes when it cannot read the protocols has the
// daemons, with the state of each.
func TestARealmShowWithNoProtocolsReadsTheStateOfItsDaemons(t *testing.T) {
	d := newDaemonTest(t)
	d.make("live", "")
	d.starts(1)
	x, err := d.l.realmNamed(nil, "a")
	if err != nil {
		t.Fatal(err)
	}
	// Each place for an answer that reads descriptions is taken.
	d.l.root.describeTimeout = time.Millisecond
	for range cap(d.l.root.describing) {
		d.l.root.describing <- struct{}{}
	}
	out, err := d.l.describeRealm(t.Context(), nil, d.l.root, x)
	if err == nil {
		t.Fatal("the protocols were read")
	}
	if len(out.Daemons) != 1 || out.Daemons[0].State != daemonRunning {
		t.Errorf("the daemons are %+v, want one that runs", out.Daemons)
	}
}
