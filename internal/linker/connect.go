package linker

// The ask of sealab.olix0r.net/connect/v1 on a realm's socket:
// docs/reference/connect.md. A client asks for a name, the Linker resolves it
// by the realm's binds, and then either hands the client's connection to the
// server by a delivery, or serves a name below /sys on it.

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

const (
	connectProtocol   = "sealab-connect/1"
	wireHeader        = "Sealab-Wire"
	callerLabelHeader = "Sealab-Caller-Label"
	// The bounds of an ask: the path, the label, the whole head and the
	// rest that goes to a server.
	maxAskPath     = 1024
	maxCallerLabel = 1024
	maxAskHead     = 8 << 10
	maxRest        = 1024
	// The name and the rest of the CONNECT of a task's connection.
	taskName = "task"
	runRest  = "/Run"
)

// switchedKey marks, in the context of a call, a call on a connection that
// the Linker switched and serves itself. Its value is the callTrace of the ask.
type switchedKey struct{}

// asksConnect reports whether a request asks for a connection. Every other
// upgrade is refused: see asksUpgrade.
func asksConnect(h http.Header) bool {
	return slices.Contains(h.Values("Upgrade"), connectProtocol)
}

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
	// name of the host that it reaches, and server the realm path of the
	// server.
	service, host, server string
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
			connect: &connectSpan{id: hex.EncodeToString(c.msg.id[:]), server: c.server, label: c.label},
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

// destination is where a name that was asked leads: the Linker itself, for a
// name below /sys, or a server, which takes a delivery.
type destination struct {
	system bool
	// name is the name as the server serves it, rest what follows it, and
	// realm the path of the server's realm.
	name, rest string
	realm      service.RealmPath
	dial       func(context.Context) (net.Conn, error)
}

// destinationOf returns the handler that find gave for a server as the destination of
// a delivery. target is the name of the host, and below the parts below the
// name.
func (l *Linker) destinationOf(h http.Handler, target string, below []string) (destination, error) {
	var d destination
	if len(below) > 0 {
		d.rest = "/" + strings.Join(below, "/")
	}
	call, ok := h.(*serverCall)
	switch {
	case ok && call.task == "":
		return d, service.Errorf(service.Unavailable, "%s", goneServer)
	case ok:
		d.name, d.realm = call.key.name, call.realm
		d.dial = func(ctx context.Context) (net.Conn, error) {
			return host.DialPacketBelow(ctx, l.dir, call.task, serveName, call.key.name+".sock")
		}
	default:
		d.name, d.realm = target, service.RootPath()
		d.dial = func(ctx context.Context) (net.Conn, error) { return l.host.Delivery(ctx, target) }
	}
	return d, nil
}

// resolve resolves the parts of the path of an ask by the realm's binds, as
// find does for a call, and notes in c what the path reaches.
func (m *Realm) resolve(c *connection, parts []string) (destination, error) {
	// A name of today is read as its path: see ServeHTTP.
	if key := todayKey(parts[0]); key != parts[0] && !m.held.has(parts[0]) {
		parts = todayParts(key, parts[1:])
	}
	l := m.t.(*realmTable).l
	f := m.find(parts)
	if f.kind != paths.Server {
		if s, ok := m.lister(); ok && s.list(strings.Join(parts, "/")).set {
			return destination{}, service.Errorf(service.NotFound, "the path is a set, and no service")
		}
	}
	switch {
	case f.kind == paths.NotFound:
		return destination{}, service.Errorf(service.NotFound, "%s", m.notFound("/"+strings.Join(parts, "/")))
	case f.h == nil || f.kind != paths.Server:
		// used stops at the first part when the name leads to nothing, and the
		// binds that name the parts reach to bound.
		c.service = strings.Join(parts[:max(f.bound, f.used)], "/")
		return destination{}, service.Errorf(service.Unavailable, "%s", f.message)
	}
	c.service, c.host = strings.Join(parts[:f.used], "/"), f.host
	if systemName(f.target) {
		// The Linker serves no path below a name of the system's but the Run of
		// TaskService.
		rest := strings.Join(f.below, "/")
		if rest != "" && (f.target != TaskService || "/"+rest != runRest) {
			return destination{}, service.Errorf(service.NotFound, "%s", m.notFound("/"+strings.Join(parts, "/")))
		}
		c.server = service.RootPath().String()
		return destination{system: true, name: f.target, rest: rest}, nil
	}
	d, err := l.destinationOf(f.h, f.target, f.below)
	if err != nil {
		return d, err
	}
	if len(d.rest) > maxRest {
		return d, service.Errorf(service.InvalidArgument, "the rest of the name has at most %d bytes", maxRest)
	}
	c.server = d.realm.String()
	return d, nil
}

