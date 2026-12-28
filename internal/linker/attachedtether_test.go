package linker

// The attached task whose caller asks for the connection, with the real
// sealab-tether and the real Linker: the caller speaks frames with the task's
// tether. The tests skip with no sealab-tether, as tethercalls_test.go says.

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// attachRig is a Linker with Config.Calls whose Runner starts a real tether
// for each task, and the socket of a task that holds the task service. The
// program of each later task is script, in the directory seat.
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
	f.more = func(c *Config) { c.Calls, c.SocketDir = true, sockets }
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
		callDir := filepath.Join(f.dir, in.ID, callName)
		over := t.Context()
		go func() {
			err := startTetherIn(t, x.seat, bin, in, callDir, script)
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

// The switch turns the road off for each later start, and ends no asked call:
// the connection is the tether's, and a Linker without Config.Calls, which
// removes the task's sockets of names, does not touch it. The task's end is in
// Show, as for each task that such a Linker restores.
func TestAnAskedRunOutlivesARestartWithTheSwitchOff(t *testing.T) {
	x := newAttachRig(t, "echo one; while [ ! -e go ]; do sleep 0.01; done; cat; exit 5\n", "")
	c := askRun(t, x.socket, nil)
	id := c.switched(t)
	c.until(t, "one")
	sockets := filepath.Dir(x.l.controls)
	x.more = func(c *Config) { c.SocketDir = sockets }
	x.restart(t, nil)
	if names := socketNames(filepath.Join(x.dir, id, callName)); len(names) != 0 {
		t.Errorf("the task has the sockets %v", names)
	}
	c.Write(input("after\n"))
	c.Write(input(""))
	if err := os.WriteFile(filepath.Join(x.seat, "go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, status := c.rest(t)
	if out != "after\n" {
		t.Errorf("after the restart, the output %q", out)
	}
	wantTaskEnd(t, status, "failed", 5)
	a := mustCall(t, rootCaller(x.l), http.MethodPost, taskSvc+"/Wait", `{"task":"`+id+`","timeout_seconds":10}`)
	if !strings.Contains(string(a.body), `"state":"failed"`) {
		t.Errorf("Wait answers %d %s", a.status, a.body)
	}
	if got := x.fr.stopped(); len(got) != 0 {
		t.Errorf("the Runner got a Stop of %v", got)
	}
}

// A task calls Run on the socket of the name in its directory, so the
// connection that the Linker hands the task's tether is its end of a pair, and
// the caller's tether holds the other. The bytes pass the two tethers, also
// after a restart of the Linker. A restart with the switch off takes the
// caller's socket of the name, and not the connection that the caller's tether
// holds.
func TestAnAskedRunOnTheSocketOfItsNamePassesBothTethers(t *testing.T) {
	for what, off := range map[string]bool{"a restart": false, "a restart with the switch off": true} {
		t.Run(what, func(t *testing.T) { askedRunPassesBothTethers(t, off) })
	}
}

func askedRunPassesBothTethers(t *testing.T, off bool) {
	x := newAttachRig(t, "echo one; while [ ! -e go ]; do sleep 0.01; done; cat\n", "")
	// The caller is a task with a tether too.
	bin := theTether(t)
	var caller string
	x.fr.mu.Lock()
	asked := x.fr.onStart
	x.fr.onStart = func(in runner.StartInput) error {
		x.fr.onStart = asked
		go startTether(t, bin, in, filepath.Join(x.dir, in.ID, callName))
		return nil
	}
	x.fr.mu.Unlock()
	caller = startTask(t, rootCaller(x.l), spawning)
	socket := filepath.Join(x.dir, caller, callName, "sys", "task.sock")
	waitFor(t, func() bool {
		_, err := os.Stat(socket)
		return err == nil
	})
	c := askRunAt(t, socket, "/Run", nil)
	c.switched(t)
	c.until(t, "one")
	if off {
		sockets := filepath.Dir(x.l.controls)
		x.more = func(c *Config) { c.SocketDir = sockets }
	}
	x.restart(t, nil)
	if _, err := os.Stat(socket); isGone(socket) != off {
		t.Errorf("after the restart, the caller's socket of the name: %v", err)
	}
	c.Write(input("after\n"))
	if err := os.WriteFile(filepath.Join(x.seat, "go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, status := c.rest(t)
	if out != "after\n" {
		t.Errorf("after the restart, the output %q", out)
	}
	wantTaskEnd(t, status, "exited", 0)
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
		c.Calls, c.SocketDir = true, shortDir(t)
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
func TestARunThatDoesNotAskKeepsTodaysRoadWithCalls(t *testing.T) {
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
	// The tether took the caller's end on the connection of its start.
	starts := x.fr.started()
	if got := starts[len(starts)-1]; got.Caller == "" || got.Caller != got.CallsLinker {
		t.Errorf("the start got the caller %q and the Linker %q", got.Caller, got.CallsLinker)
	}
}

// The description of the task service says that Run takes an asked call, with
// Config.Calls alone. Without it, such a call is refused as each other call of
// HTTP/1.1, and the task's start is today's.
func TestAnAskedRunWithoutCallsIsRefused(t *testing.T) {
	describe := func(socket string) map[string]any {
		var d map[string]any
		a := mustCall(t, socketCaller(socket), http.MethodGet, "/"+TaskService, "")
		if err := json.Unmarshal(a.body, &d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	x := newAttachRig(t, "true\n", "")
	if got := describe(x.socket)["attach"]; got != 1.0 {
		t.Errorf("with Calls, the description says attach %v, want 1", got)
	}

	fr, _, socket := runRig(t)
	if got, ok := describe(socket)["attach"]; ok {
		t.Errorf("without Calls, the description says attach %v", got)
	}
	c := askRun(t, socket, nil)
	body, _ := io.ReadAll(c.resp.Body)
	if c.resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "HTTP/2") {
		t.Errorf("answer %d %s", c.resp.StatusCode, body)
	}
	if got := len(fr.started()); got != 1 {
		t.Errorf("%d starts, want the one of the task itself", got)
	}
}
