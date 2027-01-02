package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These tests try podman's flag --init on a task of each kind of start, with
// sealab-tether as podman's monitor. The Runner gives no task that flag, so a
// program in place of podman adds it, and each line and each script of the
// Runner's runs as it is.

// initShim runs the podman at @PODMAN@ with its own arguments, and with --init
// after the command "run". The words before "run" are podman's own options,
// each one word that starts with "-".
const initShim = `#!/bin/sh
n=$# found=
while [ "$n" -gt 0 ]; do
	a=$1
	shift
	n=$((n-1))
	set -- "$@" "$a"
	[ -z "$found" ] || continue
	case $a in
	run) set -- "$@" --init; found=1 ;;
	-*) ;;
	*) found=1 ;;
	esac
done
exec @PODMAN@ "$@"
`

// podmanWithInit puts initShim first on the PATH of the test, as podman, so
// that each Runner that the test makes after it runs it.
func podmanWithInit(t *testing.T) {
	t.Helper()
	podman, err := exec.LookPath("podman")
	if err != nil {
		t.Skip("podman is missing")
	}
	if podman, err = filepath.Abs(podman); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := strings.Replace(initShim, "@PODMAN@", "'"+podman+"'", 1)
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// initCommandLine is the start of the command line of process 1 of a task that
// has podman's init.
const initCommandLine = "/run/podman-init -- "

// initRuns fails the test unless the task in, under podman's init, has that
// init as its process 1, and ends with its own status after what it printed.
func (e *podmanEnv) initRuns(t *testing.T, in StartInput) {
	t.Helper()
	in.Image = testImage
	in.Args = []string{"sh", "-c", `tr '\0' ' ' </proc/1/cmdline; echo; echo to-the-log >&2; exit 3`}
	in.ProcessesMax = MinProcesses
	if in.Sandbox {
		in.ProcessesMax = MinSandboxProcesses
	}
	cursor := e.cursor(t)
	in.ID = e.newRun(t)
	e.start(t, in)
	ev, _ := e.waitEnd(t, cursor, in.ID)
	out := string(e.outputOf(t, in.ID))
	log := string(e.errorOf(t, in.ID, "to-the-log\n"))
	if ev.State != StateFailed || ev.ExitCode == nil || *ev.ExitCode != 3 || !strings.HasPrefix(out, initCommandLine) {
		t.Errorf("the task ended %s and printed %q, want failed with status 3 and a process 1 %q; its log: %s", showEvents([]Event{ev}), out, initCommandLine, log)
	}
	e.stop(t, in.ID)
}

// initStops fails the test unless a stop of a task that sleeps, under podman's
// init, ends it well before stopGrace, with the status of SIGTERM, and leaves
// nothing.
func (e *podmanEnv) initStops(t *testing.T, in StartInput) {
	t.Helper()
	in.Image = testImage
	in.Args = []string{"sh", "-c", `echo ready; exec sleep 300`}
	in.ProcessesMax = MinProcesses
	if in.Sandbox {
		in.ProcessesMax = MinSandboxProcesses
	}
	in.ID = e.newRun(t)
	e.start(t, in)
	e.waitState(t, in.ID, StateRunning, 30*time.Second)
	deadline := time.Now().Add(30 * time.Second)
	for string(e.outputOf(t, in.ID)) != "ready\n" {
		if time.Now().After(deadline) {
			t.Fatalf("the task did not print; its log: %s", e.streamOf(t, in.ID, StreamStderr))
		}
		time.Sleep(50 * time.Millisecond)
	}
	var c container
	if !in.Sandbox {
		c = e.inspect(t, in.ID)
	}
	began := time.Now()
	if !stopTask(t, e.h, "/", in.ID) {
		t.Fatalf("the stop of %s is not done", in.ID)
	}
	if took := time.Since(began); took >= stopGrace/2 {
		t.Errorf("the stop took %v, want less than %v", took, stopGrace/2)
	}
	task := e.waitState(t, in.ID, StateStopped, 30*time.Second)
	if task.ExitCode == nil || *task.ExitCode != 143 {
		t.Errorf("the task is %s, want stopped with status 143; its log: %s", show(task), e.streamOf(t, in.ID, StreamStderr))
	}
	e.remove(t, in.ID)
	switch {
	case in.Sandbox:
		e.noProcessLeft(t, in.ID)
	case len(in.Tethers) > 0:
		e.assertTetherGone(t, in.ID, c)
	default:
		e.assertNothingLeft(t, in.ID, c)
	}
}

// withImageSealab gives the Runner of e the image sealab that
// SEALAB_TEST_SEALAB_IMAGE names, whose mount is then below /run, as podman's
// init is.
func (e *podmanEnv) withImageSealab(t *testing.T) {
	t.Helper()
	image := os.Getenv("SEALAB_TEST_SEALAB_IMAGE")
	if image == "" {
		t.Skip("SEALAB_TEST_SEALAB_IMAGE names no image of this build")
	}
	e.r.SealabImage = image
	if err := e.r.FindSealabImage(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestPodmanInitRunsAPlainTask(t *testing.T) {
	podmanWithInit(t)
	e := testPodman(t)
	e.initRuns(t, StartInput{})
	e.initStops(t, StartInput{})
	t.Run("with the image sealab", func(t *testing.T) {
		e.withImageSealab(t)
		e.initRuns(t, StartInput{})
	})
}

func TestPodmanInitRunsATaskWithTethers(t *testing.T) {
	podmanWithInit(t)
	e := testPodman(t)
	e.takes(t, quietTether)
	e.initRuns(t, StartInput{Tethers: []string{quietTether}})
	e.initStops(t, StartInput{Tethers: []string{quietTether}})
}

// A task with a part of a volume runs podman run from a script inside podman
// unshare.
func TestPodmanInitRunsATaskWithAPartOfAVolume(t *testing.T) {
	if !unshared(t) {
		return
	}
	podmanWithInit(t)
	e := testPodman(t)
	label, dir := partVolume(t, e)
	if err := os.MkdirAll(filepath.Join(dir, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	in := StartInput{Volumes: []Volume{{Name: label, Path: "/vol/p", Part: "d"}}}
	e.initRuns(t, in)
	e.initStops(t, in)
}

// A task under sandbox runs podman run from a script of its own, which mounts
// the image sealab itself.
func TestPodmanInitRunsATaskUnderSandbox(t *testing.T) {
	podmanWithInit(t)
	e := testSandbox(t)
	e.initRuns(t, StartInput{Sandbox: true})
	e.initStops(t, StartInput{Sandbox: true})
	t.Run("with the image sealab", func(t *testing.T) {
		e.withImageSealab(t)
		e.initRuns(t, StartInput{Sandbox: true})
	})
}
