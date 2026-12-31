package main

// The benchmark of docs/notes/call-cost.md that runs in two tasks of sealab,
// whose method that note gives. The server is TestCallCostServer in a task, and
// the client is BenchmarkCallCostTasks in a task of another realm. Both skip
// without the variable of their side.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/connectclient"
	"tangled.org/olix0r.net/sealab/service"
)

// callCostDir names the directory, in a volume of both tasks, of the plain
// socket of the server.
const callCostDir = "CALL_COST_DIR"

// usage is what the server says of itself: its processor time, and the spans
// that it dropped or could not send.
type usage struct {
	CPU     time.Duration
	Dropped int64
}

// lost counts the lines of the log that say that a span is lost.
type lost struct {
	slog.Handler
	n *atomic.Int64
}

func (l lost) Handle(ctx context.Context, r slog.Record) error {
	if strings.Contains(r.Message, "span") {
		l.n.Add(1)
	}
	return l.Handler.Handle(ctx, r)
}

func processorTime(tb testing.TB) time.Duration {
	var u syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &u); err != nil {
		tb.Fatal(err)
	}
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}

// TestCallCostServer serves until SIGTERM: the handler of the calls rows as
// bench and on the plain socket plain.sock, and a service of Handler as rec,
// whose calls send a span, and as quiet, whose calls send none.
func TestCallCostServer(t *testing.T) {
	dir := os.Getenv(callCostDir)
	if dir == "" || os.Getenv("CALL_COST_SERVE") == "" {
		t.Skip("the server of BenchmarkCallCostTasks, in a task")
	}
	var drops atomic.Int64
	slog.SetDefault(slog.New(lost{slog.NewTextHandler(os.Stderr, nil), &drops}))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	plain := http.NewServeMux()
	plain.Handle("/", smallAnswer)
	plain.HandleFunc("/Usage", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(usage{processorTime(t), drops.Load()})
	})
	socket := dir + "/plain.sock"
	os.Remove(socket)
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	go (&http.Server{Handler: plain, Protocols: protocols}).Serve(l)

	handler := func(name string, unrecorded bool) http.Handler {
		return service.Handler(service.Service{Name: name, Description: "d", Unrecorded: unrecorded, Endpoints: []service.Endpoint{
			{Name: "Echo", Description: "d", Call: service.Stream(smallAnswer)},
		}})
	}
	failed := make(chan error, 3)
	for name, h := range map[string]http.Handler{"bench": smallAnswer, "rec": handler("rec", false), "quiet": handler("quiet", true)} {
		go func() { failed <- service.ServeNamed(ctx, name, service.NewServer(h)) }()
	}
	if err := <-failed; err != nil {
		t.Fatal(err)
	}
}

// askFor asks for name on the realm's socket, and returns the connection of the
// switch, as internal/connectclient does, so that a plain http.Transport can
// speak on it.
func askFor(ctx context.Context, name string) (net.Conn, error) {
	c, err := (&net.Dialer{}).DialContext(ctx, "unix", realmSocket)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: sealab\r\nConnection: Upgrade\r\nUpgrade: sealab-connect/1\r\n\r\n", name)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err == nil && resp.StatusCode != http.StatusSwitchingProtocols {
		err = fmt.Errorf("the ask for %s is answered %s", name, resp.Status)
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	// The server writes nothing before the client does, so br holds nothing.
	return c, nil
}

