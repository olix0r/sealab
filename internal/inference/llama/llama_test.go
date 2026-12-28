package llama

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/inference"
	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// start makes the service in front of upstream. Each of set changes its
// configuration.
func start(t *testing.T, upstream http.Handler, set ...func(*inference.Config)) *inference.Service {
	t.Helper()
	dir, err := os.MkdirTemp("", "ll")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "upstream.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(upstream)
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	p := Provider()
	c := inference.Config{Name: "main.llama", Provider: p, Upstream: p.Origin, Dial: Dial(sock), Log: slog.New(slog.DiscardHandler)}
	for _, f := range set {
		f(&c)
	}
	s, err := inference.New(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func TestTheDescriptionNamesTheFormatAndNoHostPath(t *testing.T) {
	s := start(t, http.NotFoundHandler())
	d := servicetest.Check(t, service.Handler(s.Services()...), "main.llama")
	if d.Protocol != "anthropic.com/messages/v1" {
		t.Errorf("the protocol is %q", d.Protocol)
	}
	if len(d.Endpoints) != 2 || d.Endpoints[0].Name != "Messages" || d.Endpoints[1].Name != "Decide" {
		t.Fatalf("the endpoints are %+v", d.Endpoints)
	}
	text := d.Description + d.Endpoints[0].Description + d.Endpoints[1].Description
	if strings.Contains(text, ".sock") || strings.Contains(text, "/vol") || strings.Contains(text, "/run") {
		t.Errorf("the description names a path of the host: %s", text)
	}
	if strings.Contains(text, "llama") {
		t.Errorf("the description names an engine: %s", text)
	}
	// A caller knows the call from this text alone.
	for _, want := range []string{
		"POST /v1/decide", "\"text\"", "\"head\"", "\"questions\"", "1 to 64", "2 to 8", "512 tokens",
		"\"answers\"", "\"probs\"", "\"selected\"", "\"error\"", "\"usage\"", "readout", "\"score\"",
		"invalid_request_error", "not_found_error", "unknown route", "this model has no decisions", "429", "5xx",
		"a call with one gets 400 invalid_request_error from the service, and goes to no server",
	} {
		if !strings.Contains(d.Endpoints[1].Description, want) {
			t.Errorf("the description of Decide lacks %q: %s", want, d.Endpoints[1].Description)
		}
	}
}

// decideBody has a form of its own, so that a change of a byte shows.
const decideBody = `{"text": "The backup of Tuesday failed at 02:10.",
 "head": "yesno",
 "questions": [{"id": "tue", "question": "Did the backup of Tuesday fail?", "options": ["Yes", "No"]}]}`

const decideAnswer = `{"answers": {"tue": {"probs": [0.931, 0.069], "selected": 0}},
 "usage": {"text_tokens": 21, "probes": 2, "probe_tokens": 74}}`

func TestADecideCallPassesItsBodyAndItsAnswerByteForByte(t *testing.T) {
	var seen []string
	var got string
	s := start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		seen, got = append(seen, r.Method+" "+r.RequestURI), string(b)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Of-The-Server", "yes")
		io.WriteString(w, decideAnswer)
	}))
	sock := servicetest.Listen(t, service.Handler(s.Services()...))
	resp := servicetest.Post(t, sock, "/ab/cd", "/main.llama/Decide", strings.NewReader(decideBody))
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != decideAnswer || resp.Header.Get("X-Of-The-Server") != "yes" {
		t.Errorf("the answer is %d %v %q", resp.StatusCode, resp.Header, b)
	}
	if len(seen) != 1 || seen[0] != "POST /v1/decide" || got != decideBody {
		t.Errorf("the server got %q with the body %q", seen, got)
	}
}

