package linker

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"tangled.org/olix0r.net/sealab/internal/paths"
	"testing"
	"time"
)

// relayed returns the handler of a connection that switched to /sys/task of the
// demo realm, on which h answers each endpoint, as Upstream answers Output from
// the Runner. A request names an endpoint below readService, and so does what h
// gets.
func relayed(t *testing.T, h http.Handler, log *slog.Logger) http.Handler {
	t.Helper()
	l := &Linker{host: hostOf(nil), log: log, realms: map[string]*child{}, hidden: map[string]bool{}, cascadeCtx: context.Background()}
	own := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = "/" + readService + strings.TrimPrefix(r.URL.Path, "/"+TaskService)
		h.ServeHTTP(w, r)
	})
	realm, err := newRealmHeld("demo", demoPath, &realmTable{l: l, own: own}, newHeldSet(map[string]paths.Bind{sysTaskName: lentBind(sysTaskName, TaskService)}, heldWords{}), false, log)
	if err != nil {
		t.Fatal(err)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = strings.TrimPrefix(r.URL.Path, "/"+readService)
		realm.serveCall(w, r, strings.Split(sysTaskName, "/"), realm.traceOf(http.Header{}, nil))
	})
}

const sysTaskName = "sys/task"

// streamRealm serves relayed over h, behind Upstream, on a socket with NewServer on
// a boundListener whose bound is max and whose stillness is still.
func streamRealm(t *testing.T, h http.Handler, max int, still time.Duration) (socket string, log *syncBuffer) {
	t.Helper()
	socket, _, log = boundRealm(t, serveUnix(t, h), max, still)
	return socket, log
}

// boundRealm is streamRealm of the server that listens on upstream, and also
// returns the listener, which counts its open connections.
func boundRealm(t *testing.T, upstream string, max int, still time.Duration) (socket string, bound *boundListener, log *syncBuffer) {
	t.Helper()
	return boundRealmWith(t, Upstream(upstream), max, still, func(*boundListener) {})
}

// boundRealmWith is boundRealm of the handler h, with a change to the listener before
// it serves.
func boundRealmWith(t *testing.T, h http.Handler, max int, still time.Duration, mod func(*boundListener)) (socket string, bound *boundListener, log *syncBuffer) {
	t.Helper()
	log = &syncBuffer{}
	logger := slog.New(slog.NewJSONHandler(log, nil))
	srv := NewServer(relayed(t, h, logger), nil)
	socket = filepath.Join(shortDir(t), "sealab.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	bound = newBoundListener(ln, max, still, "demo", logger)
	mod(bound)
	go srv.Serve(bound)
	t.Cleanup(func() { srv.Close() })
	return socket, bound, log
}

// pattern is a reader of n bytes of a fixed pattern that allocates nothing
// as it is read.
type pattern struct{ left int64 }

func (p *pattern) Read(b []byte) (int, error) {
	if p.left <= 0 {
		return 0, io.EOF
	}
	if int64(len(b)) > p.left {
		b = b[:p.left]
	}
	for i := range b {
		b[i] = byte(i % 251)
	}
	p.left -= int64(len(b))
	return len(b), nil
}

func hashOf(r io.Reader, buf []byte) (string, int64) {
	h := sha256.New()
	n, _ := io.CopyBuffer(struct{ io.Writer }{h}, struct{ io.Reader }{r}, buf)
	return hex.EncodeToString(h.Sum(nil)), n
}

func patternHash(n int64) string {
	s, _ := hashOf(&pattern{n}, make([]byte, 32<<10))
	return s
}

func unixClient(socket string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
		DisableKeepAlives: true,
	}}
}

