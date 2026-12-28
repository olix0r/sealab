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
	"slices"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// An attached task, a task of Run, gives its caller its streams through a
// connection with the task's sealab-tether, which sends frames of the task's
// standard output and standard error, and takes frames of its standard input.
// With no Config.Calls, the tether makes that connection to a unix socket that
// the Linker makes, and the Linker relays it. handoff.go is the other case. The
// Runner carries no byte of the task.

const (
	// callersDir is the directory of the sockets of the attached tasks, below
	// the directory of the root's socket. No task mounts it.
	callersDir = "callers"
	// aliveEvery is the time after which the answer of Run gets an alive frame
	// when the Linker wrote no frame.
	aliveEvery = time.Minute
	// acceptAfterEnd is the time to take a connection of a task that has ended.
	// Its sealab-tether is gone, so a connection that it made waits already.
	acceptAfterEnd = 100 * time.Millisecond
	// endAfterCut is the time for the Runner to give the end of a task whose
	// connection was cut. It is longer, by a margin, than the two runs of the
	// stop command in a stop of the task's unit.
	endAfterCut = 2*runner.StopStepTimeout + 10*time.Second
	// inputChunk is the part of the caller's body that one frame carries.
	inputChunk = 32 << 10
)

// errStreamsCut is the end of a connection of a task before both its streams
// ended.
var errStreamsCut = service.Errorf(service.Internal, "the connection to the task ended before its output did")

// listenCaller makes the socket at which the tether of the task id connects,
// with mode 0600, and listens there. Close of the listener removes it.
func (l *Linker) listenCaller(id string) (*net.UnixListener, error) {
	path := filepath.Join(l.callers, id)
	os.Remove(path)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// callerSocket is where the Linker takes the connection of an attached task's
// tether: the socket of listenCaller, or the handoff of a tether with calls.
type callerSocket interface {
	Accept() (net.Conn, error)
	SetDeadline(time.Time) error
	Close() error
}

// taskEnd is what the Runner says of the end of a task, or why it cannot.
type taskEnd struct {
	run runner.Task
	err error
}

// awaitEnd returns the task c in scope once the Runner says that it has ended.
// It waits out a Runner that does not answer for restoreWait, as at a restart of
// the Runner, which ends no task.
func (l *Linker) awaitEnd(ctx context.Context, scope service.RealmPath, c *child) (runner.Task, error) {
	cursor := ""
	var away time.Time
	for {
		run, err := runner.Task{}, error(nil)
		// The cursor comes before the read, so that an end after the read is an
		// event after the cursor.
		if cursor == "" {
			var first runner.WaitOutput
			first, err = l.runner.Wait(ctx, scope, "", 0)
			cursor = first.Cursor
		}
		if err == nil {
			run, err = l.getTask(ctx, scope, c, false)
		}
		if err == nil {
			if runner.Ended(run.State) {
				return run, nil
			}
			waitCtx, cancel := context.WithTimeout(ctx, time.Duration(l.waitHold)*time.Second+l.callTimeout)
			var changes runner.WaitOutput
			changes, err = l.runner.Wait(waitCtx, scope, cursor, l.waitHold)
			cancel()
			cursor = changes.Cursor
		}
		if err == nil {
			away = time.Time{}
			continue
		}
		var e *service.Error
		if !errors.As(err, &e) || e.Code != service.Unavailable {
			return runner.Task{}, err
		}
		if away.IsZero() {
			away = time.Now()
		}
		if time.Since(away) > l.restoreWait {
			return runner.Task{}, err
		}
		cursor = ""
		select {
		case <-ctx.Done():
			return runner.Task{}, ctx.Err()
		case <-time.After(l.watchPause):
		}
	}
}

// tetherFrame is a frame of the tether's connection, or the error that ended the
// read of it.
type tetherFrame struct {
	kind    byte
	payload []byte
	err     error
}

// readTether gives the frames of conn to out until both streams have ended or
// a read fails. A frame that nobody takes before quit closes is dropped.
func readTether(conn net.Conn, out chan<- tetherFrame, quit <-chan struct{}) {
	ended := map[byte]bool{}
	for len(ended) < 2 {
		kind, payload, err := service.ReadFrame(conn)
		if err == nil && kind != service.FrameOutput && kind != service.FrameLog {
			err = errStreamsCut
		}
		select {
		case out <- tetherFrame{kind, payload, err}:
		case <-quit:
			return
		}
		if err != nil {
			return
		}
		if len(payload) == 0 {
			ended[kind] = true
		}
	}
}

// sendInput gives the bytes of input to the tether as frames of input, and the
// empty frame at the end of input. A read that fails gives no empty frame.
func sendInput(conn net.Conn, input io.Reader) {
	buf := make([]byte, inputChunk)
	for {
		n, err := input.Read(buf)
		if n > 0 && service.WriteFrame(conn, service.FrameInput, buf[:n]) != nil {
			return
		}
		if err != nil {
			if err == io.EOF {
				service.WriteFrame(conn, service.FrameInput, nil)
			}
			return
		}
	}
}

// relayAttached writes to w the frames of the attached task c until both of its
// streams have ended and the task has, and returns the task as the Runner gives
// it then. It takes one connection of ln, and gives it input. A connection that
// ends before both streams gives errStreamsCut, with the task if the Runner says
// within cutWait that it has ended. Such a cut of a task that is "failed" for
// "self" is a start that failed: relayAttached then ends the streams itself,
// with the task's log if the tether sent no byte of it and did not end its
// stream, and gives no error. The Runner's record is enough to tell, because a
// task that ran gets both empty frames from the tether at its end. A tether
// that dies gives "tether".
// relayAttached panics with http.ErrAbortHandler when ctx ends and when it
// cannot write a frame.
func (l *Linker) relayAttached(ctx context.Context, w http.ResponseWriter, ln callerSocket, input io.Reader, scope service.RealmPath, c *child) (runner.Task, error) {
	rc := http.NewResponseController(w)
	alive := time.NewTimer(l.aliveEvery)
	defer alive.Stop()
	send := func(kind byte, payload []byte) {
		if err := service.WriteFrame(w, kind, payload); err != nil || rc.Flush() != nil {
			panic(http.ErrAbortHandler)
		}
		alive.Reset(l.aliveEvery)
	}

	accepted := make(chan net.Conn, 1)
	go func() {
		// One connection for a socket: the close removes it.
		conn, err := ln.Accept()
		ln.Close()
		if err != nil {
			conn = nil
		}
		accepted <- conn
	}()
	endCtx, endCancel := context.WithCancel(ctx)
	ends := make(chan taskEnd, 1)
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		run, err := l.awaitEnd(endCtx, scope, c)
		ends <- taskEnd{run, err}
	}()
	quit := make(chan struct{})
	var conn net.Conn
	waiting := true
	defer func() {
		close(quit)
		endCancel()
		<-watched
		ln.Close()
		if waiting {
			conn = <-accepted
		}
		if conn != nil {
			conn.Close()
		}
	}()

	var frames chan tetherFrame
	done := map[byte]bool{}
	logged := false
	var end *taskEnd
	// cut runs from a cut of the connection. A sealab-tether that dies cuts it
	// while its unit is still stopping, and the Runner takes a Stop then for
	// the reason of the end.
	var cut <-chan time.Time
relay:
	for end == nil || waiting || conn != nil && len(done) < 2 {
		select {
		case conn = <-accepted:
			waiting = false
			if conn != nil {
				frames = make(chan tetherFrame)
				go readTether(conn, frames, quit)
				go sendInput(conn, input)
			}
		case f := <-frames:
			if f.err != nil {
				if end == nil {
					cut = time.After(l.cutWait)
					continue
				}
				if !failedItself(end.run) {
					return end.run, errStreamsCut
				}
				break relay
			}
			send(f.kind, f.payload)
			if len(f.payload) == 0 {
				done[f.kind] = true
			} else if f.kind == service.FrameLog {
				logged = true
			}
		case e := <-ends:
			if ctx.Err() != nil {
				panic(http.ErrAbortHandler)
			}
			if e.err != nil {
				return runner.Task{}, e.err
			}
			end = &e
			if cut != nil {
				if !failedItself(end.run) {
					return end.run, errStreamsCut
				}
				break relay
			}
			if waiting {
				ln.SetDeadline(time.Now().Add(acceptAfterEnd))
			}
		case <-cut:
			return runner.Task{}, errStreamsCut
		case <-alive.C:
			send(service.FrameAlive, nil)
		case <-ctx.Done():
			panic(http.ErrAbortHandler)
		}
	}
	if len(done) == 2 {
		return end.run, nil
	}
	// The start failed, or the task ended before its tether connected. One that
	// exited with no connection ran with no tether to carry its streams:
	// sealab-tether connects before the task runs.
	if conn == nil && end.run.State == runner.StateExited {
		return end.run, noTether(c.id)
	}
	// A start that failed has its reason in the task's log, unless the tether
	// sent the runtime's words. No frame of the log follows its empty one.
	if !logged && !done[service.FrameLog] {
		l.sendLog(ctx, scope, c.id, send)
	}
	for _, kind := range []byte{service.FrameOutput, service.FrameLog} {
		if !done[kind] {
			send(kind, nil)
		}
	}
	return end.run, nil
}

