package linker

// The tests of sealab.olix0r.net/connect/v1 on a realm's socket, as
// docs/reference/connect.md states it. The stand-ins here are a client that
// writes the ask byte for byte, and a server that takes the delivery on a
// SOCK_SEQPACKET socket. They read the layout of the page, and use no code of
// the Linker's side.

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// delivery is what a server got of one delivery: the CONNECT, the client's
// connection, and the delivery itself, for the answer.
type delivery struct {
	id                        []byte
	trace                     string
	speaker                   byte
	caller, name, rest, label string
	early                     string
	client                    net.Conn
	conn                      *net.UnixConn
	size                      int
}

// accept answers ACCEPT with the wire byte and the task id.
func (d *delivery) accept(t *testing.T, wire byte, task string) {
	t.Helper()
	d.send(t, append([]byte{2, wire, 0, byte(len(task))}, task...))
}

func (d *delivery) refuse(t *testing.T, code, message string) {
	t.Helper()
	b := binary.BigEndian.AppendUint16([]byte{3}, uint16(len(code)))
	b = append(b, code...)
	b = binary.BigEndian.AppendUint16(b, uint16(len(message)))
	d.send(t, append(b, message...))
}

func (d *delivery) send(t *testing.T, b []byte) {
	t.Helper()
	if _, err := d.conn.Write(b); err != nil {
		t.Fatal(err)
	}
}

// switched reads SWITCHED.
func (d *delivery) switched(t *testing.T) {
	t.Helper()
	d.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	b := make([]byte, 16)
	n, err := d.conn.Read(b)
	if err != nil || n != 1 || b[0] != 4 {
		t.Fatalf("after ACCEPT the delivery gives %x, %v; want SWITCHED", b[:n], err)
	}
}

// takeDelivery reads one delivery from conn.
func takeDelivery(conn *net.UnixConn) (*delivery, error) {
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	b, oob := make([]byte, 12000), make([]byte, 64)
	n, oobn, _, _, err := conn.ReadMsgUnix(b, oob)
	if err != nil {
		return nil, err
	}
	conn.SetReadDeadline(time.Time{})
	msgs, err := unix.ParseSocketControlMessage(oob[:oobn])
	if err != nil || len(msgs) != 1 {
		return nil, fmt.Errorf("%d control messages, %v", len(msgs), err)
	}
	fds, err := unix.ParseUnixRights(&msgs[0])
	if err != nil || len(fds) != 1 {
		return nil, fmt.Errorf("%d descriptors, %v", len(fds), err)
	}
	f := os.NewFile(uintptr(fds[0]), "client")
	defer f.Close()
	client, err := net.FileConn(f)
	if err != nil {
		return nil, err
	}
	if n < 72+1+2 || b[0] != 1 {
		return nil, fmt.Errorf("%x is no CONNECT", b[:n])
	}
	d := &delivery{id: append([]byte(nil), b[1:17]...), trace: string(b[17:72]), speaker: b[72], client: client, conn: conn, size: n}
	at := 73
	for _, s := range []*string{&d.caller, &d.name, &d.rest, &d.label, &d.early} {
		if at+2 > n {
			return nil, errors.New("the CONNECT is cut")
		}
		l := int(binary.BigEndian.Uint16(b[at:]))
		if at += 2; at+l > n {
			return nil, errors.New("the CONNECT is cut")
		}
		*s, at = string(b[at:at+l]), at+l
	}
	if at != n {
		return nil, fmt.Errorf("%d bytes follow the CONNECT", n-at)
	}
	return d, nil
}

// serveDeliveries takes each delivery of ln and gives it to the channel.
func serveDeliveries(t *testing.T, ln *net.UnixListener) <-chan *delivery {
	t.Helper()
	out := make(chan *delivery, 16)
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.AcceptUnix()
			if err != nil {
				return
			}
			t.Cleanup(func() { conn.Close() })
			d, err := takeDelivery(conn)
			if err != nil {
				t.Errorf("a delivery: %v", err)
				continue
			}
			t.Cleanup(func() { d.client.Close() })
			out <- d
		}
	}()
	return out
}

// listenPacket binds a seqpacket socket of mode 0666 at path.
func listenPacket(t *testing.T, path string) *net.UnixListener {
	t.Helper()
	os.Remove(path)
	ln, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: path, Net: "unixpacket"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	return ln
}

// deliveries binds NAME.sock of the daemon's task as a server of connect/v1.
func (f *serveFixture) deliveries(t *testing.T, daemon, name string) <-chan *delivery {
	t.Helper()
	return serveDeliveries(t, listenPacket(t, filepath.Join(f.serveDir(t, daemon), name+".sock")))
}

func nextDelivery(t *testing.T, c <-chan *delivery) *delivery {
	t.Helper()
	select {
	case d := <-c:
		return d
	case <-time.After(5 * time.Second):
		t.Fatal("no delivery")
		return nil
	}
}

// askConn is one ask on its connection, before or after its answer.
type askConn struct {
	conn net.Conn
	br   *bufio.Reader
}

// sendAsk connects to socket and writes head, with no wait for an answer. A
// head that does not end in a blank line gets the lines of an ask.
func sendAsk(t *testing.T, socket, head string) *askConn {
	t.Helper()
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(conn, head); err != nil {
		t.Fatal(err)
	}
	return &askConn{conn, bufio.NewReader(conn)}
}

// askHead is the head of an ask of path, with more header lines.
func askHead(path string, more ...string) string {
	h := "GET " + path + " HTTP/1.1\r\nHost: sealab\r\nConnection: Upgrade\r\nUpgrade: sealab-connect/1\r\n"
	for _, line := range more {
		h += line + "\r\n"
	}
	return h + "\r\n"
}

func (a *askConn) response(t *testing.T) *http.Response {
	t.Helper()
	resp, err := http.ReadResponse(a.br, &http.Request{Method: "GET"})
	if err != nil {
		t.Fatalf("no answer to the ask: %v", err)
	}
	return resp
}

// refusal reads a refusal, checks its form, and returns its status and code
// with the message.
func (a *askConn) refusal(t *testing.T) (int, string, string) {
	t.Helper()
	resp := a.response(t)
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var e service.Error
	if err := json.Unmarshal(body, &e); err != nil || e.Code == "" {
		t.Fatalf("answer %d %q is no refusal: %v", resp.StatusCode, body, err)
	}
	if got := resp.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type %q", got)
	}
	if resp.ContentLength != int64(len(body)) {
		t.Errorf("Content-Length %d of %d bytes", resp.ContentLength, len(body))
	}
	if !resp.Close {
		t.Error("the refusal does not say Connection: close")
	}
	if _, err := a.br.ReadByte(); err != io.EOF {
		t.Errorf("the Linker did not close the connection: %v", err)
	}
	return resp.StatusCode, e.Code, e.Message
}

func (a *askConn) wantRefusal(t *testing.T, status int, code string) string {
	t.Helper()
	gotStatus, gotCode, message := a.refusal(t)
	if gotStatus != status || gotCode != code {
		t.Fatalf("refusal %d %s %q, want %d %s", gotStatus, gotCode, message, status, code)
	}
	return message
}

