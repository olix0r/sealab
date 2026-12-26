package linker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/version"
	"tangled.org/olix0r.net/sealab/service"
)

// shortDir makes a directory with a short path. t.TempDir is not used for a
// socket: its path holds the test name and can pass the limit on the length
// of a socket path.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// countingListener counts the connections that it accepts.
type countingListener struct {
	net.Listener
	accepted atomic.Int64
}

func (c *countingListener) Accept() (net.Conn, error) {
	conn, err := c.Listener.Accept()
	if err == nil {
		c.accepted.Add(1)
	}
	return conn, err
}

// runnerStandIn serves stand-in endpoints of the Runner's two services on a
// unix socket, and records the bodies that they receive.
type runnerStandIn struct {
	socket string
	ln     *countingListener
	mu     sync.Mutex
	bodies map[string][]json.RawMessage
	// scopes holds the values of the scope header of each call, by path.
	scopes map[string][][]string
	// answers maps an endpoint path to the value or error that it returns.
	answers map[string]func() (any, error)
}

func newRunnerStandIn(t *testing.T) *runnerStandIn {
	t.Helper()
	s := &runnerStandIn{
		socket:  filepath.Join(shortDir(t), "r.sock"),
		bodies:  map[string][]json.RawMessage{},
		scopes:  map[string][][]string{},
		answers: map[string]func() (any, error){},
	}
	// answer returns the stand-in's answer for path, or the zero Out.
	answer := func(path string) func() (any, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.answers[path]
	}
	type id struct {
		ID string `json:"id"`
	}
	wait := func(_ context.Context, _ runner.WaitInput) (runner.WaitOutput, error) {
		if a := answer("/" + runner.ReadService + "/Wait"); a != nil {
			v, err := a()
			if err != nil {
				return runner.WaitOutput{}, err
			}
			return v.(runner.WaitOutput), nil
		}
		return runner.WaitOutput{Events: []runner.Event{}}, nil
	}
	type runs struct {
		Tasks []runner.Task `json:"tasks"`
	}
	list := func(_ context.Context, _ struct{}) (runs, error) {
		if a := answer("/" + runner.ReadService + "/List"); a != nil {
			v, err := a()
			if err != nil {
				return runs{}, err
			}
			return runs{v.([]runner.Task)}, nil
		}
		return runs{[]runner.Task{}}, nil
	}
	none := func(path string) func() (struct{}, error) {
		return func() (struct{}, error) {
			if a := answer(path); a != nil {
				if _, err := a(); err != nil {
					return struct{}{}, err
				}
			}
			return struct{}{}, nil
		}
	}
	start, remove := none("/"+runner.WriteService+"/Start"), none("/"+runner.WriteService+"/Remove")
	makeVolume, removeVolume := none("/"+runner.WriteService+"/MakeVolume"), none("/"+runner.WriteService+"/RemoveVolume")
	type stopOut struct {
		Done bool `json:"done"`
	}
	stop := func() (stopOut, error) {
		if a := answer("/" + runner.WriteService + "/Stop"); a != nil {
			v, err := a()
			if err != nil {
				return stopOut{}, err
			}
			if done, ok := v.(bool); ok {
				return stopOut{done}, nil
			}
		}
		return stopOut{true}, nil
	}
	type volumesOut struct {
		Volumes     []string          `json:"volumes"`
		Directories map[string]string `json:"directories"`
	}
	services := service.Handler(
		service.Service{Name: runner.ReadService, Endpoints: []service.Endpoint{
			{Name: "Wait", Call: service.Typed(wait)},
			{Name: "List", Call: service.Typed(list)},
			{Name: "Volumes", Call: service.Typed(func(context.Context, struct{}) (volumesOut, error) {
				return volumesOut{[]string{"a", "b"}, map[string]string{"b": "/srv/b"}}, nil
			})},
			{Name: "Version", Call: service.Typed(func(context.Context, struct{}) (runner.VersionOutput, error) {
				if a := answer("/" + runner.ReadService + "/Version"); a != nil {
					v, err := a()
					if err != nil {
						return runner.VersionOutput{}, err
					}
					return v.(runner.VersionOutput), nil
				}
				return runner.VersionOutput{}, nil
			})},
		}},
		service.Service{Name: runner.WriteService, Endpoints: []service.Endpoint{
			{Name: "Start", Call: service.Typed(func(context.Context, runner.StartInput) (struct{}, error) { return start() })},
			{Name: "CheckTethers", Call: service.Typed(func(context.Context, checkBody) (struct{}, error) {
				return none("/" + runner.WriteService + "/CheckTethers")()
			})},
			{Name: "Stop", Call: service.Typed(func(context.Context, id) (stopOut, error) { return stop() })},
			{Name: "Remove", Call: service.Typed(func(context.Context, id) (struct{}, error) { return remove() })},
			{Name: "MakeVolume", Call: service.Typed(func(context.Context, struct {
				Name      string  `json:"name"`
				Realm     string  `json:"realm,omitempty"`
				Directory *string `json:"directory,omitempty"`
			}) (struct{}, error) {
				return makeVolume()
			})},
			{Name: "RemoveVolume", Call: service.Typed(func(context.Context, struct {
				Name string `json:"name"`
			}) (struct{}, error) {
				return removeVolume()
			})},
		}},
	)
	// h records each body as the client sent it.
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.bodies[r.URL.Path] = append(s.bodies[r.URL.Path], body)
		s.scopes[r.URL.Path] = append(s.scopes[r.URL.Path], r.Header.Values(service.ScopeHeader))
		s.mu.Unlock()
		r.Body = io.NopCloser(bytes.NewReader(body))
		services.ServeHTTP(w, r)
	})
	l, err := net.Listen("unix", s.socket)
	if err != nil {
		t.Fatal(err)
	}
	s.ln = &countingListener{Listener: l}
	srv := &http.Server{Handler: h}
	go srv.Serve(s.ln)
	t.Cleanup(func() { srv.Close() })
	return s
}

