package service

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// The bounds of a SpanSender: the spans that wait, the tries of one span with
// the waits between them, one try, and the wait of Close.
const (
	spanQueue   = 256
	spanTimeout = 5 * time.Second
	spanDrain   = 2 * time.Second
)

var spanWaits = [...]time.Duration{200 * time.Millisecond, time.Second}

// telemetryURL names the telemetry service that a realm holds under
// telemetry/write, and spanURL its endpoint for spans.
const (
	telemetryURL = "http://sealab/telemetry/write"
	spanURL      = telemetryURL + "/Traces"
)

// ConnectionLinkAttr marks the link of a server's span to the Linker's span of
// the connection that the call came on. By this link alone, and not by the
// parent of the span, the telemetry service counts the facts of the span for
// the caller, when that connection led to the path that sent the span, and the
// span starts at or after the Linker's span of the connection. It leaves the
// span in its own trace when it holds the Linker's span as the server's comes,
// and the same rule holds.
const ConnectionLinkAttr = "sealab.connection"

// SpanSender sends the span of a call that the Linker does not see, so that the
// service states it. Handler sends one for a request that holds a spannedCall,
// which a server of connect/v1 sets for each call. The Linker records each
// request that it forwards, so no other server sends one.
// One span goes at a time, apart from the call, which does not wait. A span
// that cannot wait or cannot be sent is lost, and a line of the log says so.
type SpanSender struct {
	log    *slog.Logger
	client *http.Client
	queue  chan []byte
	// stop closes when Close begins, and done when the last try has ended.
	stop, done chan struct{}
	once       sync.Once
	// ctx ends the tries when Close has waited its bound.
	ctx    context.Context
	cancel context.CancelFunc
	// url is the endpoint for spans, and unheld logs once that the realm holds
	// no telemetry service.
	url    string
	unheld sync.Once
}

// NewSpanSender returns a sender through the realm socket at socket, or
// RealmSocket when socket is empty. The caller closes it.
func NewSpanSender(socket string, log *slog.Logger) *SpanSender {
	if socket == "" {
		socket = RealmSocket
	}
	return newSender(spanURL, &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}, log)
}

// newConnectSender returns a sender of a server of connect/v1: it asks the
// realm socket for a connection to /telemetry/write, and keeps it for the spans
// that follow.
func newConnectSender(socket string, log *slog.Logger) *SpanSender {
	return newSender("http://sealab/Traces", &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return ask(ctx, socket, "/telemetry/write")
		},
	}, log)
}

func newSender(url string, transport *http.Transport, log *slog.Logger) *SpanSender {
	ctx, cancel := context.WithCancel(context.Background())
	s := &SpanSender{
		log:    log,
		client: &http.Client{Timeout: spanTimeout, Transport: transport},
		queue:  make(chan []byte, spanQueue),
		stop:   make(chan struct{}), done: make(chan struct{}),
		ctx: ctx, cancel: cancel,
		url: url,
	}
	go s.run()
	return s
}

// upgrade is the protocol that an ask of connect/v1 names.
const upgrade = "sealab-connect/1"

// ask asks the Linker on the realm socket for a connection to name,
// docs/reference/connect.md, "The ask", and returns it. A refusal is an *Error.
func ask(ctx context.Context, socket, name string) (net.Conn, error) {
	c, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, err
	}
	// The dial's context can outlive the request, so the answer has a bound of
	// its own.
	c.SetDeadline(time.Now().Add(spanTimeout))
	br := bufio.NewReader(c)
	resp, err := func() (*http.Response, error) {
		if _, err := fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: sealab\r\nConnection: Upgrade\r\nUpgrade: %s\r\n\r\n", name, upgrade); err != nil {
			return nil, err
		}
		return http.ReadResponse(br, nil)
	}()
	if err == nil && (resp.StatusCode != http.StatusSwitchingProtocols || resp.Header.Get("Upgrade") != upgrade) {
		e := &Error{}
		if json.NewDecoder(io.LimitReader(resp.Body, 2*maxMessage)).Decode(e) != nil || e.Code == "" {
			err = fmt.Errorf("the ask for %s is answered %d, with no switch", name, resp.StatusCode)
		} else {
			err = e
		}
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	c.SetDeadline(time.Time{})
	return &switched{Conn: c, r: br}, nil
}

// switched is a connection after the switch: what came with the head of the
// answer is read first.
type switched struct {
	net.Conn
	r *bufio.Reader
}