// wantSwitch reads the 101 and checks Sealab-Wire and Task-Id.
func (a *askConn) wantSwitch(t *testing.T, wire, task string) {
	t.Helper()
	resp := a.response(t)
	if resp.StatusCode != http.StatusSwitchingProtocols {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("answer %d %s, want 101", resp.StatusCode, body)
	}
	for header, want := range map[string]string{"Connection": "Upgrade", "Upgrade": "sealab-connect/1", "Sealab-Wire": wire, "Task-Id": task} {
		if got := resp.Header.Get(header); got != want {
			t.Errorf("%s: %q, want %q", header, got, want)
		}
	}
}

// connectFixture is wired of the serving fixture with the daemon's inbox as a server of
// connect/v1.
func connectFixture(t *testing.T) (f *serveFixture, got <-chan *delivery, inA, inB, inC string) {
	t.Helper()
	f = newServeFixture(t)
	inA, inB, inC = f.wired(t)
	return f, f.deliveries(t, f.daemon, "inbox"), inA, inB, inC
}

const askTrace = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

// The ask becomes one CONNECT with the fields of the page, the server gets the
// client's connection, and the client gets the 101 and then the server's
// bytes. The Linker keeps no copy of the connection: the client reads the end
// when the server closes.
func TestAnAskGivesTheServerTheClientsConnection(t *testing.T) {
	f, got, inA, inB, _ := connectFixture(t)
	a := sendAsk(t, socketOf(f.dir, inB), askHead("/inbox/x/y", "Traceparent: "+askTrace, "Sealab-Caller-Label: on the far host"))
	d := nextDelivery(t, got)
	if d.speaker != 0 || len(d.id) != 16 || d.name != "inbox" || d.rest != "/x/y" || d.label != "on the far host" || d.early != "" {
		t.Errorf("CONNECT %+v", d)
	}
	if want := "/" + inB; d.caller != want {
		t.Errorf("caller %q, want %q: the path below the realm of the server", d.caller, want)
	}
	if !regexp.MustCompile(`^00-4bf92f3577b34da6a3ce929d0e0e4736-[0-9a-f]{16}-01$`).MatchString(d.trace) || strings.Contains(d.trace, "00f067aa0ba902b7") {
		t.Errorf("trace %q, want the trace of the ask with a span of the Linker's", d.trace)
	}
	// Nothing reaches the client before SWITCHED but the 101.
	d.accept(t, 1, "")
	a.wantSwitch(t, "h2c", "")
	d.switched(t)
	d.client.Write([]byte("from the server"))
	b := make([]byte, 15)
	if _, err := io.ReadFull(a.br, b); err != nil || string(b) != "from the server" {
		t.Fatalf("the client reads %q, %v", b, err)
	}
	a.conn.Write([]byte("from the client"))
	if _, err := io.ReadFull(d.client, b); err != nil || string(b) != "from the client" {
		t.Fatalf("the server reads %q, %v", b, err)
	}
	d.client.Close()
	if _, err := a.br.ReadByte(); err != io.EOF {
		t.Fatalf("the client reads %v after the server closed: the Linker holds the connection", err)
	}
	// Another realm of another depth gets another path, and a new id.
	sendAsk(t, socketOf(f.dir, inA), askHead("/bot"))
	other := nextDelivery(t, got)
	if other.caller != "/"+inA || other.name != "inbox" || other.rest != "" || string(other.id) == string(d.id) {
		t.Errorf("CONNECT %+v", other)
	}
}

// The bytes that the Linker read after the head go to the server as early.
func TestTheBytesAfterTheHeadAreEarly(t *testing.T) {
	f, got, _, inB, _ := connectFixture(t)
	a := sendAsk(t, socketOf(f.dir, inB), askHead("/inbox")+"PRI early")
	d := nextDelivery(t, got)
	if d.early != "PRI early" {
		t.Fatalf("early %q", d.early)
	}
	d.accept(t, 2, "")
	a.wantSwitch(t, "http/1.1", "")
}

// A request that asks for nothing, as an earlier client sends it, gets 400 with words
// that name the ask, and no server gets a delivery.
func TestARequestThatIsNoAskIsToldHowToAsk(t *testing.T) {
	f, got, _, inB, _ := connectFixture(t)
	for _, request := range []string{
		"GET / HTTP/1.1\r\nHost: sealab\r\n\r\n",
		"GET /inbox HTTP/1.1\r\nHost: sealab\r\n\r\n",
		"POST /inbox/Call HTTP/1.1\r\nHost: sealab\r\nContent-Length: 2\r\n\r\n{}",
	} {
		resp := sendAsk(t, socketOf(f.dir, inB), request).response(t)
		body, _ := io.ReadAll(resp.Body)
		var e service.Error
		json.Unmarshal(body, &e)
		if resp.StatusCode != http.StatusBadRequest || e.Code != service.InvalidArgument || !strings.Contains(e.Message, "Upgrade: sealab-connect/1") || !strings.Contains(e.Message, "/sys/service") {
			t.Errorf("%.20q gets %d %s, want invalid_argument with the headers of an ask and /sys/service", request, resp.StatusCode, body)
		}
	}
	select {
	case d := <-got:
		t.Fatalf("a delivery of a request that is no ask: %+v", d)
	default:
	}
}

// Each request that is no ask by a rule of "The ask" gets 400
// invalid_argument, and no server gets a delivery.
func TestAnAskThatBreaksARuleIsRefused(t *testing.T) {
	f, got, _, inB, _ := connectFixture(t)
	long := strings.Repeat("a/", 512)
	head := func(first string, lines ...string) string {
		return first + "\r\nHost: sealab\r\n" + strings.Join(lines, "\r\n") + "\r\n\r\n"
	}
	up, conn := "Upgrade: sealab-connect/1", "Connection: Upgrade"
	for what, request := range map[string]string{
		"POST":                        head("POST /inbox HTTP/1.1", up, conn),
		"HTTP/1.0":                    head("GET /inbox HTTP/1.0", up, conn),
		"HTTP/1.0 with no Host":       "GET /inbox HTTP/1.0\r\n" + up + "\r\n" + conn + "\r\n\r\n",
		"a body":                      head("GET /inbox HTTP/1.1", up, conn, "Content-Length: 2") + "{}",
		"chunks":                      head("GET /inbox HTTP/1.1", up, conn, "Transfer-Encoding: chunked") + "0\r\n\r\n",
		"a query":                     askHead("/inbox?a=1"),
		"an empty query":              askHead("/inbox?"),
		"a percent":                   askHead("/inbox/%41"),
		"an empty part":               askHead("/inbox//x"),
		"a dot part":                  askHead("/inbox/./x"),
		"two dots":                    askHead("/inbox/../x"),
		"a path above its bound":      askHead("/inbox/" + long + "x"),
		"no Connection":               head("GET /inbox HTTP/1.1", up),
		"another Upgrade with it":     head("GET /inbox HTTP/1.1", up, conn, "Upgrade: h2c"),
		"a label of two lines":        askHead("/inbox", "Sealab-Caller-Label: a", "Sealab-Caller-Label: b"),
		"a label that is not ASCII":   askHead("/inbox", "Sealab-Caller-Label: caf\u00e9"),
		"a label above its bound":     askHead("/inbox", "Sealab-Caller-Label: "+strings.Repeat("a", 1025)),
		"a head above its bound":      askHead("/inbox", "X: "+strings.Repeat("a", 8<<10)),
		"a set of names with no rest": askHead("/"),
	} {
		t.Run(what, func(t *testing.T) {
			sendAsk(t, socketOf(f.dir, inB), request).wantRefusal(t, 400, "invalid_argument")
		})
	}
	select {
	case d := <-got:
		t.Fatalf("a delivery of a refused ask: %+v", d)
	default:
	}
}