func (s *runnerStandIn) answer(path string, f func() (any, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answers[path] = f
}

func (s *runnerStandIn) received(path string) []json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]json.RawMessage(nil), s.bodies[path]...)
}

func wantServiceError(t *testing.T, err error, code, message string) {
	t.Helper()
	var e *service.Error
	if !errors.As(err, &e) {
		t.Fatalf("error %v (%T), want a *service.Error", err, err)
	}
	if e.Code != code || message != "" && e.Message != message {
		t.Fatalf("error %q %q, want %q %q", e.Code, e.Message, code, message)
	}
}

func TestRunnerClientStartSendsTheInput(t *testing.T) {
	s := newRunnerStandIn(t)
	c := NewRunnerClient(s.socket, nil)
	in := runner.StartInput{
		ID: "01234567", Image: "img", Args: []string{"a", "b"}, Env: map[string]string{"K": "V"},
	}
	if err := c.Start(context.Background(), testScope, in); err != nil {
		t.Fatal(err)
	}
	got := s.received("/" + runner.WriteService + "/Start")
	if len(got) != 1 {
		t.Fatalf("Start received %d bodies, want 1", len(got))
	}
	var sent runner.StartInput
	if err := json.Unmarshal(got[0], &sent); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(sent, in) {
		t.Fatalf("Start received %+v, want %+v", sent, in)
	}
}

// CheckTethers sends the texts in the root's scope, and gives the Runner's
// refusal as it is.
func TestRunnerClientChecksTethersInTheRootsScope(t *testing.T) {
	s := newRunnerStandIn(t)
	c := NewRunnerClient(s.socket, nil)
	if err := c.CheckTethers(context.Background(), []string{"out a"}); err != nil {
		t.Fatal(err)
	}
	path := "/" + runner.WriteService + "/CheckTethers"
	if got := s.received(path); len(got) != 1 || string(got[0]) != `{"tethers":["out a"]}` {
		t.Fatalf("CheckTethers received %q", got)
	}
	s.mu.Lock()
	scopes := s.scopes[path]
	s.mu.Unlock()
	if len(scopes) != 1 || !slices.Equal(scopes[0], []string{service.RootPath().String()}) {
		t.Errorf("CheckTethers came in the scope %q", scopes)
	}
	s.answer(path, func() (any, error) { return nil, service.Errorf(service.InvalidArgument, "no rule") })
	wantServiceError(t, c.CheckTethers(context.Background(), []string{"out a"}), service.InvalidArgument, "no rule")
}