// A body and an answer far above 1 MiB pass through the Linker whole, and the
// Linker holds neither: what the whole process allocates while they pass is a
// small part of their size. The stand-in service reads the whole body before
// it answers, as a stream goes one way at a time, and holds neither either.
func TestABodyAndAnAnswerFarAbove1MiBPassAndTheLinkerHoldsNeither(t *testing.T) {
	const size = 64 << 20
	var got atomic.Value
	socket, _ := streamRealm(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sum, n := hashOf(r.Body, make([]byte, 32<<10))
		got.Store(fmt.Sprintf("%s %d", sum, n))
		w.Header().Set("Content-Type", "application/octet-stream")
		io.CopyBuffer(struct{ io.Writer }{w}, &pattern{size}, make([]byte, 32<<10))
	}), DefaultMaxConnections, stillTimeout)
	want := patternHash(size)

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	req, _ := http.NewRequest("POST", "http://sealab/"+readService+"/Stream", &pattern{size})
	req.ContentLength = size
	resp, err := unixClient(socket).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	sum, n := hashOf(resp.Body, make([]byte, 32<<10))
	resp.Body.Close()
	runtime.ReadMemStats(&after)

	if resp.StatusCode != http.StatusOK || sum != want || n != size {
		t.Fatalf("answer %d of %d bytes, hash %s; want 200, %d bytes, %s", resp.StatusCode, n, sum, size, want)
	}
	if g := got.Load(); g != fmt.Sprintf("%s %d", want, size) {
		t.Fatalf("the service received %v, want %s %d", g, want, size)
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("%d MiB passed each way; the process allocated %d KiB", size>>20, allocated>>10)
	if allocated > 8<<20 {
		t.Fatalf("the process allocated %d bytes while %d bytes passed each way; a part holds a stream", allocated, size)
	}
}

// Each hop is framed anew. No hop-by-hop header, no header that Connection
// names, and no trailer passes in either direction. A client that names Sealab-Realm in
// Connection neither drops nor forges the realm's header.
func TestEachHopIsFramedAnew(t *testing.T) {
	type got struct {
		header, trailer http.Header
		body            string
	}
	seen := make(chan got, 1)
	socket, _ := streamRealm(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen <- got{r.Header.Clone(), r.Trailer.Clone(), string(body)}
		// The service's own server would rewrite Connection, so the
		// answer is written as raw bytes.
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			panic(err)
		}
		defer conn.Close()
		buf.WriteString("HTTP/1.1 200 OK\r\nConnection: close, X-Answer-Hop\r\nX-Answer-Hop: 1\r\n" +
			"Keep-Alive: timeout=5\r\nProxy-Authenticate: Basic\r\nX-Answer-End: kept\r\n" +
			"Trailer: X-Answer-Trailer\r\nTransfer-Encoding: chunked\r\n\r\n" +
			"6\r\nanswer\r\n0\r\nX-Answer-Trailer: t\r\n\r\n")
		buf.Flush()
	}), DefaultMaxConnections, stillTimeout)

	raw := "POST /" + readService + "/List HTTP/1.1\r\nHost: sealab\r\n" +
		"Connection: keep-alive, X-Hop, Sealab-Realm\r\n" +
		"X-Hop: 1\r\nKeep-Alive: timeout=5\r\nTe: trailers\r\nProxy-Authorization: Basic eDp4\r\n" +
		"Sealab-Realm: /forged\r\nX-End: kept\r\n" +
		"Transfer-Encoding: chunked\r\nTrailer: X-Trailer\r\n\r\n" +
		"2\r\n{}\r\n0\r\nX-Trailer: t\r\n\r\n"
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(conn, raw)
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: "POST"})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)

	g := <-seen
	if v := g.header.Values("Sealab-Realm"); !slices.Equal(v, []string{demoPath.String()}) {
		t.Errorf("the service saw Sealab-Realm %q, want only %q", v, demoPath)
	}
	// The Linker's own framing of the hop to the service is one request
	// on a connection that then closes.
	if c := g.header.Values("Connection"); len(c) > 1 || len(c) == 1 && c[0] != "close" {
		t.Errorf("the service saw Connection: %q", c)
	}
	for _, name := range []string{"X-Hop", "Keep-Alive", "Te", "Proxy-Authorization", "Trailer", "Transfer-Encoding"} {
		if v, ok := g.header[name]; ok {
			t.Errorf("the service saw %s: %q", name, v)
		}
	}
	if ua, ok := g.header["User-Agent"]; ok {
		t.Errorf("the Linker added User-Agent: %q", ua)
	}
	if g.header.Get("X-End") != "kept" || g.body != "{}" {
		t.Errorf("the service saw %v and the body %q", g.header, g.body)
	}
	if len(g.trailer) != 0 {
		t.Errorf("the service saw the trailers %v", g.trailer)
	}

	if resp.StatusCode != http.StatusOK || string(body) != "answer" || resp.Header.Get("X-Answer-End") != "kept" {
		t.Fatalf("answer %d %q %v", resp.StatusCode, body, resp.Header)
	}
	for _, name := range []string{"X-Answer-Hop", "Keep-Alive", "Proxy-Authenticate", "Trailer"} {
		if v, ok := resp.Header[name]; ok {
			t.Errorf("the client saw %s: %q", name, v)
		}
	}
	if c := resp.Header.Get("Connection"); c != "" && !strings.EqualFold(c, "close") && !strings.EqualFold(c, "keep-alive") {
		t.Errorf("the client saw Connection: %q", c)
	}
	if len(resp.Trailer) != 0 {
		t.Errorf("the client saw the trailers %v", resp.Trailer)
	}
}