// A name that leads to no server is refused by where it leads.
func TestAnAskOfNoServerIsRefused(t *testing.T) {
	f := newServeFixture(t)
	inA, inB, _ := f.wired(t)
	callOK(t, rootCaller(f.l), realmSvc+"/Bind", `{"realm":"a","bind":{"/set/one":"/`+serviceA+`"}}`)
	for what, c := range map[string]struct {
		socket, path string
		status       int
		code         string
	}{
		"a name that is not held": {inB, "/nothing", 404, "not_found"},
		"a set":                   {inA, "/set", 404, "not_found"},
		"a set of the system's":   {inB, "/sys", 404, "not_found"},
		// The daemon bound no socket for the name.
		"a name that nothing serves": {inA, "/bot", 503, "unavailable"},
	} {
		t.Run(what, func(t *testing.T) {
			sendAsk(t, socketOf(f.dir, c.socket), askHead(c.path)).wantRefusal(t, c.status, c.code)
		})
	}
}

// A rest that the binds make longer than 1024 bytes is refused, though the
// path of the ask is in its bound.
func TestARestAboveItsBoundIsRefused(t *testing.T) {
	f, _, inA, _, _ := connectFixture(t)
	long := strings.Repeat("/"+strings.Repeat("a", 30), 30)
	callOK(t, rootCaller(f.l), realmSvc+"/Bind", `{"realm":"a","bind":{"/deep":"./b/inbox`+long+`"}}`)
	sendAsk(t, socketOf(f.dir, inA), askHead("/deep/"+strings.Repeat("b", 200))).wantRefusal(t, 400, "invalid_argument")
}

// What the server answers reaches the client: its refusal as it is, and a
// broken or missing answer as a fault.
func TestTheAnswerOfTheServerIsTheAnswerOfTheAsk(t *testing.T) {
	f, got, _, inB, _ := connectFixture(t)
	message := func(b ...byte) func(*delivery) { return func(d *delivery) { d.send(t, b) } }
	for what, c := range map[string]struct {
		answer func(*delivery)
		status int
		code   string
	}{
		"its refusal":               {func(d *delivery) { d.refuse(t, "already_exists", "taken") }, 409, "already_exists"},
		"its refusal of the rest":   {func(d *delivery) { d.refuse(t, "not_found", "taken") }, 404, "not_found"},
		"no answer":                 {func(d *delivery) { d.conn.Close() }, 503, "unavailable"},
		"a type that is none":       {message(9), 500, "internal"},
		"an ACCEPT that is cut":     {message(2, 1), 500, "internal"},
		"an ACCEPT with more":       {message(2, 1, 0, 0, 0), 500, "internal"},
		"a wire that is none":       {message(2, 4, 0, 0), 500, "internal"},
		"a task id in no form":      {message(2, 3, 0, 1, 'A'), 500, "internal"},
		"a code that is none":       {func(d *delivery) { d.refuse(t, "unknown", "x") }, 500, "internal"},
		"a message above its bound": {func(d *delivery) { d.refuse(t, "internal", strings.Repeat("x", 4097)) }, 500, "internal"},
	} {
		t.Run(what, func(t *testing.T) {
			a := sendAsk(t, socketOf(f.dir, inB), askHead("/inbox"))
			c.answer(nextDelivery(t, got))
			said := a.wantRefusal(t, c.status, c.code)
			if strings.HasPrefix(what, "its refusal") && said != "taken" {
				t.Errorf("message %q, want the server's", said)
			}
		})
	}
}

// A server that does not answer within the bound, and a server that is not
// there, give unavailable.
func TestAServerThatDoesNotAnswerIsUnavailable(t *testing.T) {
	f, got, _, inB, _ := connectFixture(t)
	f.l.deliverWait = 200 * time.Millisecond
	a := sendAsk(t, socketOf(f.dir, inB), askHead("/inbox"))
	nextDelivery(t, got)
	a.wantRefusal(t, 503, "unavailable")
	os.Remove(filepath.Join(f.serveDir(t, f.daemon), "inbox.sock"))
	sendAsk(t, socketOf(f.dir, inB), askHead("/inbox")).wantRefusal(t, 503, "unavailable")
}

// An ask that has not switched holds one of the socket's places, and one that
// has switched holds none.
func TestOnlyAsksThatHaveNotSwitchedHoldAPlace(t *testing.T) {
	f := newServeFixture(t)
	f.more = func(c *Config) { c.MaxConnections = 2 }
	f.restart(t, nil)
	_, inB, _ := f.wired(t)
	got := f.deliveries(t, f.daemon, "inbox")
	socket := socketOf(f.dir, inB)
	one, two := sendAsk(t, socket, askHead("/inbox")), sendAsk(t, socket, askHead("/inbox"))
	first, second := nextDelivery(t, got), nextDelivery(t, got)
	sendAsk(t, socket, askHead("/inbox")).wantRefusal(t, 503, "unavailable")
	first.accept(t, 1, "")
	second.accept(t, 1, "")
	one.wantSwitch(t, "h2c", "")
	two.wantSwitch(t, "h2c", "")
	first.switched(t)
	second.switched(t)
	// Both connections live on, and two more asks pass. The Linker frees a
	// place after it sends SWITCHED, so an ask can still find the bound full.
	passes(t, socket, got)
	passes(t, socket, got)
}

// passes asks for /inbox until an ask has a place, and waits for its delivery.
func passes(t *testing.T, socket string, got <-chan *delivery) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		a := sendAsk(t, socket, askHead("/inbox"))
		refused := make(chan struct{})
		go func() {
			// An ask with a place gets no answer before the server's.
			if _, err := a.br.Peek(1); err == nil {
				close(refused)
			}
		}()
		select {
		case <-got:
			return
		case <-refused:
			a.conn.Close()
		}
	}
	t.Fatal("no ask got a place")
}

// A service of the system takes a delivery as a server does, with the whole path
// of the caller and its name on the host.
func TestAServiceOfTheHostTakesADelivery(t *testing.T) {
	f := newServeFixture(t)
	path := filepath.Join(shortDir(t), "d.sock")
	got := serveDeliveries(t, listenPacket(t, path))
	hostIn(f.l).delivery(serviceA, path)
	root := rootCaller(f.l)
	id := spawnIn(t, root, `{"realm":"a","image":"img"}`)
	a := sendAsk(t, socketOf(f.dir, id), askHead("/"+serviceA+"/Messages"))
	d := nextDelivery(t, got)
	if want := "/" + f.a + "/" + id; d.caller != want || d.name != serviceA || d.rest != "/Messages" {
		t.Errorf("CONNECT of %q %q %q, want %q %q %q", d.caller, d.name, d.rest, want, serviceA, "/Messages")
	}
	d.accept(t, 1, "")
	a.wantSwitch(t, "h2c", "")
}

