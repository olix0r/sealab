package openai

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
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/inference"
	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

// testKey is made up. No test reads a real credential.
const testKey = "sk-test-not-a-key"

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

// keyFile writes content to a new file of mode 0600 in a new directory of
// mode 0700, which the service needs.
func keyFile(t *testing.T, content string) string {
	t.Helper()
	dir, err := os.MkdirTemp(t.TempDir(), "key")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "main.key")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

type instance struct {
	key    string
	socket string
	log    *logBuffer
	svc    *inference.Service
}

func start(t *testing.T, upstream string) *instance {
	t.Helper()
	return startWith(t, upstream, 0)
}

// startWith starts the service with a bound of calls at once; zero is the default.
func startWith(t *testing.T, upstream string, maxCalls int) *instance {
	t.Helper()
	return startProvider(t, upstream, maxCalls, testProvider(t))
}

// testProvider is the provider of a service with the setting of the command,
// auto.
func testProvider(t *testing.T) inference.Provider {
	t.Helper()
	p, err := Provider(KindAuto, nil)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// startProvider is startWith with a provider of the test's own.
func startProvider(t *testing.T, upstream string, maxCalls int, provider inference.Provider) *instance {
	t.Helper()
	return startFile(t, upstream, maxCalls, provider, testKey+"\n")
}

// startFile is startProvider with the content of the key file.
func startFile(t *testing.T, upstream string, maxCalls int, provider inference.Provider, content string) *instance {
	t.Helper()
	key := keyFile(t, content)
	log := &logBuffer{}
	s, err := inference.New(inference.Config{
		Name:     "main.openai",
		KeyFile:  key,
		Provider: provider,
		Upstream: upstream,
		MaxCalls: maxCalls,
		Log:      slog.New(slog.NewTextHandler(log, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return &instance{key: key, socket: servicetest.Listen(t, service.Handler(s.Services()...)), log: log, svc: s}
}

func (in *instance) call(t *testing.T, ctx context.Context, header http.Header, body string) *http.Response {
	t.Helper()
	return in.callURL(t, ctx, "http://sealab/main.openai/Responses", header, body)
}

// callURL is call to the address url.
func (in *instance) callURL(t *testing.T, ctx context.Context, url string, header http.Header, body string) *http.Response {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", in.socket)
		},
		DisableKeepAlives:  true,
		DisableCompression: true,
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	req.Header.Set(service.ScopeHeader, "/ab/cd")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("the call: %v", err)
	}
	return resp
}

type seen struct {
	method, uri string
	header      http.Header
	body        string
}

// standIn is a stand-in of the provider that records each request.
func standIn(t *testing.T, answer http.HandlerFunc) (*httptest.Server, func() []seen) {
	t.Helper()
	var mu sync.Mutex
	var got []seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, seen{r.Method, r.RequestURI, r.Header.Clone(), string(b)})
		mu.Unlock()
		answer(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []seen {
		mu.Lock()
		defer mu.Unlock()
		return append([]seen(nil), got...)
	}
}

// codexHeaders are the headers of the request that Codex CLI 0.172.0 sends,
// with the caller's credentials added.
func codexHeaders() http.Header {
	h := http.Header{}
	for k, v := range map[string]string{
		"X-Codex-Beta-Features": "remote_compaction_v2",
		"X-Codex-Window-Id":     "01a21ba0:0",
		"X-Codex-Turn-Metadata": `{"turn_id":"t","request_kind":"turn"}`,
		"X-Client-Request-Id":   "01a21ba0",
		"Session-Id":            "01a21ba0",
		"Thread-Id":             "01a21ba0",
		"Accept":                "text/event-stream",
		"Content-Type":          "application/json",
		"Originator":            "codex_exec",
		"User-Agent":            "codex_exec/0.172.0",
		"Accept-Encoding":       "zstd,gzip",
		"Authorization":         "Bearer client-placeholder",
		"X-Api-Key":             "client-key-xyz",
		"Cookie":                "session=client-cookie-xyz",
		"X-Auth-Token":          "client-other-xyz",
	} {
		h.Set(k, v)
	}
	return h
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

func TestTheCallersCredentialsAreRemovedAndTheKeyIsSet(t *testing.T) {
	srv, got := standIn(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"resp_1"}`)
	})
	in := start(t, srv.URL)
	body := `{"model":"gpt-5.5","stream":false}`
	resp := in.call(t, context.Background(), codexHeaders(), body)
	answer, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(answer) != `{"id":"resp_1"}` {
		t.Fatalf("the answer is %d %q", resp.StatusCode, answer)
	}
	reqs := got()
	if len(reqs) != 1 {
		t.Fatalf("the stand-in got %d requests", len(reqs))
	}
	r := reqs[0]
	if r.method != "POST" || r.uri != "/v1/responses" || r.body != body {
		t.Fatalf("the stand-in got %s %s %q", r.method, r.uri, r.body)
	}
	if v := r.header.Values("Authorization"); len(v) != 1 || v[0] != "Bearer "+testKey {
		t.Errorf("the stand-in got Authorization %q, want the key as a bearer", v)
	}
	for _, name := range []string{"X-Api-Key", "Cookie", "X-Auth-Token", service.ScopeHeader} {
		if v := r.header.Values(name); len(v) != 0 {
			t.Errorf("the stand-in got %s %q", name, v)
		}
	}
	// Every other header of Codex's request passes.
	for name, v := range codexHeaders() {
		if inference.IsCredential(name) || name == "Accept-Encoding" {
			continue
		}
		if r.header.Get(name) != v[0] {
			t.Errorf("the stand-in got %s %q, want %q", name, r.header.Get(name), v[0])
		}
	}
}

func TestNoHeaderOfCodexThatTheProviderNeedsIsACredential(t *testing.T) {
	for _, name := range []string{"x-codex-beta-features", "x-codex-window-id", "x-codex-turn-metadata", "x-codex-turn-state",
		"x-client-request-id", "session-id", "thread-id", "accept", "content-type", "originator", "user-agent", "accept-encoding",
		"x-request-id", "openai-model", "x-reasoning-included", "x-models-etag", "retry-after", "content-encoding"} {
		if inference.IsCredential(name) {
			t.Errorf("the rule of a credential removes %s", name)
		}
	}
}

func TestEventsPassAsTheyArriveAndAreNotHeld(t *testing.T) {
	const wait = 5 * time.Second
	next := make(chan struct{})
	srv, _ := standIn(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for i := range 3 {
			fmt.Fprintf(w, "event: response.output_text.delta\ndata: {\"n\":%d}\n\n", i)
			w.(http.Flusher).Flush()
			select {
			case <-next:
			case <-r.Context().Done():
				return
			}
		}
	})
	in := start(t, srv.URL)
	resp := in.call(t, context.Background(), codexHeaders(), `{"stream":true}`)
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)
	for i := range 3 {
		got := make(chan string, 1)
		go func() {
			var event string
			for {
				line, err := br.ReadString('\n')
				if err != nil {
					got <- fmt.Sprintf("error: %v", err)
					return
				}
				event += line
				if line == "\n" {
					got <- event
					return
				}
			}
		}()
		want := fmt.Sprintf("event: response.output_text.delta\ndata: {\"n\":%d}\n\n", i)
		select {
		case event := <-got:
			if event != want {
				t.Fatalf("event %d is %q, want %q", i, event, want)
			}
		case <-time.After(wait):
			t.Fatalf("event %d did not arrive within %v: the service holds the answer", i, wait)
		}
		// The stand-in sends the next event only now: an event that the
		// service held would never arrive.
		select {
		case next <- struct{}{}:
		case <-time.After(wait):
			t.Fatalf("the stand-in did not ask for event %d within %v", i+1, wait)
		}
	}
}

func TestAnErrorOfTheProviderPassesWithItsStatus(t *testing.T) {
	const body = `{"error":{"message":"Rate limit reached","type":"requests","param":null,"code":"rate_limit_exceeded"}}`
	srv, _ := standIn(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "2")
		w.Header().Set("X-Request-Id", "req_429")
		w.WriteHeader(429)
		io.WriteString(w, body)
	})
	in := start(t, srv.URL)
	resp := in.call(t, context.Background(), codexHeaders(), "{}")
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 429 || string(b) != body || resp.Header.Get("Retry-After") != "2" || resp.Header.Get("X-Request-Id") != "req_429" {
		t.Fatalf("the answer is %d %q %v", resp.StatusCode, b, resp.Header)
	}
	waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
	for _, want := range []string{"status=429", "request_id=req_429", "realm=/ab/cd", "bytes_up=2", "duration="} {
		if !strings.Contains(in.log.String(), want) {
			t.Errorf("the record %q lacks %q", in.log.String(), want)
		}
	}
}

func TestACompressedAnswerPassesAsItCame(t *testing.T) {
	gz := "\x1f\x8b\x08\x00not-really-gzip"
	srv, _ := standIn(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		io.WriteString(w, gz)
	})
	in := start(t, srv.URL)
	resp := in.call(t, context.Background(), codexHeaders(), "{}")
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.Header.Get("Content-Encoding") != "gzip" || string(b) != gz {
		t.Fatalf("the answer is %v %q", resp.Header, b)
	}
}

func TestTheServicesOwnErrorHasTheFormatOfTheProvider(t *testing.T) {
	for _, c := range []struct {
		name   string
		status int
		typ    string
		cause  func(t *testing.T) *http.Response
	}{
		{"a key file that is gone", 500, "server_error", func(t *testing.T) *http.Response {
			srv, _ := standIn(t, func(w http.ResponseWriter, r *http.Request) {})
			in := start(t, srv.URL)
			if err := os.Remove(in.key); err != nil {
				t.Fatal(err)
			}
			return in.call(t, context.Background(), codexHeaders(), "{}")
		}},
		{"a call above --max-calls", 429, "rate_limit_error", func(t *testing.T) *http.Response {
			held := make(chan struct{})
			srv, _ := standIn(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, "event: ping\n\n")
				w.(http.Flusher).Flush()
				<-held
			})
			t.Cleanup(func() { close(held) })
			in := startWith(t, srv.URL, 1)
			first := in.call(t, context.Background(), codexHeaders(), "{}")
			t.Cleanup(func() { first.Body.Close() })
			io.ReadFull(first.Body, make([]byte, 5))
			return in.call(t, context.Background(), codexHeaders(), "{}")
		}},
		{"a provider that cannot be reached", 502, "server_error", func(t *testing.T) *http.Response {
			return start(t, "http://127.0.0.1:1").call(t, context.Background(), codexHeaders(), "{}")
		}},
		{"an answer that is late to begin", 504, "server_error", func(t *testing.T) *http.Response {
			srv, _ := standIn(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
			p := testProvider(t)
			p.HeadTimeout = 100 * time.Millisecond
			return startProvider(t, srv.URL, 0, p).call(t, context.Background(), codexHeaders(), "{}")
		}},
		{"a call with a query", 400, "invalid_request_error", func(t *testing.T) *http.Response {
			srv, _ := standIn(t, func(w http.ResponseWriter, r *http.Request) {})
			return start(t, srv.URL).callURL(t, context.Background(), "http://sealab/main.openai/Responses?api-version=1", codexHeaders(), "{}")
		}},
		{"a body that breaks off", 400, "invalid_request_error", func(t *testing.T) *http.Response {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.Copy(io.Discard, r.Body); <-r.Context().Done() }))
			t.Cleanup(srv.Close)
			in := start(t, srv.URL)
			conn, err := net.Dial("unix", in.socket)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { conn.Close() })
			// The second chunk has no valid size, so the body fails and the connection stays open.
			fmt.Fprintf(conn, "POST /main.openai/Responses HTTP/1.1\r\nHost: sealab\r\n%s: /ab/cd\r\nTransfer-Encoding: chunked\r\n\r\n5\r\nhello\r\nzz\r\n", service.ScopeHeader)
			resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				t.Fatal(err)
			}
			return resp
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			resp := c.cause(t)
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != c.status {
				t.Fatalf("the status is %d, want %d: %q", resp.StatusCode, c.status, b)
			}
			// Each member is checked by itself: the order of the members is no part of the format.
			var top map[string]json.RawMessage
			if err := json.Unmarshal(b, &top); err != nil || len(top) != 1 || top["error"] == nil {
				t.Fatalf("the body is %q, want one member, error: %v", b, err)
			}
			var member map[string]json.RawMessage
			if err := json.Unmarshal(top["error"], &member); err != nil || len(member) != 4 {
				t.Fatalf("error is %q, want four members: %v", top["error"], err)
			}
			var message, typ string
			if json.Unmarshal(member["message"], &message) != nil || message == "" {
				t.Errorf("message is %q", member["message"])
			}
			if json.Unmarshal(member["type"], &typ) != nil || typ != c.typ {
				t.Errorf("type is %q, want %q", member["type"], c.typ)
			}
			// The provider writes null, not an absent member.
			for _, name := range []string{"param", "code"} {
				if v, ok := member[name]; !ok || string(v) != "null" {
					t.Errorf("%s is %q, want null", name, v)
				}
			}
			if strings.Contains(string(b), testKey) {
				t.Fatalf("the error holds the key: %q", b)
			}
		})
	}
}

// The Linker ends a call that is still for 15 minutes, and Codex gives up on
// a stream after 5. This test holds the two values. The test of the service's
// own error gives the provider a short bound for the 504.
func TestTheBoundsOfTimeLieBetweenCodexAndTheLinker(t *testing.T) {
	p := testProvider(t)
	for name, d := range map[string]time.Duration{"head": p.HeadTimeout, "stillness": p.Stillness} {
		if d <= 5*time.Minute || d >= 15*time.Minute {
			t.Errorf("the %s bound is %v", name, d)
		}
	}
}

func TestAClientThatGoesAwayEndsTheCallToTheProvider(t *testing.T) {
	ended := make(chan struct{})
	srv, _ := standIn(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "event: ping\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(ended)
	})
	in := start(t, srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	resp := in.call(t, ctx, nil, "{}")
	io.ReadFull(resp.Body, make([]byte, 5))
	cancel()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the call to the stand-in did not end")
	}
}

func TestAMethodOrAPathThatIsNotTheEndpointIsRefused(t *testing.T) {
	srv, got := standIn(t, func(w http.ResponseWriter, r *http.Request) {})
	in := start(t, srv.URL)
	h := service.Handler(in.svc.Services()...)
	if w := servicetest.Serve(h, "/", "GET", "/main.openai/Responses", ""); w.Code != 400 {
		t.Errorf("a GET of the endpoint gets %d", w.Code)
	}
	for _, p := range []string{"/main.openai/responses", "/main.openai/Messages", "/main.openai/Responses/x"} {
		if w := servicetest.Serve(h, "/", "POST", p, ""); w.Code != 404 {
			t.Errorf("a POST of %s gets %d", p, w.Code)
		}
	}
	if n := len(got()); n != 0 {
		t.Errorf("the stand-in got %d requests", n)
	}
}

func TestNoErrorAndNoLogLineHoldsTheKey(t *testing.T) {
	// The provider is unreachable, so the answer is the service's own.
	in := start(t, "http://127.0.0.1:1")
	resp := in.call(t, context.Background(), codexHeaders(), "{}")
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
	if resp.StatusCode != 502 {
		t.Fatalf("status %d, want 502 for an unreachable provider", resp.StatusCode)
	}
	if all := string(b) + in.log.String(); strings.Contains(all, testKey) || strings.Contains(all, "main.key") {
		t.Errorf("an answer or the log holds the key: %s", all)
	}
}

func TestTheDescriptionStatesTheProtocolAndOneEndpoint(t *testing.T) {
	in := start(t, "http://127.0.0.1:1")
	d := servicetest.Check(t, service.Handler(in.svc.Services()...), "main.openai")
	if d.Protocol != "openai.com/responses/v1" || len(d.Endpoints) != 1 || d.Endpoints[0].Name != "Responses" {
		t.Fatalf("the description is %+v", d)
	}
	text := d.Description + d.Endpoints[0].Description
	if !strings.Contains(text, "Responses API") || strings.Contains(text, testKey) {
		t.Errorf("the description is %q", text)
	}
	// The sentences that state the query and the one operation of the service.
	for _, want := range []string{"The call has no query", "a new response only", "sealab's own error form"} {
		if !strings.Contains(text, want) {
			t.Errorf("the description lacks %q", want)
		}
	}
}

// accountSpellings are the headers by which a caller selects the account that a
// key is used with, in the spellings that a server reads as the same name.
var accountSpellings = []string{
	"OpenAI-Organization", "OpenAI-Project", "ChatGPT-Account-Id",
	"openai-organization", "OPENAI-PROJECT", "chatgpt-account-id",
	"OpenAI_Organization", "openai_project", "ChatGPT_Account_ID",
	"X-OpenAI-Account-Routing-Override", "x-openai-fedramp", "X_OpenAI_Fedramp", "x_openai_account_routing_override",
}

func TestAHeaderThatSelectsAnAccountIsRemoved(t *testing.T) {
	srv, got := standIn(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "{}") })
	in := start(t, srv.URL)
	h := codexHeaders()
	for _, name := range accountSpellings {
		// Set would canonicalize the name: the map keeps each spelling.
		h[name] = []string{"org-chosen-by-the-caller"}
	}
	resp := in.call(t, context.Background(), h, "{}")
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	reqs := got()
	if len(reqs) != 1 {
		t.Fatalf("the stand-in got %d requests", len(reqs))
	}
	for name, v := range reqs[0].header {
		n := strings.ReplaceAll(strings.ToLower(name), "_", "-")
		if slices.Contains(accountNames, n) {
			t.Errorf("the stand-in got %s %q", name, v)
		}
	}
	// The headers of Codex that the provider needs still pass.
	for name, v := range codexHeaders() {
		if inference.IsCredential(name) || name == "Accept-Encoding" {
			continue
		}
		if reqs[0].header.Get(name) != v[0] {
			t.Errorf("the stand-in got %s %q, want %q", name, reqs[0].header.Get(name), v[0])
		}
	}
	if v := reqs[0].header.Values("Authorization"); len(v) != 1 || v[0] != "Bearer "+testKey {
		t.Errorf("the stand-in got Authorization %q", v)
	}
}

func TestARequestIdThatHoldsTheKeyIsNotLogged(t *testing.T) {
	for _, id := range []string{testKey, "req_" + testKey + "_x"} {
		srv, _ := standIn(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Request-Id", id)
			io.WriteString(w, "{}")
		})
		in := start(t, srv.URL)
		resp := in.call(t, context.Background(), codexHeaders(), "{}")
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
		if strings.Contains(in.log.String(), testKey) {
			t.Errorf("the id %q: the log holds the key: %s", id, in.log)
		}
		if !strings.Contains(in.log.String(), "request_id=?") {
			t.Errorf("the id %q: the log does not mark the id as unknown: %s", id, in.log)
		}
		// The answer passes as it came.
		if resp.Header.Get("X-Request-Id") != id {
			t.Errorf("the caller got the id %q, want %q", resp.Header.Get("X-Request-Id"), id)
		}
	}
}

func TestACallWithAQueryIsRefused(t *testing.T) {
	srv, got := standIn(t, func(w http.ResponseWriter, r *http.Request) {})
	in := start(t, srv.URL)
	for _, q := range []string{"?x=1", "?"} {
		resp := in.callURL(t, context.Background(), "http://sealab/main.openai/Responses"+q, codexHeaders(), "{}")
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Errorf("a call with %q gets %d, want 400", q, resp.StatusCode)
		}
	}
	if n := len(got()); n != 0 {
		t.Errorf("the stand-in got %d requests", n)
	}
}

// accountNames are the names, lower-case and with "-", of the headers by which
// a caller selects an account or the route of one.
var accountNames = []string{"openai-organization", "openai-project", "chatgpt-account-id", "x-openai-account-routing-override", "x-openai-fedramp"}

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
		srv, _ := standIn(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Request-Id", c.id)
			if c.status != 0 {
				w.WriteHeader(c.status)
			}
			io.WriteString(w, "{}")
		})
		in := startFile(t, srv.URL, 0, testProvider(t), c.key+"\n")
		resp := in.call(t, context.Background(), codexHeaders(), "{}")
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
		var line string
		for _, l := range strings.Split(in.log.String(), "\n") {
			if strings.Contains(l, "msg=call") {
				line = l
			}
		}
		if got := resp.Header.Get("X-Request-Id"); got != c.id {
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
