package anthropic

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/inference"
	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

// testKey is made up. No test reads a real credential.
const testKey = "sk-test-not-a-key"

// logBuffer is a log that tests read while the service writes to it.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// keyFile writes content to a new file of the given mode, in a new directory
// of mode 0700, and returns its path. t.TempDir gives mode 0755, which the
// service refuses for the directory of a key.
func keyFile(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(keyDir(t), "main.key")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

// must fails t at once on err.
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// keyDir makes a new directory of mode 0700 and returns its path.
func keyDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(t.TempDir(), "key")
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// instance is a service of the host under test, on a unix socket, with its key file and
// its log.
type instance struct {
	svc    *inference.Service
	key    string
	socket string
	log    *logBuffer
}

// start starts a service with no kind set, which is the kind key. Each of
// tune changes the configuration before the start.
func start(t *testing.T, upstream, key string, tune ...func(*inference.Config)) *instance {
	t.Helper()
	return startKind(t, upstream, key, "", tune...)
}

// startKind starts a service of the kind kind.
func startKind(t *testing.T, upstream, key string, kind Kind, tune ...func(*inference.Config)) *instance {
	t.Helper()
	log := &logBuffer{}
	p, err := Provider(kind)
	if err != nil {
		t.Fatal(err)
	}
	c := inference.Config{
		Name:     "main.anthropic",
		KeyFile:  key,
		Provider: p,
		Upstream: upstream,
		Log:      slog.New(slog.NewTextHandler(log, nil)),
	}
	for _, f := range tune {
		f(&c)
	}
	s, err := inference.New(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return &instance{svc: s, key: key, socket: servicetest.Listen(t, service.Handler(s.Services()...)), log: log}
}

// call sends a call to the service as the Linker forwards one, with the
// given headers, and returns as soon as the head of the answer arrives.
func (in *instance) call(t *testing.T, ctx context.Context, header http.Header, body io.Reader) *http.Response {
	t.Helper()
	resp, err := in.do(ctx, header, body)
	if err != nil {
		t.Fatalf("the call: %v", err)
	}
	return resp
}

func (in *instance) do(ctx context.Context, header http.Header, body io.Reader) (*http.Response, error) {
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", in.socket)
			},
			DisableKeepAlives:  true,
			DisableCompression: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://sealab/main.anthropic/Messages?beta=true", body)
	if err != nil {
		return nil, err
	}
	if s, ok := body.(*sized); ok {
		req.ContentLength = s.n
	}
	for k, v := range header {
		req.Header[k] = v
	}
	// The client writes the Host header from this field, and ignores one in
	// Header.
	if host := req.Header.Get("Host"); host != "" {
		req.Host = host
		req.Header.Del("Host")
	}
	if req.Header.Get(service.ScopeHeader) == "" {
		req.Header.Set(service.ScopeHeader, "/ab/cd")
	}
	return client.Do(req)
}

// seen is what a stand-in of the provider received.
type seen struct {
	method, uri, host string
	header            http.Header
	body              []byte
}

// recorder is a stand-in of the provider that records each request and
// answers with answer.
type recorder struct {
	mu   sync.Mutex
	got  []seen
	srv  *httptest.Server
	body func(w http.ResponseWriter, r *http.Request)
}

func newRecorder(t *testing.T, answer func(w http.ResponseWriter, r *http.Request)) *recorder {
	rec := &recorder{body: answer}
	rec.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		rec.mu.Lock()
		rec.got = append(rec.got, seen{r.Method, r.RequestURI, r.Host, r.Header.Clone(), b})
		rec.mu.Unlock()
		answer(w, r)
	}))
	t.Cleanup(rec.srv.Close)
	return rec
}

func (rec *recorder) only(t *testing.T) seen {
	t.Helper()
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.got) != 1 {
		t.Fatalf("the stand-in got %d requests, want 1", len(rec.got))
	}
	return rec.got[0]
}

func okMessage(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Request-Id", "req_test_1")
	io.WriteString(w, `{"type":"message","content":[]}`)
}