// delivery sets the socket of the service name of the host for Delivery.
func (f *fakeHost) delivery(name, path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sockets == nil {
		f.sockets = map[string]string{}
	}
	f.sockets[name] = path
}

// Delivery connects to the socket that delivery set, or to a server of the
// handler of the name.
func (f *fakeHost) Delivery(ctx context.Context, name string) (net.Conn, error) {
	f.mu.Lock()
	if len(f.faults) > 0 {
		fault := f.faults[0]
		f.faults = f.faults[1:]
		f.mu.Unlock()
		panic(fault)
	}
	path, h := f.sockets[name], f.s[name]
	f.mu.Unlock()
	switch {
	case path != "":
		return (&net.Dialer{}).DialContext(ctx, "unixpacket", path)
	case h == nil:
		return nil, errors.New("the host has no such service")
	}
	ours, theirs, err := seqPair()
	if err != nil {
		return nil, err
	}
	go serveDelivery(theirs, h)
	return ours, nil
}

// h2Over returns a client of HTTP/2 by prior knowledge on the switched
// connection of a.
func h2Over(t *testing.T, a *askConn) *http.Client {
	t.Helper()
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	conns := make(chan net.Conn, 1)
	conns <- &bufferedConn{a.conn, a.br}
	tr := &http.Transport{Protocols: protocols, DialContext: func(context.Context, string, string) (net.Conn, error) {
		select {
		case c := <-conns:
			return c, nil
		default:
			return nil, errors.New("the connection is used")
		}
	}}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: 10 * time.Second}
}

