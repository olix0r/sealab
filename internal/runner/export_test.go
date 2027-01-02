package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// This file gives the tests of package runner_test, which import the Linker,
// a Runner on the host under names of its own. The Linker imports this
// package, so a test that joins the two cannot be in package runner.
//
// The Runner runs as root of podman's user namespace, as the installed Runner
// does in its container: crun gives the file of the result of an attached task,
// or of a task with tethers, to the user of the container, and only there can
// the Runner read it for a task whose user is not root (output.go). The Runner of a test is therefore this
// test binary again, under "podman unshare", which serves a Runner in place of
// the tests when helperEnv is set: see TestMain.

// For the tests of podman's init in package runner_test.
var PodmanWithInit = podmanWithInit

const TestImage = testImage

// helperEnv holds the helperConfig of the Runner that the test binary serves.
const helperEnv = "SEALAB_TEST_RUNNER"

// helperConfig is what the Runner of a test is given.
type helperConfig struct {
	Base       string `json:"base"`
	Socket     string `json:"socket"`
	Podman     string `json:"podman"`
	Realms     string `json:"realms"`
	Output     string `json:"output"`
	SystemdCat string `json:"systemd_cat"`
	// SealabTether is the path of sealab-tether.
	SealabTether string `json:"sealab_tether"`
	// PodmanSocket is the path of the socket of podman's service.
	PodmanSocket string `json:"podman_socket"`
}

func TestMain(m *testing.M) {
	if v := os.Getenv(helperEnv); v != "" {
		if err := serveHelper(v); err != nil {
			fmt.Fprintln(os.Stderr, "the Runner of the test:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	// The run that unshared starts again leaves this to the run that
	// started it.
	if podman, err := exec.LookPath("podman"); err == nil && os.Getenv(unsharedEnv) == "" {
		if err := removeVolumesOfEndedRuns(podman); err != nil {
			fmt.Fprintln(os.Stderr, "the volumes of ended runs:", err)
		}
	}
	os.Exit(m.Run())
}

// serveHelper serves the Runner of the config v on its socket until its
// standard input ends. It serves only names of the form that randomNames
// gives: an empty base is the installed Runner's.
func serveHelper(v string) error {
	var c helperConfig
	if err := json.Unmarshal([]byte(v), &c); err != nil {
		return err
	}
	if !testBase.MatchString(c.Base) {
		return fmt.Errorf("the base %q is not of a test's names", c.Base)
	}
	if _, err := os.Lstat(c.Socket); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the socket %s exists already, or cannot be looked at: %v", c.Socket, err)
	}
	m, err := NewSystemd()
	if err != nil {
		return err
	}
	defer m.Close()
	r := &Runner{
		Manager:    m,
		Podman:     c.Podman,
		Realms:     c.Realms,
		Watcher:    m,
		Log:        slog.New(slog.NewTextHandler(os.Stderr, nil)),
		Output:     c.Output,
		SystemdCat: c.SystemdCat,

		SealabTether: c.SealabTether,
		PodmanSocket: c.PodmanSocket,
		names:        names{base: c.Base},
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		io.Copy(io.Discard, os.Stdin)
		cancel()
	}()
	if err := r.StartPodman(ctx); err != nil {
		return err
	}
	go r.Watch(ctx)
	srv := &http.Server{Handler: service.Handler(r.Services()...)}
	srv.RegisterOnShutdown(r.Close)
	return service.ServeUnix(ctx, c.Socket, srv)
}

// testBase is the form of the base that randomNames gives.
var testBase = regexp.MustCompile(`^` + testBasePattern + `$`)

// TestHost is a Runner on the real systemd user manager and podman, under
// names that no other test and no other run has, which serves on a socket.
type TestHost struct {
	// Podman is the path of podman on the host.
	Podman string
	m      *Systemd
	names  names
	// serve starts a Runner in place of the one that serves, and end ends
	// that one.
	serve func() error
	end   func() error
}

// Restart ends the Runner and starts another under the same names, on the same
// socket and directories, as a restart of the installed one does.
func (h *TestHost) Restart() error {
	if err := h.end(); err != nil {
		return err
	}
	return h.serve()
}

// NewTestHost serves a Runner on socket, with the realms directory realms
// and the output directory output, under names of its own, until the end of
// the test. Its log goes to log.
//
// It skips when SEALAB_TEST_TETHER is not set, when podman is missing, when
// podman holds no image of the name image, and when testManager skips: when /usr/bin/sleep, /usr/bin/false or
// /usr/bin/systemd-notify is missing, or the session bus cannot be reached.
// The check of the image comes before any cleanup and any process of the
// Runner, so that a missing image skips with nothing started.
//
// At the end of the test, also when it fails, it ends the Runner, stops the
// two top slices of its names, which ends every unit below them, and then
// removes each container and then each volume of its names by its exact
// name.
func NewTestHost(t *testing.T, image, socket, realms, output string, log io.Writer) *TestHost {
	t.Helper()
	program := testProgram(t)
	podman, err := exec.LookPath("podman")
	if err != nil {
		t.Skip("podman is missing")
	}
	if podman, err = filepath.Abs(podman); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command(podman, "image", "exists", image).Run(); err != nil {
		t.Skipf("the image %s is missing", image)
	}
	m := testManager(t)
	h := &TestHost{Podman: podman, m: m, names: randomNames(t)}
	removeVolumesAtEnd(t, podman, h.names)
	// This cleanup runs after the stop of the top slices: a container whose
	// unit still runs would be removed under its unit.
	t.Cleanup(func() {
		names, err := h.Containers()
		if err != nil {
			t.Errorf("cleanup: %v", err)
		}
		for _, name := range names {
			if out, err := exec.Command(podman, "rm", "--force", "--ignore", "--time=0", "--", name).CombinedOutput(); err != nil {
				t.Errorf("cleanup of the container %s: %v: %s", name, err, out)
			}
		}
	})
	stopTopsAtEnd(t, m, h.names)
	c := helperConfig{Base: h.names.baseName(), Socket: socket, Podman: podman, Realms: realms, Output: output, SealabTether: program, PodmanSocket: socketPath(t)}
	if cat, err := exec.LookPath("systemd-cat"); err == nil {
		c.SystemdCat = cat
	}
	config, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h.serve = func() error { return h.start(podman, self, socket, string(config), log) }
	h.end = func() error { return nil }
	t.Cleanup(func() {
		if err := h.end(); err != nil {
			t.Error(err)
		}
	})
	if err := h.serve(); err != nil {
		t.Fatal(err)
	}
	return h
}

// start runs the test binary at self as a Runner of config under "podman
// unshare", waits until it serves on socket, and sets h.end.
func (h *TestHost) start(podman, self, socket, config string, log io.Writer) error {
	cmd := exec.Command(podman, "unshare", self)
	cmd.Env = append(os.Environ(), helperEnv+"="+config)
	cmd.Stdout, cmd.Stderr = log, log
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	// ended closes when the podman that was started has ended, and waitErr
	// is then its result. Both the wait for the socket and end read them.
	var waitErr error
	ended := make(chan struct{})
	go func() {
		waitErr = cmd.Wait()
		close(ended)
	}()
	// The end of its standard input ends the Runner. When the podman that
	// was started does not end in time, end kills it by its pid.
	h.end = func() error {
		h.end = func() error { return nil }
		stdin.Close()
		select {
		case <-ended:
		case <-time.After(30 * time.Second):
			cmd.Process.Kill()
			<-ended
			return errors.New("the Runner of the test does not end in 30 seconds, and its podman is killed")
		}
		if waitErr != nil {
			return fmt.Errorf("the Runner of the test: %w", waitErr)
		}
		return nil
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		if conn, err := net.Dial("unix", socket); err == nil {
			conn.Close()
			return nil
		}
		select {
		case <-ended:
			return fmt.Errorf("the Runner of the test does not serve: %v", waitErr)
		default:
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the Runner of the test does not serve on %s", socket)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Units returns the name of each unit of a realm of the host's names that
// systemd holds loaded.
func (h *TestHost) Units(ctx context.Context) ([]string, error) {
	units, err := h.m.List(ctx, h.names.patterns(service.RootPath())...)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, u := range units {
		names = append(names, u.Name)
	}
	return names, nil
}

// Containers returns the name of each container of the host's names that
// podman holds, in any state.
func (h *TestHost) Containers() ([]string, error) {
	prefix := h.names.container("")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, h.Podman, "ps", "--all", "--format", "{{.Names}}", "--filter", "name=^"+prefix).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return nil, errors.New("podman ps: " + strings.TrimSpace(string(ee.Stderr)))
		}
		return nil, err
	}
	var names []string
	for _, name := range strings.Fields(string(out)) {
		if strings.HasPrefix(name, prefix) {
			names = append(names, name)
		}
	}
	return names, nil
}

// FakeHost is a Runner on a fake manager and a stand-in of podman's service,
// which serves on a socket. A test that a host has no part of joins the Linker
// to it.
type FakeHost struct {
	f *fakeManager
	// m guards the units that f holds.
	m *lockedManager
	// tags holds the id of the image of each name, under f.mu.
	tags map[string]string
}

// Start and StartSlice of lockedManager take its lock too, for a Linker, whose
// calls come at the same time.
func (m *lockedManager) StartSlice(ctx context.Context, name string, s Slice) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.fakeManager.StartSlice(ctx, name, s)
}

func (m *lockedManager) Start(ctx context.Context, unit, slice, description string, cmd Command) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.fakeManager.Start(ctx, unit, slice, description, cmd)
}