// An answer that a service gives before the body has ended passes, also when
// the client sends no more of the body, and the Linker then stops reading
// the body.
func TestAnAnswerBeforeTheBodysEndPasses(t *testing.T) {
	for name, head := range map[string]string{
		"chunked":     "Transfer-Encoding: chunked\r\n\r\n400\r\n" + strings.Repeat("x", 0x400) + "\r\n",
		"with length": "Content-Length: 67108864\r\n\r\n" + strings.Repeat("x", 0x400),
	} {
		t.Run(name, func(t *testing.T) {
			socket, log := streamRealm(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusRequestEntityTooLarge)
				io.WriteString(w, `{"error":"too large"}`)
			}), DefaultMaxConnections, stillTimeout)
			conn, err := net.Dial("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			io.WriteString(conn, "POST /"+readService+"/Call HTTP/1.1\r\nHost: sealab\r\n"+head)
			// The client sends no more, and waits for the answer.
			conn.SetReadDeadline(time.Now().Add(3 * time.Second))
			br := bufio.NewReader(conn)
			resp, err := http.ReadResponse(br, &http.Request{Method: "POST"})
			if err != nil {
				t.Fatalf("no answer while the body is open: %v", err)
			}
			body, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != http.StatusRequestEntityTooLarge || string(body) != `{"error":"too large"}` {
				t.Fatalf("answer %d %q %v", resp.StatusCode, body, err)
			}
			if !resp.Close {
				t.Errorf("the answer does not close the connection, which can carry no other request")
			}
			if lines := waitForLines(t, log, 1); len(lines) != 1 || lines[0].Status != http.StatusRequestEntityTooLarge || lines[0].Aborted {
				t.Fatalf("log lines %+v", lines)
			}
			// The Linker reads no more of the body: what the client can
			// still send is what the socket buffers hold, and not the rest
			// of a body of 64 MiB.
			conn.SetWriteDeadline(time.Now().Add(time.Second))
			var sent int
			chunk := []byte(strings.Repeat("x", 32<<10))
			for sent < 64<<20 {
				n, err := conn.Write(chunk)
				sent += n
				if err != nil {
					break
				}
			}
			if sent >= 16<<20 {
				t.Fatalf("the client sent %d more bytes after the answer", sent)
			}
		})
	}
}

// A 101 and every 3xx from a service become unavailable.
func TestA101AndEveryRedirectBecomeUnavailable(t *testing.T) {
	for _, c := range []struct {
		status   int
		location string
	}{
		{http.StatusSwitchingProtocols, ""},
		{http.StatusMultipleChoices, ""},
		{http.StatusMovedPermanently, "/" + writeService + "/Start"},
		{http.StatusFound, "/" + writeService + "/Start"},
		{http.StatusSeeOther, "http://elsewhere.invalid/"},
		{http.StatusNotModified, ""},
		{http.StatusTemporaryRedirect, "/" + writeService + "/Start"},
		{http.StatusPermanentRedirect, "/" + writeService + "/Start"},
	} {
		t.Run(strconv.Itoa(c.status), func(t *testing.T) {
			socket, log := streamRealm(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if c.location != "" {
					w.Header().Set("Location", c.location)
				}
				if c.status == http.StatusSwitchingProtocols {
					w.Header().Set("Connection", "Upgrade")
					w.Header().Set("Upgrade", "tunnel")
				}
				w.WriteHeader(c.status)
			}), DefaultMaxConnections, stillTimeout)
			got := exchange(t, socket, "POST /"+readService+"/List HTTP/1.1\r\nHost: sealab\r\nContent-Length: 2\r\n\r\n{}", 1, "POST")
			if len(got) != 1 {
				t.Fatalf("%d answers, want 1", len(got))
			}
			wantRawCode(t, got[0], http.StatusServiceUnavailable, "unavailable")
			if l := got[0].header.Get("Location"); l != "" {
				t.Fatalf("the client saw Location %q", l)
			}
			if lines := waitForLines(t, log, 1); len(lines) != 1 || lines[0].Status != http.StatusServiceUnavailable {
				t.Fatalf("log lines %+v", lines)
			}
		})
	}
}

