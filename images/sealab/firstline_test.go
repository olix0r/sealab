package sealab

import (
	"bufio"
	"encoding/json"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

const (
	lineTrace   = "00-11111111111111111111111111111111-2222222222222222-01"
	clientTrace = "00-33333333333333333333333333333333-4444444444444444-01"
)

// handed is a connection to s, as the Linker hands it to a task: line is
// written, and the requests of the task follow.
type handed struct {
	net.Conn
	r *bufio.Reader
}

func (s *served) hand(t *testing.T, line string) *handed {
	t.Helper()
	c, err := net.Dial("unix", s.socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(c, line); err != nil {
		t.Fatal(err)
	}
	return &handed{c, bufio.NewReader(c)}
}

// ask sends one request on the connection, with the header lines, and gives
// the status and the body.
func (h *handed) ask(t *testing.T, method, path, headers string) (int, string) {
	t.Helper()
	body := ""
	if method == "POST" {
		body = "{}"
	}
	if _, err := io.WriteString(h, method+" "+path+" HTTP/1.1\r\nHost: sealab\r\n"+headers+
		"Content-Length: "+map[string]string{"": "0", "{}": "2"}[body]+"\r\n\r\n"+body); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(h.r, nil)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

func TestServeSaysThatItReadsTheFirstLine(t *testing.T) {
	s := serve(t, ``)
	_, _, body := s.do(t, "GET", "/graph", "")
	if got := decode(t, body)["first_line"]; got != 1.0 {
		t.Errorf("first_line is %v, want 1", got)
	}
}

// On a connection with a first line, the line gives the caller of each
// request, whatever a header says, and the service and the part below it
// stand before each path.
func TestServeTakesTheCallerAndThePathFromTheFirstLine(t *testing.T) {
	s := serve(t, ``)
	h := s.hand(t, "sealab-call 1 /aaaa graph - "+lineTrace+"\n")
	for _, headers := range []string{"Sealab-Realm: /forged\r\n", ""} {
		status, body := h.ask(t, "POST", "/Who", headers)
		if status != 200 || decode(t, body)["caller"] != "/aaaa" {
			t.Errorf("Who with %q: %d %s", headers, status, body)
		}
	}
	if status, body := h.ask(t, "GET", "/", ""); status != 200 || decode(t, body)["service"] != "graph" {
		t.Errorf("GET /: %d %s", status, body)
	}
	below := s.hand(t, "sealab-call 1 /aaaa graph Rest "+lineTrace+"\n")
	if status, body := below.ask(t, "POST", "/a/b", ""); status != 200 || decode(t, body)["rest"] != "a/b" {
		t.Errorf("below Rest: %d %s", status, body)
	}
	other := s.hand(t, "sealab-call 1 /aaaa other - "+lineTrace+"\n")
	if status, body := other.ask(t, "POST", "/Who", ""); status != 404 {
		t.Errorf("a line that names another service: %d %s", status, body)
	}
}

// A request with exactly one valid trace context is in the client's trace, and
// any other is in the trace of the line.
func TestServeTakesTheTraceFromTheFirstLine(t *testing.T) {
	exports := make(chan string, 8)
	otlp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		exports <- string(b)
	}))
	defer otlp.Close()
	_, port, _ := net.SplitHostPort(otlp.Listener.Addr().String())
	s := serve(t, ``, "OTLP_PORT="+port)
	h := s.hand(t, "sealab-call 1 /aaaa graph - "+lineTrace+"\n")
	one := "traceparent: " + clientTrace + "\r\n"
	for _, c := range []struct{ what, headers, parent string }{
		{"no context", "", "2222222222222222"},
		{"the client's", one, "4444444444444444"},
		{"two", one + one, "2222222222222222"},
		{"an invalid one", "traceparent: nothing\r\n", "2222222222222222"},
	} {
		if status, body := h.ask(t, "POST", "/Who", c.headers); status != 200 {
			t.Fatalf("%s: %d %s", c.what, status, body)
		}
		select {
		case got := <-exports:
			if !strings.Contains(got, `"parentSpanId": "`+c.parent+`"`) {
				t.Errorf("%s: the span is not below %s: %s", c.what, c.parent, got)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: no span", c.what)
		}
	}
}

// A connection whose first line is not one of sealab gets no answer.
func TestServeEndsAConnectionWithABadFirstLine(t *testing.T) {
	s := serve(t, ``)
	for _, line := range []string{
		"sealab-call 2 /aaaa graph - " + lineTrace + "\n",
		"sealab-call 1 /aaaa graph " + lineTrace + "\n",
		"sealab-call 1 aaaa graph - " + lineTrace + "\n",
		"sealab-call 1 /aaaa  - " + lineTrace + "\n",
		"sealab-call 1 /aaaa graph - nothing\n",
		"sealab-call 1 /aaaa graph " + strings.Repeat("a", 4096) + " " + lineTrace + "\n",
	} {
		h := s.hand(t, line)
		io.WriteString(h, "GET / HTTP/1.1\r\nHost: sealab\r\nSealab-Realm: /\r\n\r\n")
		got, _ := io.ReadAll(h.r)
		if len(got) != 0 {
			t.Errorf("%.60q: answered %.100q", line, got)
		}
	}
}

// Only the first line of a connection is one: a later one does not give the
// connection another caller.
func TestServeTakesNoLineAfterARequest(t *testing.T) {
	s := serve(t, ``)
	h := s.hand(t, "")
	if status, body := h.ask(t, "POST", "/graph/Who", "Sealab-Realm: /bbbb\r\n"); status != 200 {
		t.Fatalf("a relayed request: %d %s", status, body)
	}
	io.WriteString(h, "sealab-call 1 /aaaa graph - "+lineTrace+"\n")
	io.WriteString(h, "POST /Who HTTP/1.1\r\nHost: sealab\r\nContent-Length: 2\r\n\r\n{}")
	got, _ := io.ReadAll(h.r)
	if strings.Contains(string(got), "/aaaa") {
		t.Errorf("a line after a request named the caller: %q", got)
	}
}

// No Linker reads the path of a handed connection, so the module refuses the
// part below an endpoint that the Linker refuses.
func TestServeRefusesAHandedRestThatTheLinkerRefuses(t *testing.T) {
	s := serve(t, ``)
	for _, rest := range []string{"a%20b", "%2e%2e", "a/b%", "a\x01b", "a\tb", "a\x7fb", "a\u0085b"} {
		h := s.hand(t, "sealab-call 1 /aaaa graph - "+lineTrace+"\n")
		status, body := h.ask(t, "POST", "/Rest/"+rest, "")
		if status != 404 || decode(t, body)["code"] != "not_found" {
			t.Errorf("%q: %d %s", rest, status, body)
		}
	}
}

// A read of a negative size is a read to the end of the connection, past the
// bound of a body.
func TestServeRefusesAChunkOfANegativeSize(t *testing.T) {
	s := serve(t, ``)
	h := s.hand(t, "sealab-call 1 /aaaa graph - "+lineTrace+"\n")
	io.WriteString(h, "POST /Who HTTP/1.1\r\nHost: sealab\r\nTransfer-Encoding: chunked\r\n\r\n-1\r\n{}")
	resp, err := http.ReadResponse(h.r, nil)
	if err != nil {
		t.Fatalf("no answer while the connection is open: %v", err)
	}
	defer resp.Body.Close()
	if b, _ := io.ReadAll(resp.Body); resp.StatusCode != 400 || decode(t, string(b))["code"] != "invalid_argument" {
		t.Errorf("%d %s", resp.StatusCode, b)
	}
}

// service/testdata/paths.json is the one list of the paths that the Linker's
// relay passes and refuses, each as a task writes it on a handed connection.
// The module refuses each that the relay refuses.
func TestServeTakesThePathsThatTheRelayTakes(t *testing.T) {
	data, err := os.ReadFile("../../service/testdata/paths.json")
	if err != nil {
		t.Fatal(err)
	}
	var paths []struct {
		Path   string
		Passes bool
	}
	if err := json.Unmarshal(data, &paths); err != nil {
		t.Fatal(err)
	}
	s := serve(t, ``)
	for _, c := range paths {
		h := s.hand(t, "sealab-call 1 /aaaa graph - "+lineTrace+"\n")
		status, _ := h.ask(t, "POST", c.Path, "")
		if refused := status == 400 || status == 404; c.Passes && status != 200 || !c.Passes && !refused {
			t.Errorf("%q answers %d, and passes is %t", c.Path, status, c.Passes)
		}
	}
}

// A target that does not start with "/" would go on from the part of the line,
// past what the caller's bind names.
func TestServeRefusesATargetThatIsNoPath(t *testing.T) {
	s := serve(t, ``)
	h := s.hand(t, "sealab-call 1 /aaaa graph Re "+lineTrace+"\n")
	if status, body := h.ask(t, "POST", "st/a", ""); status != 404 {
		t.Errorf("%d %s", status, body)
	}
}

// http.server takes a request of HTTP/0.9, which has no header.
func TestServeRefusesARequestOfHTTP09(t *testing.T) {
	s := serve(t, ``)
	for _, line := range []string{"sealab-call 1 /aaaa graph - " + lineTrace + "\n", ""} {
		for _, request := range []string{"GET /graph\r\n\r\n", "GET /graph HTTP/0.9\r\n\r\n", "POST  /graph/Who HTTP/1.1\r\n\r\n"} {
			h := s.hand(t, line+request)
			got, err := io.ReadAll(h.r)
			if err != nil {
				t.Errorf("%q: %v", line+request, err)
			}
			if !strings.Contains(string(got), "400") || strings.Contains(string(got), `"caller"`) || strings.Contains(string(got), `"service"`) {
				t.Errorf("%q: answered %q", line+request, got)
			}
		}
	}
	if log := s.log(); strings.Contains(log, "Traceback") {
		t.Errorf("the program wrote %s", log)
	}
}

// The calls on one connection run one after the other, in their order.
func TestServeRunsTheCallsOfAConnectionInOrder(t *testing.T) {
	s := serve(t, ``)
	line := "sealab-call 1 /aaaa graph - " + lineTrace + "\n"
	h := s.hand(t, line)
	request := func(endpoint string) string {
		return "POST /" + endpoint + " HTTP/1.1\r\nHost: sealab\r\nContent-Length: 2\r\n\r\n{}"
	}
	io.WriteString(h, request("Block")+request("Who"))
	h.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	if b, err := h.r.Peek(1); err == nil {
		t.Fatalf("an answer %q before the first call ended", b)
	}
	if status, body := s.hand(t, line).ask(t, "POST", "/Release", ""); status != 200 {
		t.Fatalf("Release: %d %s", status, body)
	}
	// A reader keeps the error of its deadline: read the answers anew.
	h.SetReadDeadline(time.Now().Add(10 * time.Second))
	h.r = bufio.NewReader(h.Conn)
	for _, want := range []string{"blocked", "caller"} {
		resp, err := http.ReadResponse(h.r, nil)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		if _, ok := decode(t, string(b))[want]; !ok {
			t.Errorf("the answer is %s, want the one with %q", b, want)
		}
	}
}

// A connection with no call in progress ends after _CONN_TIMEOUT.
func TestServeEndsAHandedConnectionWithNoCall(t *testing.T) {
	s := serve(t, ``, "CONN_TIMEOUT=1")
	line := "sealab-call 1 /aaaa graph - " + lineTrace + "\n"
	for _, after := range []string{"", "POST /Who HTTP/1.1\r\nHost: sealab\r\nContent-Length: 2\r\n\r\n{}"} {
		h := s.hand(t, line+after)
		if _, err := io.ReadAll(h.r); err != nil {
			t.Errorf("after %q the connection does not end: %v", after, err)
		}
	}
}

// A call in which no byte passes ends after _STILL_TIMEOUT, though its
// function runs on.
func TestServeEndsAHandedCallThatStandsStill(t *testing.T) {
	s := serve(t, ``, "STILL_TIMEOUT=1")
	h := s.hand(t, "sealab-call 1 /aaaa graph - "+lineTrace+"\n")
	io.WriteString(h, "POST /Block HTTP/1.1\r\nHost: sealab\r\nContent-Length: 2\r\n\r\n{}")
	got, err := io.ReadAll(h.r)
	if err != nil || len(got) != 0 {
		t.Errorf("the connection reads %q, %v, want its end with no answer", got, err)
	}
	// The function ends, and its answer goes nowhere with no traceback.
	s.hand(t, "sealab-call 1 /aaaa graph - "+lineTrace+"\n").ask(t, "POST", "/Release", "")
	time.Sleep(300 * time.Millisecond)
	if log := s.log(); strings.Contains(log, "Traceback") {
		t.Errorf("the program wrote %s", log)
	}
}

// The span of a call on a handed connection states the answer's status and the
// bytes of both bodies, as the relay counts them, and links the Linker's span of
// the connection. A call that the Linker relays states none: the Linker states
// that call.
func TestServeStatesAHandedCallsStatusAndBytesAndLinksItsConnection(t *testing.T) {
	exports := make(chan string, 8)
	otlp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		exports <- string(b)
	}))
	defer otlp.Close()
	_, port, _ := net.SplitHostPort(otlp.Listener.Addr().String())
	s := serve(t, ``, "OTLP_PORT="+port)
	next := func(what string) exportedSpan {
		t.Helper()
		select {
		case got := <-exports:
			var e struct {
				ResourceSpans []struct {
					ScopeSpans []struct{ Spans []exportedSpan }
				}
			}
			if err := json.Unmarshal([]byte(got), &e); err != nil {
				t.Fatalf("%s: %s: %v", what, got, err)
			}
			return e.ResourceSpans[0].ScopeSpans[0].Spans[0]
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: no span", what)
			return exportedSpan{}
		}
	}
	h := s.hand(t, "sealab-call 1 /aaaa graph - "+lineTrace+"\n")
	for _, c := range []struct {
		what, path string
		status     int
		failed     bool
	}{
		{"an answer", "/Who", 200, false},
		// The relay says no error for a status below 500.
		{"a refusal", "/Refuse", 409, false},
		{"a failure", "/Boom", 500, true},
	} {
		if c.status != 200 {
			// An error answer ends the connection.
			h = s.hand(t, "sealab-call 1 /aaaa graph - "+lineTrace+"\n")
		}
		status, body := h.ask(t, "POST", c.path, "traceparent: "+clientTrace+"\r\n")
		if status != c.status {
			t.Fatalf("%s: %d %s", c.what, status, body)
		}
		sp := next(c.what)
		want := map[string]string{
			"http.response.status_code": strconv.Itoa(c.status),
			"http.request.body.size":    "2",
			"http.response.body.size":   strconv.Itoa(len(body)),
		}
		got := map[string]string{}
		for _, a := range sp.Attributes {
			if _, ok := want[a.Key]; ok {
				got[a.Key] = a.Value.IntValue
			}
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s: the span states %v, want %v", c.what, got, want)
		}
		if failed := sp.Status.Code == 2; failed != c.failed {
			t.Errorf("%s: the span has the error %v, want %v", c.what, failed, c.failed)
		}
		if len(sp.Links) != 1 || sp.Links[0].TraceID != strings.Split(lineTrace, "-")[1] || sp.Links[0].SpanID != strings.Split(lineTrace, "-")[2] ||
			len(sp.Links[0].Attributes) != 1 || sp.Links[0].Attributes[0].Key != service.ConnectionLinkAttr {
			t.Errorf("%s: the links are %+v", c.what, sp.Links)
		}
	}
	s.do(t, "POST", "/graph/Who", "{}")
	if sp := next("a relayed call"); len(sp.Links) != 0 || len(sp.Attributes) != 0 {
		t.Errorf("a relayed call: the span has the links %+v and the attributes %+v", sp.Links, sp.Attributes)
	}
}

