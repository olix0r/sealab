package connectclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/connectclient/connecttest"
	"tangled.org/olix0r.net/sealab/service"
)

const tp = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

// echo answers with the protocol, the method, the path, the query, the trace
// header and the body of the request.
var echo = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	io.WriteString(w, strings.Join([]string{r.Proto, r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Traceparent"), string(body)}, "|"))
})

func newClient(t *testing.T, l *connecttest.Linker) *Client {
	c := New(l.Socket, tp)
	t.Cleanup(c.Close)
	return c
}

func do(t *testing.T, c *Client, method, path, body string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "http://sealab"+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Transport: c}).Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp.StatusCode, string(answer)
}

// The ask names the service and the request names the endpoint. The wire of
// the 101 and the client's option give the protocol, and one connection serves
// each later call to the service. On HTTP/2, calls that start at once share one
// ask.
func TestACallAsksForItsServiceAndReusesTheConnection(t *testing.T) {
	for _, row := range []struct {
		wire  string
		http2 bool
		proto string
	}{
		{"h2c", false, "HTTP/1.1"},
		{"h2c", true, "HTTP/2.0"},
		{"http/1.1", false, "HTTP/1.1"},
		{"http/1.1", true, "HTTP/1.1"},
	} {
		wire, proto := row.wire, row.proto
		l := connecttest.New(t)
		l.Serve("/svc/a", wire, echo)
		l.Serve("/svc/b", wire, echo)
		c := newClient(t, l)
		c.HTTP2 = row.http2
		if proto == "HTTP/2.0" {
			var wg sync.WaitGroup
			for range 10 {
				wg.Go(func() { do(t, c, "POST", "/svc/a/One", "hi") })
			}
			wg.Wait()
		}
		for _, path := range []string{"/svc/a/One", "/svc/a/Two?id=7", "/svc/b/One", "/svc/a/One"} {
			status, got := do(t, c, "POST", path, "hi")
			i := strings.LastIndex(strings.Split(path, "?")[0], "/")
			want := proto + "|POST|" + strings.Split(path[i:], "?")[0]
			if status != 200 || !strings.HasPrefix(got, want+"|") || !strings.HasSuffix(got, "|hi") {
				t.Errorf("%s: %s answered %d %q, want %q", wire, path, status, got, want)
			}
		}
		if got := l.Paths(); !slices.Equal(got, []string{"/svc/a", "/svc/b"}) {
			t.Errorf("%s: asks %v", wire, got)
		}
		if got := l.Asks()[0].Header.Get("Traceparent"); got != tp {
			t.Errorf("%s: the ask has Traceparent %q", wire, got)
		}
	}
}

// A call that a server holds keeps no later call of the same service waiting.
func TestACallRunsBesideAHeldOne(t *testing.T) {
	for _, wire := range []string{"h2c", "http/1.1"} {
		l := connecttest.New(t)
		release := make(chan struct{})
		l.Serve("/s", wire, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/Hold" {
				w.(http.Flusher).Flush()
				<-release
			}
		}))
		c := newClient(t, l)
		c.HTTP2 = wire == "h2c"
		req, _ := http.NewRequest("POST", "http://sealab/s/Hold", nil)
		held, err := (&http.Client{Transport: c}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if status, _ := do(t, c, "POST", "/s/Now", ""); status != 200 {
			t.Errorf("%s: status %d", wire, status)
		}
		close(release)
		held.Body.Close()
	}
}

// A POST that meets a kept connection which the server has just closed goes on
// another one: the call did not go out. The client can learn of the close only
// when it writes, so the test makes the call at once.
func TestACallRightAfterTheServerClosesGoesOut(t *testing.T) {
	l := connecttest.New(t)
	l.Serve("/s", "h2c", echo)
	c := newClient(t, l)
	for i := range 300 {
		if status, got := do(t, c, "POST", "/s/One", "hi"); status != 200 || !strings.HasSuffix(got, "|hi") {
			t.Fatalf("call %d: %d %q", i, status, got)
		}
		l.Cut()
	}
}

