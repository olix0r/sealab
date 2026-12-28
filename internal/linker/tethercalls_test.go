package linker

// The calls of a task through its tether, with the real sealab-tether, the real
// Linker and real services. A test plays podman for the tether and is the task:
// it connects to the task's sockets itself. The tests skip with no
// sealab-tether: build it with cargo, or name it with SEALAB_TETHER_BIN.

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/inference"
	"tangled.org/olix0r.net/sealab/internal/inference/llama"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/telemetry"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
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
	return startTetherIn(t, shortDir(t), bin, in, callDir, "exec sleep 120\n")
}

// startTetherIn is startTether with the directory dir of the seat, and with
// script as the task's program.
func startTetherIn(t *testing.T, dir, bin string, in runner.StartInput, callDir, script string) error {
	runtime, err := filepath.Abs("../../tether/tests/common/runtime.sh")
	if err != nil {
		return err
	}
	// The Runner makes the two files of the streams before the start.
	// The first act of the task notes whether its socket of the model is there.
	first := "[ -S '" + filepath.Join(callDir, "model.sock") + "' ]; echo $? > '" + filepath.Join(callDir, "..", "first") + "'\n"
	for name, text := range map[string]string{"task": first + script, "stdout": "", "stderr": ""} {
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
		"SEALAB_TETHER_NOTIFY="+at("systemd"))
	// As the Runner does, a start names the sockets of the calls or neither.
	if in.Calls != "" {
		cmd.Env = append(cmd.Env, "SEALAB_TETHER_CALLS="+in.Calls, "SEALAB_TETHER_LINKER="+in.CallsLinker)
	}
	if in.Caller != "" {
		cmd.Env = append(cmd.Env, "SEALAB_TETHER_CALLER="+in.Caller)
	}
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
	// records counts the records of connections that the telemetry service
	// holds, ends the spans of connections that ended, and served the exports
	// of spans of a server. mu guards them.
	mu                    sync.Mutex
	records, ends, served int
}

// inOrder gives h each export, and holds the k-th export of a server's spans
// until h holds k records of connections. The Linker waits for no export of a
// record, and a span that comes before its record counts for no caller.
func (x *callsFixture) inOrder(t *testing.T, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if strings.HasSuffix(r.URL.Path, "/"+tracesEndpoint) && r.Header.Get(service.SpeakerHeader) != service.SpeakerSystem {
			x.mu.Lock()
			x.served++
			k := x.served
			x.mu.Unlock()
			x.waitRecords(t, k)
		}
		h.ServeHTTP(w, r)
		x.mu.Lock()
		defer x.mu.Unlock()
		x.records += bytes.Count(body, []byte(otlp.ConnectionStartedEvent))
		// The Linker's spans alone are exports of the system, and those of a
		// connection alone state the path of a server.
		if strings.HasSuffix(r.URL.Path, "/"+tracesEndpoint) && r.Header.Get(service.SpeakerHeader) == service.SpeakerSystem {
			x.ends += bytes.Count(body, []byte(`"`+otlp.ServerPathAttr+`"`))
		}
	})
}

// waitRecords waits until the telemetry service holds n records of
// connections.
func (x *callsFixture) waitRecords(t *testing.T, n int) {
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		x.mu.Lock()
		held := x.records
		x.mu.Unlock()
		if held >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("the telemetry service holds %d records of connections, want %d", held, n)
			return
		}
	}
}

