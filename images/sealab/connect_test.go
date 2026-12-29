package sealab

// The stand-ins of these tests follow docs/reference/connect.md: a Linker that
// takes the asks of the module, and one that delivers connections to a server
// of the module.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// ask is one ask that a linker took.
type ask struct{ path, tp, upgrade, connection, host string }

// linked is one request on a switched connection: the number of its ask, and
// the request.
type linked struct {
	conn                      int
	ask, method, path, tp, in string
}

// linker is a stand-in for the Linker on a unix socket of its own. It answers
// each ask with 101 and then serves HTTP on the connection with handler.
type linker struct {
	socket string
	// wire is the value of Sealab-Wire, h2c when empty.
	wire string
	// refuse gives the status and the body that refuse an ask of path, or 0. A
	// status below 0 closes the connection with no answer.
	refuse func(path string) (int, string)
	// early is sent in the same write as the head of the 101.
	early string
	// handler answers a request on a switched connection, and the ask's path
	// is the value of askKey.
	handler http.HandlerFunc

	mu     sync.Mutex
	asks   []ask
	seen   []linked
	closed int
}

type askKey struct{}

type numbered struct {
	net.Conn
	r    *bufio.Reader
	n    int
	path string
}

func (c *numbered) Read(p []byte) (int, error) { return c.r.Read(p) }

type chanListener struct {
	c    chan net.Conn
	done chan struct{}
}

func (l chanListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.c:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}
func (l chanListener) Close() error   { close(l.done); return nil }
func (l chanListener) Addr() net.Addr { return &net.UnixAddr{} }

func startLinker(t *testing.T, l *linker) *linker {
	t.Helper()
	dir, err := os.MkdirTemp("", "sl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	l.socket = filepath.Join(dir, "sealab.sock")
	ln, err := net.Listen("unix", l.socket)
	if err != nil {
		t.Fatal(err)
	}
	switched := chanListener{make(chan net.Conn), make(chan struct{})}
	srv := &http.Server{
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, askKey{}, c.(*numbered))
		},
		ConnState: func(_ net.Conn, s http.ConnState) {
			if s == http.StateClosed {
				l.mu.Lock()
				l.closed++
				l.mu.Unlock()
			}
		},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c := r.Context().Value(askKey{}).(*numbered)
			b, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(b))
			l.mu.Lock()
			l.seen = append(l.seen, linked{c.n, c.path, r.Method, r.URL.Path, r.Header.Get("Traceparent"), string(b)})
			l.mu.Unlock()
			if l.handler != nil {
				l.handler(w, r)
				return
			}
			io.WriteString(w, "{}")
		}),
	}
	go srv.Serve(switched)
	t.Cleanup(func() { ln.Close(); srv.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				br := bufio.NewReader(c)
				req, err := http.ReadRequest(br)
				if err != nil {
					c.Close()
					return
				}
				l.mu.Lock()
				l.asks = append(l.asks, ask{req.Method + " " + req.URL.Path, req.Header.Get("Traceparent"),
					req.Header.Get("Upgrade"), req.Header.Get("Connection"), req.Host})
				n := len(l.asks)
				l.mu.Unlock()
				if l.refuse != nil {
					if status, body := l.refuse(req.URL.Path); status != 0 {
						if status < 0 {
							c.Close()
							return
						}
						fmt.Fprintf(c, "HTTP/1.1 %d No\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", status, len(body), body)
						c.Close()
						return
					}
				}
				wire := l.wire
				if wire == "" {
					wire = "h2c"
				}
				io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: sealab-connect/1\r\nSealab-Wire: "+wire+"\r\n\r\n"+l.early)
				select {
				case switched.c <- &numbered{Conn: c, r: br, n: n, path: req.URL.Path}:
				case <-switched.done:
					c.Close()
				}
			}()
		}
	}()
	return l
}

func (l *linker) state() ([]ask, []linked, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.asks), slices.Clone(l.seen), l.closed
}

func (l *linker) paths() (asks, calls []string) {
	a, s, _ := l.state()
	for _, x := range a {
		asks = append(asks, x.path)
	}
	for _, x := range s {
		calls = append(calls, fmt.Sprintf("%d %s %s %s", x.conn, x.ask, x.method, x.path))
	}
	return asks, calls
}

// connected runs program in python3 against l, and gives the one JSON value
// that it prints.
func connected(t *testing.T, l *linker, program string, env ...string) map[string]any {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is missing")
	}
	here, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	env = append([]string{"PYTHONPATH=" + here, "SEALAB_SOCKET=" + l.socket}, env...)
	out, err := runPython(py, "import json, os, sealab\n"+program, env, pythonLimit)
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return got
}

const attempt = `
try:
    print(json.dumps({"ok": sealab.%s}))
except sealab.Error as e:
    print(json.dumps({"code": e.code, "message": e.message, "status": e.status}))
`

