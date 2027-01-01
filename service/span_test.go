package service

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// telemetryStub is a Linker at a realm socket that switches each ask for
// /telemetry/write, and the telemetry service on that connection. It keeps each
// body that it gets, and answers the statuses in order, and 200 after them.
type telemetryStub struct {
	socket   string
	mu       sync.Mutex
	statuses []int
	bodies   []string
	// asks counts the connections of the realm socket, each with its ask.
	asks atomic.Int64
	// refusal, when it is not "", is the code with which the socket refuses an
	// ask, or "broken" for an end of the connection with no answer.
	refusal string
	// hold, when it is not nil, keeps each answer until it closes.
	hold chan struct{}
}

func newTelemetryStub(t *testing.T, statuses ...int) *telemetryStub {
	t.Helper()
	s := &telemetryStub{socket: filepath.Join(shortDir(t), "r.sock"), statuses: statuses}
	ln, err := net.Listen("unix", s.socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.bodies = append(s.bodies, r.URL.Path+" "+string(b))
		status := http.StatusOK
		if len(s.statuses) > 0 {
			status, s.statuses = s.statuses[0], s.statuses[1:]
		}
		hold := s.hold
		s.mu.Unlock()
		if hold != nil {
			<-hold
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		io.WriteString(w, "{}\n")
	})}
	go srv.Serve(askedListener{ln, s})
	t.Cleanup(func() { srv.Close() })
	return s
}

// askedListener gives each connection of a realm socket after the ask for
// /telemetry/write on it, and refuses any other request.
type askedListener struct {
	net.Listener
	stub *telemetryStub
}

func (l askedListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.stub.asks.Add(1)
	br := bufio.NewReader(c)
	r, err := http.ReadRequest(br)
	refusal := l.stub.refused()
	if err != nil || r.URL.Path != "/telemetry/write" || r.Header.Get("Upgrade") != upgrade || refusal != "" {
		if refusal != "" && refusal != "broken" {
			body := `{"code":"` + refusal + `","message":"refused"}`
			fmt.Fprintf(c, "HTTP/1.1 %d Refused\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", statuses[refusal], len(body), body)
		}
		// The server reads the end of the connection.
		c.Close()
		return c, nil
	}
	io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: "+upgrade+"\r\nSealab-Wire: h2c\r\n\r\n")
	return &switched{Conn: c, r: br}, nil
}

// refuse sets the refusal of the asks that follow.
func (s *telemetryStub) refuse(refusal string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refusal = refusal
}

func (s *telemetryStub) refused() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refusal
}

func (s *telemetryStub) got() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.bodies)
}

// within fails the test unless ok holds before 10 seconds.
func within(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no %s", what)
		}
	}
}

type sentSpan struct {
	Name, TraceID, ParentSpanID string
	Attributes                  []struct {
		Key   string
		Value struct{ StringValue string }
	}
	Links []struct {
		TraceID, SpanID string
		Attributes      []struct{ Key string }
	}
	Status struct{ Code int }
}

// sentSpans returns "name trace parent linktrace linkspan mark facts code" for
// each span that the stub got, in the order of the names.
func sentSpans(t *testing.T, bodies []string) []string {
	t.Helper()
	var out []string
	for _, b := range bodies {
		path, body, _ := strings.Cut(b, " ")
		var export struct {
			ResourceSpans []struct{ ScopeSpans []struct{ Spans []sentSpan } }
		}
		if err := json.Unmarshal([]byte(body), &export); err != nil || path != "/Traces" {
			t.Fatalf("the export to %s is %s: %v", path, body, err)
		}
		for _, res := range export.ResourceSpans {
			for _, sp := range res.ScopeSpans[0].Spans {
				line := sp.Name + " " + sp.TraceID + " " + sp.ParentSpanID
				for _, l := range sp.Links {
					line += " " + l.TraceID + " " + l.SpanID
					for _, a := range l.Attributes {
						line += " " + a.Key
					}
				}
				for _, a := range sp.Attributes {
					// The members of the answer have a test of their own.
					if !strings.HasPrefix(a.Key, "http.") {
						line += " " + a.Key + "=" + a.Value.StringValue
					}
				}
				if sp.Status.Code != 0 {
					line += " error"
				}
				out = append(out, line)
			}
		}
	}
	slices.Sort(out)
	return out
}