// newCallsFixture makes the fixture. binds are the binds of svc beside those
// that it always holds, and mods change the Linker's Config.
func newCallsFixture(t *testing.T, binds map[string]string, mods ...func(*Config)) *callsFixture {
	t.Helper()
	bin := theTether(t)
	usage, err := telemetry.New(telemetry.Config{Name: host.TelemetryWriteName, ReadName: usageService, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { usage.Close() })
	sockets := shortDir(t)
	f := &serveFixture{fr: newFakeRunner(), log: &lockedBuffer{}, intake: service.Handler(usage.Services()...)}
	x := &callsFixture{serveFixture: f, rest: make(chan struct{})}
	f.more = func(c *Config) {
		c.Calls, c.SocketDir = true, sockets
		hosts := c.Services.(*fakeHost)
		hosts.put(host.TelemetryWriteName, x.inOrder(t, hosts.Lookup(host.TelemetryWriteName)))
		hosts.put(usageService, service.Handler(usage.ReadServices()...))
		for _, mod := range mods {
			mod(c)
		}
	}
	f.l, f.dir = newTestLinker(t, f.fr, f.config)
	root := rootCaller(f.l)
	held := map[string]string{"/" + serviceA: "/" + serviceA, "/" + host.TelemetryWriteName: "/" + host.TelemetryWriteName}
	maps.Copy(held, binds)
	bind, err := json.Marshal(held)
	if err != nil {
		t.Fatal(err)
	}
	newNamed(t, root, `{"name":"svc","bind":`+string(bind)+`}`)
	f.daemon = callOK(t, root, taskSvc+"/NewDaemon", `{"name":"srv","realm":"svc","image":"img","args":["run"],"serve":["model"]}`)["id"].(string)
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

// Each socket is in place before the task's first process runs, so a task
// whose first act is a call finds its socket.
func TestATasksFirstActFindsItsSocketThroughTheTether(t *testing.T) {
	x := newCallsFixture(t, nil)
	first := filepath.Join(x.dir, x.task, "first")
	var said []byte
	waitFor(t, func() bool {
		said, _ = os.ReadFile(first)
		return len(said) > 0
	})
	if string(said) != "0\n" {
		t.Errorf("the task's first act finds no socket of the model: test -S gives %q", said)
	}
}

// No connection of a task waits for an export to the telemetry service.
func TestAConnectionWaitsForNoExportThroughTheTether(t *testing.T) {
	release := make(chan struct{})
	x := newCallsFixture(t, nil, func(c *Config) {
		hosts := c.Services.(*fakeHost)
		intake := hosts.Lookup(host.TelemetryWriteName)
		hosts.put(host.TelemetryWriteName, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/"+logsEndpoint) {
				select {
				case <-release:
				case <-r.Context().Done():
				}
			}
			intake.ServeHTTP(w, r)
		}))
	})
	t.Cleanup(func() { close(release) })
	socket := x.socket(t, "model")
	began := time.Now()
	ask(t, socket, "/Messages")
	defer close(x.rest)
	// An export has a bound of spanTimeout.
	if waited := time.Since(began); waited >= spanTimeout/2 {
		t.Errorf("the first byte of the answer came after %v, with an export that waits", waited)
	}
}

