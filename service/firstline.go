package service

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"tangled.org/olix0r.net/sealab/internal/hop"
)

// The first line of a connection is how a service that reads it learns its
// caller: docs/realm-contract.md, "The span of a call on a handed
// connection". The Linker alone reaches the socket of
// such a service, and writes the first bytes of each connection itself, this
// line or a request that it wrote anew. So no task chooses the form.
//
//	sealab-call 1 CALLER SERVICE BELOW TRACEPARENT
const (
	firstWord    = "sealab-call "
	firstVersion = "1"
	maxFirstLine = 4 << 10
)

// ConnectionLinkAttr marks the link of a server's span to the Linker's span of
// the connection that the call came on. By this link alone, and not by the
// parent of the span, the telemetry service counts the facts of the span for
// the caller, when that connection led to the path that sent the span, and the
// span starts within the life of the connection. It leaves the
// span in its own trace when it holds the record of the connection as the span
// comes, and the same rule holds.
const ConnectionLinkAttr = "sealab.connection"

// StillBound is the time after which a connection with a first line, on which
// no byte has moved either way, ends. In a call, no other bound ends it.
const StillBound = 15 * time.Minute

// idleBound bounds the wait for the head of a request, the first line with it,
// and the wait for the next request. It is short, unlike StillBound, so that
// connections with no call do not hold a realm's places under the bound on
// open connections. Tests set it.
var idleBound = 30 * time.Second

// Connection is what the first line of a connection says of each request on it.
type Connection struct {
	// Caller is the path of the caller from the lowest realm that holds both
	// ends, as ScopeHeader holds it.
	Caller RealmPath
	// Service is the name of the service as its server knows it.
	Service string
	// Below is the part of the path below the service that the caller's bind
	// names, with no "/" at either end, and empty for none.
	Below string
	// Trace names the trace of the caller's task, and the Linker's span of
	// this connection.
	Trace TraceParent
}

// Line returns the first line of c, with its newline.
func (c Connection) Line() string {
	below := c.Below
	if below == "" {
		below = "-"
	}
	return firstWord + strings.Join([]string{firstVersion, c.Caller.String(), c.Service, below, c.Trace.String()}, " ") + "\n"
}

func parseFirstLine(line string) (Connection, bool) {
	rest, ok := strings.CutPrefix(line, firstWord)
	rest, ended := strings.CutSuffix(rest, "\n")
	words := strings.Split(rest, " ")
	if !ok || !ended || len(words) != 5 || words[0] != firstVersion || words[2] == "" || words[3] == "" {
		return Connection{}, false
	}
	caller, err := ParseRealmPath(words[1])
	trace, traced := ParseTraceParent([]string{words[4]})
	if err != nil || !traced {
		return Connection{}, false
	}
	below := words[3]
	if below == "-" {
		below = ""
	}
	return Connection{Caller: caller, Service: words[2], Below: below, Trace: trace}, true
}

type firstConnKey struct{}

type connectionKey struct{}

// ConnectionOf returns what the first line of the connection of ctx's request
// says, and false for a request of the Linker's relay, which has no line.
func ConnectionOf(ctx context.Context) (Connection, bool) {
	c, ok := ctx.Value(connectionKey{}).(Connection)
	return c, ok
}

// ReadFirstLine makes srv take both forms on one socket, by the first word of a
// connection, and returns the wrap of its listener for ServeUnixWith. On a
// connection with a first line, the caller, the service and the trace of each
// request come from the line: a header that says who called means nothing, and
// the path starts at the endpoint: a target that the Linker's relay refuses
// gets not_found. Such a connection ends when no byte moves either way for
// still. Handler sends the span of each call of such a
// connection through spans, and none when spans is nil. A connection with no
// line is the Linker's relay, and its requests pass as they are. A service that
// calls it says in its description that it reads the first line: see
// Service.FirstLine. On each connection of srv, of either form, the wait for
// the head of a request and the wait for the next request end after 30 seconds,
// or after a shorter srv.ReadHeaderTimeout or srv.IdleTimeout. It sets
// srv.Handler, srv.ConnContext, these two bounds and
// srv.DisableGeneralOptionsHandler, and leaves srv.Handler's own rules to it.
func ReadFirstLine(srv *http.Server, still time.Duration, spans *SpanSender) func(net.Listener) net.Listener {
	h := srv.Handler
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := r.Context().Value(firstConnKey{}).(*firstConn)
		if !ok || !c.lined {
			h.ServeHTTP(w, r)
			return
		}
		if !handedTarget(r.URL) {
			WriteError(w, Errorf(NotFound, "not found"))
			return
		}
		r = c.line.request(r)
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), spanSenderKey{}, spans)))
	})
	bound := func(d time.Duration) time.Duration {
		if d <= 0 || d > idleBound {
			return idleBound
		}
		return d
	}
	srv.ReadHeaderTimeout, srv.IdleTimeout = bound(srv.ReadHeaderTimeout), bound(srv.IdleTimeout)
	// Go answers "OPTIONS *" with 200 before the handler sees it.
	srv.DisableGeneralOptionsHandler = true
	srv.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		return context.WithValue(ctx, firstConnKey{}, c)
	}
	return func(ln net.Listener) net.Listener { return &firstListener{ln, still} }
}

