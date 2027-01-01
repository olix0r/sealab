package linker

// The ask of sealab.olix0r.net/connect/v1 on a realm's socket:
// docs/reference/connect.md. A client asks for a name, the Linker resolves it
// by the realm's binds, and then either hands the client's connection to the
// server by a delivery, or serves a name of its own on it.

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/service"
)

const (
	connectProtocol   = "sealab-connect/1"
	wireHeader        = "Sealab-Wire"
	callerLabelHeader = "Sealab-Caller-Label"
	// The bounds of an ask: the path, the label, the whole head and the
	// rest that goes to a server.
	maxAskPath     = otlp.MaxConnectionPath
	maxCallerLabel = 1024
	maxAskHead     = 8 << 10
	maxRest        = 1024
	// The name and the rest of the CONNECT of a task's connection.
	taskName = "task"
	runRest  = "/Run"
)

// connection is one ask that the Linker gates, from the ask to its answer,
// which it records once.
type connection struct {
	m     *Realm
	began time.Time
	trace callTrace
	label string
	// msg is the CONNECT of the delivery, when one is made. Its id is the
	// id of the connection.
	msg connectMsg
	// service is the path by which the realm holds what was asked, host the
	// name of the root that it reaches, and server the path of the server.
	service, host, server string
	// asked is the path of the ask as the client wrote it, and reason the
	// message of the refusal.
	asked, reason string
	// starting says that a refusal is of the start object of a task.
	starting bool
}

// startRefused is the reason in the span of a start object that is refused
// with invalid_argument. The message of the refusal can quote the object,
// whose arguments and variables can hold a secret, so it goes to the caller
// alone.
const startRefused = "the start object is refused"

// askedPath returns what the span records of the request target: no text of a
// query, which can hold a key, and of an absolute URL no scheme, login or
// host. The "?" stays and shows the mistake.
func askedPath(target string) string {
	path, _, query := strings.Cut(target, "?")
	if !strings.HasPrefix(path, "/") {
		if _, rest, ok := strings.Cut(path, "://"); ok {
			path = rest
		}
		_, below, found := strings.Cut(path, "/")
		path = ""
		if found {
			path = "/" + below
		}
	}
	if query {
		path += "?"
	}
	return path
}

// answered records the answer of status in the log and in a span.
func (c *connection) answered(status int) {
	m := c.m
	attrs := []slog.Attr{
		slog.String("realm", m.name), slog.String("service", c.service), slog.Int("status", status),
		slog.String("trace_id", c.trace.next.TraceID), slog.String("span_id", c.trace.next.SpanID),
	}
	if c.host != "" {
		attrs = append(attrs, slog.String("host_service", c.host))
	}
	m.log.LogAttrs(context.Background(), slog.LevelInfo, "connection", attrs...)
	if m.spans.connections() {
		m.spans.add(callSpan{
			path: m.path.String(), trace: c.trace.next, parent: c.trace.parent, traceBy: c.trace.by,
			service: c.service, target: c.host, status: status,
			began: c.began, duration: time.Since(c.began),
			connect: &connectSpan{id: hex.EncodeToString(c.msg.id[:]), server: c.server, label: c.label, asked: c.asked, reason: c.reason},
		})
	}
}

// checkAsk returns the parts of the path of an ask, or the refusal of a
// request that breaks a rule of the ask.
func checkAsk(r *http.Request) ([]string, error) {
	invalid := func(format string, args ...any) ([]string, error) {
		return nil, service.Errorf(service.InvalidArgument, format, args...)
	}
	switch {
	case !slices.Contains(r.Header.Values("Upgrade"), connectProtocol):
		// A client that calls a path of the socket gets this.
		return invalid("the request is no ask: a client asks for the path of a service with GET and the headers Connection: Upgrade and Upgrade: %s, and then calls the service on that connection; %s says what the realm holds", connectProtocol, "/"+ServicePath)
	case r.ProtoMajor != 1 || r.ProtoMinor != 1:
		return invalid("an ask is a request of HTTP/1.1")
	case r.Method != http.MethodGet:
		return invalid("an ask is a GET")
	case r.ContentLength != 0 || len(r.TransferEncoding) > 0:
		return invalid("an ask has no body")
	case len(r.Header.Values("Upgrade")) != 1:
		return invalid("an ask has one header Upgrade, with %s", connectProtocol)
	case !slices.ContainsFunc(r.Header.Values("Connection"), func(v string) bool {
		return slices.ContainsFunc(strings.Split(v, ","), func(token string) bool {
			return strings.EqualFold(strings.TrimSpace(token), "upgrade")
		})
	}):
		return invalid("an ask has the header Connection: Upgrade")
	case len(r.RequestURI) > maxAskPath:
		return invalid("the path of an ask has at most %d bytes", maxAskPath)
	case strings.ContainsAny(r.RequestURI, "?%"):
		return invalid("the path of an ask has no query and no %%")
	}
	// The server removed Host from the headers. Each line is a name, ": ",
	// a value and the end of the line.
	head := len(r.Method) + len(r.RequestURI) + len(r.Proto) + 4 + len("Host: \r\n") + len(r.Host) + 2
	for name, values := range r.Header {
		for _, v := range values {
			head += len(name) + len(v) + 4
		}
	}
	if head > maxAskHead {
		return invalid("the head of an ask has at most %d bytes", maxAskHead)
	}
	if labels := r.Header.Values(callerLabelHeader); len(labels) > 1 || len(labels) == 1 && (len(labels[0]) > maxCallerLabel || strings.ContainsFunc(labels[0], func(c rune) bool { return c < ' ' || c > '~' })) {
		return invalid("%s is one value of printable ASCII of at most %d bytes", callerLabelHeader, maxCallerLabel)
	}
	parts, ok := splitPath(r.RequestURI)
	if !ok {
		return invalid("the path of an ask is a name and then parts after \"/\", none empty, \".\" or \"..\"")
	}
	return parts, nil
}

