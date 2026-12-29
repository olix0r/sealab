package linker

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/service"
)

// silent is a service that never answers. It says when it has a request, and
// when it sees the request end.
type silent struct{ arrived, closed chan struct{} }

func newSilent() *silent {
	return &silent{arrived: make(chan struct{}, 4), closed: make(chan struct{}, 4)}
}

// ServeHTTP reads the body and then waits for the caller to close. A body
// that is cut ends the request too.
// It answers GET, which is the fetch of a description, at once.
func (h *silent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		io.WriteString(w, description(serviceA))
		return
	}
	buf := make([]byte, 1)
	n, err := r.Body.Read(buf)
	h.arrived <- struct{}{}
	if n > 0 || err == nil {
		_, err = io.Copy(io.Discard, r.Body)
	}
	if err == nil || err == io.EOF {
		<-r.Context().Done()
	}
	h.closed <- struct{}{}
}

func await(t *testing.T, c <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(10 * time.Second):
		t.Fatal("no " + what)
	}
}

// callRig is a Linker with the one service serviceA on its host, the
// telemetry service beside it, and the socket of a task that holds serviceA.
type callRig struct {
	l      *Linker
	log    *syncBuffer
	spans  chan sent
	socket string
}

func newCallRig(t *testing.T, h http.Handler) *callRig {
	t.Helper()
	g := &callRig{log: &syncBuffer{}, spans: make(chan sent, 16)}
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.Log = slog.New(slog.NewJSONHandler(g.log, nil))
		c.Services = hostOf(map[string]http.Handler{serviceA: h, host.TelemetryWriteName: telemetryStandIn(g.spans, http.StatusOK)})
	})
	g.l = l
	g.socket = socketOf(dir, startTask(t, rootCaller(l), `["/`+serviceA+`"]`))
	return g
}

// lineOf waits for the line "call" of the call of endpoint.
func lineOf(t *testing.T, log fmt.Stringer, endpoint string) map[string]any {
	t.Helper()
	var line map[string]any
	defer func() {
		if t.Failed() {
			t.Log(log.String())
		}
	}()
	waitFor(t, func() bool {
		for raw := range strings.SplitSeq(log.String(), "\n") {
			var m map[string]any
			if json.Unmarshal([]byte(raw), &m) == nil && m["msg"] == "call" && m["endpoint"] == endpoint {
				line = m
			}
		}
		return line != nil
	})
	return line
}

// callSpanNamed waits for the span of the call of endpoint.
func callSpanNamed(t *testing.T, spans <-chan sent, endpoint string) map[string]any {
	t.Helper()
	for {
		for _, sp := range next(t, spans).spans {
			if name, _ := sp["name"].(string); strings.HasSuffix(name, "/"+endpoint) {
				return sp
			}
		}
	}
}

// wantLeft checks the line and the span of a call whose caller left before an
// answer began.
func wantLeft(t *testing.T, log fmt.Stringer, spans <-chan sent, endpoint string) {
	t.Helper()
	line := lineOf(t, log, endpoint)
	if line["status"] != float64(0) || line["aborted"] != true || line["error"] != "the client went away" || line["bytes_down"] != float64(0) {
		t.Errorf("the line is %v, want status 0, aborted, the error and no bytes down", line)
	}
	if spans == nil {
		return
	}
	sp := callSpanNamed(t, spans, endpoint)
	if attr(sp, "error") != "the client went away" || attr(sp, "http.response.status_code") != "" {
		t.Errorf("the span is %v, want the error and no status code", sp)
	}
	if _, has := sp["status"]; has {
		t.Errorf("the span is of a failed call: %v", sp)
	}
}

// wantUnavailable checks the records of a call that stays the service's
// failure.
func wantUnavailable(t *testing.T, log fmt.Stringer, spans <-chan sent, endpoint string) {
	t.Helper()
	line := lineOf(t, log, endpoint)
	if _, has := line["error"]; has || line["status"] != float64(503) || line["aborted"] == true {
		t.Errorf("the line is %v, want status 503 alone", line)
	}
	if spans == nil {
		return
	}
	sp := callSpanNamed(t, spans, endpoint)
	status, _ := sp["status"].(map[string]any)
	if attr(sp, "error") != "" || attr(sp, "http.response.status_code") != "503" || status["code"] != float64(2) {
		t.Errorf("the span is %v, want a failed call with 503", sp)
	}
}

