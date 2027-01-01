package main

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// A test binary of -race sleeps 1 s at its exit, and each run of the suite in
// a test has several. With the sleep the tests here come close to the limit of
// go test.
func TestMain(m *testing.M) {
	os.Setenv("GORACE", "atexit_sleep_ms=0")
	os.Exit(m.Run())
}

func TestTheGateNeedsItsFlags(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--name", "gate"}, "--name and --state"},
		{[]string{"--state", dir}, "--name and --state"},
		{[]string{"--name", "gate", "--state", dir, "more"}, "no argument"},
		{[]string{"--name", "a/b", "--state", dir}, "not a service name"},
		{[]string{"--name", "gate", "--state", "d"}, "absolute --state"},
		{[]string{"--name", "gate", "--state", dir, "--work", "w"}, "absolute --state, --work, --crates, --vm and --machine-files"},
		{[]string{"--name", "gate", "--state", dir, "--crates", "c"}, "--work, --crates"},
	} {
		if err := serve(t.Context(), c.args, io.Discard); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v", c.args, err)
		}
	}
}

// A gate that cannot serve ends, and does not wait for its worker.
func TestAGateThatCannotServeEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serve(ctx, []string{"--name", "gate", "--state", t.TempDir()}, io.Discard) }()
	select {
	case err := <-done:
		if err == nil {
			t.Skip("this task serves: it has a directory for its sockets")
		}
	case <-time.After(10 * time.Second):
		t.Error("the gate has not ended")
	}
}

// The image of the machine's task has a name that no other image of the
// repository has. The document binds the default word of the gate to the image
// that nix/gate-machine.nix makes.
func TestTheImageOfTheMachineHasOneName(t *testing.T) {
	var help strings.Builder
	serve(t.Context(), []string{"-h"}, &help)
	if !strings.Contains(help.String(), `(default "gate-machine")`) {
		t.Errorf("the flags:\n%s", help.String())
	}
	for file, want := range map[string]string{
		"../../nix/gate-machine.nix":       `name = "localhost/sealab-gate-machine";`,
		"../../docs/reference/building.md": "--image gate-machine=localhost/sealab-gate-machine:dev ",
	} {
		if text, err := os.ReadFile(file); err != nil || !strings.Contains(string(text), want) {
			t.Errorf("%s has no %q: %v", file, want, err)
		}
	}
}

// So does the image of the tasks of the Nix checks, which nix/gate-nix.nix
// makes.
func TestTheImageOfTheNixChecksHasOneName(t *testing.T) {
	var help strings.Builder
	serve(t.Context(), []string{"-h"}, &help)
	if !strings.Contains(help.String(), `(default "gate-nix")`) {
		t.Errorf("the flags:\n%s", help.String())
	}
	for file, want := range map[string]string{
		"../../nix/gate-nix.nix":           `name = "localhost/sealab-gate-nix";`,
		"../../docs/reference/building.md": "--image gate-nix=localhost/sealab-gate-nix:dev ",
	} {
		if text, err := os.ReadFile(file); err != nil || !strings.Contains(string(text), want) {
			t.Errorf("%s has no %q: %v", file, want, err)
		}
	}
}

// With no --remote, the gate reads the remote of its job.
func TestTheGatesRemoteIsThatOfTheJob(t *testing.T) {
	var help strings.Builder
	serve(t.Context(), []string{"-h"}, &help)
	if !strings.Contains(help.String(), `(default "sealab::s/git")`) {
		t.Errorf("the help: %s", help.String())
	}
}
