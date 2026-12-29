package linker

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/telemetry"
	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// statedFacts is the list that the services below state, with its keys in no
// sorted order.
const statedFacts = "gen_ai.usage.output_tokens=42,gen_ai.response.model=m-1.5,gen_ai.usage.input_tokens=7"

// statesList answers with a body and states statedFacts, beside a trailer of
// another name.
var statesList = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	io.Copy(io.Discard, r.Body)
	w.Header().Set("Trailer", "X-Other")
	w.Header().Set("X-Head", "head")
	w.WriteHeader(http.StatusAccepted)
	io.WriteString(w, `{"ok":true}`)
	w.Header().Set("X-Other", "other")
	w.Header().Set(http.TrailerPrefix+service.FactsTrailer, statedFacts)
})

// factsSocket is one way to call the Linker: the socket of a task or of the
// host, with HTTP/1.1 or HTTP/2.
type factsSocket struct {
	name   string
	socket string
	client *http.Client
}

// factsWays serves handler as the service of the host serviceA, and returns
// each way to call it and the channel of the spans.
func factsWays(t *testing.T, handler http.Handler) ([]factsSocket, chan sent) {
	t.Helper()
	got := make(chan sent, 64)
	socket := serveUnix(t, handler)
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.Services.(*fakeHost).put(host.TelemetryWriteName, telemetryStandIn(got, http.StatusOK))
		c.Services.(*fakeHost).put(serviceA, Upstream(socket))
	})
	task := socketOf(dir, startTask(t, rootCaller(l), `["/`+serviceA+`"]`))
	root := filepath.Join(shortDir(t), "root.sock")
	ln, err := net.Listen("unix", root)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(l.Root(), nil)
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return []factsSocket{
		{"a task, HTTP/1.1", task, unixClient(task)},
		{"a task, HTTP/2", task, clientH2(task)},
		{"the host, HTTP/1.1", root, unixClient(root)},
		{"the host, HTTP/2", root, clientH2(root)},
	}, got
}

// callSpanOf returns the next span of a call of the endpoint Echo.
func callSpanOf(t *testing.T, got chan sent) map[string]any {
	t.Helper()
	return spanNamed(t, got, serviceA, "Echo")
}

// spanNamed returns the next span of a call of service at endpoint.
func spanNamed(t *testing.T, got <-chan sent, service, endpoint string) map[string]any {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case s := <-got:
			for _, sp := range s.spans {
				if attrValue(sp, "sealab.service")["stringValue"] == service && attrValue(sp, "sealab.endpoint")["stringValue"] == endpoint {
					return sp
				}
			}
		case <-deadline:
			t.Fatalf("no span of the call of %s/%s", service, endpoint)
		}
	}
}

// wantPassed checks the trailer of an answer that was read to its end: the
// one trailer Sealab-Facts with the value want, or none for an empty want.
func wantPassed(t *testing.T, what string, resp *http.Response, want string) {
	t.Helper()
	switch {
	case want == "" && len(resp.Trailer) != 0:
		t.Errorf("%s: the caller gets the trailer %v, want none", what, resp.Trailer)
	case want != "" && (len(resp.Trailer) != 1 || !slices.Equal(resp.Trailer[service.FactsTrailer], []string{want})):
		t.Errorf("%s: the caller gets the trailer %v, want %s=%s alone", what, resp.Trailer, service.FactsTrailer, want)
	}
}

