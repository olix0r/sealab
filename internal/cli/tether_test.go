package cli

import (
	"strings"
	"testing"
)

// "task output --tether" prints the facts of the task's tethers and nothing that
// the task printed.
func TestTaskOutputOfTheTethersPrintsTheFactsAlone(t *testing.T) {
	h := newTaskHost(t)
	id := h.task(t, "daftpunk")
	h.runner.print(id, "kept\n")
	h.runner.printErr(id, "log\n")
	h.runner.say(id, "open a\n")
	code, out, errb := h.sealab("task", "output", "--tether", id)
	if code != 0 || out != "open a\n" || errb != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
	code, out, errb = h.sealab("task", "output", id)
	if code != 0 || out != "kept\n" || errb != "log\n" {
		t.Errorf("without --tether: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	if code, _, errb := h.sealab("task", "output", "--tether", "nobody"); code == 0 || !strings.Contains(errb, "not_found") {
		t.Errorf("of no task: exit %d, stderr %q", code, errb)
	}
}

// A follow of the facts that is cut asks again with no from, and says that the
// end of the facts comes again.
func TestAFollowOfTheFactsThatIsCutSaysSo(t *testing.T) {
	quick(t)
	h := newTaskHost(t)
	id := h.task(t, "daftpunk")
	h.runner.say(id, "open a\n")
	h.runner.mu.Lock()
	h.runner.errCuts = []memCut{{at: 7}}
	h.runner.mu.Unlock()
	f := h.background("task", "output", "--tether", "--follow", id)
	waitUntilCLI(t, func() bool { return strings.Count(f.out.String(), "open a\n") == 2 })
	h.runner.end(id, 0, "")
	if code := <-f.done; code != 0 || f.out.String() != "open a\nopen a\n" || !strings.Contains(f.errb.String(), "the follow of the facts of the tethers was cut, and the end of the facts comes again") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, f.out.String(), f.errb.String())
	}
}
