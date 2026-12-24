package proxy

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// addresses counts the addresses that freeAddress gives.
var addresses atomic.Uint32

// freeAddress is an address of the loopback that nothing holds now, and that
// nothing takes before the test binds it. A port that the kernel chose on
// 127.0.0.1 is free after the close, and the kernel can give it to another
// process: a proxy of another run of these tests on it has the same mark, so
// Listen leaves the address to it. So the host part of the address is this
// process's own, from its id, and the port is this call's own.
func freeAddress(t *testing.T) string {
	t.Helper()
	pid := os.Getpid()
	// An id has at most 22 bits. The first bit of the second part is set, so
	// that no address is in 127.0.0.0/16.
	host := fmt.Sprintf("127.%d.%d.%d", 128|pid>>16&0x7f, pid>>8&0xff, pid&0xff)
	ln, err := net.Listen("tcp", fmt.Sprintf("%s:%d", host, 20000+addresses.Add(1)%40000))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

// holdsTelemetry is a realm that holds the kind anthropic's name and each
// name of names with the protocol of the telemetry service.
func holdsTelemetry(names ...string) *realm {
	rl := holdsAnthropic(anthropicService)
	for _, name := range names {
		rl.services = append(rl.services, name)
		rl.protocols[name] = otlp.Protocol
	}
	rl.answer = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, "{}\n")
	}
	return rl
}

// In a realm that holds a telemetry service, the proxy serves the address of
// OTLP over HTTP while the command runs: each of the three paths of OTLP
// becomes a call of the endpoint of its signal, with the body and the content
// type as the client sent them. Every other request gets 404 from the proxy,
// and does not reach the realm.
func TestRunServesOTLPForARealmThatHoldsATelemetryService(t *testing.T) {
	rl := holdsTelemetry(host.TelemetryWriteName)
	r := newRun(t, servicetest.Listen(t, rl), holdScript)
	r.c.otlpAddress = freeAddress(t)
	post := func(path, body string) int {
		req, err := http.NewRequest("POST", "http://"+r.c.otlpAddress+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		// A client that states a scope of its own states it to nobody.
		req.Header.Set(service.ScopeHeader, "/")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Errorf("POST %s: %v", path, err)
			return 0
		}
		defer resp.Body.Close()
		io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}
	status, err := r.during(t, func() {
		for _, path := range []string{"/v1/traces", "/v1/metrics", "/v1/logs"} {
			if got := post(path, `{"x":"`+path+`"}`); got != http.StatusOK {
				t.Errorf("POST %s: the status is %d, want 200", path, got)
			}
		}
		for _, path := range []string{"/v1/profiles", "/", "/sealab.telemetry.write/Traces", "/v1/traces/"} {
			if got := post(path, `{}`); got != http.StatusNotFound {
				t.Errorf("POST %s: the status is %d, want 404", path, got)
			}
		}
		resp, err := http.Get("http://" + r.c.otlpAddress + "/v1/traces")
		if err != nil {
			t.Error(err)
			return
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET /v1/traces: the status is %d, want 404", resp.StatusCode)
		}
	})
	if err != nil || status != 3 {
		t.Fatalf("status %d, %v", status, err)
	}
	if r.errput() != "" {
		t.Errorf("stderr %q, want nothing", r.errput())
	}
	reqs := rl.seen()
	want := []string{"/sealab.telemetry.write/Traces", "/sealab.telemetry.write/Metrics", "/sealab.telemetry.write/Logs"}
	if len(reqs) != len(want) {
		t.Fatalf("the realm saw %d calls, want %d: %+v", len(reqs), len(want), reqs)
	}
	for i, req := range reqs {
		if req.method != "POST" || req.uri != want[i] {
			t.Errorf("call %d is %s %s, want POST %s", i, req.method, req.uri, want[i])
		}
		if got := req.header.Get("Content-Type"); got != "application/json" {
			t.Errorf("call %d has the content type %q", i, got)
		}
		if got := req.header.Values(service.ScopeHeader); len(got) != 0 {
			t.Errorf("call %d carries the scope %q that the client stated", i, got)
		}
		if req.length == 0 {
			t.Errorf("call %d has no body", i)
		}
	}
	if conn, err := net.Dial("tcp", r.c.otlpAddress); err == nil {
		conn.Close()
		t.Error("the address is served after the end")
	}
}

