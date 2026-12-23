package cli

import (
	"bytes"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// failWriter fails each write with err.
type failWriter struct{ err error }

func (f failWriter) Write([]byte) (int, error) { return 0, f.err }

// A terminal failure of one copy ends the other: a parent that closes its
// pipe does not wait for the life of the task on the other stream.
func TestAFailureOfOneStreamEndsTheFollowOfTheOther(t *testing.T) {
	h := newTaskHost(t)
	id := h.task(t, "daftpunk")
	h.runner.print(id, "result\n")
	var errb syncBuffer
	done := make(chan int, 1)
	go func() {
		done <- Run([]string{"task", "output", "--follow", id}, strings.NewReader(""), failWriter{syscall.EPIPE}, &errb, at(h.root))
	}()
	select {
	case code := <-done:
		if code != 141 {
			t.Errorf("exit %d, stderr %q; want 141", code, errb.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the command waits for the end of the task after its standard output failed")
	}
}

// A failed write to standard error names standard error.
func TestAFailureToWriteStandardErrorNamesStandardError(t *testing.T) {
	h := newTaskHost(t)
	id := h.task(t, "daftpunk")
	h.runner.printErr(id, "log\n")
	h.runner.end(id, 0, "")
	var out bytes.Buffer
	code := Run([]string{"task", "output", "--json", id}, strings.NewReader(""), &out, failWriter{syscall.ENOSPC}, at(h.root))
	if code == 0 || !strings.Contains(out.String(), "standard error: no space left on device") || strings.Contains(out.String(), "standard output") {
		t.Fatalf("exit %d, stdout %q", code, out.String())
	}
}

// The two copies of a command whose stdout and stderr are one writer do not
// write at once.
func TestTwoStreamsToOneWriterDoNotRace(t *testing.T) {
	h := newTaskHost(t)
	id := h.task(t, "daftpunk")
	big := strings.Repeat("x", 8<<10)
	h.runner.print(id, big)
	h.runner.printErr(id, big)
	h.runner.end(id, 0, "")
	var both bytes.Buffer
	if code := Run([]string{"task", "output", id}, strings.NewReader(""), &both, &both, at(h.root)); code != 0 || both.Len() != 16<<10 {
		t.Fatalf("exit %d, %d bytes", code, both.Len())
	}
}

// The two copies write through one lock whatever the destinations are: a
// stdout that is a MultiWriter over the buffer that stderr is shares it.
func TestTwoStreamsToAWriterThatIncludesTheOtherDoNotRace(t *testing.T) {
	h := newTaskHost(t)
	id := h.task(t, "daftpunk")
	big := strings.Repeat("x", 8<<10)
	h.runner.print(id, big)
	h.runner.printErr(id, big)
	h.runner.end(id, 0, "")
	var shared, other bytes.Buffer
	if code := Run([]string{"task", "output", id}, strings.NewReader(""), io.MultiWriter(&shared, &other), &shared, at(h.root)); code != 0 || shared.Len() != 16<<10 || other.Len() != 8<<10 {
		t.Fatalf("exit %d, %d bytes shared, %d bytes other", code, shared.Len(), other.Len())
	}
}

// A line of the command follows the bytes of the log as they are, as a shell
// gives it for any two programs.
func TestALineOfTheCommandFollowsALogWithNoFinalNewlineDirectly(t *testing.T) {
	h := newTaskHost(t)
	h.runner.limit = 4
	h.runner.plan["localhost/open:dev"] = memPlan{out: "abcdef", err: "log", exit: exitCode(0)}
	h.image(t, "daftpunk", "open")
	id := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "daftpunk", "open"))
	code, out, errb := h.sealab("task", "output", id)
	if code != 1 || out != "abcd" || errb != "log"+cutLine(id, 6, 4) {
		t.Errorf("task output: exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// A line of the command follows a log that ends its last line.
func TestTheCutLineFollowsTheLogOfTheTask(t *testing.T) {
	h := newTaskHost(t)
	h.runner.limit = 4
	h.runner.plan["localhost/open:dev"] = memPlan{out: "abcdef", err: "log\n", exit: exitCode(0)}
	h.image(t, "daftpunk", "open")
	id := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "daftpunk", "open"))
	code, out, errb := h.sealab("task", "output", id)
	if code != 1 || out != "abcd" || errb != "log\n"+cutLine(id, 6, 4) {
		t.Errorf("task output: exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// A failure of the last Show, after the copy, is the command's error, and the
// copied bytes stay.
func TestTaskOutputReturnsTheErrorOfTheFinalShowAfterACopy(t *testing.T) {
	h := newTaskHost(t)
	h.runner.plan["localhost/hello:dev"] = memPlan{out: "hello\n", exit: exitCode(0)}
	id := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "daftpunk", "hello"))
	h.runner.afterOutput = func() {
		h.runner.mu.Lock()
		defer h.runner.mu.Unlock()
		h.runner.getErr = service.Errorf(service.Unavailable, "the Runner cannot be reached")
	}
	code, out, errb := h.sealab("task", "output", id)
	if code == 0 || out != "hello\n" || !strings.Contains(errb, "cannot be reached") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// With --json, a failed last Show after bytes on both streams is a JSON error
// on standard output after the task's bytes, and the log stays on standard error.
func TestTaskOutputJSONReturnsTheErrorOfTheFinalShowAfterBothStreams(t *testing.T) {
	h := newTaskHost(t)
	h.runner.plan["localhost/hello:dev"] = memPlan{out: "hello\n", err: "log\n", exit: exitCode(0)}
	id := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "daftpunk", "hello"))
	h.runner.afterOutput = func() {
		h.runner.mu.Lock()
		defer h.runner.mu.Unlock()
		h.runner.getErr = service.Errorf(service.Unavailable, "the Runner cannot be reached")
	}
	code, out, errb := h.sealab("task", "output", "--json", id)
	if code == 0 || !strings.HasPrefix(out, "hello\n{") || !strings.Contains(out, `"code":"unavailable"`) || errb != "log\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// task show gives the counts of standard output and none of standard error.
func TestTaskShowGivesTheCountsOfStandardOutputAlone(t *testing.T) {
	h := newTaskHost(t)
	h.runner.limit = 4
	h.runner.plan["localhost/both:dev"] = memPlan{out: "012345", err: "012345678", exit: exitCode(0)}
	h.image(t, "daftpunk", "both")
	id := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "daftpunk", "both"))
	out := h.must(t, "task", "show", id)
	if !strings.Contains(out, "stdout  4 bytes, 2 dropped") || strings.Contains(out, "stderr") {
		t.Errorf("task show gives:\n%s", out)
	}
}

// A plain read that breaks after bytes of one stream says which stream broke,
// and the other stream arrives whole.
func TestAPlainReadThatBreaksAfterBytesNamesItsStream(t *testing.T) {
	for _, c := range []struct{ shorten, what string }{
		{"stderr", "standard error"},
		{"stdout", "standard output"},
	} {
		h := newTaskHost(t)
		id := h.task(t, "daftpunk")
		h.runner.print(id, "result\n")
		h.runner.printErr(id, "log\n")
		h.runner.end(id, 0, "")
		h.runner.shorten = c.shorten
		var out, errb bytes.Buffer
		code := Run([]string{"task", "output", id}, strings.NewReader(""), &out, &errb, at(h.root))
		want := "the read of " + c.what + " for task " + id + " was cut after "
		if code != 1 || !strings.Contains(errb.String(), want) {
			t.Errorf("%s: exit %d, stderr %q; want it to hold %q", c.shorten, code, errb.String(), want)
		}
	}
}

// cutWriter takes n bytes of a write and then fails it.
type cutWriter struct {
	n   int
	err error
}

func (c cutWriter) Write(b []byte) (int, error) { return min(c.n, len(b)), c.err }

// A message that follows a cut of a plain read names the task as the caller
// gave it, a label and its realm: a failed write after some bytes, an interrupt,
// and a stream that breaks after some bytes.
func TestAPlainReadThatEndsAfterBytesNamesTheTaskInItsRealm(t *testing.T) {
	h := newTaskHost(t)
	id := h.task(t, "daftpunk", "--label", "build")
	h.runner.print(id, "result\n")
	h.runner.end(id, 0, "")
	var errb bytes.Buffer
	code := Run([]string{"task", "output", "--realm", "daftpunk", "build"}, strings.NewReader(""), cutWriter{2, syscall.ENOSPC}, &errb, at(h.root))
	want := "sealab: internal: standard output failed after 2 bytes of the output of task build in realm daftpunk: no space left on device\n"
	if code != 1 || errb.String() != want {
		t.Errorf("write: exit %d, stderr %q; want %q", code, errb.String(), want)
	}
}

// A plain read whose stream is cut names the task and its realm.
func TestAPlainReadThatIsCutNamesTheTaskInItsRealm(t *testing.T) {
	h := newTaskHost(t)
	id := h.task(t, "daftpunk", "--label", "build")
	h.runner.print(id, "result\n")
	h.runner.end(id, 0, "")
	// The handler of an output request reads shorten, and Run can return
	// before the handler ends. Set shorten before the first such request.
	h.runner.shorten = "stdout"
	var out, errb bytes.Buffer
	code := Run([]string{"task", "output", "--realm", "daftpunk", "build"}, strings.NewReader(""), &out, &errb, at(h.root))
	if want := "the read of standard output for task build in realm daftpunk was cut after "; code != 1 || !strings.Contains(errb.String(), want) {
		t.Errorf("cut: exit %d, stderr %q; want it to hold %q", code, errb.String(), want)
	}
}

// An interrupt of a plain read that waits for the Runner names the task and
// its realm.
func TestAnInterruptOfAPlainReadNamesTheTaskInItsRealm(t *testing.T) {
	h := newTaskHost(t)
	h.task(t, "daftpunk", "--label", "build")
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	h.runner.afterOutput = func() { <-release }
	keep := make(chan os.Signal, 1)
	signal.Notify(keep, syscall.SIGINT)
	defer signal.Stop(keep)
	f := h.background("task", "output", "--realm", "daftpunk", "build")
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
	want := "sealab: canceled: interrupted; the output of task build in realm daftpunk is cut\n"
	if code != 130 || f.errb.String() != want {
		t.Errorf("exit %d, stderr %q, want %q", code, f.errb.String(), want)
	}
}
