package connectclient

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/connectclient/connecttest"
	"tangled.org/olix0r.net/sealab/service"
)

func post(c *Client, ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", "http://sealab"+path, nil)
	if err != nil {
		return nil, err
	}
	return (&http.Client{Transport: c}).Do(req)
}

// heldAsk holds the name at path with no answer to its ask. It reports each ask
// that arrives, and each that its client ends.
func heldAsk(l *connecttest.Linker, path string) (arrived, ended chan struct{}) {
	arrived, ended = make(chan struct{}, 8), make(chan struct{}, 8)
	l.Raw(path, func(conn net.Conn, br *bufio.Reader) {
		arrived <- struct{}{}
		io.Copy(io.Discard, br)
		conn.Close()
		ended <- struct{}{}
	})
	return arrived, ended
}

func await(t *testing.T, ch chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal(what)
	}
}

// A call that waits for another call's ask stops at its own limit. The limit
// of the first call ends neither the ask nor the calls that wait for it, and
// the last call to leave ends the ask.
func TestACallThatWaitsForAnAskStopsAtItsOwnLimit(t *testing.T) {
	l := connecttest.New(t)
	arrived, ended := heldAsk(l, "/s")
	c := newClient(t, l)
	first, cancelFirst := context.WithCancel(t.Context())
	defer cancelFirst()
	firstDone := make(chan error, 1)
	go func() {
		_, err := post(c, first, "/s/One")
		firstDone <- err
	}()
	await(t, arrived, "no ask")
	short, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	began := time.Now()
	if _, err := post(c, short, "/s/One"); !errors.Is(err, context.DeadlineExceeded) || time.Since(began) > 2*time.Second {
		t.Errorf("the second call: %v after %v", err, time.Since(began))
	}
	long, cancelLong := context.WithCancel(t.Context())
	defer cancelLong()
	longDone := make(chan error, 1)
	go func() {
		_, err := post(c, long, "/s/One")
		longDone <- err
	}()
	time.Sleep(100 * time.Millisecond)
	cancelFirst()
	if err := <-firstDone; !errors.Is(err, context.Canceled) {
		t.Errorf("the first call: %v", err)
	}
	select {
	case err := <-longDone:
		t.Fatalf("the end of the first call ends another: %v", err)
	case <-ended:
		t.Fatal("the end of the first call ends the ask")
	case <-time.After(200 * time.Millisecond):
	}
	cancelLong()
	<-longDone
	await(t, ended, "the ask stays with no call that waits")
	if n := len(l.Asks()); n != 1 {
		t.Errorf("%d asks, want 1", n)
	}
}

// Close ends an ask under way, and the call that waits for it.
func TestCloseEndsAnAskUnderWay(t *testing.T) {
	l := connecttest.New(t)
	arrived, ended := heldAsk(l, "/s")
	c := newClient(t, l)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := post(c, context.Background(), "/s/One"); err == nil {
			t.Error("the call passed")
		}
	}()
	await(t, arrived, "no ask")
	c.Close()
	await(t, ended, "the ask stays")
	await(t, done, "the call stays")
}

// One refusal answers every call that waited for its ask: refusals of calls
// that run at once do not add up.
func TestOneRefusalAnswersEachCallThatWaits(t *testing.T) {
	l := connecttest.New(t)
	release := make(chan struct{})
	l.Raw("/s", func(conn net.Conn, _ *bufio.Reader) {
		defer conn.Close()
		<-release
		status, body := service.EncodeError(service.Errorf(service.Unavailable, "late"))
		fmt.Fprintf(conn, "HTTP/1.1 %d No\r\nContent-Length: %d\r\n\r\n%s", status, len(body), body)
	})
	c := newClient(t, l)
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if status, got := do(t, c, "POST", "/s/One", ""); status != 503 || !strings.Contains(got, "late") {
				t.Errorf("answer %d %q", status, got)
			}
		})
	}
	time.Sleep(300 * time.Millisecond)
	close(release)
	wg.Wait()
	if n := len(l.Asks()); n != 1 {
		t.Errorf("%d asks, want 1", n)
	}
}

// A connection of HTTP/2 whose streams are all taken leaves a later call to one
// more connection, and does not hold it back.
func TestAFullConnectionLeavesACallToOneMore(t *testing.T) {
	l := connecttest.New(t)
	release := make(chan struct{})
	l.Serve("/s", "h2c", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.(http.Flusher).Flush()
		<-release
	}))
	c := newClient(t, l)
	c.HTTP2 = true
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	// The server of Go takes 250 streams on a connection.
	var held []*http.Response
	for range 260 {
		resp, err := post(c, ctx, "/s/Hold")
		if err != nil {
			t.Fatalf("after %d calls: %v", len(held), err)
		}
		held = append(held, resp)
	}
	close(release)
	for _, r := range held {
		r.Body.Close()
	}
	if n := len(l.Asks()); n != 2 {
		t.Errorf("%d asks, want 2", n)
	}
}

