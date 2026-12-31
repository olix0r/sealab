package cli

import (
	"strings"
	"testing"
)

// lastSandbox says whether the last start of the Runner is under sandbox.
func (h *testHost) lastSandbox() bool {
	return h.runner.starts[len(h.runner.starts)-1].Sandbox
}

// realm new and realm bind send sandbox with --sandbox, realm show says that
// the realm is under it, also for a realm below and from a task in it, and a
// task of the realm starts under it. An exact bind without --sandbox clears it.
func TestSandboxMapsToTheMemberAndShowSaysIt(t *testing.T) {
	h := newTestHost(t)
	out := h.must(t, "realm", "new", "team", "--sandbox", "--bind", "/sys/service", "--bind", "/sealab.realm", "--image", "runs", "--json")
	if !strings.Contains(out, `"sandbox":true`) {
		t.Errorf("realm new --sandbox answers %s", out)
	}
	const line = `sandbox the tasks run under gVisor's runsc`
	wantLines(t, "realm show team", h.must(t, "realm", "show", "team"), line)
	h.must(t, "realm", "new", "team/below", "--image", "runs")
	wantLines(t, "realm show team/below", h.must(t, "realm", "show", "team/below"), line)
	if out := h.must(t, "realm", "list", "--json"); strings.Count(out, `"sandbox":true`) != 2 {
		t.Errorf("realm list --json says %s, want sandbox of two realms", out)
	}
	id := h.task(t, "team")
	if !h.lastSandbox() {
		t.Error("a task of the realm starts without sandbox")
	}
	code, out, errb := h.in(id, "realm", "show")
	if code != 0 {
		t.Fatalf("realm show in the task: exit %d, %s", code, errb)
	}
	wantLines(t, "realm show in the task", out, line)
	if code, out, errb = h.in(id, "realm", "show", "--json"); code != 0 || !strings.Contains(out, `"sandbox":true`) {
		t.Errorf("realm show --json in the task: exit %d, %s%s", code, out, errb)
	}
	h.must(t, "task", "stop", id)

	h.must(t, "realm", "new", "plain", "--image", "runs")
	if out := h.must(t, "realm", "show", "plain"); strings.Contains(out, "sandbox") {
		t.Errorf("realm show of a realm that is not under sandbox says %s", out)
	}
	wantLines(t, "realm bind --sandbox", h.must(t, "realm", "bind", "plain", "--sandbox"), line)
	if out := h.must(t, "realm", "bind", "plain", "--exact", "--image", "runs"); strings.Contains(out, "sandbox") {
		t.Errorf("an exact bind without --sandbox leaves %s", out)
	}
}

// task run --sandbox starts that one task under sandbox in a realm that is
// not under it, and the next task without it.
func TestTaskRunSandboxStartsThatTaskUnderSandbox(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "plain", "--image", "runs")
	h.task(t, "plain", "--sandbox")
	if !h.lastSandbox() {
		t.Error("task run --sandbox starts without sandbox")
	}
	h.task(t, "plain")
	if h.lastSandbox() {
		t.Error("task run without --sandbox starts under it")
	}
}

// On a host whose Runner has no runsc, --sandbox is refused, with the place
// of the install.
func TestSandboxIsRefusedOnAHostWithNoRunsc(t *testing.T) {
	h := newTestHost(t)
	h.runner.noRunsc = true
	h.must(t, "realm", "new", "plain", "--image", "runs")
	for _, args := range [][]string{
		{"realm", "new", "s", "--sandbox"},
		{"realm", "bind", "plain", "--sandbox"},
		{"task", "run", "--detach", "--realm", "plain", "--sandbox", "runs"},
	} {
		code, out, errb := h.sealab(args...)
		if code == 0 || !strings.Contains(errb, "unavailable: the Runner was started without the path of runsc") || !strings.Contains(errb, "docs/reference/install.md") {
			t.Errorf("%q: exit %d, %s%s", args, code, out, errb)
		}
	}
}

// The text form has the member sandbox: apply makes the realm with it,
// --print writes it, --check reports it, and a text that leaves it out clears
// it.
func TestApplyStatesSandboxAsAMember(t *testing.T) {
	t.Parallel()
	h, id := emptyBlog(t)
	w := front(t, h, id, "")
	text := func(members string) string {
		return `{` + protocolOf + `,"realms":{"search":{` + members + `}}}`
	}
	const line = `sandbox the tasks run under gVisor's runsc`
	w.wantApply(t, "the first apply", text(`"sandbox":true`), 0, "realm search: made\n")
	wantLines(t, "realm show", h.must(t, "realm", "show", "blog/search"), line)
	socket := readOnly(t, h, id, nil)
	if code, out, errb := applyAt(socket, "", "--print"); code != 0 || !strings.Contains(out, `"sandbox": true`) {
		t.Errorf("--print: exit %d, stderr %q, stdout %s", code, errb, out)
	}
	const want = "sandbox search: not stated: text -, realm true\n"
	if code, out, errb := applyAt(socket, text(``), "--check", "-"); code != 3 || out != want {
		t.Errorf("--check: exit %d, stderr %q, stdout %q", code, errb, out)
	}
	w.wantApply(t, "a text without it", text(``), 0, "realm search: changed\n")
	if out := h.must(t, "realm", "show", "blog/search"); strings.Contains(out, "sandbox") {
		t.Errorf("after a text without it, realm show says %s", out)
	}
	for _, bad := range []string{`"sandbox":"yes"`, `"sandbox":1`} {
		if code, _, errb := applyAt(socket, text(bad), "--check", "-"); code == 0 || !strings.Contains(errb, "sandbox") {
			t.Errorf("--check of %s: exit %d, stderr %q", bad, code, errb)
		}
	}
}

