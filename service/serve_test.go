package service

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestServeUnix(t *testing.T) {
	dir, err := os.MkdirTemp("", "s")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "a.sock")

	// A stale socket file from an earlier process is replaced.
	old, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	old.(*net.UnixListener).SetUnlinkOnClose(false)
	old.Close()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") })}
	go func() { done <- ServeUnix(ctx, sock, srv) }()

	c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
	var resp *http.Response
	for i := 0; i < 100; i++ {
		if resp, err = c.Get("http://x/"); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(resp.Body); string(b) != "ok" {
		t.Errorf("body %q", b)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("ServeUnix: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ServeUnix did not return after cancel")
	}
}

func TestServeUnixRefusesAFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f")
	os.WriteFile(p, []byte("data"), 0o600)
	err := ServeUnix(context.Background(), p, &http.Server{})
	if err == nil {
		t.Fatal("ServeUnix replaced a regular file")
	}
	if b, _ := os.ReadFile(p); string(b) != "data" {
		t.Error("the file changed")
	}
}

// notifySocket listens on a unix datagram socket, as systemd does for a unit
// of type notify, and returns its path and the channel of what it receives.
func notifySocket(t *testing.T) (string, <-chan string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "n")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "notify")
	pc, err := net.ListenPacket("unixgram", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	got := make(chan string, 4)
	go func() {
		buf := make([]byte, 64)
		for {
			n, _, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			got <- string(buf[:n])
		}
	}()
	return path, got
}

func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "s")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func TestServeUnixWithSaysReadyWhenTheSocketTakesAConnection(t *testing.T) {
	notify, got := notifySocket(t)
	t.Setenv("NOTIFY_SOCKET", notify)
	sock := filepath.Join(shortDir(t), "a.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- ServeUnixWith(ctx, sock, &http.Server{}, nil) }()
	defer func() { cancel(); <-done }()
	select {
	case msg := <-got:
		if msg != "READY=1" {
			t.Fatalf("the message is %q", msg)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no message")
	}
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatalf("the socket takes no connection when the message arrives: %v", err)
	}
	c.Close()
	if info, err := os.Stat(sock); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the socket has mode %v, %v", info, err)
	}
}

func TestServeUnixWithSaysReadyToAnAbstractNotifySocket(t *testing.T) {
	name := fmt.Sprintf("sealab-test-%d-%d", os.Getpid(), time.Now().UnixNano())
	pc, err := net.ListenPacket("unixgram", "\x00"+name)
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	t.Setenv("NOTIFY_SOCKET", "@"+name)
	sock := filepath.Join(shortDir(t), "a.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- ServeUnixWith(ctx, sock, &http.Server{}, nil) }()
	defer func() { cancel(); <-done }()
	pc.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 64)
	n, _, err := pc.ReadFrom(buf)
	if err != nil || string(buf[:n]) != "READY=1" {
		t.Fatalf("the message is %q, %v", buf[:n], err)
	}
}

func TestServeUnixWithSendsNothingWithoutNotifySocket(t *testing.T) {
	_, got := notifySocket(t)
	t.Setenv("NOTIFY_SOCKET", "")
	sock := filepath.Join(shortDir(t), "a.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- ServeUnixWith(ctx, sock, &http.Server{}, nil) }()
	for i := 0; i < 100; i++ {
		if c, err := net.Dial("unix", sock); err == nil {
			c.Close()
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	select {
	case msg := <-got:
		t.Fatalf("a message %q arrived", msg)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestServeUnixWithFailsAndLeavesNoListenerWhenTheNotifySocketIsGone(t *testing.T) {
	dir := shortDir(t)
	t.Setenv("NOTIFY_SOCKET", filepath.Join(dir, "none"))
	sock := filepath.Join(dir, "a.sock")
	done := make(chan error, 1)
	go func() { done <- ServeUnixWith(context.Background(), sock, &http.Server{}, nil) }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "NOTIFY_SOCKET") {
			t.Fatalf("the error is %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ServeUnixWith does not return")
	}
	if c, err := net.Dial("unix", sock); err == nil {
		c.Close()
		t.Error("a listener remains")
	}
}

// serveForStop serves h on a new socket until the test calls the returned
// stop, which gives what ServeUnix returned, or fails the test when ServeUnix
// has not returned within within.
func serveForStop(t *testing.T, h http.Handler) (*http.Client, func(within time.Duration) error) {
	t.Helper()
	dir := shortDir(t)
	sock := filepath.Join(dir, "a.sock")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- ServeUnix(ctx, sock, &http.Server{Handler: h}) }()
	for i := 0; ; i++ {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		if i > 500 {
			t.Fatal("no socket")
		}
		time.Sleep(10 * time.Millisecond)
	}
	c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
	return c, func(within time.Duration) error {
		t.Helper()
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(within):
			t.Fatalf("ServeUnix did not return within %v of its stop", within)
			return nil
		}
	}
}

func TestServeUnixEndsAStreamAtItsStop(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "a\n")
		w.(http.Flusher).Flush()
		select {
		case <-Stopping(r.Context()):
			io.WriteString(w, "stopping\n")
		case <-r.Context().Done():
		}
	})
	c, stop := serveForStop(t, h)
	resp, err := c.Get("http://x/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	first := make([]byte, 2)
	if _, err := io.ReadFull(resp.Body, first); err != nil {
		t.Fatal(err)
	}
	if err := stop(2 * time.Second); err != nil {
		t.Errorf("ServeUnix: %v", err)
	}
	if rest, err := io.ReadAll(resp.Body); err != nil || string(rest) != "stopping\n" {
		t.Errorf("after the stop the stream gave %q, %v", rest, err)
	}
}

