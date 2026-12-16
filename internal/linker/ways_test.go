package linker

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// rawUpstream listens on a unix socket and hands the test each connection
// that the Linker opens to it, so that the test plays the service byte by
// byte.
func rawUpstream(t *testing.T) (socket string, conns <-chan net.Conn) {
	t.Helper()
	socket = filepath.Join(shortDir(t), "s.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan net.Conn, 16)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			ch <- c
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return socket, ch
}

// nextUpstream returns the next connection that the Linker opens to the
// service, and the request head that the service reads on it.
func nextUpstream(t *testing.T, conns <-chan net.Conn) (net.Conn, *bufio.Reader) {
	t.Helper()
	select {
	case c := <-conns:
		t.Cleanup(func() { c.Close() })
		c.SetDeadline(time.Now().Add(5 * time.Second))
		br := bufio.NewReader(c)
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				t.Fatalf("the service reads the head: %v", err)
			}
			if line == "\r\n" {
				return c, br
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the Linker opened no connection to the service")
		return nil, nil
	}
}

// wantClosedByLinker checks that the Linker has closed its connection to the
// service. The service reads the end of the stream, and a write then fails: a
// close of the Linker's side of writing alone also gives the end of the
// stream, but it takes the next write.
func wantClosedByLinker(t *testing.T, c net.Conn) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	c.SetDeadline(deadline)
	if _, err := io.Copy(io.Discard, c); err != nil {
		// A close with bytes of the answer unread resets the stream.
		if errors.Is(err, syscall.ECONNRESET) {
			return
		}
		t.Fatalf("the connection to the service stays open: %v", err)
	}
	for {
		if _, err := c.Write([]byte("x")); err != nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the Linker closed only its side of writing to the service")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// wantEnd checks that the Linker closes the client's connection: the client
// reads what remains and then the end of the stream, and no timeout.
func wantEnd(t *testing.T, c net.Conn, br *bufio.Reader) {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, err := io.Copy(io.Discard, br)
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		t.Fatal("the Linker keeps the client's connection open")
	}
}

// forwarding counts the goroutines that run code of Upstream: the handler,
// the writer of the request, or a read of the client's body.
func forwarding() int {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	count := 0
	for g := range strings.SplitSeq(string(buf), "\n\n") {
		if strings.Contains(g, "linker.(*upstream).ServeHTTP") || strings.Contains(g, "linker.relay(") ||
			strings.Contains(g, "linker.(*requestBody)") {
			count++
		}
	}
	return count
}

func openOf(l *boundListener) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.open
}

