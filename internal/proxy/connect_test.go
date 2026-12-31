package proxy

import (
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/connectclient/connecttest"
	"tangled.org/olix0r.net/sealab/internal/inference/anthropic"
	"tangled.org/olix0r.net/sealab/internal/inference/tinker"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/service"
)

const connectTrace = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

// Discovery reads /sys/service, a model call asks for /s/KIND and goes on
// the connection, and so does OTLP.
func TestTheProxyAsksForTheModel(t *testing.T) {
	l := connecttest.New(t)
	l.Discovery(`{"services":[]}`, map[string]string{
		"/s":               `{"entries":[{"service":"/s/messages","protocol":"` + anthropic.Protocol + `"}]}`,
		"/telemetry/write": `{"protocol":"` + otlp.Protocol + `"}`,
	})
	answer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		io.WriteString(w, r.Method+" "+r.URL.Path+" "+string(body))
	})
	l.Serve("/s/messages", "h2c", answer)
	l.Serve("/telemetry/write", "http/1.1", answer)
	r := newRun(t, l.Socket, `while [ ! -e "$DIR/done" ]; do sleep 0.05; done`)
	r.c.Environ = append(r.c.Environ, service.TraceEnv+"="+connectTrace)
	r.c.otlpAddress = freeAddress(t)
	ended := make(chan error, 1)
	go func() {
		_, err := Run(t.Context(), r.c)
		ended <- err
	}()
	defer func() {
		os.WriteFile(r.path("done"), nil, 0o600)
		if err := <-ended; err != nil {
			t.Error(err)
		}
	}()
	k := r.c.kinds[slices.IndexFunc(r.c.kinds, func(k Kind) bool { return k.Name == "anthropic" })]
	addr := k.LocalAddress(r.c.Dir)
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		Dial: func(_, to string) (net.Conn, error) {
			if strings.HasPrefix(to, "otlp") {
				return net.Dial("tcp", r.c.otlpAddress)
			}
			return net.Dial("unix", addr)
		},
	}}
	post := func(url, want string) {
		t.Helper()
		var resp *http.Response
		var err error
		for range 100 {
			if resp, err = client.Post(url, "application/json", strings.NewReader("{}")); err == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if err != nil {
			t.Error(err)
			return
		}
		defer resp.Body.Close()
		if got, _ := io.ReadAll(resp.Body); string(got) != want {
			t.Errorf("%s: %d %q", url, resp.StatusCode, got)
		}
	}
	post("http://localhost/v1/messages", "POST /Messages {}")
	post("http://localhost/v1/messages", "POST /Messages {}")
	post("http://otlp/v1/traces", "POST /Traces {}")
	if got := l.Paths(); !slices.Equal(got, []string{"/sys/service", "/s/messages", "/telemetry/write"}) {
		t.Errorf("asks %v; %s", got, r.errput())
	}
	for _, a := range l.Asks() {
		if got := a.Header.Get(service.TraceHeader); got != connectTrace {
			t.Errorf("the ask for %s has Traceparent %q", a.Path, got)
		}
	}
}

// The client of tinker runs hundreds of calls at once on one name, so its calls
// share connections of HTTP/2. A call of another kind goes on HTTP/1.1.
func TestTheKindTinkerAloneCallsItsServiceOnHTTP2(t *testing.T) {
	l := connecttest.New(t)
	l.Discovery(`{"services":[]}`, map[string]string{
		"/s": `{"entries":[{"service":"/s/messages","protocol":"` + anthropic.Protocol + `"},{"service":"/s/tinker","protocol":"` + tinker.Protocol + `"}]}`,
	})
	answer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, r.Proto) })
	l.Serve("/s/messages", "h2c", answer)
	l.Serve("/s/tinker", "h2c", answer)
	r := newRun(t, l.Socket, `while [ ! -e "$DIR/done" ]; do sleep 0.05; done`)
	r.c.Require = []string{"anthropic", "tinker"}
	ended := make(chan error, 1)
	go func() {
		_, err := Run(t.Context(), r.c)
		ended <- err
	}()
	defer func() {
		os.WriteFile(r.path("done"), nil, 0o600)
		if err := <-ended; err != nil {
			t.Error(err)
		}
	}()
	for _, c := range []struct{ kind, path, want string }{
		{"anthropic", "/v1/messages", "HTTP/1.1"},
		{"tinker", "/api/v1/asample", "HTTP/2.0"},
	} {
		k := r.c.kinds[slices.IndexFunc(r.c.kinds, func(k Kind) bool { return k.Name == c.kind })]
		client := dialing(k.Network, k.LocalAddress(r.c.Dir))
		client.Timeout = 10 * time.Second
		var resp *http.Response
		var err error
		for range 100 {
			if resp, err = client.Post("http://localhost"+c.path, "application/json", strings.NewReader("{}")); err == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if err != nil {
			t.Fatalf("%s: %v; %s", c.kind, err, r.errput())
		}
		got, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(got) != c.want {
			t.Errorf("%s: %d %q, want %q", c.kind, resp.StatusCode, got, c.want)
		}
	}
}