// The Linker runs no loop that tries a socket: the tether of a task connects
// to the Linker, and the Linker does not try the control socket of a task that
// it started.
func TestTheLinkerTriesNoControlSocketOfATaskThatItStarts(t *testing.T) {
	sockets := shortDir(t)
	f := &serveFixture{fr: newFakeRunner(), log: &lockedBuffer{}}
	f.more = func(c *Config) { c.Calls, c.SocketDir = true, sockets }
	f.l, f.dir = newTestLinker(t, f.fr, f.config)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"svc"}`)
	task := spawnIn(t, root, `{"realm":"svc","image":"img"}`)
	ln, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: f.l.controlPath(task), Net: "unixpacket"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ln.SetDeadline(time.Now().Add(time.Second))
	if conn, err := ln.Accept(); err == nil {
		conn.Close()
		t.Error("the Linker tried the control socket of the task")
	}
}

// A tether that found no Linker at its start waits on its control socket. The
// next Linker connects there once, and gives a tether that asks the listening
// end of the socket of each name, once.
func TestALaterLinkerGivesTheSocketsToATetherThatAsksThroughTheTether(t *testing.T) {
	sockets := shortDir(t)
	f := &serveFixture{fr: newFakeRunner(), log: &lockedBuffer{}}
	f.more = func(c *Config) { c.Calls, c.SocketDir = true, sockets }
	f.l, f.dir = newTestLinker(t, f.fr, f.config)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"svc","bind":{"/deep/name":"/`+serviceA+`"}}`)
	task := spawnIn(t, root, `{"realm":"svc","image":"img"}`)
	ln, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: f.l.controlPath(task), Net: "unixpacket"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	f.restart(t, nil)
	ln.SetDeadline(time.Now().Add(5 * time.Second))
	tether, err := ln.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	defer tether.Close()
	tether.SetDeadline(time.Now().Add(5 * time.Second))
	// record reads one record, with the descriptor that came with it, or -1.
	record := func() ([]byte, int, error) {
		buf, oob := make([]byte, 512), make([]byte, unix.CmsgSpace(4))
		n, oobn, _, _, err := tether.ReadMsgUnix(buf, oob)
		fd := -1
		if msgs, perr := unix.ParseSocketControlMessage(oob[:oobn]); perr == nil && len(msgs) == 1 {
			if fds, perr := unix.ParseUnixRights(&msgs[0]); perr == nil && len(fds) == 1 {
				fd = fds[0]
				t.Cleanup(func() { unix.Close(fd) })
			}
		}
		return buf[:n], fd, err
	}
	if version, _, err := record(); err != nil || version[0] != recordVersion {
		t.Fatalf("the first record is %v, %v", version, err)
	}
	if _, err := tether.Write([]byte{recordStart}); err != nil {
		t.Fatal(err)
	}
	given := map[string]int{}
	for {
		got, fd, err := record()
		if err != nil {
			t.Fatal(err)
		}
		if got[0] == recordDone {
			break
		}
		if got[0] != recordName || fd < 0 {
			t.Fatalf("a record %q with the descriptor %d", got, fd)
		}
		given[string(got[1:])] = fd
	}
	fd, ok := given["deep/name"]
	if !ok {
		t.Fatalf("the Linker gave %v, want deep/name among them", given)
	}
	path := filepath.Join(f.dir, task, callName, "deep", "name.sock")
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o666 {
		t.Fatalf("the socket of the name: %v, %v", info, err)
	}
	// What was handed over is the listening end of that file, and it does not
	// wait at an accept.
	if _, _, err := unix.Accept(fd); !errors.Is(err, unix.EAGAIN) {
		t.Errorf("an accept with no connection gives %v, want EAGAIN", err)
	}
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	accepted, _, err := unix.Accept(fd)
	if err != nil {
		t.Fatalf("the connection does not come to the end that was handed over: %v", err)
	}
	unix.Close(accepted)
	if _, err := tether.Write([]byte{recordStart}); err != nil {
		t.Fatal(err)
	}
	if got, _, err := record(); err == nil && len(got) != 0 {
		t.Errorf("a second request for the sockets gets %q, want the end of the connection", got)
	}
}

// A start that fails leaves no socket of the Linker: no tether comes.
func TestAStartThatFailsLeavesNoSocketForATetherThroughTheTether(t *testing.T) {
	sockets := shortDir(t)
	f := &serveFixture{fr: newFakeRunner(), log: &lockedBuffer{}}
	f.more = func(c *Config) { c.Calls, c.SocketDir = true, sockets }
	f.l, f.dir = newTestLinker(t, f.fr, f.config)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"svc"}`)
	f.fr.mu.Lock()
	f.fr.onStart = func(runner.StartInput) error {
		return service.Errorf(service.InvalidArgument, "no such start")
	}
	f.fr.mu.Unlock()
	if got := mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"svc","image":"img"}`); got.status == http.StatusOK {
		t.Fatalf("the start answers %d %s", got.status, got.body)
	}
	left, err := os.ReadDir(filepath.Join(sockets, callsDir))
	if err != nil || len(left) != 0 {
		t.Errorf("the start left %v, %v", left, err)
	}
}

