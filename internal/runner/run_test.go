package runner

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// runRunner returns a Runner that has an output directory and a sealab-tether,
// as each installed Runner does, and a realm directory for each of ids.
func runRunner(t *testing.T, limit int64, ids ...string) (*Runner, http.Handler, *fakeManager, string) {
	t.Helper()
	r, _, f, out := outputRunner(t, limit)
	r.SealabTether = "/opt/sealab-tether"
	for _, id := range ids {
		if err := os.Mkdir(filepath.Join(r.Realms, id), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return r, service.Handler(r.Services()...), f, out
}

func startDetached(t *testing.T, h http.Handler, id string) {
	t.Helper()
	call(t, h, "/sealab.runner.Write/Start", `{"id":"`+id+`","image":"localhost/i"}`, &struct{}{})
}

// A detached task with no tethers has one unit, whose main process is
// "sealab-tether run" with podman's line as its arguments. The Runner makes the
// files of both streams first, and no logger.
func TestADetachedTaskWithNoTethersIsOneUnitOfSealabTetherRun(t *testing.T) {
	r, h, f, out := runRunner(t, 0, "ab12")
	startDetached(t, h, "ab12")
	unit := "sealab-realm-ab12.service"
	if want := []string{"sealab.slice", "sealab-realm.slice", "sealab-realm-ab12.slice", unit}; !slices.Equal(f.order, want) {
		t.Fatalf("made %q, want %q", f.order, want)
	}
	pid := filepath.Join(out, "ab12.pid")
	want := Command{
		Argv: []string{
			"/opt/sealab-tether", "run",
			"--stdout", filepath.Join(out, "ab12"), "--stdout-keep", "1048576",
			"--stderr", filepath.Join(out, "ab12.log"), "--stderr-keep", "16777216",
			"--pidfile", pid, "--",
			"/usr/bin/podman", "run", "--rm",
			"--cgroups=split", "--detach", "--sdnotify=ignore", "--conmon-pidfile=" + pid, "--replace",
			"--network=none", "--pull=never", "--log-driver=passthrough",
			"--read-only", "--read-only-tmpfs=true", "--image-volume=ignore",
			"--no-healthcheck",
			"--systemd=false", "--passwd=false",
			"--cap-drop=all", "--security-opt=no-new-privileges",
			"--security-opt=seccomp=" + filepath.Join(out, "seccomp.json"),
			"--label=io.containers.capabilities=",
			"--name=sealab-task-ab12",
			"--volume=" + r.Realms + "/ab12:/run/sealab:ro",
			"--", "localhost/i",
		},
		Stop: []string{
			"/usr/bin/podman", "rm", "--force", "--ignore", "--volumes", "--time=10",
			"--", "sealab-task-ab12",
		},
		NotifyMain: true,
	}
	if got := f.started[unit]; !reflect.DeepEqual(got, want) {
		t.Fatalf("command\n got %+v\nwant %+v", got, want)
	}
	for _, name := range []string{"ab12", "ab12.log"} {
		info, err := os.Stat(filepath.Join(out, name))
		if err != nil || info.Size() != 0 || info.Mode().Perm() != 0o600 {
			t.Errorf("the file %s is %+v (%v), want empty with mode 0600", name, info, err)
		}
	}
}

// The tether takes a bound from 4096 bytes to 1 GiB for each stream, and the
// Runner keeps no more than 1 GiB of a result.
func TestTheBoundThatTheTetherGetsIsTheLimitWithinItsRange(t *testing.T) {
	for limit, want := range map[int64]int64{100: 4096, 8192: 8192, 5 << 30: 1 << 30} {
		r, h, f, _ := runRunner(t, limit, "ab12")
		startDetached(t, h, "ab12")
		argv := f.started["sealab-realm-ab12.service"].Argv
		i := slices.Index(argv, "--stdout-keep")
		if i < 0 || argv[i+1] != strconv.FormatInt(want, 10) {
			t.Errorf("with the limit %d the line is %q, want --stdout-keep %d", limit, argv, want)
		}
		if got := r.outputs().limit; got > 1<<30 {
			t.Errorf("with the limit %d the Runner keeps %d bytes", limit, got)
		}
	}
}

// The tether writes up to the end of a block, and the Runner reports and sends
// its own limit of those bytes alone as kept.
func TestTheRunnerKeepsItsLimitOfAResultThatTheTetherWroteToABlock(t *testing.T) {
	_, h, f, out := runRunner(t, 100, "ab12")
	startDetached(t, h, "ab12")
	printed(t, out, "ab12", make([]byte, 4096))
	if err := os.Truncate(filepath.Join(out, "ab12"), 9000); err != nil {
		t.Fatal(err)
	}
	f.units["sealab-realm-ab12.service"] = Unit{Name: "sealab-realm-ab12.service", Description: "sealab task", Active: "failed", ExitCode: code(3)}
	var task Task
	call(t, h, "/"+ReadService+"/Get", `{"id":"ab12"}`, &task)
	if task.OutputKept != 100 || task.OutputDropped != 8900 {
		t.Errorf("Get gives %d kept and %d dropped, want 100 and 8900", task.OutputKept, task.OutputDropped)
	}
	if _, _, got := outputOf(t, h, "/", "ab12"); len(got) != 100 {
		t.Errorf("Output gives %d bytes, want 100", len(got))
	}
}

// A task with tethers and an attached task keep their loggers and their units,
// whose first process is podman.
func TestATaskWithTethersAndAnAttachedTaskKeepTheirLoggers(t *testing.T) {
	r, h, f, _ := runRunner(t, 0, "ab12", "cd34")
	call(t, h, "/sealab.runner.Write/Start", `{"id":"ab12","image":"localhost/i","tethers":["out tls to api.example.com:443"]}`, &struct{}{})
	sock := servicetest.Listen(t, service.Handler(r.Services()...))
	resp := servicetest.Post(t, sock, "/", "/sealab.runner.Write/StartForeground", strings.NewReader(`{"id":"cd34","image":"localhost/i"}`))
	resp.Body.Close()
	for _, id := range []string{"ab12", "cd34"} {
		got := f.started["sealab-realm-"+id+".service"]
		if got.NotifyMain || len(got.Argv) < 2 || got.Argv[0] != "/usr/bin/podman" || !slices.Contains(got.Argv, "--sdnotify=conmon") {
			t.Errorf("the unit of %s is %+v, want podman's own", id, got)
		}
		if !slices.Contains(got.After, "sealab-log-"+id+".service") || f.loggers["sealab-log-"+id+".service"].argv == nil {
			t.Errorf("the task %s has no logger: After %q", id, got.After)
		}
	}
}

// A task of "sealab-tether run" whose main process did not exit has no status of
// its own: the tether was killed or crashed. A stop that the Runner asked for
// stays stopped, and a task of the earlier units ends by itself.
func TestAMainProcessThatDidNotExitFailsTheTaskForTheReasonTether(t *testing.T) {
	const cldKilled, cldDumped = 2, 3
	r, h, f, _ := runRunner(t, 0, "killed", "dumped", "clean", "exit", "stop", "old")
	from := waitAs(t, h, "/", WaitInput{})
	for _, id := range []string{"killed", "dumped", "clean", "exit", "stop"} {
		startDetached(t, h, id)
		runs(r, "/"+id)
	}
	f.add("/old", "sealab task", "active")
	runs(r, "/old")
	call(t, h, "/sealab.runner.Write/Stop", `{"id":"stop"}`, &struct{}{})
	fail := func(id string, execCode int32, status *int) {
		f.units["sealab-realm-"+id+".service"] = Unit{Name: "sealab-realm-" + id + ".service", Description: "sealab task", Active: "failed", ExitCode: status}
		ends(r, "/"+id, execCode, 9, "failed")
	}
	fail("killed", cldKilled, nil)
	fail("dumped", cldDumped, nil)
	// A signal that systemd counts as clean leaves the unit inactive.
	ends(r, "/clean", cldKilled, 2, "inactive")
	delete(f.units, "sealab-realm-clean.service")
	fail("exit", cldExited, code(9))
	ends(r, "/stop", cldKilled, 9, "failed")
	fail("old", cldKilled, nil)
	got := waitAs(t, h, "/", WaitInput{Cursor: from.Cursor})
	for id, want := range map[string]struct {
		state, reason string
	}{
		"killed": {StateFailed, ReasonTether},
		"dumped": {StateFailed, ReasonTether},
		"clean":  {StateFailed, ReasonTether},
		"exit":   {StateFailed, ReasonSelf},
		"stop":   {StateStopped, ReasonStopped},
		"old":    {StateFailed, ReasonSelf},
	} {
		var task Task
		call(t, h, "/"+ReadService+"/Get", `{"id":"`+id+`"}`, &task)
		i := slices.IndexFunc(got.Events, func(e Event) bool { return e.ID == id && e.State != StateRunning })
		if i < 0 {
			t.Errorf("%s: no end in %s", id, showEvents(got.Events))
			continue
		}
		ev := got.Events[i]
		if ev.State != want.state || ev.Reason != want.reason || task.State != want.state || task.Reason != want.reason {
			t.Errorf("%s: the event gives %s for %s, Get %s for %s, want %s for %s", id, ev.State, ev.Reason, task.State, task.Reason, want.state, want.reason)
		}
		if want.reason == ReasonTether && (ev.ExitCode != nil || task.ExitCode != nil) {
			t.Errorf("%s: the end has a status: %s", id, showEvents([]Event{ev}))
		}
	}
}

// A Runner that starts after the end, and so saw no signal of it, gives the
// same reason from systemd's listing.
func TestARunnerThatStartsAfterATetherDiedGivesTheReasonTether(t *testing.T) {
	r, h, f, out := runRunner(t, 0, "ab12")
	startDetached(t, h, "ab12")
	f.units["sealab-realm-ab12.service"] = Unit{Name: "sealab-realm-ab12.service", Description: "sealab task", Active: "failed"}
	next := &Runner{Manager: f, Podman: r.Podman, Realms: r.Realms, Output: out}
	var got listOutput
	call(t, service.Handler(next.Services()...), "/"+ReadService+"/List", `{}`, &got)
	if len(got.Tasks) != 1 || got.Tasks[0].Reason != ReasonTether || got.Tasks[0].ExitCode != nil {
		t.Fatalf("List gives %+v, want the reason %q and no status", got.Tasks, ReasonTether)
	}
}

// A follow of the log of a task with no logger ends when the task's unit has
// ended.
func TestAFollowOfTheLogOfATaskOfOneUnitEndsWithTheUnit(t *testing.T) {
	r, m, _, out := logRunner(t, 0)
	r.SealabTether = "/opt/sealab-tether"
	// The manager of logRunner holds a logger of a loaded until gone, and this
	// task has none.
	m.gone.Store(true)
	if err := os.Mkdir(filepath.Join(r.Realms, "b"), 0o700); err != nil {
		t.Fatal(err)
	}
	h := service.Handler(r.Services()...)
	startDetached(t, h, "b")
	sock := servicetest.Listen(t, h)
	appendLog(t, out, "b.log", "one\n")
	resp, read := follow(t, sock, `{"id":"b","stream":"stderr","follow":true}`)
	read("one\n")
	appendLog(t, out, "b.log", "two")
	read("two")
	wantCleanEnd(t, m, resp, "")
}

// The pidfile and the mark of the form go with the task's other files: at its
// removal, and in the sweep of the output directory.
func TestTheFilesOfATaskOfOneUnitGoWithIt(t *testing.T) {
	r, h, f, out := runRunner(t, 0, "ab12", "cd34")
	for _, id := range []string{"ab12", "cd34"} {
		startDetached(t, h, id)
		printed(t, out, id+".pid", []byte("7\n"))
	}
	left := func(id string) []string {
		names, err := filepath.Glob(filepath.Join(out, id+"*"))
		if err != nil {
			t.Fatal(err)
		}
		return names
	}
	f.units["sealab-realm-ab12.service"] = Unit{Name: "sealab-realm-ab12.service", Description: "sealab task", Active: "failed", ExitCode: code(3)}
	call(t, h, "/sealab.runner.Write/Remove", `{"id":"ab12"}`, &struct{}{})
	if got := left("ab12"); len(got) != 0 {
		t.Errorf("after the Remove: %q", got)
	}
	if got := left("cd34"); len(got) != 4 {
		t.Errorf("the files of the task that stays: %q, want 4", got)
	}
	delete(f.units, "sealab-realm-cd34.service")
	delete(f.units, "sealab-realm-cd34.slice")
	if _, err := r.sweepOutputLocked(nil); err != nil {
		t.Fatal(err)
	}
	if got := left("cd34"); len(got) != 0 {
		t.Errorf("after the sweep: %q", got)
	}
}

// A task keeps the bound that its tether got. A Runner that restarts with a
// larger limit sends no byte of the hole past that bound, also in a follow that
// began before the file had one.
func TestAFollowSendsNoByteOfTheHolePastTheBoundOfTheTether(t *testing.T) {
	_, m, sock, out := logRunner(t, 1<<20)
	printed(t, out, "a", bytes.Repeat([]byte("x"), block))
	resp, read := follow(t, sock, `{"id":"a","follow":true}`)
	read(strings.Repeat("x", block))
	if err := os.Truncate(filepath.Join(out, "a"), 3*block); err != nil {
		t.Fatal(err)
	}
	// The follow looks at the file at least once before the task ends.
	time.Sleep(3 * followPoll)
	wantCleanEnd(t, m, resp, "")
}