func (c *switched) Read(p []byte) (int, error) { return c.r.Read(p) }

// Reaches reports whether the realm of the sender holds the telemetry service
// for writing: the realm socket answers for the name, and not with not_found.
// A telemetry service that is down is held all the same.
func (s *SpanSender) Reaches() bool {
	req, err := http.NewRequestWithContext(s.ctx, http.MethodGet, telemetryURL, nil)
	if err != nil {
		return false
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode != http.StatusNotFound
}

// Close sends the spans that wait, for at most 2 seconds, and drops the rest.
func (s *SpanSender) Close() {
	s.once.Do(func() { close(s.stop) })
	select {
	case <-s.done:
	case <-time.After(spanDrain):
		s.cancel()
		<-s.done
	}
	s.client.CloseIdleConnections()
}

func (s *SpanSender) send(body []byte) {
	select {
	case <-s.stop:
	default:
		select {
		case s.queue <- body:
			return
		default:
		}
	}
	s.log.Warn("the span of a call was dropped")
}

func (s *SpanSender) run() {
	defer close(s.done)
	for {
		select {
		case body := <-s.queue:
			s.post(body)
		case <-s.stop:
			for s.ctx.Err() == nil {
				select {
				case body := <-s.queue:
					s.post(body)
				default:
					return
				}
			}
			if n := len(s.queue); n > 0 {
				s.log.Warn("spans of calls were dropped at the stop", "spans", n)
			}
			return
		}
	}
}

// post sends one span, and sends it again, as it is, after a failure that can
// pass. The telemetry service counts the call of a span once, however often the
// span comes.
func (s *SpanSender) post(body []byte) {
	for try := 0; ; try++ {
		again, err := s.try(body)
		if err == nil {
			return
		}
		if again && try < len(spanWaits) {
			select {
			case <-time.After(spanWaits[try]):
				continue
			case <-s.ctx.Done():
			}
		}
		var refused *Error
		if errors.As(err, &refused) && refused.Code == NotFound {
			s.unheld.Do(func() {
				s.log.Warn("no span is sent: the realm holds no /telemetry/write", "error", err)
			})
			return
		}
		s.log.Warn("the span of a call was not sent", "error", err)
		return
	}
}

// try makes one export, and says with an error whether another try can pass.
func (s *SpanSender) try(body []byte) (again bool, err error) {
	req, err := http.NewRequestWithContext(s.ctx, http.MethodPost, s.url, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		var refused *Error
		return !errors.Is(err, context.Canceled) && !(errors.As(err, &refused) && refused.Code == NotFound), err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= http.StatusInternalServerError,
			fmt.Errorf("the telemetry service answers %d", resp.StatusCode)
	}
	return false, nil
}

// spannedCall is what Handler needs to send the span of a call. It is the value
// of spannedCallKey in the context of the request.
type spannedCall struct {
	sender *SpanSender
	// service is the name of the service as its server knows it.
	service string
	// connection names the trace of the caller's task, and the Linker's span
	// of the connection that the call came on.
	connection TraceParent
}

type spannedCallKey struct{}

// around runs serve, which answers the call r of endpoint, and then sends the
// span of the call, with the facts that serve added to facts. A request with no
// spannedCall has no span: the Linker states a relayed call itself.
func around(w http.ResponseWriter, r *http.Request, endpoint string, facts *Facts, serve func(http.ResponseWriter)) {
	c, ok := r.Context().Value(spannedCallKey{}).(spannedCall)
	if !ok {
		serve(w)
		return
	}
	// The client's trace when it brought exactly one valid context, else the
	// connection's.
	trace, traced := ParseTraceParent(r.Header.Values(TraceHeader))
	if !traced {
		trace = c.connection
	}
	began := time.Now()
	body := &countedBody{ReadCloser: r.Body}
	if r.Body != nil && r.Body != http.NoBody {
		r.Body = body
	}
	answer := &statusWriter{ResponseWriter: w, ctx: r.Context()}
	whole := false
	// Deferred, for an answer that serve cuts with a panic.
	defer func() {
		status, read, down := answer.status, body.n.Load(), answer.sent
		if whole {
			status = cmp.Or(status, http.StatusOK)
			// The Linker reads a small body that the handler leaves, and a part of a large one. The length that the caller stated stands for it here, so the two counts can differ for such a call.
			read = max(read, r.ContentLength)
		}
		// The server ends the context of a request when its client leaves, and
		// serve can then return as usual.
		left := r.Context().Err() != nil
		// Nobody got the answer, whatever serve wrote.
		if left && !answer.began {
			status, down = 0, 0
		}
		failed := !whole || status >= http.StatusInternalServerError || left && answer.began
		c.sender.send(callSpan(c, endpoint, trace, began, failed, facts, answered{status: status, up: read, down: down}))
	}()
	serve(answer)
	whole = true
}

// countedBody counts the bytes that are read of the body of a call, which a
// handler can read in a goroutine of its own.
type countedBody struct {
	io.ReadCloser
	n atomic.Int64
}

func (b *countedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.n.Add(int64(n))
	return n, err
}

// answerBuffer is the most of an answer that net/http holds before it sends a
// part of it.
const answerBuffer = 4 << 10

// statusWriter keeps the status of an answer, or 0 while none is sent, counts
// the bytes of its body, and sees whether the answer began while ctx held: a
// part of it was flushed, or is more than answerBuffer. Unwrap lets
// http.ResponseController reach the writer below.
type statusWriter struct {
	http.ResponseWriter
	status int
	sent   int64
	ctx    context.Context
	began  bool
}

func (w *statusWriter) WriteHeader(status int) {
	if status >= http.StatusOK {
		w.status = cmp.Or(w.status, status)
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	w.status = cmp.Or(w.status, http.StatusOK)
	n, err := w.ResponseWriter.Write(p)
	w.sent += int64(n)
	w.began = w.began || w.sent > answerBuffer && w.ctx.Err() == nil
	return n, err
}

// FlushError sends the head of an answer that has none yet, with 200.
func (w *statusWriter) FlushError() error {
	w.status = cmp.Or(w.status, http.StatusOK)
	err := http.NewResponseController(w.ResponseWriter).Flush()
	w.began = w.began || err == nil && w.ctx.Err() == nil
	return err
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// answered is what a span of a call states of its answer, under the names that
// OpenTelemetry has, as far as the Linker states the same of a call that it
// relays.
type answered struct {
	// status is the status of the answer, or 0 when none was sent.
	status int
	// up and down are the bytes of the body of the call and of the answer.
	up, down int64
}

// callSpan returns the export of the span of the call c of endpoint: a span of the trace of the call, below the span that trace
// names, with a link that marks the Linker's span of the connection. Each span
// has the link, whatever its parent: by the link alone the telemetry service
// counts the call for the caller of the connection.
func callSpan(c spannedCall, endpoint string, trace TraceParent, began time.Time, failed bool, facts *Facts, a answered) []byte {
	str := func(k, v string) map[string]any {
		return map[string]any{"key": k, "value": map[string]any{"stringValue": v}}
	}
	num := func(k string, v int64) map[string]any {
		return map[string]any{"key": k, "value": map[string]any{"intValue": strconv.FormatInt(v, 10)}}
	}
	attrs := []any{}
	for _, f := range facts.pairs {
		attrs = append(attrs, str(f.Key, f.Value))
	}
	// After the facts: a reader takes the last value of a key.
	if a.status != 0 {
		attrs = append(attrs, num("http.response.status_code", int64(a.status)))
	}
	attrs = append(attrs, num("http.request.body.size", a.up), num("http.response.body.size", a.down))
	span := map[string]any{
		"traceId":      trace.TraceID,
		"spanId":       NewSpanID(),
		"parentSpanId": trace.SpanID,
		"name":         endpoint,
		// The service serves the call: SPAN_KIND_SERVER.
		"kind":              2,
		"startTimeUnixNano": strconv.FormatInt(began.UnixNano(), 10),
		"endTimeUnixNano":   strconv.FormatInt(time.Now().UnixNano(), 10),
		"attributes":        attrs,
		"links": []any{map[string]any{
			"traceId":    c.connection.TraceID,
			"spanId":     c.connection.SpanID,
			"attributes": []any{map[string]any{"key": ConnectionLinkAttr, "value": map[string]any{"boolValue": true}}},
		}},
	}
	if failed {
		span["status"] = map[string]any{"code": 2}
	}
	// A map of texts and numbers has a form in JSON.
	body, _ := json.Marshal(map[string]any{"resourceSpans": []any{map[string]any{
		"resource":   map[string]any{"attributes": []any{str("service.name", c.service)}},
		"scopeSpans": []any{map[string]any{"scope": map[string]any{"name": "sealab.service"}, "spans": []any{span}}},
	}}})
	return body
}
