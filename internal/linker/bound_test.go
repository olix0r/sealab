package linker

import (
	"bufio"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/http2"

	"tangled.org/olix0r.net/sealab/service"
)

// keptConn is a connection that has had one request answered and stays open.
type keptConn struct {
	net.Conn
	br *bufio.Reader
}

// call sends GET path on c and reads the answer.
func (c *keptConn) call(t *testing.T, path string) (*http.Response, []byte) {
	t.Helper()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(c, "GET "+path+" HTTP/1.1\r\nHost: sealab\r\n\r\n"); err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	resp, err := http.ReadResponse(c.br, &http.Request{Method: "GET"})
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	return resp, body
}

// ask asks on c for a service of the Linker's own, which holds the connection in the
// Linker, and reads the answer.
func (c *keptConn) ask(t *testing.T) (*http.Response, []byte) {
	t.Helper()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(c, askHead("/"+ServicePath)); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(c.br, &http.Request{Method: "GET"})
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, body
}

func dialKept(t *testing.T, socket string) *keptConn {
	t.Helper()
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return &keptConn{conn, bufio.NewReader(conn)}
}

// wantBound opens max connections to socket, each of which is switched to a
// service of the Linker's own and stays open, and checks that one more gets unavailable and is closed. It
// returns the open connections.
func wantBound(t *testing.T, socket string, max int) []*keptConn {
	t.Helper()
	var open []*keptConn
	for i := range max {
		c := dialKept(t, socket)
		if resp, body := c.ask(t); resp.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("connection %d under the bound: %d %s", i+1, resp.StatusCode, body)
		}
		open = append(open, c)
	}
	over := dialKept(t, socket)
	resp, body := over.ask(t)
	var e service.Error
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Content-Type") != "application/json" ||
		json.Unmarshal(body, &e) != nil || e.Code != service.Unavailable || e.Message == "" {
		t.Fatalf("the connection above the bound: %d %q %s, want 503 unavailable", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	if n, err := over.br.ReadByte(); err != io.EOF {
		t.Fatalf("the connection above the bound stays open: %v %v", n, err)
	}
	return open
}

// The bound on connections holds for each realm socket apart: one realm at
// its bound refuses a connection, and another realm still answers. A place
// that a closed connection frees serves a new one.
func TestEachRealmSocketBoundsItsOwnConnections(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) { c.MaxConnections = 3 })
	a := startTask(t, rootCaller(l), `["/`+serviceA+`","/`+ServicePath+`"]`)
	b := startTask(t, rootCaller(l), `["/`+serviceA+`"]`)

	open := wantBound(t, socketOf(dir, a), 3)

	other := mustCall(t, socketCaller(socketOf(dir, b)), "GET", "/"+serviceA, "")
	if other.status != http.StatusOK {
		t.Fatalf("another realm answers %d %s", other.status, other.body)
	}

	open[0].Close()
	waitFor(t, func() bool {
		got, err := socketCaller(socketOf(dir, a))("GET", "/"+serviceA, "")
		return err == nil && got.status == http.StatusOK
	})
}

// The root realm's socket is bound as any other.
func TestTheRootSocketIsBound(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), func(c *Config) { c.MaxConnections = 2 })
	socket := filepath.Join(shortDir(t), "root.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(l.Root(), nil)
	go srv.Serve(l.Listener(ln))
	t.Cleanup(func() { srv.Close() })
	wantBound(t, socket, 2)
}