type bufferedConn struct {
	net.Conn
	r io.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// systemAsk asks for path as the task of a fresh realm that binds the system's
// services, and returns a client on the switched connection.
func systemAsk(t *testing.T, f *serveFixture, task, path string) *http.Client {
	t.Helper()
	a := sendAsk(t, socketOf(f.dir, task), askHead(path))
	a.wantSwitch(t, "h2c", "")
	a.conn.SetDeadline(time.Time{})
	return h2Over(t, a)
}

func callH2(t *testing.T, c *http.Client, method, path, body string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, "http://sealab"+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, b
}

// The Linker serves a name below /sys itself on the switched connection: a
// path names an endpoint alone, GET / describes the service, and Run is no
// call there.
func TestTheLinkerServesANameBelowSys(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	task := startTask(t, root, `["/sys/task","/sys/version"]`)
	c := systemAsk(t, f, task, "/sys/version")
	if status, body := callH2(t, c, "POST", "/Get", `{}`); status != 200 || !strings.Contains(string(body), `"platform"`) {
		t.Errorf("Get: %d %s", status, body)
	}
	if status, body := callH2(t, c, "GET", "/", ""); status != 200 || !strings.Contains(string(body), `"`+VersionProtocol+`"`) {
		t.Errorf("GET /: %d %s", status, body)
	}
	tasks := systemAsk(t, f, task, "/sys/task")
	if status, body := callH2(t, tasks, "POST", "/List", `{}`); status != 200 || !strings.Contains(string(body), `"tasks"`) {
		t.Errorf("List: %d %s", status, body)
	}
	if status, body := callH2(t, tasks, "POST", "/Run", `{"image":"img"}`+"\n"); status != 404 {
		t.Errorf("Run: %d %s, want not_found", status, body)
	}
	// A realm that lacks the service gets no switch.
	sendAsk(t, socketOf(f.dir, task), askHead("/sys/realm")).wantRefusal(t, 404, "not_found")
}

// A connection that switched does not switch again: a second ask on it gets a
// refusal, and the connection serves its name on.
func TestAConnectionBelowSysTakesNoSecondAsk(t *testing.T) {
	f := newServeFixture(t)
	task := startTask(t, rootCaller(f.l), `["/sys/task","/sys/version"]`)
	a := sendAsk(t, socketOf(f.dir, task), askHead("/sys/version"))
	a.wantSwitch(t, "h2c", "")
	for _, c := range []struct {
		request string
		status  int
		says    string
	}{
		{askHead("/sys/task"), http.StatusBadRequest, "a connection cannot be upgraded"},
		{"GET / HTTP/1.1\r\nHost: sealab\r\n\r\n", http.StatusOK, VersionProtocol},
	} {
		if _, err := io.WriteString(a.conn, c.request); err != nil {
			t.Fatal(err)
		}
		resp := a.response(t)
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != c.status || !strings.Contains(string(body), c.says) {
			t.Errorf("%q: %d %s, %v, want %d with %q", c.request, resp.StatusCode, body, err, c.status, c.says)
		}
	}
}

// A connection to a name below /sys ends with the task's socket, and with the
// Linker.
func TestAConnectionBelowSysEndsWithItsSocket(t *testing.T) {
	f := newServeFixture(t)
	task := startTask(t, rootCaller(f.l), `["/sys/version"]`)
	a := sendAsk(t, socketOf(f.dir, task), askHead("/sys/version"))
	a.wantSwitch(t, "h2c", "")
	f.l.Close()
	if _, err := a.br.ReadByte(); err != io.EOF {
		t.Fatalf("the connection reads %v after the Linker stopped, want its end", err)
	}
}

// List of /sys/service gives what GET / gave, without the prose, and Describe
// asks a server by a delivery with the asking caller and GET / on it.
func TestTheServiceServiceListsAndDescribes(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.a = newNamed(t, root, `{"name":"c","bind":["/sys/service"]}`)
	path := filepath.Join(shortDir(t), "d.sock")
	got := serveDeliveries(t, listenPacket(t, path))
	hostIn(f.l).delivery(serviceA, path)
	served := make(chan string, 2)
	go func() {
		for d := range got {
			served <- fmt.Sprintf("%s %s %q", d.caller, d.name, d.rest)
			if req := describeOn(d, 2); req != "" {
				served <- req
			}
		}
	}()
	callOK(t, root, realmSvc+"/Bind", `{"realm":"c","bind":["/`+serviceA+`"]}`)
	task := spawnIn(t, root, `{"realm":"c","image":"img"}`)
	c := systemAsk(t, f, task, "/sys/service")

	// The Bind read the description of the service.
	<-served
	<-served
	status, body := callH2(t, c, "POST", "/Describe", `{"service":"/`+serviceA+`"}`)
	if status != 200 || !strings.Contains(string(body), `"service":"/`+serviceA+`"`) || !strings.Contains(string(body), `"endpoints"`) {
		t.Fatalf("Describe: %d %s", status, body)
	}
	if want := fmt.Sprintf("/%s/%s %s \"\"", f.a, task, serviceA); <-served != want {
		t.Errorf("the delivery of Describe is not %s", want)
	}
	if got := <-served; got != "GET /" {
		t.Errorf("Describe asks %q, want GET /", got)
	}
	status, body = callH2(t, c, "POST", "/List", `{}`)
	var out struct {
		Realm    struct{ Name, Task string }
		Services []struct{ Service, Description string }
		Images   []struct{ Image string }
		Cut      bool
		About    *string
	}
	if err := json.Unmarshal(body, &out); err != nil || status != 200 {
		t.Fatalf("List: %d %s %v", status, body, err)
	}
	if out.Realm.Name != "c" || out.Realm.Task != task || out.About != nil || len(out.Images) == 0 || len(out.Services) != 2 || out.Services[0].Service != "/sys/service" || out.Services[1].Description != "d" {
		t.Errorf("List gives %s", body)
	}
	if status, body = callH2(t, c, "POST", "/Describe", `{"service":"/nothing"}`); status != 404 {
		t.Errorf("Describe of nothing: %d %s", status, body)
	}
	if status, body = callH2(t, c, "POST", "/Describe", `{"service":"/`+strings.Repeat("a", 1024)+`"}`); status != 400 {
		t.Errorf("Describe above the bound: %d %s", status, body)
	}
	if status, body = callH2(t, c, "POST", "/Describe", `{"service":"/sys"}`); status != 200 || !strings.Contains(string(body), `"entries"`) {
		t.Errorf("Describe of a set: %d %s", status, body)
	}
}

// List holds its place until its client has read the answer: the realm builds no
// more answers at once than its places, when nobody reads them.
func TestAnUnreadListKeepsItsPlace(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) { c.system = namesTable() })
	l.describeTimeout = time.Second
	root := rootCaller(l)
	newNamed(t, root, `{"name":"c","bind":["/sys/service"]}`)
	path := filepath.Join(shortDir(t), "d.sock")
	ln := listenPacket(t, path)
	t.Cleanup(func() { ln.Close() })
	hostIn(l).delivery(serviceA, path)
	go packetServer(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"service":%q,"description":%q,"endpoints":[]}`, serviceA, strings.Repeat("d", 200<<10))
	}), nil)
	// The answer is larger than what the connection holds.
	callOK(t, root, realmSvc+"/Bind", `{"realm":"c","bind":{"/a":"/`+serviceA+`","/b":"/`+serviceA+`","/c":"/`+serviceA+`","/d":"/`+serviceA+`"}}`)
	task := spawnIn(t, root, `{"realm":"c","image":"img"}`)
	list := func() *askConn {
		a := sendAsk(t, socketOf(dir, task), askHead("/sys/service")+"POST /List HTTP/1.1\r\nHost: sealab\r\nContent-Length: 2\r\n\r\n{}")
		a.wantSwitch(t, "h2c", "")
		return a
	}
	var unread []*askConn
	for range maxDescribing {
		a := list()
		if resp := a.response(t); resp.StatusCode != http.StatusOK {
			t.Fatalf("List answers %d", resp.StatusCode)
		}
		// The end of what the client sends does not give the place back.
		a.conn.(*net.UnixConn).CloseWrite()
		unread = append(unread, a)
	}
	if resp := list().response(t); resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("List beside %d answers that nobody reads: %d, want %d", maxDescribing, resp.StatusCode, http.StatusServiceUnavailable)
	}
	for _, a := range unread {
		a.conn.Close()
	}
	waitFor(t, func() bool { return list().response(t).StatusCode == http.StatusOK })
}

// The end of a connection and the stop of its socket can both close the listener
// of the connection, at once.
func TestTheListenerOfAConnectionClosesOnce(t *testing.T) {
	for range 1000 {
		ln := newOneConn(nil, nil)
		var closes sync.WaitGroup
		for range 8 {
			closes.Go(func() { ln.Close() })
		}
		closes.Wait()
	}
}

// /sys/service keeps the rules of every service of sealab: a description, and
// examples that have the form of the schemas.
func TestTheDescriptionOfTheServiceService(t *testing.T) {
	f := newServeFixture(t)
	servicetest.Check(t, service.Handler(f.l.servicesService(nil)), ServicePath)
}

// tether is the stand-in for the tether of a task that Run over an ask
// started: it takes the delivery on the socket that the Runner bound.
func tether(t *testing.T, f *serveFixture) (starts <-chan runner.StartInput, got <-chan *delivery) {
	t.Helper()
	out := make(chan runner.StartInput, 1)
	deliveries := make(chan *delivery, 1)
	f.fr.mu.Lock()
	f.fr.onStart = func(in runner.StartInput) error {
		if !in.Listen {
			return nil
		}
		ln := listenPacket(t, filepath.Join(f.dir, in.ID, "task.sock"))
		taken := serveDeliveries(t, ln)
		go func() {
			if d, ok := <-taken; ok {
				deliveries <- d
			}
		}()
		out <- in
		return nil
	}
	f.fr.mu.Unlock()
	return out, deliveries
}

// An ask of /sys/task/Run starts a task with the tether's socket, delivers the
// client's connection there with the name task and the rest /Run, and early
// holds only what follows the start object.
func TestAnAskOfRunGivesTheTasksTetherTheConnection(t *testing.T) {
	f := newServeFixture(t)
	caller := startTask(t, rootCaller(f.l), spawning)
	starts, got := tether(t, f)
	a := sendAsk(t, socketOf(f.dir, caller), askHead("/sys/task/Run")+`{"image":"img","args":["cat"]}`+"\n\x05\x00\x00\x00\x02hi")
	var start runner.StartInput
	select {
	case start = <-starts:
	case <-time.After(5 * time.Second):
		t.Fatal("no start with listen")
	}
	if start.Image == "" || len(start.Args) != 1 {
		t.Errorf("Start %+v", start)
	}
	d := nextDelivery(t, got)
	if d.name != "task" || d.rest != "/Run" || d.early != "\x05\x00\x00\x00\x02hi" || d.caller != "/" {
		t.Errorf("CONNECT %q %q %q %q", d.caller, d.name, d.rest, d.early)
	}
	d.accept(t, 3, start.ID)
	a.wantSwitch(t, "frames", start.ID)
	d.switched(t)
	service.WriteFrame(d.client, service.FrameOutput, []byte("out"))
	if kind, p, err := service.ReadFrame(a.br); err != nil || kind != service.FrameOutput || string(p) != "out" {
		t.Fatalf("frame %d %q, %v", kind, p, err)
	}
}

// A start that fails before the switch is a refusal, and a task whose tether
// takes no connection is stopped.
func TestARunThatFailsBeforeTheSwitchIsARefusal(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	caller := startTask(t, root, spawning)
	spawnIn(t, socketCaller(socketOf(f.dir, caller)), `{"image":"img","label":"taken"}`)
	starts, got := tether(t, f)
	ask := func(object string) *askConn {
		return sendAsk(t, socketOf(f.dir, caller), askHead("/sys/task/Run")+object)
	}
	for what, c := range map[string]struct {
		object string
		status int
		code   string
	}{
		"no object":             {"x\n", 400, "invalid_argument"},
		"a member that is none": {`{"image":"img","nothing":1}` + "\n", 400, "invalid_argument"},
		"no newline":            {`{"image":"img"}`, 400, "invalid_argument"},
		"a line too long":       {strings.Repeat("a", 1<<20+1) + "\n", 400, "invalid_argument"},
		"an image that is none": {`{"image":"nothing"}` + "\n", 404, "not_found"},
		"a label that is taken": {`{"image":"img","label":"taken"}` + "\n", 409, "already_exists"},
	} {
		t.Run(what, func(t *testing.T) {
			a := ask(c.object)
			if what == "no newline" {
				a.conn.(*net.UnixConn).CloseWrite()
			}
			a.wantRefusal(t, c.status, c.code)
		})
	}
	for what, answer := range map[string]func(d *delivery, id string){
		"the tether refuses": func(d *delivery, _ string) { d.refuse(t, "unavailable", "full") },
		"another id":         func(d *delivery, _ string) { d.accept(t, 3, "abcdefgh") },
		"another wire":       func(d *delivery, id string) { d.accept(t, 1, id) },
	} {
		t.Run(what, func(t *testing.T) {
			a := ask(`{"image":"img"}` + "\n")
			id := (<-starts).ID
			answer(nextDelivery(t, got), id)
			status, code, _ := a.refusal(t)
			if status != 503 && status != 500 {
				t.Errorf("refusal %d %s", status, code)
			}
			waitFor(t, func() bool {
				f.fr.mu.Lock()
				defer f.fr.mu.Unlock()
				return strings.Contains(strings.Join(f.fr.stops, " "), id)
			})
		})
	}
}

// The Linker records each ask in a span sealab.connection of kind SERVER at
// the caller's path, with the attributes of "Records".
func TestEachAskHasASpanOfTheConnection(t *testing.T) {
	f, got, _, inB, _ := connectFixture(t)
	path := "/" + f.a + "/" + f.b + "/" + inB
	// span returns the next span of an ask of the task, and not of the root.
	span := func() map[string]any {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			select {
			case s := <-f.telemetry:
				for _, sp := range s.spans {
					if s.path == path && sp["name"] == "sealab.connection" {
						return sp
					}
				}
			case <-deadline:
				t.Fatal("no span of a connection")
			}
		}
	}
	a := sendAsk(t, socketOf(f.dir, inB), askHead("/inbox/x", "Traceparent: "+askTrace, "Sealab-Caller-Label: far"))
	d := nextDelivery(t, got)
	d.accept(t, 1, "")
	a.wantSwitch(t, "h2c", "")
	sp := span()
	if sp["kind"] != float64(2) || sp["traceId"] != "4bf92f3577b34da6a3ce929d0e0e4736" || sp["parentSpanId"] != "00f067aa0ba902b7" || sp["spanId"] != d.trace[36:52] {
		t.Errorf("span %v", sp)
	}
	for key, want := range map[string]any{
		"sealab.service":            "inbox",
		"sealab.server.path":        "/" + f.a + "/" + f.b + "/" + f.daemon + "/" + lastTaskOf(f.fr, f.daemon),
		"sealab.connection.id":      fmt.Sprintf("%x", d.id),
		"sealab.caller_label":       "far",
		"http.response.status_code": "101",
	} {
		v := attrValue(sp, key)
		if v["stringValue"] != want && v["intValue"] != want {
			t.Errorf("%s is %v, want %v", key, v, want)
		}
	}
	sendAsk(t, socketOf(f.dir, inB), askHead("/nothing")).wantRefusal(t, 404, "not_found")
	sp = span()
	if v := attrValue(sp, "http.response.status_code"); v["intValue"] != "404" || attrValue(sp, "sealab.server.path") != nil {
		t.Errorf("the span of a refusal: %v", sp)
	}
}

// describeOn accepts the delivery d with the wire byte, answers one request on
// the client's connection with a description, and returns the request's line,
// or "" when none comes.
func describeOn(d *delivery, wire byte) string {
	d.conn.Write([]byte{2, wire, 0, 0})
	d.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	d.conn.Read(make([]byte, 1))
	d.conn.Close()
	req, err := http.ReadRequest(bufio.NewReader(d.client))
	if err != nil {
		return ""
	}
	body := `{"service":"` + d.name + `","description":"d","endpoints":[{"name":"Call","description":"e"}]}`
	fmt.Fprintf(d.client, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
	d.client.Close()
	return req.Method + " " + req.URL.Path
}

// No name below /sys takes a rest but /sys/task, which takes /Run alone: the
// Linker refuses it before the switch.
func TestARestBelowASystemNameIsRefused(t *testing.T) {
	f := newServeFixture(t)
	task := startTask(t, rootCaller(f.l), `["/sys/task","/sys/version","/sys/service"]`)
	for _, path := range []string{
		"/sys/version/Nothing", "/sys/version/a/b/c", "/sys/version/Get", "/sys/service/zz/yy",
		"/sys/task/Run/x", "/sys/task/run", "/sys/task/Spawn",
	} {
		t.Run(path, func(t *testing.T) {
			sendAsk(t, socketOf(f.dir, task), askHead(path)).wantRefusal(t, 404, "not_found")
		})
	}
}

// Describe of a path below a server gives the server's refusal, and of the
// server's name says that the server answered. It reaches a name that a daemon
// serves, as List does, and refuses a server that answers frames.
func TestDescribeGivesWhatTheServerAnswers(t *testing.T) {
	f := newServeFixture(t)
	_, _, inC := f.wired(t)
	for _, realm := range []string{"a", "a/b", "a/b/c"} {
		callOK(t, rootCaller(f.l), realmSvc+"/Bind", `{"realm":"`+realm+`","bind":["/sys/service"]}`)
	}
	got := f.deliveries(t, f.daemon, "inbox")
	answers := make(chan func(*delivery), 1)
	go func() {
		for d := range got {
			(<-answers)(d)
		}
	}()
	c := systemAsk(t, f, inC, "/sys/service")
	refuse := func(code, message string) func(*delivery) {
		return func(d *delivery) { d.refuse(t, code, message) }
	}
	for _, x := range []struct {
		what, path string
		answer     func(*delivery)
		status     int
		says       string
	}{
		{"a rest that is none", "/inbox/none", refuse("not_found", "no such rest"), 404, `"no such rest"`},
		{"a fault below", "/inbox/none", refuse("internal", "it broke"), 500, `"it broke"`},
		{"a fault of the name", "/inbox", refuse("internal", "it broke"), 503, "answered status 500"},
		{"frames", "/inbox", func(d *delivery) { describeOn(d, 3) }, 503, "unavailable"},
		{"the name", "/inbox", func(d *delivery) { describeOn(d, 2) }, 200, `"endpoints"`},
	} {
		t.Run(x.what, func(t *testing.T) {
			answers <- x.answer
			status, body := callH2(t, c, "POST", "/Describe", `{"service":"`+x.path+`"}`)
			if status != x.status || !strings.Contains(string(body), x.says) {
				t.Errorf("Describe of %s: %d %s", x.path, status, body)
			}
		})
	}
	answers <- func(d *delivery) { describeOn(d, 2) }
	status, body := callH2(t, c, "POST", "/List", `{}`)
	if status != 200 || !strings.Contains(string(body), `"description":"d"`) {
		t.Errorf("List: %d %s", status, body)
	}
}

// A request on a switched connection that brings no traceparent is in the trace
// of the ask.
func TestARequestOnASwitchedConnectionIsInTheTraceOfTheAsk(t *testing.T) {
	f := newServeFixture(t)
	task := startTask(t, rootCaller(f.l), `["/sys/task"]`)
	a := sendAsk(t, socketOf(f.dir, task), askHead("/sys/task", "Traceparent: "+askTrace))
	a.wantSwitch(t, "h2c", "")
	a.conn.SetDeadline(time.Time{})
	status, body := callH2(t, h2Over(t, a), "POST", "/Spawn", `{"image":"img"}`)
	var out struct{ ID string }
	if err := json.Unmarshal(body, &out); err != nil || status != 200 {
		t.Fatalf("Spawn: %d %s", status, body)
	}
	shown := callOK(t, socketCaller(socketOf(f.dir, task)), taskSvc+"/Show", `{"task":"`+out.ID+`"}`)
	if got := shown["trace_id"]; got != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Errorf("the trace of the new task is %v", got)
	}
}

// An ask with no Traceparent is in the trace of the caller's task.
func TestAnAskWithNoTraceparentIsInTheTraceOfTheTask(t *testing.T) {
	f, got, _, inB, _ := connectFixture(t)
	shown := callOK(t, rootCaller(f.l), taskSvc+"/Show", `{"realm":"a/b","task":"`+inB+`"}`)
	sendAsk(t, socketOf(f.dir, inB), askHead("/inbox"))
	if d := nextDelivery(t, got); d.trace[3:35] != shown["trace_id"] {
		t.Errorf("trace %s, want %v", d.trace, shown["trace_id"])
	}
}

// The record of an ask of a name that leads to nothing names the path by which
// the realm holds it.
func TestTheRecordOfAnAskThatLeadsToNothingNamesTheService(t *testing.T) {
	f, _, inA, _, _ := connectFixture(t)
	callOK(t, rootCaller(f.l), realmSvc+"/Bind", `{"realm":"a","bind":{"/x/y":"./b/inbox"}}`)
	callOK(t, rootCaller(f.l), taskSvc+"/StopDaemon", `{"realm":"a/b","daemon":"srv"}`)
	for path, want := range map[string]string{"/bot": "bot", "/bot/z": "bot", "/x/y/z": "x/y"} {
		mark := len(f.log.String())
		sendAsk(t, socketOf(f.dir, inA), askHead(path)).wantRefusal(t, 503, "unavailable")
		if line := connectionLine(t, f, mark); line["service"] != want {
			t.Errorf("%s: the service is %v, want %q", path, line["service"], want)
		}
	}
}

// connectionLine waits for the log line of an ask after the byte mark of the
// log, and returns it.
func connectionLine(t *testing.T, f *serveFixture, mark int) (line map[string]any) {
	t.Helper()
	waitFor(t, func() bool {
		for _, l := range strings.Split(f.log.String()[mark:], "\n") {
			if json.Unmarshal([]byte(l), &line) == nil && line["msg"] == "connection" {
				return true
			}
		}
		return false
	})
	return line
}

// The log line of an ask has these members and no other, as the contract says.
func TestTheLogLineOfAnAsk(t *testing.T) {
	f, got, _, inB, _ := connectFixture(t)
	task := startTask(t, rootCaller(f.l), `["/sys/version"]`)
	members := []string{"level", "msg", "realm", "service", "span_id", "status", "time", "trace_id"}
	mark := len(f.log.String())
	sendAsk(t, socketOf(f.dir, inB), askHead("/inbox"))
	nextDelivery(t, got).accept(t, 1, "")
	if got := slices.Sorted(maps.Keys(connectionLine(t, f, mark))); !slices.Equal(got, members) {
		t.Errorf("the line of a server has %q", got)
	}
	mark = len(f.log.String())
	sendAsk(t, socketOf(f.dir, task), askHead("/sys/version")).wantSwitch(t, "h2c", "")
	want := slices.Sorted(slices.Values(append(members, "host_service")))
	if got := slices.Sorted(maps.Keys(connectionLine(t, f, mark))); !slices.Equal(got, want) {
		t.Errorf("the line of a name of the root has %q", got)
	}
}

// A call of /sys/service makes no span.
func TestACallOfTheServiceServiceMakesNoSpan(t *testing.T) {
	f := newServeFixture(t)
	task := startTask(t, rootCaller(f.l), `["/sys/service"]`)
	if status, body := callH2(t, systemAsk(t, f, task, "/sys/service"), "POST", "/List", `{}`); status != 200 {
		t.Fatalf("List: %d %s", status, body)
	}
	sendAsk(t, socketOf(f.dir, task), askHead("/nothing")).wantRefusal(t, 404, "not_found")
	end := time.After(time.Second)
	for {
		select {
		case s := <-f.telemetry:
			for _, sp := range s.spans {
				if sp["name"] != "sealab.connection" && attrValue(sp, "sealab.service")["stringValue"] == ServicePath {
					t.Errorf("a span of a call: %v", sp)
				}
			}
		case <-end:
			return
		}
	}
}

// The bytes that came with the head of an ask of a name below /sys reach the
// Linker's server, which takes HTTP/1.1 too.
func TestTheBytesAfterTheHeadReachANameBelowSys(t *testing.T) {
	f := newServeFixture(t)
	task := startTask(t, rootCaller(f.l), `["/sys/version"]`)
	a := sendAsk(t, socketOf(f.dir, task), askHead("/sys/version")+"GET / HTTP/1.1\r\nHost: sealab\r\n\r\n")
	a.wantSwitch(t, "h2c", "")
	resp := a.response(t)
	if body, err := io.ReadAll(resp.Body); err != nil || resp.StatusCode != 200 || !strings.Contains(string(body), VersionProtocol) {
		t.Errorf("GET /: %d %s %v", resp.StatusCode, body, err)
	}
}

// A connection to a name below /sys ends when its task stops.
func TestAConnectionBelowSysEndsWhenItsTaskStops(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"v","bind":["/sys/version"]}`)
	task := spawnIn(t, root, `{"realm":"v","image":"img"}`)
	a := sendAsk(t, socketOf(f.dir, task), askHead("/sys/version"))
	a.wantSwitch(t, "h2c", "")
	callOK(t, root, taskSvc+"/Stop", `{"realm":"v","task":"`+task+`"}`)
	if _, err := a.br.ReadByte(); err != io.EOF {
		t.Fatalf("the connection reads %v after the task stopped, want its end", err)
	}
}