// What passes: the caller gets the facts that the span holds, in their order,
// in one trailer that no header announces, and no other trailer. The status,
// the headers and the body are those of the service.
func TestTheCallerGetsTheFactsThatTheSpanHolds(t *testing.T) {
	ways, got := factsWays(t, statesList)
	for _, w := range ways {
		resp, err := w.client.Post("http://sealab/"+serviceA+"/Echo", "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.Trailer) != 0 || resp.Header.Get("Trailer") != "" {
			t.Errorf("%s: a header announces the trailer: %v %v", w.name, resp.Trailer, resp.Header)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || string(body) != `{"ok":true}` || resp.StatusCode != http.StatusAccepted || resp.Header.Get("X-Head") != "head" {
			t.Errorf("%s: the answer is %d %v %q, %v", w.name, resp.StatusCode, resp.Header, body, err)
		}
		wantPassed(t, w.name, resp, statedFacts)
		if sp := callSpanOf(t, got); attrValue(sp, "gen_ai.usage.output_tokens")["intValue"] != "42" {
			t.Errorf("%s: the span lacks the facts: %v", w.name, sp)
		}
	}
}

// What does not pass: a list that breaks a rule, and the trailer of a request.
func TestABrokenListAndATrailerOfARequestPassNowhere(t *testing.T) {
	seen := make(chan http.Header, 16)
	ways, got := factsWays(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		seen <- r.Trailer.Clone()
		io.WriteString(w, "{}")
		// The flush makes the answer go in chunks, which can end with a trailer.
		w.(http.Flusher).Flush()
		if r.URL.Query().Has("broken") {
			w.Header()[http.TrailerPrefix+service.FactsTrailer] = []string{statedFacts, "a=b"}
		}
	}))
	for _, w := range ways {
		for _, broken := range []bool{true, false} {
			url := "http://sealab/" + serviceA + "/Echo"
			if broken {
				url += "?broken"
			}
			// A body of unknown length goes in chunks, which can end with a
			// trailer.
			req, err := http.NewRequest("POST", url, struct{ io.Reader }{strings.NewReader("{}")})
			if err != nil {
				t.Fatal(err)
			}
			req.Trailer = http.Header{service.FactsTrailer: {statedFacts}, "X-Other": {"other"}}
			resp, err := w.client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			wantPassed(t, w.name, resp, "")
			if h := <-seen; len(h) != 0 {
				t.Errorf("%s: the service gets the trailer %v", w.name, h)
			}
			sp := callSpanOf(t, got)
			if dropped := attrValue(sp, "sealab.facts_dropped") != nil; dropped != broken || attrValue(sp, "gen_ai.usage.output_tokens") != nil {
				t.Errorf("%s, broken %v: the span is %v", w.name, broken, sp)
			}
		}
	}
}

// When: only an answer that was relayed to its end has the trailer. A call that
// is cut has none, and stays cut.
func TestACutAnswerHasNoTrailerAndStaysCut(t *testing.T) {
	ways, got := factsWays(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "part")
		w.Header().Set(http.TrailerPrefix+service.FactsTrailer, statedFacts)
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}))
	for _, w := range ways {
		resp, err := w.client.Post("http://sealab/"+serviceA+"/Echo", "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.ReadAll(resp.Body)
		resp.Body.Close()
		if err == nil {
			t.Errorf("%s: the cut answer ends whole", w.name)
		}
		wantPassed(t, w.name, resp, "")
		if sp := callSpanOf(t, got); attrValue(sp, "gen_ai.usage.output_tokens") != nil {
			t.Errorf("%s: the span of a cut call has facts: %v", w.name, sp)
		}
	}
}

// An answer with a Content-Length, one with no body and a caller on HTTP/1.0
// get no trailer, and nothing else of the answer changes.
func TestAnAnswerThatCanCarryNoTrailerGetsNone(t *testing.T) {
	ways, _ := factsWays(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.RawQuery {
		case "length":
			w.Header().Set("Content-Length", "2")
			io.WriteString(w, "{}")
		case "204":
			w.Header().Set("Trailer", service.FactsTrailer)
			w.WriteHeader(http.StatusNoContent)
		default:
			statesList(w, r)
		}
	}))
	for _, w := range ways {
		for query, want := range map[string]string{"length": "{}", "204": ""} {
			resp, err := w.client.Post("http://sealab/"+serviceA+"/Echo?"+query, "application/json", strings.NewReader("{}"))
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil || string(body) != want {
				t.Errorf("%s, %s: the answer is %q, %v", w.name, query, body, err)
			}
			wantPassed(t, w.name+", "+query, resp, "")
		}
		if !strings.Contains(w.name, "HTTP/1.1") {
			continue
		}
		conn, err := net.Dial("unix", w.socket)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(conn, "POST /"+serviceA+"/Echo HTTP/1.0\r\nContent-Length: 2\r\n\r\n{}"); err != nil {
			t.Fatal(err)
		}
		all, err := io.ReadAll(conn)
		conn.Close()
		if err != nil || !bytes.HasSuffix(all, []byte("\r\n\r\n{\"ok\":true}")) || bytes.Contains(all, []byte("Sealab-Facts")) || bytes.Contains(all, []byte("chunked")) {
			t.Errorf("%s: a caller on HTTP/1.0 gets %q, %v", w.name, all, err)
		}
	}
}

