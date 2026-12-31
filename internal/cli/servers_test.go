package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
)

func TestTheLinkerNeedsAStateDirectory(t *testing.T) {
	var stderr strings.Builder
	noEnv := func(string) (string, bool) { return "", false }
	code := Run([]string{"linker", "--socket", "/x.sock", "--realms", "/r"}, strings.NewReader(""), io.Discard, &stderr, noEnv)
	if code == 0 || !strings.Contains(stderr.String(), "--state") {
		t.Fatalf("exit %d, stderr %q; want a failure that names --state", code, stderr.String())
	}
}

// The Runner takes the realms directory and no path from a caller, so it
// cannot start without one. A colon or a comma would change the meaning of
// the argument of podman that mounts a task's directory.
func TestTheRunnerNeedsARealmsDirectory(t *testing.T) {
	output := t.TempDir()
	if err := os.Chmod(output, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"runner", "--socket", "/x.sock", "--output", output},
		{"runner", "--socket", "/x.sock", "--output", output, "--realms", "relative"},
		{"runner", "--socket", "/x.sock", "--output", output, "--realms", "/a:b"},
		{"runner", "--socket", "/x.sock", "--output", output, "--realms", "/a,b"},
		{"runner", "--socket", "/x.sock", "--output", output, "--realms", "/a/../b"},
		{"runner", "--socket", "/x.sock", "--output", output, "--realms", filepath.Join(t.TempDir(), "absent")},
	} {
		var stderr strings.Builder
		if code := Run(args, strings.NewReader(""), io.Discard, &stderr, noEnv); code == 0 || !strings.Contains(stderr.String(), "realms") || strings.Contains(stderr.String(), "output directory") {
			t.Errorf("%q: exit %d, stderr %q", args, code, stderr.String())
		}
	}
}

// The bound on connections is a flag of the Linker beside --max-realms, with
// the Linker's default.
func TestTheLinkerHasTheFlagOfTheBoundOnConnections(t *testing.T) {
	code, out, _ := run("linker", "--help")
	if code != 0 || !strings.Contains(out, "-max-connections") || !strings.Contains(out, "(default 256)") || !strings.Contains(out, "-max-realms") {
		t.Fatalf("exit %d, help %s", code, out)
	}
	code, _, errb := run("linker", "--max-connections", "0", "--socket", "x", "--realms", "x", "--state", "x")
	if code != 1 || !strings.Contains(errb, "--max-connections") {
		t.Fatalf("exit %d, stderr %q", code, errb)
	}
}

// A host may have no sealab-tether, so its flag has no default.
func TestTheRunnerHasTheFlagOfSealabTetherWithNoDefault(t *testing.T) {
	code, out, _ := run("runner", "--help")
	i := strings.Index(out, "\n  -sealab-tether ")
	if code != 0 || i < 0 {
		t.Fatalf("exit %d, no -sealab-tether in the help %s", code, out)
	}
	// The help of one flag ends where the next starts.
	if own, _, _ := strings.Cut(out[i+1:], "\n  -"); strings.Contains(own, "(default") {
		t.Errorf("-sealab-tether has a default: %s", own)
	}
}