// resolve resolves the parts of the path of an ask by the realm's binds, and
// notes in c what the path reaches. It returns the server and the rest of the
// path below it, with its first "/" when it is not empty.
func (m *Realm) resolve(c *connection, parts []string) (to *destination, rest string, err error) {
	asked := "/" + strings.Join(parts, "/")
	parts = m.readParts(parts)
	f := m.find(parts)
	if f.kind != paths.Server && m.lister().list(strings.Join(parts, "/")).set {
		return nil, "", service.Errorf(service.NotFound, "the path is a set, and no service")
	}
	switch {
	case f.kind == paths.NotFound:
		return nil, "", service.Errorf(service.NotFound, "%s", m.notFound(asked))
	case f.to == nil || f.kind != paths.Server:
		// used stops at the first part when the name leads to nothing, and the
		// binds that name the parts reach to bound.
		c.service, c.host = strings.Join(parts[:max(f.bound, f.used)], "/"), f.host
		return nil, "", service.Errorf(service.Unavailable, "%s", f.message)
	}
	c.service, c.host = strings.Join(parts[:f.used], "/"), f.host
	if f.to.dial == nil && !f.to.system {
		return nil, "", service.Errorf(service.Unavailable, "%s", goneServer)
	}
	c.server = f.to.path.String()
	if len(f.below) > 0 {
		rest = "/" + strings.Join(f.below, "/")
	}
	switch {
	// The Linker serves no path below a name of its own but the Run of
	// TaskService.
	case f.to.system && rest != "" && (f.host != TaskPath || rest != runRest):
		return nil, "", service.Errorf(service.NotFound, "%s", m.notFound(asked))
	case len(rest) > maxRest:
		return nil, "", service.Errorf(service.InvalidArgument, "the rest of the name has at most %d bytes", maxRest)
	}
	return f.to, rest, nil
}

// serveAsk answers one ask. It takes the connection of the request first, so
// that every answer is its own, and reads nothing from it after the head but
// the start object of a task.
func (m *Realm) serveAsk(w http.ResponseWriter, r *http.Request) {
	c := &connection{m: m, began: time.Now(), trace: m.traceOf(r.Header, nil), msg: newConnect(), asked: askedPath(r.RequestURI)}
	c.msg.trace = c.trace.next.String()
	parts, err := checkAsk(r)
	if err == nil {
		c.label = r.Header.Get(callerLabelHeader)
	}
	conn, brw, hijackErr := http.NewResponseController(w).Hijack()
	if hijackErr != nil {
		refusal := service.Errorf(service.InvalidArgument, "an ask is a request of HTTP/1.1")
		status, _ := c.encode(refusal)
		c.answered(status)
		service.WriteError(w, refusal)
		return
	}
	early, peekErr := brw.Reader.Peek(brw.Reader.Buffered())
	if err == nil && peekErr != nil {
		err = peekErr
	}
	var to *destination
	var rest string
	if err == nil {
		to, rest, err = m.resolve(c, parts)
	}
	switch {
	case err != nil:
		c.refuse(conn, err)
	case to.system && rest == runRest:
		m.connectRun(c, conn, early)
	case to.system:
		m.serveSwitched(r.Context(), c, conn, early, m.readParts(parts))
	default:
		m.connectServer(c, conn, early, to, rest)
	}
}

// encode returns the answer of the refusal err, and notes its message as the
// reason: the text that the caller gets, and no other, or startRefused.
func (c *connection) encode(err error) (status int, body []byte) {
	status, body = service.EncodeError(err)
	var e service.Error
	if json.Unmarshal(body, &e) == nil {
		c.reason = e.Message
		if c.starting && e.Code == service.InvalidArgument {
			c.reason = startRefused
		}
	}
	return status, body
}

