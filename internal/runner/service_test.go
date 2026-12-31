package runner

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// queried is a Runner on a fake manager whose podman's service is at a path
// where nothing serves yet, and the Runner's log.
func queried(t *testing.T) (r *Runner, f *fakeManager, log *bytes.Buffer) {
	t.Helper()
	f, log = newFake(), &bytes.Buffer{}
	realms := t.TempDir()
	if err := os.Mkdir(filepath.Join(realms, "ef56"), 0o700); err != nil {
		t.Fatal(err)
	}
	f.realms = realms
	r = &Runner{Manager: f, Podman: "/usr/bin/podman", PodmanSocket: socketPath(t), Realms: realms, Output: t.TempDir(), Log: slog.New(slog.NewTextHandler(log, nil))}
	return r, f, log
}

const startClient = `{"id":"ef56","image":"localhost/client:dev","volumes":[{"name":"team.src","path":"/vol/src"}]}`

// The lists of volumes and the inspection of the image are queries of podman's
// service, and no unit makes one.
func TestStartAsksPodmansService(t *testing.T) {
	r, f, _ := queried(t)
	serveAt(t, r.PodmanSocket, f.podmanAPI())
	f.asked = listed
	call(t, service.Handler(r.Services()...), "/sealab.runner.Write/Start", startClient, &struct{}{})
	got := slices.Sorted(slices.Values(f.queries))
	want := []string{"/images/localhost/client:dev/json", "/volumes/json label=sealab.realm", "/volumes/json label=sealab.volume"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the service got %q, want %q", got, want)
	}
	for _, argv := range f.asks {
		if argv[0] == "/usr/bin/podman" {
			t.Errorf("a unit asked %q", argv)
		}
	}
}

// While the service is down, a call that needs a query gets unavailable with
// the service's name, no unit asks in its place, and the log says so once for
// each time that the service is lost.
func TestADeadServiceGivesUnavailableAndNoUnit(t *testing.T) {
	r, f, log := queried(t)
	h := service.Handler(r.Services()...)
	down := func() {
		t.Helper()
		for path, body := range map[string]string{
			"/sealab.runner.Read/Volumes":       `{}`,
			"/sealab.runner.Write/Start":        startClient,
			"/sealab.runner.Write/MakeVolume":   `{"name":"team.new"}`,
			"/sealab.runner.Write/RemoveVolume": `{"name":"team.src"}`,
			"/sealab.runner.Write/Remove":       `{"id":"ab99"}`,
		} {
			w := call(t, h, path, body, nil)
			wantCode(t, w, service.Unavailable)
			if !strings.Contains(w.Body.String(), "sealab-podman.service") {
				t.Errorf("%s: the refusal names no service: %s", path, w.Body)
			}
		}
		w := call(t, h, "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev"}`, nil)
		wantCode(t, w, service.Unavailable)
	}
	down()
	down()
	for _, argv := range append(f.asks, f.imageAsks...) {
		if argv[0] == "/usr/bin/podman" {
			t.Errorf("a unit asked %q", argv)
		}
	}
	if len(f.started) != 0 {
		t.Errorf("the Runner started %v", f.started)
	}
	if n := strings.Count(log.String(), "sealab-podman.service"); n != 1 {
		t.Errorf("the log names the service %d times, want once: %s", n, log)
	}
	f.asked = listed
	stop := serveAt(t, r.PodmanSocket, f.podmanAPI())
	call(t, h, "/sealab.runner.Read/Volumes", `{}`, &volumesOutput{})
	stop()
	down()
	if n := strings.Count(log.String(), "sealab-podman.service"); n != 2 {
		t.Errorf("after a second loss the log names the service %d times, want twice: %s", n, log)
	}
}

// A service that is lost after the lists of volumes gives the list of the
// containers of a volume unavailable too.
func TestALossBeforeTheListOfContainersIsUnavailable(t *testing.T) {
	r, f, _ := queried(t)
	f.asked = listed
	stop := serveAt(t, r.PodmanSocket, f.podmanAPI())
	f.arrived = func(kind string) (int, string, bool) {
		// "" is the kind of the list of containers.
		if kind == "" {
			stop()
		}
		return 0, "", false
	}
	w := call(t, service.Handler(r.Services()...), "/sealab.runner.Write/RemoveVolume", `{"name":"team.src"}`, nil)
	wantCode(t, w, service.Unavailable)
	if len(f.asks) != 0 {
		t.Errorf("a unit ran: %q", f.asks)
	}
}

// A 404 of a route is not podman's word that an image is missing, as from a
// service of a version that has no such route. No error of the service is.
func TestAnErrorOfTheServiceIsNoMissingImage(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		body   string
		code   string
	}{
		"no route": {http.StatusNotFound, "Not Found", service.Internal},
		// podman's cause for a failure of its storage, with the same 404.
		"a failed lookup": {http.StatusNotFound, `{"cause":"input/output error","message":"input/output error","response":404}`, service.Internal},
		"a failure":       {http.StatusInternalServerError, `{"cause":"broken","message":"broken","response":500}`, service.Internal},
		"not JSON":        {http.StatusOK, "OK", service.Internal},
		"a missing image": {http.StatusNotFound, noImage, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r, f, _ := queried(t)
			serveAt(t, r.PodmanSocket, f.podmanAPI())
			f.inspect = func(string) (int, string) { return c.status, c.body }
			w := call(t, service.Handler(r.Services()...), "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev"}`, nil)
			if c.code == "" {
				// podman says at the start that the image is missing.
				if w.Code != http.StatusOK || len(f.started) != 1 {
					t.Errorf("the start: %d %s", w.Code, w.Body)
				}
				return
			}
			wantCode(t, w, c.code)
			if len(f.started) != 0 {
				t.Errorf("the Runner started %v", f.started)
			}
		})
	}
}

