package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// runHost is a host with the realm daftpunk and four images: data
// prints and exits 0, silent prints nothing on standard output, writes to
// standard error and exits 3, late prints, writes to standard error and
// exits 3, and loud writes a long standard error of two-byte characters and
// exits 2.
func runHost(t *testing.T) *testHost {
	t.Helper()
	h := newTestHost(t)
	h.runner.plan["localhost/data:dev"] = memPlan{out: "bytes\n", exit: exitCode(0)}
	h.runner.plan["localhost/silent:dev"] = memPlan{err: "boom\n", exit: exitCode(3)}
	h.runner.plan["localhost/late:dev"] = memPlan{out: "partial\n", err: "oops\n", exit: exitCode(3)}
	h.runner.plan["localhost/loud:dev"] = memPlan{err: strings.Repeat("é", 3000), exit: exitCode(2)}
	h.must(t, "realm", "bind", "--image", "data=localhost/data:dev", "--image", "silent=localhost/silent:dev", "--image", "late=localhost/late:dev", "--image", "loud=localhost/loud:dev")
	h.must(t, "realm", "new", "daftpunk", "--bind", "sealab.task", "--image", "data",
		"--image", "silent", "--image", "late", "--image", "loud")
	return h
}

// An attached task gives its standard output as it writes it, exits with
// status 0 when it exited with 0, and keeps it.
func TestTaskRunGivesTheBytesAndStatus0(t *testing.T) {
	h := runHost(t)
	code, out, errb := h.sealab("task", "run", "--realm", "daftpunk", "data")
	if code != 0 || out != "bytes\n" || errb != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
	list := h.must(t, "task", "list")
	if !strings.Contains(list, "exited") {
		t.Errorf("the task is not in the list as exited: %q", list)
	}
	id := strings.Fields(strings.SplitN(list, "\n", 3)[1])[0]
	if show := h.must(t, "task", "show", id); !strings.Contains(show, "stdout  6 bytes, 0 dropped") {
		t.Errorf("show: %q", show)
	}
}

// A task that fails and wrote no byte on standard output gives its log, then
// its end line, and exits with its status.
func TestTaskRunOfATaskThatFailsGivesItsLogItsEndAndItsStatus(t *testing.T) {
	h := runHost(t)
	code, out, errb := h.sealab("task", "run", "--realm", "daftpunk", "silent")
	id := strings.Fields(strings.TrimPrefix(errb, "boom\n"))[1]
	if want := "boom\ntask " + id + " failed, exit 3\n"; code != 3 || out != "" || errb != want {
		t.Fatalf("exit %d, stdout %q, stderr %q, want stderr %q", code, out, errb, want)
	}
}

// A task that fails after its output gives the output on standard output, and
// the log and the end on standard error.
func TestTaskRunOfATaskThatFailsAfterOutputGivesEachItsStream(t *testing.T) {
	h := runHost(t)
	code, out, errb := h.sealab("task", "run", "--realm", "daftpunk", "late")
	id := strings.Fields(strings.TrimPrefix(errb, "oops\n"))[1]
	if want := "oops\ntask " + id + " failed, exit 3\n"; code != 3 || out != "partial\n" || errb != want {
		t.Fatalf("exit %d, stdout %q, stderr %q, want stdout %q and stderr %q", code, out, errb, "partial\n", want)
	}
}

// A task that exited with 0 prints no end line, and its log goes to standard
// error.
func TestTaskRunGivesTheLogOfATaskThatExitedOnStandardError(t *testing.T) {
	h := runHost(t)
	h.runner.plan["localhost/chatty:dev"] = memPlan{out: "result\n", err: "note\n", exit: exitCode(0)}
	h.must(t, "realm", "bind", "--image", "chatty=localhost/chatty:dev")
	h.must(t, "realm", "new", "other", "--bind", "sealab.task", "--image", "chatty")
	code, out, errb := h.sealab("task", "run", "--realm", "other", "chatty")
	if code != 0 || out != "result\n" || errb != "note\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// With -i, the command's standard input is the task's, and its end is the
// task's end of input.
func TestTaskRunSendsStandardInputToTheTask(t *testing.T) {
	h := runHost(t)
	h.runner.plan["localhost/echo:dev"] = memPlan{echo: true, exit: exitCode(0)}
	h.must(t, "realm", "bind", "--image", "echo=localhost/echo:dev")
	h.must(t, "realm", "new", "echoes", "--bind", "sealab.task", "--image", "echo")
	var out, errb syncBuffer
	code := Run([]string{"task", "run", "-i", "--realm", "echoes", "echo"}, strings.NewReader("from stdin\n"), &out, &errb, at(h.root))
	if code != 0 || out.String() != "from stdin\n" || errb.String() != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
}

// runAnswer serves an answer of Run that the test writes, and
// runs the command against it.
func runAnswer(t *testing.T, write func(w http.ResponseWriter)) (int, string, string) {
	t.Helper()
	sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(taskIDHeader, "t0000001")
		w.WriteHeader(http.StatusOK)
		write(w)
	}))
	var out, errb syncBuffer
	code := Run([]string{"task", "run", "--realm", "daftpunk", "runs"}, strings.NewReader(""), &out, &errb, at(sock))
	return code, out.String(), errb.String()
}