// sendRaw dials socket and writes raw.
func sendRaw(t *testing.T, socket, raw string) *net.UnixConn {
	t.Helper()
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(conn, raw); err != nil {
		t.Fatal(err)
	}
	return conn.(*net.UnixConn)
}

func rawPost(path, body string, length int) string {
	return "POST " + path + " HTTP/1.1\r\nHost: sealab\r\nContent-Length: " + jsonOf(length) + "\r\n\r\n" + body
}

// leaveH2 sends a call on HTTP/2 and resets it when left says so.
func leaveH2(t *testing.T, socket, path string, body io.Reader, left func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://sealab"+path, body)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	client := clientH2(socket)
	t.Cleanup(client.CloseIdleConnections)
	go func() {
		defer close(done)
		if resp, err := client.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	left()
	cancel()
	await(t, done, "end of the call")
}

func TestACallerThatLeavesBeforeTheAnswerIsNoFailedCall(t *testing.T) {
	for _, proto := range []string{"HTTP/1.1", "HTTP/2"} {
		t.Run(strings.ReplaceAll(proto, "/", " "), func(t *testing.T) {
			h := newSilent()
			g := newCallRig(t, Upstream(serveUnix(t, h)))
			path := "/" + serviceA + "/Echo"
			if proto == "HTTP/2" {
				leaveH2(t, g.socket, path, strings.NewReader(`{}`), func() { await(t, h.arrived, "request") })
			} else {
				conn := sendRaw(t, g.socket, rawPost(path, `{}`, 2))
				await(t, h.arrived, "request")
				conn.Close()
			}
			await(t, h.closed, "close at the service")
			wantLeft(t, g.log, g.spans, "Echo")
		})
	}
}

func TestACallerThatLeavesACallOfATaskIsNoFailedCall(t *testing.T) {
	for _, proto := range []string{"HTTP/1.1", "HTTP/2"} {
		t.Run(strings.ReplaceAll(proto, "/", " "), func(t *testing.T) {
			f := newServeFixture(t)
			root := rootCaller(f.l)
			f.daemonLive(t, f.daemon)
			task := spawnIn(t, root, servingBody("a", "foo"))
			caller := socketOf(f.dir, spawnIn(t, root, `{"realm":"a","image":"img"}`))
			h := newSilent()
			f.listen(t, task, "foo", h)
			if proto == "HTTP/2" {
				leaveH2(t, caller, "/foo/Echo", strings.NewReader(`{}`), func() { await(t, h.arrived, "request") })
			} else {
				conn := sendRaw(t, caller, rawPost("/foo/Echo", `{}`, 2))
				await(t, h.arrived, "request")
				conn.Close()
			}
			await(t, h.closed, "close at the server")
			wantLeft(t, f.log, f.telemetry, "Echo")
		})
	}
}

func TestACallerThatLeavesWhileItsBodyGoesOutIsNoFailedCall(t *testing.T) {
	for _, proto := range []string{"HTTP/1.1", "HTTP/2"} {
		t.Run(strings.ReplaceAll(proto, "/", " "), func(t *testing.T) {
			h := newSilent()
			g := newCallRig(t, Upstream(serveUnix(t, h)))
			path := "/" + serviceA + "/Echo"
			if proto == "HTTP/2" {
				pr, pw := io.Pipe()
				defer pw.Close()
				go io.WriteString(pw, "a")
				leaveH2(t, g.socket, path, pr, func() { await(t, h.arrived, "part of the body") })
			} else {
				conn := sendRaw(t, g.socket, rawPost(path, "a", 100))
				await(t, h.arrived, "part of the body")
				conn.Close()
			}
			await(t, h.closed, "close at the service")
			wantLeft(t, g.log, g.spans, "Echo")
		})
	}
}

func TestACallerThatLeavesWhileTheLinkerDialsIsNoFailedCall(t *testing.T) {
	for _, proto := range []string{"HTTP/1.1", "HTTP/2"} {
		t.Run(strings.ReplaceAll(proto, "/", " "), func(t *testing.T) {
			socket := serveUnix(t, newSilent())
			dialing, hold := make(chan struct{}, 1), &atomic.Bool{}
			g := newCallRig(t, UpstreamDial(func(ctx context.Context) (net.Conn, error) {
				if hold.Load() {
					dialing <- struct{}{}
					<-ctx.Done()
				}
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			}))
			hold.Store(true)
			path := "/" + serviceA + "/Echo"
			if proto == "HTTP/2" {
				leaveH2(t, g.socket, path, nil, func() { await(t, dialing, "dial") })
			} else {
				// A server of HTTP/1.1 sees the close of a caller only
				// when the body has ended.
				conn := sendRaw(t, g.socket, rawPost(path, "", 0))
				await(t, dialing, "dial")
				conn.Close()
			}
			wantLeft(t, g.log, g.spans, "Echo")
		})
	}
}

// A dial that fails for a fact of the service says so, though the caller left
// while it ran.
func TestAServiceThatCannotBeDialedStaysUnavailableThoughTheCallerLeft(t *testing.T) {
	dialing, hold := make(chan struct{}, 1), &atomic.Bool{}
	socket := serveUnix(t, newSilent())
	absent := filepath.Join(shortDir(t), "absent.sock")
	g := newCallRig(t, UpstreamDial(func(ctx context.Context) (net.Conn, error) {
		if !hold.Load() {
			return net.Dial("unix", socket)
		}
		dialing <- struct{}{}
		<-ctx.Done()
		return net.Dial("unix", absent)
	}))
	hold.Store(true)
	conn := sendRaw(t, g.socket, rawPost("/"+serviceA+"/Echo", "", 0))
	await(t, dialing, "dial")
	conn.Close()
	wantUnavailable(t, g.log, g.spans, "Echo")
}

func TestAServiceThatGivesNoAnswerToAWaitingCallerStaysUnavailable(t *testing.T) {
	hijack := func(say string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				io.WriteString(w, description(serviceA))
				return
			}
			io.Copy(io.Discard, r.Body)
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				panic(err)
			}
			io.WriteString(conn, say)
			conn.Close()
		})
	}
	for name, h := range map[string]func(*testing.T) http.Handler{
		"it cannot be dialed": func(t *testing.T) http.Handler {
			return Upstream(filepath.Join(shortDir(t), "absent.sock"))
		},
		"it closes without an answer": func(t *testing.T) http.Handler { return Upstream(serveUnix(t, hijack(""))) },
		"it answers no HTTP":          func(t *testing.T) http.Handler { return Upstream(serveUnix(t, hijack("nonsense\r\n\r\n"))) },
	} {
		t.Run(name, func(t *testing.T) {
			g := newCallRig(t, h(t))
			a := mustCall(t, socketCaller(g.socket), "POST", "/"+serviceA+"/Echo", `{}`)
			wantCodeOf(t, a, http.StatusServiceUnavailable, "unavailable")
			wantUnavailable(t, g.log, g.spans, "Echo")
		})
	}
}