// serveSpanned serves h on a new socket, with each request that call says is of
// a connection given that spannedCall, and returns the socket.
func serveSpanned(t *testing.T, h http.Handler, call func(*http.Request) (spannedCall, bool)) string {
	t.Helper()
	socket := filepath.Join(shortDir(t), "s.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ErrorLog: slog.NewLogLogger(slog.DiscardHandler, slog.LevelError),
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c, ok := call(r); ok {
				r = r.WithContext(context.WithValue(r.Context(), spannedCallKey{}, c))
			}
			h.ServeHTTP(w, r)
		})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return socket
}

// testConnection is the Linker's span of a connection.
var testConnection = TraceParent{TraceID: strings.Repeat("a", 32), SpanID: strings.Repeat("b", 16), Flags: "01"}

// Each call of an endpoint that has a connection sends one span,
// with its facts, linked to the Linker's span of the connection, whatever its
// parent, also when the answer is cut. A call with no connection and a read of a
// description send none.
func TestEachCallWithAConnectionSendsASpan(t *testing.T) {
	stub := newTelemetryStub(t)
	spans := newSpanSender(stub.socket, slog.New(slog.DiscardHandler))
	stream := func(status int, cut bool) Call {
		return Stream(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			FactsOf(r.Context()).Add("answer", "stream")
			w.WriteHeader(status)
			io.WriteString(w, "part")
			if cut {
				panic(http.ErrAbortHandler)
			}
		}))
	}
	h := Handler(Service{Name: "main.model", Description: "d", Endpoints: []Endpoint{
		{Name: "Ask", Description: "d", Call: Typed(func(ctx context.Context, _ struct{}) (struct{}, error) {
			FactsOf(ctx).Add("answer", "typed")
			return struct{}{}, nil
		})},
		{Name: "Flow", Description: "d", Call: stream(http.StatusOK, false)},
		{Name: "Fail", Description: "d", Call: stream(http.StatusInternalServerError, false)},
		{Name: "Cut", Description: "d", Call: stream(http.StatusOK, true)},
	}})
	// A request with the header "Alone" has no connection.
	socket := serveSpanned(t, h, func(r *http.Request) (spannedCall, bool) {
		return spannedCall{sender: spans, service: "main.model", connection: testConnection}, r.Header.Get("Alone") == ""
	})

	trace, connection := testConnection.TraceID, testConnection.SpanID
	call := func(method, path string, headers ...string) {
		t.Helper()
		conn, err := net.Dial("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		io.WriteString(conn, method+" "+path+" HTTP/1.1\r\nHost: x\r\nConnection: close\r\nContent-Length: 0\r\n"+ScopeHeader+": /ab/cd\r\n"+strings.Join(headers, "")+"\r\n")
		if resp, err := http.ReadResponse(bufio.NewReader(conn), nil); err == nil {
			io.Copy(io.Discard, resp.Body)
		}
	}
	for _, path := range []string{"/Ask", "/Flow", "/Fail", "/Cut"} {
		call("POST", "/main.model"+path)
	}
	// The client's own trace context: its span is the parent, and the link
	// names the connection all the same.
	clientTrace, client := strings.Repeat("c", 32), strings.Repeat("d", 16)
	call("POST", "/main.model/Ask", TraceHeader+": 00-"+clientTrace+"-"+client+"-01\r\n")
	call("GET", "/main.model")
	call("POST", "/main.model/Ask", "Alone: 1\r\n")
	within(t, "five spans", func() bool { return len(sentSpans(t, stub.got())) >= 5 })
	spans.Close()

	want := []string{}
	for _, c := range []string{"Ask answer=typed", "Cut answer=stream error", "Fail answer=stream error", "Flow answer=stream"} {
		name, rest, _ := strings.Cut(c, " ")
		want = append(want, name+" "+trace+" "+connection+" "+trace+" "+connection+" "+ConnectionLinkAttr+" "+rest)
	}
	want = append(want, "Ask "+clientTrace+" "+client+" "+trace+" "+connection+" "+ConnectionLinkAttr+" answer=typed")
	slices.Sort(want)
	if got := sentSpans(t, stub.got()); !slices.Equal(got, want) {
		t.Errorf("the spans are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// spannedEnd ends one call of endpoint of a server of name that sends its
// spans with spans.
func spannedEnd(spans *spanSender, name, endpoint string) {
	r := httptest.NewRequest("POST", "/", nil)
	r = r.WithContext(context.WithValue(r.Context(), spannedCallKey{}, spannedCall{sender: spans, service: name, connection: testConnection}))
	around(httptest.NewRecorder(), r, endpoint, &Facts{}, func(http.ResponseWriter) {})
}

// namedSpans returns "service/endpoint" for each span of one body that the stub
// got, and fails for a span that ends after end.
func namedSpans(t *testing.T, body string, end time.Time) []string {
	t.Helper()
	_, body, _ = strings.Cut(body, " ")
	var export struct {
		ResourceSpans []struct {
			Resource struct {
				Attributes []struct{ Value struct{ StringValue string } }
			}
			ScopeSpans []struct {
				Spans []struct{ Name, EndTimeUnixNano string }
			}
		}
	}
	if err := json.Unmarshal([]byte(body), &export); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, res := range export.ResourceSpans {
		for _, sp := range res.ScopeSpans[0].Spans {
			if at, err := strconv.ParseInt(sp.EndTimeUnixNano, 10, 64); err != nil || at > end.UnixNano() {
				t.Errorf("the span %s ends at %s, after its call", sp.Name, sp.EndTimeUnixNano)
			}
			out = append(out, res.Resource.Attributes[0].Value.StringValue+"/"+sp.Name)
		}
	}
	return out
}

// held makes the stub keep each answer until the returned function runs.
func (s *telemetryStub) held() (release func()) {
	hold := make(chan struct{})
	s.mu.Lock()
	s.hold = hold
	s.mu.Unlock()
	return sync.OnceFunc(func() { close(hold) })
}

// lockedLog is a log that a test reads while a sender writes it.
type lockedLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// dropped returns the counts of the lines that count dropped spans.
func (l *lockedLog) dropped() []string {
	var out []string
	for line := range strings.Lines(l.String()) {
		if strings.Contains(line, "dropped") {
			_, n, _ := strings.Cut(strings.TrimSpace(line), "spans=")
			out = append(out, n)
		}
	}
	return out
}

// The spans that wait go in one export, up to spanBatch of them, each below the
// name of its service, with the time at which its call ended.
func TestABurstOfCallsGoesInFewExports(t *testing.T) {
	stub := newTelemetryStub(t)
	release := stub.held()
	spans := newSpanSender(stub.socket, slog.New(slog.DiscardHandler))
	spannedEnd(spans, "a", "first")
	within(t, "first try", func() bool { return len(stub.got()) == 1 })
	want := []string{"a/first"}
	for i := range 2*spanBatch + 1 {
		name := []string{"a", "b"}[i%2]
		spannedEnd(spans, name, strconv.Itoa(i))
		want = append(want, name+"/"+strconv.Itoa(i))
	}
	ended := time.Now()
	time.Sleep(10 * time.Millisecond)
	release()
	spans.Close()
	var got []string
	for _, b := range stub.got() {
		in := namedSpans(t, b, ended)
		if len(in) > spanBatch {
			t.Errorf("an export holds %d spans, above %d", len(in), spanBatch)
		}
		got = append(got, in...)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the spans are %q, want %q", got, want)
	}
	if n := len(stub.got()); n != 4 {
		t.Errorf("%d spans went in %d exports, want 4", len(want), n)
	}
}

// An export of spanBatch spans of the most facts is below the bound of the
// intake of the telemetry service, telemetry.MaxExport.
func TestABatchOfTheLongestSpansFitsAnExport(t *testing.T) {
	stub := newTelemetryStub(t)
	release := stub.held()
	spans := newSpanSender(stub.socket, slog.New(slog.DiscardHandler))
	spannedEnd(spans, "model", "first")
	within(t, "first try", func() bool { return len(stub.got()) == 1 })
	for range spanBatch {
		r := httptest.NewRequest("POST", "/", nil)
		r = r.WithContext(context.WithValue(r.Context(), spannedCallKey{}, spannedCall{sender: spans, service: strings.Repeat("s", 256), connection: testConnection}))
		facts := &Facts{}
		for i := range maxFacts {
			facts.Add(fmt.Sprintf("k%d", i), strings.Repeat("v", maxFactValue))
		}
		around(httptest.NewRecorder(), r, strings.Repeat("e", 256), facts, func(http.ResponseWriter) {})
	}
	release()
	spans.Close()
	got := stub.got()
	if len(got) != 2 || len(got[1]) > 1<<20 {
		t.Errorf("%d exports, the last of %d bytes, want 2 with at most 1 MiB", len(got), len(got[len(got)-1]))
	}
}

// The end of a call makes no JSON of its span: the sender does that, after the
// answer can leave.
func TestTheEndOfACallDoesNotEncodeItsSpan(t *testing.T) {
	stub := newTelemetryStub(t)
	release := stub.held()
	spans := newSpanSender(stub.socket, slog.New(slog.DiscardHandler))
	defer spans.Close()
	defer release()
	spannedEnd(spans, "model", "first")
	within(t, "first try", func() bool { return len(stub.got()) == 1 })
	r := httptest.NewRequest("POST", "/", nil)
	spanned := r.WithContext(context.WithValue(r.Context(), spannedCallKey{}, spannedCall{sender: spans, service: "model", connection: testConnection}))
	w, facts, serve := httptest.NewRecorder(), &Facts{}, func(http.ResponseWriter) {}
	facts.Add("tokens", "12")
	plain := testing.AllocsPerRun(100, func() { around(w, r, "Ask", facts, serve) })
	with := testing.AllocsPerRun(100, func() { around(w, spanned, "Ask", facts, serve) })
	// The JSON of one span takes about 80 allocations.
	if with-plain > 20 {
		t.Errorf("a span adds %v allocations to the end of its call", with-plain)
	}
}

// A span that the telemetry service does not take for the moment is sent again,
// as it is, so that the service counts it once. One that it refuses is not.
func TestASpanThatFailsIsSentAgain(t *testing.T) {
	stub := newTelemetryStub(t, http.StatusServiceUnavailable, http.StatusTooManyRequests, http.StatusOK, http.StatusBadRequest)
	var log bytes.Buffer
	spans := newSpanSender(stub.socket, slog.New(slog.NewTextHandler(&log, nil)))
	spannedEnd(spans, "model", "one")
	within(t, "first try", func() bool { return len(stub.got()) >= 1 })
	spannedEnd(spans, "model", "two")
	within(t, "fourth try", func() bool { return len(stub.got()) >= 4 })
	spans.Close()
	got := stub.got()
	if len(got) != 4 || got[0] != got[1] || got[0] != got[2] ||
		!slices.Equal(namedSpans(t, got[0], time.Now()), []string{"model/one"}) || !slices.Equal(namedSpans(t, got[3], time.Now()), []string{"model/two"}) {
		t.Errorf("the service got %q, want one three times and then two", got)
	}
	if n := strings.Count(log.String(), "were not sent"); n != 1 {
		t.Errorf("the log says %d times that spans were not sent, want once: %s", n, log.String())
	}
}

// The spans that follow one go on its connection, so that they make no ask.
// The telemetry service answers each with a body.
func TestTheSpansGoOnOneConnection(t *testing.T) {
	stub := newTelemetryStub(t)
	spans := newSpanSender(stub.socket, slog.New(slog.DiscardHandler))
	const sent = 5
	for i := range sent {
		spannedEnd(spans, "model", "Ask")
		within(t, "span", func() bool { return len(stub.got()) > i })
	}
	spans.Close()
	if n := stub.asks.Load(); n != 1 {
		t.Errorf("%d exports made %d asks, want 1", sent, n)
	}
}

// A span that finds the queue full is dropped. One line gives the count of the
// dropped spans, at most one in spanReport and one at the stop.
func TestAFullQueueIsOneLineWithTheCount(t *testing.T) {
	stub := newTelemetryStub(t)
	log := &lockedLog{}
	spans := newSpanSender(stub.socket, slog.New(slog.NewTextHandler(log, nil)))
	fill := func(above int) {
		t.Helper()
		release, before := stub.held(), len(stub.got())
		defer release()
		spannedEnd(spans, "model", "Ask")
		within(t, "a held export", func() bool { return len(stub.got()) > before })
		for range spanQueue + above {
			spannedEnd(spans, "model", "Ask")
		}
		if n := len(log.dropped()); n > 1 {
			t.Errorf("the calls wrote %d lines", n)
		}
		release()
		// The held export and those of the queue.
		within(t, "the exports", func() bool { return len(stub.got()) == before+1+spanQueue/spanBatch })
	}
	fill(3)
	within(t, "the line", func() bool { return slices.Equal(log.dropped(), []string{"3"}) })
	fill(2)
	if got := log.dropped(); !slices.Equal(got, []string{"3"}) {
		t.Errorf("before the stop the lines count %q, want 3 alone", got)
	}
	spans.Close()
	if got := log.dropped(); !slices.Equal(got, []string{"3", "2"}) {
		t.Errorf("the lines count %q, want 3 and 2", got)
	}
}

// A stop waits for the spans that wait within its bound, and counts those that
// it drops.
func TestAStopHasABound(t *testing.T) {
	stub := newTelemetryStub(t)
	release := stub.held()
	t.Cleanup(release)
	log := &lockedLog{}
	spans := newSpanSender(stub.socket, slog.New(slog.NewTextHandler(log, nil)))
	spannedEnd(spans, "model", "Ask")
	within(t, "first try", func() bool { return len(stub.got()) == 1 })
	for range spanQueue {
		spannedEnd(spans, "model", "Ask")
	}
	began := time.Now()
	spans.Close()
	if d := time.Since(began); d < spanDrain || d > spanDrain+2*time.Second {
		t.Errorf("Close took %v, want about %v", d, spanDrain)
	}
	if got, want := log.dropped(), []string{strconv.Itoa(spanQueue)}; !slices.Equal(got, want) {
		t.Errorf("the lines count %q, want %q", got, want)
	}
}

// A stop sends the spans that wait, before Close returns.
func TestAStopSendsTheSpansThatWait(t *testing.T) {
	stub := newTelemetryStub(t)
	release := stub.held()
	spans := newSpanSender(stub.socket, slog.New(slog.DiscardHandler))
	spannedEnd(spans, "model", "Ask")
	within(t, "first try", func() bool { return len(stub.got()) == 1 })
	// More than one export holds.
	const waiting = 2*spanBatch + 1
	for range waiting {
		spannedEnd(spans, "model", "Ask")
	}
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		spans.Close()
	}()
	<-spans.stop
	release()
	<-closed
	if got := len(sentSpans(t, stub.got())); got != 1+waiting {
		t.Errorf("the service got %d spans, want %d", got, 1+waiting)
	}
}

// The span of a call states the status of the answer and the bytes of both bodies. For a body with a stated length that the handler leaves, it states that length. An answer that was cut before its status states none.
func TestTheSpanOfACallStatesItsStatusAndBytes(t *testing.T) {
	stub := newTelemetryStub(t)
	spans := newSpanSender(stub.socket, slog.New(slog.DiscardHandler))
	h := Handler(Service{Name: "model", Description: "d", Endpoints: []Endpoint{
		{Name: "Ask", Description: "d", Call: Typed(func(context.Context, struct{}) (struct{}, error) { return struct{}{}, nil })},
		{Name: "Lost", Description: "d", Call: Typed(func(context.Context, struct{}) (struct{}, error) {
			return struct{}{}, Errorf(NotFound, "no such thing")
		})},
		{Name: "Deaf", Description: "d", Call: Stream(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, "two ")
			http.NewResponseController(w).Flush()
			io.WriteString(w, "parts")
		}))},
		{Name: "Gone", Description: "d", Call: Stream(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic(http.ErrAbortHandler)
		}))},
		{Name: "Torn", Description: "d", Call: Stream(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		}))},
	}})
	socket := serveSpanned(t, h, func(*http.Request) (spannedCall, bool) {
		return spannedCall{sender: spans, service: "model", connection: testConnection}, true
	})

	var want []string
	for _, c := range []struct{ path, framing, body, states string }{
		{"Ask", "Content-Length: 4", "{  }", "200 4 3"},
		{"Ask", "Transfer-Encoding: chunked", "2\r\n{}\r\n0\r\n\r\n", "200 2 3"},
		{"Lost", "Content-Length: 2", "{}", "404 2 -"},
		{"Deaf", "Content-Length: 5", "hello", "200 5 9"},
		{"Gone", "Content-Length: 0", "", "- 0 0"},
		{"Torn", "Content-Length: 0", "", "200 0 0"},
	} {
		conn, err := net.Dial("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		fmt.Fprintf(conn, "POST /model/%s HTTP/1.1\r\nHost: x\r\nConnection: close\r\n%s\r\n%s: /ab/cd\r\n\r\n%s", c.path, c.framing, ScopeHeader, c.body)
		states := c.states
		if resp, err := http.ReadResponse(bufio.NewReader(conn), nil); err == nil {
			n, _ := io.Copy(io.Discard, resp.Body)
			states = strings.Replace(states, " -", " "+strconv.FormatInt(n, 10), 1)
		}
		want = append(want, c.path+" "+states)
	}
	within(t, "the spans", func() bool { return len(statedAnswers(t, stub.got())) >= len(want) })
	spans.Close()

	got := statedAnswers(t, stub.got())
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the spans state %q, want %q", got, want)
	}
}

