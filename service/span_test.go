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
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// telemetryStub is a telemetry service at a realm socket. It keeps each body
// that it gets, and answers the statuses in order, and 200 after them.
type telemetryStub struct {
	socket   string
	mu       sync.Mutex
	statuses []int
	bodies   []string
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
		w.WriteHeader(status)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return s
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
		if err := json.Unmarshal([]byte(body), &export); err != nil || path != "/telemetry/write/Traces" {
			t.Fatalf("the export to %s is %s: %v", path, body, err)
		}
		sp := export.ResourceSpans[0].ScopeSpans[0].Spans[0]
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
	spans := NewSpanSender(stub.socket, slog.New(slog.DiscardHandler))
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
	within(t, "five spans", func() bool { return len(stub.got()) >= 5 })
	spans.Close()

	want := []string{}
	for _, c := range []string{"Ask answer=typed", "Cut answer=stream error", "Fail answer=stream error", "Flow answer=stream"} {
		name, rest, _ := strings.Cut(c, " ")
		want = append(want, "main.model/"+name+" "+trace+" "+connection+" "+trace+" "+connection+" "+ConnectionLinkAttr+" "+rest)
	}
	want = append(want, "main.model/Ask "+clientTrace+" "+client+" "+trace+" "+connection+" "+ConnectionLinkAttr+" answer=typed")
	slices.Sort(want)
	if got := sentSpans(t, stub.got()); !slices.Equal(got, want) {
		t.Errorf("the spans are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A span that the telemetry service does not take for the moment is sent again,
// as it is, so that the service counts it once. One that it refuses is not.
func TestASpanThatFailsIsSentAgain(t *testing.T) {
	stub := newTelemetryStub(t, http.StatusServiceUnavailable, http.StatusTooManyRequests, http.StatusOK, http.StatusBadRequest)
	var log bytes.Buffer
	spans := NewSpanSender(stub.socket, slog.New(slog.NewTextHandler(&log, nil)))
	spans.send([]byte("one"))
	spans.send([]byte("two"))
	within(t, "fourth try", func() bool { return len(stub.got()) >= 4 })
	spans.Close()
	var got []string
	for _, b := range stub.got() {
		got = append(got, strings.TrimPrefix(b, "/telemetry/write/Traces "))
	}
	if want := []string{"one", "one", "one", "two"}; !slices.Equal(got, want) {
		t.Errorf("the service got %q, want %q", got, want)
	}
	if n := strings.Count(log.String(), "was not sent"); n != 1 {
		t.Errorf("the log says %d times that a span was not sent, want once: %s", n, log.String())
	}
}

// The spans that wait have a bound: a span above it is dropped with a line, and
// a stop waits for them within its own bound.
func TestTheSpansThatWaitHaveABound(t *testing.T) {
	stub := newTelemetryStub(t)
	stub.hold = make(chan struct{})
	t.Cleanup(func() { close(stub.hold) })
	var log bytes.Buffer
	spans := NewSpanSender(stub.socket, slog.New(slog.NewTextHandler(&log, nil)))
	spans.send([]byte("first"))
	within(t, "first try", func() bool { return len(stub.got()) == 1 })
	for range spanQueue + 3 {
		spans.send([]byte("more"))
	}
	if n := strings.Count(log.String(), "dropped"); n != 3 {
		t.Errorf("the log says %d times that a span was dropped, want 3", n)
	}
	began := time.Now()
	spans.Close()
	if d := time.Since(began); d < spanDrain || d > spanDrain+2*time.Second {
		t.Errorf("Close took %v, want about %v", d, spanDrain)
	}
}

// A stop sends the spans that wait, before Close returns.
func TestAStopSendsTheSpansThatWait(t *testing.T) {
	stub := newTelemetryStub(t)
	stub.hold = make(chan struct{})
	spans := NewSpanSender(stub.socket, slog.New(slog.DiscardHandler))
	spans.send([]byte("first"))
	within(t, "first try", func() bool { return len(stub.got()) == 1 })
	// So many that a sender that only picks between a span and the stop does
	// not send them all by chance.
	const waiting = 40
	for range waiting {
		spans.send([]byte("more"))
	}
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		spans.Close()
	}()
	<-spans.stop
	close(stub.hold)
	<-closed
	if got := len(stub.got()); got != 1+waiting {
		t.Errorf("the service got %d spans, want %d", got, 1+waiting)
	}
}

// The span of a call states the status of the answer and the bytes of both bodies. For a body with a stated length that the handler leaves, it states that length. An answer that was cut before its status states none.
func TestTheSpanOfACallStatesItsStatusAndBytes(t *testing.T) {
	stub := newTelemetryStub(t)
	spans := NewSpanSender(stub.socket, slog.New(slog.DiscardHandler))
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
		want = append(want, "model/"+c.path+" "+states)
	}
	within(t, "the spans", func() bool { return len(stub.got()) >= len(want) })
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
		sp := export.ResourceSpans[0].ScopeSpans[0].Spans[0]
		of := map[string]string{}
		for _, a := range sp.Attributes {
			of[a.Key] = a.Value.IntValue
		}
		got = append(got, strings.Join([]string{sp.Name, cmp.Or(of["http.response.status_code"], "-"), of["http.request.body.size"], of["http.response.body.size"]}, " "))
	}
	return got
}