// A bound of the Linker's own that ends a call is no caller that left: the
// caller waits, and the service is silent.
func TestACallThatAStillnessBoundEndsStaysUnavailable(t *testing.T) {
	const still = 300 * time.Millisecond
	t.Run("the connection", func(t *testing.T) {
		h := newSilent()
		socket, log := streamRealm(t, h, 8, still)
		sendRaw(t, socket, rawPost("/"+readService+"/List", `{}`, 2))
		await(t, h.closed, "close at the service")
		wantUnavailable(t, log, nil, "List")
	})
	t.Run("the call of HTTP 2", func(t *testing.T) {
		h := newSilent()
		socket, log := streamRealm(t, h, 8, still)
		c := dialH2(t, socket, true)
		c.waitSettings(t)
		id, err := c.open(h2req("POST", "/"+readService+"/List"), true)
		if err != nil {
			t.Fatal(err)
		}
		// The pings move the connection, so that the call alone is still.
		tick := time.NewTicker(still / 10)
		defer tick.Stop()
		for closed := false; !closed; {
			select {
			case <-tick.C:
				if err := c.ping(); err != nil {
					t.Fatal(err)
				}
			case <-h.closed:
				closed = true
			}
		}
		c.wait(id, 5*time.Second)
		wantUnavailable(t, log, nil, "List")
	})
}

