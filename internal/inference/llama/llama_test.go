package llama

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/inference"
	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

func start(t *testing.T, upstream http.Handler) *inference.Service {
	t.Helper()
	dir, err := os.MkdirTemp("", "ll")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "upstream.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(upstream)
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	p := Provider()
	s, err := inference.New(inference.Config{Name: "main.llama", Provider: p, Upstream: p.Origin, Dial: Dial(sock), Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func TestTheDescriptionNamesTheFormatAndNoHostPath(t *testing.T) {
	s := start(t, http.NotFoundHandler())
	d := servicetest.Check(t, service.Handler(s.Services()...), "main.llama")
	if d.Protocol != "anthropic.com/messages/v1" {
		t.Errorf("the protocol is %q", d.Protocol)
	}
	if len(d.Endpoints) != 1 || d.Endpoints[0].Name != "Messages" {
		t.Fatalf("the endpoints are %+v", d.Endpoints)
	}
	text := d.Description + d.Endpoints[0].Description
	if strings.Contains(text, ".sock") || strings.Contains(text, "/vol") || strings.Contains(text, "/run") {
		t.Errorf("the description names a path of the host: %s", text)
	}
}

func TestACallPassesThroughTheSocketWithItsBodyAndItsEvents(t *testing.T) {
	const body = `{"model":"m","max_tokens":1,"stream":true,"messages":[]}`
	var method, uri, got string
	var auth []string
	s := start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		method, uri, got = r.Method, r.URL.Path, string(b)
		auth = append(r.Header.Values("X-Api-Key"), r.Header.Values("Authorization")...)
		w.Header().Set("Content-Type", "text/event-stream")
		for i := range 2 {
			fmt.Fprintf(w, "event: ping\ndata: {\"n\":%d}\n\n", i)
			w.(http.Flusher).Flush()
		}
	}))
	sock := servicetest.Listen(t, service.Handler(s.Services()...))
	resp := servicetest.Post(t, sock, "/ab/cd", "/main.llama/Messages", strings.NewReader(body))
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)
	for i := range 2 {
		var event string
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				t.Fatalf("event %d: %v", i, err)
			}
			event += line
			if line == "\n" {
				break
			}
		}
		if want := fmt.Sprintf("event: ping\ndata: {\"n\":%d}\n\n", i); event != want {
			t.Fatalf("event %d is %q, want %q", i, event, want)
		}
	}
	if method != "POST" || uri != "/v1/messages" || got != body || len(auth) != 0 {
		t.Errorf("the server got %s %s %q with credentials %q", method, uri, got, auth)
	}
}

func TestDialIgnoresItsAddress(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	c, err := Dial(sock)(context.Background(), "198.51.100.1:80")
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
}

func TestACallWithNoServerOnTheSocketGets502(t *testing.T) {
	p := Provider()
	s, err := inference.New(inference.Config{Name: "main.llama", Provider: p, Upstream: p.Origin,
		Dial: Dial(filepath.Join(t.TempDir(), "none.sock")), Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	sock := servicetest.Listen(t, service.Handler(s.Services()...))
	resp := servicetest.Post(t, sock, "/ab/cd", "/main.llama/Messages", strings.NewReader(`{}`))
	defer resp.Body.Close()
	if resp.StatusCode != 502 {
		t.Errorf("status %d, want 502", resp.StatusCode)
	}
}

func TestAStreamWhoseDeltaStatesTheOutputAloneGivesTheOutputAndNoCacheWrite(t *testing.T) {
	const stream = "event: message_start\n" +
		`data: {"type":"message_start","message":{"model":"llama-test","usage":{"input_tokens":20,"cache_read_input_tokens":4,"output_tokens":0}}}` + "\n\n" +
		"event: message_delta\n" +
		`data: {"type":"message_delta","delta":{},"usage":{"output_tokens":9}}` + "\n\n"
	s := start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The service asks for a close after the answer, so an answer before the
		// whole body can break the write of the rest of it.
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, stream)
	}))
	sock := servicetest.Listen(t, service.Handler(s.Services()...))
	resp := servicetest.Post(t, sock, "/ab/cd", "/main.llama/Messages", strings.NewReader(`{"stream":true}`))
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	facts, err := service.ReadFacts(resp.Trailer)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range facts {
		got = append(got, f.Key+"="+f.Value)
	}
	want := "gen_ai.response.model=llama-test,gen_ai.usage.input_tokens=24,gen_ai.usage.cache_read.input_tokens=4,gen_ai.usage.output_tokens=9"
	if string(b) != stream || strings.Join(got, ",") != want {
		t.Errorf("the body is %q and the facts %q, want %q", b, got, want)
	}
}
