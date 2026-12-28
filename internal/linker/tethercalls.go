package linker

// A task's calls through its tether: docs/notes/calls-proto.md. With
// Config.Calls, each task has one socket for each name that its realm holds and
// that is short enough for a socket, below call in its directory. The Linker
// makes them, and the task's tether holds their listening ends. The tether of a
// new task connects to the Linker at its start, and the Linker gives it the
// ends there, before the task runs. A Linker that starts later connects once to
// the tether's control socket. The Linker hands over one open connection for
// each connection of the task:
//
//   - to a service that reads the first line, after the Linker wrote the line:
//     the Linker then reads no byte of it, and keeps a copy;
//   - to the Linker itself for each other name, which serves the connection as
//     it serves the task's one socket: the relay, its own services, and the
//     answer for a name that leads to nothing.

import (
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	sealabservice "tangled.org/olix0r.net/sealab/service"
)

const (
	// callName is the directory of a task's sockets in its realm directory,
	// and callsDir that of the sockets between the Linker and the tethers
	// below Config.SocketDir, which no task mounts: ID.sock, the control
	// socket that the tether of the task ID listens at, and ID, at which the
	// Linker takes it at its start.
	callName = "call"
	callsDir = "calls"
	// callsVersion is the version of the records of a control connection:
	// tether/src/wire.rs.
	callsVersion = 1
	// maxCallName is the most bytes of a name that has a socket, at the
	// relative path NAME.sock in the directory of the sockets. A record holds
	// more, and the tether ends the connection at a name that no record holds:
	// MAX_CALL_NAME of tether/src/wire.rs.
	maxCallName = maxSocketPath - len(".sock")
	// newSocket is the name under which the Linker makes a socket, before its
	// rename to the socket's own. No name's socket or directory is this one:
	// a part of a name starts with no dot.
	newSocket = ".new"
	// describeFirstLine bounds the read of a server's description.
	describeFirstLine = 2 * time.Second
)

// The kinds of the records of a control connection: those of the Linker, and
// then those of the tether.
const (
	recordVersion = 1
	recordName    = 2
	recordConn    = 3
	recordDone    = 4

	recordOpen  = 1
	recordHave  = 2
	recordStart = 3
)

// linkerPath is the path at which the Linker takes the tether of the task id
// at its start.
func (l *Linker) linkerPath(id string) string { return filepath.Join(l.controls, id) }

// controlPath is the path of the control socket of the task id.
func (l *Linker) controlPath(id string) string { return filepath.Join(l.controls, id+".sock") }

// makeCallDir makes the directory of the sockets of the task c. A task that
// is not the user of the Linker passes through it and lists nothing.
func (l *Linker) makeCallDir(c *child) error {
	dir := filepath.Join(c.dir, callName)
	if err := os.Mkdir(dir, realmDirMode); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return os.Chmod(dir, realmDirMode)
}

// taskCalls is the Linker's part in the calls of one task.
type taskCalls struct {
	l    *Linker
	c    *child
	ctx  context.Context
	stop context.CancelFunc
	done chan struct{}
	// ln takes the tether of a new task, once. It is nil for a task of the
	// records, whose tether the Linker connects to.
	ln *net.UnixListener

	// mu guards what follows, and each write of control.
	mu      sync.Mutex
	control *net.UnixConn
	// copies holds, by the tether's number, the Linker's copy of each
	// connection that it handed to a service.
	copies map[uint32]*handed
	// relays holds, by name, the listener of the connections that the Linker
	// serves itself.
	relays map[string]*pipeListener
	// servers holds the server of each of them.
	servers []*http.Server
	stopped bool
}

// handed is one connection that the Linker handed to a service.
type handed struct {
	fd      int
	release func()
	// span is the Linker's span of the connection, with no end, and nil for a
	// connection that a Linker before this one handed over.
	span *callSpan
}

