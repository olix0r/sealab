package runner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// listHook is a manager whose List gives what during makes of the fake's
// listing, while during is set. It gives a listing that lacks live units
// while a reload is marked. systemd gives none such, as it answers no call
// while it reloads; these tests hold the watch to the harder case.
type listHook struct {
	*fakeManager
	mu     sync.Mutex
	during func(units []Unit) []Unit
}

func (l *listHook) List(ctx context.Context, patterns ...string) ([]Unit, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	units, err := l.fakeManager.List(ctx, patterns...)
	if l.during != nil {
		units = l.during(units)
	}
	return units, err
}

func (l *listHook) set(during func(units []Unit) []Unit) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.during = during
}

// without returns units without the units of the realm at p.
func without(units []Unit, p string) []Unit {
	return slices.DeleteFunc(slices.Clone(units), func(u Unit) bool {
		return u.Name == unitOf(p) || u.Name == sliceUnitOf(p)
	})
}

// latest returns the channel of the Runner's latest subscription.
func (w *fakeWatcher) latest() chan Change {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.last
}

// removedIn returns the ids of the events removed among evs.
func removedIn(evs []Event) []string {
	var ids []string
	for _, e := range evs {
		if e.State == StateRemoved {
			ids = append(ids, e.ID)
		}
	}
	return ids
}

// waitRemoved reads the events after from until the event removed of id, and
// returns every event that it read.
func waitRemoved(t *testing.T, r *Runner, from WaitOutput, id string) []Event {
	t.Helper()
	h := service.Handler(r.Services()...)
	var all []Event
	cursor := from.Cursor
	deadline := time.Now().Add(5 * time.Second)
	for !slices.Contains(removedIn(all), id) {
		if time.Now().After(deadline) {
			t.Fatalf("no event removed of %s; events %s", id, showEvents(all))
		}
		out := waitAs(t, h, "/", WaitInput{Cursor: cursor, TimeoutSeconds: 1})
		all = append(all, out.Events...)
		cursor = out.Cursor
	}
	return all
}