// A connection holds little of an answer that its caller does not read.
func TestAnAnswerThatIsNotReadIsBounded(t *testing.T) {
	for _, wire := range []string{"h2c", "http/1.1"} {
		l := connecttest.New(t)
		var wrote atomic.Int64
		l.Serve("/s", wire, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			part := make([]byte, 4<<10)
			for range 2 << 10 {
				n, err := w.Write(part)
				wrote.Add(int64(n))
				if err != nil {
					return
				}
				w.(http.Flusher).Flush()
			}
		}))
		c := newClient(t, l)
		c.HTTP2 = wire == "h2c"
		resp, err := post(c, t.Context(), "/s/Big")
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(500 * time.Millisecond)
		// The count holds what the socket's buffers take too.
		if n := wrote.Load(); n > 1<<20 {
			t.Errorf("%s: the server wrote %d KiB", wire, n>>10)
		}
		resp.Body.Close()
	}
}

// A server of HTTP/1.1 that answers and closes with the body unread gives its
// answer to the client, also when the write of the body fails first.
func TestForwardPassesTheAnswerOfAServerThatClosesAtOnce(t *testing.T) {
	l := connecttest.New(t)
	l.Raw("/m", func(conn net.Conn, br *bufio.Reader) {
		defer conn.Close()
		connecttest.Switch(conn, "http/1.1")
		for {
			line, err := br.ReadString('\n')
			if err != nil || line == "\r\n" {
				break
			}
		}
		io.WriteString(conn, "HTTP/1.1 413 Too Large\r\nConnection: close\r\nContent-Length: 9\r\n\r\ntoo large")
	})
	relay := Forward(newClient(t, l))
	lost := 0
	for range 200 {
		req := httptest.NewRequest("POST", "/m/Messages", strings.NewReader(strings.Repeat("a", 1<<20)))
		w := httptest.NewRecorder()
		relay.ServeHTTP(w, req)
		if w.Code != 413 || w.Body.String() != "too large" {
			lost++
		}
	}
	if lost != 0 {
		t.Errorf("%d of 200 answers are lost", lost)
	}
}

// A refusal of a later ask is the answer of its call, and the call after it
// asks again, and takes the wire that the new ask gives.
func TestARefusalAfterAnAnswerIsTheAnswerOfTheCall(t *testing.T) {
	for wire, next := range map[string]string{"h2c": "http/1.1", "http/1.1": "h2c"} {
		l := connecttest.New(t)
		l.Serve("/s", wire, echo)
		c := newClient(t, l)
		do(t, c, "POST", "/s/One", "")
		l.Refuse("/s", service.NotFound, "gone")
		l.Cut()
		time.Sleep(50 * time.Millisecond)
		if status, got := do(t, c, "POST", "/s/One", ""); status != 404 || !strings.Contains(got, "gone") {
			t.Errorf("%s: %d %q", wire, status, got)
		}
		l.Serve("/s", next, echo)
		if status, _ := do(t, c, "POST", "/s/One", ""); status != 200 {
			t.Errorf("%s: status %d after the refusal", wire, status)
		}
		if n := len(l.Asks()); n != 3 {
			t.Errorf("%s: %d asks, want 3", wire, n)
		}
	}
}

// A later ask of HTTP/1.1 can give h2c. A client that speaks HTTP/1.1 there
// goes on. One that asks for HTTP/2 answers that call as unavailable, and the
// call after it speaks HTTP/2.
func TestAServerWhoseWireChangesIsAskedForAnew(t *testing.T) {
	for _, http2 := range []bool{false, true} {
		l := connecttest.New(t)
		release := make(chan struct{})
		defer close(release)
		l.Serve("/s", "http/1.1", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.(http.Flusher).Flush()
			<-release
		}))
		c := newClient(t, l)
		c.HTTP2 = http2
		held, err := post(c, t.Context(), "/s/Hold")
		if err != nil {
			t.Fatal(err)
		}
		defer held.Body.Close()
		l.Serve("/s", "h2c", echo)
		status, got := do(t, c, "POST", "/s/One", "")
		if !http2 {
			if status != 200 || !strings.HasPrefix(got, "HTTP/1.1|") {
				t.Errorf("HTTP2 %v: %d %q", http2, status, got)
			}
			continue
		}
		if status != 503 || !strings.Contains(got, "now speaks h2c") {
			t.Errorf("HTTP2 %v: %d %q", http2, status, got)
		}
		if status, got := do(t, c, "POST", "/s/One", ""); status != 200 || !strings.HasPrefix(got, "HTTP/2.0|") {
			t.Errorf("HTTP2 %v: %d %q", http2, status, got)
		}
	}
}

