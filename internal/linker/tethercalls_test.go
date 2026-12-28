package linker

// The calls of a task through its tether, with the real sealab-tether, the real
// Linker and real services. A test plays podman for the tether and is the task:
// it connects to the task's sockets itself. The tests skip with no
// sealab-tether: build it with cargo, or name it with SEALAB_TETHER_BIN.

import (
	"bufio"
	"cmp"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/inference"
	"tangled.org/olix0r.net/sealab/internal/inference/llama"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/telemetry"
	"tangled.org/olix0r.net/sealab/service"
)

const usageService = "test.R"

// theTether returns the path of the sealab-tether that the tests run.
func theTether(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs(cmp.Or(os.Getenv("SEALAB_TETHER_BIN"), "../../tether/target/debug/sealab-tether"))
	if err == nil {
		_, err = os.Stat(path)
	}
	if err != nil {
		t.Skipf("no sealab-tether: %v", err)
	}
	return path
}

// startTether starts the tether of one task as the Runner and podman do, and
// returns when the task runs. The task waits until the test ends.
func startTether(t *testing.T, bin string, in runner.StartInput, callDir string) error {
	dir := shortDir(t)
	runtime, err := filepath.Abs("../../tether/tests/common/runtime.sh")
	if err != nil {
		return err
	}
	// The Runner makes the two files of the streams before the start.
	for name, text := range map[string]string{"task": "exec sleep 120\n", "stdout": "", "stderr": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			return err
		}
	}
	for _, name := range []string{"bundle", "exits"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			return err
		}
	}
	notify, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: filepath.Join(dir, "systemd"), Net: "unixgram"})
	if err != nil {
		return err
	}
	t.Cleanup(func() { notify.Close() })
	// systemd closes each descriptor of a notification, which the tether
	// waits for.
	go func() {
		buf, oob := make([]byte, 512), make([]byte, 512)
		for {
			_, oobn, _, _, err := notify.ReadMsgUnix(buf, oob)
			if err != nil {
				return
			}
			msgs, _ := syscall.ParseSocketControlMessage(oob[:oobn])
			for _, m := range msgs {
				fds, _ := syscall.ParseUnixRights(&m)
				for _, fd := range fds {
					syscall.Close(fd)
				}
			}
		}
	}()
	startR, startW, err := os.Pipe()
	if err != nil {
		return err
	}
	syncR, syncW, err := os.Pipe()
	if err != nil {
		return err
	}
	at := func(name string) string { return filepath.Join(dir, name) }
	cmd := exec.Command(bin, "--api-version", "1", "-c", in.ID, "-u", in.ID, "-r", runtime, "-b", at("bundle"),
		"-p", at("task.pid"), "--exit-dir", at("exits"), "--conmon-pidfile", at("seat.pid"))
	cmd.Dir = dir
	cmd.ExtraFiles = []*os.File{startR, syncW}
	cmd.Env = append(os.Environ(),
		"_OCI_STARTPIPE=3", "_OCI_SYNCPIPE=4",
		"SEALAB_TETHER_STDOUT="+at("stdout"), "SEALAB_TETHER_STDOUT_KEEP=1048576",
		"SEALAB_TETHER_STDERR="+at("stderr"), "SEALAB_TETHER_STDERR_KEEP=1048576",
		"SEALAB_TETHER_NOTIFY="+at("systemd"),
		"SEALAB_TETHER_CALLS="+in.Calls, "SEALAB_TETHER_CALL_DIR="+callDir)
	journal, err := os.Create(at("journal"))
	if err != nil {
		return err
	}
	cmd.Stderr = journal
	if err := cmd.Start(); err != nil {
		return err
	}
	startR.Close()
	syncW.Close()
	t.Cleanup(func() {
		// The task first, so that the seat ends by itself.
		for _, file := range []string{"task.pid", "seat.pid"} {
			text, err := os.ReadFile(at(file))
			if pid, perr := strconv.Atoi(strings.TrimSpace(string(text))); err == nil && perr == nil {
				if file == "task.pid" {
					pid = -pid
				}
				syscall.Kill(pid, syscall.SIGKILL)
			}
		}
		syncR.Close()
		if t.Failed() {
			said, _ := os.ReadFile(at("journal"))
			t.Logf("the tether of %s said:\n%s", in.ID, said)
		}
	})
	startW.Write([]byte{0})
	startW.Close()
	if err := cmd.Wait(); err != nil {
		return err
	}
	line, err := bufio.NewReader(syncR).ReadString('\n')
	if err != nil || strings.Contains(line, `"data":-1`) {
		return service.Errorf(service.Internal, "the tether did not start: %q %v", line, err)
	}
	return nil
}

