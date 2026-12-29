// Package connecttest is a stand-in for a Linker that speaks
// sealab.olix0r.net/connect/v1 (docs/reference/connect.md), for the tests of a
// client. It gates each ask by the paths that the test gives it, and serves
// each connection itself, as the Linker and the server that it hands the
// connection to would.
package connecttest

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
)

// Ask is one ask that the stand-in got.
type Ask struct {
	Path   string
	Header http.Header
}

// Linker is the stand-in. Socket is its socket.
type Linker struct {
	Socket string

	mu    sync.Mutex
	names map[string]func(net.Conn, *bufio.Reader)
	rest  http.Handler
	asks  []Ask
	conns map[net.Conn]bool
}

// New starts a stand-in that holds no name. It ends with the test.
func New(t testing.TB) *Linker {
	t.Helper()
	// A directory with a short path: the path of a socket has a bound.
	dir, err := os.MkdirTemp("", "ct")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	l := &Linker{Socket: filepath.Join(dir, "s.sock"), names: map[string]func(net.Conn, *bufio.Reader){}, conns: map[net.Conn]bool{}}
	ln, err := net.Listen("unix", l.Socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ln.Close()
		l.Cut()
	})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			l.mu.Lock()
			l.conns[conn] = true
			l.mu.Unlock()
			go l.gate(conn)
		}
	}()
	return l
}

// Serve holds the name at path as a server of HTTP whose ask gives wire, "h2c"
// or "http/1.1". The handler sees the path of a request after the switch.
func (l *Linker) Serve(path, wire string, h http.Handler) { l.hold(path, serve(wire, h)) }

// Realm holds each name that the stand-in does not hold otherwise: h serves it
// over h2c, and sees each request by its path in the realm, the name and then
// the endpoint. List of /sys/service comes to h as GET of "/", and Describe as
// GET of the path, or as GET /@ID:PATH when its input names the realm ID.
func (l *Linker) Realm(h http.Handler) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rest = h
}

// inRealm is h as the server of the name at path.
func inRealm(path string, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.Clone(r.Context())
		switch {
		case path == "/sys/service" && (r.URL.Path == "/List" || r.URL.Path == "/Describe"):
			var in struct{ Realm, Service string }
			json.NewDecoder(r.Body).Decode(&in)
			list := r.URL.Path == "/List"
			r.Method, r.URL.Path, r.Body, r.ContentLength = http.MethodGet, in.Service, http.NoBody, 0
			r.Header.Del("Content-Type")
			if in.Realm != "" {
				r.URL.Path = "/@" + in.Realm + ":" + strings.TrimPrefix(in.Service, "/")
			}
			if list {
				r.URL.Path = "/"
			}
		case r.URL.Path == "/":
			r.URL.Path = path
		default:
			r.URL.Path = path + r.URL.Path
		}
		r.URL.RawPath = ""
		r.RequestURI = r.URL.RequestURI()
		h.ServeHTTP(w, r)
	})
}

// serve is the holder of a server of HTTP.
func serve(wire string, h http.Handler) func(net.Conn, *bufio.Reader) {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(wire == "h2c")
	return func(conn net.Conn, br *bufio.Reader) {
		switched(conn, wire, "")
		srv := &http.Server{Handler: h, Protocols: protocols}
		srv.Serve(&oneConn{conn: &buffered{conn, br}})
	}
}