// A call of a task whose model is a service that reads the first line passes
// the tether to the service. The Linker reads none of it, the service's span
// counts for the task, and the stream lives through a restart of the Linker.
func TestACallGoesToAServiceThroughTheTetherAndOutlivesTheLinker(t *testing.T) {
	x := newCallsFixture(t, nil)
	socket := x.socket(t, "model")
	_, body := ask(t, socket, "/Messages")
	path := "/" + realmOfTask(t, x.l, x.task) + "/" + x.task

	made, err := os.Stat(socket)
	if err != nil {
		t.Fatal(err)
	}
	// A Linker that stops drops the records that wait in its queue.
	x.waitRecords(t, 1)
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
	// The next Linker makes no socket anew: the tether holds the one there.
	if now, err := os.Stat(socket); err != nil || !os.SameFile(made, now) {
		t.Errorf("after the restart the socket of the model is another file: %v", err)
	}
	if log := x.log.String(); strings.Contains(log, `"endpoint":"Messages"`) {
		t.Errorf("the Linker read a call of the model:\n%s", log)
	}
}

// A name of a task that is a service of the host leads to the Linker, which
// relays each call as on the task's one socket.
func TestACallOfAHostServiceThroughTheTetherIsTheRelays(t *testing.T) {
	x := newCallsFixture(t, nil)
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
	x := newCallsFixture(t, nil)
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

// A server can end its connection as soon as it has the first line. The
// Linker then releases its copy while it still has to hand the connection to
// the tether, and the number of the copy can name another file by then. The
// tether gets the connection to the server, and no other file.
func TestAServerThatEndsAtOnceGivesNoOtherFileThroughTheTether(t *testing.T) {
	var x *callsFixture
	var others []int
	t.Cleanup(func() {
		for _, fd := range others {
			syscall.Close(fd)
		}
	})
	x = newCallsFixture(t, nil, func(c *Config) {
		c.beforeHandOver = func() {
			// The Linker releases the call after it closes its copy.
			open := func() int {
				x.l.serveCalls.mu.Lock()
				defer x.l.serveCalls.mu.Unlock()
				return len(x.l.serveCalls.open)
			}
			for deadline := time.Now().Add(5 * time.Second); open() > 0; time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					t.Error("the Linker did not see the end of the server's connection")
					return
				}
			}
			// Other files take each number that is free, the copy's too.
			for range 8 {
				pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
				if err != nil {
					t.Error(err)
					return
				}
				others = append(others, pair[0], pair[1])
				for _, fd := range pair {
					syscall.Write(fd, []byte("another file"))
				}
			}
		}
	})
	// A server in the place of the model service: it reads the first line and
	// ends the connection.
	socket := filepath.Join(x.dir, x.daemonTask, serveName, "model.sock")
	if err := os.Remove(socket); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	if err := os.Chmod(socket, 0o666); err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			r := bufio.NewReader(conn)
			if line, err := r.ReadString('\n'); err == nil && strings.HasPrefix(line, "GET ") {
				io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 16\r\nConnection: close\r\n\r\n{\"first_line\":1}")
				// The end of the request is read, so that the close resets nothing.
				for line != "\r\n" && err == nil {
					line, err = r.ReadString('\n')
				}
			}
			conn.Close()
		}
	}()
	conn, err := net.Dial("unix", x.socket(t, "model"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	got, err := io.ReadAll(conn)
	if err != nil || len(got) != 0 {
		t.Errorf("the task reads %q, %v from a server that sent nothing and ended", got, err)
	}
}

// A realm can hold a bind whose name is too long for a socket's address in
// the task, /run/sealab/call/NAME.sock, or for a record of the control socket.
// The task has no socket of that name, keeps each other one, and reaches the
// name by sealab.sock. The longest name of a socket has 85 bytes.
func TestABindTooLongForASocketLeavesTheOthersThroughTheTether(t *testing.T) {
	// The long names sort before each other one, so the Linker gives them
	// first.
	part := strings.Repeat("a", 40)
	past := part + "/" + part + "/" + part
	most := part + "/" + part + "/" + strings.Repeat("a", 3)
	over := most + "a"
	x := newCallsFixture(t, map[string]string{"/" + past: "/" + serviceA, "/" + most: "/" + serviceA, "/" + over: "/" + serviceA})
	socket := x.socket(t, "model")
	x.socket(t, most)
	if _, err := os.Lstat(filepath.Join(x.dir, x.task, callName, over+".sock")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a name of 86 bytes has a socket: %v", err)
	}
	if got := mustCall(t, socketCaller(socketOf(x.dir, x.task)), "POST", "/"+over+"/Echo", `{"a":1}`); got.status != http.StatusOK {
		t.Errorf("the name of 86 bytes answers %d on sealab.sock: %s", got.status, got.body)
	}
	// The task's path of the socket of 85 bytes, at a link of as many bytes
	// as /run/sealab/call.
	link := fmt.Sprintf("/tmp/sc%09d", os.Getpid())
	if err := os.Symlink(filepath.Join(x.dir, x.task, callName), link); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(link) })
	inTask := link + "/" + most + ".sock"
	if len(inTask) != len("/run/sealab/call/"+most+".sock") || len(inTask) != 107 {
		t.Fatalf("the path has %d bytes, want 107", len(inTask))
	}
	if got := mustCall(t, socketCaller(inTask), "POST", "/Echo", `{"a":1}`); got.status != http.StatusOK {
		t.Errorf("the name of 85 bytes answers %d on its socket: %s", got.status, got.body)
	}
	_, body := ask(t, socket, "/Messages")
	close(x.rest)
	if _, err := io.ReadAll(body); err != nil {
		t.Fatal(err)
	}
	log := x.log.String()
	if n := strings.Count(log, "a name is too long for a socket of its own"); n != 2 || strings.Contains(log, "the connection to a tether ended") {
		t.Errorf("the log says %d times that a name is too long, want 2, and no lost tether:\n%.2000s", n, log)
	}
}

