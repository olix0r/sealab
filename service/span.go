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

// The bounds of a spanSender: the spans that wait, the spans of one export, the
// tries of one export with the waits between them, one try, the wait of Close,
// the least time between two lines that count the dropped spans, the bytes of
// an answer that a try reads to keep its connection, and the pause after an ask
// that is answered not_found. An export of spanBatch spans is below
// telemetry.MaxExport, also with the most facts in each.
const (
	spanQueue     = 256
	spanBatch     = 64
	spanReport    = time.Minute
	spanTimeout   = 5 * time.Second
	spanDrain     = 2 * time.Second
	spanAnswerMax = 64 << 10
	spanPause     = 10 * time.Minute
)

var spanWaits = [...]time.Duration{200 * time.Millisecond, time.Second}

// ConnectionLinkAttr marks the link of a server's span to the Linker's span of
// the connection that the call came on. By this link alone, and not by the
// parent of the span, the telemetry service counts the facts of the span for
// the caller, when that connection led to the path that sent the span, and the
// span starts at or after the Linker's span of the connection. It leaves the
// span in its own trace when it holds the Linker's span as the server's comes,
// and the same rule holds.
const ConnectionLinkAttr = "sealab.connection"

// spanSender sends the span of a call that the Linker does not see, so that the
// service states it. Handler sends one for a request that holds a spannedCall,
// which a server of connect/v1 with a realm sets for each call.
// A call does not wait: it puts the facts of its span in a queue. One goroutine
// takes what the queue holds, up to spanBatch spans, and sends them in one
// export. It does not wait to fill an export. A span that finds the queue full
// is dropped and counted. A span whose export fails is lost, and a line of the
// log says so. A realm that holds no /telemetry/write is not asked for it again
// for spanPause, and the spans of that time are dropped with no line.
type spanSender struct {
	log    *slog.Logger
	client *http.Client
	queue  chan callSpan
	// dropped counts the spans that were dropped since the last line that
	// counts them, and said is the time of that line, which the sender's
	// goroutine alone reads and writes.
	dropped atomic.Int64
	said    time.Time
	// stop closes when Close begins, and done when the last try has ended.
	stop, done chan struct{}
	once       sync.Once
	// ctx ends the tries when Close has waited its bound.
	ctx    context.Context
	cancel context.CancelFunc
	// unheld logs once that the realm holds no telemetry service.
	unheld sync.Once
	// until is the end of the pause, which the sender's goroutine alone reads
	// and writes. now is its clock, which a test sets before the first span.
	until time.Time
	now   func() time.Time
}

// newSpanSender returns a sender of a server of connect/v1: it asks the
// realm socket for a connection to /telemetry/write, and keeps it for the spans
// that follow.
func newSpanSender(socket string, log *slog.Logger) *spanSender {
	ctx, cancel := context.WithCancel(context.Background())
	s := &spanSender{
		log: log,
		client: &http.Client{Timeout: spanTimeout, Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return ask(ctx, socket, "/telemetry/write")
			},
		}},
		queue: make(chan callSpan, spanQueue),
		stop:  make(chan struct{}), done: make(chan struct{}),
		ctx: ctx, cancel: cancel,
		now: time.Now,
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

// Close sends the spans that wait, for at most 2 seconds, and drops the rest.
func (s *spanSender) Close() {
	s.once.Do(func() { close(s.stop) })
	select {
	case <-s.done:
	case <-time.After(spanDrain):
		s.cancel()
		<-s.done
	}
	s.client.CloseIdleConnections()
}

// send queues one span, or drops it. One that comes after Close has no line
// that counts it.
func (s *spanSender) send(sp callSpan) {
	select {
	case <-s.stop:
	default:
		select {
		case s.queue <- sp:
			return
		default:
		}
	}
	s.dropped.Add(1)
}

func (s *spanSender) run() {
	defer close(s.done)
	for {
		// A stop comes before a span that waits, so that the stop writes the
		// one line that counts what it drops.
		select {
		case <-s.stop:
			for s.ctx.Err() == nil && len(s.queue) > 0 {
				s.post(s.batch(<-s.queue))
			}
			s.dropped.Add(int64(len(s.queue)))
			s.report(true)
			return
		default:
		}
		select {
		case <-s.stop:
		case first := <-s.queue:
			s.post(s.batch(first))
			s.report(false)
		}
	}
}

// batch returns first and the spans that wait, up to spanBatch of them.
func (s *spanSender) batch(first callSpan) []callSpan {
	batch := []callSpan{first}
	for len(batch) < spanBatch && len(s.queue) > 0 {
		batch = append(batch, <-s.queue)
	}
	return batch
}

// report writes the line that counts the dropped spans, when there are any: at
// most one in spanReport, and always when last is set. A count that waits for
// that time goes with a later export, or with the stop. In a pause it writes no
// line, and forgets the count.
func (s *spanSender) report(last bool) {
	if s.now().Before(s.until) {
		// The pause has no line for what it drops.
		s.dropped.Store(0)
		return
	}
	n := s.dropped.Load()
	if n == 0 || !last && time.Since(s.said) < spanReport {
		return
	}
	s.dropped.Add(-n)
	s.said = time.Now()
	s.log.Warn("spans of calls were dropped", "spans", n)
}