// The 404 of a server with no route is the server's own. The service sends the
// call and asks nothing first, so the server sees one request.
func TestEveryErrorOfTheServerPassesFromDecide(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
	}{
		{404, `unknown route`},
		{404, `{"type":"error","error":{"type":"not_found_error","message":"unknown route"}}`},
		{404, `{"type":"error","error":{"type":"not_found_error","message":"no head of that name"}}`},
		{400, `{"type":"error","error":{"type":"invalid_request_error","message":"no text"}}`},
		{429, `{"type":"error","error":{"type":"rate_limit_error","message":"the queue is full"}}`},
		{500, `{"type":"error","error":{"type":"api_error","message":"a fault"}}`},
	} {
		var requests atomic.Int32
		s := start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(c.status)
			io.WriteString(w, c.body)
		}))
		sock := servicetest.Listen(t, service.Handler(s.Services()...))
		resp := servicetest.Post(t, sock, "/ab/cd", "/main.llama/Decide", strings.NewReader(decideBody))
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != c.status || string(b) != c.body || requests.Load() != 1 {
			t.Errorf("%d %q: the answer is %d %q after %d requests", c.status, c.body, resp.StatusCode, b, requests.Load())
		}
	}
}

func TestADecideCallWithAQueryGets400AndReachesNoServer(t *testing.T) {
	var requests atomic.Int32
	s := start(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	sock := servicetest.Listen(t, service.Handler(s.Services()...))
	for _, query := range []string{"?beta=true", "?"} {
		resp := servicetest.Post(t, sock, "/ab/cd", "/main.llama/Decide"+query, strings.NewReader(decideBody))
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 400 || !strings.Contains(string(b), `"invalid_request_error"`) {
			t.Errorf("%q: the answer is %d %q", query, resp.StatusCode, b)
		}
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("the server got %d requests", n)
	}
}

func TestADecideCallAndAMessagesCallCountAsTwoAtTheBound(t *testing.T) {
	for _, c := range []struct {
		name, third string
		set         func(*inference.Config)
	}{
		{"of the service", "/ef/gh", func(c *inference.Config) { c.MaxCalls = 2 }},
		{"of the caller's realm", "/ab/cd", func(c *inference.Config) { c.MaxCallsPerRealm = 2 }},
	} {
		arrived, release := make(chan struct{}, 4), make(chan struct{})
		s := start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			arrived <- struct{}{}
			<-release
		}), c.set)
		sock := servicetest.Listen(t, service.Handler(s.Services()...))
		var wg sync.WaitGroup
		for _, endpoint := range []string{"Decide", "Messages"} {
			wg.Go(func() {
				resp := servicetest.Post(t, sock, "/ab/cd", "/main.llama/"+endpoint, strings.NewReader(`{}`))
				defer resp.Body.Close()
				if resp.StatusCode != 200 {
					t.Errorf("%s: %s: status %d", c.name, endpoint, resp.StatusCode)
				}
			})
			select {
			case <-arrived:
			case <-time.After(20 * time.Second):
				close(release)
				t.Fatalf("%s: the %s call did not reach the server", c.name, endpoint)
			}
		}
		for _, endpoint := range []string{"Decide", "Messages"} {
			// A call above the bound gets 429 at once. One that the bound lets
			// through waits for release, so the deadline of the client ends it.
			done := make(chan int, 1)
			go func() {
				resp := servicetest.Post(t, sock, c.third, "/main.llama/"+endpoint, strings.NewReader(`{}`))
				resp.Body.Close()
				done <- resp.StatusCode
			}()
			select {
			case status := <-done:
				if status != 429 {
					t.Errorf("the bound %s: a third call, to %s, got %d, want 429", c.name, endpoint, status)
				}
			case <-arrived:
				t.Errorf("the bound %s: a third call, to %s, reached the server", c.name, endpoint)
			}
		}
		close(release)
		wg.Wait()
	}
}

