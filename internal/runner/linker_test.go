package runner_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/connectclient"
	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/service"
)

// baseImage holds sealab, sh, curl and jq. Its sealab is of the local image
// tag, whose build the test does not know: the task's side of the command line
// is the image's.
const baseImage = "localhost/sealab-base:dev"

// The names of the stand-ins, which are the two names of telemetry: a server
// outside the realms serves these two alone. The task's realm holds heldService
// and not unheldService.
const (
	heldService   = otlp.WriteName
	unheldService = otlp.ReadName
)

// script is what the task of the realm does. Each step keeps what it saw in a
// variable, and the task's standard output holds them all, so that the test names the
// step that failed. Each step keeps its errors too, but for two: jq can
// replace an error of realm show with its own, and find discards the errors
// of the directories that it cannot read. It ends with status 7.
const script = `sock=/run/sealab/sealab.sock
names=$(sealab realm show --json 2>&1 | jq -c '[.services[].name]' 2>&1)
called=$(sealab service call "/$HELD/Call" '{}' 2>&1)
refused=$(sealab service call "/$UNHELD/Call" '{}' 2>&1)
made=$(sealab realm new below --bind /sys/task --image base 2>&1) || made="failed: $made"
child=$(sealab task run --detach --realm below base -- sh -c 'echo child line' 2>/tmp/run) || child="failed: $(cat /tmp/run)"
waited=$(sealab task wait --json --for 60s "$child" 2>&1)
child_output=$(sealab task output "$child" 2>&1)
sockets=$(find / \( -path /proc -o -path /sys \) -prune -o -type s -print 2>/dev/null
	[ -S $sock ] && echo realm socket
	[ -e "$HELD_SOCKET" ] && echo held socket)
echo parent line
jq -n --arg names "$names" --arg called "$called" --arg refused "$refused" \
	--arg made "$made" --arg child "$child" --arg waited "$waited" \
	--arg child_output "$child_output" --arg sockets "$sockets" \
	'$ARGS.named'
exit 7
`

// seen is what the task's script saw, from its standard output.
type seen struct {
	Names       string `json:"names"`
	Called      string `json:"called"`
	Refused     string `json:"refused"`
	Made        string `json:"made"`
	Child       string `json:"child"`
	Waited      string `json:"waited"`
	ChildOutput string `json:"child_output"`
	Sockets     string `json:"sockets"`
}

// shownTask is a task as sealab.task/Show and Wait give it.
type shownTask struct {
	ID       string `json:"id"`
	Realm    string `json:"realm"`
	State    string `json:"state"`
	ExitCode *int   `json:"exit_code"`
	Reason   string `json:"reason"`
}

