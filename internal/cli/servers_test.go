package cli

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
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

// A host may have no rasta, so its flag has no default.
func TestTheRunnerHasTheFlagOfRastaWithNoDefault(t *testing.T) {
	code, out, _ := run("runner", "--help")
	i := strings.Index(out, "-rasta")
	if code != 0 || i < 0 {
		t.Fatalf("exit %d, help %s", code, out)
	}
	// The help of one flag ends where the next starts.
	if own, _, _ := strings.Cut(out[i+1:], "\n  -"); strings.Contains(own, "(default") {
		t.Errorf("--rasta has a default: %s", own)
	}
}

// The Runner refuses every task with tethers when it does not have the path of --rasta.
func TestTheRunnerGetsThePathOfRasta(t *testing.T) {
	output := t.TempDir()
	if err := os.Chmod(output, 0o700); err != nil {
		t.Fatal(err)
	}
	args := []string{"--socket", "/x.sock", "--output", output, "--realms", t.TempDir(), "--rasta", "/opt/rasta"}
	r, _, _, err := parseRunner(args, io.Discard, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if r.Rasta != "/opt/rasta" {
		t.Errorf("the Runner has the rasta %q, want /opt/rasta", r.Rasta)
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
	for _, name := range []string{"--podman", "--systemd-cat", "--cat", "--journalctl", "--rasta"} {
		code, _, errb := run("runner", "--socket", "/x.sock", "--output", output, "--realms", t.TempDir(), name, "bin/x")
		if want := name + ` "bin/x" is not an absolute path`; code != 1 || !strings.Contains(errb, want) {
			t.Errorf("%s: exit %d, stderr %q, want %q", name, code, errb, want)
		}
	}
}