// statedAnswers returns "name status up down" for each span that the stub got,
// with "-" for a span that states no status.
func statedAnswers(t *testing.T, bodies []string) []string {
	t.Helper()
	var got []string
	for _, b := range bodies {
		_, body, _ := strings.Cut(b, " ")
		var export struct {
			ResourceSpans []struct {
				ScopeSpans []struct {
					Spans []struct {
						Name       string
						Attributes []struct {
							Key   string
							Value struct{ IntValue string }
						}
					}
				}
			}
		}
		if err := json.Unmarshal([]byte(body), &export); err != nil {
			t.Fatal(err)
		}
		for _, sp := range export.ResourceSpans[0].ScopeSpans[0].Spans {
			of := map[string]string{}
			for _, a := range sp.Attributes {
				of[a.Key] = a.Value.IntValue
			}
			got = append(got, strings.Join([]string{sp.Name, cmp.Or(of["http.response.status_code"], "-"), of["http.request.body.size"], of["http.response.body.size"]}, " "))
		}
	}
	return got
}

// oneSpan is an export of one span, which a test gives to post itself while
// the queue of the sender is empty.
var oneSpan = []callSpan{{spannedCall: spannedCall{service: "model", connection: testConnection}, endpoint: "Ask"}}

// After an ask that is answered not_found, the sender makes no ask for
// spanPause, says once that the realm holds no /telemetry/write, and writes no
// line for the spans that it drops. The ask that follows sees a later bind.
func TestARealmWithNoTelemetryIsAskedAgainAfterThePause(t *testing.T) {
	stub := newTelemetryStub(t)
	stub.refuse(string(NotFound))
	log := &lockedLog{}
	spans := newSpanSender(stub.socket, slog.New(slog.NewTextHandler(log, nil)))
	defer spans.Close()
	at := time.Unix(0, 0)
	spans.now = func() time.Time { return at }
	post := func(after time.Duration, asks int64) {
		t.Helper()
		at = at.Add(after)
		spans.post(oneSpan)
		if n := stub.asks.Load(); n != asks {
			t.Fatalf("%v later there are %d asks, want %d", after, n, asks)
		}
	}
	post(0, 1)
	post(0, 1)
	post(spanPause-time.Nanosecond, 1)
	// A queue that is full in the pause has no line either.
	spans.dropped.Add(3)
	spans.report(true)
	post(time.Nanosecond, 2)
	stub.refuse("")
	post(spanPause-time.Nanosecond, 2)
	post(time.Nanosecond, 3)
	if got := stub.got(); len(got) != 1 {
		t.Errorf("the service got %q, want the one export after the bind", got)
	}
	if n := strings.Count(log.String(), "\n"); n != 1 || !strings.Contains(log.String(), "holds no /telemetry/write") {
		t.Errorf("the log is %q, want the one line of the missing service", log.String())
	}
}

// An ask that fails for another reason than not_found is tried again, and the
// next export asks again. So does an export after a 404 of the telemetry
// service itself.
func TestOnlyNotFoundStartsThePause(t *testing.T) {
	for _, refusal := range []string{string(Unavailable), "broken"} {
		stub := newTelemetryStub(t)
		stub.refuse(refusal)
		spans := newSpanSender(stub.socket, slog.New(slog.DiscardHandler))
		for i := 1; i <= 2; i++ {
			spans.post(oneSpan)
			if n, want := stub.asks.Load(), int64(i*(len(spanWaits)+1)); n != want {
				t.Errorf("%s: %d exports made %d asks, want %d", refusal, i, n, want)
			}
		}
		spans.Close()
	}
	stub := newTelemetryStub(t, http.StatusNotFound)
	spans := newSpanSender(stub.socket, slog.New(slog.DiscardHandler))
	defer spans.Close()
	spans.post(oneSpan)
	spans.post(oneSpan)
	if n := len(stub.got()); n != 2 {
		t.Errorf("the service got %d exports, want 2", n)
	}
}
