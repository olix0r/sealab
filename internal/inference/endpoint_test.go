package inference

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// standIn is a provider that records each call it gets and answers by handle.
type standIn struct {
	mu    sync.Mutex
	calls []seenCall
}

type seenCall struct {
	method, uri string
	header      http.Header
	body        string
}

func (s *standIn) seen() []seenCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]seenCall(nil), s.calls...)
}

// serve starts the stand-in. handle writes the answer to the n-th call, from 0.
func serve(t *testing.T, handle func(n int, w http.ResponseWriter, r *http.Request)) (*standIn, string) {
	t.Helper()
	s := &standIn{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		n := len(s.calls)
		s.calls = append(s.calls, seenCall{r.Method, r.RequestURI, r.Header.Clone(), string(b)})
		s.mu.Unlock()
		handle(n, w, r)
	}))
	t.Cleanup(srv.Close)
	return s, srv.URL
}

// callOf makes a service of p over the stand-in at upstream and sends one call.
func callOf(t *testing.T, p Provider, upstream, uri, body string, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	s, err := New(Config{Name: "main.test", KeyFile: keyFile(t, testKey, 0o600), Provider: p, Upstream: upstream, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	req := servicetest.NewRequest("/ab/cd", "POST", uri, body)
	for k, v := range header {
		req.Header[k] = v
	}
	w := httptest.NewRecorder()
	service.Handler(s.Services()...).ServeHTTP(w, req)
	return w
}

func ok(_ int, w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "{}") }

func TestAnEndpointCallsTheProviderWithItsMethod(t *testing.T) {
	for method, want := range map[string]string{"": "POST", "GET": "GET", "POST": "POST"} {
		in, up := serve(t, ok)
		p := testProvider()
		p.Endpoints = []Endpoint{{Name: "Call", Path: "/v1/call", Method: method}}
		callOf(t, p, up, "/main.test/Call", "{}", nil)
		if got := in.seen(); len(got) != 1 || got[0].method != want {
			t.Errorf("method %q: the provider got %+v, want %s", method, got, want)
		}
	}
}

func TestAnEndpointTakesItsPathFromTheQuery(t *testing.T) {
	in, up := serve(t, ok)
	p := testProvider()
	p.Endpoints = []Endpoint{{Name: "Sampler", Path: "/v1/samplers/{}", Method: "GET", Part: "id"}}
	w := callOf(t, p, up, "/main.test/Sampler?id=ab-C_1:2.x", "", nil)
	got := in.seen()
	if w.Code != 200 || len(got) != 1 || got[0].method != "GET" || got[0].uri != "/v1/samplers/ab-C_1:2.x" {
		t.Fatalf("answer %d, the provider got %+v; want GET /v1/samplers/ab-C_1:2.x with no query", w.Code, got)
	}
}

func TestAnIdThatTheCheckRefusesGoesNowhere(t *testing.T) {
	for name, query := range map[string]string{
		"none":          "",
		"empty query":   "?",
		"empty id":      "?id=",
		"dot":           "?id=.",
		"dots":          "?id=..",
		"slash":         "?id=a/b",
		"encoded slash": "?id=a%2Fb",
		"space":         "?id=a%20b",
		"query":         "?id=a%3Fb",
		"too long":      "?id=" + strings.Repeat("a", maxPart+1),
		"twice":         "?id=a&id=b",
		"other":         "?id=a&x=b",
		"other name":    "?x=a",
	} {
		in, up := serve(t, ok)
		p := testProvider()
		p.Endpoints = []Endpoint{{Name: "Sampler", Path: "/v1/samplers/{}", Method: "GET", Part: "id"}}
		w := callOf(t, p, up, "/main.test/Sampler"+query, "", nil)
		if w.Code != http.StatusBadRequest || len(in.seen()) != 0 {
			t.Errorf("%s: answer %d, %d calls to the provider; want 400 and none", name, w.Code, len(in.seen()))
		}
	}
	in, up := serve(t, ok)
	p := testProvider()
	p.Endpoints = []Endpoint{{Name: "Sampler", Path: "/v1/samplers/{}", Part: "id"}}
	if w := callOf(t, p, up, "/main.test/Sampler?id="+strings.Repeat("a", maxPart), "", nil); w.Code != 200 || len(in.seen()) != 1 {
		t.Errorf("an id of %d bytes: answer %d, want 200", maxPart, w.Code)
	}
}

func TestNewChecksThePlaceOfAPart(t *testing.T) {
	for name, e := range map[string]Endpoint{
		"part, no place": {Name: "A", Path: "/a", Part: "id"},
		"place, no part": {Name: "A", Path: "/a/{}"},
		"two places":     {Name: "A", Path: "/a/{}/{}", Part: "id"},
		"part and query": {Name: "A", Path: "/a/{}", Part: "id", Query: NoQuery},
	} {
		p := testProvider()
		p.Endpoints = []Endpoint{e}
		if _, err := New(Config{Name: "main.test", KeyFile: keyFile(t, testKey, 0o600), Provider: p, Upstream: origin, Log: slog.New(slog.DiscardHandler)}); err == nil {
			t.Errorf("%s: New took it", name)
		}
	}
}

func TestALocalEndpointAnswersWithNoCallToTheProvider(t *testing.T) {
	in, up := serve(t, ok)
	p := testProvider()
	p.Endpoints = []Endpoint{{Name: "Own", Path: "/v1/own", Local: func() []byte { return []byte(`{"a":1}`) }}}
	w := callOf(t, p, up, "/main.test/Own", "{}", nil)
	if w.Code != 200 || w.Body.String() != `{"a":1}` || w.Header().Get("Content-Type") != "application/json" || len(in.seen()) != 0 {
		t.Fatalf("answer %d %q, %d calls to the provider", w.Code, w.Body.String(), len(in.seen()))
	}
}

// exchangeProvider has an Exchange that sets "Bearer tN", with N the number of
// calls of Exchange so far, and takes a 401 for stale.
func exchangeProvider(exchanged *[]http.Header) Provider {
	p := testProvider()
	p.SetCredential = nil
	p.Exchange = func(_ context.Context, _ Do, _ string, h http.Header, _ []byte, rejected http.Header) *Refusal {
		*exchanged = append(*exchanged, rejected)
		h.Set("Authorization", "Bearer t"+strconv.Itoa(len(*exchanged)))
		return nil
	}
	p.Stale = func(status int, _ http.Header) bool { return status == 401 }
	return p
}

func TestAStaleAnswerSendsTheCallOnceMoreWithTheBodyAndANewCredential(t *testing.T) {
	var ex []http.Header
	in, up := serve(t, func(n int, w http.ResponseWriter, _ *http.Request) {
		if n == 0 {
			w.WriteHeader(401)
			return
		}
		io.WriteString(w, "{}")
	})
	w := callOf(t, exchangeProvider(&ex), up, "/main.test/Call", "the-body", http.Header{"Authorization": {"client"}})
	got := in.seen()
	if w.Code != 200 || len(got) != 2 || got[0].header.Get("Authorization") != "Bearer t1" || got[1].header.Get("Authorization") != "Bearer t2" ||
		got[1].body != "the-body" || got[0].body != "the-body" {
		t.Fatalf("answer %d; the provider got %+v", w.Code, got)
	}
	if len(ex) != 2 || ex[0] != nil || ex[1].Get("Authorization") != "Bearer t1" {
		t.Errorf("Exchange got the rejected headers %v; want nil and the first try's", ex)
	}
}

func TestAStaleAnswerTwiceGoesToTheCallerAndTheCallIsNotSentAThirdTime(t *testing.T) {
	var ex []http.Header
	in, up := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) })
	w := callOf(t, exchangeProvider(&ex), up, "/main.test/Call", "b", nil)
	if w.Code != 401 || len(in.seen()) != 2 {
		t.Fatalf("answer %d after %d calls; want 401 after 2", w.Code, len(in.seen()))
	}
}

