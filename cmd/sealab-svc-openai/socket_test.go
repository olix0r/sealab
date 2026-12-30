package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/inference"
	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// TestMain lets a test run the command in a process of its own, as the
// image's entry point does: SEALAB_TEST_MAIN holds the arguments as
// JSON, and SEALAB_TEST_SOCKET the socket to serve on.
func TestMain(m *testing.M) {
	if args := os.Getenv("SEALAB_TEST_MAIN"); args != "" {
		var argv []string
		if err := json.Unmarshal([]byte(args), &argv); err != nil {
			os.Exit(99)
		}
		// The directory of the served names is in a task alone.
		inference.ServeNamed = func(ctx context.Context, name string, srv *http.Server) error {
			return service.ServeAt(ctx, os.Getenv("SEALAB_TEST_SOCKET"), srv, name)
		}
		os.Exit(run(argv, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

// TestOptionsStarReachesTheRulesOnTheRealSocket sends "OPTIONS *" to the
// socket of the running binary. Go's own handler of it answers 200 before the
// service's rules see the request.
func TestOptionsStarReachesTheRulesOnTheRealSocket(t *testing.T) {
	dir, err := os.MkdirTemp(t.TempDir(), "key")
	if err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "key")
	if err := os.WriteFile(key, []byte("sk-test-not-a-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(t.TempDir(), "inference.sock")
	data, _ := json.Marshal([]string{"--name", "main.openai", "--key", key})
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "SEALAB_TEST_MAIN="+string(data), "SEALAB_TEST_SOCKET="+sock)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Signal(syscall.SIGTERM); cmd.Wait() }()
	conn := servicetest.Delivered(t, sock, servicetest.Delivery{Caller: "/ab", Name: "main.openai"})
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write([]byte("OPTIONS * HTTP/1.1\r\nHost: sealab\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(line, "HTTP/1.1 404 ") {
		t.Fatalf("the status line is %q, want 404 from the rules", line)
	}
}
