package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/godbus/dbus/v5"
	"tangled.org/olix0r.net/sealab/service"
)

// These tests count what one listing asks of the stand-in bus.

const managerCgroup = "/user.slice/user-1.slice/user@1.service"

// costBus is a stand-in bus whose Systemd reads a cgroup tree of its own, and a
// Runner that lists through it.
func costBus(t *testing.T) (*wireBus, *Systemd, *Runner) {
	t.Helper()
	b, s := newWireBus(t)
	b.setCgroup(managerCgroup)
	s.Cgroup = t.TempDir()
	return b, s, &Runner{Manager: s, Podman: "/usr/bin/podman", Realms: t.TempDir(), Output: t.TempDir()}
}

// taskUnits returns the slice and the unit of the task id, the unit in state.
func taskUnits(id, state string) []listedUnit {
	unit := func(suffix, state string) listedUnit {
		name := "sealab-realm-" + id + suffix
		return listedUnit{Name: name, Description: "sealab task", Load: "loaded", Active: state, Path: dbus.ObjectPath("/unit/" + id + suffix[1:]), JobPath: "/"}
	}
	return []listedUnit{unit(".slice", "active"), unit(".service", state)}
}

// shownCode writes an exit code for a message.
func shownCode(code *int) string {
	if code == nil {
		return "none"
	}
	return fmt.Sprint(*code)
}

