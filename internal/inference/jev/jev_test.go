package jev

import (
	"context"
	"encoding/json"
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
	"tangled.org/olix0r.net/sealab/internal/inference/inferencetest"
	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// testKey is made up. No test reads a real credential.
const testKey = "tsk-test-not-a-key"

// answer is a 2xx answer of the provider's form: the model that answered, the
// answers by the names of the questions, and the usage.
const answer = `{"model":"jev-1.16.0","answers":{"q":"yes"},"usage":{"input_tokens":120,"output_tokens":7}}`

// seen is what a stand-in of the provider received.
type seen struct {
	method, uri string
	header      http.Header
	body        string
}

// instance is a service under test, on a unix socket, and the stand-in
// behind it. The stand-in answers with status, header and body.
type instance struct {
	socket string
	svc    *inference.Service
	got    chan seen
	log    *logBuffer
}

// logBuffer keeps what the service logs.
type logBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// call returns the line of the call, when the service has written it.
func (l *logBuffer) call(t *testing.T) string {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		l.mu.Lock()
		s := l.b.String()
		l.mu.Unlock()
		if strings.Contains(s, "msg=call") {
			return s
		}
		if time.Now().After(end) {
			t.Fatalf("no line of a call: %s", s)
		}
	}
}

func start(t *testing.T, status int, header map[string]string, body string) *instance {
	t.Helper()
	got := make(chan seen, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- seen{r.Method, r.RequestURI, r.Header.Clone(), string(b)}
		for k, v := range header {
			w.Header().Set(k, v)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	dir, err := os.MkdirTemp(t.TempDir(), "key")
	if err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "main.key")
	if err := os.WriteFile(key, []byte(testKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	log := &logBuffer{}
	s, err := inference.New(inference.Config{
		Name:     "main.jev",
		KeyFile:  key,
		Provider: Provider(),
		Upstream: srv.URL,
		Log:      slog.New(slog.NewTextHandler(log, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return &instance{socket: servicetest.Listen(t, service.Handler(s.Services()...)), svc: s, got: got, log: log}
}

// call sends a call to the endpoint as the Linker forwards one.
func (in *instance) call(t *testing.T, header http.Header) *http.Response {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", in.socket)
		},
		DisableKeepAlives:  true,
		DisableCompression: true,
	}}
	req, err := http.NewRequest(http.MethodPost, "http://sealab/main.jev/SystemOne", strings.NewReader(`{"model":"jev-latest"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header = header.Clone()
	req.Header.Set(service.ScopeHeader, "/ab/cd")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("the call: %v", err)
	}
	return resp
}

func TestTheBearerIsTheKeyFilesAndNoCredentialOfTheCallerGoesUp(t *testing.T) {
	in := start(t, 200, nil, answer)
	h := http.Header{}
	h.Set("Authorization", "Bearer client-token-xyz")
	h.Set("X-Api-Key", "client-key-xyz")
	h.Set("Cookie", "session=client-cookie-xyz")
	h.Set("Content-Type", "application/json")
	h.Set("TypeSafe-Danger-Zone-Long-Context", "true")
	resp := in.call(t, h)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	got := <-in.got
	if got.method != "POST" || got.uri != "/v1/systemone" || got.body != `{"model":"jev-latest"}` {
		t.Fatalf("the stand-in got %s %s %q", got.method, got.uri, got.body)
	}
	if v := got.header.Values("Authorization"); len(v) != 1 || v[0] != "Bearer "+testKey {
		t.Errorf("the stand-in got Authorization %q, want the bearer of the file's content alone", v)
	}
	for _, name := range []string{"X-Api-Key", "Cookie", service.ScopeHeader} {
		if v := got.header.Values(name); len(v) != 0 {
			t.Errorf("the stand-in got %s %q", name, v)
		}
	}
	if got.header.Get("Content-Type") != "application/json" || got.header.Get("TypeSafe-Danger-Zone-Long-Context") != "true" {
		t.Errorf("the stand-in lacks a header that passes: %v", got.header)
	}
}

func TestAnAnswerIsCountedByItsModelAndItsTokens(t *testing.T) {
	in := start(t, 200, nil, answer)
	resp := in.call(t, http.Header{})
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != answer {
		t.Fatalf("the answer is %q", b)
	}
	want := "gen_ai.response.model=jev-1.16.0,gen_ai.usage.input_tokens=120,gen_ai.usage.output_tokens=7"
	if got := inferencetest.Facts(in.log.call(t)); got != want || len(resp.Trailer) != 0 {
		t.Errorf("the facts are %q with the trailer %v, want %q and none", got, resp.Trailer, want)
	}
}

func TestAnErrorStatusPassesBackUnchanged(t *testing.T) {
	for _, status := range []int{400, 401, 413, 415, 422, 429, 529} {
		body := `{"error":"from the provider"}`
		in := start(t, status, map[string]string{"Retry-After": "2"}, body)
		resp := in.call(t, http.Header{})
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != status || string(b) != body || resp.Header.Get("Retry-After") != "2" {
			t.Errorf("status %d: the answer is %d %q, Retry-After %q", status, resp.StatusCode, b, resp.Header.Get("Retry-After"))
		}
	}
}

func TestTheListingHasTheEndpointAndTheProtocol(t *testing.T) {
	in := start(t, 200, nil, answer)
	d := servicetest.Check(t, service.Handler(in.svc.Services()...), "main.jev")
	if len(d.Endpoints) != 1 || d.Endpoints[0].Name != "SystemOne" || d.Endpoints[0].InputSchema != nil {
		t.Fatalf("the endpoints are %+v", d.Endpoints)
	}
	if d.Protocol != "typesafe.ai/systemone/v1" {
		t.Errorf("the protocol is %q", d.Protocol)
	}
	text := d.Description + d.Endpoints[0].Description
	for _, bad := range []string{testKey, "main.key"} {
		if strings.Contains(text, bad) {
			t.Errorf("the description holds %q", bad)
		}
	}
}

// A failure inside the service's relay has the provider's form of an error,
// {"detail": "..."}, so that a client of the provider reads it.
func TestTheServicesOwnErrorHasTheFormatOfTheProvider(t *testing.T) {
	dir, err := os.MkdirTemp(t.TempDir(), "key")
	if err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "main.key")
	if err := os.WriteFile(key, []byte(testKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := inference.New(inference.Config{
		Name:     "main.jev",
		KeyFile:  key,
		Provider: Provider(),
		// Nothing listens on port 1, so the service cannot reach the provider.
		Upstream: "http://127.0.0.1:1",
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	in := &instance{socket: servicetest.Listen(t, service.Handler(s.Services()...)), svc: s}
	resp := in.call(t, http.Header{})
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var e struct {
		Detail string `json:"detail"`
	}
	if resp.StatusCode != 502 || resp.Header.Get("Content-Type") != "application/json" || json.Unmarshal(b, &e) != nil || e.Detail == "" {
		t.Errorf("the answer is %d %q, Content-Type %q, want 502 and {\"detail\": MESSAGE}", resp.StatusCode, b, resp.Header.Get("Content-Type"))
	}
}

// The record takes the id of a call from the header that the provider sends,
// X-Typesafe-Request-Id, as a real answer showed.
func TestTheRecordTakesTheProvidersIdOfTheCall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("X-Typesafe-Request-Id", "req-made-up-1")
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, answer)
	}))
	t.Cleanup(srv.Close)
	dir, err := os.MkdirTemp(t.TempDir(), "key")
	if err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "main.key")
	if err := os.WriteFile(key, []byte(testKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	s, err := inference.New(inference.Config{
		Name:     "main.jev",
		KeyFile:  key,
		Provider: Provider(),
		Upstream: srv.URL,
		Log:      slog.New(slog.NewTextHandler(&log, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	in := &instance{socket: servicetest.Listen(t, service.Handler(s.Services()...)), svc: s}
	resp := in.call(t, http.Header{})
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	s.Close()
	if !strings.Contains(log.String(), `request_id=req-made-up-1`) {
		t.Errorf("the record lacks the provider's id of the call: %s", log.String())
	}
}
