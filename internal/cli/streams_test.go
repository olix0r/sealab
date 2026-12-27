package cli

import (
	"bytes"
	"strings"
	"syscall"
	"testing"
	"time"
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
