package bsky

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
)

const testPassword = "pw-app-password"

// pds is a stand-in for the account's server. It records each request, and
// it counts the sign-ins and the refreshes. Each sign-in and each refresh
// gives tokens with a new number.
type pds struct {
	srv *httptest.Server

	mu         sync.Mutex
	reqs       []string // "PATH Bearer-token" for each request
	signIns    int
	refreshes  int
	validToken string // the access token that other paths accept
	signInCode int    // the status of createSession, 200 when 0
	refreshOK  bool
	other      http.HandlerFunc
}

func newPDS(t *testing.T) *pds {
	t.Helper()
	p := &pds{refreshOK: true}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.reqs = append(p.reqs, r.URL.Path+" "+r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/xrpc/com.atproto.server.createSession":
			var in struct{ Identifier, Password string }
			b, _ := io.ReadAll(r.Body)
			json.Unmarshal(b, &in)
			if p.signInCode != 0 || in.Identifier != "bot.example" || in.Password != testPassword {
				code := p.signInCode
				if code == 0 {
					code = 401
				}
				w.WriteHeader(code)
				w.Write([]byte(`{"error":"AuthenticationRequired","message":"Invalid identifier or password"}`))
				return
			}
			p.signIns++
			p.validToken = "access-s" + string(rune('0'+p.signIns))
			w.Write([]byte(`{"accessJwt":"` + p.validToken + `","refreshJwt":"refresh-s` + string(rune('0'+p.signIns)) + `","did":"did:plc:bot","handle":"bot.example"}`))
		case "/xrpc/com.atproto.server.refreshSession":
			p.refreshes++
			if !p.refreshOK || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer refresh-") {
				w.WriteHeader(400)
				w.Write([]byte(`{"error":"ExpiredToken","message":"Token has expired"}`))
				return
			}
			p.validToken = "access-r" + string(rune('0'+p.refreshes))
			w.Write([]byte(`{"accessJwt":"` + p.validToken + `","refreshJwt":"refresh-r` + string(rune('0'+p.refreshes)) + `","did":"did:plc:other","handle":"other.example"}`))
		default:
			if r.Header.Get("Authorization") != "Bearer "+p.validToken {
				w.WriteHeader(400)
				w.Write([]byte(`{"error":"ExpiredToken","message":"Token has expired"}`))
				return
			}
			if p.other != nil {
				p.other(w, r)
				return
			}
			w.Write([]byte(`{"ok":true}`))
		}
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *pds) requests() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.reqs...)
}

// expire makes the access token that the server holds invalid.
func (p *pds) expire() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.validToken = "none"
}

func keyFileOf(t *testing.T, content string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "secret")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "key")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func newTestSession(t *testing.T, p *pds, log *slog.Logger) *Session {
	t.Helper()
	u, err := ParseOrigin(p.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return NewSession(SessionConfig{Origin: u, Account: "bot.example", KeyFile: keyFileOf(t, testPassword+"\n"), Log: log})
}

func isUnavailable(err error) bool {
	var e *service.Error
	return errors.As(err, &e) && e.Code == service.Unavailable
}

func TestTheFirstCallSignsInOnceAndEachRequestCarriesTheToken(t *testing.T) {
	p := newPDS(t)
	s := newTestSession(t, p, nil)
	if n := len(p.requests()); n != 0 {
		t.Fatalf("NewSession sent %d requests", n)
	}
	for i := 0; i < 2; i++ {
		status, ans, err := s.Call(context.Background(), "GET", "app.bsky.x.y", url.Values{"a": {"b"}}, nil)
		if err != nil || status != 200 || string(ans) != `{"ok":true}` {
			t.Fatalf("call %d: %d %q %v", i, status, ans, err)
		}
	}
	want := []string{
		"/xrpc/com.atproto.server.createSession ",
		"/xrpc/app.bsky.x.y Bearer access-s1",
		"/xrpc/app.bsky.x.y Bearer access-s1",
	}
	if got := p.requests(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("requests %q, want %q", got, want)
	}
}

func TestACallWithABodySendsJSON(t *testing.T) {
	p := newPDS(t)
	p.other = func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.Write([]byte(`{"m":"` + r.Method + r.Header.Get("Content-Type") + string(b[:2]) + `"}`))
	}
	s := newTestSession(t, p, nil)
	_, ans, err := s.Call(context.Background(), "POST", "com.atproto.repo.createRecord", nil, []byte(`{}`))
	if err != nil || string(ans) != `{"m":"POSTapplication/json{}"}` {
		t.Errorf("%q %v", ans, err)
	}
}

