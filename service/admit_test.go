package service_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/gitservice"
	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// spanOf waits for a span of the realm with the name and the status code, and
// returns the code of the status of the span.
func spanOf(t *testing.T, r *realm, name, status string) int {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		_, bodies := r.got()
		for _, b := range bodies {
			_, body, _ := strings.Cut(b, " ")
			var e exported
			if err := json.Unmarshal([]byte(body), &e); err != nil {
				t.Fatal(err)
			}
			sp := e.ResourceSpans[0].ScopeSpans[0].Spans[0]
			for _, a := range sp.Attributes {
				if sp.Name == name && a.Key == "http.response.status_code" && a.Value.IntValue == status {
					return sp.Status.Code
				}
			}
		}
		if time.Now().After(end) {
			t.Fatalf("no span of %s with the status %s in %q", name, status, bodies)
		}
	}
}

// Admit takes a call of its caller before the handler runs, and its release
// comes after the call. A call that it refuses has its error as the answer and
// a span, and the handler does not run.
func TestAdmitTakesOrRefusesACall(t *testing.T) {
	r := newRealm(t, true)
	var full atomic.Bool
	var ran, released atomic.Int32
	socket, _ := serveConnect(t, service.Handler(service.Service{Name: "messages", Description: "d", Endpoints: []service.Endpoint{{
		Name: "Ask", Description: "d",
		Call: service.Stream(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { ran.Add(1) })),
		Admit: func(ctx context.Context) (func(), error) {
			if p, err := service.Scope(ctx); err != nil || p.String() != "/a" {
				t.Errorf("the scope of Admit is %v, %v", p, err)
			}
			if full.Load() {
				return nil, service.Errorf(service.Unavailable, "full")
			}
			return func() { released.Add(1) }, nil
		},
	}}}))
	h2 := servicetest.H2Client(servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/a", Name: "messages"}))
	if status, _, body := get(t, h2, "POST", "/Ask", ""); status != 200 || ran.Load() != 1 || released.Load() != 1 {
		t.Errorf("taken: %d %s, %d runs, %d releases", status, body, ran.Load(), released.Load())
	}
	full.Store(true)
	if status, _, body := get(t, h2, "POST", "/Ask", ""); status != 503 || !strings.Contains(body, "full") || ran.Load() != 1 || released.Load() != 1 {
		t.Errorf("refused: %d %s, %d runs, %d releases", status, body, ran.Load(), released.Load())
	}
	if code := spanOf(t, r, "Ask", "503"); code != 2 {
		t.Errorf("the span of a refused call has the status %d", code)
	}
}

// A call that the git service refuses at its bound of calls has a span, as each
// call has.
func TestACallThatTheGitServiceRefusesHasASpan(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is missing")
	}
	r := newRealm(t, true)
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote.git")
	if out, err := exec.Command("git", "init", "--quiet", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	s, err := gitservice.New(gitservice.Config{
		Name: "git", Remote: remote, Copy: filepath.Join(dir, "copy.git"), Allow: []string{"refs/heads/*"},
		Log: slog.New(slog.DiscardHandler), Env: []string{"PATH=" + os.Getenv("PATH")}, MaxCalls: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	socket, _ := serveConnect(t, s.Handler(), "git")
	client := servicetest.Client(t, socket, servicetest.Delivery{Caller: "/a", Name: "git"})
	// The body of this Push does not end, so the call holds the one place. The
	// client sends the body only after "100 Continue", which the server sends
	// when the handler reads: the place is taken when the write returns.
	client.Transport.(*http.Transport).ExpectContinueTimeout = time.Minute
	body, more := io.Pipe()
	req, err := http.NewRequest(http.MethodPost, "http://sealab/Push", body)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = 100
	req.Header.Set("Expect", "100-continue")
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resp, err := client.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	defer func() {
		more.Close()
		<-done
	}()
	if _, err := more.Write([]byte("0")); err != nil {
		t.Fatal(err)
	}
	resp, err := client.Post("http://sealab/Refs", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("Refs beside a Push: %d, want 503", resp.StatusCode)
	}
	if code := spanOf(t, r, "Refs", "503"); code != 2 {
		t.Errorf("the span of the refused Refs has the status %d", code)
	}
}