func TestAConnectedCallAsksForTheNameAndReusesTheConnection(t *testing.T) {
	l := startLinker(t, &linker{})
	connected(t, l, `
sealab.call("/model/anthropic", "Messages", {"a": 1})
sealab.call("model/anthropic", "v1/count", {})
sealab.call("graph", "Cluster", {})
print(json.dumps({}))
`, "TRACEPARENT="+envTrace)
	asks, seen, _ := l.state()
	want := ask{"GET /model/anthropic", envTrace, "sealab-connect/1", "Upgrade", "sealab"}
	if len(asks) != 2 || asks[0] != want || asks[1].path != "GET /graph" {
		t.Errorf("the asks are %+v, want %+v and one of /graph", asks, want)
	}
	first := linked{1, "/model/anthropic", "POST", "/Messages", envTrace, `{"a": 1}`}
	if len(seen) != 3 || seen[0] != first || seen[1].conn != 1 || seen[1].path != "/v1/count" || seen[2].conn != 2 || seen[2].path != "/Cluster" {
		t.Errorf("the calls are %+v", seen)
	}
}

// The module reads the head of the 101 and no byte more: what follows is the
// server's. The stand-in sends the answer of the first call with the head.
func TestAConnectedCallKeepsTheBytesAfterTheHead(t *testing.T) {
	l := startLinker(t, &linker{early: "HTTP/1.1 200 OK\r\nContent-Length: 11\r\n\r\n{\"early\":1}"})
	got := connected(t, l, fmt.Sprintf(attempt, `call("a", "B", {})`))
	if ok, _ := got["ok"].(map[string]any); ok["early"] != 1.0 {
		t.Errorf("got %v", got)
	}
}

func TestARefusedAskIsTheErrorOfTheCall(t *testing.T) {
	l := startLinker(t, &linker{refuse: func(string) (int, string) {
		return 503, `{"code":"unavailable","message":"the server does not answer"}`
	}})
	got := connected(t, l, fmt.Sprintf(attempt, `call("a", "B", {})`))
	if got["code"] != "unavailable" || got["message"] != "the server does not answer" || got["status"] != 503.0 {
		t.Errorf("got %v", got)
	}
}

// The module speaks HTTP/1.1, which each server of HTTP takes. frames is no
// HTTP.
func TestAConnectedCallSpeaksHTTP11OnEitherWireOfHTTP(t *testing.T) {
	for _, wire := range []string{"h2c", "http/1.1", "frames"} {
		l := startLinker(t, &linker{wire: wire})
		got := connected(t, l, fmt.Sprintf(attempt, `call("a", "B", {})`))
		_, calls := l.paths()
		if wire == "frames" {
			if got["code"] != "internal" || len(calls) != 0 {
				t.Errorf("%s: got %v and %q", wire, got, calls)
			}
		} else if got["code"] != nil || len(calls) != 1 {
			t.Errorf("%s: got %v and %q", wire, got, calls)
		}
	}
}

func TestANameThatWouldBreakTheAskSendsNone(t *testing.T) {
	l := startLinker(t, &linker{})
	for _, name := range []string{`"a b"`, `"a\r\nSealab-Caller-Label: x"`, `"a\x7f"`} {
		got := connected(t, l, fmt.Sprintf(attempt, `call(`+name+`, "B", {})`))
		if got["code"] != "invalid_argument" {
			t.Errorf("%s: got %v", name, got)
		}
	}
	if asks, _ := l.paths(); len(asks) != 0 {
		t.Errorf("the asks are %q", asks)
	}
}

// A server can close a connection that waits, as sealab.serve does after its
// bound of a read. The next call asks again.
func TestAConnectedCallAsksAgainForAConnectionThatTheServerClosed(t *testing.T) {
	l := startLinker(t, &linker{handler: func(w http.ResponseWriter, r *http.Request) {
		c, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		buf.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\n{}")
		buf.Flush()
		c.Close()
	}})
	connected(t, l, `
import time
sealab.call("a", "B", {})
time.sleep(0.3)
sealab.call("a", "B", {})
print(json.dumps({}))
`)
	if asks, calls := l.paths(); len(asks) != 2 || len(calls) != 2 {
		t.Errorf("asks %q, calls %q", asks, calls)
	}
}

// Calls at once do not share a connection, and a call does not wait for
// another. One connection stays for the next call.
func TestConnectedCallsAtOnceDoNotWaitForEachOther(t *testing.T) {
	release := make(chan struct{})
	var once sync.Once
	l := startLinker(t, &linker{handler: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/Wait" {
			select {
			case <-release:
			case <-time.After(10 * time.Second):
				w.WriteHeader(503)
			}
		} else {
			once.Do(func() { close(release) })
		}
		io.WriteString(w, "{}")
	}})
	got := connected(t, l, `
import threading, time
waited = []
t = threading.Thread(target=lambda: waited.append(sealab.call("a", "Wait", {})))
t.start()
time.sleep(0.3)
sealab.call("a", "Go", {})
t.join()
sealab.call("a", "After", {})
print(json.dumps({"waited": waited, "idle": len(sealab._idle)}))
`)
	if w, _ := got["waited"].([]any); len(w) != 1 || got["idle"] != 1.0 {
		t.Errorf("got %v", got)
	}
	if asks, calls := l.paths(); len(asks) != 2 || len(calls) != 3 {
		t.Errorf("asks %q, calls %q", asks, calls)
	}
}