// BenchmarkCallCostTasks is the round trip of one small call from this task to
// the task of TestCallCostServer: on the plain socket in the volume, and
// through the Linker.
func BenchmarkCallCostTasks(b *testing.B) {
	dir := os.Getenv(callCostDir)
	if dir == "" {
		b.Skip("needs the server of TestCallCostServer in another task")
	}
	transport := func(h2 bool, dial func(context.Context) (net.Conn, error)) *http.Transport {
		protocols := new(http.Protocols)
		protocols.SetHTTP1(!h2)
		protocols.SetUnencryptedHTTP2(h2)
		return &http.Transport{Protocols: protocols, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) }}
	}
	onSocket := func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", dir+"/plain.sock")
	}
	onLinker := func(name string) func(context.Context) (net.Conn, error) {
		return func(ctx context.Context) (net.Conn, error) { return askFor(ctx, name) }
	}
	overHTTP2 := func() *connectclient.Client {
		c := connectclient.New(realmSocket, "")
		c.HTTP2 = true
		return c
	}
	control := &http.Client{Transport: transport(false, onSocket), Timeout: time.Minute}
	server := func() (u usage) {
		resp, err := control.Get("http://sealab/Usage")
		if err != nil {
			b.Fatal(err)
		}
		defer resp.Body.Close()
		if err := json.NewDecoder(resp.Body).Decode(&u); err != nil {
			b.Fatal(err)
		}
		return u
	}
	for _, c := range []struct {
		name string
		rt   http.RoundTripper
		url  string
	}{
		{"socket-http1", transport(false, onSocket), "http://sealab/Echo"},
		{"socket-h2c", transport(true, onSocket), "http://sealab/Echo"},
		// The way of the row "task" of bench.
		{"linker-http1-connectclient", connectclient.New(realmSocket, ""), "http://sealab/bench/Echo"},
		{"linker-h2c-connectclient", overHTTP2(), "http://sealab/bench/Echo"},
		{"linker-h2c-transport", transport(true, onLinker("/bench")), "http://sealab/Echo"},
		{"linker-http1", transport(false, onLinker("/bench")), "http://sealab/Echo"},
		// An ask for each call: what one more connection costs.
		{"linker-ask-each-call", &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return askFor(ctx, "/bench") }}, "http://sealab/Echo"},
		{"handler-span", overHTTP2(), "http://sealab/rec/Echo"},
		{"handler-no-span", overHTTP2(), "http://sealab/quiet/Echo"},
	} {
		b.Run(c.name, func(b *testing.B) {
			client := &http.Client{Transport: c.rt, Timeout: time.Minute}
			if err := post(client, c.url); err != nil {
				b.Fatal(err)
			}
			before, own := server(), processorTime(b)
			for b.Loop() {
				if err := post(client, c.url); err != nil {
					b.Fatal(err)
				}
			}
			own = processorTime(b) - own
			// The spans that wait go after the last answer.
			b.StopTimer()
			time.Sleep(200 * time.Millisecond)
			after := server()
			b.ReportMetric(float64(own)/float64(b.N), "client-cpu-ns/op")
			b.ReportMetric(float64(after.CPU-before.CPU)/float64(b.N), "server-cpu-ns/op")
			b.ReportMetric(float64(after.Dropped-before.Dropped), "lost-spans")
		})
	}
}

// BenchmarkCallCostExport is the round trip of one export of one span to the
// /telemetry/write of this realm, one after another, as the sender of a server
// posts them. It adds b.N spans to the telemetry service of the host.
func BenchmarkCallCostExport(b *testing.B) {
	if os.Getenv(callCostDir) == "" {
		b.Skip("posts spans to the telemetry service of the host")
	}
	t := connectclient.New(realmSocket, "")
	b.Cleanup(t.Close)
	client := &http.Client{Transport: t, Timeout: time.Minute}
	export := func() {
		now := time.Now().UnixNano()
		body := fmt.Sprintf(`{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"callcost"}}]},"scopeSpans":[{"spans":[{"traceId":%q,"spanId":%q,"name":"Echo","kind":2,"startTimeUnixNano":"%d","endTimeUnixNano":"%d"}]}]}]}`,
			service.NewTraceID(), service.NewSpanID(), now, now+1000)
		resp, err := client.Post("http://sealab/telemetry/write/Traces", "application/json", strings.NewReader(body))
		if err != nil {
			b.Fatal(err)
		}
		defer resp.Body.Close()
		if _, err := io.Copy(io.Discard, resp.Body); err != nil || resp.StatusCode != http.StatusOK {
			b.Fatal(resp.Status, err)
		}
	}
	export()
	for b.Loop() {
		export()
	}
}