// A call that the server took, and that ended with no answer, does not go
// again: the server may have done it.
func TestACallThatTheServerTookGoesOnce(t *testing.T) {
	l := connecttest.New(t)
	var calls atomic.Int32
	l.Serve("/s", "h2c", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/Lost" {
			calls.Add(1)
			panic(http.ErrAbortHandler)
		}
	}))
	c := newClient(t, l)
	// The second call takes the connection of the first.
	do(t, c, "POST", "/s/One", "")
	if resp, err := post(c, t.Context(), "/s/Lost"); err == nil {
		t.Errorf("a call that the server dropped answers %d", resp.StatusCode)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("the server took the call %d times, want 1", n)
	}
}

// A connection that ends is asked for again.
func TestACutConnectionIsAskedForAgain(t *testing.T) {
	for _, http2 := range []bool{false, true} {
		l := connecttest.New(t)
		l.Serve("/s", "h2c", echo)
		c := newClient(t, l)
		c.HTTP2 = http2
		do(t, c, "POST", "/s/One", "")
		l.Cut()
		time.Sleep(50 * time.Millisecond)
		if status, _ := do(t, c, "POST", "/s/One", ""); status != 200 {
			t.Errorf("HTTP2 %v: status %d", http2, status)
		}
		if n := len(l.Asks()); n != 2 {
			t.Errorf("HTTP2 %v: %d asks, want 2", http2, n)
		}
	}
}

// A refusal comes to the caller as the answer of the call, with the status and
// the error of the refusal, and the next call asks again.
func TestARefusalIsTheAnswerOfTheCall(t *testing.T) {
	l := connecttest.New(t)
	l.Refuse("/s", service.Unavailable, "the server does not answer")
	c := newClient(t, l)
	for range 2 {
		status, got := do(t, c, "POST", "/s/One", "x")
		e := DecodeError([]byte(got))
		if status != 503 || e == nil || e.Code != service.Unavailable || e.Message != "the server does not answer" {
			t.Errorf("answer %d %q", status, got)
		}
	}
	if n := len(l.Asks()); n != 2 {
		t.Errorf("%d asks, want 2", n)
	}
}

// A Linker that does not speak connect/v1 answers the ask with something else
// than a 101, and the error says so.
func TestAnAnswerThatDoesNotSwitchIsAnError(t *testing.T) {
	sock := serveUnix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "{}") }))
	c := New(sock, "")
	req, _ := http.NewRequest("POST", "http://sealab/s/One", nil)
	_, err := c.RoundTrip(req)
	if err == nil || !strings.Contains(err.Error(), "200") || !strings.Contains(err.Error(), "connect/v1") {
		t.Errorf("error %v", err)
	}
}

// A path of an ask holds no query, no escape and no empty part, and no byte
// that would end a line of the head.
func TestAPathThatBreaksItsRuleIsNotSent(t *testing.T) {
	l := connecttest.New(t)
	c := newClient(t, l)
	for _, path := range []string{"/a//b", "/a/../b", "/a b", "/a\r\nX: y", "/a%20", "/" + strings.Repeat("a", 1024)} {
		_, err := c.Run(t.Context(), path, []byte("{}\n"))
		var r *Refusal
		if !errors.As(err, &r) || r.Status != 400 {
			t.Errorf("%q: %v", path, err)
		}
	}
	if len(l.Asks()) != 0 {
		t.Errorf("asks %q", l.Paths())
	}
}

// GET / is List of /sys/service, and GET of a path is its Describe.
func TestAGetIsACallOfTheServiceOfDiscovery(t *testing.T) {
	l := connecttest.New(t)
	l.Serve("/sys/service", "h2c", echo)
	c := newClient(t, l)
	if _, got := do(t, c, "GET", "/", ""); !strings.Contains(got, "|POST|/List|") || !strings.HasSuffix(got, "|{}") {
		t.Errorf("GET /: %q", got)
	}
	_, got := do(t, c, "GET", "/a/b", "")
	body := got[strings.LastIndex(got, "|")+1:]
	var in struct{ Service string }
	if !strings.Contains(got, "|POST|/Describe|") || json.Unmarshal([]byte(body), &in) != nil || in.Service != "/a/b" {
		t.Errorf("GET /a/b: %q", got)
	}
}