// The still bound ends a connection with its call in progress, so no answer
// goes: the span of the call states no status and no bytes of an answer.
func TestServeStatesNoAnswerForACallThatTheStillBoundEnded(t *testing.T) {
	exports := make(chan string, 8)
	otlp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		exports <- string(b)
	}))
	defer otlp.Close()
	_, port, _ := net.SplitHostPort(otlp.Listener.Addr().String())
	s := serve(t, ``, "STILL_TIMEOUT=1", "OTLP_PORT="+port)
	line := "sealab-call 1 /aaaa graph - " + lineTrace + "\n"
	h := s.hand(t, line)
	io.WriteString(h, "POST /Block HTTP/1.1\r\nHost: sealab\r\nContent-Length: 2\r\n\r\n{}")
	if got, err := io.ReadAll(h.r); err != nil || len(got) != 0 {
		t.Fatalf("the connection reads %q, %v, want its end with no answer", got, err)
	}
	s.hand(t, line).ask(t, "POST", "/Release", "")
	deadline := time.After(5 * time.Second)
	for {
		select {
		case got := <-exports:
			if !strings.Contains(got, `"name": "Block"`) && !strings.Contains(got, `"name":"Block"`) {
				continue
			}
			if strings.Contains(got, "http.response.status_code") {
				t.Errorf("the span states a status: %s", got)
			}
			var e struct {
				ResourceSpans []struct {
					ScopeSpans []struct{ Spans []exportedSpan }
				}
			}
			if err := json.Unmarshal([]byte(got), &e); err != nil {
				t.Fatal(err)
			}
			for _, a := range e.ResourceSpans[0].ScopeSpans[0].Spans[0].Attributes {
				if a.Key == "http.response.body.size" && a.Value.IntValue != "0" {
					t.Errorf("the span states an answer of %s bytes", a.Value.IntValue)
				}
			}
			return
		case <-deadline:
			t.Fatal("no span of the call")
		}
	}
}

type exportedSpan struct {
	Attributes []struct {
		Key   string
		Value struct{ IntValue string }
	}
	Links []struct {
		TraceID, SpanID string
		Attributes      []struct{ Key string }
	}
	Status struct{ Code int }
}