// Every way out of a forwarded call ends all of the call: the Linker closes
// its connection to the service, no goroutine of the call stays, and the
// realm's count of open connections falls when the client's connection
// closes. A call that leaves the client's body unread also closes the
// client's connection, which can carry no other request.
func TestEveryWayOutOfACallEndsIt(t *testing.T) {
	const (
		whole = "POST /" + readService + "/Call HTTP/1.1\r\nHost: sealab\r\nContent-Length: 2\r\n\r\n{}"
		empty = "POST /" + readService + "/Call HTTP/1.1\r\nHost: sealab\r\nContent-Length: 0\r\n\r\n"
		open  = "POST /" + readService + "/Call HTTP/1.1\r\nHost: sealab\r\nTransfer-Encoding: chunked\r\n\r\n4\r\nbody\r\n"
	)
	type sides struct {
		client  net.Conn
		cbr     *bufio.Reader
		service net.Conn
		sbr     *bufio.Reader
	}
	// read reads the answer that the client gets, within two seconds.
	read := func(t *testing.T, s sides) (*http.Response, string) {
		t.Helper()
		s.client.SetReadDeadline(time.Now().Add(2 * time.Second))
		resp, err := http.ReadResponse(s.cbr, &http.Request{Method: "POST"})
		if err != nil {
			t.Fatalf("the client gets no answer: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		return resp, string(body)
	}
	unavailable := func(t *testing.T, s sides) {
		t.Helper()
		resp, body := read(t, s)
		if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, `"unavailable"`) {
			t.Fatalf("answer %d %q, want unavailable", resp.StatusCode, body)
		}
	}
	// closing checks an answer that leaves the body unread: it says that
	// the connection closes, and the connection closes.
	closing := func(t *testing.T, s sides, resp *http.Response) {
		t.Helper()
		if !resp.Close {
			t.Error("the answer does not say that the connection closes, and the body is unread")
		}
		wantEnd(t, s.client, s.cbr)
	}
	for _, c := range []struct {
		name    string
		request string
		still   time.Duration
		play    func(t *testing.T, s sides)
	}{
		{"the client goes away while the service is silent", whole, stillTimeout, func(t *testing.T, s sides) {
			s.client.Close()
		}},
		{"the client goes away during the body", open, stillTimeout, func(t *testing.T, s sides) {
			s.client.Close()
		}},
		{"the service goes away before it answers", whole, stillTimeout, func(t *testing.T, s sides) {
			s.service.Close()
			unavailable(t, s)
		}},
		{"the service goes away during the body", open, stillTimeout, func(t *testing.T, s sides) {
			s.service.Close()
			resp, body := read(t, s)
			if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, `"unavailable"`) {
				t.Fatalf("answer %d %q, want unavailable", resp.StatusCode, body)
			}
			closing(t, s, resp)
		}},
		{"the service goes away during the answer", whole, stillTimeout, func(t *testing.T, s sides) {
			io.WriteString(s.service, "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\npart")
			s.service.Close()
			s.client.SetReadDeadline(time.Now().Add(2 * time.Second))
			resp, err := http.ReadResponse(s.cbr, &http.Request{Method: "POST"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.ReadAll(resp.Body); err == nil {
				t.Fatal("a cut answer reached the client whole")
			}
			wantEnd(t, s.client, s.cbr)
		}},
		{"nothing moves", whole, 300 * time.Millisecond, func(t *testing.T, s sides) {
			wantEnd(t, s.client, s.cbr)
		}},
		{"nothing moves after a pipelined request", empty, 300 * time.Millisecond, func(t *testing.T, s sides) {
			// The server reads this byte in its watch for a client that
			// goes away, and then watches no more.
			io.WriteString(s.client, "P")
			wantEnd(t, s.client, s.cbr)
		}},
		{"an early answer while the body is open", open, stillTimeout, func(t *testing.T, s sides) {
			io.WriteString(s.service, "HTTP/1.1 413 Request Entity Too Large\r\nContent-Length: 2\r\n\r\nno")
			resp, body := read(t, s)
			if resp.StatusCode != http.StatusRequestEntityTooLarge || body != "no" {
				t.Fatalf("answer %d %q", resp.StatusCode, body)
			}
			closing(t, s, resp)
		}},
		{"a redirect whose body stays open", whole, stillTimeout, func(t *testing.T, s sides) {
			io.WriteString(s.service, "HTTP/1.1 302 Found\r\nLocation: /x\r\nTransfer-Encoding: chunked\r\n\r\n1\r\nx\r\n")
			unavailable(t, s)
		}},
		{"a redirect while the body is open", open, stillTimeout, func(t *testing.T, s sides) {
			io.WriteString(s.service, "HTTP/1.1 307 Temporary Redirect\r\nLocation: /x\r\nContent-Length: 0\r\n\r\n")
			resp, _ := read(t, s)
			if resp.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("answer %d", resp.StatusCode)
			}
			closing(t, s, resp)
		}},
		{"a 101 while the body is open", open, stillTimeout, func(t *testing.T, s sides) {
			io.WriteString(s.service, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: x\r\n\r\n")
			resp, _ := read(t, s)
			if resp.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("answer %d", resp.StatusCode)
			}
			closing(t, s, resp)
		}},
		{"a malformed answer while the body is open", open, stillTimeout, func(t *testing.T, s sides) {
			io.WriteString(s.service, "not HTTP\r\n\r\n")
			resp, _ := read(t, s)
			if resp.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("answer %d", resp.StatusCode)
			}
			closing(t, s, resp)
		}},
		{"a write to the client fails", whole, stillTimeout, func(t *testing.T, s sides) {
			io.WriteString(s.service, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n")
			go func() {
				chunk := "8000\r\n" + strings.Repeat("x", 0x8000) + "\r\n"
				s.service.SetWriteDeadline(time.Now().Add(5 * time.Second))
				for {
					if _, err := io.WriteString(s.service, chunk); err != nil {
						return
					}
				}
			}()
			s.client.SetReadDeadline(time.Now().Add(2 * time.Second))
			if _, err := http.ReadResponse(s.cbr, &http.Request{Method: "POST"}); err != nil {
				t.Fatal(err)
			}
			s.client.Close()
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			upstream, conns := rawUpstream(t)
			socket, bound, _ := boundRealm(t, upstream, DefaultMaxConnections, c.still)
			client, err := net.Dial("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			io.WriteString(client, c.request)
			service, sbr := nextUpstream(t, conns)
			c.play(t, sides{client, bufio.NewReader(client), service, sbr})

			if !strings.HasPrefix(c.name, "the service goes away") {
				wantClosedByLinker(t, service)
			}
			waitFor(t, func() bool { return forwarding() == 0 })
			client.Close()
			waitFor(t, func() bool { return openOf(bound) == 0 })
		})
	}
}

// After an answer that comes before the body's end, no more of the body
// reaches the service, also a part that the client sends while the answer
// still moves.
func TestNoBodyPassesAfterAnEarlyAnswer(t *testing.T) {
	upstream, conns := rawUpstream(t)
	socket, _, _ := boundRealm(t, upstream, DefaultMaxConnections, stillTimeout)
	client, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	io.WriteString(client, "POST /"+readService+"/Call HTTP/1.1\r\nHost: sealab\r\nContent-Length: 1048576\r\n\r\n"+strings.Repeat("a", 1024))
	service, sbr := nextUpstream(t, conns)
	if _, err := io.ReadFull(sbr, make([]byte, 1024)); err != nil {
		t.Fatalf("the service reads the first part: %v", err)
	}
	// The answer begins and does not end.
	io.WriteString(service, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n5\r\nfirst\r\n")
	cbr := bufio.NewReader(client)
	client.SetDeadline(time.Now().Add(3 * time.Second))
	resp, err := http.ReadResponse(cbr, &http.Request{Method: "POST"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, 5)); err != nil {
		t.Fatalf("the first part of the answer: %v", err)
	}
	if _, err := io.WriteString(client, strings.Repeat("b", 64<<10)); err != nil {
		t.Fatal(err)
	}
	service.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	n, _ := io.Copy(io.Discard, sbr)
	if n != 0 {
		t.Fatalf("the service received %d bytes of the body after its answer began", n)
	}
	io.WriteString(service, "0\r\n\r\n")
	if rest, err := io.ReadAll(resp.Body); err != nil || len(rest) != 0 {
		t.Fatalf("the end of the answer: %q %v", rest, err)
	}
}

// A body of unknown length goes out in chunks at once, also for a GET, so
// that the writer of the request does not probe the body in a goroutine of
// its own.
func TestABodyOfUnknownLengthGoesOutInChunks(t *testing.T) {
	r, err := http.NewRequest("GET", "http://sealab/"+readService, io.NopCloser(strings.NewReader("x")))
	if err != nil {
		t.Fatal(err)
	}
	r.ContentLength = -1
	out, body := (&upstream{}).outbound(r)
	if body == nil || len(out.TransferEncoding) != 1 || out.TransferEncoding[0] != "chunked" {
		t.Fatalf("the outbound request has Transfer-Encoding %q", out.TransferEncoding)
	}
}

// A GET whose body of unknown length comes late passes whole. Under the race
// detector, this also shows that no goroutine but the writer of the request
// uses the buffer of the request.
func TestAGETWithALateBodyPasses(t *testing.T) {
	got := make(chan string, 1)
	socket, _ := streamRealm(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- strings.Join(r.TransferEncoding, ",") + " " + string(b)
	}), DefaultMaxConnections, stillTimeout)
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(conn, "GET /"+readService+"/List HTTP/1.1\r\nHost: sealab\r\nTransfer-Encoding: chunked\r\n\r\n")
	time.Sleep(300 * time.Millisecond)
	io.WriteString(conn, "4\r\nlate\r\n0\r\n\r\n")
	if _, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: "GET"}); err != nil {
		t.Fatal(err)
	}
	if g := <-got; g != "chunked late" {
		t.Fatalf("the service received %q", g)
	}
}

