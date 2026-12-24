// The tests serve the inbox as the front of a harness does, with Name and
// Serve, and call it as a task sees it.
package inbox_test

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/inbox"
	"tangled.org/olix0r.net/sealab/service"
)

// run is one inbox of a task.
type run struct {
	// c is the configuration of Serve, and value that of inbox.Var.
	c      inbox.Config
	value  string
	stderr syncBuffer
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// inboxRun is an inbox with a directory of the test as the directory of the
// served names, and one for the local address.
func inboxRun(t *testing.T) *run {
	t.Helper()
	dir := shortDir(t)
	r := &run{}
	r.c = inbox.Config{ServeDir: filepath.Join(dir, "serve"), Dir: filepath.Join(dir, "addr"), Prefix: "claude", Stderr: &r.stderr}
	if err := os.Mkdir(r.c.ServeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *run) errput() string { return r.stderr.String() }

// serve names the inbox by r.value and serves it.
func (r *run) serve() (end func(), err error) {
	c := r.c
	if c.Name, err = inbox.Name(r.value); err != nil {
		return nil, err
	}
	return inbox.Serve(c)
}

// during serves the inbox, calls f, and ends the inbox.
func (r *run) during(t *testing.T, f func()) {
	t.Helper()
	end, err := r.serve()
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	f()
}

// sealabError reads an answer that is an error of sealab's own.
func sealabError(body []byte) (code, message string, ok bool) {
	var e struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if service.Decode(body, &e) != nil || e.Code == "" {
		return "", "", false
	}
	return e.Code, e.Message, true
}

func unixClient(socket string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}
}

// shortDir is a temporary directory with a short path, because the path of a
// unix socket has at most 107 bytes and t.TempDir holds the test's name.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ag")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}