// A service that takes a query and gives no answer counts as no answer after a
// bound.
func TestAServiceThatHangsIsUnavailable(t *testing.T) {
	r, _, log := queried(t)
	release := make(chan struct{})
	serveAt(t, r.PodmanSocket, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer close(release)
	r.queryBound = 100 * time.Millisecond
	h := service.Handler(r.Services()...)
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- call(t, h, "/sealab.runner.Read/Volumes", `{}`, nil) }()
	select {
	case w := <-answer:
		if !strings.Contains(w.Body.String(), "sealab-podman.service") {
			t.Errorf("the refusal names no service: %s", w.Body)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the query has no bound")
	}
	if n := strings.Count(log.String(), "sealab-podman.service"); n != 1 {
		t.Errorf("the log names the service %d times, want once: %s", n, log)
	}
}

// A Runner that cannot read its image sealab, because the service is dead or
// hangs, says so, and gives no advice on the image, which can be there.
func TestFindSealabImageBlamesTheServiceThatDoesNotAnswer(t *testing.T) {
	for name, hangs := range map[string]bool{"dead": false, "hangs": true} {
		t.Run(name, func(t *testing.T) {
			r, _, _ := queried(t)
			r.SealabImage = "localhost/sealab:dev"
			if hangs {
				release := make(chan struct{})
				serveAt(t, r.PodmanSocket, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
				defer close(release)
				r.queryBound = 100 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			err := r.FindSealabImage(ctx)
			want := "the Runner cannot read the image localhost/sealab:dev: podman's service, sealab-podman.service, does not answer on its socket"
			if err == nil || err.Error() != want {
				t.Errorf("FindSealabImage = %v, want %q", err, want)
			}
		})
	}
}

// The inspection of podman's service gives each part of an image that a start
// reads.
func TestReadImageReadsTheInspection(t *testing.T) {
	r, f, _ := queried(t)
	serveAt(t, r.PodmanSocket, f.podmanAPI())
	f.inspect = func(string) (int, string) {
		return http.StatusOK, `{"Id":"` + imageID + `","RootFS":{"Type":"layers","Layers":["sha256:1","sha256:2"]},"Config":{"User":"u","Env":["A=1"],"Entrypoint":["/e"],"Cmd":["c"],"WorkingDir":"/w","StopSignal":"SIGWINCH","Labels":{"devcontainer.metadata":"[]"}},"History":[]}`
	}
	got, err := r.readImage(context.Background(), "localhost/i")
	want := &taskImage{Layers: 2, Workdir: "/w", ID: imageID, User: "u", Label: "[]", StopSignal: "SIGWINCH", Env: []string{"A=1"}, Entrypoint: []string{"/e"}, Cmd: []string{"c"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("readImage = %+v, %v, want %+v", got, err, want)
	}
}

// The end of the caller's call is no loss of the service.
func TestACallThatEndsIsNoLossOfTheService(t *testing.T) {
	r, _, log := queried(t)
	release := make(chan struct{})
	serveAt(t, r.PodmanSocket, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := r.readImage(ctx, "localhost/i")
	if err == nil || log.Len() != 0 {
		t.Errorf("readImage = %v, log %q", err, log)
	}
}

// unitsOf is a fake manager that keeps the command of each Start, in which a
// unit of the name of the first busy Starts is there already.
type unitsOf struct {
	*fakeManager
	busy    int
	mu      sync.Mutex
	name    string
	command Command
	onStart func(Command)
}

func (u *unitsOf) Start(_ context.Context, unit, _, _ string, cmd Command) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.busy > 0 {
		u.busy--
		return ErrExists
	}
	u.name, u.command = unit, cmd
	if u.onStart != nil {
		u.onStart(cmd)
	}
	return nil
}

// StartPodman starts the service as a unit that systemd restarts, on a pipe
// that the Runner holds, and returns once the service answers. It waits for the
// unit of an earlier Runner to end.
func TestStartPodmanStartsTheServiceAndWaitsForIt(t *testing.T) {
	r, f, _ := queried(t)
	var served time.Time
	up := make(chan struct{})
	m := &unitsOf{fakeManager: f, busy: 2}
	m.onStart = func(Command) {
		go func() {
			defer close(up)
			time.Sleep(200 * time.Millisecond)
			served = time.Now()
			serveAt(t, r.PodmanSocket, f.podmanAPI())
		}()
	}
	r.Manager = m
	if err := r.StartPodman(context.Background()); err != nil {
		t.Fatal(err)
	}
	returned := time.Now()
	if m.name != "sealab-podman.service" {
		t.Fatalf("the unit %q, want sealab-podman.service", m.name)
	}
	<-up
	if returned.Before(served) {
		t.Error("StartPodman returned before the service answered")
	}
	want := []string{"/bin/sh", "-c", podmanServiceScript, "sh", "/usr/bin/podman", r.PodmanSocket}
	if !reflect.DeepEqual(m.command.Argv, want) || !m.command.Daemon || m.command.Stdin == nil {
		t.Errorf("the command %+v", m.command)
	}
}

// A service that never answers holds the start of the Runner for a bound
// alone, and a service that systemd does not start ends it with an error.
func TestStartPodmanIsBounded(t *testing.T) {
	r, f, log := queried(t)
	r.Manager = &unitsOf{fakeManager: f}
	r.podmanWait = 200 * time.Millisecond
	if err := r.StartPodman(context.Background()); err != nil || !strings.Contains(log.String(), "sealab-podman.service") {
		t.Errorf("StartPodman = %v, log %q", err, log)
	}
	r.Manager = &unitsOf{fakeManager: f, busy: 1 << 30}
	if err := r.StartPodman(context.Background()); !errors.Is(err, ErrExists) {
		t.Errorf("StartPodman over a unit that stays = %v", err)
	}
	r.PodmanSocket = "/" + strings.Repeat("x", maxSocketPath)
	if err := r.StartPodman(context.Background()); err == nil || !strings.Contains(err.Error(), "--output") {
		t.Errorf("StartPodman on a path that no socket binds = %v", err)
	}
}

// systemd takes the unit of the service for ready at its start, and starts it
// again after each failure, with no limit.
func TestTheUnitOfADaemonRestartsAfterAFailure(t *testing.T) {
	got := map[string]any{}
	for _, p := range serviceProps("app.slice", "d", Command{Argv: []string{"/bin/true"}, Daemon: true}) {
		got[p.Name] = p.Value.Value()
	}
	for name, want := range map[string]any{"Type": "exec", "Restart": "on-failure", "RestartUSec": uint64(1e6), "StartLimitIntervalUSec": uint64(0), "CollectMode": "inactive-or-failed"} {
		if got[name] != want {
			t.Errorf("%s = %v, want %v", name, got[name], want)
		}
	}
	if _, ok := got["NotifyAccess"]; ok {
		t.Error("the unit waits for a report")
	}
}

// runScript runs podmanServiceScript with a stand-in of podman, a script of
// body, and returns the command, the Runner's end of its standard input and the
// path of the socket.
func runScript(t *testing.T, body string) (cmd *exec.Cmd, hold *os.File, socket string) {
	t.Helper()
	socket = socketPath(t)
	podman := filepath.Join(filepath.Dir(socket), "podman")
	if err := os.WriteFile(podman, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	alive, hold, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command("/bin/sh", "-c", podmanServiceScript, "sh", podman, socket)
	cmd.Stdin = alive
	// A group of its own, as a unit's cgroup, so that the test can end the
	// processes that remain.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	alive.Close()
	t.Cleanup(func() {
		hold.Close()
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	})
	return cmd, hold, socket
}

// wait returns how cmd ended.
func wait(t *testing.T, cmd *exec.Cmd) *os.ProcessState {
	t.Helper()
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	select {
	case <-done:
		return cmd.ProcessState
	case <-time.After(10 * time.Second):
		t.Fatal("the script does not end")
		return nil
	}
}

// The service runs while the Runner holds the pipe, on the socket, to which
// the script gives mode 0600. When the Runner's end closes, as at every end of
// the Runner, SIGTERM ends the service, which systemd takes for a clean end. A
// service that fails ends with a failure, after which systemd starts it again.
func TestTheServiceEndsWithTheRunner(t *testing.T) {
	cmd, hold, socket := runScript(t, `[ "$1" = --version ] && exit 0
[ "$*" = "system service --time=0 unix://$(dirname "$0")/podman.sock" ] || exit 9
true >"$0.ran"; exec sleep 60
`)
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(filepath.Dir(socket), "podman.ran")); err == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the script did not run podman")
		}
	}
	// The script removed a socket of an earlier service before it ran podman.
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if info, err := os.Stat(socket); err == nil && info.Mode().Perm() == 0o600 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the socket does not get the mode 0600")
		}
	}
	hold.Close()
	if st := wait(t, cmd).Sys().(syscall.WaitStatus); !st.Signaled() || st.Signal() != syscall.SIGTERM {
		t.Errorf("the service ended with %v, want SIGTERM", cmd.ProcessState)
	}

	failed, _, _ := runScript(t, "[ \"$1\" = --version ] && exit 0\nexit 3\n")
	if st := wait(t, failed); st.ExitCode() != 3 {
		t.Errorf("a failed service ended with %v, want status 3", st)
	}
}

