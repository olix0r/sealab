package linker

// What a task's calls do when a Linker starts, when a control connection ends
// and when a bind changes: tethercalls_test.go has the fixtures.

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
)

// With the switch off, a task has no control socket and its seat connects to no
// Linker: the start names no path, the task's directory has no directory of
// sockets, and the seat holds no socket of records.
func TestWithTheSwitchOffATaskHasNoSocketOfItsCallsThroughTheTether(t *testing.T) {
	bin := theTether(t)
	sockets := shortDir(t)
	f := &serveFixture{fr: newFakeRunner(), log: &lockedBuffer{}}
	f.more = func(c *Config) { c.SocketDir = sockets }
	f.l, f.dir = newTestLinker(t, f.fr, f.config)
	var in runner.StartInput
	f.fr.mu.Lock()
	f.fr.onStart = func(got runner.StartInput) (err error) {
		in = got
		err = startTether(t, bin, got, filepath.Join(f.dir, got.ID, callName))
		return err
	}
	f.fr.mu.Unlock()
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"svc","bind":{"/`+serviceA+`":"/`+serviceA+`"}}`)
	before := recordSockets(t)
	task := spawnIn(t, root, `{"realm":"svc","image":"img"}`)
	check := func(when string) {
		t.Helper()
		if in.Calls != "" || in.CallsLinker != "" {
			t.Errorf("%s: the start names the sockets %q and %q", when, in.Calls, in.CallsLinker)
		}
		if left, err := os.ReadDir(filepath.Join(sockets, callsDir)); len(left) != 0 || err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: the directory of the control sockets holds %v, %v", when, left, err)
		}
		if _, err := os.Stat(filepath.Join(f.dir, task, callName)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: the task has a directory of sockets: %v", when, err)
		}
		if n := recordSockets(t); n != before {
			t.Errorf("%s: the host has %d sockets of records, and had %d before the task", when, n, before)
		}
	}
	check("at the start")
	f.restart(t, nil)
	check("after a restart")
}

// recordSockets counts the unix sockets of records, SOCK_SEQPACKET, that the
// network namespace holds: a control socket is one, and each end of a control
// connection. The seat lets no one read its descriptors.
func recordSockets(t *testing.T) (n int) {
	t.Helper()
	data, err := os.ReadFile("/proc/net/unix")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if f := strings.Fields(line); len(f) > 6 && f[4] == "0005" {
			n++
		}
	}
	return n
}