// The second answer has a count in the form of the Messages API, so that a
// reader on Decide would state it.
func TestADecideCallStatesNoFactAndAMessagesCallStatesItsCount(t *testing.T) {
	const counted = `{"model":"llama-test","usage":{"input_tokens":20,"output_tokens":9}}`
	var answer atomic.Value
	var log lines
	s := start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, answer.Load().(string))
	}), func(c *inference.Config) {
		c.Log = slog.New(slog.NewTextHandler(&log, nil))
	})
	sock := servicetest.Listen(t, service.Handler(s.Services()...))
	for _, c := range []struct{ endpoint, answer, facts string }{
		{"Decide", decideAnswer, ""},
		{"Decide", counted, ""},
		{"Messages", counted, "gen_ai.response.model=llama-test,gen_ai.usage.input_tokens=20,gen_ai.usage.output_tokens=9"},
	} {
		log.Reset()
		answer.Store(c.answer)
		resp := servicetest.Post(t, sock, "/ab/cd", "/main.llama/"+c.endpoint, strings.NewReader(`{}`))
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		facts, err := service.ReadFacts(resp.Trailer)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, f := range facts {
			got = append(got, f.Key+"="+f.Value)
		}
		if strings.Join(got, ",") != c.facts {
			t.Errorf("%s of %s: the facts are %q, want %q", c.endpoint, c.answer, got, c.facts)
		}
		// The line comes at the end of the call, and can follow the answer.
		line := log.wait()
		for _, want := range []string{"msg=call ", "realm=/ab/cd ", "status=200 "} {
			if !strings.Contains(line, want) {
				t.Errorf("%s: the line lacks %q: %s", c.endpoint, want, line)
			}
		}
		if stated := strings.Contains(line, "gen_ai."); stated != (c.facts != "") || strings.Contains(line, "no_count=") == stated {
			t.Errorf("%s of %s: the line is %s", c.endpoint, c.answer, line)
		}
	}
}

// lines holds what a logger wrote.
type lines struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lines) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b.Reset()
}

// wait returns what the logger wrote, when it holds a line or after 10 seconds.
func (l *lines) wait() string {
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		l.mu.Lock()
		s := l.b.String()
		l.mu.Unlock()
		if strings.HasSuffix(s, "\n") || time.Now().After(end) {
			return s
		}
	}
}

func TestACallPassesThroughTheSocketWithItsBodyAndItsEvents(t *testing.T) {
	const body = `{"model":"m","max_tokens":1,"stream":true,"messages":[]}`
	var method, uri, got string
	var auth []string
	s := start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		method, uri, got = r.Method, r.URL.Path, string(b)
		auth = append(r.Header.Values("X-Api-Key"), r.Header.Values("Authorization")...)
		w.Header().Set("Content-Type", "text/event-stream")
		for i := range 2 {
			fmt.Fprintf(w, "event: ping\ndata: {\"n\":%d}\n\n", i)
			w.(http.Flusher).Flush()
		}
	}))
	sock := servicetest.Listen(t, service.Handler(s.Services()...))
	resp := servicetest.Post(t, sock, "/ab/cd", "/main.llama/Messages", strings.NewReader(body))
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)
	for i := range 2 {
		var event string
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				t.Fatalf("event %d: %v", i, err)
			}
			event += line
			if line == "\n" {
				break
			}
		}
		if want := fmt.Sprintf("event: ping\ndata: {\"n\":%d}\n\n", i); event != want {
			t.Fatalf("event %d is %q, want %q", i, event, want)
		}
	}
	if method != "POST" || uri != "/v1/messages" || got != body || len(auth) != 0 {
		t.Errorf("the server got %s %s %q with credentials %q", method, uri, got, auth)
	}
}

func TestDialIgnoresItsAddress(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	c, err := Dial(sock)(context.Background(), "198.51.100.1:80")
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
}

func TestACallWithNoServerOnTheSocketGets502(t *testing.T) {
	p := Provider()
	s, err := inference.New(inference.Config{Name: "main.llama", Provider: p, Upstream: p.Origin,
		Dial: Dial(filepath.Join(t.TempDir(), "none.sock")), Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	sock := servicetest.Listen(t, service.Handler(s.Services()...))
	resp := servicetest.Post(t, sock, "/ab/cd", "/main.llama/Messages", strings.NewReader(`{}`))
	defer resp.Body.Close()
	if resp.StatusCode != 502 {
		t.Errorf("status %d, want 502", resp.StatusCode)
	}
}

func TestAStreamWhoseDeltaStatesTheOutputAloneGivesTheOutputAndNoCacheWrite(t *testing.T) {
	const stream = "event: message_start\n" +
		`data: {"type":"message_start","message":{"model":"llama-test","usage":{"input_tokens":20,"cache_read_input_tokens":4,"output_tokens":0}}}` + "\n\n" +
		"event: message_delta\n" +
		`data: {"type":"message_delta","delta":{},"usage":{"output_tokens":9}}` + "\n\n"
	s := start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The service asks for a close after the answer, so an answer before the
		// whole body can break the write of the rest of it.
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, stream)
	}))
	sock := servicetest.Listen(t, service.Handler(s.Services()...))
	resp := servicetest.Post(t, sock, "/ab/cd", "/main.llama/Messages", strings.NewReader(`{"stream":true}`))
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	facts, err := service.ReadFacts(resp.Trailer)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range facts {
		got = append(got, f.Key+"="+f.Value)
	}
	want := "gen_ai.response.model=llama-test,gen_ai.usage.input_tokens=24,gen_ai.usage.cache_read.input_tokens=4,gen_ai.usage.output_tokens=9"
	if string(b) != stream || strings.Join(got, ",") != want {
		t.Errorf("the body is %q and the facts %q, want %q", b, got, want)
	}
}

