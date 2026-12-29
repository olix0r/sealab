package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/gitservice"
	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

func TestTheServiceNeedsItsFlags(t *testing.T) {
	for args, want := range map[*[]string]string{
		&[]string{"--name", "git.sealab"}:                                                     "--remote",
		&[]string{"--name", "git.sealab", "--socket", "/s", "--state", "/d"}:                  "--remote",
		&[]string{"--name", "git.sealab", "--socket", "s", "--state", "/d", "--remote", "/r"}: "--socket needs an absolute path",
		&[]string{"--name", "git.sealab", "--state", "/d", "--remote", "/r"}:                  "without --socket",
		&[]string{"--name", "git.sealab", "--socket", "/s", "--state", "d", "--remote", "/r"}: "absolute --state",
	} {
		if _, err := os.Stat(service.ServeDir); err == nil && want == "without --socket" {
			continue // This is a task that serves.
		}
		var stderr strings.Builder
		if code := run(*args, io.Discard, &stderr); code != 1 || !strings.Contains(stderr.String(), want) {
			t.Errorf("%v: exit %d, stderr %q", args, code, stderr.String())
		}
	}
}

func TestTheServiceRefusesAPatternThatIsNoRef(t *testing.T) {
	var stderr strings.Builder
	code := run([]string{"--allow", "heads/main"}, io.Discard, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "refs/") {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
}

func TestTheServiceRefusesAKeyThatOthersCanRead(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is missing")
	}
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	os.WriteFile(key, []byte("not a key\n"), 0o644)
	os.Chmod(key, 0o644)
	os.WriteFile(filepath.Join(dir, "known_hosts"), nil, 0o600)
	var stderr strings.Builder
	code := run([]string{"--name", "git.sealab", "--socket", filepath.Join(dir, "s.sock"), "--state", filepath.Join(dir, "state"), "--remote", "/r", "--key", key}, io.Discard, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "0644") || strings.Contains(stderr.String(), "not a key") {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	os.Chmod(key, 0o700)
	stderr.Reset()
	code = run([]string{"--name", "git.sealab", "--socket", filepath.Join(dir, "s.sock"), "--state", filepath.Join(dir, "state"), "--remote", "/r", "--key", key}, io.Discard, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "0700") {
		t.Fatalf("a key of mode 0700: exit %d, stderr %q", code, stderr.String())
	}
	os.Chmod(key, 0o600)
	os.Remove(filepath.Join(dir, "known_hosts"))
	stderr.Reset()
	code = run([]string{"--name", "git.sealab", "--socket", filepath.Join(dir, "s.sock"), "--state", filepath.Join(dir, "state"), "--remote", "/r", "--key", key}, io.Discard, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "known_hosts") {
		t.Fatalf("without known_hosts: exit %d, stderr %q", code, stderr.String())
	}
}

func TestTheServiceTakesItsBounds(t *testing.T) {
	for _, args := range [][]string{{"--max-push", "0"}, {"--max-calls", "0"}, {"--timeout", "0s"}} {
		var stderr strings.Builder
		code := run(append([]string{"--name", "git.sealab", "--socket", "/s", "--state", "/d", "--remote", "/r"}, args...), io.Discard, &stderr)
		if code != 1 || !strings.Contains(stderr.String(), args[0]+" must be above 0") {
			t.Errorf("%v: exit %d, stderr %q", args, code, stderr.String())
		}
	}
}

// TestACallWhoseBodyStopsEndsAfterTheTimeout serves the service as serve
// does, the old way and by connect/v1, and sends a push whose body stops after
// its first bytes.
func TestACallWhoseBodyStopsEndsAfterTheTimeout(t *testing.T) {
	for name, connect := range map[string]string{"stream": "", "connect": "1"} {
		t.Run(name, func(t *testing.T) { bodyStops(t, connect) })
	}
}

func bodyStops(t *testing.T, connect string) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is missing")
	}
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote.git")
	if out, err := exec.Command("git", "init", "--quiet", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	s, err := gitservice.New(gitservice.Config{
		Name: "git.test", Remote: remote, Copy: filepath.Join(dir, "copy.git"), Allow: []string{"refs/heads/*"},
		Log: slog.New(slog.DiscardHandler), Env: []string{"PATH=" + os.Getenv("PATH")}, Timeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	sock, err := os.MkdirTemp("", "gs")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sock)
	t.Setenv("SEALAB_CONNECT", connect)
	socket := filepath.Join(sock, "s.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- service.ServeAt(ctx, socket, "git.test", server(s.Handler(), time.Second)) }()
	defer func() { cancel(); <-done }()

	pr, pw := io.Pipe()
	defer pw.Close()
	go pw.Write([]byte("0000"))
	// The test's own bound: the client waits for its body, also after a
	// timeout of its own.
	time.AfterFunc(15*time.Second, func() { pw.CloseWithError(io.ErrUnexpectedEOF) })
	var c *http.Client
	path := "/git.test/Push"
	if connect != "" {
		c, path = servicetest.H2Client(servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/r", Name: "git.test"})), "/Push"
	} else {
		for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
			if c, err := net.Dial("unix", socket); err == nil {
				c.Close()
				break
			} else if time.Now().After(end) {
				t.Fatal(err)
			}
		}
		c = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}}}
	}
	req, _ := http.NewRequest(http.MethodPost, "http://sealab"+path, pr)
	req.Header.Set(service.ScopeHeader, "/r")
	began := time.Now()
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("the call did not end with an answer: %v", err)
	}
	defer resp.Body.Close()
	var e service.Error
	json.NewDecoder(resp.Body).Decode(&e)
	if d := time.Since(began); d > 5*time.Second || e.Code != service.Unavailable || !strings.Contains(e.Message, "--timeout") {
		t.Errorf("after %v: %d %+v", d, resp.StatusCode, e)
	}
}

