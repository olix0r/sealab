package linker

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// DefaultMaxConnections is the default bound on the open connections to one
// realm socket, the same for every realm and counted for each realm apart, as
// docs/realm-contract.md, "The socket", says. A client that makes one call at
// a time holds one kept connection, and the harness of a model holds one for a whole run; a realm
// that runs tools in parallel holds a few more. The figure leaves a wide
// margin above that and bounds a realm that opens connections in a loop.
const DefaultMaxConnections = 256

// maxCalls is the bound on the open calls of one realm socket, on all its
// connections together, counted for each socket apart as the connections
// are. An HTTP/2 connection carries many calls, so the bound on connections
// alone would leave a socket with no bound on calls. It lies above the bound
// on connections, so a client of HTTP/1.1 meets that bound first.
const maxCalls = 256

// The bounds of a refusal. A connection above the bound gets one answer and
// is closed. Its head is read first, so that the client reads the answer and
// not a reset. refuseTimeout bounds the read of the head, and again the
// answer with the read that drops what the client still sends, so that a
// head that never ends does not take the time of the answer. maxRefusing
// bounds the refusals in progress on one socket, so that a realm that opens
// connections in a loop holds few descriptors beyond its bound. A connection
// past it waits in the socket's queue until a refusal ends, and then gets its
// answer too.
const (
	refuseTimeout = 2 * time.Second
	maxRefusing   = 16
	maxRefuseHead = 4 << 10
)

// boundListener counts the open connections and the open calls of one realm
// socket, refuses each connection above max and each call above maxCalls,
// holds each call until it has a turn of turns, and closes a connection on
// which nothing moves for still.
type boundListener struct {
	net.Listener
	max int
	// maxCalls is maxCalls, and lower in a test.
	maxCalls int
	// turns bounds the rate of the calls, with the other sockets of the
	// realm. It is nil for a socket with no such bound, as the root's.
	turns *turns
	still time.Duration
	realm string
	// what describes the listener in the refusal: "this realm's socket" for a
	// realm's, and the description that BoundListener is given for any other.
	what string
	log  *slog.Logger
	// refuseTimeout is refuseTimeout, and shorter in a test.
	refuseTimeout time.Duration
	// failure is the body of the refusal in the form of the listener's
	// clients; nil gives sealab's own, docs/realm-contract.md, "Errors".
	failure func(status int, code, message string) any

	mu       sync.Mutex
	open     int
	refusing int
	// calls is the number of open calls.
	calls int
	// full says that a refusal has been logged since the count was last
	// below max, so that a realm that opens connections in a loop writes
	// one line and not one for each connection.
	full bool
	// callsFull is full for the calls.
	callsFull bool
	// closed says that Close has run.
	closed bool
	// held are the connections that switched and that the Linker serves, each
	// with its server: Close ends them, since the server of this listener does
	// not know them.
	held map[*stillConn]*http.Server
	// drains, when it is not nil, counts the held connections that Close gives
	// drainGrace to end the calls in progress. With nil, Close closes them at once.
	drains *sync.WaitGroup
	// changed is signalled when open or refusing falls, and at Close.
	changed *sync.Cond
}

// BoundListener returns ln with the rules of a realm socket: at most max open
// connections and maxCalls open calls, a refusal with unavailable above
// each, the close of a connection on which nothing moves for still, and, on
// HTTP/2, the cut of a call on which nothing moves for still. Serve it with
// NewServer, which binds each call to its connection, so that a still
// connection ends its call too. what describes the listener: it goes in the refusal and in the line
// "connections refused" of log. failure gives
// the body of the refusal in the form that the clients of the listener read,
// as a listener of another form than sealab's own needs; nil gives sealab's
// own.
func BoundListener(ln net.Listener, max int, still time.Duration, what string, log *slog.Logger, failure func(status int, code, message string) any) net.Listener {
	l := newBoundListener(ln, max, still, what, log)
	l.what = what
	l.failure = failure
	return l
}

