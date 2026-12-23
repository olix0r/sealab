package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
	"unsafe"

	"tangled.org/olix0r.net/sealab/internal/linker"
)

// newTaskHost is a host with the realm daftpunk, which holds sealab.task, and
// three images: hello prints and exits 0 at once, fail prints and exits 3 at
// once, and any other runs until the test ends it.
const taskHeader = "TASK  LABEL  REALM  IMAGE  STATE  STATUS  TIME  LOG\n"

func newTaskHost(t *testing.T) *testHost {
	t.Helper()
	h := newTestHost(t)
	h.runner.plan["localhost/hello:dev"] = memPlan{out: "hello\n", exit: exitCode(0)}
	h.runner.plan["localhost/fail:dev"] = memPlan{out: "two tests failed\n", exit: exitCode(3)}
	h.must(t, "realm", "bind", "--image", "hello=localhost/hello:dev", "--image", "fail=localhost/fail:dev")
	h.must(t, "realm", "new", "daftpunk", "--bind", "sealab.task", "--image", "runs", "--image", "hello", "--image", "fail")
	return h
}

// task run prints what the task printed on standard output, and its end on
// standard error when the task did not exit 0, and exits with its status. The
// task stays, with what it printed.
func TestTaskRunOfATaskThatEndsAtOnce(t *testing.T) {
	h := newTaskHost(t)
	code, out, errb := h.sealab("task", "run", "--realm", "daftpunk", "--label", "hi", "hello")
	if code != 0 || out != "hello\n" || errb != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
	code, out, errb = h.sealab("task", "run", "--realm", "daftpunk", "fail", "--", "make", "test")
	if code != 3 || out != "two tests failed\n" || !strings.HasSuffix(errb, " failed, exit 3\n") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
	if got := h.runner.starts[1].Args; strings.Join(got, " ") != "make test" {
		t.Errorf("the task's arguments are %q", got)
	}
	if out := h.must(t, "task", "output", "--realm", "daftpunk", "hi"); out != "hello\n" {
		t.Errorf("task output after the end: %q", out)
	}
}

// task run waits for a task that runs, and exits with its status.
func TestTaskRunWaitsForTheEnd(t *testing.T) {
	h := newTaskHost(t)
	done := make(chan [3]string)
	go func() {
		code, out, errb := h.sealab("task", "run", "--realm", "daftpunk", "runs")
		done <- [3]string{string(rune('0' + code)), out, errb}
	}()
	var id string
	for deadline := time.Now().Add(5 * time.Second); id == ""; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no task started")
		}
		h.runner.mu.Lock()
		if len(h.runner.starts) == 1 {
			id = h.runner.starts[0].ID
		}
		h.runner.mu.Unlock()
	}
	h.runner.end(id, 2, "late\n")
	got := <-done
	if got[0] != "2" || !strings.HasSuffix(got[2], "task "+id+" failed, exit 2\n") {
		t.Fatalf("exit %s, stdout %q, stderr %q", got[0], got[1], got[2])
	}
}

// The task list shows the image word, and task show prints the word and the
// full name.
func TestATaskRunByAWordShowsTheWordAndTheFullName(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "bind", "--image", "claude=localhost/sealab-claude:dev")
	h.must(t, "realm", "new", "dev", "--image", "claude")
	byWord := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "dev", "claude"))
	if got := h.runner.starts[0].Image; got != "localhost/sealab-claude:dev" {
		t.Errorf("the Runner started %q", got)
	}
	wantLines(t, "task list", h.must(t, "task", "list"),
		byWord+` +- +dev +claude +running +- +[0-9hms.-]+ +-`)
	wantLines(t, "task show", h.must(t, "task", "show", byWord), `image   claude=localhost/sealab-claude:dev`)
	var shown struct{ Image, Word string }
	if err := json.Unmarshal([]byte(h.must(t, "task", "show", byWord, "--json")), &shown); err != nil || shown.Word != "claude" || shown.Image != "localhost/sealab-claude:dev" {
		t.Errorf("task show --json: %+v, %v", shown, err)
	}
}

// A full name gets invalid_argument, and the message names the realm's images.
func TestTaskRunRefusesAFullNameAndNamesTheImages(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "bind", "--image", "hello=localhost/hello:dev")
	h.must(t, "realm", "new", "dev", "--image", "hello")
	code, out, errb := h.sealab("task", "run", "--detach", "--realm", "dev", "localhost/hello:dev")
	want := `"localhost/hello:dev" is no word of the realm's images: a task runs an image by the realm's word; its images: hello`
	if code != 1 || out != "" || !strings.Contains(errb, "invalid_argument:") || !strings.Contains(errb, want) {
		t.Errorf("exit %d, stdout %q, stderr %q; want exit 1 and the error invalid_argument: %s", code, out, errb, want)
	}
	if len(h.runner.starts) != 0 {
		t.Errorf("the Runner started %v", h.runner.starts)
	}
}