// A refused ask for the model reaches the harness in the format of the
// provider.
func TestARefusedModelAskIsAnErrorOfTheProvider(t *testing.T) {
	l := connecttest.New(t)
	l.Discovery(`{"services":[]}`, map[string]string{
		"/s": `{"entries":[{"service":"/s/messages","protocol":"` + anthropic.Protocol + `"}]}`,
	})
	l.Refuse("/s/messages", service.NotFound, "the model is gone")
	r := newRun(t, l.Socket, `while [ ! -e "$DIR/done" ]; do sleep 0.05; done`)
	r.c.otlpAddress = freeAddress(t)
	ended := make(chan error, 1)
	go func() {
		_, err := Run(t.Context(), r.c)
		ended <- err
	}()
	defer func() {
		os.WriteFile(r.path("done"), nil, 0o600)
		if err := <-ended; err != nil {
			t.Error(err)
		}
	}()
	k := r.c.kinds[slices.IndexFunc(r.c.kinds, func(k Kind) bool { return k.Name == "anthropic" })]
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		Dial: func(string, string) (net.Conn, error) { return net.Dial("unix", k.LocalAddress(r.c.Dir)) },
	}}
	var resp *http.Response
	var err error
	for range 100 {
		if resp, err = client.Post("http://localhost/v1/messages", "application/json", strings.NewReader("{}")); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 404 || !strings.Contains(string(got), `"type":"error"`) || !strings.Contains(string(got), "the model is gone") {
		t.Errorf("%d %q; %s", resp.StatusCode, got, r.errput())
	}
}

// A realm with no /sys/service describes no set, and each model that it holds
// describes itself at its path below /s. A service at the name of the model
// alone, such as /anthropic, is no model.
func TestTheProxyFindsAModelInARealmWithoutSysService(t *testing.T) {
	const path = "/s/messages"
	l := connecttest.New(t)
	l.Serve(path, "h2c", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			io.WriteString(w, `{"service":"m","protocol":"`+anthropic.Protocol+`"}`)
			return
		}
		io.WriteString(w, r.URL.Path)
	}))
	r := newRun(t, l.Socket, `while [ ! -e "$DIR/done" ]; do sleep 0.05; done`)
	r.c.Require = []string{"anthropic"}
	ended := make(chan error, 1)
	go func() {
		_, err := Run(t.Context(), r.c)
		ended <- err
	}()
	client := r.anthropicAddress()
	var resp *http.Response
	var err error
	for range 100 {
		if resp, err = client.Post("http://localhost/v1/messages", "application/json", strings.NewReader("{}")); err == nil {
			break
		}
		select {
		case err := <-ended:
			t.Fatalf("the proxy ended: %v; %s", err, r.errput())
		case <-time.After(50 * time.Millisecond):
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(got) != "/Messages" {
		t.Errorf("%d %q", resp.StatusCode, got)
	}
	os.WriteFile(r.path("done"), nil, 0o600)
	if err := <-ended; err != nil {
		t.Error(err)
	}
}

// In a realm with no /sys/service, a service at /anthropic alone is no model,
// and the line says to bind /s/messages.
func TestAModelAtItsNameAloneIsNotServedWithoutSysService(t *testing.T) {
	l := connecttest.New(t)
	l.Serve("/anthropic", "h2c", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"service":"m","protocol":"`+anthropic.Protocol+`"}`)
	}))
	r := newRun(t, l.Socket, `: > "$DIR/ran"`)
	r.c.Require = []string{"anthropic"}
	status, err := r.runBounded(t)
	if status != 1 || err == nil || !strings.Contains(err.Error(), "holds no name /s/messages") {
		t.Errorf("status %d, %v", status, err)
	}
}
