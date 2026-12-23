package inference

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

// testKey is made up. No test reads a real credential.
const testKey = "sk-test-not-a-key"

// keyDir makes a new directory of mode 0700 and returns its path. t.TempDir
// gives mode 0755, which the service refuses for the directory of a key.
func keyDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(t.TempDir(), "key")
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// keyFile writes content to a new file of the given mode, in a new directory
// of mode 0700, and returns its path.
func keyFile(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	p := keyDir(t) + "/main.key"
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

// origin is the address of testProvider.
const origin = "https://provider.example"

// testProvider has every part that New checks. No test of this package makes
// a call through it: packages anthropic and openai test the relay through
// their providers.
func testProvider() Provider {
	return Provider{
		Origin:        origin,
		Endpoints:     []Endpoint{{Name: "Call", Path: "/v1/call"}},
		RequestID:     "Request-Id",
		HeadTimeout:   time.Minute,
		Stillness:     time.Minute,
		SetCredential: func(http.Header, []byte) *Refusal { return nil },
		WriteError:    func(w http.ResponseWriter, f Failure) int64 { w.WriteHeader(f.Status); return 0 },
	}
}

func TestNewRefusesAProviderThatLacksAPart(t *testing.T) {
	key := keyFile(t, testKey, 0o600)
	for name, lack := range map[string]func(*Provider){
		"origin":        func(p *Provider) { p.Origin = "" },
		"origin's form": func(p *Provider) { p.Origin = origin + "/v1" },
		"endpoint":      func(p *Provider) { p.Endpoints = nil },
		"path":          func(p *Provider) { p.Endpoints = []Endpoint{{Name: "Call", Path: "v1/call"}} },
		"name":          func(p *Provider) { p.Endpoints = []Endpoint{{Path: "/v1/call"}} },
		"distinct name": func(p *Provider) { p.Endpoints = []Endpoint{{Name: "Call", Path: "/a"}, {Name: "Call", Path: "/b"}} },
		"request id":    func(p *Provider) { p.RequestID = "" },
		"head timeout":  func(p *Provider) { p.HeadTimeout = 0 },
		"stillness":     func(p *Provider) { p.Stillness = 0 },
		"credential":    func(p *Provider) { p.SetCredential = nil },
		"error format":  func(p *Provider) { p.WriteError = nil },
	} {
		p := testProvider()
		lack(&p)
		if _, err := New(Config{Name: "main.anthropic", KeyFile: key, Provider: p, Upstream: origin, Log: slog.New(slog.DiscardHandler)}); err == nil {
			t.Errorf("a provider without its %s serves", name)
		}
	}
	if _, err := New(Config{Name: "main.anthropic", KeyFile: key, Provider: testProvider(), Upstream: origin, Log: slog.New(slog.DiscardHandler)}); err != nil {
		t.Fatal(err)
	}
}

func TestTheTransportDialsOnlyItsHost(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	s, err := New(Config{Name: "main.anthropic", KeyFile: keyFile(t, testKey, 0o600), Provider: testProvider(), Upstream: srv.URL, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.transport.Proxy != nil {
		t.Fatal("the transport has a proxy")
	}
	if s.transport.ResponseHeaderTimeout != time.Minute || s.stillness != time.Minute {
		t.Fatalf("the bounds of time are %v and %v, not the provider's", s.transport.ResponseHeaderTimeout, s.stillness)
	}
	// Whatever address the transport asks for, the dial goes to the
	// configured host.
	conn, err := s.transport.DialContext(context.Background(), "tcp", "198.51.100.1:443")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if got := conn.RemoteAddr().String(); got != strings.TrimPrefix(srv.URL, "http://") {
		t.Fatalf("the dial went to %s", got)
	}
}

// The rule is the same for every provider. Each provider's package checks the
// headers of its own format against it.
func TestACredentialIsKnownByItsName(t *testing.T) {
	for name, want := range map[string]bool{
		"Authorization":        true,
		"Proxy-Authorization":  true,
		"X-Api-Key":            true,
		"X-Api_Key":            true,
		"x_api_key":            true,
		"Apikey":               true,
		"Cookie":               true,
		"X-Auth-Token":         true,
		"X-Session-Token":      true,
		"X_Session_Token":      true,
		"Private-Token":        true,
		"Token":                true,
		"X-Amz-Security-Token": true,
		"X-Client-Secret":      true,
		"X-Password":           true,
		"X-Credential":         true,
		"X-Signature":          true,
		"X-Hub-Signature-256":  true,
		"X-Token-Count":        false,
		"X-Max-Tokens":         false,
		"Content-Type":         false,
		"User-Agent":           false,
		"Accept-Encoding":      false,
	} {
		if got := IsCredential(name); got != want {
			t.Errorf("IsCredential(%q) is %v, want %v", name, got, want)
		}
	}
}

func TestTheServiceRefusesAKeyFileOfAnotherMode(t *testing.T) {
	for _, mode := range []os.FileMode{0o700, 0o500, 0o640, 0o604, 0o600 | os.ModeSetuid, 0o600 | os.ModeSticky} {
		p := keyFile(t, testKey, mode)
		_, err := ReadKey(p)
		if err == nil || strings.Contains(err.Error(), testKey) {
			t.Errorf("mode %v: the error is %v", mode, err)
		}
	}
	for _, mode := range []os.FileMode{0o600, 0o400} {
		if _, err := ReadKey(keyFile(t, testKey, mode)); err != nil {
			t.Errorf("mode %v: %v", mode, err)
		}
	}
}

func TestTheServiceFollowsNoLinkToTheKeyFile(t *testing.T) {
	good := keyFile(t, testKey, 0o600)
	link := good + ".link"
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadKey(link); err == nil {
		t.Fatal("a link to the key file serves")
	}
}

func TestTheServiceDoesNotWaitOnAFIFO(t *testing.T) {
	p := keyFile(t, "", 0o600)
	os.Remove(p)
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Skip("no FIFO here:", err)
	}
	done := make(chan error, 1)
	go func() { _, err := ReadKey(p); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a FIFO serves as the key file")
		}
	case <-time.After(3 * time.Second):
		// A writer ends the open that waits, so that the test ends.
		if f, err := os.OpenFile(p, os.O_WRONLY, 0); err == nil {
			f.Close()
		}
		t.Fatal("the check of a FIFO waits for a writer")
	}
}

func TestTheBoundsHaveTheirDefaults(t *testing.T) {
	key := keyFile(t, testKey, 0o600)
	s, err := New(Config{Provider: testProvider(), Name: "main.anthropic", KeyFile: key, Upstream: origin, Log: slog.New(slog.DiscardHandler)})
	if err != nil || s.maxCalls != 64 || s.maxCallsPerRealm != 16 {
		t.Fatalf("the bounds are %d and %d, error %v", s.maxCalls, s.maxCallsPerRealm, err)
	}
	if _, err := New(Config{Provider: testProvider(), Name: "main.anthropic", KeyFile: key, Upstream: origin, MaxCalls: -1, Log: slog.New(slog.DiscardHandler)}); err == nil {
		t.Fatal("a bound below 0 serves")
	}
}

func TestNewRefusesAKeyFileThatTheGroupOrOthersCanRead(t *testing.T) {
	for _, mode := range []os.FileMode{0o644, 0o640, 0o604} {
		p := keyFile(t, testKey, mode)
		_, err := New(Config{Provider: testProvider(), Name: "main.anthropic", KeyFile: p, Upstream: origin, Log: slog.New(slog.DiscardHandler)})
		if err == nil {
			t.Fatalf("mode %04o: no error", mode)
		}
		if want := fmt.Sprintf("%04o", mode); !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), testKey) {
			t.Fatalf("mode %04o: the error %q does not name the mode, or holds the key", mode, err)
		}
	}
	for _, mode := range []os.FileMode{0o600, 0o400} {
		if _, err := New(Config{Provider: testProvider(), Name: "main.anthropic", KeyFile: keyFile(t, testKey, mode), Upstream: origin, Log: slog.New(slog.DiscardHandler)}); err != nil {
			t.Fatalf("mode %04o: %v", mode, err)
		}
	}
}