// The Runner refuses every task with tethers when it does not have the path of
// sealab-tether.
func TestTheRunnerGetsThePathOfSealabTether(t *testing.T) {
	output := t.TempDir()
	if err := os.Chmod(output, 0o700); err != nil {
		t.Fatal(err)
	}
	args := []string{"--socket", "/x.sock", "--output", output, "--realms", t.TempDir(), "--sealab-tether", "/opt/tether"}
	r, _, _, err := parseRunner(args, io.Discard, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if r.SealabTether != "/opt/tether" {
		t.Errorf("the Runner has the program %q, want /opt/tether", r.SealabTether)
	}
}

// The flag of runsc has no default: a Runner with none has no runtime for a
// task under sandbox. It takes an absolute path that is one word of a shell.
func TestTheRunnerTakesThePathOfRunsc(t *testing.T) {
	output := t.TempDir()
	if err := os.Chmod(output, 0o700); err != nil {
		t.Fatal(err)
	}
	args := func(more ...string) []string {
		return append([]string{"--socket", "/x.sock", "--output", output, "--realms", t.TempDir(), "--sealab-tether", "/opt/tether"}, more...)
	}
	for want, more := range map[string][]string{"": nil, "/usr/bin/runsc": {"--sealab-runsc", "/usr/bin/runsc"}} {
		r, _, _, err := parseRunner(args(more...), io.Discard, io.Discard)
		if err != nil || r.Runsc != want {
			t.Errorf("%q: the Runner has runsc at %q, %v, want %q", more, r.Runsc, err, want)
		}
	}
	for _, path := range []string{"runsc", "/usr/my bin/runsc", "/usr/bin/../bin/runsc"} {
		_, _, _, err := parseRunner(args("--sealab-runsc", path), io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "--sealab-runsc") {
			t.Errorf("--sealab-runsc %q: %v", path, err)
		}
	}
}

// The flag of the image sealab has no default, and takes the full name of an
// image, which reaches podman.
func TestTheRunnerTakesTheNameOfItsSealabImage(t *testing.T) {
	output := t.TempDir()
	if err := os.Chmod(output, 0o700); err != nil {
		t.Fatal(err)
	}
	args := func(more ...string) []string {
		return append([]string{"--socket", "/x.sock", "--output", output, "--realms", t.TempDir(), "--sealab-tether", "/opt/tether"}, more...)
	}
	for want, more := range map[string][]string{"": nil, "localhost/sealab:dev": {"--sealab-image", "localhost/sealab:dev"}} {
		r, _, _, err := parseRunner(args(more...), io.Discard, io.Discard)
		if err != nil || r.SealabImage != want {
			t.Errorf("%q: the Runner has the image %q, %v, want %q", more, r.SealabImage, err, want)
		}
	}
	for _, name := range []string{"sealab", "dir:5/x", "oci-archive:/x", "--all"} {
		_, _, _, err := parseRunner(args("--sealab-image", name), io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "--sealab-image") {
			t.Errorf("--sealab-image %q: %v", name, err)
		}
	}
}

// The flag of the certificates has the host's bundle as its default, takes a
// path that a --volume of podman can hold, and takes an empty one for none.
func TestTheRunnerTakesThePathOfItsCertificates(t *testing.T) {
	output := t.TempDir()
	if err := os.Chmod(output, 0o700); err != nil {
		t.Fatal(err)
	}
	args := func(more ...string) []string {
		return append([]string{"--socket", "/x.sock", "--output", output, "--realms", t.TempDir(), "--sealab-tether", "/opt/tether"}, more...)
	}
	for _, c := range []struct {
		more []string
		want string
	}{
		{nil, "/etc/ssl/certs/ca-certificates.crt"},
		{[]string{"--ca-file", "/etc/pki/tls/cert.pem"}, "/etc/pki/tls/cert.pem"},
		{[]string{"--ca-file", ""}, ""},
		{[]string{"--ca-file="}, ""},
	} {
		r, _, _, err := parseRunner(args(c.more...), io.Discard, io.Discard)
		if err != nil {
			t.Errorf("%q: %v", c.more, err)
		} else if r.CAFile != c.want {
			t.Errorf("%q: the Runner has the file %q, want %q", c.more, r.CAFile, c.want)
		}
	}
	for _, path := range []string{"ca.crt", "/a:b", "/a,b", "/a/../b"} {
		_, _, _, err := parseRunner(args("--ca-file", path), io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "--ca-file") {
			t.Errorf("--ca-file %q: %v", path, err)
		}
	}
}

// podmanSocket is the socket of podman's service of the last Runner that
// started one on a stand-in. A Runner writes it from its own goroutine.
var podmanSocket atomic.Value

// startService serves a stand-in of podman's service, which has no image, on
// the socket that is the last word of cmd, as the unit of the service does.
func startService(cmd runner.Command) error {
	socket := cmd.Argv[len(cmd.Argv)-1]
	podmanSocket.Store(socket)
	ln, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.HasSuffix(req.URL.Path, "/_ping") {
			return
		}
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"cause":"image not known","response":404}`)
	}))
	return nil
}

func (bare) Start(_ context.Context, _, _, _ string, cmd runner.Command) error {
	return startService(cmd)
}

// bare is a user manager of a host that has no file that the Runner asks for.
type bare struct {
	runner.Manager
	runner.Watcher
}

// Ask answers "no" to each question for a file.
func (bare) Ask(context.Context, string, []string) ([]byte, error) {
	return []byte("no\n"), nil
}

func (bare) Watch(context.Context, func(string) bool) (runner.Subscription, error) {
	return runner.Subscription{}, errors.New("no systemd")
}

func (bare) Close() error { return nil }

// The Runner looks for its certificates before it serves, and goes on without
// them.
func TestTheRunnerSaysOnceThatTheHostLacksItsCertificates(t *testing.T) {
	old := newUserManager
	t.Cleanup(func() { newUserManager = old })
	newUserManager = func(string) (userManager, error) { return bare{}, nil }
	output := t.TempDir()
	if err := os.Chmod(output, 0o700); err != nil {
		t.Fatal(err)
	}
	// No socket can be in a directory that is not there, so the Runner ends
	// at the socket.
	socket := filepath.Join(t.TempDir(), "absent", "x.sock")
	// The Runner's own goroutines log to stderr while the command ends.
	var stderr syncBuffer
	Run([]string{"runner", "--socket", socket, "--output", output, "--realms", t.TempDir(), "--sealab-tether", "/opt/tether", "--ca-file", "/opt/ca.crt"}, strings.NewReader(""), io.Discard, &stderr, noEnv)
	if errb := stderr.String(); strings.Count(errb, "/opt/ca.crt") != 1 {
		t.Errorf("stderr %q", errb)
	}
}

// lacking is a user manager of a host that lacks each image.
type lacking struct {
	runner.Manager
	runner.Watcher
}

func (lacking) Start(_ context.Context, _, _, _ string, cmd runner.Command) error {
	return startService(cmd)
}

func (lacking) Close() error { return nil }

// The Runner looks for its image sealab before it serves.
func TestTheRunnerDoesNotStartWithoutItsSealabImage(t *testing.T) {
	old := newUserManager
	t.Cleanup(func() { newUserManager = old })
	newUserManager = func(string) (userManager, error) { return lacking{}, nil }
	output := t.TempDir()
	if err := os.Chmod(output, 0o700); err != nil {
		t.Fatal(err)
	}
	// No socket can be in a directory that is not there, so a Runner that
	// goes on ends too.
	socket := filepath.Join(t.TempDir(), "absent", "x.sock")
	code, _, errb := run("runner", "--socket", socket, "--output", output, "--realms", t.TempDir(), "--sealab-tether", "/opt/tether", "--sealab-image", "localhost/sealab:dev")
	if code == 0 || !strings.Contains(errb, "the host does not show the image localhost/sealab:dev") {
		t.Errorf("exit %d, stderr %q", code, errb)
	}
}

// The flag --sealab-tether is the one name of the program's path.
func TestTheRunnerHasNoFlagRasta(t *testing.T) {
	output := t.TempDir()
	if err := os.Chmod(output, 0o700); err != nil {
		t.Fatal(err)
	}
	code, _, errb := run("runner", "--socket", "/x.sock", "--output", output, "--realms", t.TempDir(), "--rasta", "/opt/tether")
	if code == 0 || !strings.Contains(errb, "flag provided but not defined: -rasta") {
		t.Errorf("exit %d, stderr %q", code, errb)
	}
}

// The Runner hands a path of a program to systemd on the host, so it takes an
// absolute one alone.
func TestTheRunnerRefusesARelativePathOfAProgram(t *testing.T) {
	output := t.TempDir()
	if err := os.Chmod(output, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"--podman", "--systemd-cat", "--sealab-tether"} {
		code, _, errb := run("runner", "--socket", "/x.sock", "--output", output, "--realms", t.TempDir(), name, "bin/x")
		if want := name + ` "bin/x" is not an absolute path`; code != 1 || !strings.Contains(errb, want) {
			t.Errorf("%s: exit %d, stderr %q, want %q", name, code, errb, want)
		}
	}
}

// Every Runner writes its logs with sealab-tether, so it does not start without
// the path.
func TestTheRunnerDoesNotStartWithoutSealabTether(t *testing.T) {
	output := t.TempDir()
	if err := os.Chmod(output, 0o700); err != nil {
		t.Fatal(err)
	}
	code, _, errb := run("runner", "--socket", "/x.sock", "--output", output, "--realms", t.TempDir())
	for _, want := range []string{"every install needs sealab-tether", "docs/reference/install.md"} {
		if code != 1 || !strings.Contains(errb, want) {
			t.Errorf("exit %d, stderr %q, want %q", code, errb, want)
		}
	}
}

// servingRunner runs the command runner until the test ends, on a manager that
// stands in for the host's, and returns the output directory.
func servingRunner(t *testing.T, args ...string) string {
	t.Helper()
	old := newUserManager
	t.Cleanup(func() { newUserManager = old })
	newUserManager = func(string) (userManager, error) { return bare{}, nil }
	output := t.TempDir()
	if err := os.Chmod(output, 0o700); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "x.sock")
	var stderr syncBuffer
	done := make(chan int, 1)
	go func() {
		done <- Run(append([]string{"runner", "--socket", socket, "--output", output, "--realms", t.TempDir(), "--sealab-tether", "/opt/tether", "--ca-file="}, args...), strings.NewReader(""), io.Discard, &stderr, noEnv)
	}()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if conn, err := net.Dial("unix", socket); err == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the Runner does not serve: %s", stderr.String())
		}
	}
	// The command takes the signal, which ends it.
	t.Cleanup(func() {
		if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("the Runner did not end")
		}
	})
	return output
}

// A Runner at rest wakes for a call and for a unit's state, and for no byte
// that a task prints: it holds no watch of its output directory, and it leaves
// a file past the limit as it is.
func TestARunnerAtRestDoesNothingForWhatATaskPrints(t *testing.T) {
	output := servingRunner(t, "--output-limit", "4096")
	// The Runner started podman's service before it served, on a socket in
	// the output directory.
	if got, want := podmanSocket.Load(), filepath.Join(output, "podman.sock"); got != want {
		t.Errorf("the service serves %q, want %q", got, want)
	}
	const size = 1 << 20
	p := filepath.Join(output, "a")
	if err := os.WriteFile(p, bytes.Repeat([]byte("x"), size), 0o600); err != nil {
		t.Fatal(err)
	}
	// Longer than the wake of a watch takes.
	time.Sleep(500 * time.Millisecond)
	var dir, st syscall.Stat_t
	if err := errors.Join(syscall.Stat(output, &dir), syscall.Stat(p, &st)); err != nil {
		t.Fatal(err)
	}
	if st.Blocks*512 < size {
		t.Errorf("the file has %d bytes allocated, want %d: the Runner freed some", st.Blocks*512, size)
	}
	infos, err := filepath.Glob("/proc/self/fdinfo/*")
	if err != nil || len(infos) == 0 {
		t.Fatalf("the descriptors of the test: %v, %v", infos, err)
	}
	ino := fmt.Sprintf(" ino:%x ", dir.Ino)
	for _, info := range infos {
		b, _ := os.ReadFile(info)
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "inotify ") && strings.Contains(line, ino) {
				t.Errorf("a watch of the output directory: %s", line)
			}
		}
	}
}

// servedSocket returns the path of a socket that a program serves until the
// test ends.
func servedSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "served")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "x.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return socket
}

// A second Runner refuses before it asks the host for anything: the first one
// serves the socket.
func TestASecondRunnerRefusesToStart(t *testing.T) {
	old := newUserManager
	t.Cleanup(func() { newUserManager = old })
	newUserManager = func(string) (userManager, error) { return lacking{}, nil }
	output := t.TempDir()
	if err := os.Chmod(output, 0o700); err != nil {
		t.Fatal(err)
	}
	socket := servedSocket(t)
	code, _, errb := run("runner", "--socket", socket, "--output", output, "--realms", t.TempDir(), "--sealab-tether", "/opt/tether", "--sealab-image", "localhost/sealab:dev")
	if want := "another program serves the socket " + socket; code != 1 || !strings.Contains(errb, want) || strings.Contains(errb, "image") {
		t.Errorf("exit %d, stderr %q, want %q and no word of the image", code, errb, want)
	}
	if conn, err := net.Dial("unix", socket); err != nil {
		t.Errorf("the first Runner lost its socket: %v", err)
	} else {
		conn.Close()
	}
}

// A second Linker refuses before it reads or writes a record: the first one
// serves the socket.
func TestASecondLinkerRefusesToStart(t *testing.T) {
	socket := servedSocket(t)
	state := filepath.Join(t.TempDir(), "state")
	var stderr syncBuffer
	done := make(chan int, 1)
	go func() {
		done <- Run([]string{"linker", "--socket", socket, "--realms", t.TempDir(), "--state", state, "--runner", "/absent/runner.sock"}, strings.NewReader(""), io.Discard, &stderr, noEnv)
	}()
	select {
	case code := <-done:
		if want := "another program serves the socket " + socket; code != 1 || !strings.Contains(stderr.String(), want) {
			t.Errorf("exit %d, stderr %q, want %q", code, stderr.String(), want)
		}
	case <-time.After(5 * time.Second):
		t.Errorf("the second Linker runs: %s", stderr.String())
	}
	if _, err := os.Stat(state); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the second Linker made its state directory: %v", err)
	}
}