// echoHeaders answers with every request header, in the body and in headers
// of the answer, as a provider that leaks its request would.
func echoHeaders(status int) func(w http.ResponseWriter, r *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		for k, v := range r.Header {
			fmt.Fprintf(&b, "%s: %s\n", k, strings.Join(v, ","))
			w.Header()["Echo-"+k] = v
		}
		w.WriteHeader(status)
		// In parts of 3 bytes, so that the key crosses the parts.
		text := b.String()
		for i := 0; i < len(text); i += 3 {
			io.WriteString(w, text[i:min(i+3, len(text))])
			w.(http.Flusher).Flush()
		}
	}
}

func clientHeaders() http.Header {
	h := http.Header{}
	h.Set("Authorization", "Bearer client-token-xyz")
	h.Set("X-Api-Key", "client-key-xyz")
	h.Set("Cookie", "session=client-cookie-xyz")
	h.Set("X-Auth-Token", "client-other-xyz")
	h.Set("Anthropic-Version", "2023-06-01")
	h.Set("Anthropic-Beta", "a-beta-2025")
	h.Set("X-Claude-Code-Session-Id", "s-1")
	h.Set("X-Stainless-Retry-Count", "0")
	h.Set("Content-Type", "application/json")
	h.Set("User-Agent", "claude-cli/2.1.330 (external, sdk-cli)")
	h.Set("Accept-Encoding", "gzip, br")
	h.Set("X-Hop", "1")
	h.Set("Connection", "X-Hop")
	return h
}

func TestTheKeyThatGoesUpIsTheFilesContentAndNoCredentialOfTheClient(t *testing.T) {
	rec := newRecorder(t, okMessage)
	in := start(t, rec.srv.URL, keyFile(t, "  \n"+testKey+"\n\t ", 0o600))
	body := `{"model":"m","max_tokens":1,"messages":[]}`
	resp := in.call(t, context.Background(), clientHeaders(), strings.NewReader(body))
	answer, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(answer) != `{"type":"message","content":[]}` {
		t.Fatalf("the answer is %d %q", resp.StatusCode, answer)
	}
	got := rec.only(t)
	if got.method != "POST" || got.uri != "/v1/messages?beta=true" || string(got.body) != body {
		t.Fatalf("the stand-in got %s %s %q", got.method, got.uri, got.body)
	}
	if v := got.header.Values("X-Api-Key"); len(v) != 1 || v[0] != testKey {
		t.Fatalf("the stand-in got x-api-key %q, want the file's content without its white space", v)
	}
	for _, name := range []string{"Authorization", "Cookie", "X-Auth-Token", service.ScopeHeader, "X-Hop"} {
		if v := got.header.Values(name); len(v) != 0 {
			t.Errorf("the stand-in got %s %q", name, v)
		}
	}
	// The transport writes Connection: close of its own, because each call
	// has a connection of its own.
	if v := got.header.Values("Connection"); len(v) != 1 || v[0] != "close" {
		t.Errorf("the stand-in got Connection %q, want close alone", v)
	}
	for _, name := range []string{"Anthropic-Version", "Anthropic-Beta", "X-Claude-Code-Session-Id", "X-Stainless-Retry-Count", "Content-Type", "User-Agent"} {
		if got.header.Get(name) != clientHeaders().Get(name) {
			t.Errorf("the stand-in got %s %q, want %q", name, got.header.Get(name), clientHeaders().Get(name))
		}
	}
	if v := got.header.Get("Accept-Encoding"); v != "identity" {
		t.Errorf("the stand-in got Accept-Encoding %q, want identity", v)
	}
	if got.host != strings.TrimPrefix(rec.srv.URL, "http://") {
		t.Errorf("the stand-in got Host %q", got.host)
	}
	if strings.Contains(in.log.String(), testKey) {
		t.Errorf("the log holds the key: %s", in.log)
	}
}

// noKey fails t when the log holds 7 bytes of the key in a row, or names the
// key file, and, unless the answer is the provider's, when the head of the
// answer or the answer does. It returns the answer.
func noKey(t *testing.T, in *instance, resp *http.Response, providers bool) string {
	t.Helper()
	var head bytes.Buffer
	resp.Header.Write(&head)
	answer, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
	texts := map[string]string{"the log": in.log.String()}
	if !providers {
		texts["the answer's head"] = head.String()
		texts["the answer"] = string(answer)
	}
	for where, text := range texts {
		for i := 0; i+7 <= len(testKey); i++ {
			if strings.Contains(text, testKey[i:i+7]) {
				t.Fatalf("%s holds a part of the key: %s", where, text)
			}
		}
		if strings.Contains(text, "main.key") {
			t.Fatalf("%s names the key file: %s", where, text)
		}
	}
	return string(answer)
}