func TestTaskVerbsOnTheHost(t *testing.T) {
	h := newTaskHost(t)
	code, out, errb := h.sealab("task", "run", "--detach", "--realm", "daftpunk", "--label", "build", "--env", "A=1", "runs")
	id := strings.TrimSpace(out)
	if code != 0 || errb != "" {
		t.Fatalf("task run: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	if env := givenEnv(h.runner.starts[0].Env); env["A"] != "1" || len(env) != 1 {
		t.Errorf("the task's environment is %v", env)
	}
	out = h.must(t, "task", "run", "--detach", "--realm", "daftpunk", "--json", "runs")
	var started struct{ ID string }
	if json.Unmarshal([]byte(out), &started) != nil || started.ID == "" {
		t.Fatalf("task run --json: %q", out)
	}

	out = h.must(t, "task", "list")
	wantLines(t, "task list", out, `TASK +LABEL +REALM +IMAGE +STATE +STATUS +TIME +LOG`,
		id+` +build +daftpunk +runs +running +- +[0-9hms.]+ +-`, started.ID+` +- +daftpunk +runs +running +- +[0-9hms.]+ +-`)
	out = h.must(t, "task", "list", "--realm", "daftpunk", "--json")
	var list struct{ Tasks []taskOut }
	if json.Unmarshal([]byte(out), &list) != nil || len(list.Tasks) != 2 {
		t.Errorf("task list --json: %s", out)
	}

	// A label names the task in the realm of --realm; an id with --realm
	// is a check.
	out = h.must(t, "task", "show", "--realm", "daftpunk", "build")
	wantLines(t, "task show", out, `task    `+id, `label   build`, `realm   daftpunk`, `image   runs=localhost/runs:dev`, `state   running`, `stdout  0 bytes, 0 dropped`)
	if strings.Contains(out, "answer") {
		t.Errorf("task show has an answer:\n%s", out)
	}
	h.must(t, "task", "show", id, "--realm", "daftpunk")

	code, out, errb = h.sealab("task", "wait", "--for", "1s", "--realm", "daftpunk", "build")
	wantRefusal(t, "task wait --for", code, out, errb, 1,
		"deadline_exceeded: task build in realm daftpunk still runs after 1s", "")

	// On the host, a label needs --realm, and the refusal says so.
	code, out, errb = h.sealab("task", "wait", "build")
	wantRefusal(t, "task wait of a label with no --realm", code, out, errb, 1,
		"not_found: cannot resolve build on the host; a label needs --realm", "")

	code, out, errb = h.sealab("task", "remove", id)
	wantRefusal(t, "remove of a task that runs", code, out, errb, 1,
		"invalid_argument: task "+id+" has not ended", "")

	out = h.must(t, "task", "stop", "--realm", "daftpunk", "build")
	if out != "task build ended\n" {
		t.Errorf("task stop: %q", out)
	}
	// A stopped task exits with the status that it ended with.
	code, out, errb = h.sealab("task", "wait", id)
	if code != 137 || out != "task "+id+" stopped, exit 137\n" || errb != "" {
		t.Errorf("task wait of a stopped task: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	code, out, _ = h.sealab("task", "wait", "--json", id)
	var end taskOut
	if code != 137 || json.Unmarshal([]byte(out), &end) != nil || end.State != "stopped" || end.Reason != "stopped" {
		t.Errorf("task wait --json: exit %d, %s", code, out)
	}
	wantLines(t, "task show of an ended task", h.must(t, "task", "show", id), `state   stopped`, `status  137`, `reason  stopped`)

	h.runner.end(started.ID, 0, "out\n")
	if out := h.must(t, "task", "output", started.ID); out != "out\n" {
		t.Errorf("task output: %q", out)
	}
	if out := h.must(t, "task", "output", "--json", started.ID); out != "out\n" {
		t.Errorf("task output --json: %q", out)
	}
	if code, out, _ := h.sealab("task", "wait", started.ID); code != 0 || out != "task "+started.ID+" exited, exit 0\n" {
		t.Errorf("task wait of a task that exited: exit %d, %q", code, out)
	}
	if out := h.must(t, "task", "remove", "--realm", "daftpunk", "build"); out != "task build removed\n" {
		t.Errorf("task remove: %q", out)
	}
	h.must(t, "task", "remove", "--json", started.ID)
	code, out, errb = h.sealab("task", "show", "--realm", "daftpunk", id)
	wantRefusal(t, "show of a removed task", code, out, errb, 1,
		"not_found: task "+id+" not found in realm daftpunk", "")
	if out := h.must(t, "task", "list"); out != taskHeader {
		t.Errorf("task list of none: %q", out)
	}
	if out := h.must(t, "task", "list", "--realm", "daftpunk"); out != taskHeader {
		t.Errorf("task list --realm of none: %q", out)
	}
}

// A wait for a task that is removed during the wait exits 1, and says so.
func TestTaskWaitForATaskThatIsRemoved(t *testing.T) {
	h := newTaskHost(t)
	h.task(t, "daftpunk", "--label", "build")
	done := make(chan [3]string)
	go func() {
		code, out, errb := h.sealab("task", "wait", "--realm", "daftpunk", "build")
		done <- [3]string{string(rune('0' + code)), out, errb}
	}()
	time.Sleep(200 * time.Millisecond)
	h.must(t, "realm", "remove", "daftpunk")
	got := <-done
	// The removal stops the task first: the wait sees a stopped task, or a
	// task that is gone.
	if !(got[0] == "1" && got[2] == "sealab: not_found: task build in realm daftpunk removed during the wait\n") &&
		!(got[0] == string(rune('0'+137)) && strings.Contains(got[1], "stopped")) {
		t.Fatalf("exit %q, stdout %q, stderr %q", got[0], got[1], got[2])
	}
}

func TestTaskVerbsInsideARealm(t *testing.T) {
	h := newTaskHost(t)
	parent := h.task(t, "daftpunk")

	code, out, errb := h.in(parent, "task", "run", "--detach", "hello")
	child := strings.TrimSpace(out)
	if code != 0 || child == "" || errb != "" {
		t.Fatalf("task run inside: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	code, out, _ = h.in(parent, "task", "run", "--detach", "--label", "sleeper", "runs", "--", "sleep", "600")
	sleeper := strings.TrimSpace(out)
	if code != 0 || sleeper == "" {
		t.Fatalf("task run inside: exit %d", code)
	}

	_, out, _ = h.in(parent, "task", "list")
	wantLines(t, "task list inside", out, child+` +- +- +hello +exited +0 +[0-9hms.-]+ +-`, sleeper+` +sleeper +- +runs +running +- +[0-9hms.-]+ +-`)
	// The host sees the tasks below the task, as a tree.
	wantLines(t, "task list of the host", h.must(t, "task", "list"),
		parent+` +- +daftpunk +runs +running +- +[0-9hms.-]+ +-`, `  `+child+` +- +daftpunk +hello +exited +0 +[0-9hms.-]+ +-`)

	// A label without --realm names a task that the caller ran without --realm.
	_, out, _ = h.in(parent, "task", "show", "sleeper")
	wantLines(t, "task show inside", out, `task    `+sleeper, `label   sleeper`, `state   running`)
	if _, out, _ = h.in(parent, "task", "output", child); out != "hello\n" {
		t.Errorf("task output inside: %q", out)
	}
	_, out, _ = h.in(parent, "task", "stop", "sleeper")
	if out != "task sleeper ended\n" {
		t.Errorf("task stop inside: %q", out)
	}
	if code, out, _ = h.in(parent, "task", "wait", "sleeper"); code != 137 || !strings.Contains(out, "stopped") {
		t.Errorf("task wait inside: exit %d, %q", code, out)
	}
	if code, out, errb = h.in(parent, "task", "remove", "sleeper"); code != 0 {
		t.Errorf("task remove inside: exit %d, %q %q", code, out, errb)
	}
	// The host reads the task that a task ran, and does not stop it: only
	// its maker does.
	code, out, errb = h.sealab("task", "stop", child)
	if code != 1 || !strings.Contains(errb, "not_found") {
		t.Errorf("the host stopped a task that it did not run: exit %d, %q %q", code, out, errb)
	}
}

// taskRunRefusals are the misuses of the verbs of task that a first-time user meets.
var taskRunRefusals = []refusal{
	{[]string{"task", "run", "runs", "--", "sh", "-c", "echo hi"},
		`invalid_argument: on the host, "sealab task run" needs --realm`,
		"  sealab task run [options] IMAGE [-- ARG...]\n"},
	{[]string{"task", "run", "--realm", "daftpunk", "runs", "A=1"},
		`invalid_argument: "A=1" is no argument of "sealab task run"; a variable goes in --env`,
		"  sealab task run [options] IMAGE [-- ARG...]\n"},
	{[]string{"task", "run", "--realm", "daftpunk", "runs", "echo", "hi"},
		`invalid_argument: "echo" comes after IMAGE; the task's own arguments go after --`,
		"  sealab task run [options] IMAGE [-- ARG...]\n"},
	{[]string{"task", "run", "--realm", "daftpunk"},
		`invalid_argument: "sealab task run" needs IMAGE`,
		"  sealab task run [options] IMAGE [-- ARG...]\n"},
	{[]string{"task", "wait", "--for", "soon", "x"},
		`invalid_argument: --for "soon" is not a duration above 0, such as 30s or 10m`, "  sealab task wait [options] TASK\n"},
	{[]string{"task", "show"}, `invalid_argument: "sealab task show" needs TASK`, "  sealab task show [options] TASK\n"},
}

// The refusals of task run that a first-time user meets.
func TestTaskRunRefusals(t *testing.T) {
	h := newTaskHost(t)
	for _, c := range taskRunRefusals {
		code, out, errb := h.sealab(c.args...)
		wantRefusal(t, strings.Join(c.args, " "), code, out, errb, 2, c.line, c.usage)
	}
	// On the host, task run requires --realm even when the host has no realms.
	bare := newTestHost(t)
	code, out, errb := bare.sealab("task", "run", "runs")
	wantRefusal(t, "task run on an empty host", code, out, errb, 2,
		`invalid_argument: on the host, "sealab task run" needs --realm`,
		"  sealab task run [options] IMAGE [-- ARG...]\n")
	// The refusal asks the Linker for the description of the caller's realm and
	// for nothing else: it lists no realm.
	r := fakeRealm(t)
	if code, _, _ := sealabAt(r.sock, "task", "run", "runs"); code != 2 {
		t.Errorf("task run with no --realm on the host: exit %d", code)
	}
	if got := r.paths(); len(got) != 1 || got[0] != "GET /" {
		t.Errorf("task run with no --realm made the requests %v, want GET / alone", got)
	}
	code, out, errb = h.sealab("task", "run", "--detach", "--realm", "nosuch", "runs")
	wantRefusal(t, "a realm that does not exist", code, out, errb, 1, "not_found: realm nosuch not found", "")
	h.must(t, "task", "run", "--detach", "--realm", "daftpunk", "--label", "build", "runs")
	code, out, errb = h.sealab("task", "run", "--detach", "--realm", "daftpunk", "--label", "build", "runs")
	if code != 1 || errb != "sealab: already_exists: task build already exists\n" {
		t.Errorf("a label that the realm has: exit %d, %q %q", code, out, errb)
	}
	if n := len(h.runner.starts); n != 1 {
		t.Errorf("the refusals started %d tasks", n)
	}
}

// A task's start can express no mount and no capability, and no network and no
// device but a word of its realm: the command line has no flag for one, and the body of Spawn
// has no member for one.
func TestTaskRunCanExpressNoMountOrCapabilityAndNoNetworkOrDeviceOfTheHost(t *testing.T) {
	h := newTaskHost(t)
	for _, flag := range []string{"--net=host", "--volume=/:/host", "-v", "--mount", "--cap-add=ALL", "--privileged", "--user=0"} {
		code, _, errb := h.sealab("task", "run", "--detach", "--realm", "daftpunk", flag, "runs")
		if code != 2 || !strings.Contains(errb, "is not a flag of") {
			t.Errorf("%s: exit %d, %q", flag, code, errb)
		}
	}
	if code, _, errb := h.sealab("task", "run", "--detach", "--realm", "daftpunk", "--network=host", "runs"); code != 1 || !strings.Contains(errb, "holds no network host") {
		t.Errorf("--network=host: exit %d, %q", code, errb)
	}
	if code, _, errb := h.sealab("task", "run", "--detach", "--realm", "daftpunk", "--device=/dev/sda", "runs"); code != 1 || !strings.Contains(errb, "is no word of the realm's devices") {
		t.Errorf("--device=/dev/sda: exit %d, %q", code, errb)
	}
	// What follows -- is the program's own, and reaches the task as its
	// arguments, never as an option of its container.
	h.must(t, "task", "run", "--detach", "--realm", "daftpunk", "runs", "--", "--network=host", "-v", "/:/host")
	if len(h.runner.starts) != 1 || strings.Join(h.runner.starts[0].Args, " ") != "--network=host -v /:/host" {
		t.Fatalf("starts %+v", h.runner.starts)
	}
	b, _ := json.Marshal(h.runner.starts[0])
	var members map[string]any
	json.Unmarshal(b, &members)
	for k := range members {
		switch k {
		case "id", "image", "args", "env", "label", "memory_max", "processes_max":
		default:
			t.Errorf("the start has the member %s", k)
		}
	}
}

// inWith runs the command line inside the task id with stdin.
func (h *testHost) inWith(stdin, id string, args ...string) (int, string, string) {
	return runInAt(filepath.Join(h.realms, id, "sealab.sock"), stdin, args...)
}

// followRun runs the command line at the host's socket in the background,
// with an output that the test reads while the command runs.
type followRun struct {
	out, errb syncBuffer
	done      chan int
}

func (h *testHost) background(args ...string) *followRun {
	f := &followRun{done: make(chan int, 1)}
	go func() { f.done <- Run(args, strings.NewReader(""), &f.out, &f.errb, at(h.root)) }()
	return f
}

// "task output --follow" prints as the task prints and ends after the task's
// end; its exit status is the command's, and not the task's.
func TestTaskOutputFollowPrintsAsTheTaskPrintsAndEndsWithTheTask(t *testing.T) {
	h := newTaskHost(t)
	id := h.task(t, "daftpunk")
	h.runner.print(id, "kept\n")
	f := h.background("task", "output", "--follow", id)
	waitUntilCLI(t, func() bool { return f.out.String() == "kept\n" })
	h.runner.print(id, "more\n")
	waitUntilCLI(t, func() bool { return f.out.String() == "kept\nmore\n" })
	h.runner.end(id, 3, "last\n")
	if code := <-f.done; code != 0 || f.out.String() != "kept\nmore\nlast\n" || f.errb.String() != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, f.out.String(), f.errb.String())
	}
	// Without --follow, the answer is what is kept, at once.
	h.runner.mu.Lock()
	before := h.runner.follows
	h.runner.mu.Unlock()
	if out := h.must(t, "task", "output", id); out != "kept\nmore\nlast\n" || before != 1 {
		t.Fatalf("task output printed %q after %d follows", out, before)
	}
}

// quick shortens the pause before a follow asks again, for a test.
func quick(t *testing.T) {
	t.Helper()
	was := retryPause
	retryPause = 5 * time.Millisecond
	t.Cleanup(func() { retryPause = was })
}

// A follow that is cut asks again from the byte that the command has: standard
// output is the task's output, with no byte twice and none lost, and the
// command says nothing of a cut that it healed. "task output --follow" ends
// after the task's end with status 0.
func TestAFollowThatIsCutIsAskedAgainFromTheByteThatTheCommandHas(t *testing.T) {
	const all = "0123456789abcdefghij\n"
	for _, c := range []struct {
		name string
		cuts func(h *testHost, id func() string) []memCut
		// ends says that the cut itself ends the task.
		ends bool
	}{
		{"after the head", func(*testHost, func() string) []memCut { return []memCut{{at: 7}} }, false},
		{"after the head, at the start of the answer", func(*testHost, func() string) []memCut { return []memCut{{at: 0}} }, false},
		{"before the head", func(*testHost, func() string) []memCut { return []memCut{{head: true}} }, false},
		{"before the head, after a byte", func(*testHost, func() string) []memCut { return []memCut{{at: 4}, {head: true}} }, false},
		{"two cuts in a row", func(*testHost, func() string) []memCut { return []memCut{{at: 3}, {at: 12}} }, false},
		{"three cuts in a row, the same byte", func(*testHost, func() string) []memCut { return []memCut{{at: 3}, {at: 3}, {at: 3}} }, false},
		{"the task ends during a cut", func(h *testHost, id func() string) []memCut {
			return []memCut{{at: 9, then: func() { h.runner.end(id(), 3, all[15:]) }}}
		}, true},
	} {
		t.Run("output "+c.name, func(t *testing.T) {
			quick(t)
			h := newTaskHost(t)
			id := h.task(t, "daftpunk")
			h.runner.print(id, all[:15])
			h.runner.cuts = c.cuts(h, func() string { return id })
			f := h.background("task", "output", "--follow", id)
			if !c.ends {
				waitUntilCLI(t, func() bool { return f.out.String() == all[:15] })
				h.runner.end(id, 3, all[15:])
			}
			if code := <-f.done; code != 0 || f.out.String() != all || f.errb.String() != "" {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, f.out.String(), f.errb.String())
			}
		})
	}
}

// cutOfStderr is the line that a command says on standard error before the
// answer that follows a cut follow of standard error.
func cutOfStderr(id string) string {
	return "sealab: task " + id + ": the follow of standard error was cut, and the end of the log comes again\n"
}

// A follow of standard error that is cut is asked again with no from, and the
// command says once for each cut, before the first byte of the new answer,
// that the end of the log comes again. The stand-in refuses a from above 0 for
// standard error, so a call with one would end the follow with an error.
func TestAFollowOfStandardErrorThatIsCutAsksAgainWithNoFromAndSaysSo(t *testing.T) {
	quick(t)
	h := newTaskHost(t)
	id := h.task(t, "daftpunk")
	h.runner.printErr(id, "012\n456789")
	h.runner.errCuts = []memCut{{at: 4}, {at: 6}}
	f := h.background("task", "output", "--follow", id)
	waitUntilCLI(t, func() bool { return strings.HasSuffix(f.errb.String(), "012\n456789") })
	h.runner.end(id, 0, "")
	code := <-f.done
	want := "012\n" + cutOfStderr(id) + "012\n45" + cutOfStderr(id) + "012\n456789"
	if code != 0 || f.out.String() != "" || f.errb.String() != want {
		t.Fatalf("exit %d, stdout %q, stderr %q; want stderr %q", code, f.out.String(), f.errb.String(), want)
	}
}

// Without --follow, "task output" prints what is kept, at once.
func TestTaskOutputWithNoFollowSendsNoFollow(t *testing.T) {
	h := newTaskHost(t)
	id := h.task(t, "daftpunk")
	h.runner.print(id, "kept\n")
	h.runner.cuts = []memCut{{at: 1}}
	if out := h.must(t, "task", "output", id); out != "kept\n" {
		t.Fatalf("task output printed %q", out)
	}
	h.runner.mu.Lock()
	defer h.runner.mu.Unlock()
	if h.runner.follows != 0 || len(h.runner.cuts) != 1 {
		t.Fatalf("%d follows, %d cuts left", h.runner.follows, len(h.runner.cuts))
	}
}

// A task that is silent for longer than the Linker's stillness is cut, and the
// command asks again from its count: the follow prints each line once and ends
// with the task's end. The command and a real Linker run together, and the
// Linker's stillness is short.
func TestAFollowOfATaskThatIsSilentLongerThanTheStillnessPrintsEachLineOnce(t *testing.T) {
	quick(t)
	h := newTaskHost(t)
	id := h.task(t, "daftpunk")
	sock := filepath.Join(filepath.Dir(h.root), "still.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	const still = 80 * time.Millisecond
	srv := linker.NewServer(h.handler, nil)
	go srv.Serve(linker.BoundListener(ln, 16, still, "the test's socket", slog.New(slog.DiscardHandler), nil))
	t.Cleanup(func() { srv.Close() })
	f := &followRun{done: make(chan int, 1)}
	go func() {
		f.done <- Run([]string{"task", "output", "--follow", id}, strings.NewReader(""), &f.out, &f.errb, at(sock))
	}()
	h.runner.print(id, "first\n")
	waitUntilCLI(t, func() bool { return f.out.String() == "first\n" })
	calls := h.runner.followCount()
	waitUntilCLI(t, func() bool { return h.runner.followCount() > calls })
	h.runner.end(id, 3, "second\n")
	if code := <-f.done; code != 0 || f.out.String() != "first\nsecond\n" || strings.ReplaceAll(f.errb.String(), cutOfStderr(id), "") != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, f.out.String(), f.errb.String())
	}
}

// A stop of a task that ended by itself says that the task has ended, and not
// that the stop ended it. The task keeps its own end.
func TestTaskStopOfATaskThatEndedByItself(t *testing.T) {
	h := newTaskHost(t)
	id := "hi"
	h.must(t, "task", "run", "--realm", "daftpunk", "--label", id, "hello")
	out := h.must(t, "task", "stop", "--realm", "daftpunk", id)
	want := "task " + id + " ended\n"
	if out != want {
		t.Errorf("task stop: %q, want %q", out, want)
	}
	wantLines(t, "task show", h.must(t, "task", "show", "--realm", "daftpunk", id), `state   exited`)
}

// cutLine is the line that a command says on standard error when the Runner
// kept the first keep of the total bytes that task id printed on standard
// output.
func cutLine(id string, total, keep int) string {
	return fmt.Sprintf("sealab: task %s: standard output cut, %d of %d bytes kept\n", id, keep, total)
}

// A task that is attached gave the caller every byte, so a cut of the kept
// result changes no status: the command exits with the task's own, and says
// nothing of the cut.
func TestTaskRunOfACutResultExitsWithTheStatusOfTheTask(t *testing.T) {
	h := newTaskHost(t)
	h.runner.limit = 4
	h.runner.plan["localhost/cut:dev"] = memPlan{out: "0123456789", exit: exitCode(0)}
	h.image(t, "daftpunk", "cut")
	h.runner.plan["localhost/cutfail:dev"] = memPlan{out: "0123456789", exit: exitCode(3)}
	h.image(t, "daftpunk", "cutfail")
	code, out, errb := h.sealab("task", "run", "--realm", "daftpunk", "cut")
	if code != 0 || out != "0123456789" || errb != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q; want exit 0, every byte and no line", code, out, errb)
	}
	code, out, errb = h.sealab("task", "run", "--realm", "daftpunk", "cutfail")
	if code != 3 || out != "0123456789" || strings.Contains(errb, "cut") {
		t.Fatalf("a failed task: exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// "task output" says a cut result too, for a parent that reads it after "task
// wait", with and without --follow and --json; a result that is whole gives no
// line and the status 0.
func TestTaskOutputSaysThatACutResultIsCutAndExits1(t *testing.T) {
	h := newTaskHost(t)
	h.runner.limit = 4
	h.runner.plan["localhost/cut:dev"] = memPlan{out: "0123456789", exit: exitCode(0)}
	h.image(t, "daftpunk", "cut")
	h.runner.plan["localhost/whole:dev"] = memPlan{out: "012", exit: exitCode(0)}
	h.image(t, "daftpunk", "whole")
	cut := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "daftpunk", "cut"))
	whole := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "daftpunk", "whole"))
	for _, flags := range [][]string{nil, {"--follow"}, {"--json"}, {"--follow", "--json"}} {
		code, out, errb := h.sealab(append(append([]string{"task", "output"}, flags...), cut)...)
		if code != 1 || out != "0123" || errb != cutLine(cut, 10, 4) {
			t.Errorf("task output %v of a cut result: exit %d, stdout %q, stderr %q", flags, code, out, errb)
		}
		code, out, errb = h.sealab(append(append([]string{"task", "output"}, flags...), whole)...)
		if code != 0 || out != "012" || errb != "" {
			t.Errorf("task output %v of a whole result: exit %d, stdout %q, stderr %q", flags, code, out, errb)
		}
	}
	// "task wait" returns the task's exit status, and a successful "task show" exits 0.
	if code, _, _ := h.sealab("task", "wait", cut); code != 0 {
		t.Errorf("task wait of a cut result: exit %d", code)
	}
	if code, _, _ := h.sealab("task", "show", cut); code != 0 {
		t.Errorf("task show of a cut result: exit %d", code)
	}
}