// No 1xx answer of a service reaches the client: the first answer that the
// client reads is the final one.
func TestNo1xxIsRelayed(t *testing.T) {
	socket, _ := streamRealm(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Link", "</x>; rel=preload")
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Del("Link")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, "{}")
	}), DefaultMaxConnections, stillTimeout)
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	io.WriteString(conn, "POST /"+readService+"/List HTTP/1.1\r\nHost: sealab\r\nContent-Length: 2\r\n\r\n{}")
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: "POST"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Link") != "" {
		t.Fatalf("the first answer is %d %v, want the final 200", resp.StatusCode, resp.Header)
	}
}

// The log line of a call that streams is written once, at its end, with the
// final status.
func TestTheLogLineOfAStreamIsWrittenAtItsEnd(t *testing.T) {
	release := make(chan struct{})
	socket, log := streamRealm(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: 1\n\n")
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, "data: 2\n\n")
	}), DefaultMaxConnections, stillTimeout)
	resp, err := unixClient(socket).Post("http://sealab/"+readService+"/Stream", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)
	if line, err := br.ReadString('\n'); err != nil || line != "data: 1\n" {
		t.Fatalf("the first event is %q %v", line, err)
	}
	if lines := callLines(t, log); len(lines) != 0 {
		t.Fatalf("log lines %+v while the call streams", lines)
	}
	close(release)
	rest, _ := io.ReadAll(br)
	if string(rest) != "\ndata: 2\n\n" {
		t.Fatalf("the rest is %q", rest)
	}
	lines := waitForLines(t, log, 1)
	if len(lines) != 1 || lines[0].Status != http.StatusOK || lines[0].Aborted || lines[0].Endpoint != "Stream" {
		t.Fatalf("log lines %+v, want one line with status 200", lines)
	}
}

// A body that still moves and an answer that still moves are not bounded:
// each passes for longer than the stillness. A call on which nothing moves
// for the stillness is cut, and so is a kept connection that sends no
// request.
func TestOnlyStillnessEndsACall(t *testing.T) {
	const still = 300 * time.Millisecond
	const step = 50 * time.Millisecond
	const steps = 20 // 1 second, above the stillness
	socket, _ := streamRealm(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + readService + "/Count":
			n, _ := io.Copy(io.Discard, r.Body)
			fmt.Fprint(w, n)
		case "/" + readService + "/Drip":
			for range steps {
				io.WriteString(w, ".")
				w.(http.Flusher).Flush()
				time.Sleep(step)
			}
		case "/" + readService + "/Late":
			time.Sleep(3 * still)
			io.WriteString(w, "late")
		}
	}), DefaultMaxConnections, still)
	client := unixClient(socket)

	pr, pw := io.Pipe()
	go func() {
		for range steps {
			pw.Write([]byte("."))
			time.Sleep(step)
		}
		pw.Close()
	}()
	resp, err := client.Post("http://sealab/"+readService+"/Count", "", pr)
	if err != nil {
		t.Fatalf("a body that moves for %v: %v", step*steps, err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != strconv.Itoa(steps) {
		t.Fatalf("a body that moves: the service counted %q, want %d", body, steps)
	}

	resp, err = client.Post("http://sealab/"+readService+"/Drip", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err = io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || len(body) != steps {
		t.Fatalf("an answer that moves: %d bytes, %v; want %d", len(body), err, steps)
	}

	resp, err = client.Post("http://sealab/"+readService+"/Late", "", nil)
	if err == nil {
		body, err = io.ReadAll(resp.Body)
		resp.Body.Close()
		if err == nil {
			t.Fatalf("a call on which nothing moves for %v was answered %d %q", 3*still, resp.StatusCode, body)
		}
	}

	// A kept connection: one request is answered, and then the client
	// sends nothing.
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * still))
	io.WriteString(conn, "POST /"+readService+"/Count HTTP/1.1\r\nHost: sealab\r\nContent-Length: 1\r\n\r\n.")
	br := bufio.NewReader(conn)
	resp, err = http.ReadResponse(br, &http.Request{Method: "POST"})
	if err != nil {
		t.Fatal(err)
	}
	body, err = io.ReadAll(resp.Body)
	if err != nil || string(body) != "1" || resp.Close {
		t.Fatalf("the first request of a kept connection: %q %v, close %v", body, err, resp.Close)
	}
	start := time.Now()
	_, err = br.ReadByte()
	if !errors.Is(err, io.EOF) || time.Since(start) > 5*still {
		t.Fatalf("an idle kept connection: %v after %v, want the end of the stream after about %v", err, time.Since(start), still)
	}
}