// A realm that holds no telemetry service has no address of OTLP, and the
// proxy says nothing of it.
func TestARealmWithNoTelemetryServiceHasNoAddressOfOTLP(t *testing.T) {
	rl := holdsAnthropic(anthropicService)
	r := newRun(t, servicetest.Listen(t, rl), holdScript)
	r.c.otlpAddress = freeAddress(t)
	status, err := r.during(t, func() {
		if conn, err := net.Dial("tcp", r.c.otlpAddress); err == nil {
			conn.Close()
			t.Error("the address is served")
		}
	})
	if err != nil || status != 3 || r.errput() != "" {
		t.Fatalf("status %d, %v, stderr %q", status, err, r.errput())
	}
}

// The proxy calls the intake by its name, sealab.telemetry.write. A server of the
// realm that states the protocol of the telemetry service, under a name that
// sorts first, is no intake: the protocol grants no trust.
func TestTheProxyCallsTheTelemetryServiceByItsName(t *testing.T) {
	rl := holdsTelemetry("a", host.TelemetryWriteName)
	rl.servers = map[string]bool{"a": true}
	r := newRun(t, servicetest.Listen(t, rl), holdScript)
	r.c.otlpAddress = freeAddress(t)
	status, err := r.during(t, func() {
		resp, err := http.Post("http://"+r.c.otlpAddress+"/v1/logs", "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Error(err)
			return
		}
		resp.Body.Close()
	})
	if err != nil || status != 3 {
		t.Fatalf("status %d, %v", status, err)
	}
	if reqs := rl.seen(); len(reqs) != 1 || reqs[0].uri != "/sealab.telemetry.write/Logs" {
		t.Fatalf("the realm saw %+v, want one call of /sealab.telemetry.write/Logs", reqs)
	}
}

// The Linker lists a name in GET / as a path, with "/" first.
func TestTheProxyFindsTheTelemetryServiceThatTheListingGivesAsAPath(t *testing.T) {
	rl := holdsTelemetry("/" + host.TelemetryWriteName)
	r := newRun(t, servicetest.Listen(t, rl), holdScript)
	r.c.otlpAddress = freeAddress(t)
	status, err := r.during(t, func() {
		resp, err := http.Post("http://"+r.c.otlpAddress+"/v1/logs", "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Error(err)
			return
		}
		resp.Body.Close()
	})
	if err != nil || status != 3 {
		t.Fatalf("status %d, %v", status, err)
	}
	if reqs := rl.seen(); len(reqs) != 1 || reqs[0].uri != "/sealab.telemetry.write/Logs" {
		t.Fatalf("the realm saw %+v, want one call of /sealab.telemetry.write/Logs", reqs)
	}
}

// A realm that holds no service by the name sealab.telemetry.write gets no address
// of OTLP, whatever protocol its other services state.
func TestTheProxyServesNoOTLPWithoutTheTelemetryName(t *testing.T) {
	rl := holdsTelemetry("a")
	rl.servers = map[string]bool{"a": true}
	r := newRun(t, servicetest.Listen(t, rl), holdScript)
	r.c.otlpAddress = freeAddress(t)
	status, err := r.during(t, func() {
		if resp, err := http.Post("http://"+r.c.otlpAddress+"/v1/logs", "application/json", strings.NewReader(`{}`)); err == nil {
			resp.Body.Close()
			t.Error("the proxy serves OTLP")
		}
	})
	if err != nil || status != 3 || len(rl.seen()) != 0 {
		t.Fatalf("status %d, %v, saw %+v", status, err, rl.seen())
	}
}

// An address of OTLP that another program holds costs the command nothing:
// the command runs, and the proxy takes nothing from the other program.
func TestAnAddressOfOTLPThatIsHeldCostsTheCommandNothing(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	rl := holdsTelemetry(host.TelemetryWriteName)
	r := newRun(t, servicetest.Listen(t, rl), holdScript)
	r.c.otlpAddress = ln.Addr().String()
	status, err := r.during(t, func() {})
	if err != nil || status != 3 || !r.ran() {
		t.Fatalf("status %d, %v, ran %v", status, err, r.ran())
	}
	if len(rl.seen()) != 0 {
		t.Errorf("the realm saw %+v", rl.seen())
	}
}
