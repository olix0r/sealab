package cli

import (
	"reflect"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
)

// --open runs rex with the task's id and never its label, and prints the id
// of the pane. A task that does not exist opens none.
func TestViewOutputOpenOpensAPaneForTheTask(t *testing.T) {
	withProgram(t)
	h := newTaskHost(t)
	id := h.task(t, "daftpunk", "--label", "lead")
	s := rextest.New(t, "")
	code, out, errb := inRex(h.root, s, "view", "output", "--open", "below", "--realm", "daftpunk", "lead")
	if code != 0 || out != "block:00000000-0000-0000-0000-000000000001\n" || errb != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
	code, out, _ = inRex(h.root, s, "view", "output", "--open", "below", "--json", id)
	if code != 0 || out != `{"pane":"block:00000000-0000-0000-0000-000000000002"}`+"\n" {
		t.Errorf("--json: exit %d, stdout %q", code, out)
	}
	code, _, errb = inRex(h.root, s, "view", "output", "--open", "below", "--realm", "daftpunk", "nothere")
	wcode, _, werrb := h.sealab("task", "show", "--realm", "daftpunk", "nothere")
	if code == 0 || code != wcode || errb != werrb {
		t.Errorf("no task: exit %d, %q; task show: exit %d, %q", code, errb, wcode, werrb)
	}
	call := openedView(h.root, "output "+id, "view", "output", id)
	if got := s.Calls(); !reflect.DeepEqual(got, [][]string{withNear(call, "below", testBlock), withNear(call, "below", testBlock)}) {
		t.Errorf("rex got\n%q\nwant twice\n%q", got, withNear(call, "below", testBlock))
	}
}

// The view has no rows, so --json needs --open, and --last is no option of
// it. With no terminal and no --open it fails.
func TestViewOutputMisuseAndNoTerminal(t *testing.T) {
	h := newTaskHost(t)
	id := h.task(t, "daftpunk")
	for args, want := range map[string]string{
		"view output":                                "TASK",
		"view output --json " + id:                   "--json needs --open",
		"view output --json --last 2 " + id:          "--last",
		"view output --open left " + id:              "--open takes right, below or tab",
		"view output --near " + testBlock + " " + id: "--near needs --open",
	} {
		code, out, errb := h.sealab(strings.Fields(args)...)
		if code != 2 || !strings.Contains(out+errb, want) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q, want %q", args, code, out, errb, want)
		}
	}
	code, out, errb := h.sealab("view", "output", id)
	if code != 1 || out != "" || !strings.HasPrefix(errb, "sealab: unavailable: sealab view output needs a terminal") {
		t.Errorf("no terminal: exit %d, stdout %q, stderr %q", code, out, errb)
	}
}