// serveMoved serves s as the program does, and returns a client of a
// connection that begins with the Linker's first line of the caller /ab/cd,
// and one of the Linker's relay.
func serveMoved(t *testing.T, s *inference.Service) (lined, relayed *http.Client) {
	t.Helper()
	dir, err := os.MkdirTemp("", "ll")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- inference.Serve(ctx, slog.New(slog.DiscardHandler), s, "main.llama", sock)
	}()
	t.Cleanup(func() { cancel(); <-done })
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if _, err := os.Stat(sock); err == nil {
			break
		} else if time.Now().After(end) {
			t.Fatal("the service does not serve")
		}
	}
	client := func(first string) *http.Client {
		return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				c, err := (&net.Dialer{}).DialContext(ctx, "unix", sock)
				if err == nil {
					_, err = io.WriteString(c, first)
				}
				return c, err
			},
		}}
	}
	caller, err := service.ParseRealmPath("/ab/cd")
	if err != nil {
		t.Fatal(err)
	}
	line := service.Connection{Caller: caller, Service: "main.llama", Trace: connectionTrace}.Line()
	return client(line), client("")
}

var connectionTrace = service.TraceParent{TraceID: strings.Repeat("a", 32), SpanID: strings.Repeat("b", 16), Flags: "01"}

// ask makes one call of Messages, and returns its body and its facts.
func ask(t *testing.T, c *http.Client, path string) (string, []service.Fact) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, "http://x"+path, strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(service.ScopeHeader, "/ab/cd")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := service.ReadFacts(resp.Trailer)
	if err != nil {
		t.Fatal(err)
	}
	return string(b), facts
}

// A service that moved writes one answer for both roads: the trailer of a call
// on a connection with a first line is that of a relayed call, for a caller
// that reads the count, such as a bridge that carries it to another host.
func TestAMovedServiceWritesOneAnswerForBothRoads(t *testing.T) {
	const counted = `{"model":"llama-test","usage":{"input_tokens":20,"output_tokens":9}}`
	s := start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, counted)
	}), func(c *inference.Config) { c.Moved, c.SpanSocket = true, "/nonexistent" })
	lined, relayed := serveMoved(t, s)
	want := []service.Fact{{Key: "gen_ai.response.model", Value: "llama-test"}, {Key: "gen_ai.usage.input_tokens", Value: "20"}, {Key: "gen_ai.usage.output_tokens", Value: "9"}}
	for road, c := range map[string]struct {
		client *http.Client
		path   string
	}{"the handed connection": {lined, "/Messages"}, "the relay": {relayed, "/main.llama/Messages"}} {
		body, facts := ask(t, c.client, c.path)
		if body != counted || !slices.Equal(facts, want) {
			t.Errorf("by %s the answer is %q with the facts %v, want %q with %v", road, body, facts, counted, want)
		}
	}
}