// refuse writes the refusal err on conn, and closes it. It reads what the
// client still sends for refuseTimeout, so that the client reads the answer
// and then the end, and not a reset.
func (c *connection) refuse(conn net.Conn, err error) {
	status, body := c.encode(err)
	c.answered(status)
	conn.SetDeadline(time.Now().Add(refuseTimeout))
	fmt.Fprintf(conn, "HTTP/1.1 %d %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s\n", status, http.StatusText(status), len(body)+1, body)
	if cw, ok := passConn(conn).(interface{ CloseWrite() error }); ok {
		cw.CloseWrite()
		io.Copy(io.Discard, conn)
	}
	conn.Close()
}

// sharedConn is a client's connection after CONNECT. The server holds the same
// open file description, so it can clear O_NONBLOCK at any time, and a Read or
// a Write of net.Conn then waits in a system call with no bound. Each call here
// states MSG_DONTWAIT and waits in Go's poller, so the deadlines hold.
type sharedConn struct {
	net.Conn
	raw syscall.RawConn
}

// share returns conn as a sharedConn.
func share(conn net.Conn) net.Conn {
	u, ok := passConn(conn).(syscall.Conn)
	if !ok {
		return conn
	}
	raw, err := u.SyscallConn()
	if err != nil {
		return conn
	}
	return &sharedConn{conn, raw}
}

func (c *sharedConn) Read(p []byte) (n int, err error) {
	waitErr := c.raw.Read(func(fd uintptr) bool {
		n, _, err = unix.Recvfrom(int(fd), p, unix.MSG_DONTWAIT)
		return err != unix.EAGAIN
	})
	switch {
	case cmp.Or(waitErr, err) != nil:
		return 0, cmp.Or(waitErr, err)
	case n == 0 && len(p) > 0:
		return 0, io.EOF
	}
	return n, nil
}

func (c *sharedConn) Write(p []byte) (n int, err error) {
	waitErr := c.raw.Write(func(fd uintptr) bool {
		for n < len(p) {
			var sent int
			sent, err = unix.SendmsgN(int(fd), p[n:], nil, nil, unix.MSG_DONTWAIT|unix.MSG_NOSIGNAL)
			if err != nil {
				return err != unix.EAGAIN
			}
			n += sent
		}
		return true
	})
	return n, cmp.Or(waitErr, err)
}

// CloseWrite ends what the Linker sends.
func (c *sharedConn) CloseWrite() error {
	var err error
	return cmp.Or(c.raw.Control(func(fd uintptr) { err = unix.Shutdown(int(fd), unix.SHUT_WR) }), err)
}

// switchTo writes the 101 on conn.
func (c *connection) switchTo(conn net.Conn, wire, task string) error {
	head := "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + connectProtocol + "\r\n" + wireHeader + ": " + wire + "\r\n"
	if task != "" {
		head += TaskHeader + ": " + task + "\r\n"
	}
	conn.SetWriteDeadline(time.Now().Add(handWait))
	_, err := io.WriteString(conn, head+"\r\n")
	conn.SetWriteDeadline(time.Time{})
	c.answered(http.StatusSwitchingProtocols)
	return err
}

// connectServer delivers conn to the server to, with the rest of the path, and
// closes the Linker's copy.
func (m *Realm) connectServer(c *connection, conn net.Conn, early []byte, to *destination, rest string) {
	l := m.t.l
	c.msg.caller, c.msg.name, c.msg.rest = m.path.From(to.realm).String(), to.name, rest
	c.msg.label, c.msg.early = c.label, early
	server, done, err := dialDelivery(l.cascadeCtx, l.deliverWait, to.dial)
	if err != nil {
		c.refuse(conn, err)
		return
	}
	defer done()
	a, err := deliver(server, c.msg, passConn(conn))
	conn = share(conn)
	if err != nil {
		c.refuse(conn, err)
		return
	}
	defer conn.Close()
	// A client that is gone gets no 101, and the delivery ends with no
	// SWITCHED, so the server closes the connection.
	if c.switchTo(conn, a.wire, a.task) == nil {
		switched(server)
	}
}