// Discovery holds /sys/service: List answers list, and Describe answers the
// description of the path, or not_found for a path that has none.
func (l *Linker) Discovery(list string, descriptions map[string]string) {
	l.Serve("/sys/service", "h2c", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Service string `json:"service"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		switch d, ok := descriptions[in.Service]; {
		case r.URL.Path == "/List":
			io.WriteString(w, list)
		case r.URL.Path == "/Describe" && ok:
			io.WriteString(w, d)
		default:
			service.WriteError(w, service.Errorf(service.NotFound, "no name %s", in.Service))
		}
	}))
}

// Frames holds the name at path as a task's connection with the id: run gets
// the line of the start object, and the connection after it, both ways. The
// connection closes when run returns.
func (l *Linker) Frames(path, id string, run func(start string, in io.Reader, out io.Writer)) {
	l.hold(path, func(conn net.Conn, br *bufio.Reader) {
		defer conn.Close()
		start, err := br.ReadString('\n')
		if err != nil {
			return
		}
		switched(conn, "frames", id)
		run(start, br, conn)
	})
}

// Raw holds the name at path: f gets the connection after the head of the ask,
// with no answer sent, and the reader of its bytes. Switch sends the 101.
func (l *Linker) Raw(path string, f func(net.Conn, *bufio.Reader)) { l.hold(path, f) }

// Switch answers an ask with a 101 that names the wire.
func Switch(conn net.Conn, wire string) { switched(conn, wire, "") }

// Refuse answers each ask for path with the error.
func (l *Linker) Refuse(path, code, message string) {
	l.hold(path, func(conn net.Conn, _ *bufio.Reader) { refuse(conn, code, message) })
}

func (l *Linker) hold(path string, f func(net.Conn, *bufio.Reader)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.names[path] = f
}

// Asks returns the asks so far.
func (l *Linker) Asks() []Ask {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]Ask(nil), l.asks...)
}

// Paths returns the paths of the asks so far.
func (l *Linker) Paths() []string {
	var paths []string
	for _, a := range l.Asks() {
		paths = append(paths, a.Path)
	}
	return paths
}

// Cut closes each connection, as a restart of a server does.
func (l *Linker) Cut() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for c := range l.conns {
		c.Close()
		delete(l.conns, c)
	}
}

// gate reads the head of one request, refuses one that is no ask, and hands
// the connection to the holder of the name.
func (l *Linker) gate(conn net.Conn) {
	br := bufio.NewReader(conn)
	req, err := http.ReadRequest(br)
	if err != nil {
		conn.Close()
		return
	}
	if req.Method != http.MethodGet || req.Header.Get("Upgrade") != "sealab-connect/1" || !strings.EqualFold(req.Header.Get("Connection"), "Upgrade") || req.Host != "sealab" || req.ContentLength != 0 {
		refuse(conn, service.InvalidArgument, "the request is no ask")
		return
	}
	l.mu.Lock()
	l.asks = append(l.asks, Ask{req.RequestURI, req.Header})
	f := l.names[req.RequestURI]
	if f == nil && l.rest != nil {
		f = serve("h2c", inRealm(req.RequestURI, l.rest))
	}
	l.mu.Unlock()
	if f == nil {
		refuse(conn, service.NotFound, "the realm holds no name "+req.RequestURI)
		return
	}
	f(conn, br)
}

func switched(conn net.Conn, wire, id string) {
	head := "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: sealab-connect/1\r\nSealab-Wire: " + wire + "\r\n"
	if id != "" {
		head += "Task-Id: " + id + "\r\n"
	}
	io.WriteString(conn, head+"\r\n")
}

func refuse(conn net.Conn, code, message string) {
	defer conn.Close()
	status, body := service.EncodeError(&service.Error{Code: code, Message: message})
	resp := &http.Response{StatusCode: status, ProtoMajor: 1, ProtoMinor: 1, Close: true,
		Header:        http.Header{"Content-Type": {"application/json"}},
		ContentLength: int64(len(body)), Body: io.NopCloser(strings.NewReader(string(body)))}
	resp.Write(conn)
}

// buffered is a connection whose first bytes a reader holds.
type buffered struct {
	net.Conn
	r *bufio.Reader
}

func (b *buffered) Read(p []byte) (int, error) { return b.r.Read(p) }

// oneConn is a listener of one connection. Its second Accept waits for the end
// of that connection, so that Serve returns then.
type oneConn struct {
	conn net.Conn
	done chan struct{}
}

func (o *oneConn) Accept() (net.Conn, error) {
	if o.done != nil {
		<-o.done
		return nil, net.ErrClosed
	}
	o.done = make(chan struct{})
	return &closing{Conn: o.conn, done: o.done}, nil
}

func (o *oneConn) Close() error   { return nil }
func (o *oneConn) Addr() net.Addr { return o.conn.LocalAddr() }

type closing struct {
	net.Conn
	once sync.Once
	done chan struct{}
}

func (c *closing) Close() error {
	c.once.Do(func() { close(c.done) })
	return c.Conn.Close()
}
