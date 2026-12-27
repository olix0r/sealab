package proxy

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/inference"
	"tangled.org/olix0r.net/sealab/internal/inference/antigravity"
	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/service"
)

// The calls of agy that the proxy serves, written out and not taken from the table.
var theCalls = []struct{ path, endpoint, query string }{
	{"/v1internal:loadCodeAssist", "LoadCodeAssist", ""},
	{"/v1internal:fetchAvailableModels", "FetchAvailableModels", ""},
	{"/v1internal:fetchAdminControls", "FetchAdminControls", ""},
	{"/v1internal:fetchUserInfo", "FetchUserInfo", ""},
	{"/v1internal:streamGenerateContent", "StreamGenerateContent", "?alt=sse"},
	{"/v1internal:generateContent", "GenerateContent", ""},
}

func TestTheTableHoldsTheKindAntigravity(t *testing.T) {
	k, ok := Lookup("antigravity")
	if !ok {
		t.Fatal("the table has no kind antigravity")
	}
	var calls []Call
	for _, c := range theCalls {
		calls = append(calls, Call{Path: c.path, Endpoint: c.endpoint})
	}
	if k.Protocol != "google.com/antigravity/v1" || k.DefaultService != "antigravity" ||
		k.ServiceVar() != "SEALAB_PROXY_ANTIGRAVITY_SERVICE" || k.Network != "tcp" || k.Address != "127.0.0.1:11812" ||
		k.Warmup != "" || len(k.Calls) != len(theCalls) {
		t.Fatalf("the kind: %+v", k)
	}
	for i, c := range calls {
		if k.Calls[i] != c {
			t.Errorf("call %d is %+v, want %+v", i, k.Calls[i], c)
		}
	}
}

func TestEachCallOfTheKindAntigravityReachesItsEndpointAndNothingElseDoes(t *testing.T) {
	rl := &realm{}
	client, _, _ := proxyKind(t, rl, "antigravity", linker.StillTimeout, nil)
	for _, c := range theCalls {
		resp, err := client.Post("http://localhost"+c.path+c.query, "application/json", strings.NewReader(`{"model":"m"}`))
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Errorf("%s: status %d", c.path, resp.StatusCode)
		}
	}
	seen := rl.seen()
	if len(seen) != len(theCalls) {
		t.Fatalf("the realm saw %d requests, want %d", len(seen), len(theCalls))
	}
	for i, c := range theCalls {
		if want := "/antigravity/" + c.endpoint + c.query; seen[i].method != http.MethodPost || seen[i].uri != want {
			t.Errorf("the realm saw %s %s, want POST %s", seen[i].method, seen[i].uri, want)
		}
	}
	for _, r := range []struct{ method, path string }{
		{http.MethodGet, "/v1internal:loadCodeAssist"},
		{http.MethodPost, "/v1internal:loadCodeAssist/"},
		{http.MethodPost, "/v1internal:LoadCodeAssist"},
		{http.MethodPost, "/v1internal:countTokens"},
		{http.MethodPost, "/v1internal:listExperiments"},
		{http.MethodPost, "/v1internal"},
		{http.MethodPost, "/v1internal%3AloadCodeAssist"},
		{http.MethodPost, "/antigravity/LoadCodeAssist"},
		{http.MethodHead, "/api/hello"},
	} {
		resp, err := client.Do(mustRequest(r.method, "http://localhost"+r.path))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s %s: %d", r.method, r.path, resp.StatusCode)
		} else if r.method != http.MethodHead {
			if typ, _, message := readGoogle(t, body); typ != "NOT_FOUND" || !strings.Contains(message, "POST /v1internal:loadCodeAssist, /v1internal:fetchAvailableModels, /v1internal:fetchAdminControls, /v1internal:fetchUserInfo, /v1internal:streamGenerateContent, /v1internal:generateContent") {
				t.Errorf("%s %s: %q", r.method, r.path, body)
			}
		}
	}
	if n := len(rl.seen()); n != len(theCalls) {
		t.Errorf("the realm socket got %d requests, want %d", n, len(theCalls))
	}
}