// A Runner that starts while systemd reloads must not remove the output of a
// task that lives. The Runner sweeps the output only with a listing that no
// reload overlapped.
// Here the Runner subscribes during the reload, and the reload ends while the
// Runner lists.
func TestARunnerThatStartsDuringAReloadKeepsTheOutputOfATaskThatLives(t *testing.T) {
	f := newFake()
	f.add("/a", `sealab task "a"`, "active")
	m := &listHook{fakeManager: f}
	w := newFakeWatcher()
	out := t.TempDir()
	r := &Runner{PodmanSocket: m.service(t), Manager: m, Realms: t.TempDir(), Watcher: w, Output: out}
	printed(t, out, "a", []byte("hello\n"))
	printed(t, out, "gone", []byte("of a task that is gone\n"))
	m.set(func(units []Unit) []Unit {
		// The reload ends while this listing runs, once the Runner
		// has subscribed.
		if ch := w.latest(); ch != nil {
			no := false
			ch <- Change{Reloading: &no}
			m.during = nil
		}
		return without(units, "/a")
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startRunner(ctx, t, r)
	w.next(t)
	waitUntil(t, func() bool {
		_, err := os.Lstat(filepath.Join(out, "gone"))
		return os.IsNotExist(err)
	})
	if _, err := os.Lstat(filepath.Join(out, "a")); err != nil {
		t.Fatalf("the output of a task that lives is gone: %v", err)
	}
}

// Two reloads in a row: the second begins while the Runner lists after the
// first, and that listing lacks a task that runs. The task makes no event
// removed, and the Runner reconciles after the second reload. A slice that
// is gone after it still makes its event.
func TestTwoReloadsInARowRemoveNoTask(t *testing.T) {
	f := newFake()
	f.add("/a", `sealab task "a"`, "active")
	f.add("/d", `sealab task "d"`, "")
	m := &listHook{fakeManager: f}
	w := newFakeWatcher()
	r := &Runner{PodmanSocket: m.service(t), Manager: m, Realms: t.TempDir(), Watcher: w}
	h := service.Handler(r.Services()...)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Watch(ctx)
	ch := w.next(t)
	waitUntil(t, func() bool { return call(t, h, waitPath, `{}`, nil).Code == 200 })
	from := waitAs(t, h, "/", WaitInput{})
	yes, no := true, false
	reload := func() {
		ch <- Change{Reloading: &yes}
		for _, p := range []string{"/a", "/d"} {
			ch <- Change{Unit: unitOf(p), Removed: true}
			ch <- Change{Unit: sliceUnitOf(p), Removed: true}
		}
	}
	reload()
	m.set(func(units []Unit) []Unit {
		// The second reload begins while the Runner lists after the
		// first.
		ch <- Change{Reloading: &yes}
		m.during = nil
		return without(units, "/a")
	})
	ch <- Change{Reloading: &no}
	waitUntil(t, func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.during == nil
	})
	for _, p := range []string{"/a", "/d"} {
		ch <- Change{Unit: unitOf(p), Removed: true}
		ch <- Change{Unit: sliceUnitOf(p), Removed: true}
	}
	m.mu.Lock()
	delete(f.units, sliceUnitOf("/d"))
	m.mu.Unlock()
	ch <- Change{Reloading: &no}
	if got := removedIn(waitRemoved(t, r, from, "d")); !slices.Equal(got, []string{"d"}) {
		t.Fatalf("removed %v after two reloads, want d alone", got)
	}
	var a Task
	callAs(t, h, "/", "/"+ReadService+"/Get", `{"id":"a"}`, &a)
	if a.State != StateRunning {
		t.Fatalf("after two reloads, a is %q", a.State)
	}
}

// A subscription that breaks during a reload: the next one begins in the
// reload, and its first listing lacks a task that runs. The reload ends while
// the Runner lists. The task makes no event removed.
func TestASubscriptionLostDuringAReloadRemovesNoTask(t *testing.T) {
	f := newFake()
	f.add("/a", `sealab task "a"`, "active")
	f.add("/d", `sealab task "d"`, "")
	m := &listHook{fakeManager: f}
	w := newFakeWatcher()
	r := &Runner{PodmanSocket: m.service(t), Manager: m, Realms: t.TempDir(), Watcher: w}
	h := service.Handler(r.Services()...)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Watch(ctx)
	ch := w.next(t)
	waitUntil(t, func() bool { return call(t, h, waitPath, `{}`, nil).Code == 200 })
	from := waitAs(t, h, "/", WaitInput{})
	yes := true
	ch <- Change{Reloading: &yes}
	m.set(func(units []Unit) []Unit {
		if ch := w.latest(); ch != nil {
			// The reload ends while this listing runs; the slice of
			// /d did not come back.
			no := false
			ch <- Change{Reloading: &no}
			delete(f.units, sliceUnitOf("/d"))
			delete(f.units, unitOf("/d"))
			m.during = nil
		}
		return without(without(units, "/a"), "/d")
	})
	w.mu.Lock()
	w.last = nil
	w.mu.Unlock()
	close(ch)
	w.next(t)
	if got := removedIn(waitRemoved(t, r, from, "d")); !slices.Equal(got, []string{"d"}) {
		t.Fatalf("removed %v after the subscription came back, want d alone", got)
	}
}

// A task that handles a stop and exits with status 0 is stopped with exit
// status 0. systemd unloads its unit at once, so only the Runner saw the
// status, and the next Runner still gives it.
func TestTheStatusOfAStoppedTaskThatExitedCleanSurvivesARestart(t *testing.T) {
	r, _, f, out := outputRunner(t, 0)
	f.add("/a", "sealab task", "active")
	runs(r, "/a")
	r.Manager = &cleanStop{fakeManager: f, r: r}
	h := service.Handler(r.Services()...)
	var stopped stopOutput
	call(t, h, "/"+WriteService+"/Stop", `{"id":"a"}`, &stopped)
	var before Task
	call(t, h, "/"+ReadService+"/Get", `{"id":"a"}`, &before)
	if before.State != StateStopped || before.ExitCode == nil || *before.ExitCode != 0 {
		t.Fatalf("before the restart: %+v", before)
	}
	r2 := &Runner{PodmanSocket: f.service(t), Manager: f, Podman: "/usr/bin/podman", Realms: r.Realms, Output: out}
	var after Task
	call(t, service.Handler(r2.Services()...), "/"+ReadService+"/Get", `{"id":"a"}`, &after)
	if after.State != StateStopped || after.ExitCode == nil || *after.ExitCode != 0 || after.Reason != ReasonStopped {
		t.Fatalf("after the restart: %+v, want stopped with exit status 0", after)
	}
}

// cleanStop is a manager whose StopServices ends each running task with
// status 0, as a task that handles SIGTERM does: the log sees the status, and
// systemd unloads the unit.
type cleanStop struct {
	*fakeManager
	r *Runner
}

func (c *cleanStop) StopServices(_ context.Context, stem string) error {
	for name, u := range c.units {
		if u.Active == "active" && (name == stem+serviceSuffix) {
			p, _, _ := names{}.parseUnit(name)
			ends(c.r, p.String(), cldExited, 0, "inactive")
			delete(c.units, name)
		}
	}
	return nil
}