// A stop must not end a call that ends by itself: it has its grace.
// Stopping is a signal that a handler reads, not an end of the request's
// context.
func TestServeUnixLetsACallInProgressEndAtItsStop(t *testing.T) {
	started := make(chan struct{})
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-time.After(300 * time.Millisecond):
			io.WriteString(w, "done")
		case <-r.Context().Done():
		}
	})
	c, stop := serveForStop(t, h)
	got := make(chan string, 1)
	go func() {
		resp, err := c.Get("http://x/")
		if err != nil {
			got <- err.Error()
			return
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		got <- string(b)
	}()
	<-started
	if err := stop(5 * time.Second); err != nil {
		t.Errorf("ServeUnix: %v", err)
	}
	if s := <-got; s != "done" {
		t.Errorf("the call gave %q", s)
	}
}

func TestStoppingIsNilOutsideAServer(t *testing.T) {
	if Stopping(context.Background()) != nil {
		t.Error("Stopping of a context of no server is not nil")
	}
}

func serveNamedDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "n")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func getVia(t *testing.T, sock string) string {
	t.Helper()
	c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
	var err error
	for range 100 {
		var resp *http.Response
		if resp, err = c.Get("http://x/"); err == nil {
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			return string(b)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal(err)
	return ""
}

func TestServeNamedServesTwoNamesAtOnceWithMode0666(t *testing.T) {
	dir := serveNamedDir(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 2)
	for _, name := range []string{"one", "two.x"} {
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, name) })}
		go func() { done <- serveNamed(ctx, dir, name, srv) }()
	}
	for _, name := range []string{"one", "two.x"} {
		sock := filepath.Join(dir, name+".sock")
		if got := getVia(t, sock); got != name {
			t.Errorf("%s says %q", name, got)
		}
		info, err := os.Stat(sock)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o666 {
			t.Errorf("%s has mode %o, want 666", name, info.Mode().Perm())
		}
	}
	cancel()
	for range 2 {
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("serveNamed: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("serveNamed did not return after cancel")
		}
	}
}

func TestServeNamedRefusesABadName(t *testing.T) {
	dir := serveNamedDir(t)
	for _, name := range []string{"", "../x", "a/b", "a..b", ".a", "1a", "a b"} {
		if err := serveNamed(context.Background(), dir, name, &http.Server{}); err == nil {
			t.Errorf("name %q was served", name)
		}
	}
	if err := ServeNamed(context.Background(), "../x", &http.Server{}); err == nil {
		t.Error("ServeNamed took a bad name")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("a bad name left %d entries", len(entries))
	}
}

func TestServeNamedKeepsTheStoppingOfServeUnix(t *testing.T) {
	dir := serveNamedDir(t)
	ctx, cancel := context.WithCancel(context.Background())
	stopping := make(chan (<-chan struct{}), 1)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stopping <- Stopping(r.Context())
		io.WriteString(w, "ok")
	})}
	done := make(chan error, 1)
	go func() { done <- serveNamed(ctx, dir, "a", srv) }()
	getVia(t, filepath.Join(dir, "a.sock"))
	ch := <-stopping
	if ch == nil {
		t.Fatal("Stopping is nil")
	}
	cancel()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("Stopping did not close")
	}
	<-done
}

// A task that serves a name sends no READY, though a maker's environment
// holds NOTIFY_SOCKET: no task is a unit of type notify.
func TestServeNamedSendsNoReady(t *testing.T) {
	dir, err := os.MkdirTemp("", "cj")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	t.Setenv("NOTIFY_SOCKET", filepath.Join(dir, "absent.sock"))
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := serveNamed(ctx, dir, "inbox", &http.Server{Handler: http.NotFoundHandler()}); err != nil {
		t.Errorf("serveNamed with NOTIFY_SOCKET set: %v", err)
	}
}

// Podman kills a container 10 seconds after its SIGTERM, unless the unit says
// otherwise. A stop that waits out its grace must end before that, with time
// for what a program does after the server has stopped.
func TestTheGraceOfAStopEndsBeforeAContainersStopKills(t *testing.T) {
	const kill = 10 * time.Second
	if shutdownGrace > kill-time.Second {
		t.Errorf("shutdownGrace is %v, which leaves no time before the kill at %v", shutdownGrace, kill)
	}
}