// The span of a call whose connection ended with no byte of the answer sent
// states no status and no bytes of an answer, whatever the endpoint wrote. It
// states the bytes of the call. An answer that went out keeps what it states.
func TestTheSpanOfAnUnansweredCallStatesNoAnswer(t *testing.T) {
	stub := newTelemetryStub(t)
	spans := NewSpanSender(stub.socket, slog.New(slog.DiscardHandler))
	h := Handler(Service{Name: "model", Description: "d", Endpoints: []Endpoint{
		{Name: "Held", Description: "d", Call: Stream(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, "part")
		}))},
		{Name: "Sent", Description: "d", Call: Stream(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, "part")
		}))},
	}})
	socket := serveSpanned(t, h, func(r *http.Request) (spannedCall, bool) {
		lost := strings.HasSuffix(r.URL.Path, "/Held")
		return spannedCall{sender: spans, service: "model", connection: testConnection, unanswered: func() bool { return lost }}, true
	})
	for _, path := range []string{"Held", "Sent"} {
		conn, err := net.Dial("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		fmt.Fprintf(conn, "POST /model/%s HTTP/1.1\r\nHost: x\r\nConnection: close\r\nContent-Length: 2\r\n%s: /ab/cd\r\n\r\n{}", path, ScopeHeader)
		io.Copy(io.Discard, conn)
	}
	want := []string{"model/Held - 2 0", "model/Sent 200 2 4"}
	within(t, "the spans", func() bool { return len(stub.got()) >= len(want) })
	spans.Close()
	got := statedAnswers(t, stub.got())
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("the spans state %q, want %q", got, want)
	}
}

// A sender reaches the telemetry service when the realm socket answers for the
// name, whatever the answer, unless it is not_found.
func TestReachesSaysWhetherTheRealmHoldsTheTelemetryService(t *testing.T) {
	for status, want := range map[int]bool{http.StatusOK: true, http.StatusServiceUnavailable: true, http.StatusNotFound: false} {
		stub := newTelemetryStub(t, status)
		spans := NewSpanSender(stub.socket, slog.New(slog.DiscardHandler))
		if got := spans.Reaches(); got != want {
			t.Errorf("Reaches is %v for a realm that answers %d, want %v", got, status, want)
		}
		spans.Close()
		if got := stub.got(); !slices.Equal(got, []string{"/telemetry/write "}) {
			t.Errorf("the realm was asked %q", got)
		}
	}
	spans := NewSpanSender(filepath.Join(shortDir(t), "none.sock"), slog.New(slog.DiscardHandler))
	defer spans.Close()
	if spans.Reaches() {
		t.Error("Reaches is true with no realm socket")
	}
}
