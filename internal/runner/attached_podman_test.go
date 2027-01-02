package runner_test

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/cli"
	"tangled.org/olix0r.net/sealab/internal/connectclient"
	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// attachedHost is a real Linker over a real Runner, with the realm "attached"
// that holds the image "base". It skips as NewTestHost does.
type attachedHost struct {
	runner *runner.TestHost
	socket string
}

func newAttachedHost(t *testing.T) *attachedHost {
	t.Helper()
	return newAttachedHostOf(t, baseImage)
}

// newAttachedHostOf is newAttachedHost with image under the name "base".
func newAttachedHostOf(t *testing.T, image string) *attachedHost {
	t.Helper()
	realms, sockets := shortDir(t), shortDir(t)
	runnerSocket := filepath.Join(sockets, "runner.sock")
	rootSocket := filepath.Join(sockets, "root.sock")
	logs := new(syncBuffer)
	h := &attachedHost{runner: runner.NewTestHost(t, image, runnerSocket, realms, t.TempDir(), logs), socket: rootSocket}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the log of the Linker and of the Runner:\n%s", logs.String())
		}
	})
	log := slog.New(slog.NewTextHandler(logs, nil))
	l, err := linker.New(linker.Config{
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
	for _, args := range [][]string{
		{"realm", "bind", "--image", "base=" + image},
		{"realm", "new", "attached", "--image", "base"},
	} {
		var out strings.Builder
		if code := h.sealab(strings.NewReader(""), &out, &out, args...); code != 0 {
			t.Fatalf("%q: %d %s", args, code, out.String())
		}
	}
	return h
}

// sealab runs the command line against the root realm.
func (h *attachedHost) sealab(stdin io.Reader, stdout, stderr io.Writer, args ...string) int {
	return cli.Run(args, stdin, stdout, stderr, func(k string) (string, bool) {
		if k == "SEALAB_SOCKET" {
			return h.socket, true
		}
		return "", false
	})
}

// An attached task reads its input, prints on both streams and gives its
// status to "task run".
func TestCoreAnAttachedTaskReadsALineAndPrintsOnBothStreams(t *testing.T) {
	h := newAttachedHost(t)
	var stdout, stderr strings.Builder
	code := h.sealab(strings.NewReader("hello\n"), &stdout, &stderr, "task", "run", "-i", "--realm", "attached", "base",
		"--", "sh", "-c", `read line; echo "out $line"; echo "err $line" >&2; exit 3`)
	if code != 3 || stdout.String() != "out hello\n" || !strings.Contains(stderr.String(), "err hello\n") {
		t.Errorf("task run exits %d with %q and %q", code, stdout.String(), stderr.String())
	}
}

// restarting counts the bytes that it takes, and restarts the Runner at the
// first. The task cannot end while the write waits.
type restarting struct {
	h    *runner.TestHost
	once sync.Once
	n    int64
	err  error
}

func (w *restarting) Write(b []byte) (int, error) {
	w.once.Do(func() { w.err = w.h.Restart() })
	w.n += int64(len(b))
	return len(b), nil
}

// A task that prints goes on while the Runner restarts, and its caller gets
// every byte: the Runner carries none of them.
func TestCoreAnAttachedTaskPrintsWhileTheRunnerRestarts(t *testing.T) {
	h := newAttachedHost(t)
	const size = 200_000_000
	stdout := &restarting{h: h.runner}
	var stderr strings.Builder
	code := h.sealab(strings.NewReader(""), stdout, &stderr, "task", "run", "--realm", "attached", "base",
		"--", "head", "-c", "200000000", "/dev/zero")
	if stdout.err != nil {
		t.Fatal(stdout.err)
	}
	if code != 0 || stdout.n != size {
		t.Errorf("task run exits %d with %d bytes, want %d: %s", code, stdout.n, size, stderr.String())
	}
}

// A task whose caller leaves ends.
func TestAnAttachedTaskWhoseCallerLeavesEnds(t *testing.T) {
	h := newAttachedHost(t)
	root := newClient(h.socket)
	run, err := connectclient.New(h.socket, "").Run(context.Background(), "/sys/task/Run",
		[]byte(`{"realm":"attached","label":"leaves","image":"base","args":["sh","-c","echo ready; sleep 300"]}`+"\n"))
	if err != nil {
		t.Fatal(err)
	}
	defer run.Close()
	for {
		kind, payload, err := run.Next()
		if err != nil {
			t.Fatal(err)
		}
		if kind == service.FrameOutput && string(payload) == "ready\n" {
			break
		}
	}
	run.Close()
	root.waitEnd(t, "Wait", run.ID)
}
