//go:build cgo

package telemetry

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// window is what a client of serveReads takes of an answer that it does not
// read, on each call.
const window = 32 << 10

// serveReads serves the read service of f on a socket of deliveries, and
// returns a client for each caller. A client's calls share one connection of
// HTTP/2.
func serveReads(t *testing.T, f *fixture) func(caller string) *http.Client {
	t.Helper()
	_, socket := sockets(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		srv := service.NewServer(service.Handler(f.s.ReadServices()...))
		srv.RegisterOnShutdown(f.s.EndFollows)
		done <- service.ServeAt(ctx, socket, readName, srv)
	}()
	t.Cleanup(func() { cancel(); <-done })
	return func(caller string) *http.Client {
		conn := servicetest.Delivered(t, socket, servicetest.Delivery{Caller: caller, Name: readName})
		protocols := new(http.Protocols)
		protocols.SetUnencryptedHTTP2(true)
		return &http.Client{Transport: &http.Transport{
			Protocols:   protocols,
			HTTP2:       &http.HTTP2Config{MaxReceiveBufferPerStream: window, MaxReceiveBufferPerConnection: 16 << 20},
			DialContext: func(context.Context, string, string) (net.Conn, error) { return conn, nil },
		}}
	}
}

// readCall makes one call, and returns the answer, whose body is not read. It
// fails the test when no answer begins in time.
func readCall(t *testing.T, c *http.Client, endpoint string, body io.Reader) *http.Response {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	late := time.AfterFunc(5*time.Second, cancel)
	defer late.Stop()
	req, _ := http.NewRequestWithContext(ctx, "POST", "http://sealab/"+endpoint, body)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s gets no answer: %v", endpoint, err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// status makes one call with the body and returns the status.
func status(t *testing.T, c *http.Client, endpoint, body string) int {
	t.Helper()
	resp := readCall(t, c, endpoint, strings.NewReader(body))
	defer resp.Body.Close()
	return resp.StatusCode
}

// held begins n calls of Follow that nothing reads.
func held(t *testing.T, c *http.Client, n int) {
	t.Helper()
	for range n {
		if resp := readCall(t, c, "Follow", strings.NewReader("{}")); resp.StatusCode != http.StatusOK {
			t.Fatalf("a call of Follow below the bound gets %d", resp.StatusCode)
		}
	}
}

// The read service holds a bounded count of calls of each path, on whatever
// connection, and refuses one more of each endpoint before it reads the body.
// Another path still reads.
func TestTheReadsOfOnePathHaveABound(t *testing.T) {
	f := newFixture(t, nil)
	client := serveReads(t, f)
	held(t, client("/ab/t1"), maxPathReads)
	second := client("/ab/t1")
	for _, endpoint := range []string{"Usage", "Trace", "Calls", "Follow"} {
		// The body never ends, so only a refusal before the read of it
		// answers.
		r, w := io.Pipe()
		defer w.Close()
		if resp := readCall(t, second, endpoint, r); resp.StatusCode != http.StatusServiceUnavailable {
			t.Errorf("%s above the bound of its path gets %d, want 503", endpoint, resp.StatusCode)
		}
	}
	if got := status(t, client("/ab/t2"), "Usage", "{}"); got != http.StatusOK {
		t.Errorf("a read of another path gets %d, want 200", got)
	}
}

// The reads of all paths have a bound too, and the root has places of its own.
func TestTheReadsOfAllPathsHaveABound(t *testing.T) {
	f := newFixture(t, nil)
	client := serveReads(t, f)
	for i := range maxReads / maxPathReads {
		held(t, client(fmt.Sprintf("/ab/t%d", i)), maxPathReads)
	}
	if got := status(t, client("/cd/t1"), "Usage", "{}"); got != http.StatusServiceUnavailable {
		t.Errorf("a read above the bound of the service gets %d, want 503", got)
	}
	root := client("/")
	held(t, root, maxRootReads)
	if got := status(t, root, "Usage", "{}"); got != http.StatusServiceUnavailable {
		t.Errorf("a read above the bound of the root gets %d, want 503", got)
	}
}

// freed waits until the path of c can read again.
func freed(t *testing.T, c *http.Client, what string) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); status(t, c, "Usage", "{}") != http.StatusOK; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%s keep their places", what)
		}
	}
}

// A body that does not come in time gives its place back, of a typed call and
// of a Follow.
func TestAReadWhoseBodyStallsGivesItsPlaceBack(t *testing.T) {
	for _, endpoint := range []string{"Usage", "Follow"} {
		t.Run(endpoint, func(t *testing.T) {
			f := newFixture(t, nil)
			f.s.bodyTimeout = 500 * time.Millisecond
			client := serveReads(t, f)
			c := client("/ab/t1")
			// The first call makes the connection, which the others share.
			status(t, c, "Usage", "{}")
			for range maxPathReads {
				r, w := io.Pipe()
				t.Cleanup(func() { w.Close() })
				ctx, cancel := context.WithCancel(context.Background())
				t.Cleanup(cancel)
				req, _ := http.NewRequestWithContext(ctx, "POST", "http://sealab/"+endpoint, r)
				go func() {
					if resp, err := c.Do(req); err == nil {
						resp.Body.Close()
					}
				}()
			}
			held := func() int {
				f.s.reads.mu.Lock()
				defer f.s.reads.mu.Unlock()
				return f.s.reads.all
			}
			for end := time.Now().Add(2 * time.Second); held() != maxPathReads; time.Sleep(time.Millisecond) {
				if time.Now().After(end) {
					t.Fatalf("the service holds %d stalled calls, want %d", held(), maxPathReads)
				}
			}
			if got := status(t, c, "Usage", "{}"); got != http.StatusServiceUnavailable {
				t.Errorf("a read beside the stalled ones gets %d, want 503", got)
			}
			freed(t, c, "the calls whose bodies stall")
		})
	}
}

