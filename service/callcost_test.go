package service_test

// The benchmarks of docs/notes/call-cost.md that run in one process: the round
// trip of one small call, with one part of the way of a delivered call taken
// away in each. The stand-ins of the Linker and the telemetry service are in
// the same process, so "cpu-ns/op" counts them and the client too.

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/connectclient"
	"tangled.org/olix0r.net/sealab/internal/connectclient/connecttest"
	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// smallAnswer is the handler of the calls rows of bench.
var smallAnswer = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	io.Copy(io.Discard, r.Body)
	w.Header().Set("Content-Type", "application/json")
	io.WriteString(w, "{}")
})

func benchSocket(b *testing.B) string {
	b.Helper()
	// The path of a socket has a bound, and b.TempDir holds the long name of
	// the benchmark.
	dir, err := os.MkdirTemp("", "cc")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "bench.sock")
}

// onPlain serves h on a plain socket, and returns a client of it that speaks
// HTTP/2 when h2 is set, and else HTTP/1.1.
func onPlain(b *testing.B, h http.Handler, h2 bool) *http.Client {
	b.Helper()
	socket := benchSocket(b)
	ln, err := net.Listen("unix", socket)
	if err != nil {
		b.Fatal(err)
	}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(!h2)
	protocols.SetUnencryptedHTTP2(h2)
	srv := service.NewServer(h)
	srv.Protocols = protocols
	go srv.Serve(ln)
	b.Cleanup(func() { srv.Close() })
	t := &http.Transport{Protocols: protocols, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	b.Cleanup(t.CloseIdleConnections)
	return &http.Client{Transport: t, Timeout: time.Minute}
}

// served serves srv for the name bench on a socket of deliveries, and returns
// the socket. With bare, a delivered call has no wrapper.
func served(b *testing.B, srv *http.Server, bare bool) string {
	b.Helper()
	socket := benchSocket(b)
	var ln net.Listener
	end := func() {}
	var err error
	if bare {
		ln, err = service.ListenUnwrapped(socket, srv, "bench")
	} else {
		ln, end, err = service.ListenServed(filepath.Dir(socket), "bench", srv)
	}
	if err != nil {
		b.Fatal(err)
	}
	go srv.Serve(ln)
	b.Cleanup(func() { srv.Close(); end() })
	return socket
}

// throughClient returns a client of the server on socket that is
// internal/connectclient, with a stand-in of the Linker that hands its
// connection to the server. http2 is the client's option.
func throughClient(b *testing.B, socket string, http2 bool) *http.Client {
	b.Helper()
	l := connecttest.New(b)
	l.Raw("/bench", func(conn net.Conn, _ *bufio.Reader) {
		defer conn.Close()
		f, err := conn.(*net.UnixConn).File()
		if err != nil {
			b.Error(err)
			return
		}
		defer f.Close()
		fd, err := syscall.Dup(int(f.Fd()))
		if err != nil {
			b.Error(err)
			return
		}
		d := servicetest.Send(b, socket, servicetest.Delivery{Caller: "/a", Name: "bench"}.Message(), fd)
		servicetest.Reply(b, d)
		connecttest.Switch(conn, "h2c")
		if _, err := d.Write(servicetest.Switched); err != nil {
			b.Error(err)
		}
	})
	c := connectclient.New(l.Socket, "")
	c.HTTP2 = http2
	b.Cleanup(c.Close)
	return &http.Client{Transport: c, Timeout: time.Minute}
}

// callsOf measures serial calls of url on one connection of c.
func callsOf(b *testing.B, c *http.Client, url string) {
	b.Helper()
	call := func() {
		resp, err := c.Post(url, "application/json", strings.NewReader("{}"))
		if err != nil {
			b.Fatal(err)
		}
		defer resp.Body.Close()
		if _, err := io.ReadAll(resp.Body); err != nil || resp.StatusCode != http.StatusOK {
			b.Fatal(resp.Status, err)
		}
	}
	call()
	before := cpuTime(b)
	for b.Loop() {
		call()
	}
	b.ReportMetric(float64(cpuTime(b)-before)/float64(b.N), "cpu-ns/op")
}

func cpuTime(b *testing.B) time.Duration {
	var u syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &u); err != nil {
		b.Fatal(err)
	}
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}

