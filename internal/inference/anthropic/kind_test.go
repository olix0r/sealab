package anthropic

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/textproto"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

// byteStandIn is a stand-in of the provider that keeps the bytes of each
// request as they arrive on the wire, and answers one message.
type byteStandIn struct {
	url string
	mu  sync.Mutex
	got [][]byte
}

func newByteStandIn(t *testing.T) *byteStandIn {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &byteStandIn{url: "http://" + ln.Addr().String()}
	var wg sync.WaitGroup
	t.Cleanup(func() { ln.Close(); wg.Wait() })
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer c.Close()
				var raw bytes.Buffer
				br := bufio.NewReader(io.TeeReader(c, &raw))
				tp := textproto.NewReader(br)
				if _, err := tp.ReadLine(); err != nil {
					return
				}
				h, err := tp.ReadMIMEHeader()
				if err != nil {
					return
				}
				n, _ := strconv.Atoi(h.Get("Content-Length"))
				if _, err := io.CopyN(io.Discard, br, int64(n)); err != nil {
					return
				}
				// The reader can hold no more than the request: the client
				// sends nothing after it until the answer.
				s.mu.Lock()
				s.got = append(s.got, bytes.Clone(raw.Bytes()))
				s.mu.Unlock()
				body := `{"type":"message","content":[]}`
				io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nRequest-Id: req_test_1\r\nContent-Length: "+strconv.Itoa(len(body))+"\r\n\r\n"+body)
			}()
		}
	}()
	return s
}

func (s *byteStandIn) only(t *testing.T) string {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.got) != 1 {
		t.Fatalf("the stand-in got %d requests, want 1", len(s.got))
	}
	return strings.ReplaceAll(string(s.got[0]), strings.TrimPrefix(s.url, "http://"), "HOST")
}

// keyRequest is the request, byte for byte, that a service of the kind key
// sends for the call of TestTheKindKeyIsByteForByteWhatItWas. HOST stands for
// the stand-in's address. The kind token must leave it as it is: a change here
// changes what every service with an API key sends.
const keyRequest = "POST /v1/messages?beta=true HTTP/1.1\r\n" +
	"Host: HOST\r\n" +
	"User-Agent: claude-cli/2.1.330 (external, sdk-cli)\r\n" +
	"Content-Length: 42\r\n" +
	"Accept-Encoding: identity\r\n" +
	"Anthropic-Beta: a-beta-2025\r\n" +
	"Anthropic-Version: 2023-06-01\r\n" +
	"Content-Type: application/json\r\n" +
	"X-Api-Key: sk-test-not-a-key\r\n" +
	"X-Claude-Code-Session-Id: s-1\r\n" +
	"X-Stainless-Retry-Count: 0\r\n" +
	"Connection: close\r\n" +
	"\r\n" +
	`{"model":"m","max_tokens":1,"messages":[]}`

func TestTheKindKeyIsByteForByteWhatItWas(t *testing.T) {
	body := `{"model":"m","max_tokens":1,"messages":[]}`
	up := newByteStandIn(t)
	in := start(t, up.url, keyFile(t, testKey+"\n", 0o600))
	resp := in.call(t, context.Background(), clientHeaders(), strings.NewReader(body))
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if got := up.only(t); got != keyRequest {
		t.Errorf("the request of the kind key is\n%q\nwant\n%q", got, keyRequest)
	}
}

func TestTheKindKeyIsTheDefault(t *testing.T) {
	body := `{"model":"m","max_tokens":1,"messages":[]}`
	up := newByteStandIn(t)
	in := startKind(t, up.url, keyFile(t, testKey+"\n", 0o600), KindKey)
	resp := in.call(t, context.Background(), clientHeaders(), strings.NewReader(body))
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if got := up.only(t); got != keyRequest {
		t.Errorf("the request of the kind key is\n%q\nwant\n%q", got, keyRequest)
	}
}

// tokenCall makes one call with header to a service of the kind token, and
// returns what the provider received.
func tokenCall(t *testing.T, header http.Header) seen {
	t.Helper()
	rec := newRecorder(t, okMessage)
	in := startKind(t, rec.srv.URL, keyFile(t, testKey+"\n", 0o600), KindToken)
	resp := in.call(t, context.Background(), header, strings.NewReader(`{"model":"m","max_tokens":1,"messages":[]}`))
	answer, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(answer) != `{"type":"message","content":[]}` {
		t.Fatalf("the answer is %d %q", resp.StatusCode, answer)
	}
	noKey(t, in, resp, true)
	return rec.only(t)
}

func TestATokenGoesUpAsABearerTokenAndNotAsAnAPIKey(t *testing.T) {
	got := tokenCall(t, clientHeaders())
	if v := got.header.Values("Authorization"); len(v) != 1 || v[0] != "Bearer "+testKey {
		t.Errorf("the provider got Authorization %q, want Bearer and the file's content", v)
	}
	if v := got.header.Values("X-Api-Key"); len(v) != 0 {
		t.Errorf("the provider got x-api-key %q, want none", v)
	}
	for name, values := range got.header {
		for _, v := range values {
			if strings.Contains(v, "client-") {
				t.Errorf("a credential of the caller arrived, in %s", name)
			}
		}
	}
	for _, name := range []string{"Cookie", "X-Auth-Token", service.ScopeHeader, "X-Hop"} {
		if v := got.header.Values(name); len(v) != 0 {
			t.Errorf("the provider got %s %q", name, v)
		}
	}
	for _, name := range []string{"Anthropic-Version", "X-Claude-Code-Session-Id", "X-Stainless-Retry-Count", "Content-Type", "User-Agent"} {
		if got.header.Get(name) != clientHeaders().Get(name) {
			t.Errorf("the provider got %s %q, want %q", name, got.header.Get(name), clientHeaders().Get(name))
		}
	}
	if v := got.header.Get("Accept-Encoding"); v != "identity" {
		t.Errorf("the provider got Accept-Encoding %q, want identity", v)
	}
	if got.uri != "/v1/messages?beta=true" || string(got.body) != `{"model":"m","max_tokens":1,"messages":[]}` {
		t.Errorf("the provider got %s %q", got.uri, got.body)
	}
}