func newBoundListener(ln net.Listener, max int, still time.Duration, realm string, log *slog.Logger) *boundListener {
	l := &boundListener{Listener: ln, max: max, maxCalls: maxCalls, still: still, realm: realm, log: log, refuseTimeout: refuseTimeout, what: "this realm's socket"}
	l.changed = sync.NewCond(&l.mu)
	return l
}

// Accept returns the next connection under the bound. It refuses each one
// above the bound itself, and does not return it. While maxRefusing
// refusals are in progress, it waits for one to end, or for a place under
// the bound, before it accepts again.
func (l *boundListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		l.mu.Lock()
		logIt := false
		if l.open >= l.max {
			logIt = !l.full
			l.full = true
		}
		for l.open >= l.max && l.refusing >= maxRefusing && !l.closed {
			l.changed.Wait()
		}
		switch {
		case l.closed:
			l.mu.Unlock()
			c.Close()
			return nil, net.ErrClosed
		case l.open < l.max:
			l.open++
			l.mu.Unlock()
			return newStillConn(c, l), nil
		}
		l.refusing++
		l.mu.Unlock()
		if logIt {
			l.log.Warn("connections refused", slog.String("realm", l.realm), slog.Int("bound", l.max))
		}
		go l.refuse(c)
	}
}

// Close closes the listener, and ends an Accept that waits for a refusal to
// end.
func (l *boundListener) Close() error {
	l.mu.Lock()
	l.closed = true
	held := maps.Clone(l.held)
	l.mu.Unlock()
	l.changed.Broadcast()
	for s, srv := range held {
		if l.drains == nil {
			s.Close()
			continue
		}
		l.drains.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), drainGrace)
			defer cancel()
			srv.Shutdown(ctx)
			s.Close()
		})
	}
	return l.Listener.Close()
}

// drainGrace is the time that a call of a service of the system has to end at the
// stop of the host's socket.
const drainGrace = 8 * time.Second

// hold keeps s, which switched and which srv serves, until it closes, and closes
// it at once when the listener is closed.
func (l *boundListener) hold(s *stillConn, srv *http.Server) {
	l.mu.Lock()
	closed := l.closed
	if !closed {
		if l.held == nil {
			l.held = map[*stillConn]*http.Server{}
		}
		l.held[s] = srv
	}
	l.mu.Unlock()
	if closed {
		s.Close()
	}
}

// release counts a connection that has closed.
func (l *boundListener) release() {
	l.mu.Lock()
	l.open--
	if l.open < l.max {
		l.full = false
	}
	l.mu.Unlock()
	l.changed.Broadcast()
}

// h2Preface is what a client of HTTP/2 without TLS sends first.
const h2Preface = "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"

// refuse answers a connection above the bound with unavailable, in the shape
// of docs/realm-contract.md, "Errors", or in the listener's own form, and
// closes it. A client that sends the HTTP/2 preface gets the answer in
// frames; see refuseFrames.
func (l *boundListener) refuse(c net.Conn) {
	defer func() {
		c.Close()
		l.mu.Lock()
		l.refusing--
		l.mu.Unlock()
		l.changed.Broadcast()
	}()
	c.SetReadDeadline(time.Now().Add(l.refuseTimeout))
	// Read the head, or what of it arrives in time. The preface holds a
	// blank line, which does not end the head of a client of HTTP/2.
	var head []byte
	buf := make([]byte, 512)
	for len(head) < maxRefuseHead && !(bytes.Contains(head, []byte("\r\n\r\n")) && !strings.HasPrefix(h2Preface, string(head))) {
		n, err := c.Read(buf)
		head = append(head, buf[:n]...)
		if err != nil {
			break
		}
	}
	message := fmt.Sprintf("%s has %d open connections, its bound; close one", l.what, l.max)
	body := l.refusalBody(message)
	answer := fmt.Sprintf("HTTP/1.1 503 Service Unavailable\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
	if rest, ok := strings.CutPrefix(string(head), h2Preface); ok {
		// The frames after the preface are read within the time of the
		// head.
		answer = string(refuseFrames(c, []byte(rest), buf, body))
	}
	c.SetDeadline(time.Now().Add(l.refuseTimeout))
	io.WriteString(c, answer)
	// The client reads the answer and then the end of the stream. A body
	// that it still sends is read and dropped until the deadline.
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		cw.CloseWrite()
		for {
			if _, err := c.Read(buf); err != nil {
				break
			}
		}
	}
}

