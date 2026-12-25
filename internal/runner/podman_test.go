package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// These tests start real containers under real transient user units, through
// the Runner's own handler. Each test's Runner has names of its own, from
// hostNames, and each task is a realm below the root, named test<hex>. A test
// touches only the units and the containers that it made.

const testImage = "docker.io/library/ubuntu:24.04"

type podmanEnv struct {
	h      http.Handler
	m      *Systemd
	names  names
	podman string
	realms string
	output string
	// r serves h, and stopWatch ends its Watch and waits for the end.
	r         *Runner
	stopWatch func()
}

func testPodman(t *testing.T) *podmanEnv {
	t.Helper()
	podman, err := exec.LookPath("podman")
	if err != nil {
		t.Skip("podman is missing")
	}
	if podman, err = filepath.Abs(podman); err != nil {
		t.Fatal(err)
	}
	m := testManager(t)
	if err := exec.Command(podman, "image", "exists", testImage).Run(); err != nil {
		t.Skipf("the image %s is missing", testImage)
	}
	n := hostNames(t, m)
	// The output is on a tmpfs here, where it counts against a task's
	// memory. No test here gives a task a memory limit and much output.
	r := &Runner{Manager: m, Podman: podman, Realms: t.TempDir(), Watcher: m, Output: t.TempDir(), Cat: "/usr/bin/cat", Journalctl: "/usr/bin/journalctl", names: n}
	if cat, err := exec.LookPath("systemd-cat"); err == nil {
		r.SystemdCat = cat
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Watch(ctx)
	}()
	stopWatch := func() {
		cancel()
		<-done
	}
	t.Cleanup(stopWatch)
	return &podmanEnv{h: service.Handler(r.Services()...), m: m, names: n, podman: podman, realms: r.Realms, output: r.Output, r: r, stopWatch: stopWatch}
}

// cursor returns a cursor of the root from now, once the Runner watches.
func (e *podmanEnv) cursor(t *testing.T) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		w := call(t, e.h, "/"+ReadService+"/Wait", `{}`, nil)
		if w.Code == http.StatusOK {
			var out WaitOutput
			json.Unmarshal(w.Body.Bytes(), &out)
			return out.Cursor
		}
		if time.Now().After(deadline) {
			t.Fatalf("Wait answered %d %s", w.Code, w.Body)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// waitEnd holds Wait from cursor until the task id ends, and returns its end
// and the cursor after it.
func (e *podmanEnv) waitEnd(t *testing.T, cursor, id string) (Event, string) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		var out WaitOutput
		call(t, e.h, "/"+ReadService+"/Wait", `{"cursor":"`+cursor+`","timeout_seconds":10}`, &out)
		cursor = out.Cursor
		for _, ev := range out.Events {
			if ev.ID == id && ev.State != "running" {
				return ev, cursor
			}
		}
	}
	t.Fatalf("no end of %s", id)
	return Event{}, ""
}

// newRun returns a fresh task id, makes its realm directory, and arranges the
// removal of its units and its container, by exact name.
func (e *podmanEnv) newRun(t *testing.T) string {
	t.Helper()
	raw := make([]byte, 6)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	id := "test" + hex.EncodeToString(raw)
	if err := os.Mkdir(filepath.Join(e.realms, id), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		stem := e.stem(t, id)
		if err := e.m.Stop(ctx, stem); err != nil && !errors.Is(err, ErrNoUnit) {
			t.Errorf("cleanup of %s: %v", stem, err)
			e.m.call(ctx, "KillUnit", e.unitName(t, id), "all", int32(syscall.SIGKILL))
			e.m.call(ctx, "ResetFailedUnit", e.unitName(t, id))
			e.m.call(ctx, "StopUnit", stem+sliceSuffix, "replace")
		}
		if out, err := exec.Command(e.podman, "rm", "--force", "--ignore", "--time=0", "--", e.container(id)).CombinedOutput(); err != nil {
			t.Errorf("cleanup of the container %s: %v: %s", e.container(id), err, out)
		}
	})
	return id
}

// stem is the stem of the realm whose path is ids from the root down.
func (e *podmanEnv) stem(t *testing.T, ids ...string) string { return rootStem(t, e.names, ids...) }

// unitName is the name of the unit of a task below the root.
func (e *podmanEnv) unitName(t *testing.T, id string) string { return e.stem(t, id) + serviceSuffix }

// container is the name of the container of the task id.
func (e *podmanEnv) container(id string) string { return e.names.container(id) }

func (e *podmanEnv) start(t *testing.T, in StartInput) {
	t.Helper()
	e.startIn(t, "/", in)
}

// startIn starts a task in scope, so below the realm that scope names.
func (e *podmanEnv) startIn(t *testing.T, scope string, in StartInput) {
	t.Helper()
	body, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out startOutput
	callAs(t, e.h, scope, "/"+WriteService+"/Start", string(body), &out)
	if out.ID != in.ID {
		t.Fatalf("Start answered the id %q, want %q", out.ID, in.ID)
	}
}

// stop calls Stop, checks that it is done and that the task has ended, then
// calls Remove, and returns how long the Stop took.
func (e *podmanEnv) stop(t *testing.T, id string) time.Duration {
	t.Helper()
	t0 := time.Now()
	if !stopTask(t, e.h, "/", id) {
		t.Fatalf("the stop of %s is not done", id)
	}
	took := time.Since(t0)
	if task, ok := e.get(t, id); !ok || !Ended(task.State) && task.State != StateOpen {
		t.Fatalf("after the stop %s is %s (listed: %v), want an end", id, show(task), ok)
	}
	call(t, e.h, "/"+WriteService+"/Remove", `{"id":"`+id+`"}`, &struct{}{})
	return took
}

// get returns the task, or false when Get answers not_found.
func (e *podmanEnv) get(t *testing.T, id string) (Task, bool) {
	t.Helper()
	w := call(t, e.h, "/"+ReadService+"/Get", `{"id":"`+id+`"}`, nil)
	if w.Code == http.StatusOK {
		var run Task
		if err := json.Unmarshal(w.Body.Bytes(), &run); err != nil {
			t.Fatal(err)
		}
		return run, true
	}
	wantCode(t, w, service.NotFound)
	return Task{}, false
}