// Version is the Runner's Read/Version, in the root's scope, and its answer
// has the build and tethers. An older Runner answers not_found.
func TestRunnerClientAsksTheVersionInTheRootsScope(t *testing.T) {
	s := newRunnerStandIn(t)
	c := NewRunnerClient(s.socket, nil)
	path := "/" + runner.ReadService + "/Version"
	s.answer(path, func() (any, error) {
		return runner.VersionOutput{Build: version.Build{Commit: "abc", Modified: true, Platform: "linux/arm64", BuiltBy: "nix"}, Tethers: true}, nil
	})
	got, err := c.Version(context.Background())
	want := runner.VersionOutput{Build: version.Build{Commit: "abc", Modified: true, Platform: "linux/arm64", BuiltBy: "nix"}, Tethers: true}
	if err != nil || got != want {
		t.Errorf("Version gives %+v, %v, want %+v", got, err, want)
	}
	s.mu.Lock()
	scopes := s.scopes[path]
	s.mu.Unlock()
	if len(scopes) != 1 || !slices.Equal(scopes[0], []string{service.RootPath().String()}) {
		t.Errorf("Version came in the scope %q", scopes)
	}
	s.answer(path, func() (any, error) { return nil, service.Errorf(service.NotFound, "not found") })
	_, err = c.Version(context.Background())
	wantServiceError(t, err, service.NotFound, "not found")
}

// The client's Stop is the Runner's Stop of the id, and its Remove the
// Runner's Remove: two calls.
func TestRunnerClientStopAndRemoveSendTheID(t *testing.T) {
	s := newRunnerStandIn(t)
	c := NewRunnerClient(s.socket, nil)
	if done, err := c.Stop(context.Background(), testScope, "abc"); err != nil || !done {
		t.Fatalf("Stop: %v %v", done, err)
	}
	if got := s.received("/" + runner.WriteService + "/Remove"); len(got) != 0 {
		t.Fatalf("a Stop removed: %q", got)
	}
	if err := c.Remove(context.Background(), testScope, "abc"); err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []string{"Stop", "Remove"} {
		got := s.received("/" + runner.WriteService + "/" + endpoint)
		if len(got) != 1 || string(got[0]) != `{"id":"abc"}` {
			t.Fatalf("%s received %q", endpoint, got)
		}
	}
}

// MakeVolume and RemoveVolume send the name in the scope that the caller
// gives: the header Sealab-Realm holds the scope, the root's or a realm's.
func TestRunnerClientMakeVolumeAndRemoveVolumeSendTheNameInTheScope(t *testing.T) {
	s := newRunnerStandIn(t)
	c := NewRunnerClient(s.socket, nil)
	realm := service.RootPath()
	for _, scope := range []service.RealmPath{service.RootPath(), testScope} {
		if err := c.MakeVolume(context.Background(), scope, "main.src", nil); err != nil {
			t.Fatal(err)
		}
		if err := c.RemoveVolume(context.Background(), scope, "main.src"); err != nil {
			t.Fatal(err)
		}
		realm = scope
	}
	for _, endpoint := range []string{"MakeVolume", "RemoveVolume"} {
		path := "/" + runner.WriteService + "/" + endpoint
		got := s.received(path)
		if len(got) != 2 || string(got[0]) != `{"name":"main.src"}` || string(got[1]) != `{"name":"main.src"}` {
			t.Fatalf("%s received %q", endpoint, got)
		}
		if scopes := s.scopes[path]; len(scopes) != 2 || !reflect.DeepEqual(scopes[0], []string{"/"}) || !reflect.DeepEqual(scopes[1], []string{realm.String()}) {
			t.Fatalf("%s scopes %q, want the root and %s", endpoint, scopes, realm)
		}
	}
}

