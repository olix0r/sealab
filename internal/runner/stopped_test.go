package runner

import (
	"os/exec"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
)

// A realm with no task whose slice an operator stopped by hand, with a task
// in it that failed, keeps its slice loaded and inactive: the failed unit
// holds it. The Runner lists the realm as open, and a start below it, of a
// task or of a realm, brings its slice back, with the limits that it was
// made with: systemd starts a slice above a slice that starts, and keeps the
// limits of a slice while it is loaded. A Make below stands for a Start here:
// both pass the same admission, and a Make needs no container.
//
// A Make returns once systemd has queued the start jobs, so the slice of top
// can still be inactive then, with its start job: see realm.live. An inactive
// slice with no job is one that the start left down.
func TestARealmWhoseSliceWasStoppedByHandTakesAStartAgain(t *testing.T) {
	m := testManager(t)
	if _, err := exec.LookPath("systemctl"); err != nil {
		t.Skip("no systemctl")
	}
	n := hostNames(t, m)
	ctx := testContext(t)
	r := &Runner{Manager: m, names: n, Realms: t.TempDir(), Podman: "/usr/bin/podman", Output: t.TempDir()}
	h := service.Handler(r.Services()...)
	call(t, h, "/sealab.runner.Write/Make", `{"id":"top","memory_max":1073741824,"processes_max":100}`, &struct{}{})
	task := rootStem(t, n, "top", "t1")
	if err := m.StartSlice(ctx, task+sliceSuffix, Slice{Description: description(nil)}); err != nil {
		t.Fatal(err)
	}
	if err := m.Start(ctx, task+serviceSuffix, task+sliceSuffix, description(nil), Command{Argv: []string{"/usr/bin/false"}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ctx, m, task+serviceSuffix, "failed")
	if out, err := exec.Command("systemctl", "--user", "stop", n.realmsSlice()).CombinedOutput(); err != nil {
		t.Fatalf("systemctl stop: %v: %s", err, out)
	}
	top := rootStem(t, n, "top") + sliceSuffix
	if u, ok := find(t, ctx, m, top); !ok || u.Active != "inactive" {
		t.Fatalf("the slice of top after the stop: %+v, listed %v", u, ok)
	}
	var got Task
	call(t, h, "/sealab.runner.Read/Get", `{"id":"top"}`, &got)
	if got.State != StateOpen {
		t.Fatalf("top is %s after the stop", got.State)
	}

	callAs(t, h, "/top", "/sealab.runner.Write/Make", `{"id":"low"}`, &struct{}{})
	u, ok := find(t, ctx, m, top)
	t.Logf("the slice of top as the start below it returns: active %q, job %q, listed %v", u.Active, u.Job, ok)
	if !ok || u.Active != "active" && u.Job != "start" {
		t.Fatalf("the start below it leaves the slice of top down: %+v, listed %v", u, ok)
	}
	waitFor(t, ctx, m, top, "active")
	out, err := exec.Command("systemctl", "--user", "show", "-p", "MemoryMax", "-p", "TasksMax", top).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "MemoryMax=1073741824") || !strings.Contains(string(out), "TasksMax=100") {
		t.Fatalf("the slice of top has lost its limits: %v: %s", err, out)
	}
	// The failed task stays, readable.
	call(t, h, "/sealab.runner.Read/Get", `{"id":"t1"}`, &got)
	if got.State != StateFailed {
		t.Fatalf("the failed task is %s", got.State)
	}
}
