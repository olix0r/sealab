package runner_test

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/service"
)

// rebindHost is a real Linker over a real Runner, as in
// TestATaskLivesOnceThroughTheLinkerOverTheRunner, with two stand-ins of
// services of the host. Each test of a change of a realm calls
// sealab.realm/Bind over HTTP: the image's sealab is not this build.
type rebindHost struct {
	root         *client
	held, unheld *standIn
}

func newRebindHost(t *testing.T) *rebindHost {
	t.Helper()
	realms := shortDir(t)
	sockets := shortDir(t)
	runnerSocket := filepath.Join(sockets, "runner.sock")
	rootSocket := filepath.Join(sockets, "root.sock")
	var logs syncBuffer
	runner.NewTestHost(t, baseImage, runnerSocket, realms, t.TempDir(), &logs)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the log of the Linker and of the Runner:\n%s", logs.String())
		}
	})
	log := slog.New(slog.NewTextHandler(&logs, nil))
	services := shortDir(t)
	h := &rebindHost{held: newStandIn(t, services, heldService), unheld: newStandIn(t, services, unheldService)}
	dir, err := host.OpenDir(services)
	if err != nil {
		t.Fatal(err)
	}
	l, err := linker.New(linker.Config{
		Services: linker.HostDir(dir, log),
		Read:     linker.Upstream(runnerSocket),
		Runner:   linker.NewRunnerClient(runnerSocket, log),
		RealmDir: realms,
		StateDir: filepath.Join(t.TempDir(), "state"),
		Log:      log,
	})
	if err != nil {
		t.Fatal(err)
	}
	serve(t, "the root realm", func(ctx context.Context) error {
		return service.ServeUnixWith(ctx, rootSocket, linker.NewServer(l.Root(), nil), l.Listener)
	}, rootSocket)
	// The Linker closes before the servers stop: its watch holds a Wait of
	// the Runner.
	t.Cleanup(func() { l.Close() })
	h.root = newClient(rootSocket)
	h.root.call(t, "Bind of the root", "/sealab.realm/Bind", fmt.Sprintf(`{"images":{"base":%q}}`, baseImage), &struct{}{})
	return h
}

// run runs argv as a task of realm, waits for its end and returns its output.
func (h *rebindHost) run(t *testing.T, step, realm string, argv ...string) string {
	t.Helper()
	body := fmt.Sprintf(`{"realm":%q,"image":"base","args":[%s]}`, realm, quoted(argv))
	var task struct {
		ID string `json:"id"`
	}
	h.root.call(t, step+", Spawn", "/sealab.task/Spawn", body, &task)
	if end := h.root.waitEnd(t, step+", Wait", task.ID); end.State != "exited" {
		t.Fatalf("%s: the task ends %+v, and not exited", step, end)
	}
	return h.root.raw(t, step+", Output", "/sealab.task/Output", fmt.Sprintf(`{"task":%q}`, task.ID))
}

func quoted(argv []string) string {
	var out []string
	for _, a := range argv {
		out = append(out, fmt.Sprintf("%q", a))
	}
	return strings.Join(out, ",")
}

// A task of a realm reads in its own cpu.max the bound that a Bind set after
// the realm was made.
func TestABindChangesTheCPUBoundThatATaskReads(t *testing.T) {
	h := newRebindHost(t)
	h.root.call(t, "New", "/sealab.realm/New", `{"name":"cpu","cpu_max":1000,"images":{"base":"base"}}`, &struct{}{})
	if got := strings.Fields(h.run(t, "before", "cpu", "cat", "/sys/fs/cgroup/cpu.max")); len(got) != 2 || got[0] != "100000" {
		t.Fatalf("a task before the change reads the cpu.max %q, want 100000 of 100000", got)
	}
	h.root.call(t, "Bind", "/sealab.realm/Bind", `{"realm":"cpu","cpu_max":500}`, &struct{}{})
	if got := strings.Fields(h.run(t, "after", "cpu", "cat", "/sys/fs/cgroup/cpu.max")); len(got) != 2 || got[0] != "50000" {
		t.Fatalf("a task after the change reads the cpu.max %q, want 50000 of 100000", got)
	}
}

// A file in a volume that a realm owns is there after a Bind with exact.
func TestAFileInAnOwnedVolumeIsThereAfterABindWithExact(t *testing.T) {
	h := newRebindHost(t)
	const images = `"images":{"base":"base"}`
	h.root.call(t, "New of the owner", "/sealab.realm/New", `{"name":"own","bind":["sealab.realm","sealab.task","sealab.volume"],`+images+`,"env":{"A":"1"}}`, &struct{}{})
	h.root.call(t, "New of the volume", "/sealab.volume/New", `{"realm":"own","name":"data"}`, &struct{}{})
	h.root.call(t, "New of the realm below", "/sealab.realm/New", `{"name":"own/low","volumes":["data:data"],"images":{"base":"base"}}`, &struct{}{})
	h.run(t, "write", "own/low", "sh", "-c", "echo kept > /vol/data/file")
	h.root.call(t, "Bind with exact", "/sealab.realm/Bind", `{"realm":"own","exact":true,"bind":["sealab.realm","sealab.task","sealab.volume"],`+images+`}`, &struct{}{})
	if got := h.run(t, "read", "own/low", "cat", "/vol/data/file"); got != "kept\n" {
		t.Fatalf("the file reads %q after the change, want %q", got, "kept\n")
	}
}

// A realm below reaches the new source of a name after the realm above binds
// the name again.
func TestARealmBelowReachesTheNewSourceOfANameAfterABindAgain(t *testing.T) {
	h := newRebindHost(t)
	h.root.call(t, "New of the realm above", "/sealab.realm/New", fmt.Sprintf(`{"name":"up","bind":{"via":%q},"images":{"base":"base"}}`, heldService), &struct{}{})
	h.root.call(t, "New of the realm below", "/sealab.realm/New", `{"name":"up/down","bind":{"n":"via"},"images":{"base":"base"}}`, &struct{}{})
	call := []string{"curl", "-sS", "--unix-socket", "/run/sealab/sealab.sock", "-d", "{}", "http://sealab/n/Call"}
	if got := h.run(t, "before", "up/down", call...); !strings.Contains(got, h.held.token) {
		t.Fatalf("the call before the change gives %q, without the token of %s", got, heldService)
	}
	h.root.call(t, "Bind again", "/sealab.realm/Bind", fmt.Sprintf(`{"realm":"up","bind":{"via":%q}}`, unheldService), &struct{}{})
	if got := h.run(t, "after", "up/down", call...); !strings.Contains(got, h.unheld.token) {
		t.Fatalf("the call after the change gives %q, without the token of %s", got, unheldService)
	}
}