// connectRun answers the ask of /sys/task/Run: it reads the start object,
// starts the task, and delivers the connection to the task's sealab-tether at
// the socket that the Runner bound. A start takes as long as it takes. A
// client that leaves is the tether's to see: it gets the connection, at its
// end.
func (m *Realm) connectRun(c *connection, conn net.Conn, early []byte) {
	l := m.t.l
	br := bufio.NewReader(io.MultiReader(bytes.NewReader(early), conn))
	c.starting = true
	in, err := readStart(br)
	if err == nil && l.isRestoring() {
		err = errStopping
	}
	if err != nil {
		c.refuse(conn, err)
		return
	}
	// The start has no bound, and nothing moves on the connection until it
	// ends.
	if s, ok := conn.(*stillConn); ok {
		s.timer.Stop()
	}
	ctx := context.WithValue(context.WithValue(l.cascadeCtx, traceKey{}, c.trace.next), traceByKey{}, c.trace.by)
	task, err := l.runWith(ctx, m.child, in, func(ctx context.Context, scope service.RealmPath, start runner.StartInput) error {
		start.Listen = true
		return l.runner.Start(ctx, scope, start)
	})
	if err != nil {
		c.refuse(conn, err)
		return
	}
	c.starting = false
	l.mu.Lock()
	scope := scopeOf(m.child, task)
	l.mu.Unlock()
	c.server = task.path.String()
	// fail ends the task, which has no one to give its streams to.
	fail := func(err error) {
		l.stopChild(context.WithoutCancel(ctx), task, scope, "its caller got no connection")
		c.refuse(conn, err)
	}
	c.msg.caller, c.msg.name, c.msg.rest = m.path.From(task.parent.realmPath()).String(), taskName, runRest
	c.msg.label = c.label
	c.msg.early, _ = br.Peek(br.Buffered())
	tether, done, err := dialDelivery(l.cascadeCtx, 0, func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unixpacket", filepath.Join(task.dir, runner.TaskSocket))
	})
	if err != nil {
		fail(err)
		return
	}
	defer done()
	a, err := deliver(tether, c.msg, passConn(conn))
	conn = share(conn)
	if err == nil && (a.wire != wireFrames || a.task != task.id) {
		err = errBrokenReply
	}
	if err != nil {
		fail(err)
		return
	}
	defer conn.Close()
	if c.switchTo(conn, a.wire, a.task) != nil {
		l.stopChild(context.WithoutCancel(ctx), task, scope, "its caller went")
		return
	}
	switched(tether)
}

// readStart reads the start object of a task from br: one line of JSON that a
// newline ends, of at most maxRunBody bytes.
func readStart(br *bufio.Reader) (runInput, error) {
	var line []byte
	for {
		b, err := br.ReadByte()
		switch {
		case err != nil:
			return runInput{}, service.Errorf(service.InvalidArgument, "the start object is one line that a newline ends")
		case b == '\n':
			return parseStart(line)
		case len(line) == maxRunBody:
			return runInput{}, service.Errorf(service.InvalidArgument, "the start object has at most %d bytes", maxRunBody)
		}
		line = append(line, b)
	}
}

// oneConn is the listener of the server of one switched connection.
type oneConn struct {
	conn   chan net.Conn
	closed chan struct{}
	once   sync.Once
	addr   net.Addr
}

func newOneConn(c net.Conn, addr net.Addr) *oneConn {
	o := &oneConn{conn: make(chan net.Conn, 1), closed: make(chan struct{}), addr: addr}
	o.conn <- c
	return o
}

func (o *oneConn) Accept() (net.Conn, error) {
	select {
	case c := <-o.conn:
		return c, nil
	case <-o.closed:
		return nil, net.ErrClosed
	}
}

// Close can run at once in the end of the connection and in the stop of the
// server.
func (o *oneConn) Close() error {
	o.once.Do(func() { close(o.closed) })
	return nil
}

func (o *oneConn) Addr() net.Addr { return o.addr }

// serveSwitched serves the name of the Linker's own that the ask of the path
// asked named on its connection: see serveCall. The connection keeps its place in the
// socket's bound, and ends with the socket and with the Linker. ctx is the context
// of the ask, whose values each call has: a call learns of the stop of the socket
// by service.Stopping.
func (m *Realm) serveSwitched(ctx context.Context, c *connection, conn net.Conn, early []byte, asked []string) {
	s, ok := conn.(*stillConn)
	if !ok {
		c.refuse(conn, service.Errorf(service.Internal, "the socket takes no ask"))
		return
	}
	s.early = bytes.Clone(early)
	if err := c.switchTo(s, wireH2C, ""); err != nil {
		s.Close()
		return
	}
	srv := NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.serveCall(w, r, asked, c.trace)
	}), m.log)
	ctx = context.WithoutCancel(ctx)
	srv.BaseContext = func(net.Listener) context.Context { return ctx }
	ln := newOneConn(s, s.LocalAddr())
	srv.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed || state == http.StateHijacked {
			ln.Close()
		}
	}
	stop := context.AfterFunc(m.t.l.cascadeCtx, func() { s.Close() })
	s.l.hold(s, srv)
	go func() {
		defer stop()
		srv.Serve(ln)
	}()
}