// MakeVolume sends a directory as it got it, also an empty one, which the
// Runner refuses, and Volumes gives the directories of the answer.
func TestRunnerClientGivesAndTakesTheDirectoryOfAVolume(t *testing.T) {
	s := newRunnerStandIn(t)
	c := NewRunnerClient(s.socket, nil)
	for _, dir := range []string{"/srv/b", ""} {
		if err := c.MakeVolume(context.Background(), service.RootPath(), "b", &dir); err != nil {
			t.Fatal(err)
		}
	}
	if got := s.received("/" + runner.WriteService + "/MakeVolume"); len(got) != 2 || string(got[0]) != `{"name":"b","directory":"/srv/b"}` || string(got[1]) != `{"name":"b","directory":""}` {
		t.Fatalf("MakeVolume received %q", got)
	}
	// For a volume that a realm owns, the scope stays the root's, and the body
	// names the realm.
	dir := "/srv/b"
	if err := c.MakeVolume(context.Background(), testScope, "b", &dir); err != nil {
		t.Fatal(err)
	}
	path := "/" + runner.WriteService + "/MakeVolume"
	if got := s.received(path); string(got[2]) != `{"name":"b","realm":"`+testScope.String()+`","directory":"/srv/b"}` || !reflect.DeepEqual(s.scopes[path][2], []string{"/"}) {
		t.Fatalf("MakeVolume received %q in the scopes %q", got, s.scopes[path])
	}
	names, dirs, err := c.Volumes(context.Background())
	if err != nil || !reflect.DeepEqual(names, []string{"a", "b"}) || !reflect.DeepEqual(dirs, map[string]string{"b": "/srv/b"}) {
		t.Fatalf("Volumes gives %q, %q, %v", names, dirs, err)
	}
}

// A stop that the Runner accepted and that has not landed answers false.
func TestRunnerClientStopThatHasNotLandedAnswersFalse(t *testing.T) {
	s := newRunnerStandIn(t)
	s.answer("/"+runner.WriteService+"/Stop", func() (any, error) { return false, nil })
	c := NewRunnerClient(s.socket, nil)
	if done, err := c.Stop(context.Background(), testScope, "abc"); err != nil || done {
		t.Fatalf("Stop: %v %v, want false and no error", done, err)
	}
}

func TestRunnerClientWaitSendsTheCursorAndReturnsTheEvents(t *testing.T) {
	s := newRunnerStandIn(t)
	code := 3
	want := runner.WaitOutput{Events: []runner.Event{{ID: "abc", State: "failed", ExitCode: &code}}, Cursor: "c2", Dropped: 1}
	s.answer("/"+runner.ReadService+"/Wait", func() (any, error) { return want, nil })
	got, err := NewRunnerClient(s.socket, nil).Wait(context.Background(), testScope, "c1", 30)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Wait returned %+v, want %+v", got, want)
	}
	if got := s.received("/" + runner.ReadService + "/Wait"); len(got) != 1 || string(got[0]) != `{"cursor":"c1","timeout_seconds":30}` {
		t.Fatalf("Wait received %q", got)
	}
}

// A held Wait outlasts the bound of a call: the client gives it its own.
func TestRunnerClientWaitIsBoundedByItsContextAlone(t *testing.T) {
	s := newRunnerStandIn(t)
	s.answer("/"+runner.ReadService+"/Wait", func() (any, error) {
		time.Sleep(300 * time.Millisecond)
		return runner.WaitOutput{Events: []runner.Event{}, Cursor: "c"}, nil
	})
	got, err := NewRunnerClient(s.socket, nil).Wait(context.Background(), testScope, "", 1)
	if err != nil || got.Cursor != "c" {
		t.Fatalf("Wait: %+v %v", got, err)
	}
}

