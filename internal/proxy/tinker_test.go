package proxy

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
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
	"tangled.org/olix0r.net/sealab/internal/inference/tinker"
	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/service"
)

// Some calls of the SDK, written out and not taken from the table.
var tinkerPosts = []struct{ path, endpoint string }{
	{"/api/v1/client/config", "ClientConfig"},
	{"/api/v1/auth/token", "AuthToken"},
	{"/api/v1/create_session", "CreateSession"},
	{"/api/v1/forward_backward", "ForwardBackward"},
	{"/api/v1/retrieve_futures", "RetrieveFutures"},
	{"/api/v1/asample", "Asample"},
}

func TestTheTableHoldsTheKindTinker(t *testing.T) {
	k, ok := Lookup("tinker")
	if !ok {
		t.Fatal("the table has no kind tinker")
	}
	if k.Protocol != "thinkingmachines.dev/tinker/v1" || k.DefaultService != "tinker" ||
		k.ServiceVar() != "SEALAB_PROXY_TINKER_SERVICE" || k.Network != "tcp" || k.Address != "127.0.0.1:11813" || k.Warmup != "" {
		t.Fatalf("the kind: %+v", k)
	}
	if want := len(tinker.Provider(nil).Endpoints); len(k.Calls) != want {
		t.Errorf("the kind has %d calls, the provider has %d endpoints", len(k.Calls), want)
	}
	have := map[string]Call{}
	for _, c := range k.Calls {
		have[c.Endpoint] = c
	}
	for _, c := range tinkerPosts {
		if got := have[c.endpoint]; got.Path != c.path || got.Method != "" || got.Part != "" {
			t.Errorf("%s: %+v", c.endpoint, got)
		}
	}
	if got, want := have["GetServerCapabilities"], (Call{Path: "/api/v1/get_server_capabilities", Endpoint: "GetServerCapabilities", Method: http.MethodGet}); got != want {
		t.Errorf("GetServerCapabilities: %+v", got)
	}
	if got, want := have["Samplers"], (Call{Path: "/api/v1/samplers/", Endpoint: "Samplers", Method: http.MethodGet, Part: "id"}); got != want {
		t.Errorf("Samplers: %+v", got)
	}
}

