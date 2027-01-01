package service_test

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/hop"
	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

func connectDir(t testing.TB) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "c")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

type whoOutput struct {
	Caller string `json:"caller"`
	Label  string `json:"label"`
	Trace  string `json:"trace"`
}

// who answers each call with what the server knows of it.
func who(ctx context.Context, _ struct{}) (whoOutput, error) {
	p, err := service.Scope(ctx)
	if err != nil {
		return whoOutput{}, err
	}
	c, _ := service.ConnectionOf(ctx)
	tp, _ := service.TraceOf(ctx)
	return whoOutput{p.String(), c.Label, tp.String()}, nil
}

func messages() service.Service {
	return service.Service{Name: "messages", Description: "d", Endpoints: []service.Endpoint{
		{Name: "Who", Description: "d", Call: service.Typed(who)},
		{Name: "Heads", Description: "d", Call: service.Stream(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			json.NewEncoder(w).Encode(map[string]any{
				"speaker": hop.Own(r.Context()).Values(service.SpeakerHeader),
				"own":     hop.Own(r.Context()).Values("Sealab-Forged"),
			})
		}))},
	}}
}

// serveConnect serves h as the server of messages, or of as, and returns its
// socket. stop ends the server and waits for it.
func serveConnect(t *testing.T, h http.Handler, as ...string) (socket string, stop func() error) {
	t.Helper()
	name := "messages"
	if len(as) > 0 {
		name = as[0]
	}
	socket = filepath.Join(connectDir(t), name+".sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- service.ServeAt(ctx, socket, service.NewServer(h), name) }()
	var once sync.Once
	var err error
	stop = func() error {
		once.Do(func() {
			cancel()
			select {
			case err = <-done:
			case <-time.After(20 * time.Second):
				t.Fatal("the server does not stop")
			}
		})
		return err
	}
	t.Cleanup(func() { stop() })
	return socket, stop
}

func get(t *testing.T, client *http.Client, method, path, body string, header ...string) (int, string, string) {
	t.Helper()
	req, err := http.NewRequest(method, "http://sealab"+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(header); i += 2 {
		req.Header.Add(header[i], header[i+1])
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Proto, strings.TrimSpace(string(b))
}

// The CONNECT of the page's example, "An example", is taken, and the calls on
// the connection are HTTP/2 by prior knowledge, with the path of the endpoint
// alone and the caller from CONNECT.
func TestADeliveryServesHTTP2WithTheCallerOfConnect(t *testing.T) {
	h := service.Handler(messages())
	connection := make(chan service.Connection, 1)
	socket, _ := serveConnect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, ok := service.ConnectionOf(r.Context()); ok {
			select {
			case connection <- c:
			default:
			}
		}
		h.ServeHTTP(w, r)
	}))
	example, err := hex.DecodeString("01" + "9f1c2e4ab7d04c0e8a53d1f06b2e7c19" +
		hex.EncodeToString([]byte("00-4bf92f3577b34da6a3ce929d0e0e4736-b7ad6b7169203331-01")) + "00" +
		"0012" + hex.EncodeToString([]byte("/k3v9x2ma/p07dq4ze")) +
		"0008" + hex.EncodeToString([]byte("messages")) + "000000000000")
	if err != nil {
		t.Fatal(err)
	}
	client, server := servicetest.Pair(t)
	d := servicetest.Send(t, socket, example, server)
	if got := servicetest.Reply(t, d); string(got) != "\x02\x01\x00\x00" {
		t.Fatalf("the server answers %q, want the bytes 02 01 00 00", got)
	}
	d.Write(servicetest.Switched)
	h2 := servicetest.H2Client(client)
	status, proto, body := get(t, h2, "POST", "/Who", "{}", service.ScopeHeader, "/", "Sealab-Caller", "x")
	want := `{"caller":"/k3v9x2ma/p07dq4ze","label":"","trace":"00-4bf92f3577b34da6a3ce929d0e0e4736-b7ad6b7169203331-01"}`
	if status != 200 || proto != "HTTP/2.0" || body != want {
		t.Errorf("POST /Who: %d %s %s, want 200 HTTP/2.0 %s", status, proto, body, want)
	}
	trace, _ := service.ParseTraceParent([]string{"00-4bf92f3577b34da6a3ce929d0e0e4736-b7ad6b7169203331-01"})
	caller, err := service.ParseRealmPath("/k3v9x2ma/p07dq4ze")
	if err != nil {
		t.Fatal(err)
	}
	stated := service.Connection{
		ID:    [16]byte{0x9f, 0x1c, 0x2e, 0x4a, 0xb7, 0xd0, 0x4c, 0x0e, 0x8a, 0x53, 0xd1, 0xf0, 0x6b, 0x2e, 0x7c, 0x19},
		Trace: trace, Caller: caller, Name: "messages",
	}
	if c := <-connection; !reflect.DeepEqual(c, stated) {
		t.Errorf("ConnectionOf gives %+v, want %+v", c, stated)
	}
	// The client's own trace context stands.
	_, _, body = get(t, h2, "POST", "/Who", "{}", "Traceparent", "00-"+strings.Repeat("c", 32)+"-"+strings.Repeat("d", 16)+"-01")
	if !strings.Contains(body, strings.Repeat("c", 32)) {
		t.Errorf("the trace of a call with a traceparent is %s", body)
	}
	if status, _, body = get(t, h2, "GET", "/", ""); status != 200 || !strings.Contains(body, `"service":"messages"`) {
		t.Errorf("GET /: %d %s", status, body)
	}
	if status, _, body = get(t, h2, "POST", "/messages/Who", "{}"); status != 404 {
		t.Errorf("POST /messages/Who: %d %s, want 404: the path names the endpoint alone", status, body)
	}
}