// serveAsk answers one ask. It takes the connection of the request first, so
// that every answer is its own, and reads nothing from it after the head but
// the start object of a task.
func (m *Realm) serveAsk(w http.ResponseWriter, r *http.Request) {
	c := &connection{m: m, began: time.Now(), trace: m.traceOf(r)}
	c.msg = newConnect(c.trace.next.String(), "", "", "", "", nil)
	parts, err := checkAsk(r)
	if err == nil {
		c.label = r.Header.Get(callerLabelHeader)
	}
	conn, brw, hijackErr := http.NewResponseController(w).Hijack()
	if hijackErr != nil {
		c.answered(http.StatusBadRequest)
		service.WriteError(w, service.Errorf(service.InvalidArgument, "an ask is a request of HTTP/1.1"))
		return
	}
	early, peekErr := brw.Reader.Peek(brw.Reader.Buffered())
	if err == nil && peekErr != nil {
		err = peekErr
	}
	var d destination
	if err == nil {
		d, err = m.resolve(c, parts)
	}
	switch {
	case err != nil:
		c.refuse(conn, err)
	case d.system && d.name == TaskService && d.rest == strings.TrimPrefix(runRest, "/"):
		m.connectRun(c, conn, early)
	case d.system:
		m.serveSwitched(c, conn, early, "/"+strings.Join(parts, "/"))
	default:
		m.connectServer(c, conn, early, d)
	}
}

// refuse writes the refusal err on conn, and closes it. It reads what the
// client still sends for refuseTimeout, so that the client reads the answer
// and then the end, and not a reset.
func (c *connection) refuse(conn net.Conn, err error) {
	status, body := service.EncodeError(err)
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

// connectServer delivers conn to the server d, and closes the Linker's copy.
func (m *Realm) connectServer(c *connection, conn net.Conn, early []byte, d destination) {
	l := m.t.(*realmTable).l
	c.msg.caller, c.msg.name, c.msg.rest = m.path.From(d.realm).String(), d.name, d.rest
	c.msg.label, c.msg.early = c.label, early
	server, done, err := dialDelivery(l.cascadeCtx, l.deliverWait, d.dial)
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
	l := m.t.(*realmTable).l
	br := bufio.NewReader(io.MultiReader(bytes.NewReader(early), conn))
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
	addr   net.Addr
}

func (o *oneConn) Accept() (net.Conn, error) {
	select {
	case c := <-o.conn:
		return c, nil
	case <-o.closed:
		return nil, net.ErrClosed
	}
}

func (o *oneConn) Close() error {
	select {
	case <-o.closed:
	default:
		close(o.closed)
	}
	return nil
}

func (o *oneConn) Addr() net.Addr { return o.addr }

// serveSwitched serves the name below /sys that the ask at askPath named on
// its connection. A path there names an endpoint alone, so each call is the
// call of askPath with that path below it, by every rule of a call of the
// realm. The connection keeps its place in the socket's bound, and ends with
// the socket and with the Linker.
func (m *Realm) serveSwitched(c *connection, conn net.Conn, early []byte, askPath string) {
	l := m.t.(*realmTable).l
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
	s.l.hold(s)
	srv := NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.Clone(context.WithValue(r.Context(), switchedKey{}, c.trace))
		under := func(path string) string {
			if path == "/" {
				return askPath
			}
			return askPath + path
		}
		if r.URL.RawPath != "" {
			r.URL.RawPath = under(r.URL.RawPath)
		}
		r.URL.Path = under(r.URL.Path)
		m.ServeHTTP(w, r)
	}), m.log)
	ln := &oneConn{conn: make(chan net.Conn, 1), closed: make(chan struct{}), addr: s.LocalAddr()}
	ln.conn <- s
	srv.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed || state == http.StateHijacked {
			ln.Close()
		}
	}
	stop := context.AfterFunc(l.cascadeCtx, func() { s.Close() })
	go func() {
		defer stop()
		srv.Serve(ln)
	}()
}
