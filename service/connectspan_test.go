package service_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// realm is a stand-in of the Linker that gives the ask for /telemetry/write and
// is then the telemetry service on the connection. It gives every other ask
// not_found.
type realm struct {
	socket string
	mu     sync.Mutex
	asks   []string
	bodies []string
}

func newRealm(t testing.TB, holds bool) *realm {
	t.Helper()
	s := &realm{}
	socket := filepath.Join(connectDir(t), "realm.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	t.Cleanup(service.SetRealmSocket(socket))
	s.socket = socket
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c, holds)
		}
	}()
	return s
}

func (s *realm) serve(c net.Conn, holds bool) {
	defer c.Close()
	br := bufio.NewReader(c)
	ask, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	s.mu.Lock()
	s.asks = append(s.asks, ask.Method+" "+ask.URL.Path+" "+ask.Header.Get("Upgrade")+" "+ask.Header.Get("Connection"))
	s.mu.Unlock()
	if !holds {
		body := `{"code":"not_found","message":"the realm holds no such name"}`
		io.WriteString(c, "HTTP/1.1 404 Not Found\r\nContent-Type: application/json\r\nConnection: close\r\nContent-Length: "+itoa(len(body))+"\r\n\r\n"+body)
		return
	}
	io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: sealab-connect/1\r\nSealab-Wire: h2c\r\n\r\n")
	for {
		r, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.bodies = append(s.bodies, r.URL.Path+" "+string(b))
		s.mu.Unlock()
		io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func (s *realm) got() (asks, bodies []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asks), slices.Clone(s.bodies)
}

type exported struct {
	ResourceSpans []struct {
		Resource struct {
			Attributes []struct {
				Value struct{ StringValue string }
			}
		}
		ScopeSpans []struct {
			Scope struct{ Name string }
			Spans []struct {
				Name, TraceID, ParentSpanID string
				Kind                        int
				Links                       []struct {
					TraceID, SpanID string
				}
				Status     struct{ Code int }
				Attributes []struct {
					Key   string
					Value struct{ IntValue string }
				}
			}
		}
	}
}

// Each call on a delivered connection sends a span to /telemetry/write of the
// server's realm, linked to the trace of CONNECT, through an ask. A call of a
// service that is Unrecorded sends none, and the stop sends what waits.
func TestEachCallOnADeliveredConnectionSendsASpan(t *testing.T) {
	r := newRealm(t, true)
	quiet := service.Service{Name: "quiet", Description: "d", Unrecorded: true, Endpoints: messages().Endpoints}
	for _, s := range []service.Service{messages(), quiet} {
		socket := filepath.Join(connectDir(t), s.Name+".sock")
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error)
		go func() { done <- service.ServeAt(ctx, socket, service.NewServer(service.Handler(s)), s.Name) }()
		h2 := servicetest.H2Client(servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/a", Name: s.Name}))
		get(t, h2, "POST", "/Who", "{}")
		get(t, h2, "GET", "/", "")
		cancel()
		<-done
	}
	asks, bodies := r.got()
	if len(bodies) != 1 {
		t.Fatalf("the realm got %d exports after the asks %q: %q", len(bodies), asks, bodies)
	}
	if want := "GET /telemetry/write sealab-connect/1 Upgrade"; asks[0] != want {
		t.Errorf("the ask is %q, want %q", asks[0], want)
	}
	path, body, _ := strings.Cut(bodies[0], " ")
	var e exported
	if err := json.Unmarshal([]byte(body), &e); err != nil || path != "/Traces" {
		t.Fatalf("%s %s: %v", path, body, err)
	}
	rs := e.ResourceSpans[0]
	sp := rs.ScopeSpans[0].Spans[0]
	trace := servicetest.DeliveryTrace
	if rs.Resource.Attributes[0].Value.StringValue != "messages" || rs.ScopeSpans[0].Scope.Name != "sealab.service" ||
		sp.Name != "Who" || sp.Kind != 2 || sp.TraceID != trace[3:35] || sp.ParentSpanID != trace[36:52] ||
		len(sp.Links) != 1 || sp.Links[0].TraceID != trace[3:35] || sp.Links[0].SpanID != trace[36:52] || sp.Status.Code != 0 {
		t.Errorf("the span is %s", body)
	}
}

// A server of a realm that holds no /telemetry/write serves its calls, and asks
// for it once, without another try; the pause then holds the next asks back.
func TestASpanOfARealmWithNoTelemetryIsNotSentAgain(t *testing.T) {
	r := newRealm(t, false)
	socket, stop := serveConnect(t, service.Handler(messages()))
	h2 := servicetest.H2Client(servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/a", Name: "messages"}))
	if status, _, _ := get(t, h2, "POST", "/Who", "{}"); status != 200 {
		t.Fatal(status)
	}
	time.Sleep(500 * time.Millisecond)
	stop()
	if asks, _ := r.got(); len(asks) != 1 {
		t.Errorf("the realm got the asks %q", asks)
	}
}

// A connection above the bound of the server is refused with unavailable.
func TestAConnectionAboveTheBoundIsRefused(t *testing.T) {
	t.Cleanup(service.SetMaxConns(1))
	socket, _ := serveConnect(t, service.Handler(messages()))
	d := servicetest.Delivery{Caller: "/a", Name: "messages"}
	first := servicetest.Delivered(t, socket, d)
	// The Linker's own export has places that no caller takes.
	servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/a", Name: "messages", Speaker: true})
	// So has the root, as many as the other callers together.
	root := servicetest.Delivery{Caller: "/", Name: "messages"}
	servicetest.Delivered(t, socket, root)
	_, above := servicetest.Pair(t)
	if code, _ := refusal(t, servicetest.Reply(t, servicetest.Send(t, socket, root.Message(), above))); code != "unavailable" {
		t.Errorf("above the bound of the root: %s", code)
	}
	_, server := servicetest.Pair(t)
	if code, _ := refusal(t, servicetest.Reply(t, servicetest.Send(t, socket, d.Message(), server))); code != "unavailable" {
		t.Errorf("above the bound: %s", code)
	}
	first.Close()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		_, server = servicetest.Pair(t)
		reply := servicetest.Reply(t, servicetest.Send(t, socket, d.Message(), server))
		if len(reply) > 0 && reply[0] == 2 {
			return
		}
		if time.Now().After(end) {
			t.Fatal("a connection that ended still counts")
		}
	}
}

// Each name of one socket has places of its own, so that the callers of one name
// take none from another.
func TestEachNameOfASocketHasItsOwnPlaces(t *testing.T) {
	t.Cleanup(service.SetMaxConns(1))
	socket := filepath.Join(connectDir(t), "two.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- service.ServeAt(ctx, socket, service.NewServer(http.NotFoundHandler()), "read", "write")
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(socket); err == nil {
			break
		} else if time.Now().After(end) {
			t.Fatal(err)
		}
	}
	read := servicetest.Delivery{Caller: "/a", Name: "read"}
	servicetest.Delivered(t, socket, read)
	_, above := servicetest.Pair(t)
	if code, _ := refusal(t, servicetest.Reply(t, servicetest.Send(t, socket, read.Message(), above))); code != "unavailable" {
		t.Errorf("above the bound of read: %s", code)
	}
	servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/a", Name: "write"})
}

// A call whose client left before the answer began states no status and no
// bytes of an answer. A call whose answer the client's leaving cut has the
// status 2, also when the handler returns as usual. An answer has begun when a
// part of it was flushed, or is too long for the buffer of the server.
func TestTheSpanOfACallWhoseClientLeft(t *testing.T) {
	r := newRealm(t, true)
	entered := make(chan struct{}, 1)
	wait := func(ctx context.Context) {
		entered <- struct{}{}
		<-ctx.Done()
	}
	stream := func(name string, write func(http.ResponseWriter)) service.Endpoint {
		return service.Endpoint{Name: name, Description: "d", Call: service.Stream(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			write(w)
			wait(r.Context())
		}))}
	}
	socket, _ := serveConnect(t, service.Handler(service.Service{Name: "messages", Description: "d", Endpoints: []service.Endpoint{
		{Name: "Wait", Description: "d", Call: service.Typed(func(ctx context.Context, _ struct{}) (whoOutput, error) {
			wait(ctx)
			return whoOutput{}, nil
		})},
		stream("Held", func(w http.ResponseWriter) { io.WriteString(w, "part") }),
		stream("Cut", func(w http.ResponseWriter) {
			io.WriteString(w, "part")
			http.NewResponseController(w).Flush()
		}),
		stream("Long", func(w http.ResponseWriter) { w.Write(make([]byte, 8192)) }),
	}}))
	cases := []struct {
		endpoint string
		// reads says that the client reads a part of the answer before it
		// leaves.
		reads bool
		// want is the status code of the answer, the bytes of its body, and
		// the code of the status of the span.
		want string
	}{{"Wait", false, "- 0 0"}, {"Held", false, "- 0 0"}, {"Cut", true, "200 4 2"}, {"Long", true, "200 8192 2"}}
	sent := 0
	for _, version := range []string{"HTTP/2", "HTTP/1.1"} {
		for _, c := range cases {
			conn := servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/a", Name: "messages"})
			conn.SetDeadline(time.Now().Add(5 * time.Second))
			if version == "HTTP/2" {
				h2 := servicetest.H2Client(conn)
				ctx, leave := context.WithCancel(context.Background())
				req, err := http.NewRequestWithContext(ctx, "POST", "http://sealab/"+c.endpoint, nil)
				if err != nil {
					t.Fatal(err)
				}
				read, done := make(chan struct{}), make(chan struct{})
				go func() {
					defer close(done)
					resp, err := h2.Do(req)
					if err != nil {
						return
					}
					defer resp.Body.Close()
					io.ReadFull(resp.Body, make([]byte, 4))
					close(read)
					<-ctx.Done()
				}()
				<-entered
				if c.reads {
					<-read
				}
				leave()
				<-done
			} else {
				io.WriteString(conn, "POST /"+c.endpoint+" HTTP/1.1\r\nHost: x\r\nContent-Length: 0\r\n\r\n")
				<-entered
				if c.reads {
					resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := io.ReadFull(resp.Body, make([]byte, 4)); err != nil {
						t.Fatal(err)
					}
				}
				conn.Close()
			}
			sent++
			var bodies []string
			for end := time.Now().Add(5 * time.Second); len(bodies) < sent; time.Sleep(10 * time.Millisecond) {
				if _, bodies = r.got(); time.Now().After(end) {
					t.Fatalf("%s %s: no span", version, c.endpoint)
				}
			}
			_, body, _ := strings.Cut(bodies[sent-1], " ")
			var e exported
			if err := json.Unmarshal([]byte(body), &e); err != nil {
				t.Fatal(err)
			}
			sp := e.ResourceSpans[0].ScopeSpans[0].Spans[0]
			values := map[string]string{"http.response.status_code": "-"}
			for _, a := range sp.Attributes {
				values[a.Key] = a.Value.IntValue
			}
			got := values["http.response.status_code"] + " " + values["http.response.body.size"] + " " + itoa(sp.Status.Code)
			if sp.Name != c.endpoint || got != c.want {
				t.Errorf("%s %s: the span of %s states %q, want %q", version, c.endpoint, sp.Name, got, c.want)
			}
		}
	}
}