// TestNoAnswerAndNoLogHoldsTheKey checks the errors and the log of the
// service. An answer of the provider passes unchanged: the service trusts the
// provider not to send the key back, and TestTheAnswerPassesUnchanged shows
// that an echo passes.
func TestNoAnswerAndNoLogHoldsTheKey(t *testing.T) {
	// Nothing listens on port 1. The port of a server that has closed is free,
	// and another process can take it before the call.
	const goneURL = "http://127.0.0.1:1"
	// malformed answers with a head that quotes the request's key where Go
	// reads it, so that an error of Go's quotes the key.
	malformed := func(head func(key string) string) func(t *testing.T) string {
		return func(t *testing.T) string {
			return rawStandIn(t, func(c net.Conn, r *http.Request) { io.WriteString(c, head(r.Header.Get("X-Api-Key"))) })
		}
	}
	cases := []struct {
		name     string
		upstream func(t *testing.T) string
		key      func(t *testing.T, p string)
		status   int
		errType  string
	}{
		{"the stand-in echoes the request's headers", func(t *testing.T) string { return newRecorder(t, echoHeaders(200)).srv.URL }, nil, 200, ""},
		{"the stand-in fails and echoes", func(t *testing.T) string { return newRecorder(t, echoHeaders(500)).srv.URL }, nil, 500, ""},
		{"the stand-in's status line holds the key", malformed(func(k string) string { return "HTTP/1.1 " + k + "\r\n\r\n" }), nil, 502, "api_error"},
		{"a line of the stand-in's head holds the key", malformed(func(k string) string { return "HTTP/1.1 200 OK\r\n" + k + "\r\n\r\n" }), nil, 502, "api_error"},
		{"the stand-in's length holds the key", malformed(func(k string) string { return "HTTP/1.1 200 OK\r\nContent-Length: " + k + "\r\n\r\n" }), nil, 502, "api_error"},
		{"the stand-in's encoding holds the key", malformed(func(k string) string { return "HTTP/1.1 200 OK\r\nTransfer-Encoding: " + k + "\r\n\r\n" }), nil, 502, "api_error"},
		{"the stand-in cannot be reached", func(*testing.T) string { return goneURL }, nil, 502, "api_error"},
		{"the key file is missing", nil, func(t *testing.T, p string) { must(t, os.Remove(p)) }, 500, "api_error"},
		{"the key file cannot be read", nil, func(t *testing.T, p string) { must(t, os.Chmod(p, 0o000)) }, 500, "api_error"},
		{"the key file can be read by others", nil, func(t *testing.T, p string) { must(t, os.Chmod(p, 0o644)) }, 500, "api_error"},
		{"the key file is empty", nil, func(t *testing.T, p string) { must(t, os.WriteFile(p, []byte(" \n"), 0o600)) }, 500, "api_error"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if os.Geteuid() == 0 && c.name == "the key file cannot be read" {
				t.Skip("root reads a file of mode 0")
			}
			upstream := newRecorder(t, okMessage).srv.URL
			if c.upstream != nil {
				upstream = c.upstream(t)
			}
			good := keyFile(t, testKey, 0o600)
			in := start(t, upstream, good)
			if c.key != nil {
				// The file changes after the start: the service reads it
				// at each call.
				c.key(t, good)
			}
			resp := in.call(t, context.Background(), clientHeaders(), strings.NewReader(`{"stream":false}`))
			status := resp.StatusCode
			answer := noKey(t, in, resp, c.errType == "")
			if status != c.status {
				t.Fatalf("the status is %d, want %d: %s", status, c.status, answer)
			}
			if c.errType != "" {
				var e apiError
				if err := json.Unmarshal([]byte(answer), &e); err != nil || e.Type != "error" || e.Error.Type != c.errType || e.Error.Message == "" {
					t.Fatalf("the answer %q is not an error of type %s in the provider's format", answer, c.errType)
				}
			}
			if strings.Count(in.log.String(), "msg=call") != 1 {
				t.Fatalf("the log has no one line for the call: %s", in.log)
			}
		})
	}
}