// A child of a fork has the connections of its parent, and two processes on
// one connection read each other's answers. The child asks for its own.
func TestAChildOfAForkAsksForItsOwnConnection(t *testing.T) {
	l := startLinker(t, &linker{})
	connected(t, l, `
sealab.call("a", "Parent", {})
pid = os.fork()
if pid == 0:
    sealab.call("a", "Child", {})
    os._exit(0)
os.waitpid(pid, 0)
sealab.call("a", "Parent", {})
print(json.dumps({}))
`)
	_, calls := l.paths()
	want := []string{"1 /a POST /Parent", "2 /a POST /Child", "1 /a POST /Parent"}
	if !slices.Equal(calls, want) {
		t.Errorf("calls %q, want %q", calls, want)
	}
}

// An answer that ends the connection, as a refusal of sealab.serve does, leaves
// none to reuse.
func TestAConnectedCallDropsAConnectionThatTheAnswerCloses(t *testing.T) {
	l := startLinker(t, &linker{handler: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		w.WriteHeader(409)
		io.WriteString(w, `{"code":"already_exists","message":"m"}`)
	}})
	got := connected(t, l, `
codes = []
for _ in range(2):
    try:
        sealab.call("a", "B", {})
    except sealab.Error as e:
        codes.append(e.code)
print(json.dumps({"codes": codes, "idle": len(sealab._idle)}))
`)
	if c, _ := got["codes"].([]any); len(c) != 2 || c[0] != "already_exists" || c[1] != "already_exists" || got["idle"] != 0.0 {
		t.Errorf("got %v", got)
	}
}

func TestAConnectedStreamGivesItsConnectionBackAtItsEndAlone(t *testing.T) {
	l := startLinker(t, &linker{handler: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/Changes" {
			ndjson(`{"n":1}`, `{"n":2}`)(w, r)
			return
		}
		io.WriteString(w, "{}")
	}})
	got := connected(t, l, `
whole = [x["n"] for x in sealab.stream("a", "Changes", {})]
sealab.call("a", "B", {})
for x in sealab.stream("a", "Changes", {}):
    break
sealab.call("a", "B", {})
print(json.dumps({"whole": whole}))
`)
	if w, _ := got["whole"].([]any); len(w) != 2 {
		t.Errorf("got %v", got)
	}
	// The stream that the program left takes its connection with it.
	_, calls := l.paths()
	want := []string{"1 /a POST /Changes", "1 /a POST /B", "1 /a POST /Changes", "2 /a POST /B"}
	if !slices.Equal(calls, want) {
		t.Errorf("calls %q, want %q", calls, want)
	}
}