// refuseFrames returns the refusal of a connection of HTTP/2 as frames. It
// reads the frames of the client after the preface, which begin with rest,
// until the first HEADERS frame, within the bounds that hold the read of a
// head. The frames are the settings and their acknowledgment, the answer on
// the stream of that HEADERS frame, and a GOAWAY that carries the body as its
// debug data. With no HEADERS frame in time, the last stream is 0 and there
// is no answer. The program imports no HTTP/2 package, so the frames and the
// HPACK of the two fields of the head are written by hand.
func refuseFrames(c net.Conn, data, buf []byte, body string) []byte {
	stream := uint32(0)
	// off is the start of the next frame in data, which holds what the
	// client has sent.
	for off := 0; off+9 <= maxRefuseHead; {
		for len(data) < off+9 {
			n, err := c.Read(buf)
			data = append(data, buf[:n]...)
			if err != nil {
				break
			}
		}
		if len(data) < off+9 {
			break
		}
		if id := binary.BigEndian.Uint32(data[off+5:]) &^ (1 << 31); data[off+3] == frameHeaders && id != 0 {
			stream = id
			break
		}
		off += 9 + int(data[off])<<16 + int(data[off+1])<<8 + int(data[off+2])
	}
	const (
		endStream  = 0x1
		ack        = 0x1
		endHeaders = 0x4
	)
	out := appendFrame(nil, frameSettings, 0, 0, nil)
	out = appendFrame(out, frameSettings, ack, 0, nil)
	if stream != 0 {
		// Each field is a literal without indexing, with the index of its
		// name in the static table: :status is 8 and content-type is 31.
		// The 503 and the media type go out as they are, with no Huffman
		// coding.
		head := []byte{0x08, 3, '5', '0', '3', 0x0f, 31 - 15, byte(len("application/json"))}
		head = append(head, "application/json"...)
		out = appendFrame(out, frameHeaders, endHeaders, stream, head)
		out = appendFrame(out, frameData, endStream, stream, []byte(body))
	}
	goaway := binary.BigEndian.AppendUint32(nil, stream)
	goaway = binary.BigEndian.AppendUint32(goaway, 0)
	return appendFrame(out, frameGoAway, 0, 0, append(goaway, body...))
}

// The types of the frames that refuseFrames reads and writes.
const (
	frameData     = 0
	frameHeaders  = 1
	frameSettings = 4
	frameGoAway   = 7
)

// appendFrame appends a frame to b.
func appendFrame(b []byte, typ, flags byte, stream uint32, payload []byte) []byte {
	b = append(b, byte(len(payload)>>16), byte(len(payload)>>8), byte(len(payload)), typ, flags)
	b = binary.BigEndian.AppendUint32(b, stream)
	return append(b, payload...)
}

// refusalBody returns the body of a refusal with message, with its final
// newline: sealab's own form, docs/realm-contract.md, "Errors", or the form of
// the listener's clients.
func (l *boundListener) refusalBody(message string) string {
	var b []byte
	if l.failure != nil {
		b, _ = json.Marshal(l.failure(http.StatusServiceUnavailable, service.Unavailable, message))
	} else {
		_, b = service.EncodeError(&service.Error{Code: service.Unavailable, Message: message})
	}
	return string(b) + "\n"
}

// errStill is the cause of the end of a context of a connection that was
// still.
var errStill = errors.New("nothing moved on the connection")

// stillCallKey is the key of the *stillCall in the context of a call.
type stillCallKey struct{}

// cutStill reports whether stillCall cut the call of ctx.
func cutStill(ctx context.Context) bool {
	c, ok := ctx.Value(stillCallKey{}).(*stillCall)
	return ok && c.cut.Load()
}