func TestTheRecordHasTheRealmTheStatusTheTimeTheBytesAndTheRequestID(t *testing.T) {
	rec := newRecorder(t, okMessage)
	in := start(t, rec.srv.URL, keyFile(t, testKey, 0o600))
	h := clientHeaders()
	h.Set(service.ScopeHeader, "/k3v9x2ma/p07dq4ze")
	resp := in.call(t, context.Background(), h, strings.NewReader("0123456789"))
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
	line := in.log.String()
	for _, want := range []string{"realm=/k3v9x2ma/p07dq4ze", "status=200", "bytes_up=10", "bytes_down=31", "request_id=req_test_1", "duration="} {
		if !strings.Contains(line, want) {
			t.Errorf("the record %q lacks %q", line, want)
		}
	}
	if strings.Count(line, "msg=call") != 1 {
		t.Errorf("the log has no one line for the call: %q", line)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for range 400 {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out")
}

func TestTheStatusTheHeadersAndTheErrorBodyOfTheProviderPass(t *testing.T) {
	for _, c := range []struct {
		status int
		header map[string]string
		body   string
	}{
		{429, map[string]string{"Retry-After": "2", "X-Should-Retry": "true", "Request-Id": "req_429", "Anthropic-Ratelimit-Requests-Remaining": "0"},
			`{"type":"error","error":{"type":"rate_limit_error","message":"rate limited"}}`},
		{529, map[string]string{"X-Should-Retry": "false", "Request-Id": "req_529"},
			`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`},
		{401, map[string]string{"Request-Id": "req_401"},
			`{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`},
	} {
		t.Run(fmt.Sprint(c.status), func(t *testing.T) {
			rec := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
				for k, v := range c.header {
					w.Header().Set(k, v)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(c.status)
				io.WriteString(w, c.body)
			})
			in := start(t, rec.srv.URL, keyFile(t, testKey, 0o600))
			resp := in.call(t, context.Background(), clientHeaders(), strings.NewReader("{}"))
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != c.status || string(b) != c.body {
				t.Fatalf("the answer is %d %q", resp.StatusCode, b)
			}
			for k, v := range c.header {
				if resp.Header.Get(k) != v {
					t.Errorf("%s is %q, want %q", k, resp.Header.Get(k), v)
				}
			}
		})
	}
}

func TestEventsPassAsTheProviderSendsThem(t *testing.T) {
	next := make(chan struct{})
	rec := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for i := range 3 {
			fmt.Fprintf(w, "event: ping\ndata: {\"n\":%d}\n\n", i)
			w.(http.Flusher).Flush()
			<-next
		}
	})
	in := start(t, rec.srv.URL, keyFile(t, testKey, 0o600))
	resp := in.call(t, context.Background(), clientHeaders(), strings.NewReader(`{"stream":true}`))
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)
	for i := range 3 {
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
		// The stand-in sends the next event only now: an event that the
		// service held would never arrive.
		next <- struct{}{}
	}
}

// partReader gives each part on its own, and waits on gate before each part
// but the first.
type partReader struct {
	parts [][]byte
	gate  chan struct{}
	i     int
}

func (p *partReader) Read(b []byte) (int, error) {
	if p.i == len(p.parts) {
		return 0, io.EOF
	}
	if p.i > 0 {
		<-p.gate
	}
	n := copy(b, p.parts[p.i])
	p.i++
	return n, nil
}