// The Linker's log shows each call that it makes to the Runner, so that an
// operator sees what the Linker asks.
func TestRunnerClientLogsEachCall(t *testing.T) {
	s := newRunnerStandIn(t)
	s.answer("/"+runner.WriteService+"/Stop", func() (any, error) { return nil, service.Errorf(service.NotFound, "no run abc") })
	var buf lockedBuffer
	c := NewRunnerClient(s.socket, slog.New(slog.NewJSONHandler(&buf, nil)))
	c.List(context.Background(), service.RootPath(), false)
	c.Stop(context.Background(), testScope, "abc")
	NewRunnerClient(filepath.Join(shortDir(t), "absent.sock"), slog.New(slog.NewJSONHandler(&buf, nil))).List(context.Background(), service.RootPath(), false)
	var lines []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var m map[string]any
		json.Unmarshal([]byte(l), &m)
		delete(m, "time")
		delete(m, "level")
		delete(m, "ms")
		lines = append(lines, m)
	}
	want := []map[string]any{
		{"msg": "Runner call", "endpoint": runner.ReadService + "/List", "scope": "/", "status": float64(200)},
		{"msg": "Runner call", "endpoint": runner.WriteService + "/Stop", "scope": testScope.String(), "status": float64(404), "code": "not_found"},
		{"msg": "Runner call", "endpoint": runner.ReadService + "/List", "scope": "/", "status": float64(0), "code": "unavailable"},
	}
	if !reflect.DeepEqual(lines, want) {
		t.Fatalf("log lines\n got %v\nwant %v", lines, want)
	}
}

func TestRunnerClientListReturnsTheRuns(t *testing.T) {
	s := newRunnerStandIn(t)
	code := 3
	want := []runner.Task{{ID: "abc", State: "running"}, {ID: "def", State: "failed", ExitCode: &code}}
	s.answer("/"+runner.ReadService+"/List", func() (any, error) { return want, nil })
	got, err := NewRunnerClient(s.socket, nil).List(context.Background(), testScope, false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("List returned %+v, want %+v", got, want)
	}
	if bodies := s.received("/" + runner.ReadService + "/List"); len(bodies) != 1 || string(bodies[0]) != `{}` {
		t.Fatalf("List received %q", bodies)
	}
}

func TestRunnerClientTurnsAnErrorBodyIntoAServiceError(t *testing.T) {
	s := newRunnerStandIn(t)
	for _, path := range []string{"/" + runner.ReadService + "/Wait", "/" + runner.ReadService + "/List", "/" + runner.WriteService + "/Stop", "/" + runner.WriteService + "/Start"} {
		s.answer(path, func() (any, error) { return nil, service.Errorf(service.NotFound, "no run abc") })
	}
	c := NewRunnerClient(s.socket, nil)
	_, err := c.Wait(context.Background(), testScope, "", 0)
	wantServiceError(t, err, service.NotFound, "no run abc")
	_, err = c.Stop(context.Background(), testScope, "abc")
	wantServiceError(t, err, service.NotFound, "no run abc")
	_, err = c.List(context.Background(), testScope, false)
	wantServiceError(t, err, service.NotFound, "no run abc")
	wantServiceError(t, c.Start(context.Background(), testScope, runner.StartInput{ID: "abc", Image: "i"}), service.NotFound, "no run abc")
}

func TestRunnerClientReportsAnAbsentRunnerAsUnavailable(t *testing.T) {
	c := NewRunnerClient(filepath.Join(shortDir(t), "absent.sock"), nil)
	_, err := c.Wait(context.Background(), testScope, "", 0)
	wantServiceError(t, err, service.Unavailable, "")
}

func TestRunnerClientDialsOnceForEachCall(t *testing.T) {
	s := newRunnerStandIn(t)
	c := NewRunnerClient(s.socket, nil)
	for range 3 {
		if err := c.Start(context.Background(), testScope, runner.StartInput{ID: "abc", Image: "localhost/i"}); err != nil {
			t.Fatal(err)
		}
	}
	if n := s.ln.accepted.Load(); n != 3 {
		t.Fatalf("the Runner accepted %d connections for 3 calls, want 3", n)
	}
}