func TestACallThatAStopCutsIsNoCallerThatLeft(t *testing.T) {
	h := newSilent()
	log := &lockedBuffer{}
	spans := make(chan sent, 16)
	l := hostServing(t, h.ServeHTTP, logTo(log), func(c *Config) {
		c.Services.(*fakeHost).put(host.TelemetryWriteName, telemetryStandIn(spans, http.StatusOK))
	})
	c, stop := stoppable(t, l)
	go func() {
		if resp, err := c.Post("http://sealab/"+serviceA+"/Echo", "application/json", strings.NewReader(`{}`)); err == nil {
			resp.Body.Close()
		}
	}()
	await(t, h.arrived, "request")
	if err := stop(); err != nil {
		t.Errorf("ServeUnix: %v", err)
	}
	wantLine(t, log, "Echo", http.StatusServiceUnavailable, false)
	for _, line := range logLines(t, log, "call") {
		if _, has := line["error"]; has {
			t.Errorf("the line has an error: %v", line)
		}
	}
	sp := callSpanNamed(t, spans, "Echo")
	if attr(sp, "error") != "" || attr(sp, "http.response.status_code") != "503" {
		t.Errorf("the span is %v, want 503 and no error", sp)
	}
}

// Linker.Close closes the server of a task's socket, which ends the context
// of a call as a caller that leaves does. The caller of these calls waits.
func TestACallOfATaskThatAStopCutsIsNoCallerThatLeft(t *testing.T) {
	// cut sends a call on the socket, stops l when h has the request, and
	// wants no answer.
	cut := func(t *testing.T, l *Linker, h *silent, socket, path, body string) {
		t.Helper()
		conn := sendRaw(t, socket, rawPost(path, body, len(body)))
		await(t, h.arrived, "request")
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
		if resp, err := http.ReadResponse(bufio.NewReader(conn), nil); err == nil {
			t.Errorf("the caller has the answer %d, want none", resp.StatusCode)
		}
		await(t, h.closed, "close at the service")
	}
	t.Run("a service of the host", func(t *testing.T) {
		h := newSilent()
		g := newCallRig(t, Upstream(serveUnix(t, h)))
		cut(t, g.l, h, g.socket, "/"+serviceA+"/Echo", `{}`)
		// The span can be lost here: Close ends the export of spans and
		// does not wait for the call.
		wantUnavailable(t, g.log, nil, "Echo")
	})
	t.Run("Output", func(t *testing.T) {
		h := newSilent()
		log := &syncBuffer{}
		read := serveUnix(t, h)
		l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) {
			c.Read = Upstream(read)
			c.Log = slog.New(slog.NewJSONHandler(log, nil))
		})
		socket := socketOf(dir, startTask(t, rootCaller(l), `["`+taskSvc+`","`+realmSvc+`"]`))
		below := socketCaller(socket)
		newWordsBelow(t, below, `{"name":"sub"}`, "img")
		spawnIn(t, below, `{"realm":"sub","image":"img","label":"o"}`)
		cut(t, l, h, socket, taskSvc+"/Output", `{"realm":"sub","task":"o"}`)
		wantUnavailable(t, log, nil, "Output")
	})
}

func TestACallerThatLeavesAfterTheAnswerBeganKeepsItsStatus(t *testing.T) {
	g := newCallRig(t, Upstream(serveUnix(t, http.HandlerFunc(endless))))
	conn := sendRaw(t, g.socket, rawPost("/"+serviceA+"/Echo", `{}`, 2))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	line := lineOf(t, g.log, "Echo")
	if _, has := line["error"]; has || line["status"] != float64(200) || line["aborted"] != true {
		t.Errorf("the line is %v, want status 200, aborted and no error", line)
	}
	sp := callSpanNamed(t, g.spans, "Echo")
	status, _ := sp["status"].(map[string]any)
	if attr(sp, "error") != "" || attr(sp, "http.response.status_code") != "200" || status["code"] != float64(2) {
		t.Errorf("the span is %v, want a cut call with 200", sp)
	}
}