// The speaker comes from CONNECT alone, and no header of sealab's that a
// client sends reaches an endpoint.
func TestTheSpeakerOfADeliveryComesFromConnectAlone(t *testing.T) {
	socket, _ := serveConnect(t, service.Handler(messages()))
	for _, c := range []struct {
		speaker bool
		want    string
	}{{false, `{"own":null,"speaker":null}`}, {true, `{"own":null,"speaker":["system"]}`}} {
		conn := servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/a", Name: "messages", Speaker: c.speaker})
		_, _, body := get(t, servicetest.H2Client(conn), "POST", "/Heads", "", service.SpeakerHeader, "system", "Sealab-Forged", "1")
		if body != c.want {
			t.Errorf("speaker %v: %s, want %s", c.speaker, body, c.want)
		}
	}
}

// The bytes of early come first in the client's stream, for HTTP/1.1 as for the
// preface of HTTP/2.
func TestTheEarlyBytesComeFirst(t *testing.T) {
	socket, _ := serveConnect(t, service.Handler(messages()))
	request := "POST /Who HTTP/1.1\r\nHost: x\r\nContent-Length: 2\r\n\r\n{}"
	for _, cut := range []int{len(request), 9} {
		conn := servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/a/b", Label: "far", Name: "messages", Early: request[:cut]})
		io.WriteString(conn, request[cut:])
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 || !strings.Contains(string(b), `"caller":"/a/b","label":"far"`) {
			t.Errorf("early of %d bytes: %d %s", cut, resp.StatusCode, b)
		}
	}
	preface := "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"
	conn := servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/a", Name: "messages", Early: preface[:10]})
	status, proto, _ := get(t, servicetest.H2Client(&skip{Conn: conn, n: 10}), "POST", "/Who", "{}")
	if status != 200 || proto != "HTTP/2.0" {
		t.Errorf("a preface that starts in early: %d %s", status, proto)
	}
}

// skip drops the first n bytes that are written to it, which the server has as
// early.
type skip struct {
	net.Conn
	n int
}

func (s *skip) Write(p []byte) (int, error) {
	drop := min(s.n, len(p))
	s.n -= drop
	n, err := s.Conn.Write(p[drop:])
	return n + drop, err
}

