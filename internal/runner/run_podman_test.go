package runner

import (
	"os/exec"
	"strings"
	"testing"
	"time"
)

// These tests are of a task of one unit, whose main process is
// "sealab-tether run". They need nothing of the program beyond that command.

// When Wait gives the end of a task, both of its files hold every byte that it
// printed, also the last line of each stream, which has no newline.
func TestTheEndOfATaskComesAfterTheLastByteOfBothStreams(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	id := e.newRun(t)
	from := e.cursor(t)
	const size = 200_000
	e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sh", "-c",
		`head -c 200000 /dev/zero | tr '\0' o; printf '\nlast out'; head -c 200000 /dev/zero | tr '\0' e >&2; printf '\nlast err' >&2; exit 3`}})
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