// A realm with no /sys/service reads a description from the service itself.
func TestARealmWithoutDiscoveryReadsADescriptionFromTheService(t *testing.T) {
	l := connecttest.New(t)
	l.Serve("/a", "h2c", echo)
	c := newClient(t, l)
	if status, got := do(t, c, "GET", "/a", ""); status != 200 || !strings.Contains(got, "|GET|/|") {
		t.Errorf("GET /a: %d %q", status, got)
	}
	if status, got := do(t, c, "GET", "/", ""); status != 404 {
		t.Errorf("GET /: %d %q", status, got)
	}
	// A service states its own name, and the realm holds it by a path.
	for path, bodies := range map[string][2]string{
		"/model": {`{"service":"team.anthropic","description":"d","endpoints":[{"name":"service","description":"{\"service\":1}"}]}`,
			`{"service":"/model","description":"d","endpoints":[{"name":"service","description":"{\"service\":1}"}]}`},
		"/set": {`{"entries":[{"service":"a"}]}`, `{"entries":[{"service":"a"}]}`},
	} {
		l.Serve(path, "h2c", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, bodies[0]) }))
		if status, got := do(t, c, "GET", path, ""); status != 200 || got != bodies[1] {
			t.Errorf("GET %s: %d %s, want %s", path, status, got, bodies[1])
		}
	}
}

// The start object follows the head of the ask, and the frames come both ways.
func TestRunSendsTheStartObjectAndCarriesFrames(t *testing.T) {
	l := connecttest.New(t)
	got := make(chan string, 2)
	l.Frames("/sys/task/Run", "t1", func(start string, in io.Reader, out io.Writer) {
		got <- start
		var input []byte
		for {
			kind, payload, err := service.ReadFrame(in)
			if err != nil || kind != service.FrameInput {
				got <- "bad input"
				return
			}
			if len(payload) == 0 {
				break
			}
			input = append(input, payload...)
		}
		got <- string(input)
		service.WriteFrame(out, service.FrameAlive, nil)
		service.WriteFrame(out, service.FrameOutput, []byte("out"))
		service.WriteFrame(out, service.FrameStatus, []byte(`{"state":"exited","exit_code":0}`))
	})
	c := newClient(t, l)
	run, err := c.Run(t.Context(), "/sys/task/Run", []byte(`{"image":"i"}`+"\n"))
	if err != nil {
		t.Fatal(err)
	}
	defer run.Close()
	if run.ID != "t1" {
		t.Errorf("id %q", run.ID)
	}
	if s := <-got; s != `{"image":"i"}`+"\n" {
		t.Errorf("start %q", s)
	}
	run.SendInput(strings.NewReader("in"))
	if s := <-got; s != "in" {
		t.Errorf("input %q", s)
	}
	var kinds []byte
	for {
		kind, _, err := run.Next()
		if err != nil {
			if err != io.EOF {
				t.Errorf("end %v", err)
			}
			break
		}
		kinds = append(kinds, kind)
	}
	if !slices.Equal(kinds, []byte{service.FrameOutput, service.FrameStatus}) {
		t.Errorf("kinds %v", kinds)
	}
}

// A reader closes the connection on a kind that it does not know, and a task
// that is interrupted loses its connection.
func TestRunClosesOnAnUnknownKindAndOnItsContext(t *testing.T) {
	l := connecttest.New(t)
	ended := make(chan struct{}, 2)
	for path, kind := range map[string]byte{"/unknown": 9, "/quiet": service.FrameOutput} {
		l.Frames(path, "t1", func(_ string, in io.Reader, out io.Writer) {
			service.WriteFrame(out, kind, []byte("x"))
			io.Copy(io.Discard, in)
			ended <- struct{}{}
		})
	}
	c := newClient(t, l)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	for _, path := range []string{"/unknown", "/quiet"} {
		run, err := c.Run(ctx, path, []byte("{}\n"))
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = run.Next()
		if path == "/unknown" && (err == nil || !strings.Contains(err.Error(), "kind 9")) {
			t.Errorf("error %v", err)
		}
		if path == "/quiet" {
			cancel()
		}
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
			t.Errorf("%s: the connection stays", path)
		}
	}
}