// stillConnKey is the key of the *stillConn in the context of a call.
type stillConnKey struct{}

// maxDrain bounds the bytes of an unread body that answersEarly reads when an
// answer begins, as Go's own server bounds them.
const maxDrain = 256 << 10

// drainWait bounds the wait of that read for bytes that the client has not
// sent yet.
const drainWait = 50 * time.Millisecond

// answersEarly makes an answer on HTTP/1.1 go out at once, whether or not the
// request's body has ended. Go's server otherwise reads up to 256 KiB of the
// rest of the body before it writes the head of an answer, and waits for a
// client that sends no more. Every handler of a server answers through here,
// so no handler needs its own rule.
//
// An answer that begins before the body has ended says that the connection
// closes. A body that is whole by then, or that arrives within drainWait,
// leaves the connection open for the next request. A handler that enables full
// duplex reads the body after its answer begins, so this reads none of it for
// that handler. When the handler returns with the body unended, a read
// deadline in the past ends the server's own read of the rest, and the server
// closes the connection. HTTP/2 does not pass here: its answer ends one
// stream and no more.
func answersEarly(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		if r.ProtoMajor != 1 || r.Body == nil || r.Body == http.NoBody || rc.EnableFullDuplex() != nil {
			h.ServeHTTP(w, r)
			return
		}
		body := &endBody{ReadCloser: r.Body, length: r.ContentLength}
		r.Body = body
		defer func() {
			if !body.ended.Load() {
				rc.SetReadDeadline(longAgo)
			}
		}()
		h.ServeHTTP(&earlyWriter{ResponseWriter: w, rc: rc, req: r, body: body}, r)
	})
}

// endBody is a request's body that knows whether it has ended.
type endBody struct {
	io.ReadCloser
	length int64
	read   atomic.Int64
	ended  atomic.Bool
}

func (b *endBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 && b.read.Add(int64(n)) >= b.length && b.length >= 0 || err == io.EOF {
		b.ended.Store(true)
	}
	return n, err
}

type earlyWriter struct {
	http.ResponseWriter
	rc   *http.ResponseController
	req  *http.Request
	body *endBody
	once sync.Once
	// duplex says that the handler reads the body after its answer begins.
	duplex atomic.Bool
}

func (e *earlyWriter) WriteHeader(status int) {
	// Only the final status decides. A 101 is final.
	if status >= 200 || status == http.StatusSwitchingProtocols {
		e.settle()
	}
	e.ResponseWriter.WriteHeader(status)
}

func (e *earlyWriter) Write(p []byte) (int, error) {
	e.settle()
	return e.ResponseWriter.Write(p)
}

// Flush keeps http.Flusher, which a handler asserts on its writer.
func (e *earlyWriter) Flush() { e.FlushError() }

func (e *earlyWriter) FlushError() error {
	e.settle()
	return e.rc.Flush()
}

// EnableFullDuplex marks a handler that reads the body after its answer
// begins. http.ResponseController.EnableFullDuplex calls it.
func (e *earlyWriter) EnableFullDuplex() error {
	e.duplex.Store(true)
	return nil
}

func (e *earlyWriter) Unwrap() http.ResponseWriter { return e.ResponseWriter }

// settle runs before the head of the answer goes out. It reads what the
// client has sent of the body, within bounds, and sets Connection: close when
// the body has not ended then.
func (e *earlyWriter) settle() {
	e.once.Do(func() {
		h := e.Header()
		if e.duplex.Load() || e.body.ended.Load() || slices.ContainsFunc(h.Values("Connection"), func(v string) bool {
			return strings.EqualFold(strings.TrimSpace(v), "close")
		}) {
			return
		}
		// A read of a body that waits for 100-continue sends the 100, and
		// the client then sends the body that this answer does not want.
		wantsBody := e.req.Header.Get("Expect") != "" && e.body.read.Load() == 0
		if !wantsBody && e.req.ContentLength <= maxDrain {
			e.rc.SetReadDeadline(time.Now().Add(drainWait))
			io.CopyN(io.Discard, e.body, maxDrain+1)
			e.rc.SetReadDeadline(time.Time{})
		}
		if !e.body.ended.Load() {
			h.Set("Connection", "close")
		}
	})
}