// A caller that closes its sending half still reads, and gets the answer that
// a relay with no answer of the service gives.
func TestACallerThatClosesItsSendingHalfGetsTheSameAnswer(t *testing.T) {
	h := newSilent()
	g := newCallRig(t, Upstream(serveUnix(t, h)))
	conn := sendRaw(t, g.socket, rawPost("/"+serviceA+"/Echo", `{}`, 2))
	await(t, h.arrived, "request")
	if err := conn.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	if want := `{"code":"unavailable","message":"the service cannot be reached"}` + "\n"; resp.StatusCode != http.StatusServiceUnavailable || string(body) != want {
		t.Errorf("the answer is %d %q, want 503 %q", resp.StatusCode, body, want)
	}
	wantLeft(t, g.log, g.spans, "Echo")
}

// A call of Output is relayed from the Runner, through the writer of an
// endpoint of the Linker's own.
func TestACallerThatLeavesACallOfOutputIsNoFailedCall(t *testing.T) {
	h := newSilent()
	log := &syncBuffer{}
	read := serveUnix(t, h)
	l, _ := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.Read = Upstream(read)
		c.Log = slog.New(slog.NewJSONHandler(log, nil))
	})
	spawnAbove(t, l)
	client, _ := stoppable(t, l)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://sealab"+taskSvc+"/Output", strings.NewReader(`{"realm":"above","task":"o"}`))
	req.Header.Set(service.ScopeHeader, "/")
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resp, err := client.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	await(t, h.arrived, "request")
	cancel()
	await(t, done, "end of the call")
	await(t, h.closed, "close at the Runner")
	wantLeft(t, log, nil, "Output")
}

// A stop does not cut an Output with no follow: the server closes its
// connection when the grace of the stop ends, which ends the context as a
// caller that leaves does.
func TestAnOutputThatEndsInAStopIsNoCallerThatLeft(t *testing.T) {
	stopping := make(chan struct{})
	rec := &statusRecorder{}
	close(stopping)
	leftWriter{rec: rec, stopping: stopping}.CallerLeft()
	if rec.left {
		t.Error("in a stop, the record says that the caller left")
	}
	leftWriter{rec: rec}.CallerLeft()
	if !rec.left {
		t.Error("with no stop, the record does not say that the caller left")
	}
}

// lingering is a connection to a service that stays open for reads after the
// Linker closes it, so that an answer that the service gives to a cut body
// comes before the close of the connection.
type lingering struct{ *net.UnixConn }

func (lingering) Close() error { return nil }

// A service can answer a body that the Linker cut because the caller left. That
// answer begins after the caller left, so it is not the answer of the call.
func TestAnAnswerToABodyThatTheCallerCutIsNoAnswerOfTheCall(t *testing.T) {
	for _, proto := range []string{"HTTP/1.1", "HTTP/2"} {
		t.Run(strings.ReplaceAll(proto, "/", " "), func(t *testing.T) {
			h := newSilent()
			socket := serveUnix(t, h)
			g := newCallRig(t, UpstreamDial(func(ctx context.Context) (net.Conn, error) {
				conn, err := net.Dial("unix", socket)
				if err != nil {
					return nil, err
				}
				t.Cleanup(func() { conn.Close() })
				return lingering{conn.(*net.UnixConn)}, nil
			}))
			path := "/" + serviceA + "/Echo"
			if proto == "HTTP/2" {
				pr, pw := io.Pipe()
				defer pw.Close()
				go io.WriteString(pw, "a")
				leaveH2(t, g.socket, path, pr, func() { await(t, h.arrived, "part of the body") })
			} else {
				conn := sendRaw(t, g.socket, rawPost(path, "a", 100))
				await(t, h.arrived, "part of the body")
				conn.Close()
			}
			await(t, h.closed, "close at the service")
			wantLeft(t, g.log, g.spans, "Echo")
		})
	}
}
