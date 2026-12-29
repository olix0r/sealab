package linker

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"tangled.org/olix0r.net/sealab/internal/hop"
	sealabservice "tangled.org/olix0r.net/sealab/service"
)

// upstreamHost is the Host header of every request that the Linker forwards.
const upstreamHost = "sealab"

// relayBuffer is the size of the one buffer that a relay of an answer holds.
// A body and an answer pass through the Linker in parts of at most this size,
// so a call holds the same memory whatever its length.
const relayBuffer = 32 << 10

// Upstream returns a handler that forwards each request to the service that
// listens on the unix socket at the given path, as docs/realm-contract.md,
// "What the Linker does", says under "When it forwards".
//
// It writes a new request on a new connection: the method, the path, the
// query, the end-to-end headers and the body, with Host set to upstreamHost.
// It passes service.ScopeHeader on only when the request has exactly one,
// which Realm.serve sets. It relays the answer as it arrives: the final
// status, the end-to-end headers and the body. No trailer of the request
// passes, no trailer of the answer passes through the relay, and no 1xx
// answer passes. A 101 and every 3xx become unavailable. Upstream gives the
// trailer of the answer to a writer that takes it, through setTrailer: the
// writer of a realm's call gives its caller the facts of that trailer (see
// Realm.ServeHTTP), and the proxy's writers take none. When the caller left
// before the Linker has the service's answer, Upstream tells a writer that
// takes it, through CallerLeft, and writes what it writes otherwise: the
// answer, or unavailable when there is none.
//
// This is neither httputil.ReverseProxy nor http.Transport, on purpose. The
// proxy relays 1xx answers and trailers, and adds "Te: trailers" for a
// client that asks. The transport deletes a Connection header that holds
// "close" before the Linker can read which headers it names, and it treats a
// failed read of the body as a broken connection, which cuts an answer that
// the service gave early. Each of those breaks a rule of the contract. The
// request is still written by http.Request.Write and the answer read by
// http.ReadResponse, so the framing on the wire is Go's own.
func Upstream(socket string) http.Handler {
	return &upstream{dial: func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
}

// UpstreamDial is Upstream with a connection of dial in place of a socket's
// path, for a socket that must be opened with care: see host.Dir.Dial.
func UpstreamDial(dial func(context.Context) (net.Conn, error)) http.Handler {
	return &upstream{dial: dial}
}

type upstream struct {
	// dial opens the one connection of a request.
	dial func(context.Context) (net.Conn, error)
	// duplex says that the body passes while the answer arrives.
	duplex bool
}

// duplexHeader on a request says that its body and its answer overlap. A call
// of a server that holds it passes its body while the answer arrives, and Run
// takes it on HTTP/1.1.
const duplexHeader = "Sealab-Duplex"

// max1xx bounds the 1xx answers that the Linker reads and drops before the
// final answer, as http.Transport bounds them.
const max1xx = 5

func (u *upstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	out, body := u.outbound(r)
	rc := http.NewResponseController(w)
	if u.duplex {
		// An HTTP/1.1 server closes the body at the first part of an answer
		// otherwise. HTTP/2 has no such rule, and a writer of no connection
		// has no body to close.
		rc.EnableFullDuplex()
	}
	// The server leaves the body to this handler, which stops reading it
	// when the answer comes first; see requestBody and answersEarly.
	// fail answers with the Linker's own unavailable. On HTTP/1.1, every
	// answer that leaves the body unread says that the connection closes.
	// On HTTP/2 the answer ends the stream alone, and the header would
	// become a GOAWAY that ends the connection for every call.
	fail := func(message string) {
		if body != nil && body.stop() && r.ProtoMajor == 1 {
			w.Header().Set("Connection", "close")
		}
		sealabservice.WriteError(w, sealabservice.Errorf(sealabservice.Unavailable, "%s", message))
	}
	var conn net.Conn
	// written is closed when the writer of the request returns.
	var written chan struct{}
	// Every way out ends the whole call: the connection to the service,
	// the writer of the request, and any read of the client's body.
	defer func() {
		if conn != nil {
			conn.Close()
		}
		if body != nil {
			// The server reads the rest of an unread body itself after
			// the handler returns, and waits for a client that sends no
			// more. A deadline in the past ends that read and a read of
			// the writer at once, and the server then closes the
			// connection. A writer whose read cannot be ended is not
			// waited for.
			if body.stop() && rc.SetReadDeadline(longAgo) != nil {
				written = nil
			}
			body.release()
		}
		if written != nil {
			<-written
		}
	}()
	var err error
	conn, err = u.dial(r.Context())
	if err != nil {
		// The Linker's own fetch of a description learns this apart from
		// a 503 that a service gives.
		if d, ok := w.(interface{ serviceDown() }); ok {
			d.serviceDown()
		}
		// A dial that fails for another reason than the end of the context
		// states a fact of the service. That fact wins over a caller that
		// left at the same moment, so a service that is down is recorded so.
		if errors.Is(err, context.Canceled) {
			noteLeft(w, r.Context())
		}
		fail("the service cannot be reached")
		return
	}
	// A client that goes away ends the call on the service's side too.
	defer context.AfterFunc(r.Context(), func() { conn.Close() })()

	bw := bufio.NewWriter(conn)
	if body != nil {
		// Each part of the body goes out before the Linker waits for the
		// next one, so a body passes as it arrives.
		body.flush = bw.Flush
	}
	// The writer closes done, and not written, which the deferred function
	// above can set to nil before the writer first runs.
	done := make(chan struct{})
	written = done
	go func() {
		defer close(done)
		err := out.Write(requestWriter{bw})
		if err == nil {
			err = bw.Flush()
		}
		if err != nil {
			// The service then sees the end of the request, and answers
			// or closes. A full close here could drop an answer that the
			// service has already sent.
			if cw, ok := conn.(interface{ CloseWrite() error }); ok {
				cw.CloseWrite()
			}
		}
	}()

	head := hop.NewRecorder(conn, maxHeaderBytes+4<<10)
	br := bufio.NewReader(head)
	var resp *http.Response
	informational := 0
	for ; ; informational++ {
		resp, err = http.ReadResponse(br, out)
		if err != nil {
			// The context decides, and not err. The end of the caller's
			// context closes conn, and a body that the caller cuts closes
			// the sending half, so the read can fail in any form. A service
			// that fails at the moment when the caller leaves loses to the
			// caller, which waits for no answer.
			noteLeft(w, r.Context())
			fail("the service cannot be reached")
			return
		}
		if resp.StatusCode < 100 || resp.StatusCode >= 200 || resp.StatusCode == http.StatusSwitchingProtocols {
			break
		}
		// No other 1xx is relayed.
		if informational == max1xx {
			fail("the service sent too many informational answers")
			return
		}
	}
	// A caller can leave before this answer comes. The service sees a body
	// that the Linker cut and can answer it before the close of conn.
	noteLeft(w, r.Context())
	named, ok := head.Connection(informational)
	if !ok {
		fail("the service cannot be reached")
		return
	}
	head.Done()
	// resp.Body is not closed. Its Close reads a body of unknown length to
	// its end, and a service that keeps the body open would hold the call
	// there. The close of conn ends the body.
	switch {
	case resp.StatusCode == http.StatusSwitchingProtocols:
		// An upgraded connection is a byte tunnel that the rules no
		// longer govern.
		fail("the service tried to upgrade the connection")
		return
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		// A redirect would send a client's tooling to a path of the
		// service's choosing, which can be another service that the realm
		// holds. Every 3xx is refused, with a Location or without one: a
		// call has no use for a 3xx, and a client cannot tell a harmless
		// one from a redirect before it reads it.
		fail("the service answered with a redirect")
		return
	}
	header := w.Header()
	for name, values := range resp.Header {
		header[name] = values
	}
	for _, name := range named {
		header.Del(name)
	}
	hop.Remove(header)
	// http.ReadResponse has checked the length against the framing of the
	// service's answer. The server writes the header again from it, or
	// frames the answer in chunks when the length is not known.
	header.Del("Content-Length")
	if resp.ContentLength >= 0 && bodyAllowed(resp.StatusCode) {
		header.Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
	}
	// A call whose body and answer overlap still reads the body, unless the
	// answer refuses it.
	overlaps := u.duplex && resp.StatusCode < http.StatusBadRequest
	if body != nil && !overlaps && body.stop() && r.ProtoMajor == 1 {
		// The service answered before the body ended. The Linker reads no
		// more of the body, so an HTTP/1.1 connection cannot carry another
		// request. On HTTP/2 the answer ends the stream, and the header
		// would end the connection.
		header.Set("Connection", "close")
	}
	w.WriteHeader(resp.StatusCode)
	// The status goes out now: a service can send its head and wait
	// before the first byte of its body.
	err = rc.Flush()
	if err == nil || errors.Is(err, http.ErrNotSupported) {
		err = relay(w, resp.Body)
		if t, ok := w.(interface{ setTrailer(http.Header) }); ok && err == nil {
			t.setTrailer(resp.Trailer)
		}
	}
	if err != nil {
		// The status is sent, so no error answer can follow. Abort, so
		// that the server cuts the connection and the client learns that
		// the answer is incomplete.
		panic(http.ErrAbortHandler)
	}
}

// noteLeft tells w that the caller left, when the end of ctx says so. A stop
// or a stillness bound of the Linker's own that ends ctx does not say so: the
// caller still waits then. A stop cuts a relayed call of the host's socket
// with errStopCut, and ends a call of a task's socket when it closes the
// server of that socket. The context of the second ends as for a caller that
// left, so statusRecorder.CallerLeft tells the two apart: it notes nothing once
// Linker.Close begins.
func noteLeft(w http.ResponseWriter, ctx context.Context) {
	l, ok := w.(interface{ CallerLeft() })
	if ok && context.Cause(ctx) == context.Canceled && !cutStill(ctx) {
		l.CallerLeft()
	}
}

// requestWriter is the bufio.Writer of a request without its ReadFrom, which
// it must not have. http.Request.Write copies a body of known length with
// io.Copy, which uses bufio.Writer.ReadFrom when it can. ReadFrom reads the
// body into the free part of the buffer, and requestBody.Read flushes that
// buffer before it waits for the client: the flush empties the buffer under
// the read, and the body goes out with bytes sent twice and bytes lost.
// Without ReadFrom, io.Copy reads the body into a buffer of its own.
type requestWriter struct{ bw *bufio.Writer }

func (w requestWriter) Write(p []byte) (int, error)       { return w.bw.Write(p) }
func (w requestWriter) WriteByte(c byte) error            { return w.bw.WriteByte(c) }
func (w requestWriter) WriteString(s string) (int, error) { return w.bw.WriteString(s) }

// longAgo is a deadline in the past, which ends a read at once.
var longAgo = time.Unix(1, 0)

// outbound returns the request that the Linker writes to the service, and the
// gate on the client's body, which is nil when there is no body.
func (u *upstream) outbound(r *http.Request) (*http.Request, *requestBody) {
	header := r.Header.Clone()
	hop.Remove(header)
	// The scope is the one value that Realm.serve set. Any other number of
	// values goes out as none, which a service refuses.
	scope := r.Header.Values(sealabservice.ScopeHeader)
	for name := range header {
		if strings.EqualFold(name, sealabservice.ScopeHeader) {
			delete(header, name)
		}
	}
	if len(scope) == 1 {
		header.Set(sealabservice.ScopeHeader, scope[0])
	}
	// http.Request.Write writes these from the fields of the request.
	header.Del("Host")
	header.Del("Content-Length")
	// http.Request.Write adds a User-Agent of its own unless the header is
	// present, and writes none when it is empty. The Linker adds no header
	// here: Realm.stated sets the two that it adds.
	if _, ok := header["User-Agent"]; !ok {
		header["User-Agent"] = []string{""}
	}
	// The outbound URL is built afresh, and not edited from the inbound
	// one. An absolute-form target carries a host and user information, and
	// neither may reach the service.
	in := r.URL
	out := (&http.Request{
		Method: r.Method,
		URL: &url.URL{
			Scheme:     "http",
			Host:       upstreamHost,
			Path:       in.Path,
			RawPath:    in.RawPath,
			RawQuery:   in.RawQuery,
			ForceQuery: in.ForceQuery,
		},
		Proto:      "HTTP/1.1",
		ProtoMajor: 1,
		ProtoMinor: 1,
		Header:     header,
		Host:       upstreamHost,
		Body:       http.NoBody,
		// A body of a known length goes out with that length, and any
		// other in chunks.
		ContentLength: r.ContentLength,
		// One request on the connection, which closes after the answer.
		Close: true,
		// No Trailer: the Linker drops every trailer of a request.
	}).WithContext(r.Context())
	// A raw path that is the decoded path holds no escape. It goes out byte for
	// byte: URL would write "%" for some bytes, such as "|".
	if in.RawPath != "" && in.RawPath == in.Path {
		out.URL.Opaque = in.RawPath
	}
	if r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0 {
		out.ContentLength = 0
		return out, nil
	}
	body := &requestBody{src: r.Body, length: r.ContentLength, done: make(chan struct{})}
	out.Body = body
	if r.ContentLength < 0 {
		// Without this, http.Request.Write probes the body of a GET in a
		// goroutine of its own, and that read can flush the buffer of the
		// request while the writer writes to it; see requestBody.flush.
		out.TransferEncoding = []string{"chunked"}
	}
	return out, body
}

// requestBody is the client's body as http.Request.Write reads it.
//
// When the service answers before the body has ended, stop closes the gate:
// a later Read waits until the call ends and then fails, so the Linker reads
// no more of the body, and a Read that is in progress drops what it reads.
// At the call's end, Upstream ends a Read that still waits for the client.
// A Read must not fail at once instead. The request on
// the service's connection would then end while the service still sends its
// answer, and a server such as Go's reads the end of a request's stream as a
// client that went away, and ends the call, which cuts the answer.
type requestBody struct {
	src    io.ReadCloser
	length int64

	// flush sends what the Linker has written of the body before it waits
	// for more. Only the goroutine that writes the request calls Read, so
	// flush needs no lock. That holds because outbound sets the framing of
	// every body: http.Request.Write would otherwise read the first byte of
	// a body of unknown length in a goroutine of its own.
	flush func() error

	mu      sync.Mutex
	read    int64
	ended   bool
	stopped bool
	// done is closed when the call ends.
	done chan struct{}
	once sync.Once
}

var errStopped = errors.New("the service answered before the body ended")

func (b *requestBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	stopped := b.stopped
	b.mu.Unlock()
	if stopped {
		<-b.done
		return 0, errStopped
	}
	if b.flush != nil {
		if err := b.flush(); err != nil {
			return 0, err
		}
	}
	n, err := b.src.Read(p)
	b.mu.Lock()
	if b.stopped {
		// The answer came while this read waited. What it read goes
		// nowhere: no part of the body passes after the answer.
		b.mu.Unlock()
		<-b.done
		return 0, errStopped
	}
	b.read += int64(n)
	if err == io.EOF || b.length >= 0 && b.read >= b.length {
		b.ended = true
	}
	b.mu.Unlock()
	return n, err
}

// Close does not close the client's body: the server owns it.
func (b *requestBody) Close() error { return nil }

// stop closes the gate unless the body has ended, and reports whether it did.
func (b *requestBody) stop() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.ended {
		b.stopped = true
	}
	return b.stopped
}

// release ends a Read that waits at the gate.
func (b *requestBody) release() { b.once.Do(func() { close(b.done) }) }

// relay copies the answer to w as it arrives, and flushes after each part.
func relay(w http.ResponseWriter, src io.Reader) error {
	rc := http.NewResponseController(w)
	buf := make([]byte, relayBuffer)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return werr
			}
			if ferr := rc.Flush(); ferr != nil && !errors.Is(ferr, http.ErrNotSupported) {
				return ferr
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// bodyAllowed reports whether an answer with status may have a body.
func bodyAllowed(status int) bool {
	return status >= 200 && status != http.StatusNoContent && status != http.StatusNotModified
}