func TestTheBodyPassesAsItArrives(t *testing.T) {
	for _, known := range []bool{true, false} {
		t.Run(fmt.Sprintf("known length %v", known), func(t *testing.T) {
			first := make(chan []byte, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b := make([]byte, 5)
				io.ReadFull(r.Body, b)
				first <- b
				rest, _ := io.ReadAll(r.Body)
				w.Write(rest)
			}))
			defer srv.Close()
			in := start(t, srv.URL, keyFile(t, testKey, 0o600))
			gate := make(chan struct{})
			var body io.Reader = &partReader{parts: [][]byte{[]byte("first"), []byte("second")}, gate: gate}
			done := make(chan *http.Response, 1)
			go func() {
				req, _ := http.NewRequest("POST", "http://sealab/main.anthropic/Messages", body)
				if known {
					req.ContentLength = 11
				}
				resp, err := in.do(context.Background(), nil, readerOf(req))
				if err != nil {
					t.Error(err)
				}
				done <- resp
			}()
			select {
			case b := <-first:
				if string(b) != "first" {
					t.Fatalf("the stand-in got %q first", b)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the first part did not arrive before the second was sent")
			}
			close(gate)
			resp := <-done
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if string(b) != "second" {
				t.Fatalf("the answer is %q", b)
			}
		})
	}
}

// readerOf returns the body of req as a reader that keeps its length.
func readerOf(req *http.Request) io.Reader {
	if req.ContentLength > 0 {
		return &sized{req.Body, req.ContentLength}
	}
	return struct{ io.Reader }{req.Body}
}

// sized is a reader whose length http.NewRequest cannot see, and which do
// sends with that length through the Content-Length header.
type sized struct {
	io.Reader
	n int64
}

func TestALargeBodyPassesWhole(t *testing.T) {
	var got [sha256.Size]byte
	var n int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := sha256.New()
		n, _ = io.Copy(h, r.Body)
		copy(got[:], h.Sum(nil))
		w.Write([]byte("{}"))
	}))
	defer srv.Close()
	in := start(t, srv.URL, keyFile(t, testKey, 0o600))
	body := bytes.Repeat([]byte("0123456789abcdef"), 20<<20/16)
	resp := in.call(t, context.Background(), nil, bytes.NewReader(body))
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || n != int64(len(body)) || got != sha256.Sum256(body) {
		t.Fatalf("the stand-in got %d bytes, status %d", n, resp.StatusCode)
	}
}

func TestAClientThatGoesAwayEndsTheCallToTheProvider(t *testing.T) {
	ended := make(chan struct{})
	rec := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "event: ping\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(ended)
	})
	in := start(t, rec.srv.URL, keyFile(t, testKey, 0o600))
	ctx, cancel := context.WithCancel(context.Background())
	resp := in.call(t, ctx, nil, strings.NewReader("{}"))
	buf := make([]byte, 5)
	io.ReadFull(resp.Body, buf)
	cancel()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the call to the stand-in did not end")
	}
	waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
}

func TestTheServiceFollowsNoRedirect(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the service followed a redirect to %s", r.URL)
	}))
	defer other.Close()
	rec := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/v1/messages", http.StatusTemporaryRedirect)
	})
	in := start(t, rec.srv.URL, keyFile(t, testKey, 0o600))
	resp := in.call(t, context.Background(), nil, strings.NewReader("{}"))
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 502 || resp.Header.Get("Location") != "" || !strings.Contains(string(b), `"api_error"`) {
		t.Fatalf("the answer is %d %v %s", resp.StatusCode, resp.Header, b)
	}
}

func TestAnAnswerThatBreaksOffBreaksOffForTheClient(t *testing.T) {
	rec := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "event: message_start\ndata: {}\n\n")
		w.(http.Flusher).Flush()
		conn, _, _ := http.NewResponseController(w).Hijack()
		conn.Close()
	})
	in := start(t, rec.srv.URL, keyFile(t, testKey, 0o600))
	resp := in.call(t, context.Background(), nil, strings.NewReader("{}"))
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || err == nil || string(b) != "event: message_start\ndata: {}\n\n" {
		t.Fatalf("the answer is %d %q, error %v; want the first event and then an error", resp.StatusCode, b, err)
	}
	waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
	if !strings.Contains(in.log.String(), "the answer broke off") {
		t.Fatalf("the record does not say that the answer broke off: %s", in.log)
	}
}

func TestAnAnswerThatIsLateToBeginGetsAGatewayTimeout(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	rec := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	in := start(t, rec.srv.URL, keyFile(t, testKey, 0o600), func(c *inference.Config) {
		c.Provider.HeadTimeout = 100 * time.Millisecond
	})
	resp := in.call(t, context.Background(), nil, strings.NewReader("{}"))
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 504 || !strings.Contains(string(b), `"api_error"`) {
		t.Fatalf("the answer is %d %s", resp.StatusCode, b)
	}
}