// The control socket of a task goes when the task closes.
func TestATaskThatEndsLeavesNoControlSocketThroughTheTether(t *testing.T) {
	x := newCallsFixture(t, nil)
	x.socket(t, "model")
	control := x.l.controlPath(x.task)
	if _, err := os.Stat(control); err != nil {
		t.Fatal(err)
	}
	callOK(t, rootCaller(x.l), taskSvc+"/Stop", `{"task":"`+x.task+`"}`)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(control); errors.Is(err, fs.ErrNotExist) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the control socket %s stays", control)
		}
	}
}

// A removal of a realm ends the Linker's part in the calls of each of its
// tasks, as a task's end does: it cuts each connection and removes the control
// socket.
func TestARemovalOfARealmCutsItsTasksCallsThroughTheTether(t *testing.T) {
	x := newCallsFixture(t, nil)
	_, body := ask(t, x.socket(t, "model"), "/Messages")
	control := x.l.controlPath(x.task)
	x.l.mu.Lock()
	calls := x.l.realms[x.task].calls
	x.l.mu.Unlock()
	callOK(t, rootCaller(x.l), realmSvc+"/Remove", `{"realm":"svc"}`)
	if _, err := os.Stat(control); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the control socket %s stays: %v", control, err)
	}
	select {
	case <-calls.done:
	default:
		t.Error("the Linker still speaks with the tether of a removed task")
	}
	x.l.serveCalls.mu.Lock()
	open := len(x.l.serveCalls.open)
	x.l.serveCalls.mu.Unlock()
	if open != 0 {
		t.Errorf("%d served names still have open calls", open)
	}
	// Well below the client's own bound, which ends the read of a stream
	// that no one cuts.
	began := time.Now()
	io.ReadAll(body)
	if waited := time.Since(began); waited > 5*time.Second {
		t.Errorf("the stream of a removed task is open for %v", waited)
	}
}

// A task whose record says at a restore that it ended keeps no control socket.
func TestARestoreOfAnEndedTaskLeavesNoControlSocketThroughTheTether(t *testing.T) {
	x := newCallsFixture(t, nil)
	x.socket(t, "model")
	control := x.l.controlPath(x.task)
	x.restart(t, map[string]map[string]any{x.task: {"ended": true}})
	if _, err := os.Stat(control); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the control socket %s stays: %v", control, err)
	}
}
