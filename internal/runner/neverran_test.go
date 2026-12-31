package runner

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"os"
	"reflect"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
)

// endsAtUnit is a manager at whose start of a unit the Runner ends: snap takes
// what the host holds at that moment.
type endsAtUnit struct {
	*fakeManager
	snap func()
}

func (m *endsAtUnit) Start(context.Context, string, string, string, Command) error {
	m.snap()
	return errors.New("the Runner ended")
}

// A Runner that ends between the slice and the unit of a task leaves the
// slice, and the files that it made, with no pid of a monitor. The Runner that
// starts next reads a task that never ran, and not one that exited with
// status 0.
func TestATaskWhoseUnitNeverRanIsFailed(t *testing.T) {
	r, f, out := outputRunnerAt(t)
	mkdirs(t, r.Realms, "a")
	later, kept := newFake(), t.TempDir()
	r.Manager = &endsAtUnit{f, func() {
		maps.Copy(later.units, f.units)
		if err := os.CopyFS(kept, os.DirFS(out)); err != nil {
			t.Fatal(err)
		}
	}}
	h := service.Handler(r.Services()...)
	if w := call(t, h, "/"+WriteService+"/Start", `{"id":"a","image":"localhost/i"}`, nil); w.Code == http.StatusOK {
		t.Fatal("the Start whose unit did not start answered 200")
	}
	if _, unit := later.units["sealab-realm-a.service"]; unit || later.units["sealab-realm-a.slice"].Name == "" {
		t.Fatalf("the host held %v, want the slice of the task with no unit", later.units)
	}
	next := &Runner{PodmanSocket: later.service(t), Manager: later, Podman: "/usr/bin/podman", Realms: r.Realms, Output: kept}
	h = service.Handler(next.Services()...)
	want := taskJSON{ID: "a", State: "failed", Reason: "tether"}
	if got, status := getTask(t, h, "/", "a"); status != http.StatusOK || !reflect.DeepEqual(got, want) {
		t.Errorf("Get of a task that never ran: %d %s, want %s", status, got, want)
	}
	if tasks := listTasks(t, h, "/"); len(tasks) != 1 || !reflect.DeepEqual(tasks[0], want) {
		t.Errorf("List of a task that never ran: %v, want %s", tasks, want)
	}
}

// stopFails is a manager whose stop of a slice fails, so the slice of a Start
// that failed stays.
type stopFails struct{ *fakeManager }

func (m stopFails) Start(context.Context, string, string, string, Command) error {
	return errors.New("the unit does not start")
}

func (m stopFails) Stop(context.Context, string) error { return errors.New("the bus said no") }

// A Start whose unit does not start, and whose slice the Runner then cannot
// stop, leaves the slice. The files of the task stay with it, so the same
// Runner reads a task that never ran too.
func TestAStartThatLeavesItsSliceIsFailed(t *testing.T) {
	r, f, _ := outputRunnerAt(t)
	mkdirs(t, r.Realms, "a")
	r.Manager = stopFails{f}
	h := service.Handler(r.Services()...)
	if w := call(t, h, "/"+WriteService+"/Start", `{"id":"a","image":"localhost/i"}`, nil); w.Code == http.StatusOK {
		t.Fatal("the Start whose unit did not start answered 200")
	}
	want := taskJSON{ID: "a", State: "failed", Reason: "tether"}
	if got, status := getTask(t, h, "/", "a"); status != http.StatusOK || !reflect.DeepEqual(got, want) {
		t.Errorf("Get of a task that never ran: %d %s, want %s", status, got, want)
	}
}

// A stop whose mark cannot be written, as on a full disk, is a stop all the
// same for the Runner that made it: the task is stopped, and not failed by
// itself.
func TestAStopWhoseMarkCannotBeWrittenIsAStop(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a directory of mode 0500")
	}
	r, _, out := outputRunnerAt(t)
	h := service.Handler(r.Services()...)
	mkdirs(t, r.Realms, "a")
	call(t, h, "/"+WriteService+"/Start", `{"id":"a","image":"localhost/i"}`, &struct{}{})
	if err := os.Chmod(out, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(out, 0o700) })
	if !stopTask(t, h, "/", "a") {
		t.Fatal("a stop that landed is not done")
	}
	if _, err := os.Lstat(out + "/a" + stoppedSuffix); !os.IsNotExist(err) {
		t.Fatalf("the mark was written: %v", err)
	}
	want := taskJSON{ID: "a", State: "stopped", ExitCode: intp(137), Reason: "stopped"}
	if got, status := getTask(t, h, "/", "a"); status != http.StatusOK || !reflect.DeepEqual(got, want) {
		t.Errorf("Get after the stop: %d %s, want %s", status, got, want)
	}
}