func TestNewChecksTheNameAndTheAddress(t *testing.T) {
	key := keyFile(t, testKey, 0o600)
	for _, c := range []struct{ name, upstream string }{
		{"main.", origin},
		{"sealab..main", origin},
		{"main.anthropic/x", origin},
		{"9sealab", origin},
		{"main.anthropic", "ftp://provider.example"},
		{"main.anthropic", "https://provider.example/v1"},
		{"main.anthropic", "https://u:p@provider.example"},
		{"main.anthropic", "https://provider.example?x=1"},
		{"main.anthropic", "https://"},
	} {
		if _, err := New(Config{Provider: testProvider(), Name: c.name, KeyFile: key, Upstream: c.upstream, Log: slog.New(slog.DiscardHandler)}); err == nil {
			t.Errorf("%q at %q: no error", c.name, c.upstream)
		}
	}
}

// tcpPair returns the two ends of a new TCP connection.
func tcpPair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	a, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	b, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close(); b.Close() })
	return a, b
}

func TestTheConnectionToTheProviderReadsNothingBeforeTheRequest(t *testing.T) {
	a, b := tcpPair(t)
	io.WriteString(b, "HTTP/1.1 200 OK\r\nLEAK-"+testKey)
	pc := newProviderConn(a)
	got := make(chan string, 1)
	go func() {
		buf := make([]byte, 64)
		n, _ := pc.Read(buf)
		got <- string(buf[:n])
	}()
	select {
	case g := <-got:
		t.Fatalf("a read before the request gave %q", g)
	case <-time.After(100 * time.Millisecond):
	}
	io.WriteString(pc, "POST /v1/call HTTP/1.1\r\n")
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("a read after the request does not return")
	}

	// A read that waits for the request ends when the connection closes.
	c, _ := tcpPair(t)
	pc = newProviderConn(c)
	failed := make(chan error, 1)
	go func() {
		_, err := pc.Read(make([]byte, 1))
		failed <- err
	}()
	pc.Close()
	select {
	case err := <-failed:
		if err == nil {
			t.Fatal("a read of a closed connection did not fail")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a read of a closed connection waits")
	}
}