func TestAnExpiredTokenIsRefreshedOnce(t *testing.T) {
	p := newPDS(t)
	s := newTestSession(t, p, nil)
	s.Call(context.Background(), "GET", "app.bsky.x.y", nil, nil)
	p.expire()
	status, _, err := s.Call(context.Background(), "GET", "app.bsky.x.y", nil, nil)
	if err != nil || status != 200 {
		t.Fatalf("%d %v", status, err)
	}
	want := []string{
		"/xrpc/com.atproto.server.createSession ",
		"/xrpc/app.bsky.x.y Bearer access-s1",
		"/xrpc/app.bsky.x.y Bearer access-s1",
		"/xrpc/com.atproto.server.refreshSession Bearer refresh-s1",
		"/xrpc/app.bsky.x.y Bearer access-r1",
	}
	if got := p.requests(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("requests %q, want %q", got, want)
	}
	if did, handle, err := s.Account(context.Background()); did != "did:plc:bot" || handle != "bot.example" || err != nil {
		t.Errorf("a refresh changed the account: %q %q %v", did, handle, err)
	}
}

func TestARefusedRefreshSignsInAgain(t *testing.T) {
	p := newPDS(t)
	s := newTestSession(t, p, nil)
	s.Call(context.Background(), "GET", "app.bsky.x.y", nil, nil)
	p.expire()
	p.refreshOK = false
	status, _, err := s.Call(context.Background(), "GET", "app.bsky.x.y", nil, nil)
	if err != nil || status != 200 {
		t.Fatalf("%d %v", status, err)
	}
	if p.signIns != 2 || p.refreshes != 1 {
		t.Errorf("%d sign-ins and %d refreshes, want 2 and 1", p.signIns, p.refreshes)
	}
	if got := p.requests(); got[len(got)-1] != "/xrpc/app.bsky.x.y Bearer access-s2" {
		t.Errorf("the last request is %q", got[len(got)-1])
	}
}

func TestCallsAtOnceMakeOneRefresh(t *testing.T) {
	p := newPDS(t)
	s := newTestSession(t, p, nil)
	s.Call(context.Background(), "GET", "app.bsky.x.y", nil, nil)
	p.expire()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if status, _, err := s.Call(context.Background(), "GET", "app.bsky.x.y", nil, nil); err != nil || status != 200 {
				t.Errorf("%d %v", status, err)
			}
		}()
	}
	wg.Wait()
	if p.refreshes != 1 || p.signIns != 1 {
		t.Errorf("%d sign-ins and %d refreshes, want 1 and 1", p.signIns, p.refreshes)
	}
}

func TestARefusedSignInHoldsForSixtySeconds(t *testing.T) {
	p := newPDS(t)
	p.signInCode = 401
	s := newTestSession(t, p, nil)
	_, _, err := s.Call(context.Background(), "GET", "app.bsky.x.y", nil, nil)
	if !isUnavailable(err) || !strings.Contains(err.Error(), "AuthenticationRequired") {
		t.Fatalf("the error is %v", err)
	}
	if _, _, err := s.Call(context.Background(), "GET", "app.bsky.x.y", nil, nil); !isUnavailable(err) {
		t.Errorf("the second call: %v", err)
	}
	if n := len(p.requests()); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
	p.mu.Lock()
	p.signInCode = 0
	p.mu.Unlock()
	s.failedAt = s.failedAt.Add(-61 * time.Second)
	if status, _, err := s.Call(context.Background(), "GET", "app.bsky.x.y", nil, nil); err != nil || status != 200 {
		t.Errorf("after the hold: %d %v", status, err)
	}
}

func TestAKeyFileThatFailsHoldsToo(t *testing.T) {
	p := newPDS(t)
	u, _ := ParseOrigin(p.srv.URL)
	path := keyFileOf(t, testPassword)
	os.Chmod(path, 0o644)
	s := NewSession(SessionConfig{Origin: u, Account: "bot.example", KeyFile: path, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	for i := 0; i < 2; i++ {
		if _, _, err := s.Call(context.Background(), "GET", "app.bsky.x.y", nil, nil); !isUnavailable(err) {
			t.Errorf("call %d: %v", i, err)
		}
	}
	if n := len(p.requests()); n != 0 {
		t.Errorf("%d requests", n)
	}
}

func TestAnAnswerThatIsNotInFullIsUnavailable(t *testing.T) {
	p := newPDS(t)
	p.other = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.Write([]byte("{"))
	}
	s := newTestSession(t, p, nil)
	if _, _, err := s.Call(context.Background(), "GET", "app.bsky.x.y", nil, nil); !isUnavailable(err) {
		t.Errorf("%v", err)
	}
}

func TestAccountGivesTheDIDAndTheHandle(t *testing.T) {
	p := newPDS(t)
	s := newTestSession(t, p, nil)
	did, handle, err := s.Account(context.Background())
	if did != "did:plc:bot" || handle != "bot.example" || err != nil {
		t.Errorf("%q %q %v", did, handle, err)
	}
	if p.signIns != 1 {
		t.Errorf("%d sign-ins", p.signIns)
	}
}
