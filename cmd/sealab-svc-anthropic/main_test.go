package main

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

// TestMain lets a test run the command in a process of its own, as the
// image's entry point does: SEALAB_TEST_MAIN holds the arguments as JSON.
func TestMain(m *testing.M) {
	if args := os.Getenv("SEALAB_TEST_MAIN"); args != "" {
		var argv []string
		if err := json.Unmarshal([]byte(args), &argv); err != nil {
			os.Exit(99)
		}
		os.Exit(run(argv, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

// keyDir makes a new directory of mode 0700, as the service needs for the
// directory of a key, and returns its path. t.TempDir gives mode 0755.
func keyDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(t.TempDir(), "key")
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestTheInstanceRefusesToStartWithAKeyFileThatOthersCanRead(t *testing.T) {
	const key = "sk-test-not-a-key"
	p := filepath.Join(keyDir(t), "main.key")
	if err := os.WriteFile(p, []byte(key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	sock := filepath.Join(t.TempDir(), "inference.sock")
	code := run([]string{"--name", "main.anthropic", "--socket", sock, "--key", p}, io.Discard, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "0644") || strings.Contains(stderr.String(), key) {
		t.Fatalf("exit %d, stderr %q; want 1 and a message that names the mode and not the key", code, stderr.String())
	}
	if _, err := os.Stat(sock); err == nil {
		t.Fatal("the refused instance made its socket")
	}
}

func TestTheInstanceRefusesToStartWithAKeyInADirectoryThatOthersCanRead(t *testing.T) {
	const key = "sk-test-not-a-key"
	dir := filepath.Join(t.TempDir(), "main")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "key")
	if err := os.WriteFile(p, []byte(key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	sock := filepath.Join(t.TempDir(), "inference.sock")
	code := run([]string{"--name", "main.anthropic", "--socket", sock, "--key", p}, io.Discard, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "directory") || !strings.Contains(stderr.String(), "0755") || strings.Contains(stderr.String(), key) {
		t.Fatalf("exit %d, stderr %q; want 1 and a message that names the directory's mode and not the key", code, stderr.String())
	}
	if _, err := os.Stat(sock); err == nil {
		t.Fatal("the refused instance made its socket")
	}
}

func TestTheInstanceNeedsItsFlags(t *testing.T) {
	var stderr strings.Builder
	code := run([]string{"--name", "main.anthropic"}, io.Discard, &stderr)
	if code == 0 || !strings.Contains(stderr.String(), "--key") {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
}

// A kind that is wrong is the first refusal, whatever else is missing.
func TestTheKindIsCheckedBeforeTheCommonFlags(t *testing.T) {
	var stderr strings.Builder
	code := run([]string{"--kind", "bogus"}, io.Discard, &stderr)
	if code == 0 || !strings.Contains(stderr.String(), "--kind") || strings.Contains(stderr.String(), "--name") {
		t.Fatalf("exit %d, stderr %q; want the refusal of the kind", code, stderr.String())
	}
}

func TestTheInstanceRefusesTheOldUpstreamFlag(t *testing.T) {
	p := filepath.Join(keyDir(t), "main.key")
	if err := os.WriteFile(p, []byte("sk-test-not-a-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(t.TempDir(), "inference.sock")
	var stderr strings.Builder
	code := run([]string{"--name", "main.anthropic", "--socket", sock, "--key", p, "--upstream", "http://127.0.0.1:1"}, io.Discard, &stderr)
	if code == 0 || !strings.Contains(stderr.String(), "flag provided but not defined: -upstream") {
		t.Fatalf("exit %d, stderr %q; want a refusal as of any unknown flag", code, stderr.String())
	}
	if _, err := os.Stat(sock); err == nil {
		t.Fatal("the refused instance made its socket")
	}
}

func TestTheInstanceRefusesABoundBelowOne(t *testing.T) {
	for _, flag := range []string{"--max-calls", "--max-calls-per-realm"} {
		var stderr strings.Builder
		sock := filepath.Join(t.TempDir(), "inference.sock")
		code := run([]string{"--name", "main.anthropic", "--socket", sock, "--key", "/nonexistent", flag, "0"}, io.Discard, &stderr)
		if code == 0 || !strings.Contains(stderr.String(), flag) {
			t.Fatalf("%s 0: exit %d, stderr %q", flag, code, stderr.String())
		}
	}
}

func TestTheInstanceRefusesAnotherKindAtItsStart(t *testing.T) {
	p := filepath.Join(keyDir(t), "main.key")
	if err := os.WriteFile(p, []byte("sk-test-not-a-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"bearer", "Token", "", "oauth"} {
		var stderr strings.Builder
		sock := filepath.Join(t.TempDir(), "inference.sock")
		code := run([]string{"--name", "main.anthropic", "--socket", sock, "--key", p, "--kind", kind}, io.Discard, &stderr)
		if code == 0 || !strings.Contains(stderr.String(), "--kind") || !strings.Contains(stderr.String(), "auto") || !strings.Contains(stderr.String(), "key") || !strings.Contains(stderr.String(), "token") {
			t.Errorf("--kind %q: exit %d, stderr %q", kind, code, stderr.String())
		}
		if _, err := os.Stat(sock); err == nil {
			t.Errorf("--kind %q: the refused instance made its socket", kind)
		}
	}
}

// TestTheInstanceNamesItsKindAtItsStart starts an instance in a process of its
// own, reads its line at the start, and stops it.
func TestTheInstanceNamesItsKindAtItsStart(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(keyDir(t), "main.key")
	if err := os.WriteFile(p, []byte("sk-test-not-a-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{nil, "kind=auto"},
		{[]string{"--kind", "auto"}, "kind=auto"},
		{[]string{"--kind", "key"}, "kind=key"},
		{[]string{"--kind", "token"}, "kind=token"},
	} {
		args := append([]string{"--name", "main.anthropic", "--socket", filepath.Join(dir, "inference.sock"), "--key", p}, c.args...)
		data, _ := json.Marshal(args)
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), "SEALAB_TEST_MAIN="+string(data))
		errOut, err := cmd.StderrPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		var line string
		br := bufio.NewReader(errOut)
		for {
			l, err := br.ReadString('\n')
			if err != nil {
				break
			}
			if strings.Contains(l, "the inference service serves") {
				line = l
				break
			}
		}
		cmd.Process.Signal(syscall.SIGTERM)
		io.Copy(io.Discard, br)
		cmd.Wait()
		if !strings.Contains(line, c.want) || strings.Contains(line, "sk-test-not-a-key") {
			t.Errorf("%q: the line at the start is %q, want %s", c.args, line, c.want)
		}
	}
}

// TestTheInstanceServesOnItsSocket runs the binary as the unit does, with
// the kind auto, and passes one call to a stand-in of the provider.
func TestTheInstanceServesOnItsSocket(t *testing.T) {
	const key = "sk-ant-api03-made-up-not-a-key"
	got := make(chan http.Header, 1)
	standIn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		if r.URL.Path == "/v1/messages" {
			got <- r.Header.Clone()
		}
		io.WriteString(w, `{"type":"message","content":[]}`)
	}))
	defer standIn.Close()
	p := filepath.Join(keyDir(t), "key")
	if err := os.WriteFile(p, []byte(key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(t.TempDir(), "inference.sock")
	data, _ := json.Marshal([]string{"--name", "main.anthropic", "--socket", sock, "--key", p, "--insecure-upstream", standIn.URL})
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "SEALAB_TEST_MAIN="+string(data))
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Signal(syscall.SIGTERM); cmd.Wait() }()
	for i := 0; ; i++ {
		if info, err := os.Stat(sock); err == nil && info.Mode().Type() == os.ModeSocket {
			break
		}
		if i == 200 {
			t.Fatalf("no socket after 4 seconds: %s", stderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	resp := servicetest.Post(t, sock, "/ab", "/main.anthropic/Messages", strings.NewReader(`{"model":"m"}`))
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != `{"type":"message","content":[]}` {
		t.Fatalf("the answer is %d %q", resp.StatusCode, body)
	}
	if h := <-got; h.Get("X-Api-Key") != key {
		t.Fatalf("the stand-in got x-api-key %q", h.Get("X-Api-Key"))
	}
}
