package runner_test

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/cli"
	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// A task's result is its standard output, and its log is its standard error.
// This test runs one task that prints one line on each stream, through the
// command line, a real Linker and a real Runner, over the real systemd user
// manager and podman, as TestATaskLivesOnceThroughTheLinkerOverTheRunner
// does. The parent reads the result alone on its own standard output and the
// log alone on its own standard error, from "task run" and from "task
// output"; and Output gives each stream by itself.
func TestATaskResultIsItsStandardOutputAndItsLogItsStandardError(t *testing.T) {
	realms := shortDir(t)
	sockets := shortDir(t)
	runnerSocket := filepath.Join(sockets, "runner.sock")
	rootSocket := filepath.Join(sockets, "root.sock")
	var logs syncBuffer
	h := runner.NewTestHost(t, baseImage, runnerSocket, realms, t.TempDir(), &logs)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the log of the Linker and of the Runner:\n%s", logs.String())
		}
	})
	log := slog.New(slog.NewTextHandler(&logs, nil))
	services := shortDir(t)
	dir, err := host.OpenDir(services)
	if err != nil {
		t.Fatal(err)
	}
	l, err := linker.New(linker.Config{
		Services:  linker.HostDir(dir, log),
		Read:      linker.Upstream(runnerSocket),
		Runner:    linker.NewRunnerClient(runnerSocket, log),
		RealmDir:  realms,
		SocketDir: sockets,
		StateDir:  filepath.Join(t.TempDir(), "state"),
		Log:       log,
	})
	if err != nil {
		t.Fatal(err)
	}
	serve(t, "the root realm", func(ctx context.Context) error {
		return service.ServeUnixWith(ctx, rootSocket, linker.NewServer(l.Root(), nil), l.Listener)
	}, rootSocket)
	t.Cleanup(func() { l.Close() })
	root := newClient(rootSocket)
	sealab := func(args ...string) (int, string, string) {
		t.Helper()
		var stdout, stderr strings.Builder
		getenv := func(k string) (string, bool) {
			if k == "SEALAB_SOCKET" {
				return rootSocket, true
			}
			return "", false
		}
		code := cli.Run(args, strings.NewReader(""), &stdout, &stderr, getenv)
		return code, stdout.String(), stderr.String()
	}

	if code, out, errs := sealab("realm", "bind", "--image", "base="+baseImage); code != 0 {
		t.Fatalf("realm bind: %d %s %s", code, out, errs)
	}
	if code, out, errs := sealab("realm", "new", "streams", "--image", "base"); code != 0 {
		t.Fatalf("realm new: %d %s %s", code, out, errs)
	}

	// a. The foreground: each stream of the task goes to its own.
	code, out, errs := sealab("task", "run", "--realm", "streams", "--label", "two", "base",
		"--", "sh", "-c", "echo the result; echo the log >&2")
	if code != 0 || out != "the result\n" {
		t.Errorf("a. task run exits %d and prints %q on standard output, and not the result alone", code, out)
	}
	if !strings.Contains(errs, "the log\n") || strings.Contains(errs, "the result") {
		t.Errorf("a. task run prints %q on standard error, and not the log without the result", errs)
	}

	// b. The output of a task that ended: the same, from task output.
	code, out, errs = sealab("task", "output", "--realm", "streams", "two")
	if code != 0 || out != "the result\n" || errs != "the log\n" {
		t.Errorf("b. task output exits %d, with %q on standard output and %q on standard error", code, out, errs)
	}

	// c. Output gives each stream alone: the result by default, the log with
	// stream stderr.
	var shown shownTask
	root.call(t, "c. Show of the task", "/sealab.task/Show", `{"task":"two","realm":"streams"}`, &shown)
	for _, c := range []struct{ body, want string }{
		{fmt.Sprintf(`{"task":%q}`, shown.ID), "the result\n"},
		{fmt.Sprintf(`{"task":%q,"stream":"stdout"}`, shown.ID), "the result\n"},
		{fmt.Sprintf(`{"task":%q,"stream":"stderr"}`, shown.ID), "the log\n"},
		{fmt.Sprintf(`{"task":%q,"stream":"stderr","follow":true}`, shown.ID), "the log\n"},
	} {
		if got := root.raw(t, "c. Output "+c.body, "/sealab.task/Output", c.body); got != c.want {
			t.Errorf("c. Output %s gives %q, and not %q", c.body, got, c.want)
		}
	}

	// d. The removal leaves no unit and no container.
	if code, out, errs := sealab("realm", "remove", "streams"); code != 0 {
		t.Errorf("d. realm remove: %d %s %s", code, out, errs)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		units, uerr := h.Units(context.Background())
		containers, cerr := h.Containers()
		if uerr == nil && cerr == nil && len(units) == 0 && len(containers) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("d. after the removal systemd holds the units %v (%v), and podman the containers %v (%v)", units, uerr, containers, cerr)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