func TestRunnerClientRefusesAnAnswerThatIsNotAnError(t *testing.T) {
	socket := filepath.Join(shortDir(t), "r.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		w.Write([]byte("<html>no</html>"))
	})}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	_, err = NewRunnerClient(socket, nil).Stop(context.Background(), testScope, "abc")
	if err == nil {
		t.Fatal("Stop succeeded on a 502")
	}
	var e *service.Error
	if errors.As(err, &e) {
		t.Fatalf("error %v is a service error; a body that is not an error must not pass to a client as one", err)
	}
}

var testScope = mustPath("/k3v9x2ma/p07dq4ze")

func mustPath(s string) service.RealmPath {
	p, err := service.ParseRealmPath(s)
	if err != nil {
		panic(err)
	}
	return p
}

// Every call carries exactly one scope header: the scope that the caller
// gave.
func TestRunnerClientSendsTheScopeOfEachCall(t *testing.T) {
	s := newRunnerStandIn(t)
	c := NewRunnerClient(s.socket, nil)
	ctx := context.Background()
	root := service.RootPath()
	c.Start(ctx, testScope, runner.StartInput{ID: "a", Image: "img"})
	c.Stop(ctx, root, "a")
	c.Wait(ctx, testScope, "", 0)
	c.List(ctx, root, false)
	for path, want := range map[string]string{
		"/" + runner.WriteService + "/Start": testScope.String(),
		"/" + runner.WriteService + "/Stop":  "/",
		"/" + runner.ReadService + "/Wait":   testScope.String(),
		"/" + runner.ReadService + "/List":   "/",
	} {
		s.mu.Lock()
		got := s.scopes[path]
		s.mu.Unlock()
		if len(got) != 1 || !reflect.DeepEqual(got[0], []string{want}) {
			t.Errorf("%s: the Runner saw the scope headers %q, want one %q", path, got, want)
		}
	}
	if _, err := c.List(ctx, service.RealmPath{}, false); err == nil {
		t.Error("a call with no scope was sent")
	}
}

// StartForeground returns after the head of the answer, with the body as the
// Runner sends it, and decodes an answer other than 200 as the other calls do.
func TestRunnerClientStartForegroundReturnsTheBodyAfterTheHead(t *testing.T) {
	release := make(chan struct{})
	socket := serveUnix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/"+runner.WriteService+"/StartForeground" || !strings.Contains(string(body), `"id":"ok"`) {
			service.WriteError(w, service.Errorf(service.AlreadyExists, "a task exists"))
			return
		}
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, "first")
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, "last")
	}))
	c := NewRunnerClient(socket, nil)
	out, err := c.StartForeground(context.Background(), testScope, runner.StartInput{ID: "ok", Image: "img"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	got := make([]byte, 5)
	if _, err := io.ReadFull(out, got); err != nil || string(got) != "first" {
		t.Fatalf("the first part: %q, %v", got, err)
	}
	close(release)
	if rest, err := io.ReadAll(out); err != nil || string(rest) != "last" {
		t.Fatalf("the rest: %q, %v", rest, err)
	}
	_, err = c.StartForeground(context.Background(), testScope, runner.StartInput{ID: "other", Image: "img"}, nil)
	wantServiceError(t, err, service.AlreadyExists, "a task exists")
}

// The body of StartForeground is the object, a newline and the input, which
// the request sends in chunks.
func TestRunnerClientStartForegroundSendsTheLineAndTheInput(t *testing.T) {
	got := make(chan []string, 1)
	socket := serveUnix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got <- append([]string{string(body)}, r.TransferEncoding...)
		w.WriteHeader(http.StatusOK)
	}))
	c := NewRunnerClient(socket, nil)
	out, err := c.StartForeground(context.Background(), testScope, runner.StartInput{ID: "ok", Image: "img"}, strings.NewReader("tail\nof input"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	want := []string{`{"id":"ok","image":"img"}` + "\n" + "tail\nof input", "chunked"}
	if g := <-got; !slices.Equal(g, want) {
		t.Fatalf("the Runner got %q, want %q", g, want)
	}
}
