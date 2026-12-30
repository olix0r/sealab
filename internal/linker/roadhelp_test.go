package linker

// The stand-ins of the two ends of a call of connect/v1, for the tests of the
// other files. A caller asks for a name on the socket of a realm, and calls the
// endpoint on that connection. A server takes a delivery and serves it with a
// handler. They read the layout of docs/reference/connect.md, and use no code of
// the Linker's side.

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/service"
)

// seqPair returns the two ends of a new SOCK_SEQPACKET pair, as a dial of a
// server's socket and its accept give them.
func seqPair() (*net.UnixConn, *net.UnixConn, error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	var ends [2]*net.UnixConn
	for i, fd := range fds {
		f := os.NewFile(uintptr(fd), "pair")
		c, err := net.FileConn(f)
		f.Close()
		if err != nil {
			return nil, nil, err
		}
		ends[i] = c.(*net.UnixConn)
	}
	return ends[0], ends[1], nil
}

// earlyConn is a connection whose reads give early first.
type earlyConn struct {
	net.Conn
	r io.Reader
}

func (c *earlyConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// serveDelivery takes one delivery on conn and serves its connection with h, as a
// server of HTTP does. h gets each call with the path that names the service, its
// rest and the endpoint, with the caller of the CONNECT in Sealab-Realm alone, and
// with the trace of the CONNECT when the call brings none.
func serveDelivery(conn *net.UnixConn, h http.Handler) {
	defer conn.Close()
	d, err := takeDelivery(conn)
	if err != nil {
		return
	}
	if _, err := conn.Write([]byte{2, 1, 0, 0}); err != nil {
		d.client.Close()
		return
	}
	b := make([]byte, 8)
	if n, err := conn.Read(b); err != nil || n != 1 || b[0] != 4 {
		d.client.Close()
		return
	}
	ln := newOneConn(&earlyConn{d.client, io.MultiReader(strings.NewReader(d.early), d.client)}, d.client.LocalAddr())
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	srv := &http.Server{Protocols: protocols, ErrorLog: slog.NewLogLogger(slog.DiscardHandler, 0), Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		at := "/" + d.name + d.rest
		if r.URL.Path != "/" {
			at += r.URL.Path
		}
		r.URL.Path, r.URL.RawPath = at, at
		for name := range r.Header {
			if strings.EqualFold(name, service.ScopeHeader) || strings.EqualFold(name, service.SpeakerHeader) {
				delete(r.Header, name)
			}
		}
		r.Header.Set(service.ScopeHeader, d.caller)
		if d.speaker == 1 {
			r.Header.Set(service.SpeakerHeader, service.SpeakerSystem)
		}
		if r.Header.Get(service.TraceHeader) == "" {
			r.Header.Set(service.TraceHeader, d.trace)
		}
		h.ServeHTTP(w, r)
	})}
	srv.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateClosed || s == http.StateHijacked {
			ln.Close()
		}
	}
	srv.Serve(ln)
}

// packetServer serves h at the SOCK_SEQPACKET socket ln until ln closes, and
// counts the deliveries that come in accepts, when it is not nil.
func packetServer(ln *net.UnixListener, h http.Handler, accepts *atomic.Int64) {
	for {
		conn, err := ln.AcceptUnix()
		if err != nil {
			return
		}
		if accepts != nil {
			accepts.Add(1)
		}
		go serveDelivery(conn, h)
	}
}

// askFor asks for name on conn with the header lines of h, and returns the
// connection when it switched, and else the refusal.
func askFor(conn net.Conn, name string, h http.Header) (*bufio.Reader, *answer, error) {
	req := "GET " + name + " HTTP/1.1\r\nHost: sealab\r\nConnection: Upgrade\r\nUpgrade: sealab-connect/1\r\n"
	for _, v := range h.Values(service.TraceHeader) {
		req += "Traceparent: " + v + "\r\n"
	}
	if _, err := io.WriteString(conn, req+"\r\n"); err != nil {
		return nil, nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: "GET"})
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode == http.StatusSwitchingProtocols {
		return br, nil, nil
	}
	body, err := io.ReadAll(resp.Body)
	return nil, &answer{resp.StatusCode, body, resp.Header}, err
}

