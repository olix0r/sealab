package sealab

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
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