// The answer arrives in the order of the service: the first part is at the
// caller while the service still holds the rest.
func TestAnAnswerWithFactsArrivesAsTheServiceSendsIt(t *testing.T) {
	more := make(chan struct{})
	ways, _ := factsWays(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "first")
		w.(http.Flusher).Flush()
		select {
		case <-more:
		case <-r.Context().Done():
			return
		}
		io.WriteString(w, "last")
		w.Header().Set(http.TrailerPrefix+service.FactsTrailer, statedFacts)
	}))
	for _, w := range ways {
		resp, err := w.client.Post("http://sealab/"+serviceA+"/Echo", "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		first := make([]byte, 5)
		if _, err := io.ReadFull(resp.Body, first); err != nil || string(first) != "first" {
			t.Fatalf("%s: the first part is %q, %v", w.name, first, err)
		}
		more <- struct{}{}
		rest, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || string(rest) != "last" {
			t.Fatalf("%s: the rest is %q, %v", w.name, rest, err)
		}
		wantPassed(t, w.name, resp, statedFacts)
	}
}

// The caller gets the facts of a call that has no span, as on a host with no
// telemetry service: of a service of the host and of a server.
func TestALinkerThatMakesNoSpanStillGivesTheCallerTheFacts(t *testing.T) {
	socket := serveUnix(t, statesList)
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.Services.(*fakeHost).put(serviceA, Upstream(socket))
	})
	sock := socketOf(dir, startTask(t, rootCaller(l), `["/`+serviceA+`"]`))
	call := func(what, sock, name, want string) {
		t.Helper()
		resp, err := unixClient(sock).Post("http://sealab/"+name+"/Call", "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		wantPassed(t, what, resp, want)
	}
	call("a service of the host", sock, serviceA, statedFacts)
	if n := len(l.spans.queue); n != 0 || l.spans.dropped.Load() != 0 {
		t.Errorf("with no telemetry service, %d spans wait and %d are dropped, want none made", n, l.spans.dropped.Load())
	}

	f := newServeFixture(t)
	_, inB, _ := f.wired(t)
	f.l.spans.host.(*fakeHost).put(host.TelemetryWriteName, nil)
	f.bind(t, f.daemon, "inbox", answersOK)
	call("a server", socketOf(f.dir, inB), "inbox", "gen_ai.usage.output_tokens=42")
}

// copyBytes listens at from and copies the bytes of each connection to and from
// a connection to the socket at to, as sealab-bridge does between two hosts.
func copyBytes(t *testing.T, from, to string) {
	t.Helper()
	ln, err := net.Listen("unix", from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(from, 0o666); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			a, err := ln.Accept()
			if err != nil {
				return
			}
			b, err := net.Dial("unix", to)
			if err != nil {
				a.Close()
				continue
			}
			half := func(dst, src net.Conn, done chan<- struct{}) {
				io.Copy(dst, src)
				dst.(*net.UnixConn).CloseWrite()
				done <- struct{}{}
			}
			done := make(chan struct{}, 2)
			go half(a, b, done)
			go half(b, a, done)
			go func() {
				<-done
				<-done
				a.Close()
				b.Close()
			}()
		}
	}()
}

// bridgeProgram is the variable that names the program sealab-bridge.
const bridgeProgram = "SEALAB_TEST_BRIDGE"