// The calls go through the address of the proxy, a stand-in of the realm
// socket that hands each call to the service, and the service, to a stand-in
// of the provider, which records what arrives.
func TestTheCallsReachTheProviderThroughTheProxyAndTheService(t *testing.T) {
	var mu sync.Mutex
	type arrived struct {
		method, uri, body string
		header            http.Header
	}
	var got []arrived
	const event = `data: {"response":{"usageMetadata":{"promptTokenCount":3},"modelVersion":"gemini-test"}}` + "\r\n\r\n"
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, arrived{r.Method, r.RequestURI, string(b), r.Header.Clone()})
		mu.Unlock()
		if strings.Contains(r.URL.Path, ":stream") {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, event)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"from":"`+r.URL.Path+`"}`)
	}))
	t.Cleanup(provider.Close)

	dir, err := os.MkdirTemp(t.TempDir(), "key")
	if err != nil {
		t.Fatal(err)
	}
	login := filepath.Join(dir, "auth.json")
	write := func(expiry time.Time) {
		b, _ := json.Marshal(map[string]any{"auth_method": "consumer", "token": map[string]any{"access_token": "ya29.madeup-token", "expiry": expiry.Format(time.RFC3339Nano)}})
		if err := os.WriteFile(login, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(time.Now().Add(time.Hour))
	svc, err := inference.New(inference.Config{Name: "antigravity", KeyFile: login, Provider: antigravity.Provider(nil), Upstream: provider.URL, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	handler := service.Handler(svc.Services()...)
	rl := &realm{through: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The Linker sets the one scope.
		r.Header.Set(service.ScopeHeader, "/ab/cd")
		handler.ServeHTTP(w, r)
	})}
	client, _, _ := proxyKind(t, rl, "antigravity", linker.StillTimeout, nil)

	for _, c := range theCalls {
		req, _ := http.NewRequest(http.MethodPost, "http://localhost"+c.path+c.query, strings.NewReader(`{"call":"`+c.endpoint+`"}`))
		req.Header.Set("Authorization", "Bearer "+placeholder)
		req.Header.Set("X-Goog-Api-Key", "caller-key")
		req.Header.Set("X-Goog-User-Project", "caller-project")
		req.Header.Set("X-Aicode-Account-Track", "consumer")
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		want := `{"from":"` + c.path + `"}`
		if c.endpoint == "StreamGenerateContent" {
			want = event
		}
		if resp.StatusCode != 200 || string(b) != want {
			t.Errorf("%s: the client got %d %q, want %q", c.endpoint, resp.StatusCode, b, want)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != len(theCalls) {
		t.Fatalf("the provider got %d requests, want %d", len(got), len(theCalls))
	}
	for i, c := range theCalls {
		r := got[i]
		if r.method != "POST" || r.uri != c.path+c.query || r.body != `{"call":"`+c.endpoint+`"}` {
			t.Errorf("the provider got %s %s %q", r.method, r.uri, r.body)
		}
		if v := r.header.Values("Authorization"); len(v) != 1 || v[0] != "Bearer ya29.madeup-token" {
			t.Errorf("%s: the provider got Authorization %q", c.endpoint, v)
		}
		for _, name := range []string{"X-Goog-Api-Key", "X-Goog-User-Project"} {
			if v := r.header.Values(name); len(v) != 0 {
				t.Errorf("%s: the provider got %s %q", c.endpoint, name, v)
			}
		}
		if r.header.Get("X-Aicode-Account-Track") != "consumer" {
			t.Errorf("%s: the header X-Aicode-Account-Track did not pass", c.endpoint)
		}
	}

	// A stale login is the service's own error, in the provider's form: the
	// proxy passes it as it is and makes no note of it.
	write(time.Now().Add(-time.Hour))
	notes := NewNotes()
	client, _, _ = proxyKind(t, rl, "antigravity", linker.StillTimeout, notes)
	resp, err := client.Post("http://localhost/v1internal:loadCodeAssist", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if typ, _, message := readGoogle(t, b); resp.StatusCode != 401 || typ != "UNAUTHENTICATED" || !strings.Contains(message, "stale") || len(notes.Lines()) != 0 {
		t.Errorf("the client got %d %q, notes %q", resp.StatusCode, b, notes.Lines())
	}
	if len(got) != len(theCalls) {
		t.Errorf("a stale login reached the provider: %d requests", len(got))
	}
}

// A served path with a query goes to the service, which refuses it with 400,
// and a call that is not served gets the proxy's 404: neither reaches the
// provider.
func TestAQueryOnFetchUserInfoAndAnUnservedCallNeverReachTheProvider(t *testing.T) {
	var reached atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
	}))
	t.Cleanup(provider.Close)
	dir, err := os.MkdirTemp(t.TempDir(), "key")
	if err != nil {
		t.Fatal(err)
	}
	login := filepath.Join(dir, "auth.json")
	b, _ := json.Marshal(map[string]any{"auth_method": "consumer", "token": map[string]any{"access_token": "ya29.madeup-token", "expiry": time.Now().Add(time.Hour).Format(time.RFC3339Nano)}})
	if err := os.WriteFile(login, b, 0o600); err != nil {
		t.Fatal(err)
	}
	svc, err := inference.New(inference.Config{Name: "antigravity", KeyFile: login, Provider: antigravity.Provider(nil), Upstream: provider.URL, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	handler := service.Handler(svc.Services()...)
	rl := &realm{through: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set(service.ScopeHeader, "/ab/cd")
		handler.ServeHTTP(w, r)
	})}
	client, _, _ := proxyKind(t, rl, "antigravity", linker.StillTimeout, nil)
	for path, want := range map[string]int{
		"/v1internal:fetchUserInfo?key=k":     http.StatusBadRequest,
		"/v1internal:listExperiments":         http.StatusNotFound,
		"/v1internal:fetchUserInfo/":          http.StatusNotFound,
		"/v1internal:listExperiments?alt=sse": http.StatusNotFound,
	} {
		resp, err := client.Post("http://localhost"+path, "application/json", strings.NewReader(`{"project":"p"}`))
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: status %d, want %d", path, resp.StatusCode, want)
		}
	}
	if n := reached.Load(); n != 0 {
		t.Errorf("the provider got %d requests, want 0", n)
	}
}