// listenCalls makes the directory of the sockets of the new task c, and takes
// its tether once at linkerPath. The caller calls it before the Runner gets
// the start, and holds no lock.
func (l *Linker) listenCalls(c *child) error {
	if err := l.makeCallDir(c); err != nil {
		return err
	}
	path := l.linkerPath(c.id)
	os.Remove(path)
	ln, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: path, Net: "unixpacket"})
	if err != nil {
		return err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.serveTether(c, ln)
	return nil
}

// startCalls serves the calls of the task c of the records, until stopCalls:
// it connects once to the control socket of its tether. The caller holds l.mu.
func (l *Linker) startCalls(c *child) {
	if l.controls == "" || c.realm == nil || c.calls != nil {
		return
	}
	l.serveTether(c, nil)
}

// serveTether serves the calls of c, with the tether that it takes at ln, or
// that it connects to when ln is nil. The caller holds l.mu.
func (l *Linker) serveTether(c *child, ln *net.UnixListener) {
	ctx, stop := context.WithCancel(context.Background())
	t := &taskCalls{l: l, c: c, ctx: ctx, stop: stop, done: make(chan struct{}), ln: ln, copies: map[uint32]*handed{}, relays: map[string]*pipeListener{}}
	c.calls = t
	go t.run()
}

// stopCalls ends the Linker's part in the calls of a task. cut also ends each
// connection that the Linker handed to a service, which a Linker that stops
// does not: those go on, and the next Linker gets a copy of each.
func (t *taskCalls) stopCalls(cut bool) {
	t.stop()
	t.mu.Lock()
	t.stopped = true
	if t.ln != nil {
		t.ln.Close()
	}
	if t.control != nil {
		t.control.Close()
	}
	servers := t.servers
	for _, p := range t.relays {
		p.Close()
	}
	t.mu.Unlock()
	for _, s := range servers {
		s.Close()
	}
	<-t.done
	t.drop(cut)
}

// drop forgets each copy, after it cuts each connection when cut is set.
func (t *taskCalls) drop(cut bool) {
	t.mu.Lock()
	copies := t.copies
	t.copies = map[uint32]*handed{}
	t.mu.Unlock()
	for _, h := range copies {
		if cut {
			unix.Shutdown(h.fd, unix.SHUT_RDWR)
		}
		t.end(h, cut)
	}
}

// end releases one connection that is no longer in t.copies. stated states
// the end of the connection to the telemetry service.
func (t *taskCalls) end(h *handed, stated bool) {
	t.l.watcher.remove(h.fd)
	unix.Close(h.fd)
	h.release()
	if stated && h.span != nil {
		sp := *h.span
		sp.duration = time.Since(sp.began)
		sp.start = false
		t.l.spans.add(sp)
	}
}

// run serves the one connection of this Linker with the tether. A tether whose
// connection ends has no other from this Linker.
func (t *taskCalls) run() {
	defer close(t.done)
	control, err := t.connect()
	if err != nil {
		// A task of the records can be one with no tether that serves calls.
		if t.ctx.Err() == nil {
			t.l.log.Debug("no connection to a tether", slog.String("realm", t.c.id), slog.Any("error", err))
		}
		return
	}
	defer control.Close()
	if err := t.serve(control); err != nil && t.ctx.Err() == nil {
		t.l.log.Warn("the connection to a tether ended", slog.String("realm", t.c.id), slog.Any("error", err))
	}
}

// connect takes the tether of a new task at t.ln, or connects to the tether of
// a task of the records.
func (t *taskCalls) connect() (*net.UnixConn, error) {
	if t.ln != nil {
		// One connection for a socket: the close removes it.
		defer t.ln.Close()
		return t.ln.AcceptUnix()
	}
	conn, err := (&net.Dialer{}).DialContext(t.ctx, "unixpacket", t.l.controlPath(t.c.id))
	if err != nil {
		return nil, err
	}
	return conn.(*net.UnixConn), nil
}

