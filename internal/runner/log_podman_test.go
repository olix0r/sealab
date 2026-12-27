package runner

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The logger of a task with tethers that failed ends when the task's unit ends:
// systemd closes its copy of the pipe then. The logger first writes what the pipe held,
// here a line with no newline at its end. No look of the Runner takes part.
func TestTheLoggerOfATaskThatFailsEndsWithItsUnit(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	e.takes(t, quietTether)
	id := e.newRun(t)
	e.start(t, StartInput{ID: id, Image: testImage, Tethers: []string{quietTether}, Args: []string{"sh", "-c", `sleep 2; printf last >&2; exit 3`}})
	e.stopWatch()
	// active reports whether a unit of the name is loaded and has not ended,
	// and whether it failed.
	active := func(name string) (runs, failed bool) {
		t.Helper()
		units, err := e.m.List(context.Background(), name)
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range units {
			runs = runs || u.Active != "inactive" && u.Active != "failed"
			failed = failed || u.Active == "failed"
		}
		return runs, failed
	}
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if _, failed := active(e.unitName(t, id)); failed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the unit of %s did not fail", id)
		}
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if runs, _ := active(e.names.logger(id)); !runs {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the logger of %s is still active after its task's unit failed: this systemd keeps the pipe of a failed unit, and a follow of the log does not end", id)
		}
	}
	if run, ok := e.get(t, id); !ok || run.State != StateFailed || run.ExitCode == nil || *run.ExitCode != 3 {
		t.Fatalf("Get gives %s (listed: %v), want failed with status 3", show(run), ok)
	}
	if got, err := os.ReadFile(filepath.Join(e.output, id+logSuffix)); err != nil || string(got) != "last" {
		t.Errorf("the file of the log holds %q (%v), want %q", got, err, "last")
	}
}