// An input that fails closes the connection, with no empty frame: the task must
// not take a part of its input as the whole.
func TestAnInputThatFailsIsNotEnded(t *testing.T) {
	l := connecttest.New(t)
	got := make(chan []string, 1)
	l.Frames("/r", "t1", func(_ string, in io.Reader, _ io.Writer) {
		var frames []string
		for {
			_, payload, err := service.ReadFrame(in)
			if err != nil {
				break
			}
			frames = append(frames, string(payload))
		}
		got <- frames
	})
	c := newClient(t, l)
	run, err := c.Run(t.Context(), "/r", []byte("{}\n"))
	if err != nil {
		t.Fatal(err)
	}
	defer run.Close()
	run.SendInput(io.MultiReader(strings.NewReader("half"), errReader{}))
	select {
	case frames := <-got:
		if !slices.Equal(frames, []string{"half"}) {
			t.Errorf("frames %q", frames)
		}
	case <-time.After(5 * time.Second):
		t.Error("the connection stays")
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("broken") }

// The forwarder sends a request on the service's connection, passes the answer
// as it arrives, and gives the client no header and no trailer of sealab's.
func TestForwardPassesTheCallOnTheConnection(t *testing.T) {
	for _, wire := range []string{"h2c", "http/1.1"} {
		l := connecttest.New(t)
		release := make(chan struct{})
		l.Serve("/m", wire, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			w.Header().Set("Trailer", "Sealab-Facts")
			w.Header().Set("Sealab-Own", "x")
			w.Header().Set("X-Seen", r.Header.Get("X-Put"))
			w.WriteHeader(201)
			w.Write(body)
			w.(http.Flusher).Flush()
			<-release
			io.WriteString(w, "second")
			w.Header().Set("Sealab-Facts", "{}")
		}))
		c := newClient(t, l)
		c.HTTP2 = wire == "h2c"
		relay := Forward(c)
		var mu sync.Mutex
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			out := r.Clone(r.Context())
			out.URL.Path = "/m/Messages"
			relay.ServeHTTP(w, out)
		}))
		defer srv.Close()
		for range 2 {
			req, _ := http.NewRequest("POST", srv.URL, strings.NewReader("first"))
			req.Header.Set("X-Put", "kept")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			b := make([]byte, 5)
			if _, err := io.ReadFull(resp.Body, b); err != nil || string(b) != "first" {
				t.Fatalf("%s: first part %q %v", wire, b, err)
			}
			release <- struct{}{}
			rest, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil || string(rest) != "second" || resp.StatusCode != 201 || resp.Header.Get("X-Seen") != "kept" {
				t.Errorf("%s: %d %q %v %v", wire, resp.StatusCode, rest, err, resp.Header)
			}
			if resp.Header.Get("Sealab-Own") != "" || len(resp.Trailer) != 0 {
				t.Errorf("%s: header %v, trailer %v", wire, resp.Header, resp.Trailer)
			}
		}
		if n := len(l.Asks()); n != 1 {
			t.Errorf("%s: %d asks", wire, n)
		}
	}
}

// The forwarder refuses a redirect, answers unavailable for a socket that does
// not answer, cuts an answer that is cut, and ends the call of a client that
// leaves and says so.
func TestForwardKeepsTheRulesOfACall(t *testing.T) {
	l := connecttest.New(t)
	left := make(chan struct{})
	l.Serve("/m", "h2c", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Away":
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		case "/Cut":
			io.WriteString(w, "part")
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		case "/Wait":
			<-r.Context().Done()
			close(left)
		}
	}))
	relay := Forward(newClient(t, l))
	call := func(relay http.Handler, path string) (*http.Response, string, error) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			out := r.Clone(r.Context())
			out.URL.Path = path
			relay.ServeHTTP(w, out)
		}))
		t.Cleanup(srv.Close)
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		t.Cleanup(cancel)
		req, _ := http.NewRequestWithContext(ctx, "POST", srv.URL, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, "", err
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, string(body), err
	}
	for _, c := range []struct {
		relay http.Handler
		path  string
		want  string
	}{
		{relay, "/m/Away", "redirect"},
		{Forward(New(l.Socket+".none", "")), "/m/Away", "cannot be reached"},
	} {
		resp, body, err := call(c.relay, c.path)
		if err != nil {
			t.Fatal(err)
		}
		e := DecodeError([]byte(body))
		if resp.StatusCode != 503 || e == nil || !strings.Contains(e.Message, c.want) {
			t.Errorf("%s: %d %q", c.path, resp.StatusCode, body)
		}
	}
	if _, body, err := call(relay, "/m/Cut"); err == nil {
		t.Errorf("a cut answer ends whole: %q", body)
	}
	noted := make(chan struct{})
	call(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		relay.ServeHTTP(&leaver{w, noted}, r)
	}), "/m/Wait")
	for name, ch := range map[string]chan struct{}{"the server": left, "the writer": noted} {
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Errorf("%s does not learn that the client left", name)
		}
	}
}