// noTether is the error of a task id that exited with no sealab-tether that
// carried its streams.
func noTether(id string) error {
	return service.Errorf(service.Internal, "the task %s ended, and its sealab-tether never connected: the host's sealab-tether is older than its Linker", id)
}

// failedItself reports whether run is "failed" for "self".
func failedItself(run runner.Task) bool {
	return run.State == runner.StateFailed && run.Reason == runner.ReasonSelf
}

// sendLog sends the end of the log of the task id in scope, as Output of
// stderr of the Runner gives it, in frames of the log. A log that cannot be read
// gives none.
func (l *Linker) sendLog(ctx context.Context, scope service.RealmPath, id string, send func(byte, []byte)) {
	ask, _ := json.Marshal(struct {
		ID     string `json:"id"`
		Stream string `json:"stream"`
	}{id, runner.StreamStderr})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+upstreamHost+"/"+runner.ReadService+"/Output", bytes.NewReader(ask))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(service.ScopeHeader, scope.String())
	a := &logAnswer{header: http.Header{}, send: send}
	l.read.ServeHTTP(a, req)
	if a.status != http.StatusOK {
		l.log.Warn("the log of a task that did not start cannot be read", slog.String("task", id), slog.Int("status", a.status))
	}
}

// logAnswer is the writer of an answer of the Runner's Output that sends each
// part of a successful one as a frame of the log.
type logAnswer struct {
	header http.Header
	status int
	send   func(byte, []byte)
}

func (a *logAnswer) Header() http.Header { return a.header }

func (a *logAnswer) WriteHeader(status int) { a.status = status }

func (a *logAnswer) Write(p []byte) (int, error) {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	if a.status == http.StatusOK {
		for part := range slices.Chunk(p, inputChunk) {
			a.send(service.FrameLog, part)
		}
	}
	return len(p), nil
}
