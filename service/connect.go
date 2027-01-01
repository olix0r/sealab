package service

// The server's side of sealab.olix0r.net/connect/v1: docs/reference/connect.md,
// "The server's side". The Linker connects to the server's SOCK_SEQPACKET
// socket once for each client connection, and hands the client's connection
// over it. The client then speaks HTTP to the server on that connection, and no
// Linker reads it.

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"tangled.org/olix0r.net/sealab/internal/hop"
)

// The messages of a delivery, by their first byte.
const (
	msgConnect  = 1
	msgAccept   = 2
	msgRefuse   = 3
	msgSwitched = 4
)

// wireH2C is the value of ACCEPT for a connection that carries HTTP/2 by prior
// knowledge and HTTP/1.1.
const wireH2C = 1

// The length of a CONNECT before its strings, and its greatest length.
const (
	connectHead = 73
	maxConnect  = 11454
)

// deliveryTimeout bounds a delivery, from its accept to SWITCHED. The Linker
// waits this long for the answer to CONNECT.
var deliveryTimeout = 30 * time.Second

// refusedWait bounds how long the server keeps a connection that it refused,
// for the Linker to end the delivery. It is the time that the Linker takes at
// most for its answer.
const refusedWait = 2 * time.Second

// maxConns bounds the connections of the callers of one server, with the
// deliveries that are not yet connections: each holds a descriptor. It bounds
// those of the caller / apart, in places of their own, so that callers that
// take every place do not shut the root out. A refused connection that the
// server still keeps has none of these places.
var maxConns int64 = 1024

// maxSpeakerConns bounds in the same way the connections on which the Linker sends
// its own export. They have places of their own, so that callers that take every
// place of maxConns do not shut the Linker out.
const maxSpeakerConns = 16

// realmSocket is where a server finds the /telemetry/write of its realm.
var realmSocket = RealmSocket

// Connection is what the Linker states of a client's connection, in CONNECT.
type Connection struct {
	// ID is the Linker's id of the connection.
	ID [16]byte
	// Trace is the trace of the connection, and the Linker's span of it.
	Trace TraceParent
	// Speaker says that the Linker sends its own export, and Caller is the
	// path that the export is about.
	Speaker bool
	// Caller is the realm path of the caller, as Scope gives it to a call.
	Caller RealmPath
	// Name is the name as the server serves it, and Rest what follows it.
	Name, Rest string
	// Label is what a bridge says of the caller. No server decides a right by
	// it.
	Label string
}

type connectionKey struct{}

// ConnectionOf returns the connection that the call of ctx came on, and false
// for a call that came on no delivered connection.
func ConnectionOf(ctx context.Context) (Connection, bool) {
	c, ok := ctx.Value(connectionKey{}).(Connection)
	return c, ok
}

// parseConnect reads a CONNECT, and checks each bound before it uses a field.
// early is what the Linker read of the client's stream.
func parseConnect(b []byte) (c Connection, early []byte, err error) {
	if len(b) > 0 && b[0] != msgConnect {
		return c, nil, fmt.Errorf("the type %d is not known", b[0])
	}
	if len(b) < connectHead {
		return c, nil, fmt.Errorf("CONNECT is cut at %d bytes", len(b))
	}
	copy(c.ID[:], b[1:17])
	trace, ok := ParseTraceParent([]string{string(b[17:72])})
	if !ok {
		return c, nil, errors.New("the trace of CONNECT is no traceparent")
	}
	c.Trace = trace
	if b[72] > 1 {
		return c, nil, fmt.Errorf("the speaker of CONNECT is %d", b[72])
	}
	c.Speaker = b[72] == 1
	b = b[connectHead:]
	var caller []byte
	for _, f := range []struct {
		name     string
		min, max int
		to       func([]byte)
	}{
		{"caller", 1, 1024, func(v []byte) { caller = v }},
		{"name", 1, 107, func(v []byte) { c.Name = string(v) }},
		{"rest", 0, 1024, func(v []byte) { c.Rest = string(v) }},
		{"label", 0, 1024, func(v []byte) { c.Label = string(v) }},
		{"early", 0, 8192, func(v []byte) { early = v }},
	} {
		if len(b) < 2 || len(b)-2 < int(binary.BigEndian.Uint16(b)) {
			return c, nil, fmt.Errorf("CONNECT is cut in %s", f.name)
		}
		n := int(binary.BigEndian.Uint16(b))
		if n < f.min || n > f.max {
			return c, nil, fmt.Errorf("the %s of CONNECT has %d bytes, want %d to %d", f.name, n, f.min, f.max)
		}
		f.to(b[2 : 2+n])
		b = b[2+n:]
	}
	if len(b) != 0 {
		return c, nil, fmt.Errorf("CONNECT has %d bytes after its last field", len(b))
	}
	if c.Caller, err = ParseRealmPath(string(caller)); err != nil {
		return c, nil, errors.New("the caller of CONNECT is no realm path")
	}
	if c.Rest != "" && c.Rest[0] != '/' {
		return c, nil, errors.New("the rest of CONNECT does not start with /")
	}
	return c, early, nil
}

