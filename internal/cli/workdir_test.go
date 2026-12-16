package cli

import "testing"

// A maker gives a realm its working directory with --workdir PATH at new and
// at bind. realm show prints it, and each task of the realm starts in it,
// unless the task gives its own with --workdir.
func TestARealmsWorkingDirectoryIsGivenWithWorkdirAndShown(t *testing.T) {
	h := newTestHost(t)
	out := h.must(t, "realm", "new", "dev", "--workdir", "/vol/src/ws", "--image", "runs=localhost/runs:dev")
	wantLines(t, "realm new", out, `^workdir +/vol/src/ws$`)
	started := func() string {
		h.runner.mu.Lock()
		defer h.runner.mu.Unlock()
		return h.runner.starts[len(h.runner.starts)-1].Workdir
	}
	first := h.task(t, "dev")
	if got := started(); got != "/vol/src/ws" {
		t.Errorf("a task of the realm starts in %q", got)
	}
	second := h.task(t, "dev", "--workdir", "/vol/src/other")
	if got := started(); got != "/vol/src/other" {
		t.Errorf("a task with its own --workdir starts in %q", got)
	}
	wantLines(t, "realm show", h.must(t, "realm", "show", "dev"), `^workdir +/vol/src/ws$`)
	wantLines(t, "realm show of an odd path", h.must(t, "realm", "new", "odd", "--workdir", "/a b/\x1b[2J"), `^workdir +"/a b/\\x1b\[2J"$`)
	for _, id := range []string{first, second} {
		h.runner.end(id, 0, "")
		h.must(t, "task", "wait", id)
	}
	wantLines(t, "realm bind", h.must(t, "realm", "bind", "dev", "--workdir", "/vol/src/bound"), `^workdir +/vol/src/bound$`)
	h.task(t, "dev")
	if got := started(); got != "/vol/src/bound" {
		t.Errorf("a task of the realm after a bind starts in %q", got)
	}
	code, out, errb := h.sealab("realm", "bind", "dev", "--workdir", "ws")
	wantRefusal(t, "a relative path at bind", code, out, errb, 1,
		`invalid_argument: "ws" is no working directory: an absolute, clean path of at most 1024 bytes, not below /tmp, /var/tmp, /run or /dev`, "")
	code, out, errb = h.sealab("realm", "new", "x", "--workdir", "ws")
	wantRefusal(t, "a relative path", code, out, errb, 1,
		`invalid_argument: "ws" is no working directory: an absolute, clean path of at most 1024 bytes, not below /tmp, /var/tmp, /run or /dev`, "")
	code, out, errb = h.sealab("task", "run", "--detach", "--realm", "dev", "--workdir", "/tmp/ws", "runs")
	wantRefusal(t, "a path below /tmp", code, out, errb, 1,
		`invalid_argument: "/tmp/ws" is no working directory: an absolute, clean path of at most 1024 bytes, not below /tmp, /var/tmp, /run or /dev`, "")
}