// An error frame ends the command with the error that it holds.
func TestTaskRunEndsOnAnErrorFrameWithThatError(t *testing.T) {
	code, out, errb := runAnswer(t, func(w http.ResponseWriter) {
		service.WriteFrame(w, service.FrameOutput, []byte("so far\n"))
		service.WriteErrorFrame(w, service.Errorf(service.NotFound, "task t0000001 is gone"))
	})
	if code != 1 || out != "so far\n" || errb != "sealab: not_found: task t0000001 is gone\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// An answer that ends before a status frame or an error frame is unavailable,
// whatever the frames before it, and the message names the task.
func TestTaskRunOfAnAnswerWithoutAStatusIsUnavailable(t *testing.T) {
	for name, write := range map[string]func(http.ResponseWriter){
		"no frame": func(http.ResponseWriter) {},
		"after the ends": func(w http.ResponseWriter) {
			service.WriteFrame(w, service.FrameOutput, nil)
			service.WriteFrame(w, service.FrameLog, nil)
		},
		"a cut frame": func(w http.ResponseWriter) { w.Write([]byte{service.FrameOutput, 0, 0, 0, 9, 'x'}) },
	} {
		code, _, errb := runAnswer(t, write)
		if code != 1 || !strings.HasPrefix(errb, "sealab: unavailable: ") || !strings.Contains(errb, "t0000001") {
			t.Errorf("%s: exit %d, stderr %q, want unavailable with status 1 and the task's id", name, code, errb)
		}
	}
}

// The flags of the old forms are usage errors that say what to use, and a task
// that is not detached has no JSON: its answer is the bytes.
func TestTaskRunRefusesWaitForegroundAndJSONWithoutDetach(t *testing.T) {
	h := runHost(t)
	for _, c := range []struct{ flag, want string }{
		{"--wait", `"--wait" is not a flag of "sealab task run"; "sealab task run" waits for its task, and --detach starts the task and returns`},
		{"--foreground", `"--foreground" is not a flag of "sealab task run"; "sealab task run" waits for its task, and --detach starts the task and returns`},
		{"--json", "--json goes with --detach"},
	} {
		code, out, errb := h.sealab("task", "run", "--realm", "daftpunk", c.flag, "data")
		if code != 2 || !strings.Contains(out+errb, c.want) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q, want %q", c.flag, code, out, errb, c.want)
		}
	}
	if n := len(h.runner.starts); n != 0 {
		t.Errorf("a refused call started %d tasks", n)
	}
}

// A detached task prints its id, and the command returns while the task runs.
func TestTaskRunDetachPrintsTheIDAndLeavesTheTaskRunning(t *testing.T) {
	h := newTaskHost(t)
	code, out, errb := h.sealab("task", "run", "--detach", "--realm", "daftpunk", "runs")
	if id := strings.TrimSpace(out); code != 0 || errb != "" || len(id) == 0 || strings.ContainsAny(id, " \n") {
		t.Fatalf("exit %d, stdout %q, stderr %q, want an id alone", code, out, errb)
	}
	if show := h.must(t, "task", "show", strings.TrimSpace(out)); !strings.Contains(show, "running") {
		t.Errorf("show: %q", show)
	}
}

// With --detach, --json prints the answer of Spawn.
func TestTaskRunDetachJSONPrintsTheAnswerOfSpawn(t *testing.T) {
	h := newTaskHost(t)
	out := h.must(t, "task", "run", "--detach", "--json", "--realm", "daftpunk", "runs")
	var got struct{ ID string }
	if err := json.Unmarshal([]byte(out), &got); err != nil || got.ID == "" {
		t.Fatalf("stdout %q: %v", out, err)
	}
}

// An interrupt ends the call with the code canceled and the status 130, and
// names the task.
func TestTaskRunInterruptIsCanceledWithStatus130(t *testing.T) {
	h := newTaskHost(t)
	keep := make(chan os.Signal, 1)
	signal.Notify(keep, syscall.SIGINT)
	defer signal.Stop(keep)
	f := h.background("task", "run", "--realm", "daftpunk", "runs")
	id := startedID(t, h, 1)
	var code int
	for sent := false; !sent; {
		select {
		case code = <-f.done:
			sent = true
		case <-time.After(100 * time.Millisecond):
			if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
				t.Fatal(err)
			}
		}
	}
	want := "sealab: canceled: the task " + id + " was interrupted, and it ends with its call\n"
	if code != 130 || f.errb.String() != want {
		t.Errorf("exit %d, stderr %q, want %q", code, f.errb.String(), want)
	}
}