// NewFakeHost serves a FakeHost on socket, with the realms directory realms,
// until the end of the test.
func NewFakeHost(t *testing.T, socket, realms string) *FakeHost {
	t.Helper()
	h := &FakeHost{f: newFake(), tags: map[string]string{}}
	h.f.realms = realms
	h.m = &lockedManager{fakeManager: h.f}
	h.f.inspect = func(name string) (int, string) {
		id, ok := h.tags[name]
		if !ok {
			return http.StatusNotFound, `{"cause":"image not known"}`
		}
		return http.StatusOK, `{"Id":"` + id + `","RootFS":{"Layers":["sha256:1"]}}`
	}
	r := &Runner{PodmanSocket: h.f.service(t), Manager: h.m, Podman: "/usr/bin/podman", Realms: realms, Output: t.TempDir()}
	serveAt(t, socket, service.Handler(r.Services()...))
	return h
}

// Tag moves the name to the image of id. An empty id takes the image away.
func (h *FakeHost) Tag(name, id string) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	if id == "" {
		delete(h.tags, name)
		return
	}
	h.tags[name] = id
}

// ImageQueries returns each query of the service for an image, and forgets
// every query.
func (h *FakeHost) ImageQueries() (out []string) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	for _, q := range h.f.queries {
		if strings.HasPrefix(q, "/images/") && q != "/images/json" {
			out = append(out, q)
		}
	}
	h.f.queries = nil
	return out
}

// Image returns the image that the unit of the task id ran.
func (h *FakeHost) Image(t *testing.T, id string) string {
	t.Helper()
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	for unit, cmd := range h.f.started {
		if i := slices.Index(cmd.Argv, "--"); i >= 0 && strings.Contains(unit, id) {
			return cmd.Argv[i+1]
		}
	}
	t.Fatalf("no unit of the task %s started", id)
	return ""
}