// An ask of a path of the system reaches its service.
func TestAnAskOfAPathOfTheSystemReachesItsService(t *testing.T) {
	f := newServeFixture(t)
	task := startTask(t, rootCaller(f.l), `["/sys/task"]`)
	if status, body := callH2(t, systemAsk(t, f, task, "/sys/task"), "POST", "/List", `{}`); status != 200 {
		t.Errorf("List: %d %s", status, body)
	}
}

// wantNoSwitched reads the end of the delivery d, with no SWITCHED before it.
func wantNoSwitched(t *testing.T, d *delivery) {
	t.Helper()
	d.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	b := make([]byte, 16)
	if n, err := d.conn.Read(b); err != io.EOF {
		t.Errorf("the delivery gives %x, %v; want its end", b[:n], err)
	}
}

// A client that left before the 101 gives the server no SWITCHED.
func TestAClientThatLeftGivesTheServerNoSwitched(t *testing.T) {
	f, got, _, inB, _ := connectFixture(t)
	a := sendAsk(t, socketOf(f.dir, inB), askHead("/inbox"))
	d := nextDelivery(t, got)
	a.conn.Close()
	d.accept(t, 1, "")
	wantNoSwitched(t, d)
}

// A client that left before the 101 of Run has its task stopped.
func TestARunWhoseClientLeftIsStopped(t *testing.T) {
	f := newServeFixture(t)
	caller := startTask(t, rootCaller(f.l), spawning)
	starts, got := tether(t, f)
	a := sendAsk(t, socketOf(f.dir, caller), askHead("/sys/task/Run")+`{"image":"img"}`+"\n")
	id := (<-starts).ID
	d := nextDelivery(t, got)
	a.conn.Close()
	d.accept(t, 3, id)
	wantNoSwitched(t, d)
	waitFor(t, func() bool {
		f.fr.mu.Lock()
		defer f.fr.mu.Unlock()
		return strings.Contains(strings.Join(f.fr.stops, " "), id)
	})
}

