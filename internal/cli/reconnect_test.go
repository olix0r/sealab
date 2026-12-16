package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// closer serves the Linker of h on a socket of its own, and closes the
// connection of the first call of each endpoint in cut, as a Linker that
// restarts closes the calls that it holds. A Wait is cut only when it holds.
type closer struct {
	mu  sync.Mutex
	cut map[string]bool
	// closed counts the calls that it closed.
	closed int
}

func (c *closer) serve(t *testing.T, h *testHost) string {
	t.Helper()
	sock := filepath.Join(filepath.Dir(h.root), "closer.sock")
	serveFor(t, sock, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		endpoint := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		var in struct {
			Hold int `json:"timeout_seconds"`
		}
		json.Unmarshal(body, &in)
		c.mu.Lock()
		cut := c.cut[endpoint] && (endpoint != "Wait" || in.Hold > 0)
		if cut {
			delete(c.cut, endpoint)
			c.closed++
		}
		c.mu.Unlock()
		if !cut {
			h.handler.ServeHTTP(w, r)
			return
		}
		if endpoint == "Wait" {
			// The call is held for a while, as the Linker holds it.
			time.Sleep(100 * time.Millisecond)
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	}))
	return sock
}

func (c *closer) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// startedID waits until the stand-in Runner has started n tasks, and returns
// the id of the last.
func startedID(t *testing.T, h *testHost, n int) string {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		h.runner.mu.Lock()
		got := len(h.runner.starts)
		var id string
		if got >= n {
			id = h.runner.starts[n-1].ID
		}
		h.runner.mu.Unlock()
		if id != "" {
			return id
		}
	}
	t.Fatal("no task started")
	return ""
}

// "task wait" and "task output" call again after the Linker closed their
// call.
func TestTaskWaitAndOutputOutliveALinkerThatClosesTheCall(t *testing.T) {
	h := newTaskHost(t)
	id := h.task(t, "daftpunk")
	c := &closer{cut: map[string]bool{"Wait": true, "Output": true}}
	sock := c.serve(t, h)
	done := make(chan int)
	go func() {
		code, _, _ := sealabAt(sock, "task", "wait", id)
		done <- code
	}()
	waitUntilCLI(t, func() bool { return c.count() == 1 })
	h.runner.end(id, 3, "three\n")
	if code := <-done; code != 3 {
		t.Fatalf("task wait exited %d, want 3", code)
	}
	if code, out, errb := sealabAt(sock, "task", "output", id); code != 0 || out != "three\n" {
		t.Fatalf("task output: exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

func waitUntilCLI(t *testing.T, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the condition did not come to hold")
		}
	}
}