// waitState polls until the task is in the state, or fails the test.
func (e *podmanEnv) waitState(t *testing.T, id, state string, within time.Duration) Task {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		run, ok := e.get(t, id)
		if ok && run.State == state {
			return run
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %s is %s, reason %q (listed: %v) after %v, want %s", id, show(run), run.Reason, ok, within, state)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// waitGone polls until Get answers not_found, or fails the test.
func (e *podmanEnv) waitGone(t *testing.T, id string, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		run, ok := e.get(t, id)
		if !ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %s is still %+v after %v", id, run, within)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// show prints a task with its exit code as a number.
func show(r Task) string {
	if r.ExitCode == nil {
		return fmt.Sprintf("{id %s, state %s, no exit code}", r.ID, r.State)
	}
	return fmt.Sprintf("{id %s, state %s, exit code %d}", r.ID, r.State, *r.ExitCode)
}

func (e *podmanEnv) podmanOut(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command(e.podman, args...).Output()
	if err != nil {
		t.Fatalf("podman %q: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// container is a live container as podman reports it.
type container struct {
	ID  string
	PID int
}

// inspect returns the task's container, which must be running.
func (e *podmanEnv) inspect(t *testing.T, id string) container {
	t.Helper()
	out, err := exec.Command(e.podman, "inspect", "--format", "{{.Id}} {{.State.Pid}} {{.State.Running}}", "--", e.container(id)).Output()
	if err != nil {
		t.Fatalf("podman inspect %s: %v", e.container(id), err)
	}
	f := strings.Fields(string(out))
	if len(f) != 3 || f[2] != "true" {
		t.Fatalf("podman inspect %s: %q, want a running container", e.container(id), out)
	}
	pid, err := strconv.Atoi(f[1])
	if err != nil || pid <= 0 {
		t.Fatalf("podman inspect %s: pid %q", e.container(id), f[1])
	}
	return container{ID: f[0], PID: pid}
}

// alive reports whether the container's main process is alive. It also
// reports false for a process that took the pid later, which is not in a
// cgroup of the container.
func (c container) alive() bool {
	cg, err := os.ReadFile("/proc/" + strconv.Itoa(c.PID) + "/cgroup")
	return err == nil && strings.Contains(string(cg), c.ID)
}

// userManagerCgroup returns the cgroup directory of the user manager that
// this test runs under, or /sys/fs/cgroup when there is none.
func userManagerCgroup(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		t.Fatal(err)
	}
	p := strings.TrimSpace(strings.TrimPrefix(string(b), "0::"))
	if i := strings.Index(p, "/user@"); i >= 0 {
		if j := strings.Index(p[i+1:], "/"); j >= 0 {
			return "/sys/fs/cgroup" + p[:i+1+j]
		}
		return "/sys/fs/cgroup" + p
	}
	return "/sys/fs/cgroup"
}

// assertNothingLeft fails the test when anything of the task remains: the task
// in the API, its unit in any state, its container, a process or a cgroup of
// its container. c is zero when the test never saw the container run.
func (e *podmanEnv) assertNothingLeft(t *testing.T, id string, c container) {
	t.Helper()
	ctx := testContext(t)
	if run, ok := e.get(t, id); ok {
		t.Errorf("Get still finds the task: %+v", run)
	}
	var list listOutput
	call(t, e.h, "/"+ReadService+"/List", `{}`, &list)
	if slices.ContainsFunc(list.Tasks, func(r Task) bool { return r.ID == id }) {
		t.Errorf("List still shows the task: %+v", list.Tasks)
	}
	if listed, err := e.m.listed(ctx, e.unitName(t, id), e.stem(t, id)+sliceSuffix, e.stem(t, id)+"-*"); err != nil {
		t.Fatal(err)
	} else if len(listed) != 0 {
		t.Errorf("a unit of the realm is still loaded: %+v", listed)
	}
	name := e.container(id)
	if out := e.podmanOut(t, "ps", "--all", "--filter", "name=^"+name+"$", "--format", "{{.Names}} {{.Status}}"); out != "" {
		t.Errorf("podman ps -a lists the container: %s", out)
	}
	switch err := exec.Command(e.podman, "container", "exists", "--", name).Run(); {
	case err == nil:
		t.Errorf("podman container exists %s: it exists", name)
	case !isExit(err, 1):
		t.Errorf("podman container exists %s: %v", name, err)
	}
	if c.ID == "" {
		return
	}
	if c.alive() {
		t.Errorf("the container's process %d is alive", c.PID)
	}
	if listed, err := e.m.listed(ctx, "libpod-*"+c.ID+"*"); err != nil {
		t.Fatal(err)
	} else if len(listed) != 0 {
		t.Errorf("a unit of the container is still loaded: %+v", listed)
	}
	root := userManagerCgroup(t)
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // a cgroup that went away during the walk
		}
		if d.IsDir() && strings.Contains(d.Name(), c.ID) {
			t.Errorf("a cgroup of the container remains: %s", p)
			return fs.SkipDir
		}
		return nil
	})
}

func isExit(err error, code int) bool {
	var ee *exec.ExitError
	return errors.As(err, &ee) && ee.ExitCode() == code
}

// waitChild waits until the process pid has a child.
func waitChild(t *testing.T, pid int, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		b, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/task/" + strconv.Itoa(pid) + "/children")
		if strings.TrimSpace(string(b)) != "" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("process %d has no child after %v", pid, within)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A process that is pid 1 of its pid namespace ignores every signal for
// which it has no handler, so a plain "sleep" ignores SIGTERM.
func TestAContainerThatIgnoresSIGTERMStopsWithinTheGracePeriodAndLeavesNothing(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	id := e.newRun(t)
	e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sleep", "300"}})
	e.waitState(t, id, "running", 30*time.Second)
	c := e.inspect(t, id)

	took := e.stop(t, id)
	t.Logf("Stop took %v", took)
	if limit := stopGrace + 5*time.Second; took > limit {
		t.Errorf("Stop took %v, more than %v", took, limit)
	}
	e.assertNothingLeft(t, id, c)
}

func TestAContainerThatHandlesSIGTERMStopsAtOnceAndLeavesNothing(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	id := e.newRun(t)
	e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sh", "-c", `trap "exit 0" TERM; sleep 300 & wait`}})
	e.waitState(t, id, "running", 30*time.Second)
	c := e.inspect(t, id)
	// The shell sets its trap before it starts sleep.
	waitChild(t, c.PID, 10*time.Second)

	took := e.stop(t, id)
	t.Logf("Stop took %v", took)
	if took > 3*time.Second {
		t.Errorf("Stop took %v, more than 3s", took)
	}
	e.assertNothingLeft(t, id, c)
}

// systemd unloads a unit that exits with status 0 at once. The realm's slice
// stays, so the task stays listed as exited, with status 0, until a Remove.
func TestAContainerThatExitsWithStatus0StaysExitedUntilRemoveAndLeavesNothing(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	id := e.newRun(t)
	e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"true"}})
	e.waitState(t, id, "exited", 30*time.Second)
	time.Sleep(time.Second)
	if task, ok := e.get(t, id); !ok || task.State != "exited" || task.ExitCode == nil || *task.ExitCode != 0 {
		t.Fatalf("after a second the task is %s (listed: %v), want exited with status 0", show(task), ok)
	}
	if listed, err := e.m.listed(testContext(t), e.unitName(t, id)); err != nil || len(listed) != 0 {
		t.Fatalf("the unit of the task is %+v, %v; want it unloaded", listed, err)
	}
	// The unit ends before podman's own cleanup of the container may end.
	deadline := time.Now().Add(10 * time.Second)
	for exec.Command(e.podman, "container", "exists", "--", e.container(id)).Run() == nil && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	e.stop(t, id)
	e.assertNothingLeft(t, id, container{})
}

func TestAContainerThatFailsStaysListedWithItsOwnExitCodeUntilStop(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	id := e.newRun(t)
	e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sh", "-c", "exit 3"}})
	run := e.waitState(t, id, "failed", 30*time.Second)
	if run.ExitCode == nil || *run.ExitCode != 3 {
		t.Fatalf("run %+v, want the exit code 3", run)
	}
	time.Sleep(time.Second)
	if run, ok := e.get(t, id); !ok || run.State != "failed" {
		t.Fatalf("after a second the task is %+v (listed: %v), want failed", run, ok)
	}
	e.stop(t, id)
	e.assertNothingLeft(t, id, container{})
}

// podman itself exits with 125 when it cannot make the container, and with
// 126 or 127 when it cannot run the command. A task reports that status as
// its exit code.
func TestARunThatCannotStartIsFailedWithPodmansExitCode(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	const missing = "localhost/sealab-test-no-such-image:none"
	if exec.Command(e.podman, "image", "exists", missing).Run() == nil {
		t.Skipf("the image %s exists", missing)
	}
	for args, want := range map[string]int{
		missing:                     125,
		testImage + " /no/such/cmd": 127,
	} {
		f := strings.Fields(args)
		id := e.newRun(t)
		e.start(t, StartInput{ID: id, Image: f[0], Args: f[1:]})
		run := e.waitState(t, id, "failed", 30*time.Second)
		t.Logf("%s: %s", args, show(run))
		if run.ExitCode == nil || *run.ExitCode != want {
			t.Errorf("%s: run %+v, want the exit code %d", args, run, want)
		}
		e.stop(t, id)
		e.assertNothingLeft(t, id, container{})
	}
}

// A task is starting while podman makes the container, and running only once
// the container runs.
func TestARunIsRunningOnlyOnceItsContainerRuns(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	id := e.newRun(t)
	e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sleep", "300"}})
	if run, ok := e.get(t, id); !ok || run.State != "starting" && run.State != "running" {
		t.Fatalf("right after Start the task is %+v (listed: %v)", run, ok)
	}
	e.waitState(t, id, "running", 30*time.Second)
	c := e.inspect(t, id)
	e.stop(t, id)
	e.assertNothingLeft(t, id, c)
}

// outputOf returns what Output answers for the task id: its standard output.
func (e *podmanEnv) outputOf(t *testing.T, id string) []byte {
	t.Helper()
	return e.streamOf(t, id, StreamStdout)
}

