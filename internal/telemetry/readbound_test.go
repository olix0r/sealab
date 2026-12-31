//go:build cgo

package telemetry

import (
	"bufio"
	"context"
	"encoding/binary"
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
	dial := deliverReads(t, f, nil)
	return func(caller string) *http.Client {
		conn := dial(caller)
		protocols := new(http.Protocols)
		protocols.SetUnencryptedHTTP2(true)
		return &http.Client{Transport: &http.Transport{
			Protocols:   protocols,
			HTTP2:       &http.HTTP2Config{MaxReceiveBufferPerStream: window, MaxReceiveBufferPerConnection: 16 << 20},
			DialContext: func(context.Context, string, string) (net.Conn, error) { return conn, nil },
		}}
	}
}

// deliverReads serves the read service of f on a socket of deliveries, with the
// server of NewServer as mod leaves it, and returns a connection for each call of
// the returned function.
func deliverReads(t *testing.T, f *fixture, mod func(*http.Server)) func(caller string) net.Conn {
	t.Helper()
	socket := socketIn(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	srv := service.NewServer(service.Handler(f.s.ReadServices()...))
	srv.RegisterOnShutdown(f.s.EndFollows)
	if mod != nil {
		mod(srv)
	}
	go func() { done <- service.ServeAt(ctx, socket, srv, readName) }()
	t.Cleanup(func() { cancel(); <-done })
	return func(caller string) net.Conn {
		conn := servicetest.Delivered(t, socket, servicetest.Delivery{Caller: caller, Name: readName})
		t.Cleanup(func() { conn.Close() })
		return conn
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

// holdsMost is how long a test waits for the service to take places or to give
// them back, and for the answer of a stalled call. It is below bodyTimeout, so
// that no call of the default bound ends within it.
const holdsMost = 20 * time.Second

// holds waits until the read service of f holds want calls.
func holds(t *testing.T, f *fixture, want int) {
	t.Helper()
	all := func() int {
		f.s.reads.mu.Lock()
		defer f.s.reads.mu.Unlock()
		return f.s.reads.all
	}
	for end := time.Now().Add(holdsMost); all() != want; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the service holds %d calls, want %d", all(), want)
		}
	}
}

// stallHTTP2 begins maxPathReads calls of the endpoint on c, whose bodies never
// come, and returns the status of each answer, or 0 for none.
func stallHTTP2(t *testing.T, c *http.Client, endpoint string) <-chan int {
	t.Helper()
	// The first call makes the connection, which the others share.
	status(t, c, "Usage", "{}")
	got := make(chan int, maxPathReads)
	for range maxPathReads {
		r, w := io.Pipe()
		t.Cleanup(func() { w.Close() })
		ctx, cancel := context.WithTimeout(context.Background(), holdsMost)
		t.Cleanup(cancel)
		req, _ := http.NewRequestWithContext(ctx, "POST", "http://sealab/"+endpoint, r)
		go func() {
			resp, err := c.Do(req)
			if err != nil {
				got <- 0
				return
			}
			resp.Body.Close()
			got <- resp.StatusCode
		}()
	}
	return got
}

// A body that does not come in time gives its place back, of a typed call and
// of a Follow. The calls hold their places all at once at the default bound
// alone: at a short one, the first call can end before the last one starts.
func TestAReadWhoseBodyStallsGivesItsPlaceBack(t *testing.T) {
	for _, endpoint := range []string{"Usage", "Follow"} {
		t.Run(endpoint, func(t *testing.T) {
			f := newFixture(t, nil)
			c := serveReads(t, f)("/ab/t1")
			stallHTTP2(t, c, endpoint)
			holds(t, f, maxPathReads)
			if got := status(t, c, "Usage", "{}"); got != http.StatusServiceUnavailable {
				t.Errorf("a read beside the stalled ones gets %d, want 503", got)
			}

			short := newFixture(t, nil)
			short.s.bodyTimeout = 500 * time.Millisecond
			got := stallHTTP2(t, serveReads(t, short)("/ab/t1"), endpoint)
			for range maxPathReads {
				if status := <-got; status != http.StatusBadRequest {
					t.Fatalf("a call whose body stalls gets %d, want 400", status)
				}
			}
			holds(t, short, 0)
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

// stallHTTP1 writes, on conn, a call of HTTP/1.1 with one byte of the 20 that
// its head states.
func stallHTTP1(t *testing.T, conn net.Conn, path string) {
	t.Helper()
	if _, err := io.WriteString(conn, "POST /"+path+" HTTP/1.1\r\nHost: sealab\r\nContent-Type: application/json\r\nContent-Length: 20\r\n\r\n{"); err != nil {
		t.Fatal(err)
	}
}

// answered returns the status of the answer on conn, and fails the test when
// none comes in time.
func answered(t *testing.T, conn net.Conn) int {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("no answer: %v", err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

// Over HTTP/1.1, where each call has its connection, a body that stalls gets an
// answer and gives its place back, and so does the refusal of one more.
func TestAReadWhoseBodyStallsOverHTTP1GivesItsPlaceBack(t *testing.T) {
	// stall begins n calls whose bodies stall.
	stall := func(dial func(string) net.Conn, n int) (conns []net.Conn) {
		for range n {
			conn := dial("/ab/t1")
			stallHTTP1(t, conn, "Usage")
			conns = append(conns, conn)
		}
		return conns
	}

	// The calls hold their places all at once at the default bound alone: at a
	// short one, the first call can end before the last one starts.
	f := newFixture(t, nil)
	stall(deliverReads(t, f, nil), maxPathReads)
	holds(t, f, maxPathReads)

	short := newFixture(t, nil)
	short.s.bodyTimeout = 500 * time.Millisecond
	dial := deliverReads(t, short, nil)
	// The test takes the places itself: no bound ends them before the refusal.
	var leaves []func()
	for range maxPathReads {
		leave, err := short.s.reads.enter("/ab/t1", false)
		if err != nil {
			t.Fatal(err)
		}
		leaves = append(leaves, leave)
	}
	if got := answered(t, stall(dial, 1)[0]); got != http.StatusServiceUnavailable {
		t.Errorf("a read beside the stalled ones gets %d, want 503", got)
	}
	for _, leave := range leaves {
		leave()
	}
	for _, conn := range stall(dial, maxPathReads) {
		if got := answered(t, conn); got != http.StatusBadRequest {
			t.Fatalf("a read whose body stalls gets %d, want 400", got)
		}
	}
	holds(t, short, 0)
}

// Over HTTP/1.1, a body of Follow that holds a valid object in its first 64 KiB,
// and stalls after them, is refused within the bound of the body: a read that
// stops at 64 KiB takes the call, and the first flush then reads the rest of
// the body with no deadline.
func TestAFollowWhoseBodyStallsAfter64KiBGivesItsPlaceBack(t *testing.T) {
	f := newFixture(t, nil)
	f.s.bodyTimeout = 500 * time.Millisecond
	f.s.writeTimeout = 500 * time.Millisecond
	dial := deliverReads(t, f, nil)
	body := `{"once":true}` + strings.Repeat(" ", 70000-len(`{"once":true}`))
	conn := dial("/ab/t1")
	if _, err := io.WriteString(conn, "POST /Follow HTTP/1.1\r\nHost: sealab\r\nContent-Type: application/json\r\nContent-Length: 100000\r\n\r\n"+body); err != nil {
		t.Fatal(err)
	}
	if got := answered(t, conn); got != http.StatusBadRequest {
		t.Fatalf("a Follow whose body is above 64 KiB gets %d, want 400", got)
	}
	held := func() int {
		f.s.reads.mu.Lock()
		defer f.s.reads.mu.Unlock()
		return f.s.reads.all
	}
	for end := time.Now().Add(5 * time.Second); held() != 0; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("a Follow whose body stalls keeps its place")
		}
	}
}

// h2Frame is a frame of HTTP/2 (RFC 9113, 4.1).
func h2Frame(kind, flags byte, stream uint32, payload []byte) []byte {
	n := len(payload)
	b := []byte{byte(n >> 16), byte(n >> 8), byte(n), kind, flags}
	b = binary.BigEndian.AppendUint32(b, stream)
	return append(b, payload...)
}

// unreading writes, on conn, the heads of n calls of the endpoint, with windows
// that no answer fills, and returns the function that writes their bodies, {}.
// It reads nothing of the connection: a client that is stopped or suspended
// does the same.
func unreading(t *testing.T, conn net.Conn, endpoint string, n int) (bodies func()) {
	t.Helper()
	// The preface, SETTINGS_INITIAL_WINDOW_SIZE and the window of the
	// connection, each of the largest size.
	out := []byte("PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n")
	out = append(out, h2Frame(4, 0, 0, []byte{0, 4, 0x7f, 0xff, 0xff, 0xff})...)
	out = append(out, h2Frame(8, 0, 0, binary.BigEndian.AppendUint32(nil, 1<<31-1-65535))...)
	// Each field is a literal that no table keeps (RFC 7541, 6.2.2).
	var head []byte
	for _, f := range [][2]string{{":method", "POST"}, {":scheme", "http"}, {":path", "/" + endpoint}, {":authority", "sealab"}} {
		head = append(head, 0, byte(len(f[0])))
		head = append(head, f[0]...)
		head = append(head, byte(len(f[1])))
		head = append(head, f[1]...)
	}
	var data []byte
	for i := range n {
		id := uint32(2*i + 1)
		out = append(out, h2Frame(1, 0x4, id, head)...)
		data = append(data, h2Frame(0, 0x1, id, []byte("{}"))...)
	}
	write := func(b []byte) {
		t.Helper()
		if _, err := conn.Write(b); err != nil {
			t.Fatal(err)
		}
	}
	write(out)
	return func() { t.Helper(); write(data) }
}

// A client that takes no byte of its connection passes the deadline of each of
// its streams, so the server ends the connection, and the calls give their
// places back.
func TestAFollowOnAConnectionThatNobodyReadsGivesItsPlaceBack(t *testing.T) {
	f := newFixture(t, nil)
	keeps(t, f)
	f.s.writeTimeout = 500 * time.Millisecond
	// The bound of NewServer, made short: a server with none has none here.
	dial := deliverReads(t, f, func(srv *http.Server) {
		if srv.HTTP2 != nil && srv.HTTP2.WriteByteTimeout > 0 {
			srv.HTTP2.WriteByteTimeout = 500 * time.Millisecond
		}
	})
	// No write of a call waits before its body comes, so no bound runs until
	// the service holds every call.
	bodies := unreading(t, dial("/ab/t1"), "Follow", maxPathReads)
	holds(t, f, maxPathReads)
	bodies()
	holds(t, f, 0)
}

// The description of Follow states each bound that ends a call of it.
func TestTheDescriptionOfFollowStatesItsBounds(t *testing.T) {
	const want = "A call of Follow counts until it ends, and it ends when a write waits 1m0s for its reader, or when its client takes no byte of its HTTP/2 connection for 30 seconds."
	for _, e := range newFixture(t, nil).s.ReadServices()[0].Endpoints {
		if e.Name == "Follow" && !strings.HasSuffix(e.Description, want) {
			t.Errorf("the description of Follow does not end with %q", want)
		}
	}
}