// A follow of a task that prints on both streams over several prints gives each
// stream whole, on its own.
func TestAFollowOfBothStreamsGivesEachStreamWholeOnItsOwn(t *testing.T) {
	h := newTaskHost(t)
	id := h.task(t, "daftpunk")
	f := h.background("task", "output", "--follow", id)
	h.runner.print(id, "o1\n")
	h.runner.printErr(id, "e1\n")
	waitUntilCLI(t, func() bool { return f.out.String() == "o1\n" && f.errb.String() == "e1\n" })
	h.runner.printErr(id, "e2\n")
	h.runner.print(id, "o2\n")
	h.runner.printErr(id, "e3\n")
	waitUntilCLI(t, func() bool { return f.out.String() == "o1\no2\n" && f.errb.String() == "e1\ne2\ne3\n" })
	h.runner.end(id, 0, "o3\n")
	if code := <-f.done; code != 0 || f.out.String() != "o1\no2\no3\n" || f.errb.String() != "e1\ne2\ne3\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, f.out.String(), f.errb.String())
	}
}

// A cut of the follow of standard error says that the end of the log comes
// again, and standard output is whole with no line.
func TestACutOfTheFollowOfStandardErrorSaysSoAndStandardOutputIsWhole(t *testing.T) {
	quick(t)
	h := newTaskHost(t)
	id := h.task(t, "daftpunk")
	h.runner.errCuts = []memCut{{at: 3}}
	h.runner.print(id, "o1\n")
	h.runner.printErr(id, "e1\ne2\n")
	f := h.background("task", "output", "--follow", id)
	want := "e1\n" + cutOfStderr(id) + "e1\ne2\n"
	waitUntilCLI(t, func() bool { return f.out.String() == "o1\n" && f.errb.String() == want })
	h.runner.printErr(id, "e3\n")
	h.runner.end(id, 0, "o2\n")
	if code := <-f.done; code != 0 || f.out.String() != "o1\no2\n" || f.errb.String() != want+"e3\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, f.out.String(), f.errb.String())
	}
	if n := len(h.runner.errCuts); n != 0 {
		t.Fatalf("%d cuts of standard error were not used", n)
	}
}

