package cli

import (
	"strings"
	"testing"
	"time"
)

// When "sealab task run" returns with the status of its task, the Linker holds
// the end: a change of the realm that waits for no running task is taken at
// once, and the realm shows no task that runs. The status comes from the
// task's tether, ahead of the Runner's event of the end, so the command asks
// Wait before it returns.
func TestARunThatReturnedHasEndedForTheLinker(t *testing.T) {
	h := newTestHost(t)
	h.runner.plan["localhost/echo:dev"] = memPlan{out: "done\n", exit: exitCode(0)}
	h.must(t, "realm", "bind", "--image", "echo=localhost/echo:dev")
	h.must(t, "realm", "new", "n", "--image", "echo")
	h.runner.mu.Lock()
	h.runner.lag = 300 * time.Millisecond
	h.runner.mu.Unlock()
	for i := range 3 {
		if code, out, errb := h.sealab("task", "run", "--realm", "n", "echo"); code != 0 {
			t.Fatalf("run %d: exit %d, stdout %q, stderr %q", i, code, out, errb)
		}
		if code, _, errb := h.sealab("realm", "bind", "n", "--env", "A=b"); code != 0 {
			t.Fatalf("run %d: a change of the realm right after the run: exit %d: %s", i, code, errb)
		}
		if out := h.must(t, "realm", "show", "n"); strings.Contains(out, "1 running") {
			t.Fatalf("run %d: the realm shows a task that runs:\n%s", i, out)
		}
	}
}