// A Connection field folded over two lines names each of its headers, and
// none of them reaches the client.
func TestAFoldedConnectionFieldNamesItsHeaders(t *testing.T) {
	upstream, conns := rawUpstream(t)
	socket, _, _ := boundRealm(t, upstream, DefaultMaxConnections, stillTimeout)
	client, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	io.WriteString(client, "POST /"+readService+"/Call HTTP/1.1\r\nHost: sealab\r\nContent-Length: 2\r\n\r\n{}")
	service, _ := nextUpstream(t, conns)
	io.WriteString(service, "HTTP/1.1 200 OK\r\nConnection: close,\r\n X-Hop\r\nX-Hop: 1\r\nX-End: kept\r\nContent-Length: 2\r\n\r\nok")
	client.SetDeadline(time.Now().Add(3 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(client), &http.Request{Method: "POST"})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := resp.Header["X-Hop"]; ok {
		t.Fatalf("the client saw X-Hop: %q, which the folded Connection field names", v)
	}
	if resp.Header.Get("X-End") != "kept" {
		t.Fatalf("the client saw %v", resp.Header)
	}
}

// The status of an answer reaches the client when the service sends it, also
// when the first byte of the body comes later.
func TestTheStatusPassesBeforeTheBody(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	socket, _ := streamRealm(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusAccepted)
		w.(http.Flusher).Flush()
		<-release
	}), DefaultMaxConnections, stillTimeout)
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	io.WriteString(conn, "POST /"+readService+"/Call HTTP/1.1\r\nHost: sealab\r\nContent-Length: 2\r\n\r\n{}")
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: "POST"})
	if err != nil {
		t.Fatalf("no status while the service holds its body: %v", err)
	}
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

// A body of known length that arrives in parts of many sizes reaches the
// service whole and unchanged.
func TestABodyThatArrivesInPartsPassesUnchanged(t *testing.T) {
	got := make(chan string, 1)
	socket, _ := streamRealm(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sum, n := hashOf(r.Body, make([]byte, 32<<10))
		got <- sum + " " + strconv.FormatInt(n, 10)
	}), DefaultMaxConnections, stillTimeout)
	var parts []string
	var whole strings.Builder
	for i := range 24 {
		p := strings.Repeat(string(rune('a'+i)), 700+i*301)
		parts = append(parts, p)
		whole.WriteString(p)
	}
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(conn, "POST /"+readService+"/Call HTTP/1.1\r\nHost: sealab\r\nContent-Length: "+strconv.Itoa(whole.Len())+"\r\n\r\n")
	for _, p := range parts {
		io.WriteString(conn, p)
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: "POST"}); err != nil {
		t.Fatal(err)
	}
	want, n := hashOf(strings.NewReader(whole.String()), make([]byte, 32<<10))
	if g := <-got; g != want+" "+strconv.FormatInt(n, 10) {
		t.Fatalf("the service received %s, want %s %d", g, want, n)
	}
}