// task wait --json gives the word of a task.
func TestTaskWaitGivesTheWordWithJSON(t *testing.T) {
	h := newTestHost(t)
	h.runner.plan["localhost/hello:dev"] = memPlan{out: "hello\n", exit: exitCode(0)}
	h.must(t, "realm", "bind", "--image", "hello=localhost/hello:dev")
	h.must(t, "realm", "new", "dev", "--image", "hello")
	decode := func(what, out string) map[string]any {
		t.Helper()
		var m map[string]any
		if err := json.Unmarshal([]byte(out), &m); err != nil {
			t.Fatalf("%s: %v: %q", what, err, out)
		}
		return m
	}
	id := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "dev", "hello"))
	_, out, _ := h.sealab("task", "wait", "--realm", "dev", "--json", id)
	waited := decode("wait --json", out)
	for what, m := range map[string]map[string]any{"task wait --json": waited} {
		if m["word"] != "hello" || m["image"] != "localhost/hello:dev" {
			t.Errorf("%s gives %v", what, m)
		}
	}
}

// task list prints the word of a task in the column IMAGE, and no full name.
// task show prints WORD=FULL NAME. --json of both keeps the full name and the
// word.
func TestTaskListPrintsTheWordAndTaskShowTheWordWithTheFullName(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "bind", "--image", "hello=localhost/hello:dev")
	h.must(t, "realm", "new", "dev", "--image", "hello")
	id := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "dev", "hello"))
	list := h.must(t, "task", "list")
	wantLines(t, "task list", list, id+` +- +dev +hello +running +- +[0-9hms.]+ +-`)
	wantAbsent(t, "task list", list, "localhost/hello:dev")
	wantLines(t, "task show", h.must(t, "task", "show", id), `image   hello=localhost/hello:dev`)
	for what, out := range map[string]string{"task list --json": h.must(t, "task", "list", "--json"), "task show --json": h.must(t, "task", "show", id, "--json")} {
		if !strings.Contains(out, `"image":"localhost/hello:dev"`) || !strings.Contains(out, `"word":"hello"`) {
			t.Errorf("%s lacks the image and the word: %s", what, out)
		}
	}
}