// BenchmarkCallCost is the round trip of the way of the row "task" of bench,
// "http1", of the same way over HTTP/2, "full", and of "full" with one part
// taken away. "no-h2" also has no connectclient: compare it with
// "no-connectclient".
func BenchmarkCallCost(b *testing.B) {
	const url = "http://sealab/bench/Echo"
	newServer := func() *http.Server { return service.NewServer(smallAnswer) }
	b.Run("plain-http1", func(b *testing.B) { callsOf(b, onPlain(b, smallAnswer, false), url) })
	b.Run("plain-h2c", func(b *testing.B) { callsOf(b, onPlain(b, smallAnswer, true), url) })
	b.Run("http1", func(b *testing.B) { callsOf(b, throughClient(b, served(b, newServer(), false), false), url) })
	b.Run("full", func(b *testing.B) { callsOf(b, throughClient(b, served(b, newServer(), false), true), url) })
	b.Run("no-wrapper", func(b *testing.B) { callsOf(b, throughClient(b, served(b, newServer(), true), true), url) })
	b.Run("no-timeouts", func(b *testing.B) {
		srv := newServer()
		srv.ReadHeaderTimeout, srv.IdleTimeout = 0, 0
		callsOf(b, throughClient(b, served(b, srv, false), true), url)
	})
	b.Run("no-connectclient", func(b *testing.B) {
		socket := served(b, newServer(), false)
		conn := servicetest.Delivered(b, socket, servicetest.Delivery{Caller: "/a", Name: "bench"})
		c := servicetest.H2Client(conn)
		c.Timeout = time.Minute
		callsOf(b, c, "http://sealab/Echo")
	})
	b.Run("no-h2", func(b *testing.B) {
		c := servicetest.Client(b, served(b, newServer(), false), servicetest.Delivery{Caller: "/a", Name: "bench"})
		c.Timeout = time.Minute
		callsOf(b, c, "http://sealab/Echo")
	})
}

// dropped counts the lines of the log that say that a span was dropped.
type dropped struct {
	slog.Handler
	n *atomic.Int64
}

func (d dropped) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "the span of a call was dropped" {
		d.n.Add(1)
	}
	return nil
}

// BenchmarkCallSpan is the round trip of a call of a service of Handler, which
// sends a span, and of the same service when it is Unrecorded, which sends
// none. The handler of the calls rows of bench is not of Handler and sends
// none. The telemetry service is a stand-in that only answers.
func BenchmarkCallSpan(b *testing.B) {
	for _, c := range []struct {
		name       string
		unrecorded bool
	}{{"span", false}, {"no-span", true}} {
		b.Run(c.name, func(b *testing.B) {
			var got, drops atomic.Int64
			before := slog.Default()
			slog.SetDefault(slog.New(dropped{slog.DiscardHandler, &drops}))
			b.Cleanup(func() { slog.SetDefault(before) })
			telemetry := connecttest.New(b)
			telemetry.Serve("/telemetry/write", "h2c", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				got.Add(1)
			}))
			b.Cleanup(service.SetRealmSocket(telemetry.Socket))
			h := service.Handler(service.Service{Name: "bench", Description: "d", Unrecorded: c.unrecorded, Endpoints: []service.Endpoint{
				{Name: "Echo", Description: "d", Call: service.Stream(smallAnswer)},
			}})
			callsOf(b, throughClient(b, served(b, service.NewServer(h), false), true), "http://sealab/bench/Echo")
			b.ReportMetric(float64(drops.Load()), "dropped")
			b.ReportMetric(float64(got.Load()), "spans-received")
		})
	}
}