// readConnect reads the first message of the delivery d and the client's
// connection that comes with it. On an error it has closed each descriptor that
// came.
func readConnect(d *net.UnixConn) (Connection, []byte, net.Conn, error) {
	// Room for more than one descriptor, so that a second one is seen.
	b, oob := make([]byte, maxConnect+1), make([]byte, syscall.CmsgSpace(4*4))
	n, oobn, flags, _, err := d.ReadMsgUnix(b, oob)
	var fds []int
	messages, parseErr := syscall.ParseSocketControlMessage(oob[:oobn])
	for _, m := range messages {
		got, err := syscall.ParseUnixRights(&m)
		if err == nil {
			fds = append(fds, got...)
		}
	}
	// Each descriptor that unixStream does not take closes here.
	defer func() {
		for _, fd := range fds {
			syscall.Close(fd)
		}
	}()
	switch {
	case err != nil:
		return Connection{}, nil, nil, fmt.Errorf("no CONNECT: %w", err)
	case parseErr != nil:
		return Connection{}, nil, nil, parseErr
	case flags&syscall.MSG_TRUNC != 0 || n > maxConnect:
		return Connection{}, nil, nil, fmt.Errorf("CONNECT has more than %d bytes", maxConnect)
	}
	c, early, err := parseConnect(b[:n])
	if err != nil {
		return c, nil, nil, err
	}
	if flags&syscall.MSG_CTRUNC != 0 || len(fds) != 1 {
		return c, nil, nil, fmt.Errorf("CONNECT has %d descriptors, want one", len(fds))
	}
	fd := fds[0]
	fds = nil
	client, err := unixStream(fd)
	return c, early, client, err
}

// unixStream returns the connection of fd, which must be a connected unix
// stream socket. It closes fd: the connection has a descriptor of its own.
func unixStream(fd int) (net.Conn, error) {
	f := os.NewFile(uintptr(fd), "client")
	defer f.Close()
	if _, err := syscall.Getpeername(fd); err != nil {
		return nil, fmt.Errorf("the descriptor of CONNECT is no connected socket: %w", err)
	}
	c, err := net.FileConn(f)
	if err != nil {
		return nil, fmt.Errorf("the descriptor of CONNECT is no connection: %w", err)
	}
	if u, ok := c.(*net.UnixConn); !ok || u.LocalAddr().Network() != "unix" {
		c.Close()
		return nil, errors.New("the descriptor of CONNECT is no unix stream socket")
	}
	return c, nil
}

// deliveries is the listener of a server of connect/v1: Accept gives each
// client's connection whose delivery ended with SWITCHED.
type deliveries struct {
	ln *net.UnixListener
	// names holds the places of each name that the server serves, so that the
	// callers of one name take none from another.
	names map[string]*places
	// serves says whether the server serves the path /NAME/REST.
	serves func(path string) bool
	log    *slog.Logger
	conns  chan net.Conn
	errs   chan error
	done   chan struct{}
	once   sync.Once

	mu      sync.Mutex
	pending map[*net.UnixConn]bool
	closed  bool
}

// places counts the connections of one name. live counts those of callers and
// their deliveries, roots those of the caller /, and speakers those of the
// Linker's own export.
type places struct{ live, roots, speakers atomic.Int64 }

func newDeliveries(ln *net.UnixListener, names []string, serves func(string) bool, log *slog.Logger) *deliveries {
	l := &deliveries{ln: ln, names: map[string]*places{}, serves: serves, log: log, conns: make(chan net.Conn), errs: make(chan error), done: make(chan struct{}), pending: map[*net.UnixConn]bool{}}
	for _, name := range names {
		l.names[name] = &places{}
	}
	go l.run()
	return l
}