// TestTheStartLineNamesTheAddress serves as a service of the host, reads the
// line of the start, and stops the service.
func TestTheStartLineNamesTheAddress(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is missing")
	}
	for address, want := range map[string]bool{"host.sealab.internal": true, "": false} {
		dir := t.TempDir()
		key := filepath.Join(dir, "key")
		for _, f := range []string{key, filepath.Join(dir, "known_hosts")} {
			if err := os.WriteFile(f, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		sock, err := os.MkdirTemp("", "gs")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(sock)
		pr, pw := io.Pipe()
		done := make(chan int, 1)
		args := []string{"--name", "git.sealab", "--socket", filepath.Join(sock, "s.sock"), "--state", filepath.Join(dir, "state"), "--remote", "src@box:sealab.git", "--key", key}
		if address != "" {
			args = append(args, "--address", address)
		}
		go func() {
			done <- run(args, io.Discard, pw)
			pw.Close()
		}()
		line, err := bufio.NewReader(pr).ReadString('\n')
		if err != nil || !strings.Contains(line, "the git service serves") {
			t.Fatalf("the first line: %q, %v", line, err)
		}
		if got := strings.Contains(line, " address="+address+" "); want && !got || !want && strings.Contains(line, "address=") {
			t.Errorf("address %q: %s", address, line)
		}
		go io.Copy(io.Discard, pr)
		// The service takes the signal from before its first line.
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		if code := <-done; code != 0 {
			t.Errorf("exit %d", code)
		}
	}
}

func TestTheServiceTakesItsAddress(t *testing.T) {
	var stdout, stderr strings.Builder
	if code := run([]string{"--help"}, &stdout, io.Discard); code != 0 || !strings.Contains(stdout.String(), "[--address ADDRESS]") {
		t.Errorf("help: exit %d, %q", code, stdout.String())
	}
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	for _, f := range []string{key, filepath.Join(dir, "known_hosts")} {
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	code := run([]string{"--name", "git.sealab", "--socket", filepath.Join(dir, "s.sock"), "--state", filepath.Join(dir, "state"), "--remote", "/r", "--key", key, "--address", "box"}, io.Discard, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "--address") || !strings.Contains(stderr.String(), "not over SSH") {
		t.Errorf("a remote at a path: exit %d, stderr %q", code, stderr.String())
	}
}
