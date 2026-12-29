package cli

import (
	"context"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/service"
)

// A stop of the Linker with a follow and a wait open ends both calls at once
// and cuts their answers, and both commands go on at the Linker that starts
// next: the follow from the byte that it has, and the wait to the task's end.
func TestAFollowAndAWaitGoOnAfterAStopOfTheLinker(t *testing.T) {
	quick(t)
	dir, err := os.MkdirTemp("", "dpx-stop")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h := &testHost{runner: newMemRunner(), services: filepath.Join(dir, "s"), realms: filepath.Join(dir, "r"), root: filepath.Join(dir, "root.sock")}
	for _, d := range []string{h.services, h.realms} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The Runner is behind a socket, as on a host, and outlives the Linker.
	runnerSock := filepath.Join(dir, "runner.sock")
	serveHTTP(t, runnerSock, h.runner.read())
	log := slog.New(slog.DiscardHandler)
	hostDir, err := host.OpenDir(h.services)
	if err != nil {
		t.Fatal(err)
	}
	// start serves a Linker as the command linker does, and returns the
	// function that stops it.
	start := func() func() {
		l, err := linker.New(linker.Config{
			Services:  linker.HostDir(hostDir, log),
			Read:      linker.Upstream(runnerSock),
			Runner:    h.runner,
			RealmDir:  h.realms,
			SocketDir: filepath.Dir(h.root),
			StateDir:  filepath.Join(dir, "state"),
			Log:       log,
		})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- service.ServeUnixWith(ctx, h.root, linker.NewServer(l.Root(), log), l.Listener) }()
		t.Cleanup(func() { cancel(); l.Close() })
		for i := 0; ; i++ {
			if c, err := net.Dial("unix", h.root); err == nil {
				c.Close()
				break
			}
			if i == 200 {
				t.Fatalf("no socket at %s", h.root)
			}
			time.Sleep(5 * time.Millisecond)
		}
		return func() {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("ServeUnix: %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("the stop did not end within 3s")
			}
			l.Close()
		}
	}
	stop := start()
	h.must(t, "realm", "bind", "--image", "runs=localhost/runs:dev")
	h.must(t, "realm", "new", "a", "--image", "runs")
	id := h.task(t, "a")
	h.runner.print(id, "one\n")

	var out, errb, waited syncBuffer
	followed, ended := make(chan int, 1), make(chan int, 1)
	go func() {
		followed <- Run([]string{"task", "output", "--follow", id}, strings.NewReader(""), &out, &errb, at(h.root))
	}()
	go func() {
		ended <- Run([]string{"task", "wait", id}, strings.NewReader(""), &waited, &waited, at(h.root))
	}()
	for i := 0; out.String() != "one\n"; i++ {
		if i == 500 {
			t.Fatalf("the follow gave %q, stderr %q", out.String(), errb.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	// The wait holds its call by now.
	time.Sleep(200 * time.Millisecond)
	stop()
	start()
	h.runner.print(id, "two\n")
	h.runner.end(id, 0, "")
	for name, c := range map[string]chan int{"task output --follow": followed, "task wait": ended} {
		select {
		case code := <-c:
			if code != 0 {
				t.Errorf("%s: exit %d, stderr %q, %q", name, code, errb.String(), waited.String())
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s has not ended: stderr %q, %q", name, errb.String(), waited.String())
		}
	}
	if got := out.String(); got != "one\ntwo\n" {
		t.Errorf("the follow gave %q, want each byte once", got)
	}
}