// askLines asks on socket for name with the header lines of extra, each with its end,
// and posts body to the endpoint there, with the lines of more. It returns the answer,
// or the refusal of the ask.
func askLines(t *testing.T, socket, name, endpoint, extra, more, body string) rawAnswer {
	t.Helper()
	a := sendAsk(t, socket, strings.TrimSuffix(askHead(name), "\r\n")+extra+"\r\n")
	resp := a.response(t)
	if resp.StatusCode == http.StatusSwitchingProtocols {
		fmt.Fprintf(a.conn, "POST /%s HTTP/1.1\r\nHost: sealab\r\n%sContent-Length: %d\r\nConnection: close\r\n\r\n%s", endpoint, more, len(body), body)
		var err error
		if resp, err = http.ReadResponse(a.br, &http.Request{Method: "POST"}); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := io.ReadAll(resp.Body)
	return rawAnswer{resp.StatusCode, resp.Header, string(b)}
}

// callOver makes one call of path, which names a service, perhaps a rest, and an
// endpoint: it asks for the path above the endpoint on a connection of dial, and
// calls the endpoint there.
func callOver(ctx context.Context, dial func() (net.Conn, error), method, path, body string, h http.Header) (resp *http.Response, refused *answer, err error) {
	path, query, _ := strings.Cut(path, "?")
	i := strings.LastIndex(path, "/")
	name, endpoint := path[:max(i, 0)], path[max(i, 0):]
	if name == "" {
		// A bind can lead one part to an endpoint, which is then the rest.
		name, endpoint = path, "/"
	}
	conn, err := dial()
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		// A path whose last part leads to the server has no endpoint.
		if refused != nil && endpoint != "/" && strings.Contains(string(refused.body), "the path is a set") {
			if conn, err = dial(); err == nil {
				resp, refused, err = callAt(ctx, conn, name+endpoint, method, "/", query, body, h)
			}
		}
	}()
	return callAt(ctx, conn, name, method, endpoint, query, body, h)
}

// callAt asks for name on conn, and calls endpoint there.
func callAt(ctx context.Context, conn net.Conn, name, method, endpoint, query, body string, h http.Header) (*http.Response, *answer, error) {
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	br, refused, err := askFor(conn, name, h)
	if br == nil {
		stop()
		conn.Close()
		return nil, refused, err
	}
	req, err := http.NewRequest(method, "http://sealab"+endpoint, strings.NewReader(body))
	if err == nil {
		req.URL.RawQuery = query
		if h != nil {
			req.Header = h.Clone()
		}
		req.Close = true
		err = req.Write(conn)
	}
	var resp *http.Response
	if err == nil {
		resp, err = http.ReadResponse(br, req)
	}
	if err != nil {
		stop()
		conn.Close()
		return nil, nil, err
	}
	resp.Body = &closing{resp.Body, func() { stop(); conn.Close() }}
	return resp, nil, nil
}

type closing struct {
	io.ReadCloser
	close func()
}

func (c *closing) Close() error { c.close(); return nil }

// roundTrip is callOver with the whole answer.
func roundTrip(ctx context.Context, dial func() (net.Conn, error), method, path, body string, h http.Header) (answer, error) {
	resp, refused, err := callOver(ctx, dial, method, path, body, h)
	switch {
	case err != nil:
		return answer{}, err
	case refused != nil:
		return *refused, nil
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return answer{}, err
	}
	return answer{resp.StatusCode, b, resp.Header}, nil
}

// runAsk asks for /sys/task/Run on socket with body after the head, and returns the
// answer with its body.
func runAsk(t *testing.T, socket, body string) answer {
	t.Helper()
	resp := sendAsk(t, socket, askHead(taskSvc+"/Run")+body).response(t)
	if resp.StatusCode == http.StatusSwitchingProtocols {
		return answer{resp.StatusCode, nil, resp.Header}
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return answer{resp.StatusCode, b, resp.Header}
}

// startRun starts a task with runBody on socket, and returns its id.
func startRun(t *testing.T, socket string) string {
	t.Helper()
	a := runAsk(t, socket, runBody+"\n")
	id := a.header.Get(TaskHeader)
	if a.status != http.StatusSwitchingProtocols || id == "" {
		t.Fatalf("Run answers %d %s with %v", a.status, a.body, a.header)
	}
	return id
}

// told is the answer of m to GET of path: what List of /sys/service says for "/",
// and else what Describe says of path. A realm that holds no /sys/service has the
// same answer for a test.
func told(m *Realm, path string) (answer, error) {
	w := newAnswerBuffer()
	if path == "/" {
		m.list(w, askedBy(context.Background()))
	} else {
		parts, ok := splitPath(path)
		if !ok {
			return answer{}, fmt.Errorf("%q is no path", path)
		}
		m.describe(w, askedBy(context.Background()), parts)
	}
	return answer{w.status, w.body.Bytes(), w.header}, nil
}

// pairListener is a listener whose dial gives the far end of a pair.
type pairListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
	// ended closes when the server of the listener has closed.
	ended chan struct{}
}

func (p *pairListener) Accept() (net.Conn, error) {
	select {
	case c := <-p.conns:
		return c, nil
	case <-p.closed:
		return nil, net.ErrClosed
	}
}

func (p *pairListener) Close() error { p.once.Do(func() { close(p.closed) }); return nil }

func (p *pairListener) Addr() net.Addr { return &net.UnixAddr{Name: "pair", Net: "unix"} }