func TestConnectedNamesAsksTheServiceOfTheSystem(t *testing.T) {
	l := startLinker(t, &linker{handler: func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"realm":{"name":"r"},"services":[],"cut":false}`)
	}})
	got := connected(t, l, fmt.Sprintf(attempt, `names()`))
	_, seen, _ := l.state()
	if len(seen) != 1 || seen[0].ask != "/sys/service" || seen[0].method != "POST" || seen[0].path != "/List" || seen[0].in != "{}" {
		t.Errorf("the calls are %+v", seen)
	}
	if ok, _ := got["ok"].(map[string]any); len(ok) != 3 {
		t.Errorf("got %v", got)
	}
}

// The module reads the protocol of a service of the system from
// /sys/service, and from the service itself in a realm that holds no
// /sys/service.
func TestAConnectedCallFindsAServiceOfTheSystemByItsDescription(t *testing.T) {
	const described = `{"service":"/sys/task","protocol":"sealab.olix0r.net/task/v1","endpoints":[]}`
	for name, held := range map[string]bool{"with /sys/service": true, "without": false} {
		t.Run(name, func(t *testing.T) {
			l := startLinker(t, &linker{
				refuse: func(path string) (int, string) {
					if path == "/sys/service" && !held {
						return 404, `{"code":"not_found","message":"no such name"}`
					}
					return 0, ""
				},
				handler: func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/Describe" || r.URL.Path == "/" {
						io.WriteString(w, described)
						return
					}
					io.WriteString(w, "{}")
				},
			})
			connected(t, l, `
sealab.call("sealab.task", "List", {})
sealab.call("sealab.task", "List", {})
print(json.dumps({}))
`)
			_, calls := l.paths()
			want := []string{"1 /sys/service POST /Describe", "2 /sys/task POST /List", "2 /sys/task POST /List"}
			if !held {
				want = []string{"2 /sys/task GET /", "2 /sys/task POST /List", "2 /sys/task POST /List"}
			}
			if !slices.Equal(calls, want) {
				t.Errorf("calls %q, want %q", calls, want)
			}
			if _, seen, _ := l.state(); held && seen[0].in != `{"service": "/sys/task"}` {
				t.Errorf("Describe got %s", seen[0].in)
			}
		})
	}
}

// record is what follows the type of a CONNECT.
type record struct {
	trace                            string
	speaker                          byte
	caller, name, rest, label, early string
}

const connectionTrace = "00-4bf92f3577b34da6a3ce929d0e0e4736-b7ad6b7169203331-01"

func field(b []byte, s string) []byte {
	return append(append(b, byte(len(s)>>8), byte(len(s))), s...)
}

func (r record) message() []byte {
	b := append([]byte{1}, "0123456789abcdef"...)
	if r.trace == "" {
		r.trace = connectionTrace
	}
	if r.caller == "" {
		r.caller = "/k3v9x2ma/p07dq4ze"
	}
	if r.name == "" {
		r.name = "graph"
	}
	b = append(append(b, r.trace...), r.speaker)
	for _, s := range []string{r.caller, r.name, r.rest, r.label, r.early} {
		b = field(b, s)
	}
	return b
}

// delivery is the Linker's end of one delivery, and the client's end of the
// connection that it carries.
type delivery struct {
	t      *testing.T
	linker *net.UnixConn
	client net.Conn
	br     *bufio.Reader
}

// pair gives two ends of a unix stream: one as a descriptor, one as a Conn.
func pair(t *testing.T) (int, net.Conn) {
	t.Helper()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(fds[1]), "client")
	defer f.Close()
	c, err := net.FileConn(f)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return fds[0], c
}

// send delivers message with the descriptors fds, and closes them here.
func send(t *testing.T, s *served, message []byte, client net.Conn, fds ...int) *delivery {
	t.Helper()
	l, err := net.DialUnix("unixpacket", nil, &net.UnixAddr{Name: s.socket, Net: "unixpacket"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return offer(t, l, message, client, fds...)
}

// offer is send on the connection l to the server.
func offer(t *testing.T, l *net.UnixConn, message []byte, client net.Conn, fds ...int) *delivery {
	t.Helper()
	l.SetDeadline(time.Now().Add(10 * time.Second))
	var rights []byte
	if len(fds) > 0 {
		rights = syscall.UnixRights(fds...)
	}
	if _, _, err := l.WriteMsgUnix(message, rights, nil); err != nil {
		t.Fatal(err)
	}
	for _, fd := range fds {
		syscall.Close(fd)
	}
	client.SetDeadline(time.Now().Add(10 * time.Second))
	return &delivery{t: t, linker: l, client: client, br: bufio.NewReader(client)}
}

func deliver(t *testing.T, s *served, r record) *delivery {
	t.Helper()
	fd, client := pair(t)
	return send(t, s, r.message(), client, fd)
}

// answer is the next message of the server, or "" at the end of the delivery.
func (d *delivery) answer() string {
	d.t.Helper()
	b := make([]byte, 8192)
	n, err := d.linker.Read(b)
	if err != nil && err != io.EOF && !strings.Contains(err.Error(), "reset") {
		d.t.Fatalf("no answer of the delivery: %v", err)
	}
	return string(b[:n])
}

// switched reads ACCEPT and sends SWITCHED.
func (d *delivery) switched() *delivery {
	d.t.Helper()
	if got := d.answer(); got != "\x02\x02\x00\x00" {
		d.t.Fatalf("the server answered %q, want ACCEPT of http/1.1 with no task", got)
	}
	if _, err := d.linker.Write([]byte{4}); err != nil {
		d.t.Fatal(err)
	}
	return d
}

func (d *delivery) response() (int, http.Header, string) {
	d.t.Helper()
	resp, err := http.ReadResponse(d.br, nil)
	if err != nil {
		d.t.Fatalf("no answer on the connection: %v", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		d.t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, string(b)
}

func request(method, path, body string, header ...string) string {
	h := ""
	for _, v := range header {
		h += v + "\r\n"
	}
	return fmt.Sprintf("%s %s HTTP/1.1\r\nHost: sealab\r\n%sContent-Length: %d\r\n\r\n%s", method, path, h, len(body), body)
}

func (d *delivery) do(method, path, body string, header ...string) (int, string) {
	d.t.Helper()
	if _, err := io.WriteString(d.client, request(method, path, body, header...)); err != nil {
		d.t.Fatal(err)
	}
	status, _, got := d.response()
	return status, got
}

// connectServed serves the name graph against l, or against a linker of its own.
func connectServed(t *testing.T, l *linker, env ...string) *served {
	t.Helper()
	if l != nil {
		env = append([]string{"SEALAB_SOCKET=" + l.socket}, env...)
	}
	return serve(t, ``, env...)
}

// The server writes nothing on the connection before SWITCHED, and then takes
// the bytes of early first. The caller is that of CONNECT, and no header.
func TestServeTakesADeliveryAndServesItsConnection(t *testing.T) {
	s := connectServed(t, nil)
	whole := request("POST", "/Who", "{}", "Sealab-Realm: /forged")
	cut := len(whole) / 2
	d := deliver(t, s, record{early: whole[:cut], label: "a label"})
	if got := d.answer(); got != "\x02\x02\x00\x00" {
		t.Fatalf("the server answered %q", got)
	}
	io.WriteString(d.client, whole[cut:])
	d.client.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if n, err := d.client.Read(make([]byte, 1)); n != 0 || !os.IsTimeout(err) {
		t.Fatalf("before SWITCHED the server wrote %d bytes: %v", n, err)
	}
	d.client.SetReadDeadline(time.Now().Add(10 * time.Second))
	d.linker.Write([]byte{4})
	status, _, body := d.response()
	if status != 200 || decode(t, body)["caller"] != "/k3v9x2ma/p07dq4ze" {
		t.Errorf("%d %s", status, body)
	}
	// The server closes the delivery, and the connection takes the next call.
	if got := d.answer(); got != "" {
		t.Errorf("after SWITCHED the delivery got %q", got)
	}
	if status, body := d.do("GET", "/", ""); status != 200 || decode(t, body)["service"] != "graph" {
		t.Errorf("GET /: %d %s", status, body)
	}
	if status, body := d.do("POST", "/Nope", "{}"); status != 404 || decode(t, body)["code"] != "not_found" {
		t.Errorf("an unknown endpoint: %d %s", status, body)
	}
}

// The Linker gives the server a descriptor that can be in non-blocking mode.
func TestServeTakesADescriptorThatDoesNotBlock(t *testing.T) {
	s := connectServed(t, nil)
	fd, client := pair(t)
	if err := syscall.SetNonblock(fd, true); err != nil {
		t.Fatal(err)
	}
	d := send(t, s, record{speaker: 1, caller: "/"}.message(), client, fd).switched()
	time.Sleep(200 * time.Millisecond)
	if status, body := d.do("POST", "/Who", "{}"); status != 200 || decode(t, body)["caller"] != "/" {
		t.Errorf("%d %s", status, body)
	}
}

// GET / describes the service also on a connection whose rest names an
// endpoint, or leads below one that takes a rest, and a POST below the rest
// goes to the endpoint.
func TestServeDescribesTheServiceAtARestThatNamesAnEndpoint(t *testing.T) {
	s := connectServed(t, nil)
	for _, rest := range []string{"/Who", "/Rest", "/Rest/a"} {
		d := deliver(t, s, record{rest: rest}).switched()
		if status, body := d.do("GET", "/", ""); status != 200 || decode(t, body)["service"] != "graph" {
			t.Errorf("rest %q, GET /: %d %s", rest, status, body)
		}
		if status, body := d.do("POST", "/", "{}"); status != 200 {
			t.Errorf("rest %q, POST /: %d %s", rest, status, body)
		}
	}
}

// The path of a request is below the name and the rest of CONNECT.
func TestServePutsTheRestOfConnectBeforeThePathOfARequest(t *testing.T) {
	s := connectServed(t, nil)
	for _, c := range []struct{ rest, path, want string }{
		{"", "/Rest/a", "a"},
		{"/Rest", "/", ""},
		{"/Rest", "/a/b", "a/b"},
		{"/Rest/a", "/b", "a/b"},
	} {
		d := deliver(t, s, record{rest: c.rest}).switched()
		if status, body := d.do("POST", c.path, "{}"); status != 200 || decode(t, body)["rest"] != c.want {
			t.Errorf("rest %q, POST %s: %d %s, want the rest %q", c.rest, c.path, status, body, c.want)
		}
	}
}

func TestServeRefusesADeliveryThatItDoesNotServe(t *testing.T) {
	s := connectServed(t, nil)
	for what, r := range map[string]record{
		"another name": {name: "other"},
		"a rest":       {rest: "/Nope"},
		"a rest below": {rest: "/Cluster/x"},
	} {
		d := deliver(t, s, r)
		got := d.answer()
		if !strings.HasPrefix(got, "\x03\x00\x09not_found") || len(got) < 14 || int(got[12])<<8|int(got[13]) != len(got)-14 {
			t.Errorf("%s: the server answered %q, want REFUSE of not_found", what, got)
		}
		if rest, err := io.ReadAll(d.br); err != nil || len(rest) != 0 {
			t.Errorf("%s: the connection got %q, %v", what, rest, err)
		}
	}
}

// A CONNECT that is cut, breaks a bound or does not carry exactly one
// descriptor, and a type that the server does not know, end the delivery with
// no answer.
func TestServeClosesABrokenDelivery(t *testing.T) {
	s := connectServed(t, nil)
	good := record{}.message()
	with := func(r record) []byte { return r.message() }
	edit := func(at int, v byte) []byte {
		b := slices.Clone(good)
		b[at] = v
		return b
	}
	cases := map[string][]byte{
		"another type":            edit(0, 9),
		"cut in the trace":        good[:40],
		"cut in a string":         good[:len(good)-1],
		"a byte after early":      append(slices.Clone(good), 0),
		"a speaker of 2":          edit(72, 2),
		"no trace context":        with(record{trace: strings.Repeat("x", 55)}),
		"a caller that is none":   with(record{caller: "x"}),
		"a caller above 1024":     with(record{caller: strings.Repeat("/abcdefg", 129)}),
		"a name above 107":        with(record{name: strings.Repeat("a", 108)}),
		"a rest with no slash":    with(record{rest: "a"}),
		"a rest above 1024":       with(record{rest: "/" + strings.Repeat("a", 1024)}),
		"a label above 1024":      with(record{label: strings.Repeat("a", 1025)}),
		"an early above 8192":     with(record{early: strings.Repeat("a", 8193)}),
		"a message above its max": append(slices.Clone(good), make([]byte, 12000)...),
	}
	for what, message := range cases {
		fd, client := pair(t)
		d := send(t, s, message, client, fd)
		if got := d.answer(); got != "" {
			t.Errorf("%s: the server answered %q", what, got)
		}
		if rest, err := io.ReadAll(d.br); err != nil || len(rest) != 0 {
			t.Errorf("%s: the connection got %q, %v", what, rest, err)
		}
	}
	for _, n := range []int{0, 2, 4} {
		var fds []int
		var clients []net.Conn
		for range max(n, 1) {
			fd, c := pair(t)
			fds, clients = append(fds, fd), append(clients, c)
		}
		if n == 0 {
			syscall.Close(fds[0])
			fds = nil
		}
		d := send(t, s, good, clients[0], fds...)
		if got := d.answer(); got != "" {
			t.Errorf("%d descriptors: the server answered %q", n, got)
		}
		// Each descriptor that came is closed.
		for _, c := range clients {
			c.SetReadDeadline(time.Now().Add(5 * time.Second))
			if _, err := c.Read(make([]byte, 1)); err != io.EOF {
				t.Errorf("%d descriptors: a connection is open: %v", n, err)
			}
		}
	}
	if log := s.log(); !strings.Contains(log, "CONNECT") || strings.Contains(log, "Traceback") {
		t.Errorf("the log is %q", log)
	}
	// The server goes on.
	if status, _ := deliver(t, s, record{}).switched().do("POST", "/Who", "{}"); status != 200 {
		t.Errorf("status %d after broken deliveries", status)
	}
}

// A delivery that ends with no SWITCHED is void, and so is one that gets
// another message.
func TestServeClosesTheConnectionOfAVoidDelivery(t *testing.T) {
	s := connectServed(t, nil)
	for what, message := range map[string]string{"the end": "", "another type": "\x07"} {
		d := deliver(t, s, record{early: request("POST", "/Who", "{}")})
		d.answer()
		if message == "" {
			d.linker.Close()
		} else {
			d.linker.Write([]byte(message))
		}
		if rest, err := io.ReadAll(d.br); err != nil || len(rest) != 0 {
			t.Errorf("%s: the connection got %q, %v", what, rest, err)
		}
	}
}

func TestServeRefusesAConnectionAboveItsBound(t *testing.T) {
	s := connectServed(t, nil, "MAX_CONNECTIONS=2")
	first := deliver(t, s, record{}).switched()
	deliver(t, s, record{}).switched()
	if got := deliver(t, s, record{}).answer(); !strings.HasPrefix(got, "\x03\x00\x0bunavailable") {
		t.Errorf("the third connection: %q", got)
	}
	first.client.Close()
	deadline := time.Now().Add(5 * time.Second)
	for deliver(t, s, record{}).answer() != "\x02\x02\x00\x00" {
		if time.Now().After(deadline) {
			t.Fatal("a closed connection still counts")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// sent is the span that the server sends, as the page's "Records" has it.
type sent struct {
	service, scope string
	span           map[string]any
	attrs          map[string]any
}

// number is the integer attribute key of the span, or "".
func number(s sent, key string) string {
	v, _ := s.attrs[key].(map[string]any)
	n, _ := v["intValue"].(string)
	return n
}

func spanSent(t *testing.T, exports chan string) sent {
	t.Helper()
	select {
	case got := <-exports:
		var e map[string]any
		if err := json.Unmarshal([]byte(got), &e); err != nil {
			t.Fatal(err)
		}
		r := e["resourceSpans"].([]any)[0].(map[string]any)
		scope := r["scopeSpans"].([]any)[0].(map[string]any)["scope"].(map[string]any)["name"].(string)
		var out sent
		out.scope, out.span = scope, spansOf(t, e)[0]
		out.attrs = attrsOf(t, out.span)
		for _, a := range r["resource"].(map[string]any)["attributes"].([]any) {
			if m := a.(map[string]any); m["key"] == "service.name" {
				out.service, _ = m["value"].(map[string]any)["stringValue"].(string)
			}
		}
		return out
	case <-time.After(5 * time.Second):
		t.Fatal("no span")
		return sent{}
	}
}

func TestServeSendsTheSpanOfACallToTheTelemetryOfItsRealm(t *testing.T) {
	exports := make(chan string, 16)
	l := startLinker(t, &linker{handler: func(w http.ResponseWriter, r *http.Request) {
		if r.Context().Value(askKey{}).(*numbered).path == "/telemetry/write" && r.URL.Path == "/Traces" {
			b, _ := io.ReadAll(r.Body)
			exports <- string(b)
		}
		io.WriteString(w, "{}")
	}})
	s := connectServed(t, l, "TRACEPARENT="+envTrace)
	d := deliver(t, s, record{}).switched()
	const callTrace = "00-1111111111111111111111111111aaaa-2222222222222222-01"
	next := func() sent { t.Helper(); return spanSent(t, exports) }
	for _, c := range []struct {
		what, path, body string
		header           []string
		status           int
		trace, parent    string
		failed           bool
	}{
		{"an answer", "/Who", "{}", []string{"Traceparent: " + callTrace}, 200, "1111111111111111111111111111aaaa", "2222222222222222", false},
		{"no trace header", "/Who", "{}", nil, 200, "4bf92f3577b34da6a3ce929d0e0e4736", "b7ad6b7169203331", false},
		{"a refusal", "/Refuse", "{}", nil, 409, "4bf92f3577b34da6a3ce929d0e0e4736", "b7ad6b7169203331", false},
		{"a trace header that is none", "/Who", "{}", []string{"Traceparent: garbage"}, 200, "4bf92f3577b34da6a3ce929d0e0e4736", "b7ad6b7169203331", false},
		{"a body that is no object", "/Who", "[]", nil, 400, "4bf92f3577b34da6a3ce929d0e0e4736", "b7ad6b7169203331", false},
		{"a failure", "/Boom", "{}", nil, 500, "4bf92f3577b34da6a3ce929d0e0e4736", "b7ad6b7169203331", true},
	} {
		// A refusal ends the connection.
		status, body := d.do("POST", c.path, c.body, c.header...)
		if status != c.status {
			t.Fatalf("%s: %d %s", c.what, status, body)
		}
		if status != 200 {
			d = deliver(t, s, record{}).switched()
		}
		got := next()
		name := strings.TrimPrefix(c.path, "/")
		if got.span["name"] != name || got.span["kind"] != 2.0 || got.service != "graph" || got.scope != "sealab.service" {
			t.Errorf("%s: the span %v of %q in the scope %q", c.what, got.span, got.service, got.scope)
		}
		if got.span["traceId"] != c.trace || got.span["parentSpanId"] != c.parent {
			t.Errorf("%s: the span is in %v below %v, want %s below %s", c.what, got.span["traceId"], got.span["parentSpanId"], c.trace, c.parent)
		}
		links, _ := json.Marshal(got.span["links"])
		if string(links) != `[{"attributes":[{"key":"sealab.connection","value":{"boolValue":true}}],"spanId":"b7ad6b7169203331","traceId":"4bf92f3577b34da6a3ce929d0e0e4736"}]` {
			t.Errorf("%s: the links are %s", c.what, links)
		}
		if number(got, "http.response.status_code") != strconv.Itoa(c.status) || number(got, "http.request.body.size") != "2" || number(got, "http.response.body.size") != strconv.Itoa(len(body)) {
			t.Errorf("%s: the attributes are %v", c.what, got.attrs)
		}
		st, _ := got.span["status"].(map[string]any)
		if failed := st["code"] == 2.0; failed != c.failed {
			t.Errorf("%s: the span has the status %v", c.what, got.span["status"])
		}
	}
	// The span's own context goes with its export, so that the telemetry
	// service moves nothing.
	_, seen, _ := l.state()
	for _, x := range seen {
		if x.ask == "/telemetry/write" && !strings.HasPrefix(x.tp, "00-1111111111111111111111111111aaaa-") && !strings.HasPrefix(x.tp, "00-4bf92f3577b34da6a3ce929d0e0e4736-") {
			t.Errorf("the export has the trace header %q", x.tp)
		}
	}

	// An answer that is cut: the client closes before the server answers.
	cut := deliver(t, s, record{}).switched()
	io.WriteString(cut.client, request("POST", "/Block", "{}"))
	time.Sleep(200 * time.Millisecond)
	cut.client.Close()
	if status, body := deliver(t, s, record{}).switched().do("POST", "/Release", "{}"); status != 200 {
		t.Fatalf("%d %s", status, body)
	}
	for range 2 {
		got := next()
		if got.span["name"] != "Block" {
			continue
		}
		st, _ := got.span["status"].(map[string]any)
		if _, began := got.attrs["http.response.status_code"]; began || st["code"] != 2.0 || number(got, "http.response.body.size") != "0" {
			t.Errorf("a cut answer: the span has the status %v and the attributes %v", got.span["status"], got.attrs)
		}
		return
	}
	t.Error("no span of the cut answer")
}

// A program that bounds its sockets with socket.setdefaulttimeout bounds its
// calls so, on a new connection and on one that waited.
func TestACallKeepsTheDefaultTimeoutOfTheProgram(t *testing.T) {
	l := startLinker(t, &linker{handler: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/Slow" {
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		}
		io.WriteString(w, "{}")
	}})
	got := connected(t, l, `
import socket
socket.setdefaulttimeout(1)
codes = []
for kept in (False, True):
    if kept:
        sealab.call("a", "Fast", {})
    try:
        sealab.call("a", "Slow", {})
    except sealab.Error as e:
        codes.append(e.code)
print(json.dumps({"codes": codes}))
`)
	if c, _ := got["codes"].([]any); len(c) != 2 {
		t.Errorf("got %v", got)
	}
}

// An answer that is cut after its head began: the span keeps the status, and
// does not say how many bytes of the body went.
func TestServeSendsTheStatusOfAnAnswerThatIsCutAfterItsHead(t *testing.T) {
	exports := make(chan string, 1)
	l := startLinker(t, &linker{handler: func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		exports <- string(b)
		io.WriteString(w, "{}")
	}})
	s := connectServed(t, l, "MORE=1")
	d := deliver(t, s, record{}).switched()
	io.WriteString(d.client, request("POST", "/Large", "{}"))
	if line, err := d.br.ReadString('\n'); line != "HTTP/1.1 200 OK\r\n" {
		t.Fatalf("%q, %v", line, err)
	}
	d.client.Close()
	got := spanSent(t, exports)
	st, _ := got.span["status"].(map[string]any)
	_, sized := got.attrs["http.response.body.size"]
	if number(got, "http.response.status_code") != "200" || st["code"] != 2.0 || sized {
		t.Errorf("the span has the status %v and the attributes %v", got.span["status"], got.attrs)
	}
}

// The rest of CONNECT is whole parts of a path, and a request reaches nothing
// beside it.
func TestServeRefusesAPathThatDoesNotStartWithASlash(t *testing.T) {
	s := connectServed(t, nil, "MORE=1")
	for _, c := range []struct{ rest, method, path string }{
		{"/Rest/tenant1", "POST", "0/secret"},
		{"/Who", "POST", "All"},
		{"/Who", "GET", "All"},
		{"/Who", "PUT", "All"},
		{"/Rest/tenant1", "POST", "\u00e9"},
	} {
		d := deliver(t, s, record{rest: c.rest}).switched()
		if status, body := d.do(c.method, c.path, "{}"); status != 404 || decode(t, body)["code"] != "not_found" {
			t.Errorf("rest %q, %s %s: %d %s", c.rest, c.method, c.path, status, body)
		}
	}
}

// A delivery and its connection wait for a bounded time.
func TestServeBoundsTheWaitsOfADelivery(t *testing.T) {
	s := connectServed(t, nil, "CONN_TIMEOUT=1")
	ends := func(what string, r io.Reader) {
		t.Helper()
		if b, err := io.ReadAll(r); err != nil {
			t.Errorf("%s: it is open after %q: %v", what, b, err)
		}
	}

	l, err := net.Dial("unixpacket", s.socket)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.SetDeadline(time.Now().Add(5 * time.Second))
	ends("a delivery with no CONNECT", l)

	d := deliver(t, s, record{})
	d.client.SetDeadline(time.Now().Add(5 * time.Second))
	d.answer()
	ends("a delivery with no SWITCHED", d.br)

	d = deliver(t, s, record{}).switched()
	d.client.SetDeadline(time.Now().Add(5 * time.Second))
	ends("an idle connection", d.br)
}

// A program that an endpoint starts does not hold the client's connection open.
func TestServeGivesADeliveredDescriptorToNoProgram(t *testing.T) {
	s := connectServed(t, nil, "MORE=1")
	status, body := deliver(t, s, record{}).switched().do("POST", "/Descriptors", "{}")
	if held, ok := decode(t, body)["sockets"].([]any); status != 200 || !ok || !slices.Equal(held, []any{"end"}) {
		t.Errorf("%d %s", status, body)
	}
}

// The span is sent before the next call of its connection is read, so a
// telemetry service that does not answer holds that call for the bound alone.
func TestServeBoundsTheSendOfASpan(t *testing.T) {
	release := make(chan struct{})
	l := startLinker(t, &linker{handler: func(w http.ResponseWriter, r *http.Request) {
		<-release
	}})
	t.Cleanup(func() { close(release) })
	s := connectServed(t, l, "OTLP_TIMEOUT=1")
	d := deliver(t, s, record{}).switched()
	d.client.SetDeadline(time.Now().Add(5 * time.Second))
	for range 2 {
		if status, body := d.do("POST", "/Who", "{}"); status != 200 {
			t.Fatalf("%d %s", status, body)
		}
	}
}

// An ask that gets no answer, and a socket that takes none, are unavailable.
func TestAnAskWithNoAnswerIsUnavailable(t *testing.T) {
	l := startLinker(t, &linker{refuse: func(string) (int, string) { return -1, "" }})
	for what, env := range map[string][]string{
		"no answer": nil,
		"no socket": {"SEALAB_SOCKET=" + filepath.Join(t.TempDir(), "none")},
	} {
		got := connected(t, l, fmt.Sprintf(attempt, `call("a", "B", {})`), env...)
		if got["code"] != "unavailable" || got["status"] != nil {
			t.Errorf("%s: got %v", what, got)
		}
	}
}

// Only not_found of /sys/service sends the lookup to the service itself, and
// only not_found of both sends the call to today's name.
func TestAConnectedLookupOfAServiceOfTheSystemHasThreeEnds(t *testing.T) {
	for _, c := range []struct {
		what   string
		refuse map[string]int
		code   any
		asks   []string
	}{
		{"/sys/service fails", map[string]int{"/sys/service": 503}, "unavailable", []string{"GET /sys/service"}},
		{"neither is held", map[string]int{"/sys/service": 404, "/sys/task": 404}, nil, []string{"GET /sys/service", "GET /sys/task", "GET /sealab.task"}},
	} {
		l := startLinker(t, &linker{refuse: func(path string) (int, string) {
			code := map[int]string{404: "not_found", 503: "unavailable"}[c.refuse[path]]
			return c.refuse[path], fmt.Sprintf(`{"code":%q,"message":"m"}`, code)
		}})
		got := connected(t, l, fmt.Sprintf(attempt, `call("sealab.task", "List", {})`))
		if asks, _ := l.paths(); got["code"] != c.code || !slices.Equal(asks, c.asks) {
			t.Errorf("%s: got %v and the asks %q", c.what, got, asks)
		}
	}
}