// A label that names a task of a realm below is refused with the realm.
func TestTaskWaitOfALabelInARealmBelowNamesTheRealm(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "dev", "--bind", "sealab.realm", "--bind", "sealab.task", "--image", "runs")
	id := h.task(t, "dev")
	if code, out, errb := h.in(id, "realm", "new", "below", "--bind", "sealab.task", "--image", "runs"); code != 0 {
		t.Fatalf("realm new inside: exit %d, %q %q", code, out, errb)
	}
	if code, out, errb := h.in(id, "task", "run", "--detach", "--realm", "below", "--label", "w", "runs"); code != 0 {
		t.Fatalf("task run inside: exit %d, %q %q", code, out, errb)
	}
	code, out, errb := h.in(id, "task", "wait", "w")
	wantRefusal(t, "task wait of a label in a realm below", code, out, errb, 1,
		"not_found: task w not found; realm below has a task w: add --realm below", "")
	code, out, errb = h.in(id, "task", "wait", "nosuch")
	wantRefusal(t, "task wait of a label that no task has", code, out, errb, 1,
		"not_found: task nosuch not found", "")
}

// rowOf returns the row of a table that starts with the task id, after its
// indent, or "" when there is none.
func rowOf(out, id string) string {
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimLeft(l, " "), id) {
			return l
		}
	}
	return ""
}

// logOf returns the cell LOG of a row: what follows its seventh cell.
func logOf(row string) string {
	f := strings.Fields(row)
	if len(f) < 8 {
		return ""
	}
	i := 0
	for range 7 {
		i += strings.Index(row[i:], f[0]) + len(f[0])
		f = f[1:]
	}
	return strings.TrimLeft(row[i:], " ")
}

// task list shows the last line of a task's log under LOG, and a dash for a
// task with no log, and its time under TIME.
func TestTaskListShowsTheLastLineOfTheLogAndTheTime(t *testing.T) {
	h := newTaskHost(t)
	busy := h.task(t, "daftpunk")
	silent := h.task(t, "daftpunk")
	h.runner.printErr(busy, "step one\nstep two\n")
	out := h.must(t, "task", "list")
	wantLines(t, "task list", out, `TASK +LABEL +REALM +IMAGE +STATE +STATUS +TIME +LOG`,
		busy+` +- +daftpunk +runs +running +- +[0-9hms.]+ +step two`,
		silent+` +- +daftpunk +runs +running +- +[0-9hms.]+ +-`)
}

// Task list asks each log for one line, and not for its whole end.
func TestTaskListAsksForOneLineOfTheLog(t *testing.T) {
	h := newTaskHost(t)
	id := h.task(t, "daftpunk")
	h.runner.printErr(id, "step one\nstep two\n")
	h.must(t, "task", "list")
	h.runner.mu.Lock()
	defer h.runner.mu.Unlock()
	if h.runner.lines != 1 {
		t.Errorf("task list asked for lines %d, want 1", h.runner.lines)
	}
}

// A line that holds a control rune shows a space in its place, and a line of
// 300 runes shows its first 200: standard output of a test is no terminal.
func TestTaskListCleansTheLineAndCutsItAt200RunesOffATerminal(t *testing.T) {
	h := newTaskHost(t)
	ctl := h.task(t, "daftpunk")
	long := h.task(t, "daftpunk")
	h.runner.printErr(ctl, "a\tb\x1b[0mc\xffd\n")
	h.runner.printErr(long, strings.Repeat("é", 300)+"\n")
	out := h.must(t, "task", "list")
	if got := logOf(rowOf(out, ctl)); got != "a b [0mc�d" {
		t.Errorf("the line with a tab and an ESC shows %q", got)
	}
	if got := logOf(rowOf(out, long)); got != strings.Repeat("é", 200) {
		t.Errorf("the line of 300 runes shows %d runes", len([]rune(got)))
	}
}

// The cut on a terminal leaves what the first seven columns and their gaps
// leave of the width, and at least 20 runes.
func TestTheLogColumnFillsTheWidthThatTheOtherColumnsLeave(t *testing.T) {
	widths := []int{8, 5, 5, 5, 7, 6, 4}
	if got, want := logWidth(100, widths), 100-40-14; got != want {
		t.Errorf("a terminal of 100 columns leaves %d, want %d", got, want)
	}
	if got := logWidth(50, widths); got != 20 {
		t.Errorf("a narrow terminal leaves %d, want 20", got)
	}
}

// A list reads the lines of at most 64 rows, the rows that have not ended first;
// it says on standard error how many rows it left, and exits 0.
func TestTaskListReadsTheLinesOfAtMost64RowsAndSaysWhatItLeft(t *testing.T) {
	h := newTaskHost(t)
	h.runner.plan["localhost/hello:dev"] = memPlan{err: "done\n", exit: exitCode(0)}
	done := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "daftpunk", "hello"))
	for range 64 {
		id := h.task(t, "daftpunk")
		h.runner.printErr(id, "going\n")
	}
	code, out, errb := h.sealab("task", "list")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb)
	}
	if got := logOf(rowOf(out, done)); got != "-" {
		t.Errorf("the ended row shows %q under LOG, want a dash", got)
	}
	if want := "sealab: 1 rows have no line: a list reads the lines of at most 64 rows\n"; errb != want {
		t.Errorf("standard error is %q, want %q", errb, want)
	}
	if n := strings.Count(out, "going"); n != 64 {
		t.Errorf("%d rows show a line, want 64", n)
	}
}

