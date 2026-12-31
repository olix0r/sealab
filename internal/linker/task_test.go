package linker

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// The tests of this file hold the Linker to the Runner's life of a task: a
// task that a stop ended is stopped, a removal is an event, and the Runner
// ends a task with Stop and clears it with Remove.

// A task ends when the Runner says that it is stopped, as it does for exited
// and failed, and stays.
func TestTheWatchEndsATaskThatIsStopped(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, watching)
	id := startTask(t, rootCaller(l), "")
	holding(t, fr)
	endRun(fr, id, runner.StateStopped, ptr(137))
	fr.emit(runner.Event{ID: id, State: runner.StateStopped, ExitCode: ptr(137), Reason: runner.ReasonStopped})
	waitClosed(t, dir, id)
	if !listed(fr, id) {
		t.Fatal("the stopped task is gone")
	}
}

// A task that the Runner removes, and that no Remove of the Linker's took,
// ends, lost, and stays, as when an operator stops the slices.
func TestTheWatchEndsATaskThatIsRemovedAsLost(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, watching)
	id := startTask(t, rootCaller(l), "")
	holding(t, fr)
	fr.forget(id)
	fr.emit(runner.Event{ID: id, State: runner.StateRemoved})
	waitClosed(t, dir, id)
	wantLost(t, l, rootCaller(l), id)
}

// A reconcile and a restore end a task that the Runner lists as stopped.
func TestAReconcileAndARestoreEndATaskThatIsStopped(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, nil)
	a := startTask(t, rootCaller(l1), "")
	b := startTask(t, rootCaller(l1), "")
	endRun(fr, a, runner.StateStopped, ptr(137))
	reconciled(t, l1)
	wantClosed(t, dir, a)
	wantOpen(t, dir, b)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	endRun(fr, b, runner.StateStopped, nil)
	l2 := relink(t, fr, l1, nil)
	l2.cascade.Wait()
	wantClosed(t, dir, b)
	for _, id := range []string{a, b} {
		if shown := callOK(t, rootCaller(l2), taskSvc+"/Show", `{"task":"`+id+`"}`); shown["state"] != runner.StateStopped {
			t.Fatalf("%s shows %v", id, shown)
		}
	}
}

// tinyManager stands in for systemd behind a real Runner: a slice holds the
// units whose names start with its stem.
type tinyManager struct {
	mu     sync.Mutex
	units  map[string]runner.Unit
	limits map[string]runner.Slice
}

func (m *tinyManager) StartSlice(_ context.Context, name string, s runner.Slice) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.units[name]; ok {
		return runner.ErrExists
	}
	m.units[name] = runner.Unit{Name: name, Description: s.Description, Active: "active"}
	if m.limits == nil {
		m.limits = map[string]runner.Slice{}
	}
	m.limits[name] = runner.Slice{MemoryMax: s.MemoryMax, TasksMax: s.TasksMax, CPUMax: s.CPUMax}
	return nil
}

func (m *tinyManager) SliceLimits(_ context.Context, name string) (runner.Slice, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.units[name]; !ok {
		return runner.Slice{}, runner.ErrNoUnit
	}
	return m.limits[name], nil
}

func (m *tinyManager) SetSliceLimits(_ context.Context, name string, s runner.Slice) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.units[name]; !ok {
		return runner.ErrNoUnit
	}
	m.limits[name] = runner.Slice{MemoryMax: s.MemoryMax, TasksMax: s.TasksMax, CPUMax: s.CPUMax}
	return nil
}

func (m *tinyManager) Start(_ context.Context, unit, _, description string, _ runner.Command) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.units[unit]; ok {
		return runner.ErrExists
	}
	m.units[unit] = runner.Unit{Name: unit, Description: description, Active: "active"}
	return nil
}

func (m *tinyManager) List(_ context.Context, patterns ...string) ([]runner.Unit, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []runner.Unit
	for name, u := range m.units {
		for _, p := range patterns {
			if ok, _ := path.Match(p, name); ok {
				out = append(out, u)
				break
			}
		}
	}
	return out, nil
}