// carry joins the socket at from to the socket at to. It copies the bytes
// itself, or runs two bridges over the loopback when bridgeProgram names the
// program.
func carry(t *testing.T, from, to string) {
	t.Helper()
	bin := os.Getenv(bridgeProgram)
	if bin == "" {
		copyBytes(t, from, to)
		return
	}
	dir := shortDir(t)
	key := func(name string) (file, public string) {
		file = filepath.Join(dir, name)
		out, err := exec.Command(bin, "key", "--key", file).Output()
		if err != nil {
			t.Fatalf("the key of a bridge: %v", err)
		}
		return file, strings.TrimSpace(string(out))
	}
	lenderKey, lender := key("lender")
	borrowerKey, borrower := key("borrower")
	free, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := free.LocalAddr().(*net.UDPAddr).Port
	free.Close()
	up := make(chan struct{})
	start := func(linked chan<- struct{}, args ...string) {
		cmd := exec.Command(bin, args...)
		log, err := cmd.StderrPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		read := make(chan struct{})
		go func() {
			defer close(read)
			for lines := bufio.NewScanner(log); lines.Scan(); {
				if linked != nil && strings.Contains(lines.Text(), "link up") {
					close(linked)
					linked = nil
				}
			}
		}()
		t.Cleanup(func() {
			cmd.Process.Kill()
			<-read
			cmd.Wait()
		})
	}
	start(nil, "--key", lenderKey, "--peer", borrower, "--connect", to, "--addr", "127.0.0.1", "--port", strconv.Itoa(port))
	start(up, "--key", borrowerKey, "--peer", lender, "--listen", from, "--addr", "127.0.0.1", "--peer-addr", "127.0.0.1:"+strconv.Itoa(port))
	select {
	case <-up:
	case <-time.After(30 * time.Second):
		t.Fatal("no link between the bridges")
	}
}

// counting is the telemetry service of one host: the service itself, which
// gives each export of spans to spans too.
type counting struct {
	intake http.Handler
	read   http.Handler
	spans  chan sent
}

func newCounting(t *testing.T) *counting {
	t.Helper()
	svc, err := telemetry.New(telemetry.Config{Name: host.TelemetryWriteName, ReadName: host.TelemetryReadName, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })
	c := &counting{read: service.Handler(svc.ReadServices()...), spans: make(chan sent, 64)}
	keep, record := service.Handler(svc.Services()...), telemetryStandIn(c.spans, http.StatusOK)
	c.intake = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		again := r.Clone(r.Context())
		r.Body, again.Body = io.NopCloser(bytes.NewReader(body)), io.NopCloser(bytes.NewReader(body))
		keep.ServeHTTP(w, r)
		record.ServeHTTP(discardWriter{http.Header{}}, again)
	})
	return c
}

type discardWriter struct{ header http.Header }

func (d discardWriter) Header() http.Header         { return d.header }
func (d discardWriter) Write(p []byte) (int, error) { return len(p), nil }
func (d discardWriter) WriteHeader(int)             {}

// wantOneRow checks that Usage of the whole host gives one row, of one call
// with the tokens of statedFacts.
func (c *counting) wantOneRow(t *testing.T, what string) {
	t.Helper()
	w := servicetest.Serve(c.read, "/", "POST", "/"+host.TelemetryReadName+"/Usage", "{}")
	var out telemetry.UsageOutput
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusOK {
		t.Fatalf("%s: Usage answers %d %s", what, w.Code, w.Body)
	}
	if len(out.Rows) != 1 || out.Rows[0].Calls != 1 || out.Rows[0].InputTokens != 7 || out.Rows[0].OutputTokens != 42 || out.Rows[0].Model != "m-1.5" {
		t.Errorf("%s: Usage gives %+v, want one row of one call with 7 and 42 tokens of m-1.5", what, out.Rows)
	}
}

// bridged is a borrowing host and a lending host with a bridge between them.
// The daemon srv of the borrower serves apple, and the lender's realm us holds
// its service cider as apple/cider.
type bridged struct {
	borrower *serveFixture
	caller   caller
	// lender and telemetry are the two telemetry services.
	lender, telemetry *counting
}

// newBridged joins the two hosts. join makes the socket of the served name from
// the socket of the lender's task.
func newBridged(t *testing.T, join func(t *testing.T, from, to string)) *bridged {
	t.Helper()
	b := &bridged{lender: newCounting(t), telemetry: newCounting(t)}
	svc := serveUnix(t, statesList)
	lender, dir := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.Services.(*fakeHost).put(host.TelemetryWriteName, b.lender.intake)
		c.Services.(*fakeHost).put("cider", Upstream(svc))
	})
	root := rootCaller(lender)
	newNamed(t, root, `{"name":"us","bind":{"/apple/cider":"/cider"}}`)
	peer := socketOf(dir, spawnIn(t, root, `{"realm":"us","image":"img"}`))

	f := newServeFixture(t)
	f.intake = b.telemetry.intake
	f.restart(t, map[string]map[string]any{f.daemon: {"serve": []string{"apple"}}})
	join(t, filepath.Join(f.serveDir(t, f.daemon), "apple.sock"), peer)
	b.borrower = f
	b.caller = f.taskOf(t, "a/b")
	return b
}