// noKeyProvider is testProvider with no rule of a credential: the provider of
// a service that holds no key.
func noKeyProvider() Provider {
	p := testProvider()
	p.SetCredential = nil
	return p
}

func TestAServiceWithNoKeyFileSendsNoCredential(t *testing.T) {
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		got = r.Header.Clone()
		io.WriteString(w, "{}")
	}))
	defer srv.Close()
	s, err := New(Config{Name: "main.llama", Provider: noKeyProvider(), Upstream: srv.URL, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	req := servicetest.NewRequest("/ab/cd", "POST", "/main.llama/Call", "{}")
	req.Header.Set("X-Api-Key", "client-key-xyz")
	req.Header.Set("Authorization", "Bearer client-token-xyz")
	w := httptest.NewRecorder()
	service.Handler(s.Services()...).ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("the answer is %d %s", w.Code, w.Body.String())
	}
	if got == nil {
		t.Fatal("the call did not reach the provider")
	}
	for _, name := range []string{"X-Api-Key", "Authorization"} {
		if v := got.Values(name); len(v) != 0 {
			t.Errorf("the provider got %s: %q", name, v)
		}
	}
}

func TestNewTakesAnEmptyKeyFileOnlyWithAProviderThatHasNoRule(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	if _, err := New(Config{Name: "main.llama", Provider: testProvider(), Upstream: origin, Log: log}); err == nil {
		t.Error("a provider with a rule of a credential serves with no key file")
	}
	if _, err := New(Config{Name: "main.llama", KeyFile: keyFile(t, testKey, 0o600), Provider: noKeyProvider(), Upstream: origin, Log: log}); err == nil {
		t.Error("a provider with no rule of a credential serves with a key file")
	}
	p := noKeyProvider()
	p.Account = &Account{Origin: origin, MaxFile: maxKeyFile, Holds: func([]byte) bool { return false }, SetCredential: func(http.Header, []byte) (string, *Refusal) { return "", nil }}
	if _, err := New(Config{Name: "main.llama", Provider: p, Upstream: origin, Log: log}); err == nil {
		t.Error("a provider with an account serves with no key file")
	}
	// An account can be the only credential of a provider.
	p.Account.Holds = func([]byte) bool { return true }
	if _, err := New(Config{Name: "main.llama", KeyFile: keyFile(t, testKey, 0o600), Provider: p, Upstream: origin, Log: log}); err != nil {
		t.Errorf("a provider with an account alone: %v", err)
	}
}