// The connection takes what connect/v1 has: a 101 of another protocol, a wire
// that the call cannot speak, and a head above the bound are errors.
func TestAnAskThatGivesNoUsableConnectionIsAnError(t *testing.T) {
	head := "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\n"
	for name, c := range map[string]struct{ answer, call, run string }{
		"another upgrade": {head + "Upgrade: other\r\nSealab-Wire: h2c\r\n\r\n", "does not have", "does not have"},
		"an unknown wire": {head + "Upgrade: sealab-connect/1\r\nSealab-Wire: h3\r\n\r\n", "does not have", "does not have"},
		"frames":          {head + "Upgrade: sealab-connect/1\r\nSealab-Wire: frames\r\n\r\n", "gives frames, and not HTTP", ""},
		"h2c":             {head + "Upgrade: sealab-connect/1\r\nSealab-Wire: h2c\r\n\r\n", "", "not the frames of a task"},
		"a long head":     {head + "X: " + strings.Repeat("a", 8<<10) + "\r\n\r\n", "above 8192 bytes", "above 8192 bytes"},
	} {
		l := connecttest.New(t)
		l.Raw("/s", func(conn net.Conn, br *bufio.Reader) {
			defer conn.Close()
			io.WriteString(conn, c.answer)
			io.Copy(io.Discard, br)
		})
		client := newClient(t, l)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if c.call != "" {
			if _, err := post(client, ctx, "/s/One"); err == nil || !strings.Contains(err.Error(), c.call) {
				t.Errorf("%s: call: %v", name, err)
			}
		}
		if c.run != "" {
			if _, err := client.Run(ctx, "/s", []byte("{}\n")); err == nil || !strings.Contains(err.Error(), c.run) {
				t.Errorf("%s: run: %v", name, err)
			}
		}
	}
}

// The end of its context ends an ask of Run that waits, and a start object
// above its bound is refused with no ask.
func TestRunEndsAWaitingAskAndBoundsItsStartObject(t *testing.T) {
	l := connecttest.New(t)
	arrived, ended := heldAsk(l, "/r")
	c := newClient(t, l)
	var refused *Refusal
	if _, err := c.Run(t.Context(), "/r", make([]byte, MaxStart+1)); !errors.As(err, &refused) || refused.Status != 400 || len(l.Asks()) != 0 {
		t.Errorf("%v, asks %v", err, l.Paths())
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := c.Run(ctx, "/r", []byte("{}\n"))
		done <- err
	}()
	await(t, arrived, "no ask")
	cancel()
	await(t, ended, "the ask stays")
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("error %v", err)
	}
}

// A value that is no trace context does not go out with an ask.
func TestAMalformedTraceParentIsNotSent(t *testing.T) {
	l := connecttest.New(t)
	l.Serve("/s", "h2c", echo)
	c := New(l.Socket, "junk")
	defer c.Close()
	do(t, c, "POST", "/s/One", "")
	if got, ok := l.Asks()[0].Header["Traceparent"]; ok {
		t.Errorf("Traceparent %q", got)
	}
}

// The forwarder passes no header of the client's hop, and adds no User-Agent.
func TestForwardPassesNoHeaderOfTheHop(t *testing.T) {
	for _, wire := range []string{"h2c", "http/1.1"} {
		l := connecttest.New(t)
		seen := make(chan http.Header, 1)
		l.Serve("/m", wire, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seen <- r.Header }))
		req := httptest.NewRequest("POST", "/m/Messages", nil)
		req.Header.Set("Connection", "X-Hop")
		req.Header.Set("X-Hop", "1")
		req.Header.Set("Keep-Alive", "timeout=1")
		Forward(newClient(t, l)).ServeHTTP(httptest.NewRecorder(), req)
		got := <-seen
		for _, name := range []string{"X-Hop", "Keep-Alive", "User-Agent"} {
			if v, ok := got[name]; ok {
				t.Errorf("%s: the server got %s %q", wire, name, v)
			}
		}
	}
}
