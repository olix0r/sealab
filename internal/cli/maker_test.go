package cli

import (
	"strings"
	"testing"
)

// What a realm holds decides what a task inside it may do, and nothing of
// what its maker may do to the tasks in it. Each verb of task, and
// each verb of realm, acts on a realm that holds no name, or on a task in it:
// from the host, which made the realm, and from a task that made the realm.

// makerActsOnABareRealm runs each verb of task on tasks in the realm bare
// below top, which holds no name, with sealab as the maker. It ends one task
// that printed a refusal and runs one that the maker stops.
func makerActsOnABareRealm(t *testing.T, h *testHost, who string, sealab func(...string) (int, string, string), top string) {
	t.Helper()
	bare := top + "/bare"
	must := func(args ...string) string {
		t.Helper()
		code, out, errb := sealab(args...)
		if code != 0 {
			t.Fatalf("%s: sealab %s: exit %d\nstdout: %s\nstderr: %s", who, quoteArgs(args), code, out, errb)
		}
		return out
	}
	must("realm", "new", bare, "--image", "runs", "--image", "refused")
	ended := strings.TrimSpace(must("task", "run", "--detach", "--realm", bare, "--label", "outer", "refused"))
	runs := strings.TrimSpace(must("task", "run", "--detach", "--realm", bare, "--label", "sleeper", "runs"))
	// The host is above every realm, and reads every task by its id.
	if code, out, errb := h.sealab("task", "output", ended); code != 0 || out != "refused\n" {
		t.Errorf("%s: the host's task output of %s: exit %d, %q, %s", who, ended, code, out, errb)
	}
	if code, out, errb := h.sealab("task", "show", runs); code != 0 || !strings.Contains(out, "state   running") {
		t.Errorf("%s: the host's task show of %s: exit %d, %q, %s", who, runs, code, out, errb)
	}

	if out := must("task", "output", "--realm", bare, ended); out != "refused\n" {
		t.Errorf("%s: task output --realm %s ID: %q", who, bare, out)
	}
	if out := must("task", "output", "--realm", bare, "outer"); out != "refused\n" {
		t.Errorf("%s: task output --realm %s LABEL: %q", who, bare, out)
	}
	if out := must("task", "output", ended); out != "refused\n" {
		t.Errorf("%s: task output ID: %q", who, out)
	}
	wantLines(t, who+": task show", must("task", "show", "--realm", bare, "outer"), `state   failed`, `status  1`)
	if code, out, errb := sealab("task", "wait", "--realm", bare, ended); code != 1 || !strings.HasPrefix(out, "task "+ended+" failed, exit 1") {
		t.Errorf("%s: task wait: exit %d, stdout %q, stderr %q", who, code, out, errb)
	}
	wantLines(t, who+": task list", must("task", "list", "--realm", bare), ended+` +outer +.*failed +1`+` +[0-9hms.-]+ +-`, runs+` +sleeper +.*running +- +[0-9hms.-]+ +-`)
	wantLines(t, who+": realm show", must("realm", "show", bare), `tasks   1 running, 1 ended`, runs+` +sleeper +runs +running +-`)
	if out := must("task", "stop", "--realm", bare, "sleeper"); out != "task sleeper ended\n" {
		t.Errorf("%s: task stop: %q", who, out)
	}
	must("task", "remove", "--realm", bare, "sleeper")
	must("task", "remove", ended)
	wantLines(t, who+": realm list", must("realm", "list"), bare+` +[a-z0-9]{8} +- +0 +0`)
	wantLines(t, who+": realm bind", must("realm", "bind", bare, "--bind", "sealab.task"), `/sealab\.task +sealab\.olix0r\.net/task/v1 +/sealab\.task`)
	must("realm", "remove", bare)
}

func TestTheHostActsOnTheTasksOfARealmThatHoldsNoName(t *testing.T) {
	h := newTestHost(t)
	h.runner.plan["localhost/refused:dev"] = memPlan{out: "refused\n", exit: exitCode(1)}
	h.must(t, "realm", "bind", "--image", "refused=localhost/refused:dev")
	h.must(t, "realm", "new", "proj", "--bind", "sealab.task", "--image", "runs", "--image", "refused")
	makerActsOnABareRealm(t, h, "the host", h.sealab, "proj")
}

// A task that made a realm acts on the tasks in it with what it holds itself.
func TestATaskActsOnTheTasksOfARealmThatItMadeThatHoldsNoName(t *testing.T) {
	h := newTestHost(t)
	h.runner.plan["localhost/refused:dev"] = memPlan{out: "refused\n", exit: exitCode(1)}
	h.must(t, "realm", "bind", "--image", "refused=localhost/refused:dev")
	h.must(t, "realm", "new", "outer", "--bind", "sealab.task", "--bind", "sealab.realm", "--image", "runs", "--image", "refused")
	maker := h.task(t, "outer")
	inside := func(args ...string) (int, string, string) { return h.in(maker, args...) }
	if code, _, errb := inside("realm", "new", "proj", "--bind", "sealab.task", "--image", "runs", "--image", "refused"); code != 0 {
		t.Fatalf("realm new inside: %s", errb)
	}
	makerActsOnABareRealm(t, h, "a task", inside, "proj")
}