// A podman that cannot run, as with a wrong --podman, ends the unit cleanly
// when the Runner's end of the pipe closes, so that systemd does not start it
// again with no end. While the Runner holds the pipe, it is a failure.
func TestAServiceWithoutItsPodmanEndsWithTheRunner(t *testing.T) {
	for name, podman := range map[string]string{"missing": "/nonexistent/podman", "no program": "/etc/hostname"} {
		t.Run(name, func(t *testing.T) {
			// start runs the script, with the Runner's end of the pipe closed
			// at once or held until the end of the test.
			start := func(closed bool) *exec.Cmd {
				t.Helper()
				alive, hold, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				defer alive.Close()
				t.Cleanup(func() { hold.Close() })
				if closed {
					hold.Close()
				}
				cmd := exec.Command("/bin/sh", "-c", podmanServiceScript, "sh", podman, socketPath(t))
				cmd.Stdin = alive
				cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
				return cmd
			}
			ended := start(true)
			if st := wait(t, ended).Sys().(syscall.WaitStatus); !st.Signaled() || st.Signal() != syscall.SIGTERM {
				t.Errorf("after the Runner's end the script ended with %v, want SIGTERM", ended.ProcessState)
			}
			if st := wait(t, start(false)); st.ExitCode() <= 0 {
				t.Errorf("while the Runner runs the script ended with %v, want a failure", st)
			}
		})
	}
}