// The llama service sends, through the telemetry service of its realm, one span
// for a call of a handed connection, with the count of the call and the link to
// the Linker's span of the connection, and none for a relayed call.
func TestAHandedCallOfTheLlamaServiceSendsItsCount(t *testing.T) {
	dir, err := os.MkdirTemp("", "ll")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	realm := filepath.Join(dir, "r.sock")
	ln, err := net.Listen("unix", realm)
	if err != nil {
		t.Fatal(err)
	}
	exports := make(chan string, 4)
	telemetry := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			return // the start's question whether the realm holds the name
		}
		b, _ := io.ReadAll(r.Body)
		exports <- r.URL.Path + " " + string(b)
	})}
	go telemetry.Serve(ln)
	t.Cleanup(func() { telemetry.Close() })
	s := start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"llama-test","usage":{"input_tokens":20,"output_tokens":9}}`)
	}), func(c *inference.Config) { c.Moved, c.SpanSocket = true, realm })
	lined, relayed := serveMoved(t, s)
	ask(t, relayed, "/main.llama/Messages")
	ask(t, lined, "/Messages")
	select {
	case got := <-exports:
		for _, want := range []string{
			"/telemetry/write/Traces ", `"name":"main.llama/Messages"`, `"spanId":"` + connectionTrace.SpanID + `"`, `"key":"sealab.connection"`,
			`{"key":"gen_ai.response.model","value":{"stringValue":"llama-test"}}`, `{"key":"gen_ai.usage.output_tokens","value":{"stringValue":"9"}}`,
		} {
			if !strings.Contains(got, want) {
				t.Errorf("the export lacks %s: %s", want, got)
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no span came")
	}
	s.Close()
	if n := len(exports); n != 0 {
		t.Errorf("%d more spans came, want none for the relayed call", n)
	}
}

// describe returns the description of the service of s.
func describe(t *testing.T, s *inference.Service) map[string]any {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/main.llama", nil)
	r.Header.Set(service.ScopeHeader, "/")
	service.Handler(s.Services()...).ServeHTTP(w, r)
	var d map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
		t.Fatalf("the description %q: %v", w.Body, err)
	}
	return d
}

// realmThatAnswers serves a realm socket that answers each request with
// status, and returns its path.
func realmThatAnswers(t *testing.T, status int, asked chan<- string) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ll")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "r.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- r.Method + " " + r.URL.Path
		w.WriteHeader(status)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return path
}

// A service that moved states its facts by a span, so it says first_line only
// where its realm holds the telemetry service for writing, and else stays on
// the relay, where the Linker counts it. A service that states no facts says
// first_line in each case. The log of a service that stays says what the
// service finds, in each case: it does not say what the realm holds.
func TestAServiceWithFactsMovesOnlyWhereItCanSendItsSpans(t *testing.T) {
	for name, c := range map[string]struct {
		status  int
		facts   bool
		moves   bool
		noRealm bool
	}{
		"facts, and the realm holds the name":      {status: http.StatusOK, facts: true, moves: true},
		"facts, and the telemetry service is down": {status: http.StatusServiceUnavailable, facts: true, moves: true},
		"facts, and the realm lacks the name":      {status: http.StatusNotFound, facts: true},
		"facts, and there is no realm":             {noRealm: true, facts: true},
		"no facts, and the realm lacks the name":   {status: http.StatusNotFound, moves: true},
		"no facts, and there is no realm":          {noRealm: true, moves: true},
	} {
		t.Run(name, func(t *testing.T) {
			asked := make(chan string, 8)
			realm := "/nonexistent"
			if !c.noRealm {
				realm = realmThatAnswers(t, c.status, asked)
			}
			var log bytes.Buffer
			s := start(t, http.NotFoundHandler(), func(cfg *inference.Config) {
				cfg.Moved, cfg.SpanSocket = true, realm
				cfg.Log = slog.New(slog.NewTextHandler(&log, nil))
				if !c.facts {
					cfg.Provider.Endpoints = slices.Clone(cfg.Provider.Endpoints)
					for i := range cfg.Provider.Endpoints {
						cfg.Provider.Endpoints[i].Count = 0
					}
				}
			})
			for range 2 {
				if got := describe(t, s)["first_line"]; (got == 1.0) != c.moves {
					t.Errorf("first_line is %v, and the service moves: %v", got, c.moves)
				}
			}
			const stays = `level=WARN msg="the service finds no /telemetry/write at a realm socket: it stays on the relay"`
			if got := log.String(); strings.Contains(got, stays) == c.moves || c.moves && got != "" {
				t.Errorf("the log is %q, and the service moves: %v", got, c.moves)
			}
			// Decided once, at the start of the service.
			var got []string
			for len(asked) > 0 {
				got = append(got, <-asked)
			}
			if c.facts && !c.noRealm && !slices.Equal(got, []string{"GET /telemetry/write"}) {
				t.Errorf("the service asked its realm %q, want one GET /telemetry/write", got)
			}
		})
	}
}
