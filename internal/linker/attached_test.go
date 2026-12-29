package linker

import (
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// The tests of the Linker's side of an attached task: the socket that it makes
// for the task's sealab-tether, and what it relays.

// frames reads the frames of an answer in a goroutine, so that a test can see
// that none comes.
func frames(resp *http.Response) <-chan string {
	out := make(chan string, 16)
	go func() {
		defer close(out)
		for {
			k, p, err := service.ReadFrame(resp.Body)
			if err != nil {
				return
			}
			out <- string('0'+rune(k)) + " " + string(p)
		}
	}()
	return out
}

func wantNext(t *testing.T, c <-chan string, prefix string) {
	t.Helper()
	select {
	case f := <-c:
		if !strings.HasPrefix(f, prefix) {
			t.Fatalf("frame %q, want %q", f, prefix)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("no frame, want %q", prefix)
	}
}

func wantNone(t *testing.T, c <-chan string) {
	t.Helper()
	select {
	case f := <-c:
		t.Fatalf("frame %q, want none yet", f)
	case <-time.After(200 * time.Millisecond):
	}
}

// startRun runs a task and returns its answer, id and tether's connection.
func startRun(t *testing.T) (*fakeRunner, *http.Response, string, net.Conn) {
	t.Helper()
	fr, _, socket := runRig(t)
	resp := runCall(t, socket, strings.NewReader(runBody))
	id := resp.Header.Get(TaskHeader)
	return fr, resp, id, fr.pipe(t, id)
}

// The path that the Runner gets is a socket of mode 0600 in the directory
// callers of the Linker's socket directory, and it is gone after the call.
func TestRunGivesTheRunnerASocketOfItsOwnAndRemovesIt(t *testing.T) {
	fr := newFakeRunner()
	var socketDir string
	l, dir := newTestLinker(t, fr, func(c *Config) { socketDir = c.SocketDir })
	var mode fs.FileMode
	fr.mu.Lock()
	fr.noTether = true
	fr.onStart = func(in runner.StartInput) error {
		if in.Caller != "" {
			if info, err := os.Lstat(in.Caller); err == nil {
				mode = info.Mode()
			}
		}
		return nil
	}
	fr.mu.Unlock()
	socket := socketOf(dir, startTask(t, rootCaller(l), spawning))
	resp := runCall(t, socket, strings.NewReader(runBody))
	id := resp.Header.Get(TaskHeader)
	starts := fr.started()
	path := starts[len(starts)-1].Caller
	if want := socketDir + "/callers/" + id; path != want || mode != fs.ModeSocket|0o600 {
		t.Fatalf("the start got %q of mode %v, want %q of mode 0600", path, mode, want)
	}
	endRun(fr, id, "failed", ptr(125))
	fr.emit(runner.Event{ID: id})
	io.ReadAll(resp.Body)
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("after the call, the socket: %v", err)
	}
}

// The status comes after both empty frames, also when the task's unit ended
// first.
func TestRunGivesTheStatusAfterBothStreamsEnd(t *testing.T) {
	fr, resp, id, w := startRun(t)
	c := frames(resp)
	endRun(fr, id, "exited", ptr(0))
	fr.emit(runner.Event{ID: id})
	runnerFrame(t, w, service.FrameOutput, "")
	wantNext(t, c, "1 ")
	wantNone(t, c)
	runnerFrame(t, w, service.FrameLog, "late")
	runnerFrame(t, w, service.FrameLog, "")
	wantNext(t, c, "2 late")
	wantNext(t, c, "2 ")
	wantNext(t, c, "3 ")
}

// A task that closed both its streams and runs on keeps its call until its
// unit ends, and gets no Stop.
func TestRunOfATaskThatClosedItsStreamsKeepsItsCall(t *testing.T) {
	fr, resp, id, w := startRun(t)
	c := frames(resp)
	runnerFrame(t, w, service.FrameOutput, "")
	runnerFrame(t, w, service.FrameLog, "")
	wantNext(t, c, "1 ")
	wantNext(t, c, "2 ")
	wantNone(t, c)
	if got := fr.stopped(); len(got) != 0 {
		t.Fatalf("the Runner got a Stop of %v", got)
	}
	endRun(fr, id, "exited", ptr(0))
	fr.emit(runner.Event{ID: id})
	wantNext(t, c, "3 ")
}

// A Runner that is away, as while it restarts, cuts no call.
func TestRunIsNotCutWhileTheRunnerIsAway(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, func(c *Config) { c.watchPause = 10 * time.Millisecond })
	socket := socketOf(dir, startTask(t, rootCaller(l), spawning))
	resp := runCall(t, socket, strings.NewReader(runBody))
	id := resp.Header.Get(TaskHeader)
	w := fr.pipe(t, id)
	c := frames(resp)
	fr.mu.Lock()
	up := fr.runs[id]
	fr.getErr = service.Errorf(service.Unavailable, "the Runner is away")
	fr.mu.Unlock()
	fr.emit(runner.Event{ID: id})
	runnerFrame(t, w, service.FrameOutput, "x")
	wantNext(t, c, "1 x")
	time.Sleep(100 * time.Millisecond)
	up.run.State, up.run.ExitCode = "exited", ptr(0)
	fr.set(id, up)
	fr.mu.Lock()
	fr.getErr = nil
	fr.mu.Unlock()
	endFrames(t, fr, id, w)
	wantNext(t, c, "1 ")
	wantNext(t, c, "2 ")
	wantNext(t, c, "3 ")
}