// closed fails t unless the server closes c, with no byte before.
func closed(t *testing.T, what string, c net.Conn) {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err := c.Read(make([]byte, 64))
	if n != 0 || err == nil || os.IsTimeout(err) {
		t.Errorf("%s: a read gives %d bytes and %v, want the end of the connection", what, n, err)
	}
}

func TestAServerRefusesWhatItDoesNotServe(t *testing.T) {
	socket, _ := serveConnect(t, service.Handler(messages()))
	for _, c := range []struct {
		d    servicetest.Delivery
		want string
	}{
		{servicetest.Delivery{Caller: "/a", Name: "messages", Rest: "/far"}, "not_found"},
		{servicetest.Delivery{Caller: "/a", Name: "other"}, "not_found"},
	} {
		client, server := servicetest.Pair(t)
		reply := servicetest.Reply(t, servicetest.Send(t, socket, c.d.Message(), server))
		code, message := refusal(t, reply)
		if code != c.want || message == "" {
			t.Errorf("%+v: the server answers %q %q, want REFUSE %s", c.d, code, message, c.want)
		}
		closed(t, c.d.Name+c.d.Rest, client)
	}
}

// A server keeps the connection that it refuses until the Linker ends the
// delivery. The Linker answers on its own descriptor of the connection, and
// under gVisor a close by the server shuts the connection down for the Linker
// too.
func TestARefusedConnectionStaysOpenUntilTheDeliveryEnds(t *testing.T) {
	socket, _ := serveConnect(t, service.Handler(messages()))
	for _, d := range []servicetest.Delivery{
		{Caller: "/a", Name: "messages", Rest: "/far"},
		{Caller: "/a", Name: "other"},
	} {
		client, server := servicetest.Pair(t)
		delivery := servicetest.Send(t, socket, d.Message(), server)
		refusal(t, servicetest.Reply(t, delivery))
		client.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		if n, err := client.Read(make([]byte, 1)); n != 0 || !os.IsTimeout(err) {
			t.Errorf("%s%s: with the delivery open, a read gives %d bytes and %v, want a connection that is open", d.Name, d.Rest, n, err)
		}
		delivery.Close()
		// The end of the delivery closes the connection, long before the
		// bound on the wait.
		client.SetReadDeadline(time.Now().Add(time.Second))
		if n, err := client.Read(make([]byte, 1)); n != 0 || err != io.EOF {
			t.Errorf("%s%s: after the delivery, a read gives %d bytes and %v, want the end", d.Name, d.Rest, n, err)
		}
	}
}

// A refused connection that the server still keeps holds no place of the bound,
// so it takes none from the next connection. The count is the live one.
func TestARefusedConnectionThatWaitsHoldsNoPlace(t *testing.T) {
	socket, _ := serveConnect(t, service.Handler(messages()))
	d := servicetest.Delivery{Caller: "/a", Name: "messages"}
	first := servicetest.Delivered(t, socket, d)
	for range 1023 {
		servicetest.Delivered(t, socket, d)
	}
	_, above := servicetest.Pair(t)
	// This delivery stays open, so the server keeps its connection.
	if code, _ := refusal(t, servicetest.Reply(t, servicetest.Send(t, socket, d.Message(), above))); code != "unavailable" {
		t.Fatalf("above the bound of 1024: %s", code)
	}
	first.Close()
	// The server learns of the end of first in a moment, well within the
	// time that it keeps a refused connection.
	for end := time.Now().Add(time.Second); ; time.Sleep(10 * time.Millisecond) {
		_, server := servicetest.Pair(t)
		reply := servicetest.Reply(t, servicetest.Send(t, socket, d.Message(), server))
		if len(reply) > 0 && reply[0] == 2 {
			return
		}
		if time.Now().After(end) {
			t.Fatal("a refused connection holds a place")
		}
	}
}

// refusal reads a REFUSE.
func refusal(t *testing.T, b []byte) (code, message string) {
	t.Helper()
	if len(b) < 1 || b[0] != 3 {
		t.Fatalf("the answer %q is no REFUSE", b)
	}
	b = b[1:]
	var out [2]string
	for i := range out {
		n := int(binary.BigEndian.Uint16(b))
		out[i], b = string(b[2:2+n]), b[2+n:]
	}
	if len(b) != 0 {
		t.Fatalf("REFUSE has %d bytes after its message", len(b))
	}
	return out[0], out[1]
}