// boundServer serves h on a new socket through a boundListener of bound max
// whose refusals last refuse, and returns the socket.
func boundServer(t *testing.T, h http.Handler, max int, refuse time.Duration) string {
	t.Helper()
	socket := filepath.Join(shortDir(t), "sealab.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	bound := newBoundListener(ln, max, stillTimeout, "demo", slog.New(slog.DiscardHandler))
	bound.refuseTimeout = refuse
	srv := NewServer(h, nil)
	go srv.Serve(bound)
	t.Cleanup(func() { srv.Close() })
	return socket
}

func wantRefused(t *testing.T, c *keptConn) {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(c.br, &http.Request{Method: "GET"})
	if err != nil {
		t.Fatalf("a connection above the bound gets no answer: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	var e service.Error
	if resp.StatusCode != http.StatusServiceUnavailable || json.Unmarshal(body, &e) != nil || e.Code != service.Unavailable {
		t.Fatalf("a connection above the bound: %d %s, want 503 unavailable", resp.StatusCode, body)
	}
	if !strings.HasPrefix(e.Message, "this realm's socket has 1 open connections") {
		t.Errorf("the refusal says %q, want it to name this realm's socket", e.Message)
	}
}

// Every connection above the bound gets unavailable: one whose head never
// ends, and each of many at once, more than the refusals that run at once.
func TestEveryConnectionAboveTheBoundGetsUnavailable(t *testing.T) {
	const refuse = 300 * time.Millisecond
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {})
	path := "/" + readService

	t.Run("a head that never ends", func(t *testing.T) {
		socket := boundServer(t, ok, 1, refuse)
		dialKept(t, socket).call(t, path)
		over := dialKept(t, socket)
		io.WriteString(over, "GET "+path+" HTTP/1.1\r\n")
		wantRefused(t, over)
	})

	t.Run("more than the refusals at once", func(t *testing.T) {
		socket := boundServer(t, ok, 1, refuse)
		dialKept(t, socket).call(t, path)
		// Each client keeps its connection open, so each refusal lasts
		// until its time ends.
		over := make([]*keptConn, maxRefusing+4)
		for i := range over {
			over[i] = dialKept(t, socket)
			io.WriteString(over[i], "GET "+path+" HTTP/1.1\r\nHost: sealab\r\n\r\n")
		}
		for _, c := range over {
			wantRefused(t, c)
		}
	})
}

// A client of HTTP/2 that Go writes gets the refusal of a connection in
// frames: Go's client reads the 503 and its code.
func TestAConnectionAboveTheBoundGetsUnavailableOnHTTP2(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {})
	socket := boundServer(t, ok, 1, 2*time.Second)
	dialKept(t, socket).call(t, "/"+readService)
	resp, err := clientH2(socket).Get("http://sealab/" + readService)
	if err != nil {
		t.Fatalf("a connection above the bound gets no answer: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var e service.Error
	if resp.ProtoMajor != 2 || resp.StatusCode != http.StatusServiceUnavailable || json.Unmarshal(body, &e) != nil || e.Code != service.Unavailable {
		t.Fatalf("a connection above the bound: %s %d %s, want HTTP/2 503 unavailable", resp.Proto, resp.StatusCode, body)
	}
	if want := "this realm's socket has 1 open connections, its bound; close one"; e.Message != want {
		t.Fatalf("the refusal says %q, want %q", e.Message, want)
	}
}

// refusalFrames is what readRefusal read: each frame as its type and stream,
// the decoded head, the payload of the DATA frame, and the GOAWAY frame with
// its debug data.
type refusalFrames struct {
	frames []string
	head   map[string]string
	data   string
	goaway *http2.GoAwayFrame
	debug  string
}

// readRefusal reads the frames that the server writes until it closes the
// connection.
func readRefusal(t *testing.T, c *h2conn) refusalFrames {
	t.Helper()
	c.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var got refusalFrames
	for {
		f, err := c.fr.ReadFrame()
		if err != nil {
			if err != io.EOF {
				t.Fatalf("after %v: %v", got.frames, err)
			}
			return got
		}
		name := f.Header().Type.String()
		switch f := f.(type) {
		case *http2.SettingsFrame:
			if f.IsAck() {
				name += " ACK"
			} else if f.NumSettings() != 0 {
				t.Errorf("the SETTINGS frame holds %d settings, want none", f.NumSettings())
			}
		case *http2.MetaHeadersFrame:
			got.head = map[string]string{}
			for _, hf := range f.Fields {
				got.head[hf.Name] = hf.Value
			}
			name += " " + strconv.Itoa(int(f.StreamID))
		case *http2.DataFrame:
			got.data = string(f.Data())
			name += " " + strconv.Itoa(int(f.StreamID))
			if f.StreamEnded() {
				name += " END_STREAM"
			}
		case *http2.GoAwayFrame:
			got.goaway = &http2.GoAwayFrame{LastStreamID: f.LastStreamID, ErrCode: f.ErrCode}
			got.debug = string(f.DebugData())
		}
		got.frames = append(got.frames, name)
	}
}

func TestTheRefusalOnHTTP2WritesTheFramesInOrder(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {})
	socket := boundServer(t, ok, 1, 2*time.Second)
	dialKept(t, socket).call(t, "/"+readService)
	c := dialH2(t, socket, false)
	id, err := c.open(h2req("GET", "/"+readService), true)
	if err != nil || id != 1 {
		t.Fatalf("stream %d: %v", id, err)
	}
	got := readRefusal(t, c)
	want := []string{"SETTINGS", "SETTINGS ACK", "HEADERS 1", "DATA 1 END_STREAM", "GOAWAY"}
	if !slices.Equal(got.frames, want) {
		t.Fatalf("frames %v, want %v", got.frames, want)
	}
	if got.head[":status"] != "503" || got.head["content-type"] != "application/json" || len(got.head) != 2 {
		t.Fatalf("head %v, want :status 503 and content-type application/json", got.head)
	}
	var e service.Error
	if json.Unmarshal([]byte(got.data), &e) != nil || e.Code != service.Unavailable || !strings.HasPrefix(e.Message, "this realm's socket has 1 open connections") {
		t.Fatalf("body %q", got.data)
	}
	if got.goaway.ErrCode != http2.ErrCodeNo || got.goaway.LastStreamID != 1 || got.debug != got.data {
		t.Fatalf("GOAWAY %v last stream %d, debug %q; want NO_ERROR, 1 and the body", got.goaway.ErrCode, got.goaway.LastStreamID, got.debug)
	}
}

// A client that sends the preface and no HEADERS frame gets the settings and a
// GOAWAY for no stream, within the time of the refusal.
func TestTheRefusalOnHTTP2WithNoHeadersEndsWithGoAwayForNoStream(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {})
	socket := boundServer(t, ok, 1, 300*time.Millisecond)
	dialKept(t, socket).call(t, "/"+readService)
	c := dialH2(t, socket, false)
	got := readRefusal(t, c)
	want := []string{"SETTINGS", "SETTINGS ACK", "GOAWAY"}
	if !slices.Equal(got.frames, want) || got.goaway.LastStreamID != 0 || got.goaway.ErrCode != http2.ErrCodeNo {
		t.Fatalf("frames %v, GOAWAY %+v; want %v for stream 0", got.frames, got.goaway, want)
	}
}
