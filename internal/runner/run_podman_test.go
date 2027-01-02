package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// These tests are of a detached task, whose one unit has sealab-tether as
// podman's monitor (seat.go). They need nothing of the program beyond that.

// processes returns the processes in the cgroup of the task's unit and below it,
// each pid with its name.
func (e *podmanEnv) processes(t *testing.T, id string) map[int]string {
	t.Helper()
	procs, err := filepath.Glob("/proc/[0-9]*")
	if err != nil {
		t.Fatal(err)
	}
	found := map[int]string{}
	for _, p := range procs {
		cgroup, _ := os.ReadFile(p + "/cgroup")
		if !strings.Contains(string(cgroup)+"/", "/"+e.unitName(t, id)+"/") {
			continue
		}
		pid, err := strconv.Atoi(filepath.Base(p))
		if err != nil {
			t.Fatal(err)
		}
		comm, _ := os.ReadFile(p + "/comm")
		found[pid] = strings.TrimSpace(string(comm))
	}
	return found
}

// noProcessLeft fails the test when the unit of the task keeps a process.
func (e *podmanEnv) noProcessLeft(t *testing.T, id string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(e.processes(t, id)) > 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if got := e.processes(t, id); len(got) > 0 {
		t.Errorf("the unit of %s keeps the processes %v", id, got)
	}
}

// When Wait gives the end of a task, both of its files hold every byte that it
// printed, also the last line of each stream, which has no newline. No conmon
// runs in the unit of the task.
func TestTheEndOfATaskComesAfterTheLastByteOfBothStreams(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	id := e.newRun(t)
	from := e.cursor(t)
	const size = 200_000
	e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sh", "-c",
		`head -c 200000 /dev/zero | tr '\0' o; printf '\nlast out'; head -c 200000 /dev/zero | tr '\0' e >&2; printf '\nlast err' >&2; sleep 3; exit 3`}})
	e.waitState(t, id, "running", 30*time.Second)
	running := e.processes(t, id)
	if len(running) == 0 {
		t.Errorf("no process is in the unit of %s", id)
	}
	for pid, name := range running {
		if name == "conmon" {
			t.Errorf("the process %d of the unit is conmon", pid)
		}
	}
	ev, _ := e.waitEnd(t, from, id)
	for stream, want := range map[string]string{
		StreamStdout: strings.Repeat("o", size) + "\nlast out",
		StreamStderr: strings.Repeat("e", size) + "\nlast err",
	} {
		if got := e.streamOf(t, id, stream); string(got) != want {
			t.Errorf("%s: %d bytes that end with %q, want %d", stream, len(got), got[max(0, len(got)-20):], len(want))
		}
	}
	run, _ := e.get(t, id)
	if ev.State != StateFailed || run.State != StateFailed || run.ExitCode == nil || *run.ExitCode != 3 || run.Reason != ReasonSelf {
		t.Fatalf("the event %s, and Get gives %s, want failed with status 3 by itself", showEvents([]Event{ev}), show(run))
	}
	e.stop(t, id)
	e.assertNothingLeft(t, id, container{})
}

// A task that ends at once has its status too, and its unit has no result
// "protocol": sealab-tether says that it is the unit's main process before the
// task starts.
func TestATaskThatEndsAtOnceHasItsStatus(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	for range 20 {
		id := e.newRun(t)
		e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"true"}})
		// A unit with a result "protocol" reads as failed.
		wantStatus(t, e.waitState(t, id, StateExited, 30*time.Second), StateExited, 0)
		e.stop(t, id)
	}
}

// A start that fails reads as failed by itself. A command that is not there
// ends it with the status of podman's init, and the task's standard error holds
// the line of that init, which does not name the command. An image that is not
// there ends it with podman's status and podman's line.
func TestAStartThatFailsReadsAsAFailedTask(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		image, command, says string
		status               int
	}{
		"a command that is not there": {image: testImage, command: "/no/such/command", says: "failed to exec pid1: No such file or directory\n", status: 1},
		"an image that is not there":  {image: "localhost/no-such-image:none", command: "true", says: "no-such-image", status: 125},
	} {
		t.Run(name, func(t *testing.T) {
			e := testPodman(t)
			id := e.newRun(t)
			e.start(t, StartInput{ID: id, Image: c.image, Args: []string{c.command}})
			task := e.waitState(t, id, StateFailed, 30*time.Second)
			wantStatus(t, task, StateFailed, c.status)
			if task.Reason != ReasonSelf {
				t.Errorf("the reason is %q", task.Reason)
			}
			e.logWith(t, id, c.says)
			e.stop(t, id)
			e.assertNothingLeft(t, id, container{})
		})
	}
}

// A kill of the unit's main process is the death of the tether: the task is
// failed for that reason, with no status, and its container ends.
func TestATaskWhoseTetherIsKilledIsFailedForThatReason(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	systemctl, err := exec.LookPath("systemctl")
	if err != nil {
		t.Skip("systemctl is missing")
	}
	id := e.newRun(t)
	from := e.cursor(t)
	e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sleep", "300"}})
	e.waitState(t, id, "running", 30*time.Second)
	c := e.inspect(t, id)
	if out, err := exec.Command(systemctl, "--user", "kill", "--kill-whom=main", "--signal=KILL", e.unitName(t, id)).CombinedOutput(); err != nil {
		t.Fatalf("systemctl kill: %v: %s", err, out)
	}
	ev, _ := e.waitEnd(t, from, id)
	run, _ := e.get(t, id)
	if ev.State != StateFailed || ev.Reason != ReasonTether || ev.ExitCode != nil || run.Reason != ReasonTether || run.ExitCode != nil {
		t.Fatalf("the event %s, and Get gives %s for %q, want failed for %q with no status", showEvents([]Event{ev}), show(run), run.Reason, ReasonTether)
	}
	deadline := time.Now().Add(5 * time.Second)
	for c.alive() && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if c.alive() {
		t.Fatalf("the container's process %d outlives its tether", c.PID)
	}
	e.stop(t, id)
	e.assertNothingLeft(t, id, c)
}