// The connection closes when the caller leaves, and the task is stopped.
func TestRunClosesTheConnectionWhenTheCallerGoes(t *testing.T) {
	fr, resp, id, w := startRun(t)
	runnerFrame(t, w, service.FrameOutput, "x")
	wantFrame(t, resp, service.FrameOutput, "x")
	resp.Body.Close()
	select {
	case <-fr.input(t, id).done:
	case <-time.After(5 * time.Second):
		t.Fatal("the connection stayed open")
	}
	waitFor(t, func() bool { return slices.Contains(fr.stopped(), id) })
}

// A start that fails answers at once, and leaves no socket.
func TestRunOfAStartThatFailsAnswersItsErrorAtOnce(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	socket := socketOf(dir, startTask(t, rootCaller(l), spawning))
	var path string
	fr.mu.Lock()
	fr.onStart = func(in runner.StartInput) error {
		path = in.Caller
		return service.Errorf(service.Unavailable, "no tether here")
	}
	fr.mu.Unlock()
	resp := runCall(t, socket, strings.NewReader(runBody))
	got, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(got), "no tether here") || resp.Header.Get(TaskHeader) != "" {
		t.Fatalf("answer %d %s with %v", resp.StatusCode, got, resp.Header)
	}
	if _, err := os.Lstat(path); path == "" || !os.IsNotExist(err) {
		t.Fatalf("the socket %q: %v", path, err)
	}
}

// A task that fails before its tether connects gets the end of its log, as
// frames of the log, both empty frames and its status.
func TestRunOfATaskThatFailsBeforeItsTetherConnects(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	socket := socketOf(dir, startTask(t, rootCaller(l), spawning))
	fr.mu.Lock()
	fr.noTether = true
	fr.mu.Unlock()
	resp := runCall(t, socket, strings.NewReader(runBody))
	id := resp.Header.Get(TaskHeader)
	c := frames(resp)
	endRun(fr, id, "failed", ptr(125))
	fr.emit(runner.Event{ID: id})
	// outputStandIn answers the request that it got.
	wantNext(t, c, "2 /"+runner.ReadService+"/Output ")
	wantNext(t, c, "1 ")
	wantNext(t, c, "2 ")
	wantNext(t, c, "3 ")
}

// A task that exits with no tether to connect gave no byte to its caller, so
// the answer is no status.
func TestRunOfATaskThatExitsWithNoTetherEndsInAnErrorFrame(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	socket := socketOf(dir, startTask(t, rootCaller(l), spawning))
	fr.mu.Lock()
	fr.noTether = true
	fr.mu.Unlock()
	resp := runCall(t, socket, strings.NewReader(runBody))
	id := resp.Header.Get(TaskHeader)
	endRun(fr, id, "exited", ptr(0))
	fr.emit(runner.Event{ID: id})
	wantErrorFrame(t, resp)
}

// A quiet task gets an alive frame when the Linker wrote no frame for a time.
func TestRunWritesAnAliveFrameWhenItWroteNoFrame(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, func(c *Config) { c.aliveEvery = 50 * time.Millisecond })
	socket := socketOf(dir, startTask(t, rootCaller(l), spawning))
	resp := runCall(t, socket, strings.NewReader(runBody))
	wantFrame(t, resp, service.FrameAlive, "")
}