func (p *pairListener) dial() (net.Conn, error) {
	ours, theirs, err := connPair()
	if err != nil {
		return nil, err
	}
	select {
	case p.conns <- theirs:
		return ours, nil
	case <-p.closed:
		ours.Close()
		theirs.Close()
		return nil, net.ErrClosed
	}
}

// rootServers holds the dial of the host's socket of each Linker, and linkers each
// Linker by its realm directory.
var rootServers, linkers sync.Map

// dialRoot returns the dial of the host's socket of l, which a server serves until
// l closes.
func dialRoot(l *Linker) func() (net.Conn, error) {
	p := &pairListener{conns: make(chan net.Conn), closed: make(chan struct{}), ended: make(chan struct{})}
	if at, there := rootServers.LoadOrStore(l, p); there {
		return at.(*pairListener).dial
	}
	srv := NewServer(l.Root(), l.log)
	go srv.Serve(l.Listener(p))
	context.AfterFunc(l.cascadeCtx, func() {
		srv.Close()
		close(p.ended)
	})
	return p.dial
}

// awaitRoot waits until the server of the host's socket of l, which closed, has
// closed too.
func awaitRoot(l *Linker) {
	if at, there := rootServers.Load(l); there {
		<-at.(*pairListener).ended
	}
}

// realmAt returns the realm that the socket of a task serves, or nil.
func realmAt(socket string) *Realm {
	dir := filepath.Dir(socket)
	at, ok := linkers.Load(filepath.Dir(dir))
	if !ok {
		return nil
	}
	l := at.(*Linker)
	l.mu.Lock()
	c := l.realms[filepath.Base(dir)]
	l.mu.Unlock()
	if c == nil {
		return nil
	}
	// The places for descriptions are those of one Realm, so each child has one.
	if m, ok := realmsAt.Load(c); ok {
		return m.(*Realm)
	}
	m, err := l.realmOf(c, c.id, c.path, c.held)
	if err != nil {
		return nil
	}
	at, _ = realmsAt.LoadOrStore(c, m)
	return at.(*Realm)
}

// realmsAt holds the Realm that realmAt made for a child.
var realmsAt sync.Map

// rootHandler returns a handler that sends each request to the services of the system's
// socket of l, by the path of the request: see callOver.
func rootHandler(l *Linker) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			panic(err)
		}
		a, err := rootCallerWith(l, r.Header)(r.Method, r.URL.RequestURI(), string(body))
		if err != nil {
			panic(err)
		}
		for name, values := range a.header {
			w.Header()[name] = values
		}
		w.Header().Del("Content-Length")
		w.WriteHeader(a.status)
		w.Write(a.body)
	})
}

// dialAt returns the dial of a socket.
func dialAt(socket string) func() (net.Conn, error) {
	return func() (net.Conn, error) { return net.Dial("unix", socket) }
}

// unixTransport is the transport of a client that calls the services of the realm
// at socket by their paths: see callOver.
type unixTransport struct{ socket string }

func (u unixTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		var err error
		if body, err = io.ReadAll(r.Body); err != nil {
			return nil, err
		}
	}
	path := r.URL.Path
	if r.URL.RawQuery != "" {
		path += "?" + r.URL.RawQuery
	}
	resp, refused, err := callOver(r.Context(), dialAt(u.socket), r.Method, path, string(body), r.Header)
	if refused != nil {
		return &http.Response{StatusCode: refused.status, Header: refused.header, Body: io.NopCloser(bytes.NewReader(refused.body)), ContentLength: int64(len(refused.body)), Request: r}, nil
	}
	return resp, err
}

// askingClient returns a client of the realm at socket.
func askingClient(socket string) *http.Client {
	return &http.Client{Transport: unixTransport{socket}, Timeout: 10 * time.Second}
}

// tableRealm makes the realm called name, at path, which holds the services holds
// of a host with the services table, each under its own name.
func tableRealm(name string, path service.RealmPath, table map[string]http.Handler, holds []string, log *slog.Logger) (*Realm, error) {
	binds := map[string]paths.Bind{}
	for _, s := range holds {
		if !validService(s) {
			return nil, errors.New("no service name")
		}
		binds[s] = lentBind(s, s)
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	l := bareLinker(table, log)
	return newRealmHeld(name, path, &realmTable{l: l}, newHeldSet(binds, heldWords{}).of(name, l.root.held), false, log)
}

// bareLinker returns a Linker with no Runner that has the servers table in sys.
func bareLinker(table map[string]http.Handler, log *slog.Logger) *Linker {
	l := &Linker{log: log, realms: map[string]*child{}, resolve: paths.Resolve, deliverWait: deliverTimeout, cascadeCtx: context.Background()}
	l.root = &Realm{held: newHeldSet(nil, heldWords{}).of(RootRealm, nil)}
	l.makeSystem(nil)
	hostOf(table).addTo(l)
	return l
}