// This test joins the two sides that the other tests hold apart: a real Linker
// over a real Runner, over the real systemd user manager and podman, with a
// real container that calls back through its realm's socket. The Runner runs
// as root of podman's user namespace, as the installed one does: see
// NewTestHost. The test holds one life of a task, once through: the names of
// its realm, a call of a stand-in and a refusal, a realm and a task
// that the task makes, its end, its output, a stop and the
// removal of the realm. It does not hold what the container can reach beyond
// the sockets that the task looks for: the tests of the podman line hold that.
func TestATaskLivesOnceThroughTheLinkerOverTheRunner(t *testing.T) {
	realms := shortDir(t)
	sockets := shortDir(t)
	runnerSocket := filepath.Join(sockets, "runner.sock")
	rootSocket := filepath.Join(sockets, "root.sock")
	var logs syncBuffer
	h := runner.NewTestHost(t, baseImage, runnerSocket, realms, t.TempDir(), &logs)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the log of the Linker and of the Runner:\n%s", logs.String())
		}
	})
	log := slog.New(slog.NewTextHandler(&logs, nil))
	held, unheld, standIns := newStandIns(t)
	l, err := linker.New(linker.Config{
		Telemetry: standIns,
		Read:      linker.Upstream(runnerSocket),
		Runner:    linker.NewRunnerClient(runnerSocket, log),
		RealmDir:  realms,
		SocketDir: sockets,
		StateDir:  filepath.Join(t.TempDir(), "state"),
		Log:       log,
	})
	if err != nil {
		t.Fatal(err)
	}
	serve(t, "the root realm", func(ctx context.Context) error {
		return service.ServeUnixWith(ctx, rootSocket, linker.NewServer(l.Root(), nil), l.Listener)
	}, rootSocket)
	// The Linker closes before the servers stop: its watch holds a Wait of
	// the Runner.
	t.Cleanup(func() { l.Close() })
	root := newClient(rootSocket)

	// a. The host gives the root the image, makes a realm and runs the task in it.
	var made struct {
		ID string `json:"id"`
	}
	root.call(t, "a. Bind of the root", "/sealab.realm/Bind", fmt.Sprintf(`{"images":{"base":%q}}`, baseImage), &struct{}{})
	root.call(t, "a. New of the realm", "/sealab.realm/New", fmt.Sprintf(`{"name":"once","bind":["/sealab.realm","/sealab.task","/sys/service",%q],"images":{"base":"base"}}`, "/"+heldService), &made)
	run, err := json.Marshal(map[string]any{
		"realm": "once",
		"image": "base",
		"args":  []string{"sh", "-c", script},
		"env": map[string]string{
			"HELD": heldService, "UNHELD": unheldService,
			"HELD_SOCKET": standIns,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var task struct {
		ID string `json:"id"`
	}
	root.call(t, "a. Run of the task", "/sealab.task/Spawn", string(run), &task)
	first := task.ID

	// c. The task's end and its output, from the root.
	end := root.waitEnd(t, "c. Wait of the task", task.ID)
	output := root.raw(t, "c. Output of the task", "/sealab.task/Output", fmt.Sprintf(`{"task":%q}`, task.ID))
	if end.State != "failed" || end.ExitCode == nil || *end.ExitCode != 7 || end.Reason != "self" {
		t.Fatalf("c. Wait of the task gives the end %+v, and not failed with status 7 by itself; its output is %q", end, output)
	}
	rest, ok := strings.CutPrefix(output, "parent line\n")
	if !ok {
		t.Fatalf("c. Output of the task gives %q, without its line first", output)
	}
	var shown shownTask
	root.call(t, "c. Show of the task", "/sealab.task/Show", fmt.Sprintf(`{"task":%q}`, task.ID), &shown)
	if shown.ID != first || shown.State != "failed" || shown.ExitCode == nil || *shown.ExitCode != 7 || shown.Reason != "self" {
		t.Errorf("c. Show of the task gives %+v, and not the task failed with status 7 by itself", shown)
	}
	var saw seen
	if err := json.Unmarshal([]byte(rest), &saw); err != nil {
		t.Fatalf("c. Output of the task gives %q, which is not its line and then what the script prints: %v", output, err)
	}

	// b. What the task saw inside its container.
	var names []string
	if err := json.Unmarshal([]byte(saw.Names), &names); err != nil || !slices.Equal(names, []string{"/sys/realm", "/sys/service", "/sys/task", "/" + heldService}) {
		t.Errorf("b. realm show inside the task gives the names %s, and not exactly the realm's four", saw.Names)
	}
	if !strings.Contains(saw.Called, held.token) {
		t.Errorf("b. the call of %s from the task gives %q, without the stand-in's answer", heldService, saw.Called)
	}
	if !strings.Contains(saw.Refused, "not_found: ") {
		t.Errorf("b. the call of %s, which the realm does not hold, gives %q, and not not_found", unheldService, saw.Refused)
	}
	if strings.HasPrefix(saw.Made, "failed") || strings.HasPrefix(saw.Child, "failed") || saw.Child == "" {
		t.Errorf("b. the task's realm new gives %q, and its task run the id %q", saw.Made, saw.Child)
	}
	var child shownTask
	if err := json.Unmarshal([]byte(saw.Waited), &child); err != nil || child.ID != saw.Child || child.State != "exited" {
		t.Errorf("b. the task's wait of its child gives %q, and not the child's end", saw.Waited)
	}
	if line, _, _ := strings.Cut(saw.ChildOutput, "\n"); line != "child line" {
		t.Errorf("b. the task's output of its child gives %q", saw.ChildOutput)
	}
	// find lists no directory that the task cannot read, such as its own
	// /run/sealab, so the script also looks for the stand-in's socket at its
	// path on the host.
	if saw.Sockets != "realm socket" {
		t.Errorf("c. the task's container holds the sockets %q, and not its realm's socket alone", saw.Sockets)
	}
	calls := held.posts()
	want := "/" + made.ID + "/" + first
	if len(calls) != 1 || calls[0].path != "/"+heldService+"/Call" || !slices.Equal(calls[0].realm, []string{want}) {
		t.Errorf("c. the stand-in saw the calls %+v, and not one call in the scope %s", calls, want)
	}
	if calls := unheld.posts(); len(calls) != 0 {
		t.Errorf("c. the stand-in that the realm does not hold saw the calls %+v", calls)
	}

	// b. The child is in the realm below, which the task made, and not
	// directly below the task.
	var below struct {
		Name  string      `json:"name"`
		Tasks []shownTask `json:"tasks"`
	}
	root.call(t, "b. Show of the realm below", "/sealab.realm/Show", `{"realm":"once/below"}`, &below)
	if below.Name != "once/below" || len(below.Tasks) != 1 || below.Tasks[0].ID != saw.Child {
		t.Errorf("b. Show of the realm once/below gives %+v, and not the child %s alone", below, saw.Child)
	}
	var placed shownTask
	root.call(t, "b. Show of the child in the realm below", "/sealab.task/Show", fmt.Sprintf(`{"task":%q,"realm":"once/below"}`, saw.Child), &placed)
	if placed.ID != saw.Child || placed.Realm != "once/below" {
		t.Errorf("b. Show of the child in the realm once/below gives %+v", placed)
	}

	// d. A task that sleeps: Stop ends it, and it stays readable.
	root.call(t, "d. Run of the task that sleeps", "/sealab.task/Spawn", fmt.Sprintf(`{"realm":"once","image":"base","args":["sleep","300"]}`), &task)
	root.waitState(t, "d. Show of the task that sleeps", task.ID, "running")
	var stopped struct {
		Done bool `json:"done"`
	}
	root.call(t, "d. Stop of the task that sleeps", "/sealab.task/Stop", fmt.Sprintf(`{"task":%q}`, task.ID), &stopped)
	if !stopped.Done {
		t.Errorf("d. Stop of the task that sleeps answers that it goes on")
	}
	end = root.waitEnd(t, "d. Wait of the task that sleeps", task.ID)
	if end.State != "stopped" || end.Reason != "stopped" {
		t.Errorf("d. Wait of the task that sleeps gives %+v after its Stop, and not stopped", end)
	}
	var removed struct {
		TasksStopped int  `json:"tasks_stopped"`
		TasksRemoved int  `json:"tasks_removed"`
		Realms       int  `json:"realms"`
		Done         bool `json:"done"`
	}
	root.call(t, "d. Remove of the realm", "/sealab.realm/Remove", `{"realm":"once"}`, &removed)
	if !removed.Done || removed.Realms != 2 || removed.TasksStopped != 0 || removed.TasksRemoved != 3 {
		t.Errorf("d. Remove of the realm answers %+v, and not two realms and three ended tasks, done", removed)
	}
	for _, c := range []struct{ path, body string }{
		{"/sealab.task/Show", fmt.Sprintf(`{"task":%q}`, task.ID)},
		{"/sealab.task/Show", fmt.Sprintf(`{"task":%q}`, first)},
		{"/sealab.task/Show", fmt.Sprintf(`{"task":%q}`, saw.Child)},
		{"/sealab.realm/Show", `{"realm":"once"}`},
		{"/sealab.realm/Show", `{"realm":"once/below"}`},
	} {
		if status, body := root.post(t, "d. "+c.path+" after the removal", c.path, c.body); status != http.StatusNotFound {
			t.Errorf("d. %s %s after the removal answers %d %s, and not not_found", c.path, c.body, status, body)
		}
	}

	// e. No unit of a realm of the test's names is left in systemd, and no
	// container of its names in podman.
	deadline := time.Now().Add(30 * time.Second)
	for {
		units, uerr := h.Units(context.Background())
		containers, cerr := h.Containers()
		if uerr == nil && cerr == nil && len(units) == 0 && len(containers) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("e. after the removal systemd holds the units of realms %v (%v), and podman the containers %v (%v)", units, uerr, containers, cerr)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// shortDir returns a new directory in the temporary directory, for unix
// sockets, and removes it at the end of the test. Its path is short only when
// the temporary directory's own path is short. linker.New refuses a realms
// directory where DIR/ID/sealab.sock, with an id of 8 characters, would be
// longer than the 107 bytes that a unix socket binds. A task serves on that
// socket; a realm has none.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// serve runs run until the end of the test, and waits until socket exists.
func serve(t *testing.T, what string, run func(context.Context) error, socket string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	// ended closes when run has returned, and runErr is then its result.
	// Both the wait for the socket and the cleanup read them.
	var runErr error
	ended := make(chan struct{})
	go func() {
		runErr = run(ctx)
		close(ended)
	}()
	t.Cleanup(func() {
		cancel()
		<-ended
		if runErr != nil {
			t.Errorf("%s: %v", what, runErr)
		}
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(socket); err == nil {
			return
		}
		select {
		case <-ended:
			t.Fatalf("%s does not serve: %v", what, runErr)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s does not serve on %s", what, socket)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// standIn serves one name of the socket of telemetry. The server of deliveries
// gives it each request with the path /NAME/ENDPOINT, or /NAME for a GET of "/",
// and with the caller of CONNECT in Sealab-Realm. A GET of /NAME gets its
// description, and it records nothing of that, nor of an export of the Linker's
// own spans. Every other request, of any method and any path, is recorded with
// its path and the values of its Sealab-Realm header, and gets the stand-in's
// token as JSON.
type standIn struct {
	token string
	mu    sync.Mutex
	calls []standInCall
}

type standInCall struct {
	path  string
	realm []string
}

// newStandIns serves heldService and unheldService at one socket, as the unit
// of telemetry does.
func newStandIns(t *testing.T) (held, unheld *standIn, socket string) {
	t.Helper()
	mux := http.NewServeMux()
	held, unheld = newStandIn(t, mux, heldService), newStandIn(t, mux, unheldService)
	socket = filepath.Join(shortDir(t), "telemetry.sock")
	serve(t, "the stand-ins", func(ctx context.Context) error {
		return service.ServeAt(ctx, socket, &http.Server{Handler: mux}, heldService, unheldService)
	}, socket)
	return held, unheld, socket
}

func newStandIn(t *testing.T, mux *http.ServeMux, name string) *standIn {
	t.Helper()
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	s := &standIn{token: hex.EncodeToString(raw)}
	description := fmt.Sprintf(`{"service":%q,"description":"A stand-in of a service, for a test.","endpoints":[{"name":"Call","description":"Answers with a token. The body is any bytes, and the answer is JSON."}]}`, name)
	handler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/"+name {
			io.WriteString(w, description)
			return
		}
		if r.Header.Get(service.SpeakerHeader) != service.SpeakerSystem {
			s.mu.Lock()
			s.calls = append(s.calls, standInCall{path: r.URL.Path, realm: r.Header.Values(service.ScopeHeader)})
			s.mu.Unlock()
		}
		fmt.Fprintf(w, `{"token":%q}`, s.token)
	}
	mux.HandleFunc("/"+name, handler)
	mux.HandleFunc("/"+name+"/", handler)
	return s
}

// posts returns each call that is not a GET of the description.
func (s *standIn) posts() []standInCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

// client calls the services of a realm's socket by their paths: it asks for the
// name, and calls the endpoint on that connection.
type client struct{ http *http.Client }

func newClient(socket string) *client {
	return &client{http: &http.Client{
		Transport: connectclient.New(socket, ""),
		// A Wait holds the call for up to 60 seconds.
		Timeout: 90 * time.Second,
	}}
}

// post posts body to path and returns the status and the body of the answer.
func (c *client) post(t *testing.T, step, path, body string) (int, string) {
	t.Helper()
	resp, err := c.http.Post("http://sealab"+path, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("%s: %v", step, err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s: %v", step, err)
	}
	return resp.StatusCode, string(answer)
}

// raw posts body to path and returns the body of an answer of 200.
func (c *client) raw(t *testing.T, step, path, body string) string {
	t.Helper()
	status, answer := c.post(t, step, path, body)
	if status != http.StatusOK {
		t.Fatalf("%s answers %d %s", step, status, answer)
	}
	return answer
}

// call posts body to path and decodes an answer of 200 into out.
func (c *client) call(t *testing.T, step, path, body string, out any) {
	t.Helper()
	answer := c.raw(t, step, path, body)
	if err := json.Unmarshal([]byte(answer), out); err != nil {
		t.Fatalf("%s answers %s: %v", step, answer, err)
	}
}

// waitEnd holds Wait until the task id has ended, and returns its end.
func (c *client) waitEnd(t *testing.T, step, id string) shownTask {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for {
		var out shownTask
		c.call(t, step, "/sealab.task/Wait", fmt.Sprintf(`{"task":%q,"timeout_seconds":20}`, id), &out)
		if out.State != "starting" && out.State != "running" {
			return out
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: the task %s is %s after two minutes", step, id, out.State)
		}
	}
}

// waitState shows the task id until it is in state.
func (c *client) waitState(t *testing.T, step, id, state string) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		var out shownTask
		c.call(t, step, "/sealab.task/Show", fmt.Sprintf(`{"task":%q}`, id), &out)
		if out.State == state {
			return
		}
		if out.State != "starting" || time.Now().After(deadline) {
			t.Fatalf("%s: the task %s is %s, and not %s", step, id, out.State, state)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// syncBuffer is a buffer that several goroutines write.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
