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
)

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
}
