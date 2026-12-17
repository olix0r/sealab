package main

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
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
	data, _ := json.Marshal([]string{"--name", "main.antigravity", "--socket", sock, "--key", key})
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "SEALAB_TEST_MAIN="+string(data))
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Signal(syscall.SIGTERM); cmd.Wait() }()
	var conn net.Conn
	for i := 0; ; i++ {
		if conn, err = net.Dial("unix", sock); err == nil {
			break
		}
		if i == 200 {
			t.Fatalf("no socket after 4 seconds: %s", stderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write([]byte("OPTIONS * HTTP/1.1\r\nHost: sealab\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(line, "HTTP/1.1 400 ") {
		t.Fatalf("the status line is %q, want 400 from the rules", line)
	}
}
