// The tests run the inbox as the proxy serves it, through proxy.Run, so that
// they hold what a task sees.
package inbox_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/proxy"
	"tangled.org/olix0r.net/sealab/service"
)

// emptyRealm is a realm socket of a realm that holds no name, so that the proxy
// serves the inbox alone and says nothing.
var emptyRealm = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		service.WriteError(w, service.Errorf(service.NotFound, "not found"))
		return
	}
	io.WriteString(w, `{"services":[]}`)
})

type run struct {
	c      proxy.Config
	dir    string
	stdout *os.File
	stderr *os.File
}

func newRun(t *testing.T, sock, script string) *run {
	t.Helper()
	dir := shortDir(t)
	stdout, _ := os.Create(filepath.Join(dir, "stdout"))
	stderr, _ := os.Create(filepath.Join(dir, "stderr"))
	t.Cleanup(func() { stdout.Close(); stderr.Close() })
	return &run{dir: dir, stdout: stdout, stderr: stderr, c: proxy.Config{
		Socket:  sock,
		Dir:     filepath.Join(dir, "addr"),
		Path:    "/bin/sh",
		Args:    []string{"sh", "-c", script},
		Environ: []string{"PATH=/usr/bin:/bin", "DIR=" + dir},
		Stdout:  stdout,
		Stderr:  stderr,
		Signals: make(chan os.Signal, 1),
	}}
}

func (r *run) errput() string {
	data, _ := os.ReadFile(r.stderr.Name())
	return string(data)
}

func (r *run) path(name string) string { return filepath.Join(r.dir, name) }

func (r *run) ran() bool {
	_, err := os.Stat(r.path("ran"))
	return err == nil
}

// holdScript is a command that records that it ran, waits for the file go, and
// exits with 3.
const holdScript = `: > "$DIR/ran"
: > "$DIR/ready"
while [ ! -e "$DIR/go" ]; do sleep 0.02; done
exit 3`

type result struct {
	status int
	err    error
}

func (r *run) start() chan result {
	done := make(chan result, 1)
	go func() {
		status, err := proxy.Run(context.Background(), r.c)
		done <- result{status, err}
	}()
	return done
}

// during runs the proxy with the command of holdScript, calls f once the
// command waits, and returns the proxy's status and error.
func (r *run) during(t *testing.T, f func()) (int, error) {
	t.Helper()
	done := r.start()
	for range 500 {
		if _, err := os.Stat(r.path("ready")); err == nil {
			break
		}
		select {
		case res := <-done:
			return res.status, res.err
		case <-time.After(10 * time.Millisecond):
		}
	}
	f()
	os.WriteFile(r.path("go"), nil, 0o600)
	select {
	case res := <-done:
		return res.status, res.err
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not end")
		return 0, nil
	}
}

// runBounded runs the proxy and fails the test when Run does not end within a
// few seconds. It then ends the command of holdScript.
func (r *run) runBounded(t *testing.T) (int, error) {
	t.Helper()
	done := r.start()
	select {
	case res := <-done:
		return res.status, res.err
	case <-time.After(3 * time.Second):
		os.WriteFile(r.path("go"), nil, 0o600)
		<-done
		t.Fatal("Run did not end: it started the command and waited for it")
		return 0, nil
	}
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