// --json prints the answer with the times, makes no read of a log, and says
// nothing on standard error.
func TestTaskListJSONGivesTheTimesAndReadsNoLog(t *testing.T) {
	h := newTaskHost(t)
	id := h.task(t, "daftpunk")
	h.runner.printErr(id, "secret line\n")
	before := h.runner.readCount()
	code, out, errb := h.sealab("task", "list", "--json")
	if code != 0 || errb != "" || strings.Contains(out, "secret line") || !strings.Contains(out, `"started_at":"`) {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
	if got := h.runner.readCount(); got != before {
		t.Errorf("the list made %d reads of Output", got-before)
	}
}

// quickWatch shortens the interval of a watch, for a test.
func quickWatch(t *testing.T) {
	t.Helper()
	was := followEvery
	followEvery = 5 * time.Millisecond
	t.Cleanup(func() { followEvery = was })
}

// A watch prints the table, then one row for each change of a line or a state,
// and ends with status 0 when no task runs.
func TestTaskListFollowPrintsEachChangeAndEndsWhenNoTaskRuns(t *testing.T) {
	quickWatch(t)
	h := newTaskHost(t)
	id := h.task(t, "daftpunk")
	f := h.background("task", "list", "--follow")
	waitUntilCLI(t, func() bool { return strings.Count(f.out.String(), id) == 1 })
	h.runner.printErr(id, "step two\n")
	waitUntilCLI(t, func() bool { return strings.Count(f.out.String(), id) == 2 })
	h.runner.end(id, 0, "")
	if code := <-f.done; code != 0 {
		t.Fatalf("exit %d, stderr %q", code, f.errb.String())
	}
	rows := strings.Split(strings.TrimSpace(f.out.String()), "\n")
	if len(rows) != 4 {
		t.Fatalf("the watch printed %d lines:\n%s", len(rows), f.out.String())
	}
	if !regexp.MustCompile(`^TASK +LABEL +REALM +IMAGE +STATE +STATUS +TIME +LOG$`).MatchString(rows[0]) ||
		!regexp.MustCompile(`^`+id+` +- +daftpunk +runs +running +- +[0-9hms.]+ +-$`).MatchString(rows[1]) ||
		!regexp.MustCompile(`^`+id+` +- +daftpunk +runs +running +- +[0-9hms.]+ +step two$`).MatchString(rows[2]) ||
		!regexp.MustCompile(`^`+id+` +- +daftpunk +runs +exited +0 +[0-9hms.]+ +step two$`).MatchString(rows[3]) {
		t.Errorf("the watch printed:\n%s", f.out.String())
	}
	if f.errb.String() != "" {
		t.Errorf("standard error is %q", f.errb.String())
	}
}

// A task that changes nothing gives no second row.
func TestTaskListFollowPrintsNoRowForATaskThatChangesNothing(t *testing.T) {
	quickWatch(t)
	h := newTaskHost(t)
	id := h.task(t, "daftpunk")
	h.runner.printErr(id, "same\n")
	f := h.background("task", "list", "--follow")
	waitUntilCLI(t, func() bool { return strings.Count(f.out.String(), id) == 1 })
	time.Sleep(100 * time.Millisecond)
	if n := strings.Count(f.out.String(), id); n != 1 {
		t.Errorf("the watch printed %d rows of a task that did not change:\n%s", n, f.out.String())
	}
	h.runner.end(id, 0, "")
	<-f.done
}

// A watch compares the row that it prints: a change of the line past the cut of
// LOG gives no row, and a change within the cut gives one.
func TestTaskListFollowPrintsARowOnlyWhenTheCutLineDiffers(t *testing.T) {
	quickWatch(t)
	h := newTaskHost(t)
	id := h.task(t, "daftpunk")
	h.runner.printErr(id, strings.Repeat("a", 200)+"x\n")
	f := h.background("task", "list", "--follow")
	waitUntilCLI(t, func() bool { return strings.Count(f.out.String(), id) == 1 })
	h.runner.printErr(id, strings.Repeat("a", 200)+"y\n")
	time.Sleep(100 * time.Millisecond)
	if n := strings.Count(f.out.String(), id); n != 1 {
		t.Errorf("the watch printed %d rows for a change past the cut:\n%s", n, f.out.String())
	}
	h.runner.printErr(id, "b"+strings.Repeat("a", 199)+"y\n")
	waitUntilCLI(t, func() bool { return strings.Count(f.out.String(), id) == 2 })
	h.runner.end(id, 0, "")
	<-f.done
}

// --follow prints a table, and takes no --json.
func TestTaskListFollowTakesNoJSON(t *testing.T) {
	h := newTaskHost(t)
	code, out, errb := h.sealab("task", "list", "--follow", "--json")
	if code != 2 || !strings.Contains(out+errb, "prints a table, and takes no --json") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// A watch with no task that runs prints the table and ends at once.
func TestTaskListFollowOfNoRunningTaskEndsAtOnce(t *testing.T) {
	quickWatch(t)
	h := newTaskHost(t)
	h.must(t, "task", "run", "--realm", "daftpunk", "hello")
	code, out, errb := h.sealab("task", "list", "--follow")
	if code != 0 || errb != "" || strings.Count(out, "\n") != 2 || !strings.HasPrefix(out, "TASK ") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// A read of a line that fails leaves a dash, says how many on standard error,
// and exits 0.
func TestTaskListSaysHowManyLogsItCouldNotReadAndExits0(t *testing.T) {
	h := newTaskHost(t)
	a := h.task(t, "daftpunk")
	b := h.task(t, "daftpunk")
	h.runner.printErr(a, "x\n")
	h.runner.printErr(b, "y\n")
	h.runner.failReads(errors.New("broken"))
	code, out, errb := h.sealab("task", "list")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb)
	}
	if want := "sealab: the log of 2 tasks could not be read\n"; errb != want {
		t.Errorf("standard error is %q, want %q", errb, want)
	}
	for _, id := range []string{a, b} {
		if got := logOf(rowOf(out, id)); got != "-" {
			t.Errorf("the row of %s shows %q under LOG, want a dash", id, got)
		}
	}
}

// interrupt sends SIGINT to the process until the command in f ends, and
// returns its status.
func interrupt(t *testing.T, f *followRun) int {
	t.Helper()
	keep := make(chan os.Signal, 1)
	signal.Notify(keep, syscall.SIGINT)
	defer signal.Stop(keep)
	for {
		select {
		case code := <-f.done:
			return code
		case <-time.After(100 * time.Millisecond):
			if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// An interrupt in the wait of a watch ends it with canceled and 130, and no
// row follows.
func TestTaskListFollowInterruptIsCanceledWithStatus130(t *testing.T) {
	was := followEvery
	followEvery = time.Hour
	t.Cleanup(func() { followEvery = was })
	h := newTaskHost(t)
	id := h.task(t, "daftpunk")
	f := h.background("task", "list", "--follow")
	waitUntilCLI(t, func() bool { return strings.Count(f.out.String(), id) == 1 })
	code := interrupt(t, f)
	want := "sealab: canceled: the list of tasks was interrupted\n"
	if code != 130 || f.errb.String() != want {
		t.Errorf("exit %d, stderr %q, want %q", code, f.errb.String(), want)
	}
	if n := strings.Count(f.out.String(), id); n != 1 {
		t.Errorf("the watch printed %d rows:\n%s", n, f.out.String())
	}
}

// A task that is new to a later list gets its row.
func TestTaskListFollowPrintsARowForANewTask(t *testing.T) {
	quickWatch(t)
	h := newTaskHost(t)
	first := h.task(t, "daftpunk")
	f := h.background("task", "list", "--follow")
	waitUntilCLI(t, func() bool { return strings.Count(f.out.String(), first) == 1 })
	second := h.task(t, "daftpunk")
	waitUntilCLI(t, func() bool { return strings.Count(f.out.String(), second) == 1 })
	h.runner.end(first, 0, "")
	h.runner.end(second, 0, "")
	if code := <-f.done; code != 0 {
		t.Fatalf("exit %d, stderr %q", code, f.errb.String())
	}
	if n := strings.Count(f.out.String(), second); n < 1 || strings.Count(f.out.String(), first) < 1 {
		t.Errorf("the watch printed:\n%s", f.out.String())
	}
}

// A new task whose label is wider than its column makes the watch print the
// header again at the new widths, and then the row. Each cell of that row and
// of each later row starts at the column of its header.
func TestTaskListFollowPrintsTheHeaderAgainWhenAColumnWidens(t *testing.T) {
	quickWatch(t)
	h := newTaskHost(t)
	first := h.task(t, "daftpunk")
	f := h.background("task", "list", "--follow")
	waitUntilCLI(t, func() bool { return strings.Count(f.out.String(), first) == 1 })
	second := h.task(t, "daftpunk", "--label", "averylonglabelindeed")
	waitUntilCLI(t, func() bool { return strings.Count(f.out.String(), second) == 1 })
	h.runner.printErr(second, "step two\n")
	waitUntilCLI(t, func() bool { return strings.Count(f.out.String(), second) == 2 })
	h.runner.end(first, 0, "")
	h.runner.end(second, 0, "")
	if code := <-f.done; code != 0 {
		t.Fatalf("exit %d, stderr %q", code, f.errb.String())
	}
	rows := strings.Split(strings.TrimSpace(f.out.String()), "\n")
	var header string
	var starts []int
	headers := 0
	for _, r := range rows {
		if strings.HasPrefix(r, "TASK ") {
			headers++
			header = r
			starts = nil
			for _, name := range []string{"LABEL", "REALM", "IMAGE", "STATE", "STATUS", "TIME", "LOG"} {
				starts = append(starts, strings.Index(header, name))
			}
			continue
		}
		if headers < 2 {
			continue
		}
		cells := regexp.MustCompile(`\S+( \S+)*`).FindAllStringIndex(r, -1)
		if len(cells) < 8 {
			t.Fatalf("the row %q has too few cells", r)
		}
		for i, s := range starts {
			if cells[i+1][0] != s {
				t.Errorf("the row %q: cell %d starts at %d, its header at %d\n%s", r, i+1, cells[i+1][0], s, f.out.String())
			}
		}
	}
	if headers != 2 {
		t.Errorf("the watch printed %d headers, want 2:\n%s", headers, f.out.String())
	}
}

// openPty opens a pty and returns its master and its slave. It skips the test
// when /dev/ptmx cannot be opened.
func openPty(t *testing.T) (master, slave *os.File) {
	t.Helper()
	const tiocgptn, tiocsptlck = 0x80045430, 0x40045431
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no /dev/ptmx: %v", err)
	}
	t.Cleanup(func() { m.Close() })
	var n, zero uint32
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, m.Fd(), tiocsptlck, uintptr(unsafe.Pointer(&zero))); e != 0 {
		t.Skipf("no unlockpt: %v", e)
	}
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, m.Fd(), tiocgptn, uintptr(unsafe.Pointer(&n))); e != 0 {
		t.Skipf("no ptsname: %v", e)
	}
	s, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pty slave: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return m, s
}

// On a terminal, a widening makes the watch cut LOG again at the new widths.
// Each row after the second header fits in COLUMNS, and a change of a line
// that lies between the new cut and the old cut prints no row.
func TestTaskListFollowCutsLogAgainAfterAWideningOnATerminal(t *testing.T) {
	quickWatch(t)
	master, slave := openPty(t)
	var out syncBuffer
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		buf := make([]byte, 4096)
		for {
			n, err := master.Read(buf)
			out.Write(buf[:n])
			if err != nil {
				return
			}
		}
	}()
	h := newTaskHost(t)
	first := h.task(t, "daftpunk")
	h.runner.printErr(first, strings.Repeat("a", 200)+"\n")
	done := make(chan int, 1)
	env := lookup(map[string]string{"SEALAB_SOCKET": h.root, "COLUMNS": "100"})
	go func() {
		done <- Run([]string{"task", "list", "--follow"}, strings.NewReader(""), slave, &syncBuffer{}, env)
	}()
	waitUntilCLI(t, func() bool { return strings.Count(out.String(), first) == 1 })
	second := h.task(t, "daftpunk", "--label", "averylonglabelindeed")
	waitUntilCLI(t, func() bool { return strings.Count(out.String(), second) == 1 })
	h.runner.printErr(first, strings.Repeat("a", 35)+"Z"+strings.Repeat("a", 164)+"\n")
	h.runner.printErr(second, "step two\n")
	waitUntilCLI(t, func() bool { return strings.Count(out.String(), second) == 2 })
	h.runner.end(first, 0, "")
	h.runner.end(second, 0, "")
	if code := <-done; code != 0 {
		t.Fatalf("exit %d", code)
	}
	// The master reads EIO once the last slave is closed, and not before it
	// has returned the bytes that the watch wrote.
	slave.Close()
	<-drained
	headers, firstRows := 0, 0
	for _, r := range strings.Split(strings.ReplaceAll(out.String(), "\r", ""), "\n") {
		if strings.HasPrefix(r, "TASK ") {
			headers++
			continue
		}
		if headers < 2 {
			continue
		}
		if n := utf8.RuneCountInString(r); n > 100 {
			t.Errorf("the row is %d runes wide, want at most 100: %q", n, r)
		}
		if strings.Contains(r, first) {
			firstRows++
		}
	}
	if headers != 2 {
		t.Errorf("the watch printed %d headers, want 2:\n%s", headers, out.String())
	}
	if firstRows != 1 {
		t.Errorf("the watch printed %d rows of the first task after the second header, want 1 (its end):\n%s", firstRows, out.String())
	}
}