// A CONNECT that is cut, breaks a bound or has not exactly one descriptor, and
// a type that the server does not know, close the delivery and the client's
// connection, with no answer.
func TestADeliveryThatBreaksThePageIsClosed(t *testing.T) {
	socket, _ := serveConnect(t, service.Handler(messages()))
	good := servicetest.Delivery{Caller: "/a", Name: "messages"}
	with := func(change func(*servicetest.Delivery)) []byte {
		d := good
		change(&d)
		return d.Message()
	}
	long := strings.Repeat("a", 2000)
	whole := good.Message()
	speaker2 := slices.Clone(whole)
	speaker2[72] = 2
	cases := map[string][]byte{
		"a type that is not known": append([]byte{9}, whole[1:]...),
		"a cut message":            whole[:len(whole)-1],
		"a byte after the end":     append(slices.Clone(whole), 0),
		"a speaker of 2":           speaker2,
		"no trace":                 with(func(d *servicetest.Delivery) { d.Trace = strings.Repeat("x", 55) }),
		"an empty caller":          with(func(d *servicetest.Delivery) { d.Caller = "" }),
		"a caller of 1025 bytes":   with(func(d *servicetest.Delivery) { d.Caller = strings.Repeat("/a", 513) }),
		"a caller that is no path": with(func(d *servicetest.Delivery) { d.Caller = "a/b" }),
		"an empty name":            with(func(d *servicetest.Delivery) { d.Name = "" }),
		"a name of 108 bytes":      with(func(d *servicetest.Delivery) { d.Name = long[:108] }),
		"a rest with no slash":     with(func(d *servicetest.Delivery) { d.Rest = "a" }),
		"a rest of 1025 bytes":     with(func(d *servicetest.Delivery) { d.Rest = "/" + long[:1024] }),
		"a label of 1025 bytes":    with(func(d *servicetest.Delivery) { d.Label = long[:1025] }),
		"early of 8193 bytes":      with(func(d *servicetest.Delivery) { d.Early = strings.Repeat("e", 8193) }),
		"above 11454 bytes":        append(slices.Clone(whole), make([]byte, 12000)...),
	}
	for what, message := range cases {
		client, server := servicetest.Pair(t)
		d := servicetest.Send(t, socket, message, server)
		if got := servicetest.Reply(t, d); len(got) != 0 {
			t.Errorf("%s: the server answers %q", what, got)
		}
		closed(t, what, client)
	}

	client, server := servicetest.Pair(t)
	if got := servicetest.Reply(t, servicetest.Send(t, socket, whole)); len(got) != 0 {
		t.Errorf("no descriptor: the server answers %q", got)
	}
	_, second := servicetest.Pair(t)
	if got := servicetest.Reply(t, servicetest.Send(t, socket, whole, server, second)); len(got) != 0 {
		t.Errorf("two descriptors: the server answers %q", got)
	}
	closed(t, "two descriptors", client)

	var pipe [2]int
	if err := syscall.Pipe(pipe[:]); err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(pipe[1])
	if got := servicetest.Reply(t, servicetest.Send(t, socket, whole, pipe[0])); len(got) != 0 {
		t.Errorf("a pipe: the server answers %q", got)
	}
	// The longest CONNECT that keeps each bound is taken.
	most := servicetest.Delivery{Caller: strings.Repeat("/abcdefg", 128), Name: "messages", Label: long[:1024], Early: strings.Repeat("e", 8192)}
	_, server = servicetest.Pair(t)
	if got := servicetest.Reply(t, servicetest.Send(t, socket, most.Message(), server)); len(got) == 0 || got[0] != 2 {
		t.Errorf("a CONNECT at its bounds: the server answers %q", got)
	}
}