// serve speaks with the tether on control until it ends.
func (t *taskCalls) serve(control *net.UnixConn) error {
	t.mu.Lock()
	if t.stopped {
		t.mu.Unlock()
		return nil
	}
	t.control = control
	t.mu.Unlock()
	version := binary.BigEndian.AppendUint32([]byte{recordVersion}, callsVersion)
	if err := t.send(version, -1); err != nil {
		return err
	}
	// The sockets go to a tether that asks for them, once.
	given := false
	buf := make([]byte, 512)
	oob := make([]byte, unix.CmsgSpace(4))
	for {
		n, oobn, _, _, err := control.ReadMsgUnix(buf, oob)
		if err != nil {
			return err
		}
		fd := -1
		if msgs, err := unix.ParseSocketControlMessage(oob[:oobn]); err == nil && len(msgs) == 1 {
			if fds, err := unix.ParseUnixRights(&msgs[0]); err == nil && len(fds) == 1 {
				fd = fds[0]
			}
		}
		if n == 1 && buf[0] == recordStart && fd < 0 && !given {
			given = true
			if err := t.give(); err != nil {
				return err
			}
			continue
		}
		if n < 5 {
			if fd >= 0 {
				unix.Close(fd)
			}
			return io.ErrUnexpectedEOF
		}
		id, name := binary.BigEndian.Uint32(buf[1:5]), string(buf[5:n])
		switch {
		case buf[0] == recordOpen && fd < 0:
			go t.open(id, name)
		case buf[0] == recordHave && fd >= 0:
			t.have(id, name, fd)
		default:
			if fd >= 0 {
				unix.Close(fd)
			}
			return errors.New("the tether sent a record that the Linker does not take")
		}
	}
}

// give makes the socket of each name that the task's realm holds, and hands the
// tether its listening end. A socket that was there under a name is replaced:
// the tether that asks holds none. A name with no socket is left out.
func (t *taskCalls) give() error {
	dir := filepath.Join(t.c.dir, callName)
	for _, name := range t.c.held.load().names {
		if len(name) > maxCallName {
			t.l.log.Warn("a name is too long for a socket of its own", slog.String("realm", t.c.id), slog.String("service", name))
			continue
		}
		fd, err := listenName(dir, name)
		if err != nil {
			t.l.log.Error("the socket of a name cannot be made", slog.String("realm", t.c.id), slog.String("service", name), slog.Any("error", err))
			continue
		}
		err = t.send(append([]byte{recordName}, name...), fd)
		unix.Close(fd)
		if err != nil {
			return err
		}
	}
	return t.send([]byte{recordDone}, -1)
}