// call calls the lender's service from the borrower, and returns the span of
// the call at each host.
func (b *bridged) call(t *testing.T) (borrower, lender map[string]any) {
	t.Helper()
	if a := mustCall(t, b.caller, "POST", "/apple/cider/Press", `{}`); a.status != http.StatusAccepted || string(a.body) != `{"ok":true}` {
		t.Fatalf("the call over the bridge answers %d %s", a.status, a.body)
	}
	return spanNamed(t, b.telemetry.spans, "apple", "cider"), spanNamed(t, b.lender.spans, "apple/cider", "Press")
}

// One call over a bridge is one span at each host, with the facts on it once:
// Usage of each host gives one row with the same tokens.
func TestTheFactsOfACallCrossABridge(t *testing.T) {
	b := newBridged(t, carry)
	borrower, lender := b.call(t)
	for what, sp := range map[string]map[string]any{"the borrower": borrower, "the lender": lender} {
		if attrValue(sp, "gen_ai.usage.output_tokens")["intValue"] != "42" {
			t.Errorf("%s: the span lacks the facts: %v", what, sp)
		}
	}
	b.telemetry.wantOneRow(t, "the borrower")
	b.lender.wantOneRow(t, "the lender")
}

// An old Linker passes no trailer to the bridge: the call works, and only the
// facts of the borrower are missing.
func TestAnOldLinkerThatDropsTheTrailerLosesTheFactsAlone(t *testing.T) {
	b := newBridged(t, func(t *testing.T, from, to string) {
		// Upstream gives no trailer to a writer that takes none.
		serveAt(t, from, Upstream(to))
		if err := os.Chmod(from, 0o666); err != nil {
			t.Fatal(err)
		}
	})
	borrower, lender := b.call(t)
	wantFacts(t, "the borrower", borrower, false)
	if attrValue(lender, "gen_ai.usage.output_tokens") == nil {
		t.Errorf("the lender's span lacks the facts: %v", lender)
	}
}

// A server that calls a service and answers by itself passes no facts on: the tokens count once, on the span of the call that it made.
func TestAServerThatAnswersByItselfCountsTheTokensOnce(t *testing.T) {
	c := newCounting(t)
	svc := serveUnix(t, statesList)
	f := newServeFixture(t)
	f.intake = c.intake
	f.svc = Upstream(svc)
	f.restart(t, map[string]map[string]any{f.daemon: {"serve": []string{"inbox"}}})
	// The server calls as a task of a, which holds serviceA.
	inner := f.taskOf(t, "a")
	f.bind(t, f.daemon, "inbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a, err := inner("POST", "/"+serviceA+"/Echo", `{}`)
		if err != nil || a.status != http.StatusAccepted {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Write(a.body)
	}))
	if a := mustCall(t, f.taskOf(t, "a/b"), "POST", "/inbox/Call", `{}`); a.status != http.StatusOK || string(a.body) != `{"ok":true}` {
		t.Fatalf("the call answers %d %s", a.status, a.body)
	}
	wantFacts(t, "the server's own answer", spanNamed(t, c.spans, "inbox", "Call"), false)
	c.wantOneRow(t, "a call of a server")
}