// post sends the spans in one export, and sends it again, as it is, after a
// failure that can pass. The telemetry service counts the call of a span once,
// however often the span comes. In a pause it drops the spans with no ask.
func (s *spanSender) post(spans []callSpan) {
	if s.now().Before(s.until) {
		return
	}
	body := exportOf(spans)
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
			s.until = s.now().Add(spanPause)
			s.unheld.Do(func() {
				s.log.Warn("no span is sent: the realm holds no /telemetry/write", "error", err)
			})
			return
		}
		s.log.Warn("the spans of calls were not sent", "spans", len(spans), "error", err)
		return
	}
}

// try makes one export, and says with an error whether another try can pass.
func (s *spanSender) try(body []byte) (again bool, err error) {
	req, err := http.NewRequestWithContext(s.ctx, http.MethodPost, "http://sealab/Traces", bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		var refused *Error
		return !errors.Is(err, context.Canceled) && !(errors.As(err, &refused) && refused.Code == NotFound), err
	}
	// Close alone leaves the rest of the answer to the transport, which reads
	// it after Close returns: the next span, sent at once, then finds the
	// connection in use and makes another.
	io.Copy(io.Discard, io.LimitReader(resp.Body, spanAnswerMax))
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
	sender *spanSender
	// service is the name of the service as its server knows it.
	service string
	// connection names the trace of the caller's task, and the Linker's span
	// of the connection that the call came on.
	connection TraceParent
}

type spannedCallKey struct{}

// around runs serve, which answers the call r of endpoint, and then queues the
// span of the call, with the facts that serve added to facts. A request with no
// spannedCall has no span.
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
			// The handler can leave a part of the body unread. The length that the caller stated then stands for the count.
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
		// A later Add to facts changes no pair below this length.
		c.sender.send(callSpan{spannedCall: c, endpoint: endpoint, trace: trace, began: began, ended: time.Now(), failed: failed,
			facts: facts.pairs, answered: answered{status: status, up: read, down: down}})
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
// OpenTelemetry has.
type answered struct {
	// status is the status of the answer, or 0 when none was sent.
	status int
	// up and down are the bytes of the body of the call and of the answer.
	up, down int64
}

// callSpan is what the span of one call states. It holds the plain facts of the
// call, and the sender makes the JSON of them.
type callSpan struct {
	spannedCall
	endpoint     string
	trace        TraceParent
	began, ended time.Time
	failed       bool
	facts        []Fact
	answered
}

// exportOf returns the spans as one export of OTLP in JSON, with one resource
// for each name of a service.
func exportOf(spans []callSpan) []byte {
	var names []string
	of := map[string][]any{}
	for _, sp := range spans {
		if _, seen := of[sp.service]; !seen {
			names = append(names, sp.service)
		}
		of[sp.service] = append(of[sp.service], sp.otlp())
	}
	resources := []any{}
	for _, name := range names {
		resources = append(resources, map[string]any{
			"resource":   map[string]any{"attributes": []any{strAttr("service.name", name)}},
			"scopeSpans": []any{map[string]any{"scope": map[string]any{"name": "sealab.service"}, "spans": of[name]}},
		})
	}
	// A map of texts and numbers has a form in JSON.
	body, _ := json.Marshal(map[string]any{"resourceSpans": resources})
	return body
}

// strAttr is one attribute of OTLP in JSON with a text as its value.
func strAttr(k, v string) map[string]any {
	return map[string]any{"key": k, "value": map[string]any{"stringValue": v}}
}

// otlp returns the span in the form of OTLP: a span of the trace of the call,
// below the span that trace names, with a link that marks the Linker's span of
// the connection. Each span has the link, whatever its parent: by the link
// alone the telemetry service counts the call for the caller of the connection.
func (c callSpan) otlp() map[string]any {
	num := func(k string, v int64) map[string]any {
		return map[string]any{"key": k, "value": map[string]any{"intValue": strconv.FormatInt(v, 10)}}
	}
	attrs := []any{}
	for _, f := range c.facts {
		attrs = append(attrs, strAttr(f.Key, f.Value))
	}
	// After the facts: a reader takes the last value of a key.
	if c.status != 0 {
		attrs = append(attrs, num("http.response.status_code", int64(c.status)))
	}
	attrs = append(attrs, num("http.request.body.size", c.up), num("http.response.body.size", c.down))
	span := map[string]any{
		"traceId":      c.trace.TraceID,
		"spanId":       NewSpanID(),
		"parentSpanId": c.trace.SpanID,
		"name":         c.endpoint,
		// The service serves the call: SPAN_KIND_SERVER.
		"kind":              2,
		"startTimeUnixNano": strconv.FormatInt(c.began.UnixNano(), 10),
		"endTimeUnixNano":   strconv.FormatInt(c.ended.UnixNano(), 10),
		"attributes":        attrs,
		"links": []any{map[string]any{
			"traceId":    c.connection.TraceID,
			"spanId":     c.connection.SpanID,
			"attributes": []any{map[string]any{"key": ConnectionLinkAttr, "value": map[string]any{"boolValue": true}}},
		}},
	}
	if c.failed {
		span["status"] = map[string]any{"code": 2}
	}
	return span
}