// Ask answers that the host can run sealab-tether, and an empty list to every
// other ask.
func (m *tinyManager) Ask(_ context.Context, _ string, argv []string) ([]byte, error) {
	if argv[len(argv)-1] == "/opt/sealab-tether" {
		return []byte("yes\n"), nil
	}
	return []byte("[]"), nil
}

func (m *tinyManager) Usage(context.Context, []runner.Unit) map[string]runner.Usage { return nil }

// Read answers nothing.
func (m *tinyManager) Read(context.Context, string, []string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}

// noImages serves a stand-in of podman's service of a host that has no image,
// and returns its socket.
func noImages(t *testing.T) string {
	t.Helper()
	path := filepath.Join(shortDir(t), "p.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"cause":"image not known","response":404}`)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return path
}

func (m *tinyManager) StopServices(_ context.Context, stem string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.units[stem+".slice"]; !ok {
		return runner.ErrNoUnit
	}
	for name, u := range m.units {
		if strings.HasSuffix(name, ".service") && (name == stem+".service" || strings.HasPrefix(name, stem+"-")) && u.Active == "active" {
			u.Active, u.ExitCode = "failed", ptr(137)
			m.units[name] = u
		}
	}
	return nil
}

func (m *tinyManager) Stop(_ context.Context, stem string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.units[stem+".slice"]; !ok {
		return runner.ErrNoUnit
	}
	for name := range m.units {
		if name == stem+".slice" || name == stem+".service" || strings.HasPrefix(name, stem+"-") {
			delete(m.units, name)
		}
	}
	return nil
}

// The client's Stop ends a task in the real Runner and leaves it, and its
// Remove clears it.
func TestRunnerClientStopsAndRemovesATaskOfTheRunner(t *testing.T) {
	realms := t.TempDir()
	if err := os.Mkdir(filepath.Join(realms, "k3v9x2ma"), 0o700); err != nil {
		t.Fatal(err)
	}
	r := &runner.Runner{Manager: &tinyManager{units: map[string]runner.Unit{}}, Podman: "/usr/bin/podman", Realms: realms, Output: t.TempDir(), SealabTether: "/opt/sealab-tether", PodmanSocket: noImages(t)}
	socket := filepath.Join(shortDir(t), "r.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- service.ServeUnix(ctx, socket, &http.Server{Handler: service.Handler(r.Services()...)})
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})
	c := NewRunnerClient(socket, nil)
	waitFor(t, func() bool { _, err := c.List(ctx, service.RootPath(), false); return err == nil })
	if err := c.Start(ctx, service.RootPath(), runner.StartInput{ID: "k3v9x2ma", Image: "localhost/i"}); err != nil {
		t.Fatal(err)
	}
	tasks, err := c.List(ctx, service.RootPath(), false)
	if err != nil || len(tasks) != 1 || tasks[0].ID != "k3v9x2ma" || tasks[0].State != runner.StateRunning {
		t.Fatalf("List after the start: %v, %v", tasks, err)
	}
	var e *service.Error
	if err := c.Remove(ctx, service.RootPath(), "k3v9x2ma"); !errors.As(err, &e) || e.Code != service.InvalidArgument {
		t.Fatalf("a removal of a task that runs: %v, want invalid_argument", err)
	}
	if done, err := c.Stop(ctx, service.RootPath(), "k3v9x2ma"); err != nil || !done {
		t.Fatalf("Stop: %v %v", done, err)
	}
	if got, err := c.Get(ctx, service.RootPath(), "k3v9x2ma", false); err != nil || got.State != runner.StateStopped {
		t.Fatalf("Get after the stop: %+v, %v", got, err)
	}
	if err := c.Remove(ctx, service.RootPath(), "k3v9x2ma"); err != nil {
		t.Fatal(err)
	}
	if tasks, err := c.List(ctx, service.RootPath(), false); err != nil || len(tasks) != 0 {
		t.Fatalf("List after the removal: %v, %v", tasks, err)
	}
	if _, err := c.Stop(ctx, service.RootPath(), "k3v9x2ma"); !errors.As(err, &e) || e.Code != service.NotFound {
		t.Fatalf("a stop after the removal: %v, want not_found", err)
	}
}
