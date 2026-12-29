package linker

// The tether of an attached task takes its caller's connection from the Linker,
// before the task runs. The Linker listens for it at a socket of its own in
// callersDir. There the tether sends Start, and the Linker gives it the end of
// the connection on which it sends the frames of the task's streams and takes
// those of its input. For a caller that asks, it is the caller's own
// connection, and no byte of the task passes the Linker. For each other caller
// it is one end of a pair, and the Linker relays the other. A tether never
// takes a second connection, so a restart of the Linker does not end a task
// whose tether holds its caller's own.

import (
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

const (
	// attachHeader on a call of Run on HTTP/1.1 says that its caller asks for
	// the connection: the answer is 101, and then frames. attachProtocol is its
	// value, and the protocol that the 101 names.
	attachHeader   = "Sealab-Attach"
	attachValue    = "frames"
	attachProtocol = "sealab-frames"
)

// The records between the Linker and a tether, each one packet that starts with
// its kind: tether/src/wire.rs. A record of a tether that says another version
// ends the connection.
const (
	// Those of the Linker: its version, a u32; the caller's connection, with
	// the bytes read from it already and one descriptor; and the end.
	handVersionKind = 1
	handDoneKind    = 4
	handCallerKind  = 6
	// Those of the tether: it asks for the caller's connection; its version,
	// a u32; and what it sent its caller when its start fails.
	tetherStartKind   = 3
	tetherVersionKind = 6
	tetherFailedKind  = 7

	handVersion = 1
	// handWait is the bound of one send to a tether.
	handWait = time.Second
)

// What a tether whose start fails says that it sent its caller: the bits of
// its record. Caller of tether/src/caller.rs.
const (
	saidLog       = 1
	saidOutputEnd = 2
	saidLogEnd    = 4
)

// callerEnd is what the tether of an attached task takes: a connection, and
// the bytes that were read from it already. sent runs when the tether has the
// descriptor, or gets none. A zero callerEnd gives none.
type callerEnd struct {
	conn  net.Conn
	early []byte
	sent  func()
}

// handoff is the passing of the caller's end from the call of Run to the
// task's tether.
type handoff struct {
	// ln takes the tether, once, at path.
	ln   *net.UnixListener
	path string
	// asked gets the channel for the end when the tether asks for it.
	asked chan chan<- callerEnd
	// failed gets what the tether sent its caller when its start fails, and
	// gone closes when the connection of the tether has ended.
	failed chan byte
	gone   chan struct{}

	// quit and late end an Accept: at Close and at the deadline.
	quit, late         chan struct{}
	quitOnce, lateOnce sync.Once
}

// listenTether listens for the tether of the new task id, with mode 0600, and
// serves it until its connection or the Linker ends. The caller calls it before
// the Runner gets the start, and closes the handoff.
func (l *Linker) listenTether(id string) (*handoff, error) {
	path := filepath.Join(l.callers, id)
	os.Remove(path)
	ln, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: path, Net: "unixpacket"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	h := &handoff{ln: ln, path: path, asked: make(chan chan<- callerEnd), failed: make(chan byte, 1), gone: make(chan struct{}), quit: make(chan struct{}), late: make(chan struct{})}
	go h.serve(l.cascadeCtx, l.log.With("realm", id))
	return h, nil
}

// serve takes the tether, gives it the caller's end when it asks, and reads
// what it says until its connection or ctx ends.
func (h *handoff) serve(ctx context.Context, log *slog.Logger) {
	defer close(h.gone)
	conn, err := h.ln.AcceptUnix()
	if err != nil {
		return
	}
	// One connection for a socket: the close removes it.
	h.ln.Close()
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	if err := sendRecord(conn, binary.BigEndian.AppendUint32([]byte{handVersionKind}, handVersion), -1); err != nil {
		log.Warn("the connection to a tether ended", "error", err)
		return
	}
	given := false
	buf := make([]byte, 16)
	for {
		n, err := conn.Read(buf)
		if err != nil || n == 0 {
			return
		}
		switch {
		case n == 1 && buf[0] == tetherStartKind && !given:
			given = true
			if err := give(conn, h.ask(ctx)); err != nil {
				log.Warn("a tether did not take its caller's connection", "error", err)
				return
			}
		case n == 5 && buf[0] == tetherVersionKind:
			if binary.BigEndian.Uint32(buf[1:5]) != handVersion {
				log.Warn("a tether speaks another version, and the Linker leaves it")
				return
			}
		case n == 2 && buf[0] == tetherFailedKind && given:
			select {
			case h.failed <- buf[1]:
			default:
			}
		default:
			log.Warn("a tether sent a record that the Linker does not take")
			return
		}
	}
}

// give sends the tether on conn the caller's end, when there is one, and then
// the end of what the Linker sends.
func give(conn *net.UnixConn, end callerEnd) error {
	if end.sent != nil {
		defer end.sent()
	}
	if end.conn != nil {
		var sendErr error
		err := withFD(end.conn, func(fd int) {
			sendErr = sendRecord(conn, append([]byte{handCallerKind}, end.early...), fd)
		})
		if err := cmp.Or(err, sendErr); err != nil {
			return err
		}
	}
	return sendRecord(conn, []byte{handDoneKind}, -1)
}

// sendRecord writes one record to a tether, with fd when it is not negative,
// within handWait.
func sendRecord(conn *net.UnixConn, record []byte, fd int) error {
	var oob []byte
	if fd >= 0 {
		oob = unix.UnixRights(fd)
	}
	if err := conn.SetWriteDeadline(time.Now().Add(handWait)); err != nil {
		return err
	}
	_, _, err := conn.WriteMsgUnix(record, oob, nil)
	return err
}

// withFD calls f with the descriptor of c, which stays open until f returns.
func withFD(c net.Conn, f func(fd int)) error {
	u, ok := c.(*net.UnixConn)
	if !ok {
		return errors.New("the connection is no unix socket")
	}
	raw, err := u.SyscallConn()
	if err != nil {
		return err
	}
	return raw.Control(func(s uintptr) { f(int(s)) })
}

// ask returns the end that the call of Run gives the tether, and a zero one
// when the call gives none.
func (h *handoff) ask(ctx context.Context) callerEnd {
	reply := make(chan callerEnd, 1)
	select {
	case h.asked <- reply:
	case <-h.quit:
		return callerEnd{}
	case <-ctx.Done():
		return callerEnd{}
	}
	// Whoever takes the channel gives an end.
	return <-reply
}

// Accept makes a pair, gives the tether one end, and returns the other. It is
// the Accept of the socket of a caller: see relayAttached.
func (h *handoff) Accept() (net.Conn, error) {
	select {
	case reply := <-h.asked:
		own, far, err := connPair()
		if err != nil {
			reply <- callerEnd{}
			return nil, err
		}
		reply <- callerEnd{conn: far, sent: func() { far.Close() }}
		return own, nil
	case <-h.late:
		return nil, os.ErrDeadlineExceeded
	case <-h.quit:
		return nil, net.ErrClosed
	}
}

// SetDeadline ends an Accept at t.
func (h *handoff) SetDeadline(t time.Time) error {
	time.AfterFunc(time.Until(t), func() { h.lateOnce.Do(func() { close(h.late) }) })
	return nil
}

// Close ends each Accept and ask that has not met, and the wait for a tether
// that has not connected, whose socket it removes.
func (h *handoff) Close() error {
	h.quitOnce.Do(func() {
		close(h.quit)
		h.ln.Close()
	})
	return nil
}

// connPair returns the two ends of a new pair of connected sockets.
func connPair() (net.Conn, net.Conn, error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	var conns [2]net.Conn
	for i, fd := range fds {
		f := os.NewFile(uintptr(fd), "pair")
		conn, ferr := net.FileConn(f)
		f.Close()
		conns[i], err = conn, cmp.Or(err, ferr)
	}
	if err != nil {
		for _, conn := range conns {
			if conn != nil {
				conn.Close()
			}
		}
		return nil, nil, err
	}
	return conns[0], conns[1], nil
}

// switchProtocols answers 101 for the task id, and returns the connection of
// the call with the bytes that the Linker has read past the request. The
// connection no longer ends for stillness: the Linker reads none of it.
func switchProtocols(w http.ResponseWriter, id string) (net.Conn, []byte, error) {
	w.Header().Set("Connection", "Upgrade")
	w.Header().Set("Upgrade", attachProtocol)
	w.Header().Set(TaskHeader, id)
	conn, brw, err := service.Switch(w)
	if err != nil {
		return nil, nil, err
	}
	if s, ok := conn.(*stillConn); ok {
		s.timer.Stop()
	}
	early, err := brw.Reader.Peek(brw.Reader.Buffered())
	if err != nil {
		conn.Close()
		return nil, nil, err
	}
	return conn, early, nil
}

// passConn is conn as the descriptor of it can be passed: a stillConn holds
// the socket that it wraps.
func passConn(conn net.Conn) net.Conn {
	if s, ok := conn.(*stillConn); ok {
		return s.Conn
	}
	return conn
}

// serveAsked answers the call of Run of an asking caller for the task c, which
// has started: it answers 101 and gives the tether the connection. It then
// keeps the connection until the task ends, and reads nothing from it. The
// end of the connection is the caller's leave, which the tether sees. A Linker
// that stops closes its copy, and the task goes on.
//
// The Linker writes frames only for a task whose start fails: the tether
// sends the status of a task that ran. serveAsked returns handed when the
// connection is the tether's, and ended when the task has ended. When it
// returns neither, the caller left before the tether asked.
func (l *Linker) serveAsked(w http.ResponseWriter, r *http.Request, caller, c *child, scope service.RealmPath, h *handoff) (handed, ended bool) {
	// The context of the request ends at the answer, and the wait does not.
	stops, done := endAtStop(context.WithoutCancel(r.Context()), 0, nil)
	defer done()
	ctx, cancel := context.WithCancel(stops)
	defer cancel()
	defer context.AfterFunc(l.cascadeCtx, cancel)()
	ends := make(chan taskEnd, 1)
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		run, err := l.awaitEnd(ctx, scope, c)
		ends <- taskEnd{run, err}
	}()
	defer func() {
		cancel()
		<-watched
	}()

	var conn net.Conn
	var reply chan<- callerEnd
	var end *taskEnd
	select {
	case reply = <-h.asked:
	case e := <-ends:
		end = &e
	case <-r.Context().Done():
		return false, false
	}
	conn, early, err := switchProtocols(w, c.id)
	if err != nil {
		if reply != nil {
			reply <- callerEnd{}
		}
		l.log.Error("a connection cannot be handed over", "realm", c.id, "error", err)
		return false, false
	}
	defer conn.Close()
	if reply != nil {
		reply <- callerEnd{conn: passConn(conn), early: early}
		select {
		case e := <-ends:
			end = &e
		case <-ctx.Done():
			return true, false
		}
	}
	// A wait that fails gives no word of the task, and the connection that the
	// tether holds is not the Linker's to write on.
	if ctx.Err() != nil || reply != nil && end.err != nil {
		return true, false
	}

	conn.SetWriteDeadline(time.Now().Add(l.cutWait))
	send := func(kind byte, payload []byte) { service.WriteFrame(conn, kind, payload) }
	fail := func(err error) { service.WriteErrorFrame(conn, err) }
	if end.err != nil {
		fail(end.err)
		return true, false
	}
	var said byte
	if reply != nil {
		// The tether has exited, so its control connection ends.
		select {
		case <-h.gone:
		case <-time.After(l.cutWait):
		}
		select {
		case said = <-h.failed:
		default:
			return true, true
		}
	} else if end.run.State == runner.StateExited {
		fail(noTether(c.id))
		return true, true
	}
	if said&(saidLog|saidLogEnd) == 0 {
		l.sendLog(ctx, scope, c.id, send)
	}
	if said&saidOutputEnd == 0 {
		send(service.FrameOutput, nil)
	}
	if said&saidLogEnd == 0 {
		send(service.FrameLog, nil)
	}
	status, err := l.statusOf(caller, c, end.run)
	if err != nil {
		fail(err)
		return true, true
	}
	send(service.FrameStatus, status)
	return true, true
}

// statusOf returns the payload of the status frame of the task c of caller.
func (l *Linker) statusOf(caller, c *child, run runner.Task) ([]byte, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return json.Marshal(l.taskOut(caller, c, run))
}

// readOut reads the body of a call that asks to its end: the bytes past the
// request are frames.
func readOut(body io.Reader) {
	io.Copy(io.Discard, body)
}