// listenName makes the socket NAME.sock of name below dir, with a directory for
// each part above the last, and returns its listening end, which does not wait
// at an accept. A task that is not the user of the Linker connects to it. The
// socket has its name once it listens with the mode 0666. Each step is below
// the descriptor of its directory, so a long path of dir takes no byte of the
// socket's address.
func listenName(dir, name string) (int, error) {
	at, err := unix.Open(dir, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	defer func() { unix.Close(at) }()
	parts := strings.Split(name, "/")
	for _, part := range parts[:len(parts)-1] {
		if err := unix.Mkdirat(at, part, uint32(realmDirMode)); err != nil && !errors.Is(err, unix.EEXIST) {
			return -1, err
		}
		// The umask of the Linker does not decide the mode.
		if err := unix.Fchmodat(at, part, uint32(realmDirMode), 0); err != nil {
			return -1, err
		}
		next, err := unix.Openat(at, part, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return -1, err
		}
		unix.Close(at)
		at = next
	}
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		return -1, err
	}
	err = func() error {
		if err := unix.Unlinkat(at, newSocket, 0); err != nil && !errors.Is(err, unix.ENOENT) {
			return err
		}
		if err := unix.Bind(fd, &unix.SockaddrUnix{Name: fmt.Sprintf("/proc/self/fd/%d/%s", at, newSocket)}); err != nil {
			return err
		}
		if err := unix.Fchmodat(at, newSocket, 0o666, 0); err != nil {
			return err
		}
		if err := unix.Listen(fd, 64); err != nil {
			return err
		}
		return unix.Renameat(at, newSocket, at, parts[len(parts)-1]+".sock")
	}()
	if err != nil {
		unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

// send writes one record to the tether, with fd when it is not negative.
func (t *taskCalls) send(record []byte, fd int) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.control == nil {
		return net.ErrClosed
	}
	var oob []byte
	if fd >= 0 {
		oob = unix.UnixRights(fd)
	}
	_, _, err := t.control.WriteMsgUnix(record, oob, nil)
	return err
}

// server returns the server that the name leads to now, when it reads the
// first line, with the part of the path below the server.
func (t *taskCalls) server(name string) (*serverCall, []string, bool) {
	parts, ok := splitPath("/" + name)
	if !ok {
		return nil, nil, false
	}
	f := t.c.realm.find(parts)
	call, ok := f.h.(*serverCall)
	if f.kind != paths.Server || !ok || call.task == "" || !t.l.readsFirstLine(t.ctx, call, t.c.realm.path) {
		return nil, nil, false
	}
	return call, f.below, true
}

// readsFirstLine reports whether the description of the server of call says
// that it reads the first line. The answer of a task holds for its life.
func (l *Linker) readsFirstLine(ctx context.Context, call *serverCall, caller sealabservice.RealmPath) bool {
	key := call.task + " " + call.key.name
	if v, ok := l.firstLines.Load(key); ok {
		return v.(bool)
	}
	ctx, cancel := context.WithTimeout(ctx, describeFirstLine)
	defer cancel()
	client := &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return host.DialBelow(ctx, l.dir, call.task, serveName, call.key.name+".sock")
		},
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+upstreamHost+"/"+call.key.name, nil)
	if err != nil {
		return false
	}
	req.Header.Set(sealabservice.ScopeHeader, caller.From(call.realm).String())
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var d struct {
		FirstLine int `json:"first_line"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&d) != nil {
		return false
	}
	l.firstLines.Store(key, d.FirstLine == 1)
	return d.FirstLine == 1
}

// open hands the tether one connection for the task's connection id to name.
func (t *taskCalls) open(id uint32, name string) {
	if call, below, ok := t.server(name); ok && t.handToService(id, name, call, below) {
		return
	}
	if err := t.handToSelf(id, name); err != nil && t.ctx.Err() == nil {
		t.l.log.Warn("no connection for a task", slog.String("realm", t.c.id), slog.String("service", name), slog.Any("error", err))
	}
}

// handToService connects to the server, writes the first line, and hands the
// connection to the tether. It reports false when it did not, and the Linker
// then serves the connection itself, which gives the reason as an answer.
func (t *taskCalls) handToService(id uint32, name string, call *serverCall, below []string) bool {
	l, m := t.l, t.c.realm
	release, ok := l.takeServeCall(call.key, call.caller)
	if !ok {
		return false
	}
	conn, err := host.DialBelow(t.ctx, l.dir, call.task, serveName, call.key.name+".sock")
	if err != nil {
		release()
		return false
	}
	defer conn.Close()
	l.mu.Lock()
	var server sealabservice.RealmPath
	if s := l.realms[call.task]; s != nil {
		server = s.path
	}
	l.mu.Unlock()

	// The span of the connection is below the span of the task's life, in the
	// task's trace.
	trace := sealabservice.TraceParent{TraceID: sealabservice.NewTraceID(), SpanID: sealabservice.NewSpanID(), Flags: "01"}
	parent, by := "", sealabservice.TraceByLinker
	if m.traced {
		trace.TraceID, trace.Flags, parent, by = m.trace.TraceID, m.trace.Flags, m.trace.SpanID, m.traceBy
	}
	sp := &callSpan{
		path: m.path.String(), trace: trace, parent: parent, traceBy: by,
		service: name, server: server.String(), began: l.clock.Now(), start: true,
	}
	// The record of the begin is queued: no connection waits for the telemetry
	// service.
	l.spans.add(*sp)
	line := sealabservice.Connection{
		Caller: m.path.From(call.realm), Service: call.key.name, Below: strings.Join(below, "/"), Trace: trace,
	}.Line()
	if _, err := io.WriteString(conn, line); err != nil {
		release()
		return false
	}
	copied, err := dupConn(conn)
	if err != nil {
		release()
		return false
	}
	h := &handed{fd: copied, release: release, span: sp}
	if !t.keep(id, h) {
		unix.Close(copied)
		release()
		return false
	}
	if l.beforeHandOver != nil {
		l.beforeHandOver()
	}
	// The tether gets the descriptor of conn, which stays open until this
	// returns. The watcher can close copied at any time from keep on, and the
	// number can then name another file.
	var sendErr error
	err = withFD(conn, func(fd int) { sendErr = t.send(binary.BigEndian.AppendUint32([]byte{recordConn}, id), fd) })
	if cmp.Or(err, sendErr) != nil {
		// The tether did not get it: the Linker's copy is the last one.
		t.forget(id, h)
		return false
	}
	return true
}

// keep records the copy h of the connection id and watches for the service's
// end of it. It reports false when the task's calls have stopped.
func (t *taskCalls) keep(id uint32, h *handed) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stopped {
		return false
	}
	t.copies[id] = h
	if err := t.l.watcher.add(h.fd, func() { t.forget(id, h) }); err != nil {
		t.l.log.Error("a connection cannot be watched", slog.String("realm", t.c.id), slog.Any("error", err))
	}
	return true
}

// forget ends the count of the connection id, whose copy is h.
func (t *taskCalls) forget(id uint32, h *handed) {
	t.mu.Lock()
	ok := t.copies[id] == h
	if ok {
		delete(t.copies, id)
	}
	t.mu.Unlock()
	if ok {
		t.end(h, true)
	}
}

// have takes the copy of a connection that was open before this connection of
// the tether, and counts it. A Linker before this one stated its begin, so
// this one states no end of it.
func (t *taskCalls) have(id uint32, name string, fd int) {
	release := func() {}
	if call, _, ok := t.server(name); ok {
		if r, ok := t.l.takeServeCall(call.key, call.caller); ok {
			release = r
		}
	}
	h := &handed{fd: fd, release: release}
	if !t.keep(id, h) {
		unix.Close(fd)
		release()
	}
}

// handToSelf hands the tether one end of a pair, and serves the other as the
// task's one socket is served, with name before each path.
func (t *taskCalls) handToSelf(id uint32, name string) error {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fds[0])
	f := os.NewFile(uintptr(fds[1]), "relay")
	own, err := net.FileConn(f)
	f.Close()
	if err != nil {
		return err
	}
	p := t.relay(name)
	if p == nil || !p.give(own) {
		own.Close()
		return net.ErrClosed
	}
	return t.send(binary.BigEndian.AppendUint32([]byte{recordConn}, id), fds[0])
}

// relay returns the listener of the connections to name that the Linker serves
// itself, and nil when the task's calls have stopped.
func (t *taskCalls) relay(name string) *pipeListener {
	l := t.l
	l.mu.Lock()
	turns := l.turnsOfLocked(t.c)
	l.mu.Unlock()
	t.mu.Lock()
	defer t.mu.Unlock()
	if p := t.relays[name]; p != nil || t.stopped {
		return p
	}
	p := &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
	srv := NewServer(prefixed("/"+name, t.c.realm), l.log)
	t.relays[name] = p
	t.servers = append(t.servers, srv)
	ln := l.bound(t.c.id, turns)(p)
	go srv.Serve(ln)
	return p
}

// prefixed serves h with prefix before the path of each request.
func prefixed(prefix string, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		join := func(path string) string {
			if path == "/" {
				return prefix
			}
			return prefix + path
		}
		out := r.Clone(r.Context())
		out.URL.Path = join(r.URL.Path)
		if r.URL.RawPath != "" {
			out.URL.RawPath = join(r.URL.RawPath)
		}
		h.ServeHTTP(w, out)
	})
}

// pipeListener is a listener of connections that the Linker makes itself.
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (p *pipeListener) give(c net.Conn) bool {
	select {
	case p.conns <- c:
		return true
	case <-p.closed:
		return false
	}
}

func (p *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-p.conns:
		return c, nil
	case <-p.closed:
		return nil, net.ErrClosed
	}
}

func (p *pipeListener) Close() error {
	p.once.Do(func() { close(p.closed) })
	return nil
}

func (p *pipeListener) Addr() net.Addr { return &net.UnixAddr{Name: "relay", Net: "unix"} }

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

// dupConn returns a second descriptor of the socket of c.
func dupConn(c net.Conn) (int, error) {
	fd := -1
	var dupErr error
	if err := withFD(c, func(s int) {
		fd, dupErr = unix.FcntlInt(uintptr(s), unix.F_DUPFD_CLOEXEC, 0)
	}); err != nil {
		return -1, err
	}
	return fd, dupErr
}

// hangups waits for the far end of each watched socket to end. It asks for
// that alone, so a byte that arrives wakes nothing.
type hangups struct {
	epoll, wake int
	done        chan struct{}

	mu   sync.Mutex
	then map[int]func()
}

func newHangups() (*hangups, error) {
	epoll, err := unix.EpollCreate1(unix.EPOLL_CLOEXEC)
	if err != nil {
		return nil, err
	}
	wake, err := unix.Eventfd(0, unix.EFD_CLOEXEC)
	if err == nil {
		err = unix.EpollCtl(epoll, unix.EPOLL_CTL_ADD, wake, &unix.EpollEvent{Events: unix.EPOLLIN, Fd: int32(wake)})
	}
	if err != nil {
		unix.Close(epoll)
		return nil, err
	}
	h := &hangups{epoll: epoll, wake: wake, done: make(chan struct{}), then: map[int]func(){}}
	go h.run()
	return h, nil
}

// add calls then, once, when the far end of fd ends.
func (h *hangups) add(fd int, then func()) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.then[fd] = then
	return unix.EpollCtl(h.epoll, unix.EPOLL_CTL_ADD, fd, &unix.EpollEvent{Events: unix.EPOLLRDHUP | unix.EPOLLONESHOT, Fd: int32(fd)})
}

func (h *hangups) remove(fd int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.then[fd]; ok {
		delete(h.then, fd)
		unix.EpollCtl(h.epoll, unix.EPOLL_CTL_DEL, fd, nil)
	}
}

func (h *hangups) run() {
	defer close(h.done)
	events := make([]unix.EpollEvent, 32)
	for {
		n, err := unix.EpollWait(h.epoll, events, -1)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return
		}
		for _, e := range events[:n] {
			if int(e.Fd) == h.wake {
				return
			}
			h.mu.Lock()
			then := h.then[int(e.Fd)]
			h.mu.Unlock()
			if then != nil {
				then()
			}
		}
	}
}

func (h *hangups) close() {
	unix.Write(h.wake, []byte{1, 0, 0, 0, 0, 0, 0, 0})
	<-h.done
	unix.Close(h.epoll)
	unix.Close(h.wake)
}

// connectionAttrs are the attributes of the Linker's record and span of a
// connection.
func connectionAttrs(sp callSpan) []any {
	return []any{strAttr("sealab.service", sp.service), strAttr(otlp.ServerPathAttr, sp.server)}
}