// cgroupFiles writes the files of the cgroup below the manager's, at group.
func cgroupFiles(t *testing.T, s *Systemd, group string, files map[string]string) {
	t.Helper()
	dir := filepath.Join(s.Cgroup, managerCgroup, group)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func costList(t *testing.T, r *Runner) []Task {
	t.Helper()
	var out struct{ Tasks []Task }
	callAs(t, service.Handler(r.Services()...), "/", "/sealab.runner.Read/List", `{"usage":true}`, &out)
	return out.Tasks
}

// A listing of running tasks reads their usage from the cgroup tree. It asks
// systemd only for the control group of the manager, and only once.
func TestAListingOfRunningTasksAsksSystemdForTheManagersCgroupAlone(t *testing.T) {
	const n = 130
	b, s, r := costBus(t)
	var units []listedUnit
	for i := range n {
		id := fmt.Sprintf("t%d", i)
		units = append(units, taskUnits(id, "active")...)
		cgroupFiles(t, s, "sealab.slice/sealab-realm.slice/sealab-realm-"+id+".slice/sealab-realm-"+id+".service", map[string]string{
			"memory.stat": "anon 100\nfile 900\nfile_mapped 20\n",
			"cpu.stat":    "usage_usec 7\nuser_usec 5\n",
		})
	}
	b.set(units...)
	for _, want := range []int{1, 0} {
		tasks := costList(t, r)
		if got := b.asked(); got != want {
			t.Errorf("a listing of %d running tasks asks %d properties, want %d", n, got, want)
		}
		if len(tasks) != n {
			t.Fatalf("%d tasks, want %d", len(tasks), n)
		}
		for _, task := range tasks {
			if task.MemoryBytes == nil || *task.MemoryBytes != 120 || task.CPUUsec == nil || *task.CPUUsec != 7 {
				t.Fatalf("task %s has %s, want memory 120 cpu_usec 7", task.ID, shownUsage(Usage{task.MemoryBytes, task.CPUUsec}))
			}
		}
	}
}

// The end of a failed unit does not change, so only its first listing reads it.
func TestAListingReadsTheEndOfAFailedTaskOnce(t *testing.T) {
	const n = 130
	b, _, r := costBus(t)
	var units []listedUnit
	for i := range n {
		u := taskUnits(fmt.Sprintf("t%d", i), "failed")
		b.setEnd(u[1].Path, cldExited, 3)
		units = append(units, u...)
	}
	b.set(units...)
	for _, want := range []int{2 * n, 0} {
		tasks := costList(t, r)
		if got := b.asked(); got != want {
			t.Errorf("a listing of %d failed tasks asks %d properties, want %d", n, got, want)
		}
		for _, task := range tasks {
			if task.ExitCode == nil || *task.ExitCode != 3 {
				t.Fatalf("task %s has the exit code %s, want 3", task.ID, shownCode(task.ExitCode))
			}
		}
	}
}

// The end that a listing keeps is the end of one run of one unit. A listing
// that shows the unit in another state, or not at all, forgets it, and so does
// a Start. A listing of other names keeps it.
func TestAnEndIsKeptWhileItsUnitStaysFailed(t *testing.T) {
	ctx := context.Background()
	b, s, _ := costBus(t)
	failed := taskUnits("a", "failed")[1]
	active := taskUnits("a", "active")[1]
	list := func(pattern string, status int32) {
		t.Helper()
		units, err := s.List(ctx, pattern)
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range units {
			if u.Active == "failed" && (u.ExitCode == nil || *u.ExitCode != int(status)) {
				t.Errorf("%s has the exit code %s, want %d", u.Name, shownCode(u.ExitCode), status)
			}
		}
	}
	const all = "sealab-realm-*"
	for i, c := range []struct {
		what   string
		change func()
	}{
		{"it was active", func() { b.set(active); list(all, 0) }},
		{"it was gone", func() { b.set(); list(all, 0) }},
		{"a Start", func() {
			if err := s.Start(ctx, failed.Name, "sealab-realm-a.slice", "sealab task", Command{Argv: []string{"/bin/true"}}); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		status := int32(2*i + 1)
		b.setEnd(failed.Path, cldExited, status)
		b.set(failed)
		list(all, status)
		c.change()
		status++
		b.setEnd(failed.Path, cldExited, status)
		b.set(failed)
		b.asked()
		list(all, status)
		if got := b.asked(); got != 2 {
			t.Errorf("after %s: the listing asks %d properties, want 2", c.what, got)
		}
		b.set()
		list(all, 0)
	}
	b.set(failed)
	list(all, b.ends[failed.Path][1])
	b.asked()
	list("sealab-realm-b.*", 0)
	list(all, b.ends[failed.Path][1])
	if got := b.asked(); got != 0 {
		t.Errorf("after a listing of other names: the listing asks %d properties, want 0", got)
	}
}

// A listing can read the end of a run, and a Start of the name can begin before
// the listing keeps it. That end is not the end of the new run.
func TestAnEndReadAcrossAStartIsNotKept(t *testing.T) {
	ctx := context.Background()
	b, s, _ := costBus(t)
	failed := taskUnits("a", "failed")[1]
	b.setEnd(failed.Path, cldExited, 3)
	b.set(failed)
	read, started := make(chan struct{}), make(chan struct{})
	gets := 0
	b.mu.Lock()
	b.held = func(member string) <-chan struct{} {
		if member != "Get" {
			return nil
		}
		// The second Get is of ExecMainStatus, the last one of an end.
		if gets++; gets != 2 {
			return nil
		}
		close(read)
		return started
	}
	b.mu.Unlock()
	list := func() *int {
		units, err := s.List(ctx, "sealab-realm-*")
		if err != nil || len(units) != 1 {
			t.Error(units, err)
			return nil
		}
		return units[0].ExitCode
	}
	first := make(chan struct{})
	go func() {
		defer close(first)
		list()
	}()
	<-read
	err := s.Start(ctx, failed.Name, "sealab-realm-a.slice", "sealab task", Command{Argv: []string{"/bin/true"}})
	b.setEnd(failed.Path, cldExited, 4)
	close(started)
	<-first
	if err != nil {
		t.Fatal(err)
	}
	if code := list(); code == nil || *code != 4 {
		t.Errorf("the new run has the exit code %s, want 4", shownCode(code))
	}
}

// A unit can be failed with no ExecMainCode yet, so a listing does not keep
// that. It keeps a signal's end, which has no exit status.
func TestAListingKeepsNoEndThatSystemdHasNotRecorded(t *testing.T) {
	ctx := context.Background()
	b, s, _ := costBus(t)
	failed := taskUnits("a", "failed")[1]
	b.set(failed)
	list := func() *int {
		t.Helper()
		units, err := s.List(ctx, "sealab-realm-*")
		if err != nil || len(units) != 1 {
			t.Fatal(units, err)
		}
		return units[0].ExitCode
	}
	list()
	const killed = 2
	b.setEnd(failed.Path, killed, 9)
	b.asked()
	if code, got := list(), b.asked(); code != nil || got != 1 {
		t.Errorf("a killed unit: the exit code %s after %d Gets, want none after 1", shownCode(code), got)
	}
	if code, got := list(), b.asked(); code != nil || got != 0 {
		t.Errorf("a killed unit again: the exit code %s after %d Gets, want none after 0", shownCode(code), got)
	}
}