// The label of an ask of Run is in the CONNECT to the tether.
func TestTheLabelOfARunReachesTheTether(t *testing.T) {
	f := newServeFixture(t)
	caller := startTask(t, rootCaller(f.l), spawning)
	_, got := tether(t, f)
	sendAsk(t, socketOf(f.dir, caller), askHead("/sys/task/Run", "Sealab-Caller-Label: far")+`{"image":"img"}`+"\n")
	if d := nextDelivery(t, got); d.label != "far" {
		t.Errorf("label %q", d.label)
	}
}

// A start that lasts longer than the still bound keeps its connection.
func TestASlowStartKeepsTheConnectionOfRun(t *testing.T) {
	f := newServeFixture(t)
	// The limit holds for each connection to the Linker that restarts with it,
	// so the calls that set the test up come first.
	caller := startTask(t, rootCaller(f.l), spawning)
	f.more = func(c *Config) { c.stillTimeout = 300 * time.Millisecond }
	f.restart(t, nil)
	starts, got := tether(t, f)
	f.fr.mu.Lock()
	start := f.fr.onStart
	f.fr.onStart = func(in runner.StartInput) error {
		if in.Listen {
			time.Sleep(900 * time.Millisecond)
		}
		return start(in)
	}
	f.fr.mu.Unlock()
	a := sendAsk(t, socketOf(f.dir, caller), askHead("/sys/task/Run")+`{"image":"img"}`+"\n")
	id := (<-starts).ID
	nextDelivery(t, got).accept(t, 3, id)
	a.wantSwitch(t, "frames", id)
}