// run takes each delivery in a goroutine of its own. It gives an error of the
// socket to Accept, whose caller says whether to go on.
func (l *deliveries) run() {
	for {
		d, err := l.ln.AcceptUnix()
		if err != nil {
			select {
			case l.errs <- err:
				continue
			case <-l.done:
				return
			}
		}
		go l.take(d)
	}
}

func (l *deliveries) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case err := <-l.errs:
		return nil, err
	case <-l.done:
		return nil, net.ErrClosed
	}
}

// Close closes the socket, and each delivery that waits, which voids it. The
// connections that Accept gave stay.
func (l *deliveries) Close() error {
	var err error
	l.once.Do(func() {
		close(l.done)
		err = l.ln.Close()
		l.mu.Lock()
		defer l.mu.Unlock()
		l.closed = true
		for d := range l.pending {
			d.Close()
		}
	})
	return err
}

func (l *deliveries) Addr() net.Addr { return l.ln.Addr() }

// take handles the delivery d, and gives its connection to Accept.
func (l *deliveries) take(d *net.UnixConn) {
	defer d.Close()
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.pending[d] = true
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		delete(l.pending, d)
		l.mu.Unlock()
	}()

	c, err := l.deliver(d)
	if err != nil {
		l.log.Warn("a delivery gave no connection", "socket", l.ln.Addr().String(), "error", err)
	}
	if c == nil {
		return
	}
	select {
	case l.conns <- c:
	case <-l.done:
		c.Close()
	}
}

// deliver takes the steps of a delivery up to SWITCHED. It returns no
// connection, and has closed the client's, for a delivery that it refuses or
// that is void. It closes a refused one only after the Linker ends the
// delivery, or after refusedWait: the Linker answers the client on its own
// descriptor of the connection, and under gVisor a close here shuts the
// connection down for the Linker too.
func (l *deliveries) deliver(d *net.UnixConn) (c *delivered, err error) {
	if err := d.SetDeadline(time.Now().Add(deliveryTimeout)); err != nil {
		return nil, err
	}
	record, early, client, err := readConnect(d)
	if err != nil {
		return nil, err
	}
	of, named := l.names[record.Name]
	if !named {
		of = &places{}
	}
	count, bound := &of.live, maxConns
	switch {
	case record.Speaker:
		count, bound = &of.speakers, maxSpeakerConns
	case record.Caller.IsRoot():
		count = &of.roots
	}
	over := count.Add(1) > bound
	release := sync.OnceFunc(func() { count.Add(-1) })
	defer func() {
		if c == nil {
			release()
		}
	}()
	var refusal *Error
	switch {
	case !named:
		refusal = &Error{NotFound, fmt.Sprintf("the server has no name %q", record.Name)}
	case record.Rest != "" && !l.serves("/"+record.Name+record.Rest):
		refusal = &Error{NotFound, "the server serves nothing at the rest of the ask"}
	case over:
		refusal = &Error{Unavailable, fmt.Sprintf("the server holds %d connections, the most that it takes", bound)}
	}
	if refusal != nil {
		// The connection gives up its place before the wait, so it takes
		// none from the next one.
		release()
		defer client.Close()
		b := []byte{msgRefuse}
		for _, s := range []string{refusal.Code, refusal.Message} {
			b = binary.BigEndian.AppendUint16(b, uint16(len(s)))
			b = append(b, s...)
		}
		if _, err := d.Write(b); err != nil {
			return nil, err
		}
		// The read ends with the delivery, or at the deadline.
		d.SetReadDeadline(time.Now().Add(refusedWait))
		d.Read(make([]byte, 1))
		return nil, refusal
	}
	// No task: the string is empty.
	if _, err := d.Write([]byte{msgAccept, wireH2C, 0, 0}); err != nil {
		client.Close()
		return nil, err
	}
	// One byte more than SWITCHED has, so that a longer message is seen.
	var b [2]byte
	if n, err := readSwitched(d, b[:]); err != nil || n != 1 || b[0] != msgSwitched {
		client.Close()
		if err != nil {
			return nil, fmt.Errorf("the delivery ended with no SWITCHED: %w", err)
		}
		return nil, fmt.Errorf("the type %d came in place of SWITCHED", b[0])
	}
	return &delivered{Conn: client, record: record, early: early, release: release}, nil
}