// The caller of a server gets its facts in the trailer, from a task's socket
// and the host's.
func TestTheCallerOfAServerGetsItsFacts(t *testing.T) {
	f := newServeFixture(t)
	_, inB, _ := f.wired(t)
	f.bind(t, f.daemon, "inbox", answersOK)
	root := rootCaller(f.l)
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/post":"./a/b/inbox"}}`)
	sock := filepath.Join(shortDir(t), "root.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(f.l.Root(), nil)
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	task := socketOf(f.dir, inB)
	for _, c := range []struct {
		what, name string
		client     *http.Client
	}{
		{"a task, HTTP/1.1", "inbox", unixClient(task)},
		{"a task, HTTP/2", "inbox", clientH2(task)},
		{"the host, HTTP/1.1", "post", unixClient(sock)},
		{"the host, HTTP/2", "post", clientH2(sock)},
	} {
		resp, err := c.client.Post("http://sealab/"+c.name+"/Call", "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || string(body) != `{"ok":true}` {
			t.Errorf("%s: the answer is %d %q, %v", c.what, resp.StatusCode, body, err)
		}
		wantPassed(t, c.what, resp, "gen_ai.usage.output_tokens=42")
	}
}

// The bind that a caller reaches a server by is the grant to count the facts
// of the server: the realm of the server holds nothing for it, and Usage sums
// them.
func TestUsageCountsTheFactsOfAServerThatTheCallerBinds(t *testing.T) {
	c := newCounting(t)
	f := newServeFixture(t)
	f.intake = c.intake
	f.restart(t, map[string]map[string]any{f.daemon: {"serve": []string{"inbox"}}})
	f.bind(t, f.daemon, "inbox", statesList)
	if a := mustCall(t, f.taskOf(t, "a/b"), "POST", "/inbox/Call", `{}`); a.status != http.StatusAccepted {
		t.Fatalf("the call answers %d %s", a.status, a.body)
	}
	spanNamed(t, c.spans, "inbox", "Call")
	c.wantOneRow(t, "a server that the caller binds")
}

// Both ends of a bridge on one host are a server and a caller of one Linker,
// and each call has two spans with the facts: one at the task that borrows, and
// one at the task of the lending bridge. Usage of a realm that holds both
// tasks, in it or below it, counts the call twice, and so does Usage of the
// root. docs/reference/bridge.md says so to the operator.
func TestABridgeWithBothEndsOnOneHostCountsEachCallTwice(t *testing.T) {
	// The realm a/b borrows serviceA from the bridge of the lending realm.
	for _, lending := range []struct {
		realm string
		inA   int
	}{{"a/us", 2}, {"us", 1}} {
		t.Run(lending.realm, func(t *testing.T) {
			c := newCounting(t)
			f := newServeFixture(t)
			f.intake = c.intake
			f.svc = Upstream(serveUnix(t, statesList))
			f.restart(t, map[string]map[string]any{f.daemon: {"serve": []string{"apple"}}})
			newNamed(t, rootCaller(f.l), `{"name":"`+lending.realm+`","bind":{"/apple/`+serviceA+`":"/`+serviceA+`"}}`)
			carry(t, filepath.Join(f.serveDir(t, f.daemon), "apple.sock"), socketOf(f.dir, spawnIn(t, rootCaller(f.l), `{"realm":"`+lending.realm+`","image":"img"}`)))
			if a := mustCall(t, f.taskOf(t, "a/b"), "POST", "/apple/"+serviceA+"/Echo", `{}`); a.status != http.StatusAccepted {
				t.Fatalf("the call over the bridge answers %d %s", a.status, a.body)
			}
			// sums returns the calls and the output tokens of path.
			sums := func(path string) (calls, tokens int) {
				w := servicetest.Serve(c.read, "/", "POST", "/"+host.TelemetryReadName+"/Usage", `{"path":"`+path+`"}`)
				var out telemetry.UsageOutput
				if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusOK {
					t.Fatalf("Usage answers %d %s", w.Code, w.Body)
				}
				for _, r := range out.Rows {
					calls, tokens = calls+int(r.Calls), tokens+int(r.OutputTokens)
				}
				return calls, tokens
			}
			// The two spans leave the Linker's queue in no stated order or
			// batch.
			waitFor(t, func() bool { calls, _ := sums("/"); return calls >= 2 })
			for _, want := range []struct {
				what, path string
				calls      int
			}{{"the root", "/", 2}, {"the realm a", "/" + f.a, lending.inA}, {"the borrowing realm", "/" + f.a + "/" + f.b, 1}} {
				if calls, tokens := sums(want.path); calls != want.calls || tokens != want.calls*42 {
					t.Errorf("Usage of %s counts %d calls and %d output tokens of one call, want %d and %d", want.what, calls, tokens, want.calls, want.calls*42)
				}
			}
		})
	}
}