// In a realm that is under sandbox, apply compares the member of a text with
// the own member of a realm below, not with what the realm is under: --check
// reports a difference in sandbox alone, a Bind removes it, and --print writes
// the own member. The nearest test, TestApplyStatesSandboxAsAMember, has no
// realm above that is under sandbox.
func TestApplyInARealmUnderSandboxComparesTheOwnMember(t *testing.T) {
	t.Parallel()
	h, id := emptyBlog(t)
	w := front(t, h, id, "")
	text := func(members string) string {
		return `{` + protocolOf + `,"realms":{"search":{` + members + `}}}`
	}
	w.wantApply(t, "the first apply", text(``), 0, "realm search: made\n")
	h.must(t, "task", "stop", id)
	h.must(t, "realm", "bind", "blog", "--sandbox")
	id = h.task(t, "blog")
	w = front(t, h, id, "")
	socket := readOnly(t, h, id, nil)
	check := func(members, want string) {
		t.Helper()
		status := differsStatus
		if want == "" {
			status = 0
		}
		if code, out, errb := applyAt(socket, text(members), "--check", "-"); code != status || out != want {
			t.Errorf("--check of {%s}: exit %d, stderr %q, stdout %q, want %q", members, code, errb, out, want)
		}
	}
	printed := func(want bool) {
		t.Helper()
		if code, out, errb := applyAt(socket, "", "--print"); code != 0 || strings.Contains(out, `"sandbox": true`) != want {
			t.Errorf("--print: exit %d, stderr %q, stdout %s, want the member: %t", code, errb, out, want)
		}
	}
	check(``, "")
	printed(false)
	check(`"sandbox":true`, "sandbox search: missing: text true, realm -\n")
	w.wantApply(t, "a text with the member", text(`"sandbox":true`), 0, "realm search: changed\n")
	check(`"sandbox":true`, "")
	printed(true)
	check(``, "sandbox search: not stated: text -, realm true\n")
	w.wantApply(t, "a text without the member", text(``), 0, "realm search: changed\n")
	check(``, "")
	printed(false)
}

// The topic task of the guide names what differs for a task under sandbox,
// and the line of realm show that says so, which printRealm writes. The core
// has no room for it: TestTheGuideKeepsItsSizes.
func TestTheGuideSaysWhatDiffersUnderSandbox(t *testing.T) {
	topic, _ := guideTopic("task")
	topic = strings.Join(strings.Fields(topic), " ")
	for _, s := range []string{
		"the line sandbox",
		"a file lock does not cross between two tasks",
		"/dev/kvm and each device are absent",
		"cannot send a descriptor",
		"4.19.0-gvisor",
		"with a tether the network stack is the host's",
	} {
		if !strings.Contains(topic, s) {
			t.Errorf("the topic task of the guide does not say %q", s)
		}
	}
	var b strings.Builder
	if err := printRealm(&b, &realmOut{Name: "a", Sandbox: true}, false, nil); err != nil || !strings.Contains(b.String(), "\nsandbox the tasks run under gVisor's runsc\n") {
		t.Errorf("realm show prints %q, %v", b.String(), err)
	}
}

// In a realm that is under sandbox, apply gives the member of the text to each
// realm that it makes or changes, also with an exact Bind, so the realm is
// still under sandbox when the realm above is not. The nearest test,
// TestApplyInARealmUnderSandboxStatesNoMemberBelow, reads no member of a
// realm below after the realm above has left sandbox.
func TestApplyInARealmUnderSandboxGivesTheMemberOfTheText(t *testing.T) {
	t.Parallel()
	h, id := emptyBlog(t)
	h.must(t, "task", "stop", id)
	h.must(t, "realm", "bind", "blog", "--sandbox")
	id = h.task(t, "blog")
	w := front(t, h, id, "")
	text := func(search, changed string) string {
		return `{` + protocolOf + `,"realms":{"changed":{` + changed + `},"search":{` + search + `}}}`
	}
	w.wantApply(t, "the first apply", text(`"sandbox":true`, ``), 0, "realm changed: made\nrealm search: made\n")
	w.again(t, text(`"sandbox":true`, ``))
	// A Bind for another member gives the member of the text too.
	w.wantApply(t, "a text that changes a realm", text(`"sandbox":true`, `"sandbox":true,"workdir":"/tmp"`), 0, "realm changed: changed\n")
	// An exact Bind keeps the member that the text states.
	h.must(t, "realm", "bind", "blog/search", "--workdir", "/tmp")
	w.wantApply(t, "a text that takes a member away", text(`"sandbox":true`, `"sandbox":true,"workdir":"/tmp"`), 0, "realm search: changed\n")

	h.must(t, "task", "stop", id)
	h.must(t, "realm", "bind", "blog", "--exact", "--bind", "/sealab.realm", "--bind", "/sys/service", "--bind", "/sealab.task", "--bind", "/sealab.volume", "--bind", "/posts.read=/team.posts",
		"--bind", "/sealab.telemetry.write", "--image", "base", "--image", "runs")
	if out := h.must(t, "realm", "show", "blog"); strings.Contains(out, "sandbox") {
		t.Fatalf("after the exact bind, realm show of the realm above says %s", out)
	}
	for _, realm := range []string{"blog/search", "blog/changed"} {
		wantLines(t, "realm show "+realm, h.must(t, "realm", "show", realm), `sandbox the tasks run under gVisor's runsc`)
	}
}