func TestAnAnswerThatStopsMovingBreaksOff(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	rec := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "event: ping\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	in := start(t, rec.srv.URL, keyFile(t, testKey, 0o600), func(c *inference.Config) {
		c.Provider.Stillness = 100 * time.Millisecond
	})
	resp := in.call(t, context.Background(), nil, strings.NewReader("{}"))
	_, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err == nil {
		t.Fatal("an answer that stopped moving ended as complete")
	}
}

func TestAnEarlyAnswerOfTheProviderPasses(t *testing.T) {
	// The client goes on to send its body after the answer has begun, and
	// the provider sends the end of its answer only after that.
	sent := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Without it, Go's server reads the rest of the body before it
		// answers, and the client sends no more.
		w.Header().Set("Connection", "close")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(413)
		w.(http.Flusher).Flush()
		<-sent
		time.Sleep(50 * time.Millisecond)
		io.WriteString(w, `{"type":"error","error":{"type":"request_too_large","message":"too large"}}`)
	}))
	defer srv.Close()
	in := start(t, srv.URL, keyFile(t, testKey, 0o600))
	pr, pw := io.Pipe()
	defer pw.Close()
	go pw.Write(bytes.Repeat([]byte("x"), 64<<10))
	resp := in.call(t, context.Background(), nil, pr)
	go func() {
		pw.Write(bytes.Repeat([]byte("y"), 64<<10))
		close(sent)
	}()
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 413 || err != nil || !strings.Contains(string(b), "request_too_large") {
		t.Fatalf("the answer is %d %q, error %v", resp.StatusCode, b, err)
	}
	if resp.Header.Get("Connection") != "close" && !resp.Close {
		t.Fatal("an answer that leaves the body unread does not close the connection")
	}
}

func TestTheDescriptionNamesTheFormatAndHoldsNoKey(t *testing.T) {
	in := start(t, newRecorder(t, okMessage).srv.URL, keyFile(t, testKey, 0o600))
	h := service.Handler(in.svc.Services()...)
	d := servicetest.Check(t, h, "main.anthropic")
	if len(d.Endpoints) != 1 || d.Endpoints[0].Name != "Messages" || d.Endpoints[0].InputSchema != nil {
		t.Fatalf("the endpoints are %+v", d.Endpoints)
	}
	// A service of the host states its protocol in its own description,
	// and the Linker passes it into a listing.
	if d.Protocol != Protocol {
		t.Errorf("the description states the protocol %q, want %q", d.Protocol, Protocol)
	}
	text := d.Description + d.Endpoints[0].Description
	for _, want := range []string{"Anthropic Messages API", "server-sent events", "tooling", "not by hand"} {
		if !strings.Contains(text, want) {
			t.Errorf("the description lacks %q", want)
		}
	}
	// The relay is shared: the description says what it changes and where
	// the provider's own error format ends.
	for _, want := range []string{"Sealab-Realm", "status 101", "every redirect", "sealab's own error form"} {
		if !strings.Contains(text, want) {
			t.Errorf("the description lacks %q", want)
		}
	}
	if strings.Contains(text, "pass unchanged") {
		t.Error("the description says that the answer passes unchanged")
	}
	for _, bad := range []string{testKey, "main.key", "sealab.runner", "sealab.linker"} {
		if strings.Contains(text, bad) {
			t.Errorf("the description holds %q", bad)
		}
	}
	w := servicetest.Serve(h, "/", "GET", "/main.anthropic/Messages", "")
	if w.Code != 400 {
		t.Errorf("a GET of the endpoint gets %d", w.Code)
	}
	w = servicetest.Serve(h, "/", "POST", "/main.anthropic/messages", "")
	if w.Code != 404 {
		t.Errorf("a POST of another path gets %d", w.Code)
	}
}

// newAt makes a service of the kind key with the address upstream, and
// logs to log.
func newAt(t *testing.T, key, upstream string, log io.Writer) error {
	t.Helper()
	p, err := Provider(KindKey)
	if err != nil {
		t.Fatal(err)
	}
	_, err = inference.New(inference.Config{Name: "main.anthropic", KeyFile: key, Provider: p, Upstream: upstream, Log: slog.New(slog.NewTextHandler(log, nil))})
	return err
}