// A watch whose rows all fit the first table prints its header once.
func TestTaskListFollowPrintsTheHeaderOnceWhenEveryRowFits(t *testing.T) {
	quickWatch(t)
	h := newTaskHost(t)
	id := h.task(t, "daftpunk", "--label", "averylonglabelindeed")
	f := h.background("task", "list", "--follow")
	waitUntilCLI(t, func() bool { return strings.Count(f.out.String(), id) == 1 })
	h.runner.printErr(id, "step two\n")
	waitUntilCLI(t, func() bool { return strings.Count(f.out.String(), id) == 2 })
	h.runner.end(id, 0, "")
	<-f.done
	if n := strings.Count(f.out.String(), "TASK "); n != 1 {
		t.Errorf("the watch printed %d headers, want 1:\n%s", n, f.out.String())
	}
}

// The note of a bound or of failed reads comes at a step of the watch only
// when its count is above 0 and differs from the count of the step before.
func TestTaskListFollowSaysThePartOfALineOnlyWhenItsCountChanges(t *testing.T) {
	quickWatch(t)
	h := newTaskHost(t)
	id := h.task(t, "daftpunk")
	h.runner.failReads(errors.New("broken"))
	f := h.background("task", "list", "--follow")
	note := "sealab: the log of 1 tasks could not be read\n"
	waitUntilCLI(t, func() bool { return f.errb.String() == note })
	time.Sleep(100 * time.Millisecond)
	if got := f.errb.String(); got != note {
		t.Errorf("standard error after many steps is %q, want one note", got)
	}
	h.runner.failReads(nil)
	h.runner.printErr(id, "fine\n")
	waitUntilCLI(t, func() bool { return strings.Contains(f.out.String(), "fine") })
	h.runner.end(id, 0, "")
	<-f.done
	if got := f.errb.String(); got != note {
		t.Errorf("standard error at the end is %q, want %q", got, note)
	}
}

// A list that fails ends the watch with the error of the call.
func TestTaskListFollowEndsWithTheErrorOfAListThatFails(t *testing.T) {
	quickWatch(t)
	h := newTaskHost(t)
	id := h.task(t, "daftpunk")
	f := h.background("task", "list", "--follow")
	waitUntilCLI(t, func() bool { return strings.Count(f.out.String(), id) == 1 })
	h.runner.failLists(errors.New("the runner is gone"))
	code := <-f.done
	if code == 0 || !strings.HasPrefix(f.errb.String(), "sealab: ") {
		t.Errorf("exit %d, stderr %q", code, f.errb.String())
	}
}

// task show prints the command, the working directory and the variables that
// the start gave, each through the quoting of realm show, and the first 200
// bytes of an argument. --json gives them whole. A task started with none of
// them prints none of the lines.
func TestTaskShowPrintsTheCommandTheWorkdirAndTheVariablesOfTheStart(t *testing.T) {
	h := newTaskHost(t)
	long := strings.Repeat("x", 300)
	id := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "daftpunk", "--workdir", "/vol/w d", "--env", "B=two words", "--env", "A=1", "runs", "--", "echo", "a b", "it's", long))
	out := h.must(t, "task", "show", id)
	wantLines(t, "task show", out,
		`command echo 'a b' 'it'\\''s' `+strings.Repeat("x", 200)+`  # 100 bytes cut; --json gives the whole`,
		`workdir '/vol/w d'`,
		`env     A=1`,
		`env     B='two words'`)
	if strings.Index(out, "env     A") > strings.Index(out, "env     B") || strings.Index(out, "image") > strings.Index(out, "command") {
		t.Errorf("task show puts the lines out of order:\n%s", out)
	}
	var shown struct {
		Args    []string
		Env     map[string]string
		Workdir string
	}
	if err := json.Unmarshal([]byte(h.must(t, "task", "show", id, "--json")), &shown); err != nil {
		t.Fatal(err)
	}
	if len(shown.Args) != 4 || shown.Args[3] != long || shown.Env["B"] != "two words" || shown.Workdir != "/vol/w d" {
		t.Errorf("task show --json gives %+v", shown)
	}

	bare := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "daftpunk", "runs"))
	out = h.must(t, "task", "show", bare)
	for _, k := range []string{"command", "workdir", "env"} {
		if regexp.MustCompile("(?m)^" + k).MatchString(out) {
			t.Errorf("task show of a task with no %s prints it:\n%s", k, out)
		}
	}
}

// task show prints the trace that the task is in, so that a reader goes
// from a task to its trace, and --json gives the same id.
func TestTaskShowPrintsTheTraceOfTheTask(t *testing.T) {
	h := newTaskHost(t)
	id := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "daftpunk", "runs"))
	var shown struct {
		TraceID string `json:"trace_id"`
	}
	if err := json.Unmarshal([]byte(h.must(t, "task", "show", id, "--json")), &shown); err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(shown.TraceID) {
		t.Fatalf("task show --json gives the trace %q, want 32 hexadecimal digits", shown.TraceID)
	}
	wantLines(t, "task show", h.must(t, "task", "show", id), "trace   "+shown.TraceID)
}