// counted returns a handler that counts each call of a connection from
// boundListener on that listener, from its start to the return of h, and
// refuses a call above the bound with unavailable. A call under the bound
// takes a turn of the listener's turns before it goes to h, and waits for one
// when it must. A call on any other connection goes to h alone.
func counted(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, ok := r.Context().Value(stillConnKey{}).(*stillConn)
		if !ok {
			h.ServeHTTP(w, r)
			return
		}
		l := s.l
		if !l.enter() {
			// A refused call takes a turn that is there, and waits for
			// none: a wait would hold it open above the bound.
			if l.turns != nil {
				l.turns.take()
			}
			message := fmt.Sprintf("%s has %d open calls, its bound; end one", l.what, l.maxCalls)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			io.WriteString(w, l.refusalBody(message))
			return
		}
		defer l.leave()
		if l.turns != nil && !l.turns.wait(r.Context(), s) {
			// A return here makes the server answer 200 with no body,
			// which a client that shut its writes alone reads. The
			// abort cuts the call with no answer.
			panic(http.ErrAbortHandler)
		}
		if r.ProtoMajor >= 2 {
			// A connection of HTTP/1.1 carries one call, and stillConn
			// holds it still. A call of HTTP/2 shares its connection.
			var end func()
			w, r, end = l.keepMoving(w, r)
			defer end()
		}
		h.ServeHTTP(w, r)
	})
}

// stillCall cuts a call on HTTP/2 when no byte of its body and none of its
// answer moves for still. A PING and another call on the connection do not
// count: they move the connection, which would keep a silent call open for as
// long as a client sends them.
type stillCall struct {
	still time.Duration
	// moved is the time of the last move, in Unix nanoseconds.
	moved atomic.Int64
	timer *time.Timer
	rc    *http.ResponseController
	// cut says that the call was still and is cut. It is set before the cut,
	// which ends the context of the call.
	cut atomic.Bool

	mu sync.Mutex
	// ended says that the handler has returned. The cut must not reach a
	// stream after that.
	ended bool
}

// keepMoving returns w and r with the wrappers that see the moves of the
// call, and the function that ends the watch. The start of the call is its
// first move.
func (l *boundListener) keepMoving(w http.ResponseWriter, r *http.Request) (http.ResponseWriter, *http.Request, func()) {
	c := &stillCall{still: l.still}
	c.moved.Store(time.Now().UnixNano())
	w = &stillWriter{ResponseWriter: w, c: c}
	c.rc = http.NewResponseController(w)
	r = r.WithContext(context.WithValue(r.Context(), stillCallKey{}, c))
	if r.Body != nil && r.Body != http.NoBody {
		r.Body = &stillBody{ReadCloser: r.Body, c: c}
	}
	c.timer = time.AfterFunc(c.still, c.check)
	return w, r, func() {
		c.mu.Lock()
		c.ended = true
		c.mu.Unlock()
		c.timer.Stop()
	}
}

// check cuts the call when nothing moved for still, and otherwise looks again
// when still has passed since the last move. The cut is a deadline in the
// past for the answer, which resets the one stream and leaves the other calls
// of the connection.
func (c *stillCall) check() {
	since := time.Since(time.Unix(0, c.moved.Load()))
	if since < c.still {
		c.timer.Reset(c.still - since)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.ended {
		c.cut.Store(true)
		c.rc.SetWriteDeadline(longAgo)
	}
}

func (c *stillCall) move() { c.moved.Store(time.Now().UnixNano()) }

// stillBody is the body of a call that notes each read of bytes.
type stillBody struct {
	io.ReadCloser
	c *stillCall
}

func (b *stillBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.c.move()
	}
	return n, err
}

// stillWriter is the answer of a call that notes each write of bytes. Unwrap
// lets http.ResponseController reach the flush and the deadlines.
type stillWriter struct {
	http.ResponseWriter
	c *stillCall
}