// An ask of Run while the Linker restores starts no task.
func TestAnAskOfRunDuringTheRestoreStartsNoTask(t *testing.T) {
	f := newServeFixture(t)
	caller := startTask(t, rootCaller(f.l), spawning)
	starts, _ := tether(t, f)
	f.l.mu.Lock()
	f.l.restoring = true
	f.l.mu.Unlock()
	a := sendAsk(t, socketOf(f.dir, caller), askHead("/sys/task/Run")+`{"image":"img"}`+"\n")
	if message := a.wantRefusal(t, 503, "unavailable"); message != "sealab is restarting" {
		t.Errorf("message %q", message)
	}
	select {
	case in := <-starts:
		t.Errorf("a start: %+v", in)
	default:
	}
}

// A server keeps a connection that it refused until the Linker ends the
// delivery, so the Linker ends it only after it is done with the client's
// connection: docs/reference/connect.md, "The server's side".
func TestARefusedDeliveryEndsAfterTheLinkersAnswer(t *testing.T) {
	f, got, _, inB, _ := connectFixture(t)
	a := sendAsk(t, socketOf(f.dir, inB), askHead("/inbox"))
	d := nextDelivery(t, got)
	d.refuse(t, "not_found", "x")
	a.wantRefusal(t, http.StatusNotFound, service.NotFound)
	// The client stays, so the Linker still reads what it sends.
	d.conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if n, err := d.conn.Read(make([]byte, 16)); !os.IsTimeout(err) {
		t.Errorf("with the client there, the delivery gives %d bytes and %v, want a delivery that is open", n, err)
	}
	a.conn.Close()
	d.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if n, err := d.conn.Read(make([]byte, 16)); n != 0 || err != io.EOF {
		t.Errorf("after the client went, the delivery gives %d bytes and %v, want the end", n, err)
	}
}

// A server holds the same open file description as the Linker, and can clear
// O_NONBLOCK on it. Each write and read of the Linker on the client's
// connection still ends within its bound, and frees the ask's place.
func TestAServerCannotBlockTheLinkerOnTheClientsConnection(t *testing.T) {
	for what, answer := range map[string]struct {
		fill   bool
		answer func(*testing.T, *delivery)
	}{
		"a refusal, with a client that stays": {false, func(t *testing.T, d *delivery) { d.refuse(t, "not_found", "x") }},
		"an ACCEPT, with a full buffer":       {true, func(t *testing.T, d *delivery) { d.accept(t, 1, "") }},
	} {
		t.Run(what, func(t *testing.T) {
			f := newServeFixture(t)
			_, inB, _ := f.wired(t)
			f.more = func(c *Config) { c.MaxConnections = 1 }
			f.restart(t, nil)
			got := f.deliveries(t, f.daemon, "inbox")
			socket := socketOf(f.dir, inB)
			sendAsk(t, socket, askHead("/inbox"))
			d := nextDelivery(t, got)
			clearNonblock(t, d.client, answer.fill)
			answer.answer(t, d)
			d.client.Close()
			placeFrees(t, socket)
		})
	}
}

// clearNonblock clears O_NONBLOCK on the client's connection that a server
// got, after it filled what the client has not read, when fill says so.
func clearNonblock(t *testing.T, client net.Conn, fill bool) {
	t.Helper()
	raw, err := client.(syscall.Conn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.Control(func(fd uintptr) {
		if fill {
			for _, size := range []int{64 << 10, 4 << 10, 256, 1} {
				for b := make([]byte, size); ; {
					if _, err := unix.Write(int(fd), b); err != nil {
						break
					}
				}
			}
		}
		unix.SetNonblock(int(fd), false)
	}); err != nil {
		t.Fatal(err)
	}
}

// placeFrees waits until an ask at socket gets the one place of the socket.
func placeFrees(t *testing.T, socket string) {
	t.Helper()
	waitFor(t, func() bool {
		a := sendAsk(t, socket, askHead("/nothing"))
		defer a.conn.Close()
		return a.response(t).StatusCode == http.StatusNotFound
	})
}

// The tether of a task of Run holds the client's connection as a server does.
func TestATetherCannotBlockTheLinkerOnTheClientsConnection(t *testing.T) {
	f := newServeFixture(t)
	caller := startTask(t, rootCaller(f.l), spawning)
	f.more = func(c *Config) { c.MaxConnections = 1 }
	f.restart(t, nil)
	_, got := tether(t, f)
	socket := socketOf(f.dir, caller)
	sendAsk(t, socket, askHead("/sys/task/Run")+`{"image":"img"}`+"\n")
	d := nextDelivery(t, got)
	clearNonblock(t, d.client, false)
	d.refuse(t, "unavailable", "full")
	d.client.Close()
	placeFrees(t, socket)
}