// An interrupt that comes before the head of the answer ends the call with the
// code canceled and the status 130, and says that the answer gave no id.
func TestTaskRunInterruptBeforeTheHeadIsCanceledWithStatus130(t *testing.T) {
	sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	keep := make(chan os.Signal, 1)
	signal.Notify(keep, syscall.SIGINT)
	defer signal.Stop(keep)
	var out, errb syncBuffer
	done := make(chan int, 1)
	go func() {
		done <- Run([]string{"task", "run", "--realm", "daftpunk", "runs"}, strings.NewReader(""), &out, &errb, at(sock))
	}()
	var code int
	for sent := false; !sent; {
		select {
		case code = <-done:
			sent = true
		case <-time.After(100 * time.Millisecond):
			if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
				t.Fatal(err)
			}
		}
	}
	want := "sealab: canceled: the call was interrupted before the answer gave the task's id\n"
	if code != 130 || errb.String() != want || out.String() != "" {
		t.Errorf("exit %d, stdout %q, stderr %q, want %q", code, out.String(), errb.String(), want)
	}
}

// brokenWriter fails each write as a closed pipe does.
type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, syscall.EPIPE }

// A failed write to standard output ends as "task output" ends on one.
func TestTaskRunEndsOnAFailedWriteAsOutputDoes(t *testing.T) {
	h := runHost(t)
	var errb syncBuffer
	code := Run([]string{"task", "run", "--realm", "daftpunk", "data"}, strings.NewReader(""), brokenWriter{}, &errb, at(h.root))
	if code != 141 {
		t.Errorf("exit %d, stderr %q, want 141", code, errb.String())
	}
}

// An error before the head is the error of Spawn: no task ran.
func TestTaskRunOfAnImageThatTheRealmDoesNotHoldIsTheErrorOfSpawn(t *testing.T) {
	h := runHost(t)
	wantCode, wantOut, wantErr := h.sealab("task", "run", "--realm", "daftpunk", "nope")
	code, out, errb := h.sealab("task", "run", "--realm", "daftpunk", "nope")
	if wantCode == 0 || code != wantCode || out != wantOut || errb != wantErr {
		t.Errorf("exit %d, stdout %q, stderr %q; Spawn gives %d, %q, %q", code, out, errb, wantCode, wantOut, wantErr)
	}
}

// openInput is a standard input that never ends, as a terminal's does.
func openInput(t *testing.T) io.Reader {
	t.Helper()
	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	return pr
}

// runWithOpenInput runs the command with a standard input that stays open, and
// fails the test when the command does not return.
func runWithOpenInput(t *testing.T, h *testHost, image string) (int, string, string) {
	t.Helper()
	var out, errb syncBuffer
	done := make(chan int, 1)
	go func() {
		done <- Run([]string{"task", "run", "-i", "--realm", "daftpunk", image}, openInput(t), &out, &errb, at(h.root))
	}()
	select {
	case code := <-done:
		return code, out.String(), errb.String()
	case <-time.After(5 * time.Second):
		t.Fatalf("the command did not return while its standard input stayed open; stdout %q, stderr %q", out.String(), errb.String())
		return 0, "", ""
	}
}

// A task that ends ends the command, whether or not standard input has ended.
func TestTaskRunReturnsWhileStandardInputStaysOpen(t *testing.T) {
	h := runHost(t)
	code, out, errb := runWithOpenInput(t, h, "data")
	if code != 0 || out != "bytes\n" || errb != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// An error before the head ends the command, whether or not standard input has ended.
func TestTaskRunOfAnErrorBeforeTheHeadReturnsWhileStandardInputStaysOpen(t *testing.T) {
	h := runHost(t)
	if code, _, _ := runWithOpenInput(t, h, "nope"); code == 0 {
		t.Fatalf("exit 0 for an image that the realm does not hold")
	}
}

// An alive frame says nothing to the caller: the command gives the output and the status alone.
func TestTaskRunSkipsAnAliveFrame(t *testing.T) {
	code, out, errb := runAnswer(t, func(w http.ResponseWriter) {
		service.WriteFrame(w, service.FrameAlive, nil)
		service.WriteFrame(w, service.FrameOutput, []byte("data\n"))
		service.WriteFrame(w, service.FrameAlive, nil)
		service.WriteFrame(w, service.FrameStatus, []byte(`{"id":"t0000001","state":"exited","exit_status":0}`))
	})
	if code != 0 || out != "data\n" || errb != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// pathOf runs the command against a server that records the path of the
// call and answers with a task id, and returns the path.
func pathOf(t *testing.T, args ...string) string {
	t.Helper()
	var path string
	sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		w.Header().Set(taskIDHeader, "t0000001")
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"t0000001"}`)
	}))
	var out, errb syncBuffer
	Run(args, strings.NewReader(""), &out, &errb, at(sock))
	return path
}

// An attached task calls Run, and a detached task calls Spawn.
func TestTaskRunCallsRunAndDetachCallsSpawn(t *testing.T) {
	if got := pathOf(t, "task", "run", "--realm", "daftpunk", "runs"); got != "/sealab.task/Run" {
		t.Errorf("task run called %q, want /sealab.task/Run", got)
	}
	if got := pathOf(t, "task", "run", "--detach", "--realm", "daftpunk", "runs"); got != "/sealab.task/Spawn" {
		t.Errorf("task run --detach called %q, want /sealab.task/Spawn", got)
	}
}