func TestACallWithABodyAboveTheBoundIsNotSentAgain(t *testing.T) {
	var ex []http.Header
	in, up := serve(t, func(_ int, w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) })
	w := callOf(t, exchangeProvider(&ex), up, "/main.test/Call", strings.Repeat("x", maxReplay+1), nil)
	if w.Code != 401 || len(in.seen()) != 1 || len(ex) != 2 || ex[0] != nil || ex[1] == nil {
		t.Fatalf("answer %d after %d calls and exchanges with %v; want 401 after 1 call, and the second exchange tells which header the provider refused", w.Code, len(in.seen()), ex)
	}
}

func TestARefusalWithAnAnswerGivesTheCallTheProvidersAnswer(t *testing.T) {
	in, up := serve(t, ok)
	p := testProvider()
	p.SetCredential = nil
	p.Exchange = func(context.Context, Do, string, http.Header, []byte, http.Header) *Refusal {
		return &Refusal{Record: "r", Answer: &Reply{Status: 429, Header: http.Header{"Retry-After": {"7"}}, Body: []byte(`{"e":1}`)}}
	}
	w := callOf(t, p, up, "/main.test/Call", "{}", nil)
	if w.Code != 429 || w.Header().Get("Retry-After") != "7" || w.Body.String() != `{"e":1}` || len(in.seen()) != 0 {
		t.Fatalf("answer %d %v %q, %d calls", w.Code, w.Header(), w.Body.String(), len(in.seen()))
	}
}

func TestExchangeCallsTheProviderWithDo(t *testing.T) {
	in, up := serve(t, func(_ int, w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			w.WriteHeader(202)
			io.WriteString(w, "tok")
			return
		}
		io.WriteString(w, "{}")
	})
	p := testProvider()
	p.SetCredential = nil
	p.Exchange = func(ctx context.Context, do Do, _ string, h http.Header, key []byte, _ http.Header) *Refusal {
		req, _ := http.NewRequestWithContext(ctx, "POST", "/token", strings.NewReader("{}"))
		req.URL.Path = "/token"
		req.Header = http.Header{"X-Key": {string(key)}}
		r, err := do(req)
		if err != nil || r.Status != 202 || string(r.Body) != "tok" {
			return &Refusal{Record: "do failed"}
		}
		h.Set("Authorization", "Bearer "+string(r.Body))
		return nil
	}
	w := callOf(t, p, up, "/main.test/Call", "{}", nil)
	got := in.seen()
	if w.Code != 200 || len(got) != 2 || got[0].uri != "/token" || got[0].header.Get("X-Key") != testKey || got[1].header.Get("Authorization") != "Bearer tok" {
		t.Fatalf("answer %d; the provider got %+v", w.Code, got)
	}
}

// A label is a name that a service serves, and the refusal of a name states
// both forms.
func TestNewTakesALabel(t *testing.T) {
	c := Config{Name: "apple-press", KeyFile: keyFile(t, testKey, 0o600), Provider: testProvider(), Upstream: "http://127.0.0.1:1", Log: slog.New(slog.DiscardHandler)}
	if _, err := New(c); err != nil {
		t.Fatal(err)
	}
	c.Name = "a-"
	if _, err := New(c); err == nil || !strings.Contains(err.Error(), service.ServedNameForm) {
		t.Errorf("New of a- answers %v", err)
	}
}