// task show asks for the figures and prints the memory and the processor
// time of a running task on one line, in a unit that fits each, and no
// line when the answer has neither; --json gives them as numbers.
func TestTaskShowPrintsTheUsageOfARunningTask(t *testing.T) {
	h := newTaskHost(t)
	id := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "daftpunk", "runs"))
	wantAbsent(t, "task show", h.must(t, "task", "show", id), "usage")
	set := func(mem, cpu *uint64) {
		h.runner.mu.Lock()
		defer h.runner.mu.Unlock()
		for _, task := range h.runner.tasks {
			if task.task.ID == id {
				task.task.MemoryBytes, task.task.CPUUsec = mem, cpu
			}
		}
	}
	n := func(v uint64) *uint64 { return &v }
	for _, c := range []struct {
		mem, cpu *uint64
		want     string
	}{
		{n(16<<20 + 1<<19), n(380865), `usage   16\.5 MiB of memory, 380ms of processor`},
		{n(40 << 10), n(0), `usage   40\.0 KiB of memory, 0s of processor`},
		{n(3 << 29), n(8640 * 1e6), `usage   1\.5 GiB of memory, 2h24m0s of processor`},
		{n(1 << 20), nil, `usage   1\.0 MiB of memory`},
		{nil, n(1e6), `usage   1s of processor`},
	} {
		set(c.mem, c.cpu)
		wantLines(t, "task show", h.must(t, "task", "show", id), c.want)
	}
	set(n(1<<20), n(0))
	var shown struct {
		MemoryBytes *uint64 `json:"memory_bytes"`
		CPUUsec     *uint64 `json:"cpu_usec"`
	}
	if out := h.must(t, "task", "show", "--json", id); json.Unmarshal([]byte(out), &shown) != nil || shown.MemoryBytes == nil || *shown.MemoryBytes != 1<<20 || shown.CPUUsec == nil || *shown.CPUUsec != 0 {
		t.Errorf("task show --json: %s", out)
	}
	var list struct{ Tasks []map[string]any }
	if out := h.must(t, "task", "list", "--json", "--realm", "daftpunk"); json.Unmarshal([]byte(out), &list) != nil || len(list.Tasks) != 1 || list.Tasks[0]["memory_bytes"] != nil {
		t.Errorf("task list --json, which does not ask for usage: %s", out)
	}
}

// realm show asks for the figures and prints the memory and the processor
// time of the realm on the line usage, right after limits, in the words of
// task show, and no line when the answer has neither; --json gives them as
// numbers.
func TestRealmShowPrintsTheUsageOfTheRealm(t *testing.T) {
	h := newTaskHost(t)
	out := h.must(t, "realm", "show", "daftpunk")
	wantAbsent(t, "realm show", out, "usage")
	id := regexp.MustCompile(`(?m)^id +(\S+)$`).FindStringSubmatch(out)[1]
	n := func(v uint64) *uint64 { return &v }
	set := func(mem, cpu *uint64) {
		h.runner.mu.Lock()
		defer h.runner.mu.Unlock()
		task := h.runner.tasks[id].task
		task.MemoryBytes, task.CPUUsec = mem, cpu
		h.runner.tasks[id].task = task
	}
	set(n(16<<20+1<<19), n(380865))
	out = h.must(t, "realm", "show", "daftpunk")
	wantLines(t, "realm show", out, `usage   16\.5 MiB of memory, 380ms of processor`)
	if !regexp.MustCompile(`(?m)^limits .*\nusage `).MatchString(out) {
		t.Errorf("realm show does not print usage right after limits:\n%s", out)
	}
	set(nil, n(1e6))
	wantLines(t, "realm show", h.must(t, "realm", "show", "daftpunk"), `usage   1s of processor`)
	set(n(1<<20), n(0))
	var shown struct {
		MemoryBytes *uint64 `json:"memory_bytes"`
		CPUUsec     *uint64 `json:"cpu_usec"`
	}
	if out := h.must(t, "realm", "show", "--json", "daftpunk"); json.Unmarshal([]byte(out), &shown) != nil || shown.MemoryBytes == nil || *shown.MemoryBytes != 1<<20 || shown.CPUUsec == nil || *shown.CPUUsec != 0 {
		t.Errorf("realm show --json: %s", out)
	}
}

// task wait --output waits as task wait does, prints what task output prints,
// and exits with the task's status. For a task that did not exit, the line of
// the end comes last on standard error.
func TestTaskWaitOutputGivesTheResultAndTheStatus(t *testing.T) {
	h := newTaskHost(t)
	code, out, errb := h.sealab("task", "run", "--detach", "--realm", "daftpunk", "hello")
	ok := strings.TrimSpace(out)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb)
	}
	code, out, errb = h.sealab("task", "wait", "--output", ok)
	if code != 0 || out != "hello\n" || errb != "" {
		t.Errorf("a task that exited: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	bad := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "daftpunk", "fail"))
	h.runner.printErr(bad, "log\n")
	_, line, _ := h.sealab("task", "wait", bad)
	code, out, errb = h.sealab("task", "wait", "--output", bad)
	if code != 3 || out != "two tests failed\n" || errb != "log\n"+line {
		t.Errorf("a task that failed: exit %d, stdout %q, stderr %q, want the line %q last", code, out, errb, line)
	}
	if _, out, _ = h.sealab("task", "wait", ok); !strings.HasPrefix(out, "task "+ok+" exited") {
		t.Errorf("task wait without --output: %q", out)
	}
	// A task that runs: the command waits for its end.
	id := h.task(t, "daftpunk")
	f := h.background("task", "wait", "--output", id)
	h.runner.print(id, "r1\n")
	time.Sleep(200 * time.Millisecond)
	h.runner.end(id, 0, "r2\n")
	if code := <-f.done; code != 0 || f.out.String() != "r1\nr2\n" || f.errb.String() != "" {
		t.Errorf("a task that runs: exit %d, stdout %q, stderr %q", code, f.out.String(), f.errb.String())
	}
}

// A cut result with the task's status 0 exits 1, and says so before the line of
// the end.
func TestTaskWaitOutputOfACutResultExits1(t *testing.T) {
	h := newTaskHost(t)
	h.runner.limit = 4
	h.runner.plan["localhost/cut:dev"] = memPlan{out: "0123456789", exit: exitCode(0)}
	h.image(t, "daftpunk", "cut")
	h.runner.plan["localhost/cutfail:dev"] = memPlan{out: "0123456789", exit: exitCode(3)}
	h.image(t, "daftpunk", "cutfail")
	cut := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "daftpunk", "cut"))
	code, out, errb := h.sealab("task", "wait", "--output", cut)
	if code != 1 || out != "0123" || errb != cutLine(cut, 10, 4) {
		t.Errorf("a cut result: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	cutfail := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "daftpunk", "cutfail"))
	_, line, _ := h.sealab("task", "wait", cutfail)
	code, out, errb = h.sealab("task", "wait", "--output", cutfail)
	if code != 3 || out != "0123" || errb != cutLine(cutfail, 10, 4)+line {
		t.Errorf("a cut result of a task that failed: exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// --for bounds the wait, and a deadline prints nothing of the output.
func TestTaskWaitOutputWithForPrintsNothingAtTheDeadline(t *testing.T) {
	h := newTaskHost(t)
	id := h.task(t, "daftpunk", "--label", "build")
	h.runner.print(id, "kept\n")
	code, out, errb := h.sealab("task", "wait", "--output", "--for", "1s", "--realm", "daftpunk", "build")
	wantRefusal(t, "task wait --output --for", code, out, errb, 1,
		"deadline_exceeded: task build in realm daftpunk still runs after 1s", "")
}

// With --for, a task that ends in time gives its result and its status, also
// when it ended before the call.
func TestTaskWaitOutputWithForGivesTheResultOfATaskThatEndsInTime(t *testing.T) {
	h := newTaskHost(t)
	ended := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "daftpunk", "hello"))
	h.must(t, "task", "wait", ended)
	code, out, errb := h.sealab("task", "wait", "--output", "--for", "1m", ended)
	if code != 0 || out != "hello\n" || errb != "" {
		t.Errorf("a task that has ended: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	id := h.task(t, "daftpunk")
	f := h.background("task", "wait", "--output", "--for", "1m", id)
	h.runner.print(id, "r1\n")
	h.runner.end(id, 3, "r2\n")
	if code := <-f.done; code != 3 || f.out.String() != "r1\nr2\n" || !strings.HasPrefix(f.errb.String(), "task "+id+" failed") {
		t.Errorf("a task that ends in time: exit %d, stdout %q, stderr %q", code, f.out.String(), f.errb.String())
	}
}

// An output that cannot be read after the end is the command's error, and
// never the status 0.
func TestTaskWaitOutputOfAnOutputThatCannotBeReadFails(t *testing.T) {
	h := newTaskHost(t)
	id := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "daftpunk", "hello"))
	h.runner.failReads(errors.New("broken"))
	code, out, errb := h.sealab("task", "wait", "--output", id)
	if code != 1 || out != "" || errb != "sealab: internal: the service failed\n" {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// --output with --json is a misuse.
func TestTaskWaitOutputWithJSONIsAMisuse(t *testing.T) {
	h := newTaskHost(t)
	id := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "daftpunk", "hello"))
	code, out, errb := h.sealab("task", "wait", "--output", "--json", id)
	if code != 2 || !strings.Contains(out+errb, "--output goes without --json") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
}
