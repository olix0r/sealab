package main

import (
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
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/gitservice"
	"tangled.org/olix0r.net/sealab/internal/service"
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
			continue // This is a task of a daemon that serves.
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
// does, and sends a push whose body stops after its first bytes.
func TestACallWhoseBodyStopsEndsAfterTheTimeout(t *testing.T) {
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
	ln, err := net.Listen("unix", filepath.Join(sock, "s.sock"))
	if err != nil {
		t.Fatal(err)
	}
	srv := server(s.Handler(), time.Second)
	go srv.Serve(ln)
	defer srv.Close()

	pr, pw := io.Pipe()
	defer pw.Close()
	go pw.Write([]byte("0000"))
	// The test's own bound: the client waits for its body, also after a
	// timeout of its own.
	time.AfterFunc(15*time.Second, func() { pw.CloseWithError(io.ErrUnexpectedEOF) })
	c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(sock, "s.sock"))
	}}}
	req, _ := http.NewRequest(http.MethodPost, "http://sealab/git.test/Push", pr)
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
