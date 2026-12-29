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

	"tangled.org/olix0r.net/sealab/internal/connectclient"
	"tangled.org/olix0r.net/sealab/internal/connectclient/connecttest"
	"tangled.org/olix0r.net/sealab/internal/inference/anthropic"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/service"
)

const connectTrace = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

// With the switch, discovery reads /sys/service, a model call asks for
// /model/KIND and goes on the connection, and so does OTLP.
func TestWithTheSwitchTheProxyAsksForTheModel(t *testing.T) {
	l := connecttest.New(t)
	l.Discovery(`{"services":[]}`, map[string]string{
		"/model":           `{"entries":[{"service":"/model/anthropic","protocol":"` + anthropic.Protocol + `"}]}`,
		"/telemetry/write": `{"protocol":"` + otlp.Protocol + `"}`,
	})
	answer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		io.WriteString(w, r.Method+" "+r.URL.Path+" "+string(body))
	})
	l.Serve("/model/anthropic", "h2c", answer)
	l.Serve("/telemetry/write", "http/1.1", answer)
	r := newRun(t, l.Socket, `while [ ! -e "$DIR/done" ]; do sleep 0.05; done`)
	r.c.Environ = append(r.c.Environ, connectclient.SwitchEnv+"=1", service.TraceEnv+"="+connectTrace)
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
	if got := l.Paths(); !slices.Equal(got, []string{"/sys/service", "/model/anthropic", "/telemetry/write"}) {
		t.Errorf("asks %v; %s", got, r.errput())
	}
	for _, a := range l.Asks() {
		if got := a.Header.Get(service.TraceHeader); got != connectTrace {
			t.Errorf("the ask for %s has Traceparent %q", a.Path, got)
		}
	}
}

// A refused ask for the model reaches the harness in the format of the
// provider.
func TestWithTheSwitchARefusedModelAskIsAnErrorOfTheProvider(t *testing.T) {
	l := connecttest.New(t)
	l.Discovery(`{"services":[]}`, map[string]string{
		"/model": `{"entries":[{"service":"/model/anthropic","protocol":"` + anthropic.Protocol + `"}]}`,
	})
	l.Refuse("/model/anthropic", service.NotFound, "the model is gone")
	r := newRun(t, l.Socket, `while [ ! -e "$DIR/done" ]; do sleep 0.05; done`)
	r.c.Environ = append(r.c.Environ, connectclient.SwitchEnv+"=1")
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