// A sealab-tether that dies cuts the connection while its unit still runs the
// stop command. The call ends in an error frame, and the task gets no Stop: a
// Stop there marks the task "stopped", and the Runner's end is "failed" for
// "tether".
func TestRunLeavesTheEndOfACutTaskToTheRunner(t *testing.T) {
	for name, endFirst := range map[string]bool{"the end after the cut": false, "the end before the cut": true} {
		t.Run(name, func(t *testing.T) {
			fr, resp, id, w := startRun(t)
			fail := func() {
				endRun(fr, id, "failed", nil)
				fr.mu.Lock()
				a := fr.runs[id]
				a.run.Reason = "tether"
				fr.runs[id] = a
				fr.mu.Unlock()
				fr.emit(runner.Event{ID: id})
			}
			if endFirst {
				fail()
				time.Sleep(200 * time.Millisecond)
				w.Close()
			} else {
				w.Close()
				time.Sleep(200 * time.Millisecond)
				fail()
			}
			wantErrorFrame(t, resp)
			if got := fr.stopped(); len(got) != 0 {
				t.Fatalf("the Runner got a Stop of %v", got)
			}
		})
	}
}

// ownTether runs a task whose call has body, and returns the answer, the id,
// and a connection to the task's socket that the test alone reads and writes.
func ownTether(t *testing.T, body io.Reader) (*fakeRunner, *http.Response, string, *net.UnixConn) {
	t.Helper()
	fr, _, socket := runRig(t)
	fr.mu.Lock()
	fr.noTether = true
	fr.mu.Unlock()
	resp := runCall(t, socket, body)
	starts := fr.started()
	control, err := askForCaller(starts[len(starts)-1].Caller)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { control.Close() })
	conn, err := takeCaller(control)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	return fr, resp, resp.Header.Get(TaskHeader), conn
}

// endFor makes the task id end as the Runner gives it, with reason.
func endFor(fr *fakeRunner, id, state, reason string, code *int) {
	endRun(fr, id, state, code)
	fr.mu.Lock()
	a := fr.runs[id]
	a.run.Reason = reason
	fr.runs[id] = a
	fr.mu.Unlock()
	fr.emit(runner.Event{ID: id})
}

// cutAndEnd does cut and end, in the order that endFirst says.
func cutAndEnd(endFirst bool, cut, end func()) {
	first, second := cut, end
	if endFirst {
		first, second = end, cut
	}
	first()
	time.Sleep(200 * time.Millisecond)
	second()
}

var bothOrders = map[string]bool{"the end after the cut": false, "the end before the cut": true}

// wantLog reads the log frame that holds the end of the log, which
// outputStandIn answers with the request that it got.
func wantLog(t *testing.T, resp *http.Response) {
	t.Helper()
	k, p, err := service.ReadFrame(resp.Body)
	if err != nil || k != service.FrameLog || !strings.HasPrefix(string(p), "/"+runner.ReadService+"/Output ") {
		t.Fatalf("frame of kind %d with %q, %v; want the end of the log", k, p, err)
	}
}

// A start that fails after its tether connected, with no word on the
// connection, gives the caller the end of the log, both empty frames and the
// status.
func TestRunOfAStartThatFailsAfterTheConnectionGivesTheLog(t *testing.T) {
	for name, endFirst := range bothOrders {
		t.Run(name, func(t *testing.T) {
			fr, resp, id, w := ownTether(t, strings.NewReader(runBody))
			cutAndEnd(endFirst, func() { w.Close() }, func() { endFor(fr, id, "failed", "self", ptr(127)) })
			wantLog(t, resp)
			wantFrame(t, resp, service.FrameOutput, "")
			wantFrame(t, resp, service.FrameLog, "")
			wantStatus(t, resp, id, "failed", ptr(127))
		})
	}
}

// The runtime's words reach the caller from the connection, so the Linker
// sends no log after them, and sends each empty frame that did not come.
func TestRunOfAStartThatFailsWithWordsSendsNoSecondLog(t *testing.T) {
	for name, endFirst := range bothOrders {
		for stream, ended := range map[string]bool{"the log open": false, "the log ended": true} {
			t.Run(name+", "+stream, func(t *testing.T) {
				fr, resp, id, w := ownTether(t, strings.NewReader(runBody))
				cutAndEnd(endFirst, func() {
					runnerFrame(t, w, service.FrameLog, "not found\n")
					if ended {
						runnerFrame(t, w, service.FrameLog, "")
					}
					w.Close()
				}, func() { endFor(fr, id, "failed", "self", ptr(127)) })
				wantFrame(t, resp, service.FrameLog, "not found\n")
				if ended {
					wantFrame(t, resp, service.FrameLog, "")
					wantFrame(t, resp, service.FrameOutput, "")
				} else {
					wantFrame(t, resp, service.FrameOutput, "")
					wantFrame(t, resp, service.FrameLog, "")
				}
				wantStatus(t, resp, id, "failed", ptr(127))
			})
		}
	}
}

