package linker

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// stillRealm serves the demo realm with a short stillness. Its service holds
// /Silent until its call ends, answers /Drip with n bytes, one every gap, and
// reads a body that /Eat gets to its end before it answers "done".
func stillRealm(t *testing.T, still time.Duration) string {
	t.Helper()
	upstream := serveUnix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/Silent"):
			<-r.Context().Done()
		case strings.HasSuffix(r.URL.Path, "/Drip"):
			for range 10 {
				io.WriteString(w, "x")
				w.(http.Flusher).Flush()
				time.Sleep(still / 3)
			}
		case strings.HasSuffix(r.URL.Path, "/Eat"):
			io.Copy(io.Discard, r.Body)
			io.WriteString(w, "done")
		}
	}))
	socket, _, _ := boundRealm(t, upstream, 256, still)
	return socket
}

func TestAStillCallOnHTTP2IsResetAndAMovingCallBesideItIsNot(t *testing.T) {
	const still = 300 * time.Millisecond
	c := dialH2(t, stillRealm(t, still), true)
	silent, _ := c.open(h2req("GET", "/"+readService+"/Silent"), true)
	drip, _ := c.open(h2req("GET", "/"+readService+"/Drip"), true)
	if s := c.wait(silent, 5*still); !s.reset {
		t.Fatalf("the silent call is not reset: frames %v", s.frames)
	}
	if s := c.wait(drip, 5*time.Second); s.reset || !s.end || s.n != 10 {
		t.Fatalf("the moving call: reset %v, %d bytes, end %v; want 10 bytes and the end", s.reset, s.n, s.end)
	}
}

func TestAPingDoesNotKeepAStillCallOnHTTP2(t *testing.T) {
	const still = 300 * time.Millisecond
	c := dialH2(t, stillRealm(t, still), true)
	silent, _ := c.open(h2req("GET", "/"+readService+"/Silent"), true)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(still / 10):
				c.ping()
			}
		}
	}()
	if s := c.wait(silent, 5*still); !s.reset {
		t.Fatalf("the silent call is not reset: frames %v", s.frames)
	}
}

func TestAnAnswerThatMovesWithinTheStillnessEndsWholeOnHTTP2(t *testing.T) {
	const still = 300 * time.Millisecond
	c := dialH2(t, stillRealm(t, still), true)
	id, _ := c.open(h2req("GET", "/"+readService+"/Drip"), true)
	start := time.Now()
	s := c.wait(id, 5*time.Second)
	if s.reset || !s.end || s.n != 10 || time.Since(start) < 3*still {
		t.Fatalf("the answer: reset %v, %d bytes, end %v after %v; want 10 bytes over more than %v", s.reset, s.n, s.end, time.Since(start), 3*still)
	}
}

func TestABodyThatMovesWithinTheStillnessEndsWholeOnHTTP2(t *testing.T) {
	const still = 300 * time.Millisecond
	c := dialH2(t, stillRealm(t, still), true)
	id, _ := c.open(h2req("POST", "/"+readService+"/Eat"), false)
	for range 10 {
		c.data(id, []byte("x"), false)
		time.Sleep(still / 3)
	}
	c.data(id, nil, true)
	if s := c.wait(id, 5*time.Second); s.reset || s.body.String() != "done" {
		t.Fatalf("the call: reset %v, %q; want the answer \"done\"", s.reset, s.body.String())
	}
}