// Before SWITCHED the server writes nothing to the client, and a delivery that
// ends with no SWITCHED is void. A delivery that waits holds up no other.
func TestADeliveryWaitsForSwitched(t *testing.T) {
	socket, _ := serveConnect(t, service.Handler(messages()))
	d := servicetest.Delivery{Caller: "/a", Name: "messages", Early: "GET / HTTP/1.1\r\nHost: x\r\n\r\n"}
	client, server := servicetest.Pair(t)
	waiting := servicetest.Send(t, socket, d.Message(), server)
	servicetest.Reply(t, waiting)
	client.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if n, err := client.Read(make([]byte, 1)); n != 0 || !os.IsTimeout(err) {
		t.Fatalf("before SWITCHED the client reads %d bytes, %v", n, err)
	}
	other := servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/b", Name: "messages"})
	if status, _, body := get(t, servicetest.H2Client(other), "POST", "/Who", "{}"); status != 200 {
		t.Errorf("beside a delivery that waits: %d %s", status, body)
	}
	waiting.Close()
	closed(t, "a delivery that ended with no SWITCHED", client)

	client, server = servicetest.Pair(t)
	wrong := servicetest.Send(t, socket, d.Message(), server)
	servicetest.Reply(t, wrong)
	wrong.Write([]byte{9})
	closed(t, "another type in place of SWITCHED", client)
}

// A stop ends a server with an idle connection and a delivery that waits, and
// closes both.
func TestAStopEndsTheConnectionsAndTheDeliveries(t *testing.T) {
	socket, stop := serveConnect(t, service.Handler(messages()))
	idle := servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/a", Name: "messages"})
	get(t, servicetest.H2Client(idle), "POST", "/Who", "{}")
	client, server := servicetest.Pair(t)
	servicetest.Reply(t, servicetest.Send(t, socket, servicetest.Delivery{Caller: "/a", Name: "messages"}.Message(), server))
	began := time.Now()
	if err := stop(); err != nil || time.Since(began) > 5*time.Second {
		t.Errorf("the stop takes %v and gives %v", time.Since(began), err)
	}
	closed(t, "a delivery that waits at a stop", client)
	if _, err := os.Stat(socket); !os.IsNotExist(err) {
		t.Errorf("the socket is still there: %v", err)
	}
}

// A call on a delivered connection learns of the stop by Stopping.
func TestACallOnADeliveredConnectionLearnsOfTheStop(t *testing.T) {
	began := make(chan struct{})
	socket, stop := serveConnect(t, service.Handler(service.Service{Name: "messages", Description: "d", Endpoints: []service.Endpoint{
		{Name: "Follow", Description: "d", Call: service.Stream(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(began)
			select {
			case <-service.Stopping(r.Context()):
				io.WriteString(w, "stopped")
			case <-time.After(5 * time.Second):
				io.WriteString(w, "no stop")
			}
		}))},
	}}))
	h2 := servicetest.H2Client(servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/a", Name: "messages"}))
	answer := make(chan string, 1)
	go func() {
		resp, err := h2.Post("http://sealab/Follow", "text/plain", nil)
		if err != nil {
			answer <- err.Error()
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		answer <- string(b)
	}()
	<-began
	stop()
	if got := <-answer; got != "stopped" {
		t.Errorf("the answer is %q", got)
	}
}

// A connection that is idle for longer than the time of a head stays.
func TestAnIdleConnectionOutlivesTheHeadTimeout(t *testing.T) {
	socket := filepath.Join(connectDir(t), "messages.sock")
	srv := service.NewServer(service.Handler(messages()))
	srv.ReadHeaderTimeout = 100 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- service.ServeAt(ctx, socket, srv, "messages") }()
	t.Cleanup(func() { cancel(); <-done })
	h2 := servicetest.H2Client(servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/a", Name: "messages"}))
	get(t, h2, "POST", "/Who", "{}")
	time.Sleep(300 * time.Millisecond)
	if status, _, _ := get(t, h2, "POST", "/Who", "{}"); status != 200 {
		t.Errorf("the second call: %d", status)
	}
}

// NewServer bounds the time for which a connection has no call. A connection that
// sends the preface of HTTP/2 and nothing more ends at that bound too: it holds a
// place of the server.
func TestAnIdleConnectionEnds(t *testing.T) {
	socket := filepath.Join(connectDir(t), "messages.sock")
	srv := service.NewServer(service.Handler(messages()))
	if srv.IdleTimeout != 2*time.Minute {
		t.Errorf("the bound of an idle connection is %v", srv.IdleTimeout)
	}
	srv.IdleTimeout = 200 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- service.ServeAt(ctx, socket, srv, "messages") }()
	t.Cleanup(func() { cancel(); <-done })
	for what, sent := range map[string]string{
		"the preface alone":  "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n\x00\x00\x00\x04\x00\x00\x00\x00\x00",
		"a call of HTTP/1.1": "GET / HTTP/1.1\r\nHost: sealab\r\n\r\n",
	} {
		c := servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/a", Name: "messages"})
		io.WriteString(c, sent)
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.Copy(io.Discard, c); err != nil {
			t.Errorf("%s: the idle connection stays: %v", what, err)
		}
	}
}