// errorUntil returns what Output answers for the standard error of the task id
// once ok holds of it, or what it answers after 10 s: a line reaches the journal
// a moment after the task writes it.
func (e *podmanEnv) errorUntil(t *testing.T, id string, ok func(string) bool) []byte {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		got := e.streamOf(t, id, StreamStderr)
		if ok(string(got)) || time.Now().After(deadline) {
			return got
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// errorOf returns the standard error of the task id once it is want.
func (e *podmanEnv) errorOf(t *testing.T, id, want string) []byte {
	t.Helper()
	return e.errorUntil(t, id, func(got string) bool { return got == want })
}

func (e *podmanEnv) streamOf(t *testing.T, id, stream string) []byte {
	t.Helper()
	w := servicetest.Serve(e.h, "/", "POST", "/"+ReadService+"/Output", `{"id":"`+id+`","stream":"`+stream+`"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("Output of %s %s: %d %s", stream, id, w.Code, w.Body)
	}
	return w.Body.Bytes()
}

// What a task printed on standard output is that stream's output, byte for byte
// and in the order of the writes, and the journal holds none of it. Its log is
// the lines that its logger gave the journal.
func TestTheOutputOfARunIsWhatItPrintedAndTheJournalHasNone(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	id := e.newRun(t)
	e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sh", "-c", `printf "out-$0\n"; printf "err-$0\n" >&2; printf 'x\377\000'`, id}})
	e.waitState(t, id, "exited", 30*time.Second)
	want := "out-" + id + "\nx\xff\x00"
	if got := e.outputOf(t, id); string(got) != want {
		t.Fatalf("output %q, want %q", got, want)
	}
	if got, want := e.errorOf(t, id, "err-"+id+"\n"), "err-"+id+"\n"; string(got) != want {
		t.Fatalf("standard error %q, want %q", got, want)
	}
	run, _ := e.get(t, id)
	if run.OutputKept != int64(len(want)) || run.OutputDropped != 0 || run.Reason != ReasonSelf {
		t.Fatalf("Get gives %+v", run)
	}
	if journalctl, err := exec.LookPath("journalctl"); err == nil {
		out, err := exec.Command(journalctl, "--user", "CONTAINER_NAME="+e.container(id), "--no-pager", "-o", "cat").Output()
		if err != nil || strings.Contains(string(out), id) {
			t.Errorf("the journal holds %q (%v)", out, err)
		}
	}
	e.stop(t, id)
	for _, name := range []string{id} {
		if _, err := os.Stat(filepath.Join(e.output, name)); !os.IsNotExist(err) {
			t.Errorf("the file %s of a cleared run: %v", name, err)
		}
	}
}

// podman rm prints a warning and the container's name when it stops a task
// that ignores SIGTERM. Neither reaches the task's output, after a Stop and
// after a stop of the unit from outside.
func TestAStopLeavesOnlyWhatTheRunPrintedInItsOutput(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	systemctl, err := exec.LookPath("systemctl")
	if err != nil {
		t.Skip("systemctl is missing")
	}
	for _, outside := range []bool{false, true} {
		id := e.newRun(t)
		from := e.cursor(t)
		e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sh", "-c", "echo started; exec sleep 300"}})
		e.waitState(t, id, "running", 30*time.Second)
		deadline := time.Now().Add(10 * time.Second)
		for string(e.outputOf(t, id)) != "started\n" && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		// A Stop removes the file; the open file still reads.
		f, err := os.Open(filepath.Join(e.output, id))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if outside {
			if out, err := exec.Command(systemctl, "--user", "stop", e.unitName(t, id)).CombinedOutput(); err != nil {
				t.Fatalf("systemctl stop: %v: %s", err, out)
			}
		} else {
			e.stop(t, id)
		}
		b, err := io.ReadAll(f)
		if err != nil || string(b) != "started\n" {
			t.Errorf("outside %v: the output after the stop is %q (%v), want %q", outside, b, err, "started\n")
		}
		ev, _ := e.waitEnd(t, from, id)
		// A stop from outside is not the Runner's: the Runner sees the task
		// end by itself.
		want := map[bool]string{false: ReasonStopped, true: ReasonSelf}[outside]
		if ev.Reason != want {
			t.Errorf("outside %v: the end %s, want the reason %s", outside, showEvents([]Event{ev}), want)
		}
		if outside {
			e.stop(t, id)
		}
	}
}

// The script exits with 42 only when every check passes, so that a status of
// 0 cannot hide a script that did not run.
func TestARunSeesItsRealmDirectoryReadOnlyAndHasNoNetwork(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	id := e.newRun(t)
	dir := filepath.Join(e.realms, id)
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte(id), 0o644); err != nil {
		t.Fatal(err)
	}
	script := `
		test "$(cat /run/sealab/f)" = "$0" || exit 11
		touch /run/sealab/x 2>/dev/null && exit 12
		test "$(ls /sys/class/net)" = lo || exit 13
		test "$(ls /run/sealab)" = f || exit 14
		exit 42`
	e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sh", "-c", script, id}})
	run := e.waitState(t, id, "failed", 30*time.Second)
	if run.ExitCode == nil || *run.ExitCode != 42 {
		t.Fatalf("run %+v, want the exit code 42", run)
	}
	if _, err := os.Stat(filepath.Join(dir, "x")); err == nil {
		t.Errorf("the task wrote to its realm directory")
	}
	e.stop(t, id)
	e.assertNothingLeft(t, id, container{})
}

// The scripts below run in testImage and use the built-in functions of perl
// alone, with no module. 2 is AF_INET. The socket types 2 and 1 are a datagram
// socket and a stream socket, and the protocols 17 and 6 are UDP and TCP.

// udpServe listens at the UDP port $ARGV[0], at the UDP port $ARGV[1] and at
// the TCP port $ARGV[0], and prints "ready" once it does. It answers each
// datagram at either UDP port with "answer to " and the datagram, until the
// task stops.
const udpServe = `$| = 1;
sub at { pack("S n a4 x8", 2, $_[0], "\0\0\0\0") }
my @udp;
for my $port (@ARGV[0, 1]) {
	socket(my $s, 2, 2, 17) or die "UDP socket: $!";
	bind($s, at($port)) or die "bind UDP $port: $!";
	push @udp, $s;
}
socket(my $tcp, 2, 1, 6) or die "TCP socket: $!";
bind($tcp, at($ARGV[0])) or die "bind TCP $ARGV[0]: $!";
listen($tcp, 8) or die "listen TCP $ARGV[0]: $!";
print "ready\n";
my $all = "";
vec($all, fileno($_), 1) = 1 for @udp;
while (1) {
	select(my $r = $all, undef, undef, undef);
	for my $s (@udp) {
		next unless vec($r, fileno($s), 1);
		my $from = recv($s, my $m, 100, 0);
		send($s, "answer to $m", 0, $from) if defined $from;
	}
}`

// udpProbe asks the ports of its own loopback: the UDP port $ARGV[0], the UDP
// port $ARGV[1] and the TCP port $ARGV[0]. It prints one line for each. It asks
// the first port up to 20 times, so that a network that is not yet up does not
// count as closed.
const udpProbe = `$| = 1;
sub at { pack("S n a4 x8", 2, $_[0], pack("C4", 127, 0, 0, 1)) }
sub udp {
	my ($port, $tries) = @_;
	socket(my $s, 2, 2, 17) or die "UDP socket: $!";
	connect($s, at($port)) or die "UDP connect: $!";
	for (1 .. $tries) {
		send($s, "ping", 0);
		my ($m, $r) = ("", "");
		vec($r, fileno($s), 1) = 1;
		if (select($r, undef, undef, 1) > 0) {
			return "answered" if defined recv($s, $m, 100, 0) and $m eq "answer to ping";
			sleep 1;
		}
	}
	return "no answer";
}
print "UDP port: ", udp($ARGV[0], 20), "\n";
print "UDP neighbor: ", udp($ARGV[1], 3), "\n";
socket(my $tcp, 2, 1, 6) or die "TCP socket: $!";
print "TCP port: ", (connect($tcp, at($ARGV[0])) ? "connected" : $! == 111 ? "refused" : "error: $!"), "\n";`

// holdPorts listens on ip at a UDP port, at the UDP port after it and at the
// TCP port of the same number, all three free. The listeners close at the end
// of the test.
func holdPorts(t *testing.T, ip string) (udp, neighbor net.PacketConn, tcp net.Listener) {
	t.Helper()
	var err error
	for range 20 {
		if udp, err = net.ListenPacket("udp4", net.JoinHostPort(ip, "0")); err != nil {
			t.Fatal(err)
		}
		port := udp.LocalAddr().(*net.UDPAddr).Port
		if neighbor, err = net.ListenPacket("udp4", net.JoinHostPort(ip, strconv.Itoa(port+1))); err == nil {
			if tcp, err = net.Listen("tcp4", net.JoinHostPort(ip, strconv.Itoa(port))); err == nil {
				t.Cleanup(func() {
					udp.Close()
					neighbor.Close()
					tcp.Close()
				})
				return udp, neighbor, tcp
			}
			neighbor.Close()
		}
		udp.Close()
	}
	t.Fatalf("no free ports on %s: %v", ip, err)
	return nil, nil, nil
}

// udpAnswers sends ping to the UDP address addr, up to tries times with one
// second for each, and reports whether the answer of an echo came.
func udpAnswers(t *testing.T, addr string, tries int) bool {
	t.Helper()
	c, err := net.Dial("udp4", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	buf := make([]byte, 100)
	for range tries {
		next := time.Now().Add(time.Second)
		c.SetReadDeadline(next)
		c.Write([]byte("ping"))
		if n, err := c.Read(buf); err == nil && string(buf[:n]) == "answer to ping" {
			return true
		}
		// A refusal comes at once.
		time.Sleep(time.Until(next))
	}
	return false
}

// mainAddress is the IPv4 address of the host that its default route uses.
func mainAddress(t *testing.T) string {
	t.Helper()
	// A connect of a UDP socket sends nothing: it only picks the source.
	c, err := net.Dial("udp4", "192.0.2.1:9")
	if err != nil {
		t.Fatalf("the host has no IPv4 route out: %v", err)
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).IP.String()
}

// -u,PORT lets UDP port PORT of the host, at its main address and at its
// loopback, reach the task, and neither the port after it nor TCP port PORT. A
// datagram also crosses from a task with -U,PORT through the host's loopback to
// that task, and its answer crosses back.
func TestADatagramAndItsAnswerCrossBetweenTwoTasksThroughAUDPPortOfTheHost(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	udp, neighbor, tcp := holdPorts(t, "0.0.0.0")
	number := udp.LocalAddr().(*net.UDPAddr).Port
	port, next := strconv.Itoa(number), strconv.Itoa(number+1)
	udp.Close()
	neighbor.Close()
	tcp.Close()
	in := "pasta:--map-guest-addr,none,-u," + port
	server, client := e.newRun(t), e.newRun(t)
	e.start(t, StartInput{ID: server, Image: testImage, Network: in, Args: []string{"perl", "-e", udpServe, port, next}})
	deadline := time.Now().Add(30 * time.Second)
	e.waitState(t, server, "running", 30*time.Second)
	for string(e.outputOf(t, server)) != "ready\n" {
		if time.Now().After(deadline) {
			t.Fatalf("the server does not listen; its errors: %s", e.streamOf(t, server, StreamStderr))
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, ip := range []string{"127.0.0.1", mainAddress(t)} {
		if !udpAnswers(t, net.JoinHostPort(ip, port), 20) {
			t.Errorf("-u,%s: UDP %s:%s gets no answer from the task, want an answer", port, ip, port)
		}
		if udpAnswers(t, net.JoinHostPort(ip, next), 3) {
			t.Errorf("-u,%s: UDP %s:%s is answered, want no answer: the port is not named", port, ip, next)
		}
		c, err := net.DialTimeout("tcp4", net.JoinHostPort(ip, port), 5*time.Second)
		if err == nil {
			c.Close()
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			t.Errorf("-u,%s: a TCP connection to %s:%s gives the error %v, want connection refused", port, ip, port, err)
		}
	}
	e.start(t, StartInput{ID: client, Image: testImage, Network: "pasta:--map-guest-addr,none,-U," + port, Args: []string{"perl", "-e", udpProbe, port, next}})
	e.waitState(t, client, "exited", time.Minute)
	if got := string(e.outputOf(t, client)); !strings.HasPrefix(got, "UDP port: answered\n") {
		t.Errorf("-U,%s to the task with -u,%s: the client printed %q, want the first line %q; its errors: %s", port, port, got, "UDP port: answered", e.streamOf(t, client, StreamStderr))
	}
	e.stop(t, client)
	e.stop(t, server)
}

// -U,PORT lets the task reach UDP port PORT of the host's loopback, and neither
// the port after it nor TCP port PORT. A listener of the host is at each of the
// three, and the host reaches each, so that no answer means that the network
// stopped it.
func TestATaskWithAUDPPortOfTheHostsLoopbackReachesThatPortAndNoOther(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	udp, neighbor, tcp := holdPorts(t, "127.0.0.1")
	number := udp.LocalAddr().(*net.UDPAddr).Port
	port, next := strconv.Itoa(number), strconv.Itoa(number+1)
	for _, c := range []net.PacketConn{udp, neighbor} {
		go func() {
			buf := make([]byte, 100)
			for {
				n, from, err := c.ReadFrom(buf)
				if err != nil {
					return
				}
				c.WriteTo(append([]byte("answer to "), buf[:n]...), from)
			}
		}()
		if !udpAnswers(t, c.LocalAddr().String(), 3) {
			t.Fatalf("the listener of the host at UDP %s does not answer the host", c.LocalAddr())
		}
	}
	// The kernel completes a connection to a listener that accepts none.
	conn, err := net.DialTimeout("tcp4", tcp.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatalf("the listener of the host at TCP %s does not take a connection of the host: %v", tcp.Addr(), err)
	}
	conn.Close()
	id := e.newRun(t)
	e.start(t, StartInput{ID: id, Image: testImage, Network: "pasta:--map-guest-addr,none,-U," + port, Args: []string{"perl", "-e", udpProbe, port, next}})
	e.waitState(t, id, "exited", time.Minute)
	got := strings.Split(string(e.outputOf(t, id)), "\n")
	for i, want := range []string{"UDP port: answered", "UDP neighbor: no answer", "TCP port: refused"} {
		if i >= len(got) || got[i] != want {
			t.Errorf("-U,%s with the neighbor %s: the task printed %q, want the line %q; its errors: %s", port, next, got, want, e.streamOf(t, id, StreamStderr))
		}
	}
	e.stop(t, id)
}

// A kill of the unit from outside the Runner reaches the container. The run
// then is failed with no exit code, because a signal ended it, and Stop
// forgets it.
func TestAKillOfTheUnitFromOutsideEndsTheContainer(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	systemctl, err := exec.LookPath("systemctl")
	if err != nil {
		t.Skip("systemctl is missing")
	}
	id := e.newRun(t)
	e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sleep", "300"}})
	e.waitState(t, id, "running", 30*time.Second)
	c := e.inspect(t, id)
	if out, err := exec.Command(systemctl, "--user", "kill", "--signal=KILL", e.unitName(t, id)).CombinedOutput(); err != nil {
		t.Fatalf("systemctl kill: %v: %s", err, out)
	}
	run := e.waitState(t, id, "failed", 30*time.Second)
	t.Logf("after the kill: %s", show(run))
	if run.ExitCode != nil {
		t.Errorf("run %+v, want no exit code", run)
	}
	deadline := time.Now().Add(5 * time.Second)
	for c.alive() && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if c.alive() {
		t.Fatalf("the container's process %d outlives the kill of its unit", c.PID)
	}
	if out := e.podmanOut(t, "ps", "--all", "--filter", "name=^"+e.container(id)+"$", "--format", "{{.Names}} {{.Status}}"); out != "" {
		t.Errorf("podman ps -a lists the container after the kill: %s", out)
	}
	e.stop(t, id)
	e.assertNothingLeft(t, id, c)
}

// A stop of the unit from outside the Runner ends the container as Stop does.
// The run is then failed with the status that podman gives a container it
// killed, and Stop forgets it.
func TestAStopOfTheUnitFromOutsideEndsTheContainer(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	systemctl, err := exec.LookPath("systemctl")
	if err != nil {
		t.Skip("systemctl is missing")
	}
	id := e.newRun(t)
	e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sleep", "300"}})
	e.waitState(t, id, "running", 30*time.Second)
	c := e.inspect(t, id)
	t0 := time.Now()
	if out, err := exec.Command(systemctl, "--user", "stop", e.unitName(t, id)).CombinedOutput(); err != nil {
		t.Fatalf("systemctl stop: %v: %s", err, out)
	}
	t.Logf("systemctl stop took %v", time.Since(t0))
	if c.alive() {
		t.Fatalf("the container's process %d outlives the stop of its unit", c.PID)
	}
	if run, ok := e.get(t, id); ok {
		t.Logf("after the stop: %s", show(run))
	}
	e.stop(t, id)
	e.assertNothingLeft(t, id, c)
}

// A Stop ends a task and leaves it readable: it is stopped, with the status
// that podman gives a container that it killed, and with what it printed, and
// its slice and its failed unit stay. A Remove then leaves nothing.
func TestAStopLeavesTheTaskStoppedAndReadableUntilARemove(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	id := e.newRun(t)
	from := e.cursor(t)
	e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sh", "-c", "echo started; exec sleep 300"}})
	e.waitState(t, id, "running", 30*time.Second)
	c := e.inspect(t, id)
	deadline := time.Now().Add(10 * time.Second)
	for string(e.outputOf(t, id)) != "started\n" && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if !stopTask(t, e.h, "/", id) {
		t.Fatal("the stop is not done")
	}
	task, ok := e.get(t, id)
	if !ok || task.State != StateStopped || task.Reason != ReasonStopped || task.ExitCode == nil || *task.ExitCode != 137 {
		t.Fatalf("after the stop the task is %s with the reason %q (listed: %v), want stopped with status 137", show(task), task.Reason, ok)
	}
	if got := string(e.outputOf(t, id)); got != "started\n" {
		t.Fatalf("the output after the stop is %q", got)
	}
	if listed, err := e.m.listed(testContext(t), e.stem(t, id)+sliceSuffix); err != nil || len(listed) != 1 {
		t.Fatalf("the slice after the stop: %+v, %v", listed, err)
	}
	ev, _ := e.waitEnd(t, from, id)
	if ev.State != StateStopped || ev.ExitCode == nil || *ev.ExitCode != 137 || ev.Reason != ReasonStopped {
		t.Fatalf("the event of the end is %s", showEvents([]Event{ev}))
	}
	call(t, e.h, "/"+WriteService+"/Remove", `{"id":"`+id+`"}`, &struct{}{})
	e.assertNothingLeft(t, id, c)
}

// A Stop that comes while podman still makes the container ends the task as
// stopped, and its Remove leaves nothing.
func TestAStopRightAfterStartLeavesNothing(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	id := e.newRun(t)
	e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sleep", "300"}})
	took := e.stop(t, id)
	t.Logf("Stop took %v", took)
	if limit := stopGrace + 5*time.Second; took > limit {
		t.Errorf("Stop took %v, more than %v", took, limit)
	}
	e.assertNothingLeft(t, id, container{})
}

// A container of the task's name with no unit is left over from a host that
// lost the unit. A new task of that id replaces it.
func TestAStartReplacesALeftOverContainerOfTheSameName(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	id := e.newRun(t)
	e.podmanOut(t, "create", "--network=none", "--pull=never", "--name="+e.container(id), "--", testImage, "true")
	e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sleep", "300"}})
	e.waitState(t, id, "running", 30*time.Second)
	c := e.inspect(t, id)
	e.stop(t, id)
	e.assertNothingLeft(t, id, c)
}

// One Stop of a realm ends the tasks at every depth below it at once, and
// leaves nothing of any of them. Each task ignores SIGTERM, so each takes
// stopGrace: three stops one after another would take three times as long.
func TestAStopOfARealmEndsEveryRunBelowItAtOnceAndLeavesNothing(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	a, b, c := e.newRun(t), e.newRun(t), e.newRun(t)
	e.start(t, StartInput{ID: a, Image: testImage, Args: []string{"sleep", "300"}})
	e.waitState(t, a, "running", 30*time.Second)
	e.startIn(t, "/"+a, StartInput{ID: b, Image: testImage, Args: []string{"sleep", "300"}})
	e.waitState(t, b, "running", 30*time.Second)
	e.startIn(t, "/"+a+"/"+b, StartInput{ID: c, Image: testImage, Args: []string{"sleep", "300"}})
	e.waitState(t, c, "running", 30*time.Second)
	containers := []container{e.inspect(t, a), e.inspect(t, b), e.inspect(t, c)}

	var list listOutput
	callAs(t, e.h, "/"+a+"/"+b, "/"+ReadService+"/List", `{}`, &list)
	parents := map[string]string{}
	for _, r := range list.Tasks {
		parents[r.ID] = r.Parent
	}
	if want := map[string]string{b: "", c: b}; !reflect.DeepEqual(parents, want) {
		t.Fatalf("the scope of %s lists the tasks and parents %v, want %v", b, parents, want)
	}

	took := e.stop(t, a)
	t.Logf("Stop of three runs at three depths took %v", took)
	if limit := stopGrace + 5*time.Second; took > limit {
		t.Errorf("Stop took %v, more than %v", took, limit)
	}
	for i, id := range []string{a, b, c} {
		e.assertNothingLeft(t, id, containers[i])
	}
}

// nonRootImage is an image whose user is not root: quay.io/podman/stable with
// USER 1000.
const nonRootImage = "localhost/sealab-nonroot:dev"

// unsharedEnv marks a test process that runs as root of podman's user
// namespace.
const unsharedEnv = "SEALAB_TEST_UNSHARED"

// unshared reports whether the test runs as root of podman's user namespace,
// as the installed Runner does in its container. When it does not, it runs
// the test again there, in a child process, and reports the child's outcome.
// crun gives both output files of a task whose user is not root to that user,
// which is a sub-uid of the host user, with mode 0600. The host user cannot
// open them, and the Runner reads it only as root of the user namespace, where
// the sub-uid is mapped.
func unshared(t *testing.T) bool {
	t.Helper()
	if os.Geteuid() == 0 {
		return true
	}
	if os.Getenv(unsharedEnv) != "" {
		t.Fatal("the test runs again in podman's user namespace and is not root there")
	}
	podman, err := exec.LookPath("podman")
	if err != nil {
		t.Skip("podman is missing")
	}
	cmd := exec.Command(podman, "unshare", os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), unsharedEnv+"=1")
	out, err := cmd.CombinedOutput()
	t.Logf("as root of podman's user namespace:\n%s", out)
	if err != nil {
		t.Fatalf("the test failed as root of podman's user namespace: %v", err)
	}
	return false
}

// A task whose image's user is not root ends as a task of root does: a clean
// exit is exited with status 0, a stop of a task that ignores SIGTERM takes
// stopGrace and ends as stopped, the output is what the task
// printed, and nothing of the task stays, in podman or in the output
// directory. The unit's stop commands must reach the output, which crun has
// given to the container's user.
func TestARunWhoseUserIsNotRootEndsAndStopsAsARunOfRootDoes(t *testing.T) {
	t.Parallel()
	if !unshared(t) {
		return
	}
	e := testPodman(t)
	if err := exec.Command(e.podman, "image", "exists", nonRootImage).Run(); err != nil {
		t.Skipf("the image %s is missing", nonRootImage)
	}
	for _, c := range []struct {
		image string
		uid   string
	}{{nonRootImage, "1000"}, {testImage, "0"}} {
		// A clean exit.
		id := e.newRun(t)
		e.start(t, StartInput{ID: id, Image: c.image, Args: []string{"sh", "-c", `printf "out-$0\n"; printf "err-$0\n" >&2`, id}})
		run := e.waitState(t, id, "exited", 30*time.Second)
		if run.ExitCode == nil || *run.ExitCode != 0 || run.Reason != ReasonSelf {
			t.Errorf("%s: a clean exit is %s with the reason %q", c.image, show(run), run.Reason)
		}
		file := filepath.Join(e.output, id)
		for _, name := range []string{file} {
			if info, err := os.Stat(name); err != nil {
				t.Fatal(err)
			} else if uid := strconv.Itoa(int(info.Sys().(*syscall.Stat_t).Uid)); uid != c.uid {
				t.Errorf("%s: the file %s belongs to uid %s, want %s", c.image, filepath.Base(name), uid, c.uid)
			}
		}
		if got, want := e.outputOf(t, id), "out-"+id+"\n"; string(got) != want {
			t.Errorf("%s: the output is %q, want %q", c.image, got, want)
		}
		if got, want := e.errorOf(t, id, "err-"+id+"\n"), "err-"+id+"\n"; string(got) != want {
			t.Errorf("%s: the standard error is %q, want %q", c.image, got, want)
		}
		deadline := time.Now().Add(10 * time.Second)
		for exec.Command(e.podman, "container", "exists", "--", e.container(id)).Run() == nil && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		e.stop(t, id)
		e.assertNothingLeft(t, id, container{})
		if _, err := os.Lstat(file); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: the output of a cleared run: %v", c.image, err)
		}

		// A stop of a task that ignores SIGTERM.
		id = e.newRun(t)
		from := e.cursor(t)
		e.start(t, StartInput{ID: id, Image: c.image, Args: []string{"sleep", "300"}})
		e.waitState(t, id, "running", 30*time.Second)
		ctr := e.inspect(t, id)
		took := e.stop(t, id)
		t.Logf("%s: the stop of sleep took %v", c.image, took)
		if limit := stopGrace + 3*time.Second; took > limit {
			t.Errorf("%s: the stop of sleep took %v, more than %v", c.image, took, limit)
		}
		if ev, _ := e.waitEnd(t, from, id); ev.Reason != ReasonStopped || ev.State != StateStopped {
			t.Errorf("%s: the end of a stopped run is %s", c.image, showEvents([]Event{ev}))
		}
		e.assertNothingLeft(t, id, ctr)
		if _, err := os.Lstat(filepath.Join(e.output, id)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: the output of a stopped run: %v", c.image, err)
		}
	}
}

// A memory limit on a realm binds a task below it: the task's allocation never
// completes, and the task fails. The realm also allows no swap.
//
// The limit is on the realm's slice, which is one memory domain for every
// process in it: the realm's own task and each task below. The kernel kills the
// largest process, the task's own, and the task fails with status 137. At times
// the kernel also kills another process of the domain: the task's conmon, and
// the task then fails with no exit code, or a process of the realm's own task,
// which then fails too. So the test claims neither the status 137 nor that the
// realm's own task goes on. systemd's OOMPolicy ends none of these units: each
// one ends with the result exit-code or signal, and not oom-kill.
func TestAMemoryLimitOnARealmBindsARunBelowIt(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	a, b := e.newRun(t), e.newRun(t)
	e.start(t, StartInput{ID: a, Image: testImage, Args: []string{"sleep", "300"}, MemoryMax: 128 << 20})
	e.waitState(t, a, "running", 30*time.Second)
	e.startIn(t, "/"+a, StartInput{ID: b, Image: testImage, Args: []string{"perl", "-e", `$x = "a" x (400*1024*1024); print "allocated\n"; sleep 30`}})
	run := e.waitState(t, b, "failed", 30*time.Second)
	t.Logf("the task below the limit: %s", show(run))
	if run.ExitCode != nil && *run.ExitCode != 137 {
		t.Errorf("run %s, want failed with status 137 or by a signal", show(run))
	}
	if out := e.outputOf(t, b); strings.Contains(string(out), "allocated") {
		t.Errorf("the task below the limit allocated 400 MiB: its output is %q", out)
	}
	own, ok := e.get(t, a)
	t.Logf("the realm's own task: %s (listed: %v)", show(own), ok)
	if !ok || own.State != "running" && own.State != "failed" {
		t.Errorf("the realm's own task is %s (listed: %v), want running or failed", show(own), ok)
	}
	e.stop(t, a)
	e.assertNothingLeft(t, a, container{})
	e.assertNothingLeft(t, b, container{})
}

// A task below a realm that has a memory limit of its own, below the realm's,
// is a memory domain of its own: the kernel kills only processes of that run,
// and the realm's own task goes on.
func TestAMemoryLimitOfARunBelowSparesTheRealmsOwnRun(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	a, b := e.newRun(t), e.newRun(t)
	e.start(t, StartInput{ID: a, Image: testImage, Args: []string{"sleep", "300"}, MemoryMax: 256 << 20})
	e.waitState(t, a, "running", 30*time.Second)
	e.startIn(t, "/"+a, StartInput{ID: b, Image: testImage, MemoryMax: 128 << 20, Args: []string{"perl", "-e", `$x = "a" x (400*1024*1024); print "allocated\n"; sleep 30`}})
	run := e.waitState(t, b, "failed", 30*time.Second)
	t.Logf("the task below the limit: %s", show(run))
	if out := e.outputOf(t, b); strings.Contains(string(out), "allocated") {
		t.Errorf("the task below the limit allocated 400 MiB: its output is %q", out)
	}
	if own, ok := e.get(t, a); !ok || own.State != "running" {
		t.Errorf("the realm's own task is %s (listed: %v), want running", show(own), ok)
	}
	e.stop(t, a)
	e.assertNothingLeft(t, a, container{})
	e.assertNothingLeft(t, b, container{})
}

// The end of a task reaches a held Wait with the container's status, for a
// failure and for a clean exit, which systemd unloads at once. The event stays
// readable from an earlier cursor after the stop has removed every unit.
func TestWaitGivesTheEndOfAContainerWithItsStatusAndKeepsItAfterTheStop(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	for _, c := range []struct {
		status int
		state  string
	}{{3, "failed"}, {0, "exited"}} {
		id := e.newRun(t)
		from := e.cursor(t)
		e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sh", "-c", fmt.Sprintf("sleep 1; exit %d", c.status)}, Label: label("end")})
		ev, _ := e.waitEnd(t, from, id)
		if ev.State != c.state || ev.ExitCode == nil || *ev.ExitCode != c.status || deref(ev.Label) != `"end"` || ev.Reason != ReasonSelf {
			t.Fatalf("exit %d: event %s", c.status, showEvents([]Event{ev}))
		}
		e.stop(t, id)
		e.assertNothingLeft(t, id, container{})
		again, _ := e.waitEnd(t, from, id)
		if !reflect.DeepEqual(again, ev) {
			t.Fatalf("after the stop the event is %+v, want %+v", again, ev)
		}
	}
}

// A task's root is read-only, with a tmpfs on /tmp, /var/tmp and /dev/shm, and
// the task holds no capability and gains none, whether its user is root or not.
// The script's exit status names the first check that fails. The test runs as
// root of podman's user namespace, because the Runner reads the output of a
// run whose user is not root only there.
func TestARunHasAReadOnlyRootAWritableTmpAndNoCapabilities(t *testing.T) {
	t.Parallel()
	if !unshared(t) {
		return
	}
	e := testPodman(t)
	images := []string{testImage}
	if exec.Command(e.podman, "image", "exists", nonRootImage).Run() == nil {
		images = append(images, nonRootImage)
	} else {
		t.Logf("the image %s is missing: only %s runs", nonRootImage, testImage)
	}
	script := `
		touch /x 2>/dev/null && exit 11
		touch "$HOME/x" 2>/dev/null && exit 12
		touch /tmp/x /var/tmp/x /dev/shm/x || exit 13
		grep -q "^CapEff:[[:space:]]*0*$" /proc/self/status || exit 14
		grep -q "^CapBnd:[[:space:]]*0*$" /proc/self/status || exit 15
		grep -q "^NoNewPrivs:[[:space:]]*1$" /proc/self/status || exit 16
		exit 42`
	for _, image := range images {
		id := e.newRun(t)
		e.start(t, StartInput{ID: id, Image: image, Args: []string{"sh", "-c", script}})
		run := e.waitState(t, id, "failed", 30*time.Second)
		if run.ExitCode == nil || *run.ExitCode != 42 {
			t.Errorf("%s: run %s, want the exit code 42", image, show(run))
		}
		e.stop(t, id)
		e.assertNothingLeft(t, id, container{})
	}
}

// A file in a task's tmpfs is memory: a task that writes more than its limit to
// /tmp is killed, as a task that allocates it is. As in
// TestAMemoryLimitOnARealmBindsARunBelowIt, the kernel may kill conmon too, so
// the test does not claim the status 137.
func TestAWriteToTmpPastTheMemoryLimitEndsTheRun(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	id := e.newRun(t)
	from := e.cursor(t)
	e.start(t, StartInput{ID: id, Image: testImage, MemoryMax: 128 << 20,
		Args: []string{"sh", "-c", `dd if=/dev/zero of=/tmp/fill bs=1M count=200 status=none && echo written`}})
	ev, _ := e.waitEnd(t, from, id)
	t.Logf("the end of the task that wrote to /tmp: %s", showEvents([]Event{ev}))
	if ev.State != "failed" || ev.ExitCode != nil && *ev.ExitCode != 137 {
		t.Errorf("the task ended %s, want failed with status 137 or by a signal", showEvents([]Event{ev}))
	}
	if out := e.outputOf(t, id); strings.Contains(string(out), "written") {
		t.Errorf("the task wrote 200 MiB to /tmp under a limit of 128 MiB: its output is %q", out)
	}
	e.stop(t, id)
	e.assertNothingLeft(t, id, container{})
}

// A task directly below the root that names no memory_max has
// DefaultMemoryMax on its slice, with no swap, so that its tmpfs cannot take
// the host's memory. A task in a realm has no limit of its own: the realm's
// binds it, and a realm directly below the root that names none has the
// default.
func TestEveryTaskHasAMemoryLimitAboveIt(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	id, h, a := e.newRun(t), e.newRun(t), e.newRun(t)
	e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sleep", "300"}})
	call(t, e.h, "/"+WriteService+"/Make", `{"id":"`+h+`"}`, &struct{}{})
	e.startIn(t, "/"+h, StartInput{ID: a, Image: testImage, Args: []string{"sleep", "300"}})
	e.waitState(t, id, "running", 30*time.Second)
	e.waitState(t, a, "running", 30*time.Second)
	c := e.inspect(t, a)
	top := filepath.Join(userManagerCgroup(t), e.names.top(), e.names.realmsSlice())
	limit := strconv.FormatUint(DefaultMemoryMax, 10)
	for dir, files := range map[string]map[string]string{
		e.stem(t, id) + sliceSuffix: {"memory.max": limit, "memory.swap.max": "0"},
		e.stem(t, h) + sliceSuffix:  {"memory.max": limit, "memory.swap.max": "0"},
		filepath.Join(e.stem(t, h)+sliceSuffix, e.stem(t, h, a)+sliceSuffix): {"memory.max": "max"},
	} {
		for file, want := range files {
			b, err := os.ReadFile(filepath.Join(top, dir, file))
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.TrimSpace(string(b)); got != want {
				t.Errorf("%s/%s is %s, want %s", dir, file, got, want)
			}
		}
	}
	e.stop(t, id)
	e.assertNothingLeft(t, id, container{})
	e.stop(t, h)
	e.assertNothingLeft(t, h, container{})
	e.assertNothingLeft(t, a, c)
}

// A task that is given cpu_max reads that bound in its own cpu.max, and a task
// that is given none reads max.
func TestATaskReadsItsCPUBoundInItsOwnCgroup(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	bound, free := e.newRun(t), e.newRun(t)
	e.start(t, StartInput{ID: bound, Image: testImage, CPUMax: 500, Args: []string{"cat", "/sys/fs/cgroup/cpu.max"}})
	e.start(t, StartInput{ID: free, Image: testImage, Args: []string{"cat", "/sys/fs/cgroup/cpu.max"}})
	e.waitState(t, bound, "exited", 30*time.Second)
	e.waitState(t, free, "exited", 30*time.Second)
	if got, want := strings.Fields(string(e.outputOf(t, bound))), []string{"50000", "100000"}; !slices.Equal(got, want) {
		t.Errorf("the task with cpu_max 500 reads cpu.max %q, want %q", got, want)
	}
	if got := strings.Fields(string(e.outputOf(t, free))); len(got) == 0 || got[0] != "max" {
		t.Errorf("the task with no cpu_max reads cpu.max %q, want max", got)
	}
}

// A realm with no task is a slice with no unit, which systemd keeps: it stays
// open, a task starts in it, and a Stop of it ends the task, and its Remove
// leaves nothing.
func TestARealmWithNoTaskStaysOpenAndItsStopEndsTheTaskInIt(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	h, a := e.newRun(t), e.newRun(t)
	call(t, e.h, "/"+WriteService+"/Make", `{"id":"`+h+`","label":"team-work","memory_max":268435456}`, &struct{}{})
	// An empty slice stays loaded and active: no unit's end unloads it.
	time.Sleep(2 * time.Second)
	if run, ok := e.get(t, h); !ok || run.State != StateOpen || *run.Label != "team-work" {
		t.Fatalf("the realm with no task is %+v (listed: %v)", run, ok)
	}
	e.startIn(t, "/"+h, StartInput{ID: a, Image: testImage, Args: []string{"sleep", "300"}})
	if run := e.waitState(t, a, "running", 30*time.Second); run.Parent != h {
		t.Fatalf("the task's parent is %q, want %s", run.Parent, h)
	}
	c := e.inspect(t, a)
	cg, err := os.ReadFile("/proc/" + strconv.Itoa(c.PID) + "/cgroup")
	if err != nil || !strings.Contains(string(cg), "/"+e.stem(t, h)+sliceSuffix+"/") {
		t.Fatalf("the task's cgroup %q is not below the slice of %s: %v", cg, h, err)
	}
	e.stop(t, h)
	e.assertNothingLeft(t, h, container{})
	e.assertNothingLeft(t, a, c)
}

// A follow of Output sends what a task prints as it prints it, also the bytes
// that come in the same instant as its end, and ends after the task's end.
func TestAFollowOfARunSendsItsOutputAsItPrintsAndEndsWithTheRun(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	id := e.newRun(t)
	e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sh", "-c", `echo one; sleep 3; echo two; printf last; exit 3`}})
	sock := servicetest.Listen(t, e.h)
	resp := servicetest.Post(t, sock, "/", outputPath, strings.NewReader(`{"id":"`+id+`","follow":true}`))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength != -1 {
		t.Fatalf("answer %d, length %d", resp.StatusCode, resp.ContentLength)
	}
	var got []byte
	buf := make([]byte, 64)
	seenOne := false
	for {
		n, err := resp.Body.Read(buf)
		got = append(got, buf[:n]...)
		if !seenOne && strings.Contains(string(got), "one\n") {
			seenOne = true
			if run, _ := e.get(t, id); Ended(run.State) {
				t.Fatalf("the task had ended when its first line arrived: %s", run.State)
			}
		}
		if err != nil {
			if err != io.EOF {
				t.Fatalf("the stream ended with %v after %q", err, got)
			}
			break
		}
	}
	if string(got) != "one\ntwo\nlast" {
		t.Fatalf("the follow sent %q", got)
	}
	if run, _ := e.get(t, id); run.State != StateFailed || run.ExitCode == nil || *run.ExitCode != 3 {
		t.Fatalf("after the stream: %+v", run)
	}
	e.stop(t, id)
}

// perlOutput runs script with args in a task of testImage until it exits with
// status 0, and returns what it printed.
func (e *podmanEnv) perlOutput(t *testing.T, script string, args ...string) string {
	t.Helper()
	id := e.newRun(t)
	e.start(t, StartInput{ID: id, Image: testImage, Args: append([]string{"perl", "-e", script}, args...)})
	e.waitState(t, id, "exited", 30*time.Second)
	out := string(e.outputOf(t, id))
	e.stop(t, id)
	e.assertNothingLeft(t, id, container{})
	return out
}

// familiesScript prints, for each socket family from 0 to 45, a line with what
// socket and socketpair gave over the socket types 1, 2, 3 and 5: "open" or the
// number of the error. It ends with the error of a NETLINK_AUDIT socket.
const familiesScript = `
for my $f (0 .. 45) {
	my (%one, %pair);
	for my $type (1, 2, 3, 5) {
		$one{socket(my $s, $f, $type, 0) ? "open" : 0 + $!} = 1;
		$pair{socketpair(my $a, my $b, $f, $type, 0) ? "open" : 0 + $!} = 1;
	}
	print "$f socket ", join(",", sort keys %one), " socketpair ", join(",", sort keys %pair), "\n";
}
print "audit ", (socket(my $s, 16, 3, 9) ? "open" : 0 + $!), "\n";`

// 1, 2, 10 and 16 are AF_UNIX, AF_INET, AF_INET6 and AF_NETLINK, and 97 is
// EAFNOSUPPORT. The kernel gives 97 too for a family that it lacks.
func TestATaskOpensASocketOfFourFamiliesAlone(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	lines := strings.Split(strings.TrimSpace(e.perlOutput(t, familiesScript)), "\n")
	if len(lines) != 47 {
		t.Fatalf("the task printed %d lines, want 47: %q", len(lines), lines)
	}
	for f, line := range lines[:46] {
		refused := fmt.Sprintf("%d socket 97 socketpair 97", f)
		switch f {
		case 1, 2, 10, 16:
			fields := strings.Fields(line)
			if len(fields) != 5 || !strings.Contains(fields[2], "open") || slices.Contains(strings.Split(fields[4], ","), "97") {
				t.Errorf("%q, want a socket of the family %d that opens", line, f)
			}
		default:
			if line != refused {
				t.Errorf("%q, want %q", line, refused)
			}
		}
	}
	if lines[46] != "audit 22" {
		t.Errorf("%q, want %q: EINVAL", lines[46], "audit 22")
	}
}

// protocolsScript prints, for AF_INET (2) and AF_INET6 (10), a line with each
// protocol from 0 to 299 whose raw socket gives another error than 93,
// EPROTONOSUPPORT. The kernel itself gives a task EPERM for a raw socket of each
// protocol but 0, also of one that it has no code for. The script then opens a
// socket of TCP and of UDP, with SOCK_CLOEXEC and SOCK_NONBLOCK, and of protocol 0.
// It ends the lines of a family with the error of a SOCK_SEQPACKET (5) socket of
// protocol 0, which is a socket of SCTP where the kernel makes it.
const protocolsScript = `
for my $f (2, 10) {
	print "$f raw", (map { socket(my $s, $f, 3, $_); 0 + $! == 93 ? () : " $_" } 0 .. 299), "\n";
	for ([1, 6], [2, 17], [1, 0], [2, 0]) {
		my ($type, $protocol) = @$_;
		socket(my $s, $f, $type | 02004000, $protocol) or print "$f $type $protocol: $!\n";
	}
	print "$f seqpacket ", (socket(my $s, $f, 5, 0) ? "open" : 0 + $!), "\n";
}`

func TestATaskOpensFiveProtocolsOfTheInternetAlone(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	want := "2 raw 1 6 17 58\n2 seqpacket 93\n10 raw 1 6 17 58\n10 seqpacket 93\n"
	if got := e.perlOutput(t, protocolsScript); got != want {
		t.Errorf("the task printed %q, want %q", got, want)
	}
}

// The user keyring is one for all tasks of the host's user. The first call asks
// for the id (0) of the user keyring (-4), which the kernel gives to each
// process. 1 is EPERM.
func TestATaskHasNoKeyring(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	calls, ok := map[string][]string{"amd64": {"250", "248", "249"}, "arm64": {"219", "217", "218"}}[runtime.GOARCH]
	if !ok {
		t.Skip("no numbers of the keyring calls for", runtime.GOARCH)
	}
	script := `my ($keyctl, $add, $request) = map { 0 + $_ } @ARGV;
my ($type, $name, $data) = ("user", "sealab-test", "x");
print((syscall($keyctl, 0, -4, 0) < 0 ? 0 + $! : "done"), "\n");
print((syscall($add, $type, $name, $data, 1, -2) < 0 ? 0 + $! : "done"), "\n");
print((syscall($request, $type, $name, 0, 0) < 0 ? 0 + $! : "done"), "\n");`
	if got := e.perlOutput(t, script, calls...); got != "1\n1\n1\n" {
		t.Errorf("keyctl, add_key and request_key gave %q, want EPERM for each", got)
	}
}

// vsockScript serves (serve) or dials the vsock port $ARGV[1]. 40 is AF_VSOCK,
// 0xffffffff any CID and 1 the CID of the host's loopback.
const vsockScript = `$| = 1;
my ($mode, $port) = @ARGV;
sub at { pack("S S L L x4", 40, 0, $port, $_[0]) }
socket(my $s, 40, 1, 0) or do { print "socket: ", 0 + $!, "\n"; exit };
if ($mode eq "serve") {
	bind($s, at(0xffffffff)) && listen($s, 1) or die "listen: $!";
	print "ready\n";
	accept(my $c, $s) or die "accept: $!";
	sysread($c, my $m, 100);
	print "received: $m\n";
} else {
	connect($s, at(1)) or do { print "connect: ", 0 + $!, "\n"; exit };
	syswrite($s, "hello");
	print "sent\n";
}`

func TestTwoTasksPassNoBytesOverVsock(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	const port = "47123"
	server := e.newRun(t)
	e.start(t, StartInput{ID: server, Image: testImage, Args: []string{"perl", "-e", vsockScript, "serve", port}})
	deadline := time.Now().Add(30 * time.Second)
	for len(e.outputOf(t, server)) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the server prints nothing; its errors: %s", e.streamOf(t, server, StreamStderr))
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got := e.perlOutput(t, vsockScript, "dial", port); got != "socket: 97\n" {
		t.Errorf("the client printed %q, want no socket", got)
	}
	if got := string(e.outputOf(t, server)); got != "socket: 97\n" {
		t.Errorf("the server printed %q, want no socket", got)
	}
	e.stop(t, server)
	e.assertNothingLeft(t, server, container{})
}

// 425, 426 and 427 are io_uring_setup, io_uring_enter and io_uring_register on
// x86_64 and on aarch64, and 38 is ENOSYS.
func TestATaskHasNoIOURing(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	script := `my $params = "\0" x 120;
for my $call (425, 426, 427) {
	print((syscall($call, 4, $params) < 0 ? 0 + $! : "done"), "\n");
}`
	if got := e.perlOutput(t, script); got != "38\n38\n38\n" {
		t.Errorf("the io_uring calls gave %q, want ENOSYS for each", got)
	}
}

// A 32-bit program does not run: the filter kills it with SIGSYS, which a
// shell gives as the status 159. The test builds one with the host's Go.
func TestATaskRunsNo32BitProgram(t *testing.T) {
	t.Parallel()
	goarch, ok := map[string]string{"amd64": "386", "arm64": "arm"}[runtime.GOARCH]
	if !ok {
		t.Skip("no 32-bit architecture beside", runtime.GOARCH)
	}
	gotool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go is missing")
	}
	e := testPodman(t)
	id := e.newRun(t)
	src := filepath.Join(t.TempDir(), "main.go")
	if err := os.WriteFile(src, []byte("package main\n\nfunc main() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	build := exec.Command(gotool, "build", "-o", filepath.Join(e.realms, id, "program32"), src)
	build.Env = append(os.Environ(), "GOARCH="+goarch, "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v: %s", err, out)
	}
	e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sh", "-c", "/run/sealab/program32; echo $?"}})
	e.waitState(t, id, "exited", 30*time.Second)
	if got := string(e.outputOf(t, id)); got != "159\n" {
		t.Errorf("the 32-bit program ended with %q, want 159; its errors: %s", got, e.streamOf(t, id, StreamStderr))
	}
	e.stop(t, id)
	e.assertNothingLeft(t, id, container{})
}

// No task makes a user namespace: unshare and clone with CLONE_NEWUSER (0x10000000)
// give EPERM (1), and clone3 (435) gives ENOSYS (38). The child of a clone that
// the kernel takes exits at once.
func TestATaskMakesNoUserNamespace(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	clone, ok := map[string]string{"amd64": "56", "arm64": "220"}[runtime.GOARCH]
	if !ok {
		t.Skip("no number of clone for", runtime.GOARCH)
	}
	script := `$| = 1;
print((system("unshare -U true") ? "refused" : "made"), "\n");
print((system("unshare -U -r -n true") ? "refused" : "made"), "\n");
my $pid = syscall($ARGV[0], 0x10000000 | 17, 0, 0, 0, 0);
exit 0 if $pid == 0;
print "clone ", ($pid < 0 ? 0 + $! : "made"), "\n";
my $args = pack("Q11", 0, 0, 0, 0, 17, 0, 0, 0, 0, 0, 0);
$pid = syscall(435, $args, length $args);
exit 0 if $pid == 0;
print "clone3 ", ($pid < 0 ? 0 + $! : "made"), "\n";
$pid = fork() // die "fork: $!";
exit 0 if $pid == 0;
waitpid($pid, 0);
print "fork ", $?, "\n";`
	want := "refused\nrefused\nclone 1\nclone3 38\nfork 0\n"
	if got := e.perlOutput(t, script, clone); got != want {
		t.Errorf("the task printed %q, want %q", got, want)
	}
}

// A C library that gets ENOSYS from clone3 makes a thread with clone. perl of
// testImage has no threads, so this test takes the base image, with python3. Its
// user is not root, and crun gives the output to that user, so the test reads it
// as root of podman's user namespace.
func TestAProgramWithThreadsRunsInATask(t *testing.T) {
	t.Parallel()
	if !unshared(t) {
		return
	}
	e := testPodman(t)
	const image = "localhost/sealab-base:dev"
	if exec.Command(e.podman, "image", "exists", image).Run() != nil {
		t.Skipf("the image %s is missing", image)
	}
	script := `
import threading
done = []
threads = [threading.Thread(target=done.append, args=(i,)) for i in range(8)]
for t in threads: t.start()
for t in threads: t.join()
print(sorted(done))`
	id := e.newRun(t)
	e.start(t, StartInput{ID: id, Image: image, Args: []string{"python3", "-c", script}})
	e.waitState(t, id, "exited", 30*time.Second)
	if got := string(e.outputOf(t, id)); got != "[0, 1, 2, 3, 4, 5, 6, 7]\n" {
		t.Errorf("the task printed %q; its errors: %s", got, e.streamOf(t, id, StreamStderr))
	}
	e.stop(t, id)
	e.assertNothingLeft(t, id, container{})
}