// modelServer is a stand-in for a llama.cpp server. It states fixed counts,
// and it ends a streamed answer when rest is closed.
type modelServer struct{ rest chan struct{} }

const (
	standInModel = "stand-in-1"
	eventStart   = `event: message_start` + "\n" + `data: {"type":"message_start","message":{"model":"` + standInModel + `","usage":{"input_tokens":11,"output_tokens":1}}}` + "\n\n"
	eventEnd     = `event: message_delta` + "\n" + `data: {"type":"message_delta","usage":{"output_tokens":7}}` + "\n\n" + `event: message_stop` + "\n" + `data: {"type":"message_stop"}` + "\n\n"
)

func (m modelServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	io.Copy(io.Discard, r.Body)
	w.Header().Set("Content-Type", "text/event-stream")
	io.WriteString(w, eventStart)
	w.(http.Flusher).Flush()
	select {
	case <-m.rest:
	case <-r.Context().Done():
		return
	}
	io.WriteString(w, eventEnd)
}

// callsFixture has the realm svc, which holds telemetry/write, the daemon that
// serves model in it, and one task in it whose tether holds its sockets.
type callsFixture struct {
	*serveFixture
	task, daemonTask string
	rest             chan struct{}
}

func newCallsFixture(t *testing.T) *callsFixture {
	t.Helper()
	bin := theTether(t)
	usage, err := telemetry.New(telemetry.Config{Name: host.TelemetryWriteName, ReadName: usageService, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { usage.Close() })
	sockets := shortDir(t)
	f := &serveFixture{fr: newFakeRunner(), log: &lockedBuffer{}, intake: service.Handler(usage.Services()...)}
	f.more = func(c *Config) {
		c.Calls, c.SocketDir = true, sockets
		c.Services.(*fakeHost).put(usageService, service.Handler(usage.ReadServices()...))
	}
	f.l, f.dir = newTestLinker(t, f.fr, f.config)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"svc","bind":["`+serviceA+`","`+host.TelemetryWriteName+`"]}`)
	f.daemon = callOK(t, root, taskSvc+"/NewDaemon", `{"name":"srv","realm":"svc","image":"img","args":["run"],"serve":["model"]}`)["id"].(string)
	x := &callsFixture{serveFixture: f, rest: make(chan struct{})}
	serveDir := f.serveDir(t, f.daemon)
	x.daemonTask = lastTaskOf(f.fr, f.daemon)

	// The model service, as cmd/sealab-svc-llama makes it.
	upstream := filepath.Join(shortDir(t), "upstream.sock")
	ln, err := net.Listen("unix", upstream)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: modelServer{x.rest}}
	go server.Serve(ln)
	t.Cleanup(func() { server.Close() })
	provider := llama.Provider()
	s, err := inference.New(inference.Config{
		Name: "model", Provider: provider, Upstream: provider.Origin, Dial: llama.Dial(upstream),
		Log: slog.New(slog.DiscardHandler), Moved: true, SpanSocket: socketOf(f.dir, x.daemonTask),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan struct{})
	socket := filepath.Join(serveDir, "model.sock")
	go func() {
		defer close(served)
		inference.Serve(ctx, slog.New(slog.DiscardHandler), s, "model", socket)
	}()
	t.Cleanup(func() {
		stop()
		<-served
		s.Close()
	})
	// Serve with a path is a service of the host, whose socket has mode 0600. A
	// task that serves a name gives its socket 0666.
	waitFor(t, func() bool {
		info, err := os.Stat(socket)
		return err == nil && info.Mode().Perm() == 0o600
	})
	if err := os.Chmod(socket, 0o666); err != nil {
		t.Fatal(err)
	}

	f.fr.mu.Lock()
	f.fr.onStart = func(in runner.StartInput) error {
		return startTether(t, bin, in, filepath.Join(f.dir, in.ID, callName))
	}
	f.fr.mu.Unlock()
	x.task = spawnIn(t, root, `{"realm":"svc","image":"img"}`)
	return x
}

// socket is the path of the task's socket of name, when the tether holds it.
func (x *callsFixture) socket(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(x.dir, x.task, callName, name+".sock")
	waitFor(t, func() bool {
		_, err := os.Stat(path)
		return err == nil
	})
	return path
}

// ask starts one streamed call of the model on the socket at path, and returns
// the answer when its first event has arrived.
func ask(t *testing.T, socket, path string) (*http.Response, *bufio.Reader) {
	t.Helper()
	client := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
		DisableKeepAlives: true,
	}}
	resp, err := client.Post("http://sealab"+path, "application/json",
		strings.NewReader(`{"model":"`+standInModel+`","max_tokens":8,"stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	body := bufio.NewReader(resp.Body)
	if first, err := body.ReadString('\n'); resp.StatusCode != http.StatusOK || err != nil || first != "event: message_start\n" {
		rest, _ := io.ReadAll(body)
		t.Fatalf("the call answers %d %q%s %v", resp.StatusCode, first, rest, err)
	}
	return resp, body
}

// usageOf waits for the sums of the path to have calls calls, and returns the
// one row.
func (x *callsFixture) usageOf(t *testing.T, path string, calls float64) map[string]any {
	t.Helper()
	var rows []any
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		rows, _ = callOK(t, rootCaller(x.l), "/"+usageService+"/Usage", `{}`)["rows"].([]any)
		if len(rows) == 1 {
			if row, _ := rows[0].(map[string]any); row["path"] == path && row["calls"] == calls {
				return row
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("Usage holds %v, want one row of %v calls of %s", rows, calls, path)
		}
	}
}

// A call of a task whose model is a service that reads the first line passes
// the tether to the service. The Linker reads none of it, the service's span
// counts for the task, and the stream lives through a restart of the Linker.
func TestACallGoesToAServiceThroughTheTetherAndOutlivesTheLinker(t *testing.T) {
	x := newCallsFixture(t)
	socket := x.socket(t, "model")
	_, body := ask(t, socket, "/Messages")
	path := "/" + realmOfTask(t, x.l, x.task) + "/" + x.task

	x.restart(t, nil)
	close(x.rest)
	rest, err := io.ReadAll(body)
	if err != nil || !strings.HasSuffix(string(rest), "data: {\"type\":\"message_stop\"}\n\n") {
		t.Fatalf("after the restart the stream ends with %q, %v", rest, err)
	}
	row := x.usageOf(t, path, 1)
	for name, want := range map[string]any{"model": standInModel, "input_tokens": 11.0, "output_tokens": 7.0} {
		if row[name] != want {
			t.Errorf("Usage gives %s %v, want %v: %v", name, row[name], want, row)
		}
	}
	// The next Linker gets the tether's connections.
	if _, body := ask(t, socket, "/Messages"); body != nil {
		io.ReadAll(body)
	}
	x.usageOf(t, path, 2)
	if log := x.log.String(); strings.Contains(log, `"endpoint":"Messages"`) {
		t.Errorf("the Linker read a call of the model:\n%s", log)
	}
}

// A name of a task that is a service of the host leads to the Linker, which
// relays each call as on the task's one socket.
func TestACallOfAHostServiceThroughTheTetherIsTheRelays(t *testing.T) {
	x := newCallsFixture(t)
	own := socketCaller(socketOf(x.dir, x.task))
	want := mustCall(t, own, "POST", "/"+serviceA+"/Echo", `{"a":1}`)
	got := mustCall(t, socketCaller(x.socket(t, serviceA)), "POST", "/Echo", `{"a":1}`)
	if want.status != http.StatusOK || got.status != want.status || string(got.body) != string(want.body) {
		t.Errorf("the name's socket answers %d %s, and the task's one socket %d %s", got.status, got.body, want.status, want.body)
	}
}

// A name that leads to no server has the answer of the Linker on its own
// socket, the same as on the task's one socket.
func TestANameThatLeadsToNothingAnswersThroughTheTether(t *testing.T) {
	x := newCallsFixture(t)
	socket := x.socket(t, "model")
	// The daemon's socket of the name goes, so nothing serves it.
	if err := os.Remove(filepath.Join(x.dir, x.daemonTask, serveName, "model.sock")); err != nil {
		t.Fatal(err)
	}
	want := mustCall(t, socketCaller(socketOf(x.dir, x.task)), "POST", "/model/Messages", `{}`)
	got := mustCall(t, socketCaller(socket), "POST", "/Messages", `{}`)
	if want.status != http.StatusServiceUnavailable || got.status != want.status || string(got.body) != string(want.body) {
		t.Errorf("the name's socket answers %d %s, and the task's one socket %d %s", got.status, got.body, want.status, want.body)
	}
}
