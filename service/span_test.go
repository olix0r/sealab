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

// Each call of an endpoint on a connection with a first line sends one span,
// with its facts, linked to the Linker's span of the connection, whatever its
// parent, also when the answer is cut. A relayed call and a read of a description send none.
func TestEachCallOnALinedConnectionSendsASpan(t *testing.T) {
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
	h := Handler(Service{Name: "main.model", Description: "d", FirstLine: true, Endpoints: []Endpoint{
		{Name: "Ask", Description: "d", Call: Typed(func(ctx context.Context, _ struct{}) (struct{}, error) {
			FactsOf(ctx).Add("answer", "typed")
			return struct{}{}, nil
		})},
		{Name: "Flow", Description: "d", Call: stream(http.StatusOK, false)},
		{Name: "Fail", Description: "d", Call: stream(http.StatusInternalServerError, false)},
		{Name: "Cut", Description: "d", Call: stream(http.StatusOK, true)},
	}})
	socket := filepath.Join(shortDir(t), "s.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h, ErrorLog: slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)}
	go srv.Serve(ReadFirstLine(srv, time.Minute, spans)(ln))
	t.Cleanup(func() { srv.Close() })

	trace, connection := strings.Repeat("a", 32), strings.Repeat("b", 16)
	line := "sealab-call 1 /ab/cd main.model - 00-" + trace + "-" + connection + "-01\n"
	call := func(first, method, path string, headers ...string) {
		t.Helper()
		conn, err := net.Dial("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		io.WriteString(conn, first+method+" "+path+" HTTP/1.1\r\nHost: x\r\nConnection: close\r\nContent-Length: 0\r\n"+ScopeHeader+": /ab/cd\r\n"+strings.Join(headers, "")+"\r\n")
		if resp, err := http.ReadResponse(bufio.NewReader(conn), nil); err == nil {
			io.Copy(io.Discard, resp.Body)
		}
	}
	for _, path := range []string{"/Ask", "/Flow", "/Fail", "/Cut"} {
		call(line, "POST", path)
	}
	// The client's own trace context: its span is the parent, and the link
	// names the connection all the same.
	clientTrace, client := strings.Repeat("c", 32), strings.Repeat("d", 16)
	call(line, "POST", "/Ask", TraceHeader+": 00-"+clientTrace+"-"+client+"-01\r\n")
	call(line, "GET", "/")
	call("", "POST", "/main.model/Ask")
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
	h := Handler(Service{Name: "model", Description: "d", FirstLine: true, Endpoints: []Endpoint{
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
	socket := filepath.Join(shortDir(t), "s.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h, ErrorLog: slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)}
	go srv.Serve(ReadFirstLine(srv, time.Minute, spans)(ln))
	t.Cleanup(func() { srv.Close() })

	line := "sealab-call 1 /ab/cd model - 00-" + strings.Repeat("a", 32) + "-" + strings.Repeat("b", 16) + "-01\n"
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
		fmt.Fprintf(conn, "%sPOST /%s HTTP/1.1\r\nHost: x\r\nConnection: close\r\n%s\r\n%s: /ab/cd\r\n\r\n%s", line, c.path, c.framing, ScopeHeader, c.body)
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

// The still bound ends a connection with its call in progress. The span of a
// call whose answer had not begun then states no status and no bytes of an
// answer: a status that the endpoint sets later, and a part that it wrote but
// never sent, reach nobody. An answer that had begun keeps what it states.
func TestServeStatesNoAnswerForACallThatTheStillBoundEnded(t *testing.T) {
	stub := newTelemetryStub(t)
	spans := NewSpanSender(stub.socket, slog.New(slog.DiscardHandler))
	release := make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	h := Handler(Service{Name: "model", Description: "d", FirstLine: true, Endpoints: []Endpoint{
		{Name: "Quick", Description: "d", Call: Typed(func(context.Context, struct{}) (struct{}, error) { return struct{}{}, nil })},
		{Name: "Deaf", Description: "d", Call: Typed(func(context.Context, struct{}) (struct{}, error) {
			<-release
			return struct{}{}, nil
		})},
		{Name: "Heeds", Description: "d", Call: Typed(func(ctx context.Context, _ struct{}) (struct{}, error) {
			<-ctx.Done()
			return struct{}{}, ctx.Err()
		})},
		{Name: "Held", Description: "d", Call: Stream(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, "part")
			<-release
		}))},
		// The server writes "100 Continue" when this reads the body: that
		// is no answer.
		{Name: "Asked", Description: "d", Call: Stream(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			<-release
		}))},
		{Name: "Begun", Description: "d", Call: Stream(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, "part")
			http.NewResponseController(w).Flush()
			<-release
		}))},
		// Its first call on a connection is answered, and its second is not.
		{Name: "Again", Description: "d", Call: Stream(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.ContentLength > 0 {
				<-release
			}
		}))},
	}})
	socket := filepath.Join(shortDir(t), "s.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ReadFirstLine(srv, 300*time.Millisecond, spans)(ln))
	t.Cleanup(func() { srv.Close() })

	line := "sealab-call 1 /ab/cd model - 00-" + strings.Repeat("a", 32) + "-" + strings.Repeat("b", 16) + "-01\n"
	post := func(path, headers, body string) string {
		return "POST /" + path + " HTTP/1.1\r\nHost: x\r\n" + headers + "Content-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + body
	}
	var ended sync.WaitGroup
	// call sends each text in turn, after the answer to the one before it, and
	// reads the connection to its end.
	call := func(texts ...string) {
		conn, err := net.Dial("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		ended.Go(func() {
			defer conn.Close()
			r := bufio.NewReader(conn)
			for i, text := range texts {
				io.WriteString(conn, text)
				if i < len(texts)-1 {
					resp, err := http.ReadResponse(r, nil)
					if err != nil {
						t.Error(err)
						return
					}
					io.Copy(io.Discard, resp.Body)
				}
			}
			if _, err := io.Copy(io.Discard, r); err != nil {
				t.Errorf("the connection does not end: %v", err)
			}
		})
	}
	for _, path := range []string{"Deaf", "Heeds", "Held", "Begun"} {
		call(line + post(path, "", "{}"))
	}
	asked := post("Asked", "Expect: 100-continue\r\n", "{}")
	call(line+strings.TrimSuffix(asked, "{}"), "{}")
	call(line+post("Again", "", ""), post("Again", "", "{}"))
	// Each connection has ended before an endpoint that waits for release
	// returns.
	ended.Wait()
	free()
	want := []string{
		"model/Again - 2 0",
		"model/Again 200 0 0",
		"model/Asked - 2 0",
		"model/Begun 200 2 4",
		"model/Deaf - 2 0",
		"model/Heeds - 2 0",
		"model/Held - 2 0",
	}
	within(t, "the spans", func() bool { return len(stub.got()) >= len(want) })
	spans.Close()
	got := statedAnswers(t, stub.got())
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("the spans state %q, want %q", got, want)
	}
}