// An ask can name an endpoint, or with TakesRest a path below it, as its rest: a
// bind can lead there. The path of each request follows that rest, but for
// GET /, which gives the description.
func TestARestOfTheAskComesBeforeThePathOfACall(t *testing.T) {
	socket, _ := serveConnect(t, service.Handler(service.Service{Name: "graph", Description: "d", Endpoints: []service.Endpoint{
		{Name: "Get", Description: "d", TakesRest: true, Call: service.Stream(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, "rest "+service.Rest(r.Context()))
		}))},
		{Name: "One", Description: "d", Call: service.Stream(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, "one")
		}))},
	}}), "graph")
	for _, c := range []struct {
		rest, path string
		status     int
		body       string
	}{
		{"/Get", "/", 200, "rest"},
		{"/Get", "/a/b", 200, "rest a/b"},
		{"/Get/a", "/b", 200, "rest a/b"},
		{"/One", "/", 200, "one"},
		{"/One", "/a", 404, ""},
	} {
		h2 := servicetest.H2Client(servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/a", Name: "graph", Rest: c.rest}))
		if status, _, body := get(t, h2, "POST", c.path, ""); status != c.status || c.status == 200 && body != c.body {
			t.Errorf("rest %s, POST %s: %d %q, want %d %q", c.rest, c.path, status, body, c.status, c.body)
		}
	}
	// GET / gives the description, whatever the rest names.
	for _, rest := range []string{"/Get", "/Get/a", "/One"} {
		h2 := servicetest.H2Client(servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/a", Name: "graph", Rest: rest}))
		if status, _, body := get(t, h2, "GET", "/", ""); status != 200 || !strings.Contains(body, `"service":"graph"`) {
			t.Errorf("rest %s, GET /: %d %q, want the description", rest, status, body)
		}
	}
	for _, rest := range []string{"/One/a", "/None", "/Get/../One"} {
		_, server := servicetest.Pair(t)
		d := servicetest.Delivery{Caller: "/a", Name: "graph", Rest: rest}
		if code, _ := refusal(t, servicetest.Reply(t, servicetest.Send(t, socket, d.Message(), server))); code != "not_found" {
			t.Errorf("the rest %s is refused with %s, want not_found", rest, code)
		}
	}
}

// A path below an endpoint that takes a rest reaches it on a delivered
// connection, with each byte as the client sent it.
func TestARestBelowAnEndpointOfADelivery(t *testing.T) {
	socket, _ := serveConnect(t, service.Handler(service.Service{Name: "messages", Description: "d", Endpoints: []service.Endpoint{
		{Name: "Get", Description: "d", TakesRest: true, Call: service.Stream(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, service.Rest(r.Context())+" "+r.URL.RawQuery)
		}))},
	}}))
	h2 := servicetest.H2Client(servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/a", Name: "messages"}))
	for path, want := range map[string]string{"/Get/a/b?q=1": "a/b q=1", "/Get/a%2Fb/c": "a%2Fb/c"} {
		if status, _, body := get(t, h2, "POST", path, ""); status != 200 || body != want {
			t.Errorf("POST %s: %d %q, want 200 %q", path, status, body, want)
		}
	}
}