// bigExport is an export of a span of the trace with a name of n bytes.
func bigExport(i, n int) string {
	return fmt.Sprintf(`{"resourceSpans":[{"scopeSpans":[{"spans":[{"traceId":"4bf92f3577b34da6a3ce929d0e0e4736","spanId":"00f067aa0ba9%04x","name":%q,"startTimeUnixNano":"1","endTimeUnixNano":"2"}]}]}]}`, i+1, strings.Repeat("x", n))
}

// manySpans is an export of spans of one trace, whose answer of Trace is far
// above the window of a call.
func manySpans() string {
	var spans []string
	for i := range 1000 {
		spans = append(spans, fmt.Sprintf(`{"traceId":"4bf92f3577b34da6a3ce929d0e0e4736","spanId":"00f067aa0c%06x","name":%q,"startTimeUnixNano":"1","endTimeUnixNano":"2"}`, i+1, strings.Repeat("n", 200)))
	}
	return `{"resourceSpans":[{"scopeSpans":[{"spans":[` + strings.Join(spans, ",") + `]}]}]}`
}

// keeps sends exports of the path t1 that are far above the window of a call.
func keeps(t *testing.T, f *fixture) {
	t.Helper()
	intake := serveIntake(t, f)("/ab/t1", false)
	for _, e := range []string{bigExport(0, 900<<10), bigExport(1, 900<<10), manySpans()} {
		resp, err := intake.Post("http://sealab/Traces", "application/json", strings.NewReader(e))
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("the export: %v %v", resp, err)
		}
		resp.Body.Close()
	}
}

// A write that its reader does not take in time ends the call: of a Follow,
// and of a typed answer.
func TestAReadWhoseAnswerNobodyReadsGivesItsPlaceBack(t *testing.T) {
	for endpoint, body := range map[string]string{
		"Follow": `{}`,
		"Trace":  `{"trace_id":"4bf92f3577b34da6a3ce929d0e0e4736"}`,
	} {
		t.Run(endpoint, func(t *testing.T) {
			f := newFixture(t, nil)
			keeps(t, f)
			// The bound of a typed call is that of its body and its answer.
			f.s.bodyTimeout, f.s.writeTimeout = 500*time.Millisecond, 500*time.Millisecond
			client := serveReads(t, f)
			c := client("/ab/t1")
			if endpoint == "Trace" {
				resp := readCall(t, c, endpoint, strings.NewReader(body))
				answer, err := io.ReadAll(resp.Body)
				if err != nil || len(answer) < 4*window {
					t.Fatalf("the answer of Trace has %d bytes, %v", len(answer), err)
				}
			}
			for range maxPathReads {
				if resp := readCall(t, c, endpoint, strings.NewReader(body)); resp.StatusCode != http.StatusOK {
					t.Fatalf("%s gets %d", endpoint, resp.StatusCode)
				}
			}
			freed(t, c, "the answers that nobody reads")
		})
	}
}

// The bound of a write is the wait for the reader alone: a Follow that its
// reader keeps up with goes on past it.
func TestAFollowThatIsReadOutlivesTheBoundOfAWrite(t *testing.T) {
	f := newFixture(t, nil)
	f.s.writeTimeout = 100 * time.Millisecond
	client := serveReads(t, f)
	resp := readCall(t, client("/ab/t1"), "Follow", strings.NewReader("{}"))
	lines := bufio.NewReader(resp.Body)
	intake := serveIntake(t, f)("/ab/t1", false)
	for i := range 2 {
		time.Sleep(300 * time.Millisecond)
		sent, err := intake.Post("http://sealab/Traces", "application/json", strings.NewReader(bigExport(i, 8)))
		if err != nil {
			t.Fatal(err)
		}
		sent.Body.Close()
		if line, err := lines.ReadString('\n'); err != nil || !strings.Contains(line, `"export"`) {
			t.Fatalf("line %d: %q %v", i, line, err)
		}
	}
}

// An error of a Follow that nobody reads gives its place back too: the body can
// make it as long as what HTTP/2 does not buffer.
func TestAFollowWhoseErrorNobodyReadsGivesItsPlaceBack(t *testing.T) {
	f := newFixture(t, nil)
	f.s.writeTimeout = 500 * time.Millisecond
	client := serveReads(t, f)
	c := client("/ab/t1")
	c.Transport.(*http.Transport).HTTP2.MaxReceiveBufferPerStream = 1
	body := `{"` + strings.Repeat("m", 5<<10) + `":1}`
	for range maxPathReads {
		if resp := readCall(t, c, "Follow", strings.NewReader(body)); resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("Follow gets %d, want 400", resp.StatusCode)
		}
	}
	freed(t, c, "the errors that nobody reads")
}