// handedTarget reports whether the Linker's relay takes the path of u, which a
// task wrote on a handed connection: "/", or parts after a "/" of which none is
// empty, "." or "..", and none holds "%", a space or a control character. A path
// with no "/" at its start would go on from the part of the line. The rule is
// that of splitPath and restPart in internal/linker, and testdata/paths.json
// holds the two together.
func handedTarget(u *url.URL) bool {
	path := u.EscapedPath()
	// EscapedPath writes a "%" of its own for some bytes, such as "|", that
	// the request has as they are.
	if u.RawPath != "" && u.RawPath == u.Path {
		path = u.RawPath
	}
	rest, ok := strings.CutPrefix(path, "/")
	return ok && (rest == "" || !slices.ContainsFunc(strings.Split(rest, "/"), func(p string) bool {
		return p == "" || p == "." || p == ".." || strings.ContainsFunc(p, func(c rune) bool {
			return c == '%' || c == ' ' || unicode.IsControl(c)
		})
	}))
}

// request returns r as the service's own handler reads it: the caller in
// ScopeHeader, the service and the part below it before the path, and a trace
// by the Linker's rule for a call.
func (c Connection) request(r *http.Request) *http.Request {
	r = r.Clone(context.WithValue(r.Context(), connectionKey{}, c))
	hop.RemoveOwn(r.Header)
	r.Header.Set(ScopeHeader, c.Caller.String())
	// The client's trace when it brought exactly one valid context, else the
	// trace of its task, below the Linker's span of the connection.
	if _, ok := ParseTraceParent(r.Header.Values(TraceHeader)); !ok {
		r.Header.Set(TraceHeader, c.Trace.String())
		r.Header.Del(TraceStateHeader)
	}
	prefix := "/" + c.Service
	if c.Below != "" {
		prefix += "/" + c.Below
	}
	join := func(path string) string {
		if path == "/" {
			return prefix
		}
		return prefix + path
	}
	// The match is of bytes: nothing normalizes the path that the caller sent.
	r.URL.Path = join(r.URL.Path)
	if r.URL.RawPath != "" {
		r.URL.RawPath = join(r.URL.RawPath)
	}
	return r
}

type firstListener struct {
	net.Listener
	still time.Duration
}

func (l *firstListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &firstConn{Conn: c, still: l.still}, nil
}

// firstConn reads the first line at the first read, and not in Accept, so that
// one connection that sends nothing holds no other.
type firstConn struct {
	net.Conn
	still time.Duration

	once  sync.Once
	r     *bufio.Reader
	err   error
	lined bool
	line  Connection

	timer atomic.Pointer[time.Timer]
	// stalled says that the still bound ended the connection, and sent counts
	// the bytes of answers that went out.
	stalled atomic.Bool
	sent    atomic.Int64
}

func (c *firstConn) start() {
	c.r = bufio.NewReaderSize(c.Conn, maxFirstLine)
	head, err := c.r.Peek(len(firstWord))
	if err != nil || string(head) != firstWord {
		// The relay: the bytes that were read stay in the buffer.
		return
	}
	line, err := c.r.ReadSlice('\n')
	conn, ok := parseFirstLine(string(line))
	if err != nil || !ok {
		c.err = errors.New("the first line of the connection is not one of sealab")
		return
	}
	c.lined, c.line = true, conn
	c.timer.Store(time.AfterFunc(c.still, func() {
		// Before the close, which ends the context of the call.
		c.stalled.Store(true)
		c.Conn.Close()
	}))
}

// moved puts off the end of a connection that stands still.
func (c *firstConn) moved(n int) {
	if t := c.timer.Load(); t != nil && n > 0 {
		t.Reset(c.still)
	}
}

func (c *firstConn) Read(p []byte) (int, error) {
	c.once.Do(c.start)
	if c.err != nil {
		return 0, c.err
	}
	n, err := c.r.Read(p)
	c.moved(n)
	return n, err
}

func (c *firstConn) Write(p []byte) (int, error) {
	// A large write is many writes of the socket: each part that goes out
	// counts as a byte that moved.
	written := 0
	// Go's server writes "100 Continue" by itself, when a handler first reads
	// the body: it begins no answer.
	answers := !bytes.HasPrefix(p, []byte("HTTP/1.1 100 "))
	for part := range slices.Chunk(p, 64<<10) {
		n, err := c.Conn.Write(part)
		written += n
		c.moved(n)
		if answers {
			c.sent.Add(int64(n))
		}
		if err != nil {
			return written, err
		}
	}
	return written, nil
}

func (c *firstConn) Close() error {
	if t := c.timer.Load(); t != nil {
		t.Stop()
	}
	return c.Conn.Close()
}

// CloseWrite ends one direction, as Go's server does before it closes a
// connection whose request it did not read whole.
func (c *firstConn) CloseWrite() error {
	if w, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return w.CloseWrite()
	}
	return nil
}
