package runner_test

import (
	"context"
	"fmt"
	"log/slog"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// rebindHost is a real Linker over a real Runner, as in
// TestCoreATaskLivesOnceThroughTheLinkerOverTheRunner, with the two
// stand-ins of newStandIns. Each test of a change of a realm calls
// /sys/realm/Bind on the root's socket.
type rebindHost struct {
	root         *client
	held, unheld *standIn
}

func newRebindHost(t *testing.T, opts ...func(*linker.Config)) *rebindHost {
	t.Helper()
	realms := shortDir(t)
	// podman gives the secrets of a task to the user of its image, so the
	// user of the test cannot remove them.
	t.Cleanup(func() { exec.Command("podman", "unshare", "rm", "-rf", realms).Run() })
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
	held, unheld, standIns := newStandIns(t)
	h := &rebindHost{held: held, unheld: unheld}
	cfg := linker.Config{
		Telemetry: standIns,
		Read:      linker.Upstream(runnerSocket),
		Runner:    linker.NewRunnerClient(runnerSocket, log),
		RealmDir:  realms,
		SocketDir: sockets,
		StateDir:  filepath.Join(t.TempDir(), "state"),
		Log:       log,
	}
	for _, o := range opts {
		o(&cfg)
	}
	l, err := linker.New(cfg)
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
	h.root.call(t, "Bind of the root", "/sys/realm/Bind", fmt.Sprintf(`{"images":{"base":%q}}`, baseImage), &struct{}{})
	return h
}

// run runs argv as a task of realm, waits for its end and returns its output.
func (h *rebindHost) run(t *testing.T, step, realm string, argv ...string) string {
	t.Helper()
	body := fmt.Sprintf(`{"realm":%q,"image":"base","args":[%s]}`, realm, quoted(argv))
	var task struct {
		ID string `json:"id"`
	}
	h.root.call(t, step+", Spawn", "/sys/task/Spawn", body, &task)
	if end := h.root.waitEnd(t, step+", Wait", task.ID); end.State != "exited" {
		t.Fatalf("%s: the task ends %+v, and not exited", step, end)
	}
	return h.root.raw(t, step+", Output", "/sys/task/Output", fmt.Sprintf(`{"task":%q}`, task.ID))
}

func quoted(argv []string) string {
	var out []string
	for _, a := range argv {
		out = append(out, fmt.Sprintf("%q", a))
	}
	return strings.Join(out, ",")
}

// A file in a volume that a realm owns is there after a Bind with exact.
func TestAFileInAnOwnedVolumeIsThereAfterABindWithExact(t *testing.T) {
	h := newRebindHost(t)
	const images = `"images":{"base":"base"}`
	h.root.call(t, "New of the owner", "/sys/realm/New", `{"name":"own","bind":["/sys/realm","/sys/task","/sys/volume"],`+images+`,"env":{"A":"1"}}`, &struct{}{})
	h.root.call(t, "New of the volume", "/sys/volume/New", `{"realm":"own","name":"data"}`, &struct{}{})
	h.root.call(t, "New of the realm below", "/sys/realm/New", `{"name":"own/low","volumes":["data:data"],"images":{"base":"base"}}`, &struct{}{})
	h.run(t, "write", "own/low", "sh", "-c", "echo kept > /vol/data/file")
	h.root.call(t, "Bind with exact", "/sys/realm/Bind", `{"realm":"own","exact":true,"bind":["/sys/realm","/sys/task","/sys/volume"],`+images+`}`, &struct{}{})
	if got := h.run(t, "read", "own/low", "cat", "/vol/data/file"); got != "kept\n" {
		t.Fatalf("the file reads %q after the change, want %q", got, "kept\n")
	}
}

// A realm below reaches the new source of a name after the realm above binds
// the name again.
func TestCoreARealmBelowReachesTheNewSourceOfANameAfterABindAgain(t *testing.T) {
	h := newRebindHost(t)
	h.root.call(t, "New of the realm above", "/sys/realm/New", fmt.Sprintf(`{"name":"up","bind":{"/via":%q},"images":{"base":"base"}}`, "/"+heldService), &struct{}{})
	h.root.call(t, "New of the realm below", "/sys/realm/New", `{"name":"up/down","bind":{"/n":"/via"},"images":{"base":"base"}}`, &struct{}{})
	call := []string{"sealab", "service", "call", "/n/Call", "{}"}
	if got := h.run(t, "before", "up/down", call...); !strings.Contains(got, h.held.token) {
		t.Fatalf("the call before the change gives %q, without the token of %s", got, heldService)
	}
	h.root.call(t, "Bind again", "/sys/realm/Bind", fmt.Sprintf(`{"realm":"up","bind":{"/via":%q}}`, "/"+unheldService), &struct{}{})
	if got := h.run(t, "after", "up/down", call...); !strings.Contains(got, h.unheld.token) {
		t.Fatalf("the call after the change gives %q, without the token of %s", got, unheldService)
	}
}
