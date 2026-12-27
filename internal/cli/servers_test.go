package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
)

func TestTheLinkerNeedsAStateDirectory(t *testing.T) {
	var stderr strings.Builder
	noEnv := func(string) (string, bool) { return "", false }
	code := Run([]string{"linker", "--socket", "/x.sock", "--realms", "/r", "--services", "/s.json"}, strings.NewReader(""), io.Discard, &stderr, noEnv)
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
	code, _, errb := run("linker", "--max-connections", "0", "--socket", "x", "--realms", "x", "--state", "x", "--services", "x")
	if code != 1 || !strings.Contains(errb, "--max-connections") {
		t.Fatalf("exit %d, stderr %q", code, errb)
	}
}

// A host may have no sealab-tether, so its flag has no default. --rasta is its
// earlier name, and the help says so.
func TestTheRunnerHasTheFlagOfSealabTetherWithNoDefault(t *testing.T) {
	code, out, _ := run("runner", "--help")
	for _, name := range []string{"-sealab-tether", "-rasta"} {
		i := strings.Index(out, "\n  "+name+" ")
		if code != 0 || i < 0 {
			t.Fatalf("exit %d, no %s in the help %s", code, name, out)
		}
		// The help of one flag ends where the next starts.
		if own, _, _ := strings.Cut(out[i+1:], "\n  -"); strings.Contains(own, "(default") {
			t.Errorf("%s has a default: %s", name, own)
		}
	}
	if !strings.Contains(out, "--rasta is its earlier name") {
		t.Errorf("the help does not say what --rasta is: %s", out)
	}
}

// The Runner refuses every task with tethers when it does not have the path of
// sealab-tether, which a unit of an earlier install gives as --rasta.
func TestTheRunnerGetsThePathOfSealabTether(t *testing.T) {
	output := t.TempDir()
	if err := os.Chmod(output, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"--sealab-tether", "--rasta"} {
		args := []string{"--socket", "/x.sock", "--output", output, "--realms", t.TempDir(), name, "/opt/tether"}
		r, _, _, err := parseRunner(args, io.Discard, io.Discard)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if r.SealabTether != "/opt/tether" {
			t.Errorf("%s: the Runner has the program %q, want /opt/tether", name, r.SealabTether)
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
		return append([]string{"--socket", "/x.sock", "--output", output, "--realms", t.TempDir()}, more...)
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
		return append([]string{"--socket", "/x.sock", "--output", output, "--realms", t.TempDir()}, more...)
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

// bare is a user manager of a host that has no file that the Runner asks for.
type bare struct {
	runner.Manager
	runner.Watcher
}

func (bare) Ask(context.Context, string, []string) ([]byte, error) { return []byte("no\n"), nil }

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
	Run([]string{"runner", "--socket", socket, "--output", output, "--realms", t.TempDir(), "--ca-file", "/opt/ca.crt"}, strings.NewReader(""), io.Discard, &stderr, noEnv)
	if errb := stderr.String(); strings.Count(errb, "/opt/ca.crt") != 1 {
		t.Errorf("stderr %q", errb)
	}
}

// lacking is a user manager of a host that lacks each image.
type lacking struct {
	runner.Manager
	runner.Watcher
}

func (lacking) Ask(context.Context, string, []string) ([]byte, error) {
	return nil, errors.New("no such image")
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
	code, _, errb := run("runner", "--socket", socket, "--output", output, "--realms", t.TempDir(), "--sealab-image", "localhost/sealab:dev")
	if code == 0 || !strings.Contains(errb, "the host does not show the image localhost/sealab:dev") {
		t.Errorf("exit %d, stderr %q", code, errb)
	}
}

// Two paths leave no rule for which program runs.
func TestTheRunnerRefusesBothNamesOfSealabTether(t *testing.T) {
	output := t.TempDir()
	if err := os.Chmod(output, 0o700); err != nil {
		t.Fatal(err)
	}
	args := []string{"--socket", "/x.sock", "--output", output, "--realms", t.TempDir(), "--sealab-tether", "/opt/tether", "--rasta", "/opt/rasta"}
	if _, _, _, err := parseRunner(args, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "keep --sealab-tether") {
		t.Errorf("parseRunner says %v", err)
	}
}

// The paths of the Runner's programs are flags, each with its default.
func TestTheRunnerHasTheFlagsOfCatAndJournalctl(t *testing.T) {
	code, out, _ := run("runner", "--help")
	if code != 0 || !strings.Contains(out, `(default "/usr/bin/cat")`) || !strings.Contains(out, `(default "/usr/bin/journalctl")`) {
		t.Fatalf("exit %d, help %s", code, out)
	}
}

// The Runner hands a path of a program to systemd on the host, so it takes an
// absolute one alone.
func TestTheRunnerRefusesARelativePathOfAProgram(t *testing.T) {
	output := t.TempDir()
	if err := os.Chmod(output, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"--podman", "--systemd-cat", "--cat", "--journalctl", "--sealab-tether", "--rasta"} {
		code, _, errb := run("runner", "--socket", "/x.sock", "--output", output, "--realms", t.TempDir(), name, "bin/x")
		if want := name + ` "bin/x" is not an absolute path`; code != 1 || !strings.Contains(errb, want) {
			t.Errorf("%s: exit %d, stderr %q, want %q", name, code, errb, want)
		}
	}
}