func TestEachPostCallOfTheKindTinkerReachesItsEndpointWithItsBodyUnchanged(t *testing.T) {
	rl := &realm{}
	client, _, _ := proxyKind(t, rl, "tinker", linker.StillTimeout, nil)
	// A protobuf body, zstd-encoded by the SDK: bytes that are no text.
	body := []byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 0xff, 0x0a, 0x00, 0x80}
	for _, c := range tinkerPosts {
		req, _ := http.NewRequest(http.MethodPost, "http://localhost"+c.path+"?a=1", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/x-protobuf")
		req.Header.Set("Content-Encoding", "zstd")
		resp, err := client.Do(req)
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
	if len(seen) != len(tinkerPosts) {
		t.Fatalf("the realm saw %d requests, want %d", len(seen), len(tinkerPosts))
	}
	for i, c := range tinkerPosts {
		if want := "/tinker/" + c.endpoint + "?a=1"; seen[i].method != http.MethodPost || seen[i].uri != want ||
			seen[i].sum != sha256.Sum256(body) || seen[i].header.Get("Content-Encoding") != "zstd" || seen[i].header.Get("Content-Type") != "application/x-protobuf" {
			t.Errorf("the realm saw %s %s", seen[i].method, seen[i].uri)
		}
	}
}

func TestTheTwoGetCallsOfTheKindTinkerReachTheirEndpoints(t *testing.T) {
	rl := &realm{}
	client, _, _ := proxyKind(t, rl, "tinker", linker.StillTimeout, nil)
	for _, c := range []struct{ path, target string }{
		{"/api/v1/get_server_capabilities", "/tinker/GetServerCapabilities"},
		{"/api/v1/get_server_capabilities?x=1", "/tinker/GetServerCapabilities?x=1"},
		{"/api/v1/samplers/abc-1_2:3.4", "/tinker/Samplers?id=abc-1_2%3A3.4"},
		{"/api/v1/samplers/abc?x=1", "/tinker/Samplers?id=abc&x=1"},
	} {
		resp, err := client.Get("http://localhost" + c.path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		seen := rl.seen()
		if resp.StatusCode != 200 || len(seen) == 0 || seen[len(seen)-1].method != http.MethodPost || seen[len(seen)-1].uri != c.target {
			t.Errorf("%s: status %d, the realm saw %+v", c.path, resp.StatusCode, seen)
		}
	}
}

func TestTheKindTinkerRefusesWhatIsNoCallWithItsOwnFailure(t *testing.T) {
	rl := &realm{}
	client, _, _ := proxyKind(t, rl, "tinker", linker.StillTimeout, nil)
	for _, r := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/samplers/"},
		{http.MethodGet, "/api/v1/samplers/a/b"},
		{http.MethodGet, "/api/v1/samplers/.."},
		{http.MethodGet, "/api/v1/samplers/a..b"},
		{http.MethodGet, "/api/v1/samplers/a%2Fb"},
		{http.MethodGet, "/api/v1/samplers/%2e%2e"},
		{http.MethodPost, "/api/v1/samplers/abc"},
		{http.MethodPost, "/api/v1/get_server_capabilities"},
		{http.MethodGet, "/api/v1/client/config"},
		{http.MethodPost, "/api/v1/unknown"},
		{http.MethodPost, "/api/v1/client/config/"},
		{http.MethodPost, "/api/v1/../v1/client/config"},
		{http.MethodPost, "/services/tinker-prod/api/v1/client/config"},
		{http.MethodPost, "/api/v1/client%2Fconfig"},
		{http.MethodPost, "/tinker/ClientConfig"},
		{http.MethodDelete, "/api/v1/samplers/abc"},
		{http.MethodGet, "/"},
	} {
		resp, err := client.Do(mustRequest(r.method, "http://localhost"+r.path))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		var e map[string]string
		if resp.StatusCode != http.StatusNotFound || json.Unmarshal(body, &e) != nil || len(e) != 1 || !strings.Contains(e["detail"], "POST /api/v1/client/config") ||
			!strings.Contains(e["detail"], "GET /api/v1/get_server_capabilities, /api/v1/samplers/ID") {
			t.Errorf("%s %s: %d %q", r.method, r.path, resp.StatusCode, body)
		}
	}
	if n := len(rl.seen()); n != 0 {
		t.Errorf("the realm socket got %d requests, want 0", n)
	}
}

// A call goes through the proxy and the service to a stand-in of the provider:
// the key of the task never reaches it.
func TestTheKeyOfTheTaskNeverReachesTheProviderOfTheService(t *testing.T) {
	var mu sync.Mutex
	var got []http.Header
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		mu.Lock()
		got = append(got, r.Header.Clone())
		mu.Unlock()
		if r.URL.Path == tinker.Base+"auth/token" {
			now := time.Now()
			payload, _ := json.Marshal(map[string]int64{"iat": now.Unix(), "exp": now.Add(time.Hour).Unix()})
			enc := base64.RawURLEncoding.EncodeToString
			fmt.Fprintf(w, `{"jwt":%q}`, enc([]byte(`{"alg":"none"}`))+"."+enc(payload)+".x")
			return
		}
		io.WriteString(w, "{}")
	}))
	t.Cleanup(provider.Close)
	dir, err := os.MkdirTemp(t.TempDir(), "key")
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(dir, "main.key")
	if err := os.WriteFile(keyFile, []byte("tml-the-operators-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc, err := inference.New(inference.Config{Name: "tinker", KeyFile: keyFile, Provider: tinker.Provider(nil), Upstream: provider.URL, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	handler := service.Handler(svc.Services()...)
	rl := &realm{through: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set(service.ScopeHeader, "/ab/cd")
		handler.ServeHTTP(w, r)
	})}
	client, _, _ := proxyKind(t, rl, "tinker", linker.StillTimeout, nil)
	for _, c := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/create_session"},
		{http.MethodGet, "/api/v1/get_server_capabilities"},
		{http.MethodGet, "/api/v1/samplers/s1"},
	} {
		req := mustRequest(c.method, "http://localhost"+c.path)
		req.Header.Set("X-API-Key", "tml-sealab-placeholder")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Errorf("%s: status %d %s", c.path, resp.StatusCode, b)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) < 3 {
		t.Fatalf("the provider got %d requests", len(got))
	}
	for _, h := range got {
		for _, v := range h.Values("X-Api-Key") {
			if v == "tml-sealab-placeholder" {
				t.Errorf("the provider got the key of the task")
			}
		}
	}
}

func TestTheKindTinkerHoldsMoreConnectionsThanTheDefaultBound(t *testing.T) {
	_, network, address := proxyKind(t, &realm{}, "tinker", linker.StillTimeout, nil)
	get := "GET / HTTP/1.1\r\nHost: localhost\r\n\r\n"
	for i := range 2 * MaxConnections {
		conn, err := net.Dial(network, address)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if got := rawCall(t, conn, bufio.NewReader(conn), get); !strings.HasPrefix(got, "404") {
			t.Fatalf("connection %d: %s", i, got)
		}
	}
}
