package linker

// The attached task whose caller asks for the connection, with the real
// sealab-tether and the real Linker: the caller speaks frames with the task's
// tether. A test plays podman for the tether. The tests skip with no
// sealab-tether: build it with cargo, or name it with SEALAB_TETHER_BIN.

import (
	"bufio"
	"cmp"
	"encoding/json"
	"io"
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

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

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

// startTether starts the tether of one task as the Runner and podman do, with
// the directory dir of the seat and script as the task's program, and returns
// when the task runs.
func startTether(t *testing.T, dir, bin string, in runner.StartInput, script string) error {
	runtime, err := filepath.Abs("../../tether/tests/common/runtime.sh")
	if err != nil {
		return err
	}
	// The Runner makes the two files of the streams before the start.
	for name, text := range map[string]string{"task": script, "stdout": "", "stderr": ""} {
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
	// As the Runner does: see StartInput.Handed.
	if in.Caller != "" {
		cmd.Env = append(cmd.Env, "SEALAB_TETHER_CALLER="+in.Caller)
	}
	if in.Handed {
		cmd.Env = append(cmd.Env, "SEALAB_TETHER_LINKER="+in.Caller)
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

// attachRig is a Linker whose Runner starts a real tether for each task, and
// the socket of a task that holds the task service. The program of each later
// task is script, in the directory seat.
type attachRig struct {
	*serveFixture
	socket string
	seat   string
}

// newAttachRig makes the rig. before is the file "before" of the runtime of
// the tests of the seat, which a start runs before the task.
func newAttachRig(t *testing.T, script, before string) *attachRig {
	t.Helper()
	bin := theTether(t)
	sockets := shortDir(t)
	f := &serveFixture{fr: newFakeRunner(), log: &lockedBuffer{}}
	f.more = func(c *Config) { c.SocketDir = sockets }
	f.l, f.dir = newTestLinker(t, f.fr, f.config)
	x := &attachRig{serveFixture: f, seat: shortDir(t)}
	x.socket = socketOf(f.dir, startTask(t, rootCaller(f.l), spawning))
	if before != "" {
		if err := os.WriteFile(filepath.Join(x.seat, "before"), []byte(before), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f.fr.mu.Lock()
	f.fr.noTether = true
	// Start returns before the tether is ready, as the Runner's does: the
	// tether takes the caller's connection while the call of Run goes on.
	f.fr.onStart = func(in runner.StartInput) error {
		over := t.Context()
		go func() {
			err := startTether(t, x.seat, bin, in, script)
			state, code := "failed", 127
			if err == nil {
				// The unit ends with the status that the tether writes.
				for {
					text, err := os.ReadFile(filepath.Join(x.seat, "exits", in.ID))
					if n, perr := strconv.Atoi(string(text)); err == nil && perr == nil {
						code = n
						break
					}
					select {
					case <-over.Done():
						return
					case <-time.After(5 * time.Millisecond):
					}
				}
				if code == 0 {
					state = "exited"
				}
			}
			endRun(f.fr, in.ID, state, &code)
			f.fr.emit(runner.Event{ID: in.ID})
		}()
		return nil
	}
	f.fr.mu.Unlock()
	return x
}

// askingCall is a caller of Run that asks for the connection.
type askingCall struct {
	net.Conn
	br   *bufio.Reader
	resp *http.Response
}

// askRun sends a call of Run that asks, on socket, with the bytes of early
// behind the request, and returns the head of the answer.
func askRun(t *testing.T, socket string, early []byte) *askingCall {
	t.Helper()
	return askRunAt(t, socket, taskSvc+"/Run", early)
}

// askRunAt is askRun with the path of the call.
func askRunAt(t *testing.T, socket, path string, early []byte) *askingCall {
	t.Helper()
	return askedAnswer(t, sendAsked(t, socket, path, early))
}

// sendAsked sends the call that askRunAt sends, and reads nothing.
func sendAsked(t *testing.T, socket, path string, early []byte) net.Conn {
	t.Helper()
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(time.Now().Add(20 * time.Second))
	line := runBody + "\n"
	request := "POST " + path + " HTTP/1.1\r\nHost: sealab\r\nSealab-Attach: frames\r\nContent-Length: " + strconv.Itoa(len(line)) + "\r\n\r\n" + line
	if _, err := conn.Write(append([]byte(request), early...)); err != nil {
		t.Fatal(err)
	}
	return conn
}

// askedAnswer reads the head of the answer to the call that conn sent.
func askedAnswer(t *testing.T, conn net.Conn) *askingCall {
	t.Helper()
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodPost})
	if err != nil {
		t.Fatal(err)
	}
	return &askingCall{Conn: conn, br: br, resp: resp}
}

// switched fails the test unless the answer is 101.
func (c *askingCall) switched(t *testing.T) string {
	t.Helper()
	if c.resp.StatusCode != http.StatusSwitchingProtocols {
		body, _ := io.ReadAll(c.resp.Body)
		t.Fatalf("answer %d %s, want 101", c.resp.StatusCode, body)
	}
	return c.resp.Header.Get(TaskHeader)
}

// input sends frames of standard input, and the empty one at the end.
func input(text string) []byte {
	var b strings.Builder
	if text != "" {
		service.WriteFrame(&b, service.FrameInput, []byte(text))
	}
	service.WriteFrame(&b, service.FrameInput, nil)
	return []byte(b.String())
}

// rest reads the frames up to the status, and returns the two streams and the
// status.
func (c *askingCall) rest(t *testing.T) (out, log string, status taskOutput) {
	t.Helper()
	for {
		kind, payload, err := service.ReadFrame(c.br)
		if err != nil {
			t.Fatalf("after %q and %q: %v", out, log, err)
		}
		switch kind {
		case service.FrameOutput:
			out += string(payload)
		case service.FrameLog:
			log += string(payload)
		case service.FrameStatus:
			if err := json.Unmarshal(payload, &status); err != nil {
				t.Fatal(err)
			}
			return out, log, status
		case service.FrameAlive:
		default:
			t.Fatalf("a frame of kind %d with %q", kind, payload)
		}
	}
}

// until reads frames until the output holds want.
func (c *askingCall) until(t *testing.T, want string) string {
	t.Helper()
	got := ""
	for !strings.Contains(got, want) {
		kind, payload, err := service.ReadFrame(c.br)
		if err != nil {
			t.Fatalf("after %q: %v", got, err)
		}
		if kind == service.FrameOutput {
			got += string(payload)
		}
	}
	return got
}

func wantTaskEnd(t *testing.T, status taskOutput, state string, code int) {
	t.Helper()
	if status.State != state || status.ExitCode == nil || *status.ExitCode != code {
		t.Errorf("status %+v, want %s with %d", status, state, code)
	}
}

// The input, both streams and the status pass between the caller and the
// task's tether after a 101, and the end of the task closes the connection.
func TestAnAskedRunSpeaksFramesWithTheTether(t *testing.T) {
	x := newAttachRig(t, "cat; echo oops >&2; exit 3\n", "")
	c := askRun(t, x.socket, nil)
	id := c.switched(t)
	if id == "" || c.resp.Header.Get("Upgrade") != "sealab-frames" {
		t.Errorf("101 with %v", c.resp.Header)
	}
	c.Write(input("hello\n"))
	out, log, status := c.rest(t)
	if out != "hello\n" || log != "oops\n" {
		t.Errorf("the streams %q and %q", out, log)
	}
	wantTaskEnd(t, status, "failed", 3)
	if _, err := c.br.ReadByte(); err != io.EOF {
		t.Errorf("after the status: %v, want the end of the connection", err)
	}
	// The status of this road is the tether's word, which names no task.
	if status.ID != "" {
		t.Errorf("status names %q", status.ID)
	}
}

// The bytes that the caller sent before the 101 reach the task.
func TestAnAskedRunGivesTheTaskTheBytesBeforeThe101(t *testing.T) {
	x := newAttachRig(t, "cat\n", "")
	c := askRun(t, x.socket, input(strings.Repeat("early ", 500)))
	c.switched(t)
	out, _, status := c.rest(t)
	if out != strings.Repeat("early ", 500) {
		t.Errorf("the task read %d bytes", len(out))
	}
	wantTaskEnd(t, status, "exited", 0)
}

// A caller that leaves gives the task SIGTERM from its tether, and no Stop of
// the Linker: the task ends as exited or failed by its own status, and not as
// stopped.
func TestAnAskedRunWhoseCallerLeavesGetsSIGTERM(t *testing.T) {
	for state, code := range map[string]int{"exited": 0, "failed": 4} {
		t.Run(state, func(t *testing.T) { askedRunCallerLeaves(t, state, code) })
	}
}

func askedRunCallerLeaves(t *testing.T, state string, code int) {
	// The trap kills the sleep, which holds the output, and the task lives a
	// while after the SIGTERM, so that a Stop comes before its end.
	x := newAttachRig(t, "trap 'kill $!; echo >term; sleep 0.3; exit "+strconv.Itoa(code)+"' TERM; echo up; sleep 120 & wait\n", "")
	c := askRun(t, x.socket, input(""))
	id := c.switched(t)
	c.until(t, "up")
	c.Close()
	waitFor(t, func() bool {
		_, err := os.Stat(filepath.Join(x.seat, "term"))
		return err == nil
	})
	a := mustCall(t, rootCaller(x.l), http.MethodPost, taskSvc+"/Wait", `{"task":"`+id+`","timeout_seconds":10}`)
	var got taskOutput
	if err := json.Unmarshal(a.body, &got); err != nil {
		t.Fatalf("Wait answers %d %s: %v", a.status, a.body, err)
	}
	wantTaskEnd(t, got, state, code)
	if stops := x.fr.stopped(); len(stops) != 0 {
		t.Errorf("the Runner got a Stop of %v", stops)
	}
}

// The Linker's call of Run for an asking caller lasts as long as the task, so
// its line "call", with the status 101, comes at the task's end.
func TestTheCallOfAnAskedRunEndsWithTheTask(t *testing.T) {
	x := newAttachRig(t, "echo up; while [ ! -e go ]; do sleep 0.01; done\n", "")
	c := askRun(t, x.socket, input(""))
	c.switched(t)
	c.until(t, "up")
	// Time for a call that returns early to write its line.
	time.Sleep(500 * time.Millisecond)
	for _, line := range logLines(t, x.log, "call") {
		if line["endpoint"] == "Run" {
			t.Fatalf("the call ended while the task runs: %v", line)
		}
	}
	if err := os.WriteFile(filepath.Join(x.seat, "go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, status := c.rest(t)
	wantTaskEnd(t, status, "exited", 0)
	if line := lineOf(t, x.log, "Run"); line["status"] != float64(http.StatusSwitchingProtocols) {
		t.Errorf("the line is %v, want the status 101", line)
	}
}

// A restart of the Linker in the middle of the output loses no line and not
// the status.
func TestAnAskedRunOutlivesARestartOfTheLinker(t *testing.T) {
	x := newAttachRig(t, "echo one; while [ ! -e go ]; do sleep 0.01; done; seq 1 20000; echo last; exit 5\n", "")
	c := askRun(t, x.socket, input(""))
	c.switched(t)
	c.until(t, "one")
	x.restart(t, nil)
	if err := os.WriteFile(filepath.Join(x.seat, "go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, status := c.rest(t)
	if n := strings.Count(out, "\n"); n != 20001 || !strings.HasSuffix(out, "20000\nlast\n") {
		t.Errorf("%d lines after the restart", n)
	}
	wantTaskEnd(t, status, "failed", 5)
	if got := x.fr.stopped(); len(got) != 0 {
		t.Errorf("the Runner got a Stop of %v", got)
	}
}

// A start that fails after the 101 gives the runtime's words, and the status
// that the Runner holds. The tether says what the caller has of them, and the
// Linker sends the rest alone: the words once, and one empty frame for each
// stream, which ends that stream.
func TestAnAskedRunOfAStartThatFailsGivesTheWordsAndTheStatus(t *testing.T) {
	x := newAttachRig(t, "true\n", "echo no such command >&2; exit 127\n")
	c := askRun(t, x.socket, input(""))
	id := c.switched(t)
	// rest joins the streams and takes a frame after the end of one, so each
	// frame is read here.
	log := ""
	ends := map[byte]int{}
	var status taskOutput
	for status.State == "" {
		kind, payload, err := service.ReadFrame(c.br)
		if err != nil {
			t.Fatalf("after the log %q: %v", log, err)
		}
		switch kind {
		case service.FrameOutput, service.FrameLog:
			if ends[kind] > 0 {
				t.Errorf("a frame of kind %d with %q after the end of its stream", kind, payload)
			}
			if kind == service.FrameLog {
				log += string(payload)
			}
			if len(payload) == 0 {
				ends[kind]++
			}
		case service.FrameStatus:
			if err := json.Unmarshal(payload, &status); err != nil {
				t.Fatal(err)
			}
		case service.FrameAlive:
		default:
			t.Fatalf("a frame of kind %d with %q", kind, payload)
		}
	}
	if log != "no such command\n" {
		t.Errorf("the log %q", log)
	}
	if ends[service.FrameOutput] != 1 || ends[service.FrameLog] != 1 {
		t.Errorf("%d ends of the output and %d of the log, want one of each", ends[service.FrameOutput], ends[service.FrameLog])
	}
	wantTaskEnd(t, status, "failed", 127)
	if status.ID != id {
		t.Errorf("status of %q, want %q", status.ID, id)
	}
}

// A Runner that is away for longer than restoreWait ends the Linker's wait for
// the task, and the connection is the tether's: the Linker writes no frame on it,
// and stops no task.
func TestAnAskedRunGetsNoFrameOfTheLinkerWhileTheRunnerIsAway(t *testing.T) {
	x := newAttachRig(t, "echo one; while [ ! -e go ]; do sleep 0.01; done; echo last; exit 5\n", "")
	x.more = func(c *Config) {
		c.SocketDir = shortDir(t)
		c.restoreWait, c.watchPause = 100*time.Millisecond, 10*time.Millisecond
	}
	x.restart(t, nil)
	c := askRun(t, x.socket, input(""))
	c.switched(t)
	c.until(t, "one")
	x.fr.failWaits(service.Errorf(service.Unavailable, "the Runner is away"))
	// Time for the Linker to give up its wait, several times over.
	time.Sleep(time.Second)
	x.fr.failWaits(nil)
	if err := os.WriteFile(filepath.Join(x.seat, "go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, status := c.rest(t)
	if out != "last\n" {
		t.Errorf("the output %q", out)
	}
	wantTaskEnd(t, status, "failed", 5)
	if got := x.fr.stopped(); len(got) != 0 {
		t.Errorf("the Runner got a Stop of %v", got)
	}
}

// A caller that does not ask gets the frames from the Linker, and the tether
// takes an end of the Linker's own.
func TestARunThatDoesNotAskHasItsFramesFromTheLinker(t *testing.T) {
	x := newAttachRig(t, "cat; echo oops >&2\n", "")
	resp := runCall(t, x.socket, strings.NewReader(runBody+"\nhello\n"))
	id := resp.Header.Get(TaskHeader)
	c := &askingCall{br: bufio.NewReader(resp.Body), resp: resp}
	out, log, status := c.rest(t)
	if resp.StatusCode != http.StatusOK || out != "hello\n" || log != "oops\n" {
		t.Errorf("answer %d with %q and %q", resp.StatusCode, out, log)
	}
	wantTaskEnd(t, status, "exited", 0)
	if status.ID != id {
		t.Errorf("status of %q, want %q", status.ID, id)
	}
	// The tether took the caller's end from the Linker.
	starts := x.fr.started()
	if got := starts[len(starts)-1]; got.Caller == "" || !got.Handed {
		t.Errorf("the start got the caller %q, handed %v", got.Caller, got.Handed)
	}
}
