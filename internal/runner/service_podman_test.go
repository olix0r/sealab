package runner

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// These tests are of podman's service under a real unit, and of the start of a
// task whose monitor or runtime is not there.

// until calls done every 50 ms until it is true, for a minute at most.
func until(t *testing.T, what string, done func() bool) {
	t.Helper()
	for end := time.Now().Add(time.Minute); !done(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%s did not happen", what)
		}
	}
}

// The unit of podman's service serves on a socket of mode 0600, comes back
// after its service is killed, and ends when the Runner's end of its pipe
// closes, as at every end of the Runner.
func TestTheUnitOfPodmansServiceRestartsAndEndsWithTheRunner(t *testing.T) {
	e := testPodman(t)
	ctx := testContext(t)
	unit := e.names.podmanUnit()
	answers := func() bool { _, _, _, err := e.r.volumes(ctx); return err == nil }
	until(t, "an answer of the service", answers)
	mode := func() fs.FileMode {
		info, err := os.Stat(e.r.PodmanSocket)
		if err != nil {
			return 0
		}
		return info.Mode().Perm()
	}
	until(t, "the mode 0600 of the socket", func() bool { return mode() == 0o600 })
	if err := e.m.call(ctx, "KillUnit", unit, "main", int32(syscall.SIGKILL)).Err; err != nil {
		t.Fatal(err)
	}
	until(t, "the loss of the service", func() bool { return !answers() })
	until(t, "the service again", answers)
	e.r.podmanHold.Close()
	until(t, "the end of the unit", func() bool {
		u, ok := find(t, ctx, e.m, unit)
		return !ok || u.Active == "inactive"
	})
}

// saysYes is a Systemd whose host says that it can run each program that a
// start looks for.
type saysYes struct{ *Systemd }

func (s saysYes) Ask(ctx context.Context, unit string, argv []string) ([]byte, error) {
	if isSeatAsk(argv) {
		return []byte("yes\n"), nil
	}
	return s.Systemd.Ask(ctx, unit, argv)
}

// What does a start do when the program that the look of checkSeat or of
// checkRunsc is for is not there at the run? The test logs the answer: the end
// of the task and whether its program ran. A start that the unit itself fails,
// with no program run, needs no look at each start. The test asserts no answer,
// because the Runner looks at each start, which holds for both.
func TestWhatAStartDoesWithoutItsMonitorOrRuntime(t *testing.T) {
	for name, c := range map[string]struct {
		tether, runsc string
	}{
		"no sealab-tether": {tether: "/nonexistent/sealab-tether"},
		"no runsc":         {runsc: "/nonexistent/runsc"},
	} {
		t.Run(name, func(t *testing.T) {
			e := testPodman(t)
			e.stopWatch()
			e.r.Manager = saysYes{e.m}
			if c.tether != "" {
				e.r.SealabTether = c.tether
			}
			e.r.Runsc = c.runsc
			id := e.newRun(t)
			serve := filepath.Join(e.realms, id, serveDir)
			if err := os.Mkdir(serve, 0o700); err != nil {
				t.Fatal(err)
			}
			e.start(t, StartInput{ID: id, Image: testImage, Serve: true, Sandbox: c.runsc != "",
				Args: []string{"sh", "-c", "true >/run/sealab/serve/ran; sleep 5"}})
			var task Task
			for end := time.Now().Add(2 * time.Minute); ; time.Sleep(100 * time.Millisecond) {
				var ok bool
				if task, ok = e.get(t, id); ok && task.State != StateStarting {
					break
				}
				if time.Now().After(end) {
					t.Fatalf("the task is %s after two minutes", show(task))
				}
			}
			// A program that runs under another monitor can write after the
			// unit failed.
			time.Sleep(5 * time.Second)
			_, err := os.Stat(filepath.Join(serve, "ran"))
			log, _ := os.ReadFile(filepath.Join(e.output, id+".log"))
			t.Logf("answer: the task is %s, its program ran: %t; its log: %s", show(task), err == nil, log)
		})
	}
}