func (w *stillWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if n > 0 {
		w.c.move()
	}
	return n, err
}

func (w *stillWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// enter counts a call, and reports false when the count is at its bound. It
// logs one line each time the count reaches the bound.
func (l *boundListener) enter() bool {
	l.mu.Lock()
	if l.calls >= l.maxCalls {
		logIt := !l.callsFull
		l.callsFull = true
		l.mu.Unlock()
		if logIt {
			l.log.Warn("calls refused", slog.String("realm", l.realm), slog.Int("bound", l.maxCalls))
		}
		return false
	}
	l.calls++
	l.mu.Unlock()
	return true
}

// leave counts a call that has ended.
func (l *boundListener) leave() {
	l.mu.Lock()
	l.calls--
	if l.calls < l.maxCalls {
		l.callsFull = false
	}
	l.mu.Unlock()
}

// stillConn closes itself when nothing moves on it for its listener's still:
// no byte is read from it and none is written to it. It counts as open until
// it is closed. A connection of HTTP/2 that moves can still carry a silent
// call: stillCall cuts that call.
//
// It also cancels the context of its connection, which NewServer binds to it
// in bind, and so ends the call on it. The close alone does not always end
// the call. The server learns of a closed connection only from a read or a
// write that fails, and a call can do neither for as long as the service is
// silent: the server's own watch for a client that goes away stops at the
// first byte of a pipelined request.
type stillConn struct {
	net.Conn
	l *boundListener
	// moved is the time of the last byte read or written, in Unix
	// nanoseconds.
	moved atomic.Int64
	timer *time.Timer
	once  sync.Once
	// early holds the bytes that were read from the connection before it
	// switched, which Read gives first.
	early []byte

	mu sync.Mutex
	// cancel cancels the context of the connection, once bind has run.
	cancel context.CancelCauseFunc
	// ended says that the connection is closed or still, so that a bind
	// after the end cancels at once, with cause.
	ended bool
	cause error
}

// bind returns the context of the connection, which the connection cancels
// when it is still or closed.
func (s *stillConn) bind(ctx context.Context) context.Context {
	ctx, cancel := context.WithCancelCause(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		cancel(s.cause)
	}
	s.cancel = cancel
	return ctx
}

// end cancels the context of the connection with cause, which is nil for a
// close. The first cause stays.
func (s *stillConn) end(cause error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ended {
		s.ended, s.cause = true, cause
	}
	if s.cancel != nil {
		s.cancel(s.cause)
	}
}

func newStillConn(c net.Conn, l *boundListener) *stillConn {
	s := &stillConn{Conn: c, l: l}
	s.moved.Store(time.Now().UnixNano())
	s.timer = time.AfterFunc(l.still, s.check)
	return s
}

// check closes the connection when nothing moved for still, and otherwise
// looks again when still has passed since the last move.
func (s *stillConn) check() {
	since := time.Since(time.Unix(0, s.moved.Load()))
	if since >= s.l.still {
		// The call ends, and the server closes the connection, which
		// releases its place.
		s.end(errStill)
		s.Conn.Close()
		return
	}
	s.timer.Reset(s.l.still - since)
}

func (s *stillConn) Read(p []byte) (int, error) {
	if len(s.early) > 0 {
		n := copy(p, s.early)
		s.early = s.early[n:]
		return n, nil
	}
	n, err := s.Conn.Read(p)
	if n > 0 {
		s.moved.Store(time.Now().UnixNano())
	}
	return n, err
}

func (s *stillConn) Write(p []byte) (int, error) {
	n, err := s.Conn.Write(p)
	if n > 0 {
		s.moved.Store(time.Now().UnixNano())
	}
	return n, err
}

func (s *stillConn) Close() error {
	err := s.Conn.Close()
	s.once.Do(func() {
		s.timer.Stop()
		s.end(nil)
		s.l.mu.Lock()
		delete(s.l.held, s)
		s.l.mu.Unlock()
		s.l.release()
	})
	return err
}