// No frame of the log follows the empty one, which ends the stream.
func TestRunOfAStartThatFailsSendsNoLogAfterTheLogEnded(t *testing.T) {
	fr, resp, id, w := ownTether(t, strings.NewReader(runBody))
	runnerFrame(t, w, service.FrameLog, "")
	w.Close()
	endFor(fr, id, "failed", "self", ptr(127))
	wantFrame(t, resp, service.FrameLog, "")
	wantFrame(t, resp, service.FrameOutput, "")
	wantStatus(t, resp, id, "failed", ptr(127))
}

// A cut before both empty frames is an error for each end but that of a start
// that failed.
func TestRunOfACutConnectionThatIsNoFailedStartEndsInAnErrorFrame(t *testing.T) {
	for _, end := range []struct{ state, reason string }{{"exited", "self"}, {"stopped", "stopped"}, {"failed", "tether"}} {
		for name, endFirst := range bothOrders {
			t.Run(end.state+" for "+end.reason+", "+name, func(t *testing.T) {
				fr, resp, id, w := ownTether(t, strings.NewReader(runBody))
				cutAndEnd(endFirst, func() { w.Close() }, func() { endFor(fr, id, end.state, end.reason, nil) })
				wantErrorFrame(t, resp)
			})
		}
	}
}

// leaveInputUnread reads one byte of the input at w and closes it, so that the
// rest waits unread, and the Linker's side of the connection gets a reset.
func leaveInputUnread(t *testing.T, w *net.UnixConn) {
	t.Helper()
	if _, err := io.ReadFull(w, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	w.Close()
}

// A reset is an end of the connection: after both empty frames it is in order,
// and before them it is a cut as an end of file is.
func TestRunTakesAResetForTheEndOfTheConnection(t *testing.T) {
	t.Run("after both empty frames", func(t *testing.T) {
		fr, resp, id, w := ownTether(t, strings.NewReader(runBody+"\ninput"))
		runnerFrame(t, w, service.FrameOutput, "")
		runnerFrame(t, w, service.FrameLog, "")
		leaveInputUnread(t, w)
		endFor(fr, id, "exited", "self", ptr(0))
		wantFrame(t, resp, service.FrameOutput, "")
		wantFrame(t, resp, service.FrameLog, "")
		wantStatus(t, resp, id, "exited", ptr(0))
	})
	t.Run("before them", func(t *testing.T) {
		fr, resp, id, w := ownTether(t, strings.NewReader(runBody+"\ninput"))
		leaveInputUnread(t, w)
		endFor(fr, id, "failed", "self", ptr(127))
		wantLog(t, resp)
		wantFrame(t, resp, service.FrameOutput, "")
		wantFrame(t, resp, service.FrameLog, "")
		wantStatus(t, resp, id, "failed", ptr(127))
	})
}

// The input ends with the empty frame of input. The Linker closes no direction
// of the connection alone while the task runs.
func TestRunEndsTheInputWithAFrameAndClosesNoDirection(t *testing.T) {
	_, resp, _, w := ownTether(t, strings.NewReader(runBody+"\ninput"))
	for _, want := range []string{"input", ""} {
		if k, p, err := service.ReadFrame(w); err != nil || k != service.FrameInput || string(p) != want {
			t.Fatalf("frame of kind %d with %q, %v; want the input %q", k, p, err, want)
		}
	}
	w.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	if n, err := w.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("after the empty frame: %d bytes, %v; want an open connection with no byte", n, err)
	}
	runnerFrame(t, w, service.FrameOutput, "after")
	wantFrame(t, resp, service.FrameOutput, "after")
}

// A write of input that fails ends the input alone: the frames that come after
// it reach the caller.
func TestRunRelaysTheFramesAfterAWriteOfInputFails(t *testing.T) {
	body, input := io.Pipe()
	t.Cleanup(func() { input.Close() })
	go io.WriteString(input, runBody+"\n")
	_, resp, _, w := ownTether(t, body)
	if err := w.CloseRead(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(input, "input"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	runnerFrame(t, w, service.FrameOutput, "after")
	wantFrame(t, resp, service.FrameOutput, "after")
}

// The two empty frames say nothing of the end: a start that failed after both
// gives the status alone.
func TestRunOfAStartThatFailsAfterBothStreamsEndedGivesTheStatusAlone(t *testing.T) {
	fr, resp, id, w := ownTether(t, strings.NewReader(runBody))
	runnerFrame(t, w, service.FrameOutput, "")
	runnerFrame(t, w, service.FrameLog, "")
	w.Close()
	endFor(fr, id, "failed", "self", ptr(127))
	wantFrame(t, resp, service.FrameOutput, "")
	wantFrame(t, resp, service.FrameLog, "")
	wantStatus(t, resp, id, "failed", ptr(127))
}