// A delivery with no CONNECT, or with no SWITCHED, is closed at the bound of a
// delivery.
func TestADeliveryThatStallsIsClosed(t *testing.T) {
	t.Cleanup(service.SetDeliveryTimeout(200 * time.Millisecond))
	socket, _ := serveConnect(t, service.Handler(messages()))
	d := servicetest.Delivery{Caller: "/a", Name: "messages"}
	client, server := servicetest.Pair(t)
	// Send waits for a server that does not listen yet, so it comes first.
	accepted := servicetest.Send(t, socket, d.Message(), server)
	if reply := servicetest.Reply(t, accepted); len(reply) == 0 || reply[0] != 2 {
		t.Fatalf("the server answers %q", reply)
	}
	silent, err := net.Dial("unixpacket", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	closed(t, "a delivery with no CONNECT", silent)
	closed(t, "the client of a delivery with no SWITCHED", client)
}

// A delivered connection on which no whole head of a first request, or preface
// of HTTP/2, comes within the time of a head is closed.
func TestADeliveredConnectionWithNoFirstRequestIsClosed(t *testing.T) {
	socket := filepath.Join(connectDir(t), "messages.sock")
	srv := service.NewServer(service.Handler(messages()))
	srv.ReadHeaderTimeout = 200 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- service.ServeAt(ctx, socket, srv, "messages") }()
	t.Cleanup(func() { cancel(); <-done })
	for _, sent := range []string{"", "POST /Who HTTP/1.1\r\n", "PRI * HTTP/2.0\r\n"} {
		conn := servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/a", Name: "messages"})
		io.WriteString(conn, sent)
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		if b, err := io.ReadAll(conn); os.IsTimeout(err) {
			t.Errorf("after %q the connection stays, with %q", sent, b)
		}
	}
}

// Served names take deliveries at once, each on a socket of the mode 0666.
func TestServedNamesTakeDeliveries(t *testing.T) {
	dir := connectDir(t)
	ctx, cancel := context.WithCancel(context.Background())
	names := []string{"one", "two.x"}
	done := make(chan error, len(names))
	for _, name := range names {
		srv := service.NewServer(service.Handler(service.Service{Name: name, Description: "d"}))
		go func() { done <- service.ServeNamedIn(ctx, dir, name, srv) }()
	}
	defer func() {
		cancel()
		for range names {
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
	}()
	for _, name := range names {
		socket := filepath.Join(dir, name+".sock")
		h2 := servicetest.H2Client(servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/a", Name: name}))
		if status, _, body := get(t, h2, "GET", "/", ""); status != 200 || !strings.Contains(body, `"service":"`+name+`"`) {
			t.Errorf("%s: GET /: %d %s", name, status, body)
		}
		info, err := os.Stat(socket)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o666 {
			t.Errorf("%s has the mode %o, want 666", name, info.Mode().Perm())
		}
	}
}

// A call of a served name learns of the stop by Stopping, as one of ServeAt.
func TestACallOfAServedNameLearnsOfTheStop(t *testing.T) {
	dir := connectDir(t)
	ctx, cancel := context.WithCancel(context.Background())
	stopping := make(chan (<-chan struct{}), 1)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stopping <- service.Stopping(r.Context())
		io.WriteString(w, "ok")
	})}
	done := make(chan error, 1)
	go func() { done <- service.ServeNamedIn(ctx, dir, "a", srv) }()
	h2 := servicetest.H2Client(servicetest.Delivered(t, filepath.Join(dir, "a.sock"), servicetest.Delivery{Caller: "/a", Name: "a"}))
	get(t, h2, "GET", "/", "")
	ch := <-stopping
	if ch == nil {
		t.Fatal("Stopping is nil")
	}
	cancel()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("Stopping did not close")
	}
	<-done
}