func TestAStandInIsLoggedAtTheStart(t *testing.T) {
	key := keyFile(t, testKey, 0o600)
	var log logBuffer
	if err := newAt(t, key, Origin, &log); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(log.String(), "insecure upstream") {
		t.Fatalf("the provider's own address is logged as a stand-in: %s", log.String())
	}
	if err := newAt(t, key, "http://127.0.0.1:9", &log); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "insecure upstream") || !strings.Contains(log.String(), "127.0.0.1:9") {
		t.Fatalf("the start with a stand-in logs %q", log.String())
	}
}

// The transport's dial is in TestTheTransportDialsOnlyItsHost, in package
// inference. A Host header of the caller does not move the call.
func TestTheServiceDialsOnlyItsHost(t *testing.T) {
	rec := newRecorder(t, okMessage)
	in := start(t, rec.srv.URL, keyFile(t, testKey, 0o600))
	h := clientHeaders()
	h.Set("Host", "other.example:443")
	resp := in.call(t, context.Background(), h, strings.NewReader("{}"))
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if got := rec.only(t).host; resp.StatusCode != 200 || got != strings.TrimPrefix(rec.srv.URL, "http://") {
		t.Fatalf("status %d, and the stand-in got Host %q", resp.StatusCode, got)
	}
}

func TestARequestIdThatHoldsARunOfTheKeyIsNotLogged(t *testing.T) {
	// testKey is "sk-test-not-a-key": 17 bytes. A key of fewer than 8 bytes
	// is a whole run: an id that holds all of it stays out of the record.
	for name, c := range map[string]struct {
		key, id, hidden string
		status          int
	}{
		"the first 12 bytes":          {testKey, testKey[:12], testKey[:12], 0},
		"the last 8 bytes":            {testKey, "req_" + testKey[len(testKey)-8:], testKey[len(testKey)-8:], 0},
		"8 from the middle":           {testKey, "x" + testKey[4:12] + "x", testKey[4:12], 0},
		"7 bytes":                     {testKey, "req_" + testKey[:7], "", 0},
		"no run":                      {testKey, "req_other_1", "", 0},
		"a whole key of 7 bytes":      {"sk-1234", "req_sk-1234", "sk-1234", 0},
		"6 bytes of a key of 7":       {"sk-1234", "req_sk-123", "", 0},
		"the first 12 bytes in a 401": {testKey, testKey[:12], testKey[:12], 401},
		"exactly 8 bytes":             {testKey, testKey[3:11], testKey[3:11], 0},
		"exactly 7 bytes":             {testKey, testKey[3:10], "", 0},
		"exactly a key of 7 bytes":    {"sk-1234", "sk-1234", "sk-1234", 0},
		"an ordinary id in a 401":     {testKey, "req_other_1", "", 401},
	} {
		rec := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Request-Id", c.id)
			if c.status != 0 {
				w.WriteHeader(c.status)
			}
			io.WriteString(w, `{"type":"message","content":[]}`)
		})
		in := start(t, rec.srv.URL, keyFile(t, c.key, 0o600))
		resp := in.call(t, context.Background(), clientHeaders(), strings.NewReader("{}"))
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
		var line string
		for _, l := range strings.Split(in.log.String(), "\n") {
			if strings.Contains(l, "msg=call") {
				line = l
			}
		}
		if got := resp.Header.Get("Request-Id"); got != c.id {
			t.Errorf("%s: the caller got %q, want %q", name, got, c.id)
		}
		if c.hidden == "" {
			if !strings.Contains(line, "request_id="+c.id+" ") {
				t.Errorf("%s: want request_id=%s in the call line: %s", name, c.id, line)
			}
			continue
		}
		if !strings.Contains(line, "request_id=? ") {
			t.Errorf("%s: want request_id=? in the call line: %s", name, line)
		}
		// No run of the key may stand anywhere in the line.
		n := min(8, len(c.key))
		for i := 0; i+n <= len(c.key); i++ {
			if strings.Contains(line, c.key[i:i+n]) {
				t.Errorf("%s: the call line holds %q of the key: %s", name, c.key[i:i+n], line)
			}
		}
	}
}