// readSwitched reads the record that follows ACCEPT. The Linker closes the
// delivery as soon as it has sent SWITCHED. Linux can then give a read that
// does not block the end of the delivery before it gives that record: the read
// finds no record, the send and the close come, and the read then sees the
// close. A second read finds each record that the peer sent before it closed.
func readSwitched(d io.Reader, b []byte) (int, error) {
	n, err := d.Read(b)
	if err == io.EOF {
		n, err = d.Read(b)
	}
	return n, err
}

// delivered is a client's connection, with what CONNECT stated of it. A read
// gives the bytes of early first.
type delivered struct {
	net.Conn
	record  Connection
	early   []byte
	release func()
}

func (c *delivered) Read(p []byte) (int, error) {
	if len(c.early) > 0 {
		n := copy(p, c.early)
		c.early = c.early[n:]
		return n, nil
	}
	return c.Conn.Read(p)
}

func (c *delivered) Close() error {
	c.release()
	return c.Conn.Close()
}

// CloseWrite ends the writes, as an HTTP server does before it closes a
// connection whose request it did not read whole.
func (c *delivered) CloseWrite() error { return c.Conn.(*net.UnixConn).CloseWrite() }

// serveDelivered makes srv serve the connections of deliveries: HTTP/2
// by prior knowledge and HTTP/1.1, where the path names the endpoint after the
// rest of CONNECT, except for GET / of a handler of Handler, and the caller is
// the one of CONNECT. With spans, each call sends one.
func serveDelivered(srv *http.Server, spans *spanSender) {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	srv.Protocols = protocols
	base := srv.ConnContext
	srv.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		if base != nil {
			ctx = base(ctx, c)
		}
		if d, ok := c.(*delivered); ok {
			ctx = context.WithValue(ctx, connectionKey{}, d.record)
		}
		return ctx
	}
	h := srv.Handler
	_, describes := h.(*handler)
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := ConnectionOf(r.Context())
		if !ok {
			WriteError(w, Errorf(Internal, "the service failed"))
			return
		}
		ctx := r.Context()
		if spans != nil {
			ctx = context.WithValue(ctx, spannedCallKey{}, spannedCall{sender: spans, service: c.Name, connection: c.Trace})
		}
		r = r.Clone(ctx)
		// Handler, below, learns the caller, the speaker and the trace from
		// these headers. What the client wrote in them goes first, so no
		// client of a realm states one.
		hop.RemoveOwn(r.Header)
		r.Header.Set(ScopeHeader, c.Caller.String())
		if c.Speaker {
			r.Header.Set(SpeakerHeader, SpeakerSystem)
		}
		if _, ok := ParseTraceParent(r.Header.Values(TraceHeader)); !ok {
			r.Header.Set(TraceHeader, c.Trace.String())
		}
		prefix := "/" + c.Name + c.Rest
		switch {
		case describes && r.Method == http.MethodGet && r.URL.Path == "/":
			// GET / asks for the description, which Handler gives at the
			// name, whatever the rest names.
			r.URL.Path, r.URL.RawPath = "/"+c.Name, ""
		case r.URL.Path == "/":
			r.URL.Path, r.URL.RawPath = prefix, ""
		case r.URL.RawPath != "":
			r.URL.Path, r.URL.RawPath = prefix+r.URL.Path, prefix+r.URL.RawPath
		default:
			r.URL.Path = prefix + r.URL.Path
		}
		h.ServeHTTP(w, r)
	})
}

// listenServed returns the listener of deliveries at path for srv, the server
// of names, and the function that ends what the listener started, which the
// caller runs after the server has stopped. It sets srv to serve the
// deliveries.
func listenServed(path string, mode os.FileMode, srv *http.Server, names ...string) (net.Listener, func(), error) {
	ln, err := listenUnix("unixpacket", path, mode)
	if err != nil {
		return nil, nil, err
	}
	var spans *spanSender
	end := func() {}
	// A program with no realm, such as the unit of the telemetry service, sends no span.
	if _, err := os.Stat(realmSocket); err == nil {
		spans = newSpanSender(realmSocket, slog.Default())
		end = spans.Close
	}
	// A handler that is not of Handler judges each path itself.
	serves := func(string) bool { return true }
	if h, ok := srv.Handler.(*handler); ok {
		serves = h.serves
	}
	serveDelivered(srv, spans)
	return newDeliveries(ln.(*net.UnixListener), names, serves, slog.Default()), end, nil
}