type leaver struct {
	http.ResponseWriter
	noted chan struct{}
}

func (l *leaver) CallerLeft() { close(l.noted) }

// With gives one client to each socket of one command.
func TestOneClientForEachSocketOfACommand(t *testing.T) {
	ctx := With(t.Context(), tp)
	a := From(ctx, "a")
	if From(ctx, "a") != a || From(ctx, "b") == a {
		t.Error("the clients of a context are not one for each socket")
	}
	if b := From(t.Context(), "a"); b == a || From(t.Context(), "a") != b {
		t.Error("a context that With did not make does not share its own client")
	}
}

// A service that answers before the body ends gives its answer to the client,
// and the forwarder reads no more of the body.
func TestForwardPassesAnAnswerThatComesBeforeTheBodyEnds(t *testing.T) {
	for _, wire := range []string{"h2c", "http/1.1"} {
		l := connecttest.New(t)
		l.Serve("/m", wire, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// A server of HTTP/1.1 reads the body before it answers, unless
			// its answer closes the connection.
			if r.ProtoMajor == 1 {
				w.Header().Set("Connection", "close")
			}
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			io.WriteString(w, "too large")
		}))
		c := newClient(t, l)
		c.HTTP2 = wire == "h2c"
		relay := Forward(c)
		returned := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(returned)
			out := r.Clone(r.Context())
			out.URL.Path = "/m/Messages"
			relay.ServeHTTP(w, out)
		}))
		body, send := io.Pipe()
		go send.Write([]byte("a part"))
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		req, _ := http.NewRequestWithContext(ctx, "POST", srv.URL, body)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", wire, err)
		}
		answer, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != 413 || string(answer) != "too large" {
			t.Errorf("%s: %d %q %v", wire, resp.StatusCode, answer, err)
		}
		select {
		case <-returned:
		case <-time.After(5 * time.Second):
			t.Errorf("%s: the forwarder waits for the rest of the body", wire)
		}
		send.Close()
		resp.Body.Close()
		cancel()
		srv.Close()
	}
}

// Request.Close is the word of the hop of a client of the forwarder. Passed
// on, it retires the connection of HTTP/2 that the other calls share.
func TestForwardKeepsTheConnectionWhenItsClientClosesItsOwn(t *testing.T) {
	l := connecttest.New(t)
	l.Serve("/m", "h2c", echo)
	c := newClient(t, l)
	c.HTTP2 = true
	do(t, c, "POST", "/m/One", "")
	relay := Forward(c)
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			r := httptest.NewRequest("POST", "http://sealab/m/One", strings.NewReader("hi"))
			r.Close = true
			w := httptest.NewRecorder()
			relay.ServeHTTP(w, r)
			if w.Code != 200 || !strings.HasSuffix(w.Body.String(), "|hi") {
				t.Errorf("%d %q", w.Code, w.Body)
			}
		})
	}
	wg.Wait()
	do(t, c, "POST", "/m/One", "")
	if n := len(l.Asks()); n != 1 {
		t.Errorf("%d asks, want 1", n)
	}
}

// A redirect of a service is unavailable, and sends the call to no service
// that the server names.
func TestARedirectReachesNoSecondService(t *testing.T) {
	l := connecttest.New(t)
	l.Serve("/a", "h2c", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://sealab/b/One", http.StatusTemporaryRedirect)
	}))
	l.Serve("/b", "h2c", echo)
	c := newClient(t, l)
	status, got := do(t, c, "POST", "/a/One", "secret")
	if e := DecodeError([]byte(got)); status != 503 || e == nil || e.Code != service.Unavailable {
		t.Errorf("%d %q", status, got)
	}
	if got := l.Paths(); !slices.Equal(got, []string{"/a"}) {
		t.Errorf("asks %v", got)
	}
}