func TestARequestIDStaysWhenTheServiceHasNoKey(t *testing.T) {
	if got := requestID("req_1", nil); got != "req_1" {
		t.Errorf("requestID(req_1, nil) = %q", got)
	}
	if got := requestID("req 1", nil); got != "?" {
		t.Errorf("an id with a space is %q, want ?", got)
	}
}

// The record of a call has the trace of the call and the span that it is
// below, from the one trace context that arrived, so that one id joins it to
// the Linker's line of the same call.
func TestTheRecordOfACallHasTheTraceThatArrived(t *testing.T) {
	const trace, span = "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		io.WriteString(w, "{}")
	}))
	defer srv.Close()
	for name, c := range map[string]struct {
		values []string
		want   bool
	}{
		"one valid context": {[]string{"00-" + trace + "-" + span + "-01"}, true},
		"no context":        {nil, false},
		"junk":              {[]string{"junk"}, false},
		"another version":   {[]string{"01-" + trace + "-" + span + "-01"}, false},
		"two contexts":      {[]string{"00-" + trace + "-" + span + "-01", "00-" + trace + "-" + span + "-01"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			var log bytes.Buffer
			s, err := New(Config{Name: "main.llama", Provider: noKeyProvider(), Upstream: srv.URL, Log: slog.New(slog.NewTextHandler(&log, nil))})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			req := servicetest.NewRequest("/ab/cd", "POST", "/main.llama/Call", "{}")
			for _, v := range c.values {
				req.Header.Add(service.TraceHeader, v)
			}
			w := httptest.NewRecorder()
			service.Handler(s.Services()...).ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("the answer is %d %s", w.Code, w.Body.String())
			}
			line := log.String()
			if strings.Count(line, "msg=call") != 1 {
				t.Fatalf("the log is %q, want one line of a call", line)
			}
			hasTrace := strings.Contains(line, " trace_id="+trace+" ") && strings.Contains(line, " parent_span_id="+span+" ")
			if c.want && !hasTrace {
				t.Fatalf("the record is %q, want the trace %s below the span %s", line, trace, span)
			}
			if !c.want && (strings.Contains(line, "trace_id=") || strings.Contains(line, "parent_span_id=")) {
				t.Fatalf("the record is %q, want no trace", line)
			}
		})
	}
}

// The provider receives no traceparent, no tracestate and no baggage, in any
// letter case, and the record still has the trace. The relay removes the three
// headers alone: it reads no body.
func TestTheProviderReceivesNoTraceContext(t *testing.T) {
	const trace, span = "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7"
	got := make(chan http.Header, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		got <- r.Header.Clone()
		io.WriteString(w, "{}")
	}))
	defer srv.Close()
	var log bytes.Buffer
	s, err := New(Config{Name: "main.llama", Provider: noKeyProvider(), Upstream: srv.URL, Log: slog.New(slog.NewTextHandler(&log, nil))})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	req := servicetest.NewRequest("/ab/cd", "POST", "/main.llama/Call", "{}")
	req.Header.Set(service.TraceHeader, "00-"+trace+"-"+span+"-01")
	req.Header.Set(service.TraceStateHeader, "vendor=value")
	req.Header.Set(service.BaggageHeader, "realm=dev")
	req.Header["baggage"] = []string{"task=k3v9x2ma"}
	req.Header.Set("Anthropic-Version", "2023-06-01")
	w := httptest.NewRecorder()
	service.Handler(s.Services()...).ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("the answer is %d %s", w.Code, w.Body.String())
	}
	header := <-got
	for name := range header {
		if strings.EqualFold(name, service.TraceHeader) || strings.EqualFold(name, service.TraceStateHeader) || strings.EqualFold(name, service.BaggageHeader) {
			t.Errorf("the provider received %s: %q", name, header[name])
		}
	}
	if header.Get("Anthropic-Version") != "2023-06-01" {
		t.Errorf("the provider received Anthropic-Version %q, want the caller's", header.Get("Anthropic-Version"))
	}
	if line := log.String(); !strings.Contains(line, " trace_id="+trace+" ") {
		t.Errorf("the record is %q, want the trace %s", line, trace)
	}
}
