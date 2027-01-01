package runner_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// A tag that moves reaches no task and no daemon's next task, also after a
// restart of the Linker, until the host binds the word again. A start asks
// podman nothing about the image, and a Bind of a missing image is refused.
func TestATaskRunsTheImageThatTheHostBoundThroughTheLinkerAndTheRunner(t *testing.T) {
	realms, sockets := shortDir(t), shortDir(t)
	runnerSocket := filepath.Join(sockets, "runner.sock")
	h := runner.NewFakeHost(t, runnerSocket, realms)
	first, second := strings.Repeat("1", 64), strings.Repeat("2", 64)
	const name = "localhost/dev:dev"
	h.Tag(name, first)
	state := filepath.Join(t.TempDir(), "state")
	// start starts a Linker on state, and returns its root and its end.
	start := func() (*client, func()) {
		t.Helper()
		at := shortDir(t)
		socket := filepath.Join(at, "root.sock")
		log := slog.New(slog.DiscardHandler)
		l, err := linker.New(linker.Config{
			Read: http.NotFoundHandler(), Runner: linker.NewRunnerClient(runnerSocket, log),
			RealmDir: realms, SocketDir: sockets, StateDir: state, Log: log,
		})
		if err != nil {
			t.Fatal(err)
		}
		serve(t, "the root realm", func(ctx context.Context) error {
			return service.ServeUnixWith(ctx, socket, linker.NewServer(l.Root(), nil), l.Listener)
		}, socket)
		return newClient(socket), func() { l.Close() }
	}
	root, end := start()
	bind := func() {
		t.Helper()
		root.call(t, "Bind", "/sealab.realm/Bind", fmt.Sprintf(`{"images":{"dev":%q}}`, name), &struct{}{})
	}
	bind()
	root.call(t, "New", "/sealab.realm/New", `{"name":"a","bind":["/sealab.task"],"images":{"dev":"dev"}}`, &struct{}{})
	root.call(t, "NewDaemon", "/sealab.task/NewDaemon", `{"name":"d","realm":"a","image":"dev","args":["x"]}`, &struct{}{})
	h.ImageQueries()
	// task starts a task of the word and returns what it runs.
	task := func() string {
		t.Helper()
		var out struct {
			ID string `json:"id"`
		}
		root.call(t, "Spawn", "/sealab.task/Spawn", `{"realm":"a","image":"dev","args":["x"]}`, &out)
		if q := h.ImageQueries(); len(q) != 0 {
			t.Errorf("the start asked %q", q)
		}
		return h.Image(t, out.ID)
	}
	// daemon starts the daemon anew and returns what its new task runs.
	last := ""
	daemon := func() string {
		t.Helper()
		var out struct {
			Task  string `json:"task"`
			State string `json:"state"`
		}
		for _, verb := range []string{"StopDaemon", "StartDaemon"} {
			root.call(t, verb, "/sealab.task/"+verb, `{"daemon":"d","realm":"a"}`, &struct{}{})
		}
		// ShowDaemon names the task while its start is in flight, with the
		// state starting. The Runner has started its unit when the state is
		// running.
		for end := time.Now().Add(10 * time.Second); out.State != "running" || out.Task == last; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("the daemon started no task after %q", last)
			}
			out.Task, out.State = "", ""
			root.call(t, "ShowDaemon", "/sealab.task/ShowDaemon", `{"daemon":"d","realm":"a"}`, &out)
		}
		last = out.Task
		return h.Image(t, out.Task)
	}
	want := func(when, id string) {
		t.Helper()
		if got := task(); got != id {
			t.Errorf("%s: a new task runs %s, want %s", when, got, id)
		}
		if got := daemon(); got != id {
			t.Errorf("%s: the daemon's task runs %s, want %s", when, got, id)
		}
		h.ImageQueries()
	}
	h.Tag(name, second)
	want("after the tag moved", first)
	end()
	root, end = start()
	h.ImageQueries()
	want("after a restart", first)
	bind()
	h.ImageQueries()
	want("after a new Bind", second)
	h.Tag(name, "")
	status, body := root.post(t, "Bind of a missing image", "/sealab.realm/Bind", fmt.Sprintf(`{"images":{"dev":%q}}`, name))
	if status != http.StatusBadRequest || !strings.Contains(body, "the host has no image "+name) {
		t.Errorf("the Bind answers %d %s", status, body)
	}
	h.ImageQueries()
	want("after a refused Bind", second)
	end()
}