func TestTheCallersBetasArriveWithTheTokensBetasAddedOnce(t *testing.T) {
	for _, c := range []struct {
		name string
		sent []string
		want string
	}{
		{"no beta", nil, "oauth-2025-04-20,extended-cache-ttl-2025-04-11"},
		{"one beta", []string{"a-beta-2025"}, "a-beta-2025,oauth-2025-04-20,extended-cache-ttl-2025-04-11"},
		{"betas in two lines", []string{"claude-code-20250219, b-beta", "c-beta"}, "claude-code-20250219,b-beta,c-beta,oauth-2025-04-20,extended-cache-ttl-2025-04-11"},
		{"the token's beta already", []string{"claude-code-20250219,oauth-2025-04-20,x-beta"}, "claude-code-20250219,oauth-2025-04-20,x-beta,extended-cache-ttl-2025-04-11"},
		{"both of the token's betas already", []string{"extended-cache-ttl-2025-04-11", "oauth-2025-04-20"}, "extended-cache-ttl-2025-04-11,oauth-2025-04-20"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := clientHeaders()
			h.Del("Anthropic-Beta")
			for _, v := range c.sent {
				h.Add("Anthropic-Beta", v)
			}
			got := tokenCall(t, h)
			if v := got.header.Values("Anthropic-Beta"); len(v) != 1 || v[0] != c.want {
				t.Errorf("the provider got anthropic-beta %q, want %q", v, c.want)
			}
		})
	}
}

func TestATokenKeepsTheRulesOfTheKeyFile(t *testing.T) {
	for _, c := range []struct {
		name    string
		content string
		mode    os.FileMode
	}{
		{"two lines", testKey + "\nsecond-line\n", 0o600},
		{"a mode that others can read", testKey, 0o644},
		{"empty", "\n", 0o600},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := newRecorder(t, okMessage)
			good := keyFile(t, testKey, 0o600)
			in := startKind(t, rec.srv.URL, good, KindToken)
			// The file changes after the start: the service reads it at
			// each call.
			if err := os.Chmod(good, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(good, []byte(c.content), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(good, c.mode); err != nil {
				t.Fatal(err)
			}
			resp := in.call(t, context.Background(), clientHeaders(), strings.NewReader("{}"))
			noKey(t, in, resp, false)
			if resp.StatusCode != 500 {
				t.Errorf("the status is %d, want 500", resp.StatusCode)
			}
			rec.mu.Lock()
			defer rec.mu.Unlock()
			if len(rec.got) != 0 {
				t.Errorf("the provider got %d calls", len(rec.got))
			}
		})
	}
}

func TestProviderRefusesAnotherKind(t *testing.T) {
	for _, kind := range []Kind{"bearer", "Token", "oauth", " key"} {
		_, err := Provider(kind)
		if err == nil || !strings.Contains(err.Error(), "key") || !strings.Contains(err.Error(), "token") {
			t.Errorf("the kind %q: %v", kind, err)
		}
	}
	for _, s := range []string{"key", "token"} {
		if k, err := ParseKind(s); err != nil || string(k) != s {
			t.Errorf("ParseKind(%q) = %q, %v", s, k, err)
		}
	}
	for _, s := range []string{"", "bearer", "KEY", "token "} {
		if _, err := ParseKind(s); err == nil {
			t.Errorf("ParseKind(%q) takes it", s)
		}
	}
}

func TestTheKindIsNotInTheDescription(t *testing.T) {
	url := newRecorder(t, okMessage).srv.URL
	describe := func(kind Kind) string {
		in := startKind(t, url, keyFile(t, testKey, 0o600), kind)
		h := service.Handler(in.svc.Services()...)
		return servicetest.Serve(h, "/", "GET", "/", "").Body.String()
	}
	key, token := describe(KindKey), describe(KindToken)
	if key != token {
		t.Errorf("the descriptions differ by the kind:\n%s\n%s", key, token)
	}
	if strings.Contains(strings.ToLower(token), "bearer") || strings.Contains(token, "oauth") {
		t.Errorf("the description names the kind: %s", token)
	}
}

func TestTheRecordOfACallIsTheSameForBothKinds(t *testing.T) {
	line := func(kind Kind) string {
		rec := newRecorder(t, okMessage)
		in := startKind(t, rec.srv.URL, keyFile(t, testKey, 0o600), kind)
		resp := in.call(t, context.Background(), clientHeaders(), strings.NewReader("{}"))
		noKey(t, in, resp, true)
		for _, l := range strings.Split(in.log.String(), "\n") {
			if strings.Contains(l, "msg=call") {
				// The time and the duration differ from call to call.
				fields := strings.Fields(l)
				var keep []string
				for _, f := range fields {
					if !strings.HasPrefix(f, "time=") && !strings.HasPrefix(f, "duration=") {
						keep = append(keep, f)
					}
				}
				return strings.Join(keep, " ")
			}
		}
		t.Fatal("no line of the call")
		return ""
	}
	if key, token := line(KindKey), line(KindToken); key != token {
		t.Errorf("the record of a call differs by the kind:\n%s\n%s", key, token)
	}
}
