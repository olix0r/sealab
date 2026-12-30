package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	// The service runs the stand-in for the server under another name, a link
	// to this binary: the server inherits the service's environment, so only
	// the name tells the two apart.
	if filepath.Base(os.Args[0]) == fakeServerName {
		os.Exit(fakeServer(os.Args[1:]))
	}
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

const fakeServerName = "fake-llama-server"

// fakeServer listens on its last argument, the socket, and answers
// POST /v1/messages with its arguments and its process id. With --exit-now it
// exits with status 3 at once.
func fakeServer(args []string) int {
	if slices.Contains(args, "--exit-now") {
		return 3
	}
	if len(args) == 0 {
		return 98
	}
	socket := args[len(args)-1]
	os.WriteFile(filepath.Join(filepath.Dir(socket), "started"), nil, 0o600)
	ln, err := net.Listen("unix", socket)
	if err != nil {
		return 97
	}
	http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		if r.Method != "POST" || r.URL.Path != "/v1/messages" {
			http.Error(w, "no", 404)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"args": args, "pid": os.Getpid()})
	}))
	return 96
}

// startWithServer runs the service in a process of its own, with the stand-in
// as its server, and returns the process, its standard error and the socket.
func startWithServer(t *testing.T, dir string, serverArgs ...string) (*exec.Cmd, *strings.Builder, string) {
	t.Helper()
	server := linkServer(t, dir)
	sock := filepath.Join(dir, "llama.sock")
	argv := append([]string{"--name", "main.llama", "--server", server, "--"}, serverArgs...)
	cmd, stderr := startService(t, dir, sock, argv)
	return cmd, stderr, sock
}

// startService runs the command with argv in a process of its own, which serves
// on sock, with dir as the directory for temporary files.
func startService(t *testing.T, dir, sock string, argv []string) (*exec.Cmd, *strings.Builder) {
	t.Helper()
	data, _ := json.Marshal(argv)
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "SEALAB_TEST_MAIN="+string(data), "SEALAB_TEST_SOCKET="+sock, "TMPDIR="+dir)
	stderr := &strings.Builder{}
	cmd.Stderr = stderr
	// The server holds the pipe of stderr too, and outlives a killed service.
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	return cmd, stderr
}

// linkServer links the stand-in for the server into dir and returns the link.
func linkServer(t *testing.T, dir string) string {
	t.Helper()
	server := filepath.Join(dir, fakeServerName)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, server); err != nil {
		t.Fatal(err)
	}
	return server
}

// askServer calls the service until the server answers, and returns the
// server's answer.
func askServer(t *testing.T, sock string, stderr *strings.Builder) (args []string, pid int) {
	t.Helper()
	client := servicetest.Client(t, sock, servicetest.Delivery{Caller: "/ab/cd", Name: "main.llama"})
	for i := 0; ; i++ {
		if resp, err := client.Post("http://sealab/Messages", "application/json", strings.NewReader(`{"a":1}`)); err == nil {
			var got struct {
				Args []string `json:"args"`
				Pid  int      `json:"pid"`
			}
			err := json.NewDecoder(resp.Body).Decode(&got)
			resp.Body.Close()
			if resp.StatusCode == 200 && err == nil {
				t.Cleanup(func() { syscall.Kill(got.Pid, syscall.SIGKILL) })
				return got.Args, got.Pid
			}
		}
		if i == 250 {
			t.Fatalf("no answer of the server after 5 seconds: %s", stderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestACallReachesTheServerThatTheServiceRuns(t *testing.T) {
	dir, err := os.MkdirTemp("", "ll")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	// A file that a server left at the path would stop the next bind.
	if err := os.WriteFile(filepath.Join(dir, "upstream.sock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, sock := startWithServer(t, dir, "--model", "m.gguf")
	args, _ := askServer(t, sock, stderr)
	want := []string{"--model", "m.gguf", "--host", filepath.Join(dir, "upstream.sock")}
	if !slices.Equal(args, want) {
		t.Fatalf("the server got %q, want %q", args, want)
	}
}

func TestTheServerGetsTheSocketByTheFlagThatTheServiceNames(t *testing.T) {
	dir, err := os.MkdirTemp("", "ll")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "llama.sock")
	argv := []string{"--name", "main.llama", "--server", linkServer(t, dir), "--server-socket-flag", "--unix-socket", "--", "--model", "m.gguf"}
	_, stderr := startService(t, dir, sock, argv)
	args, _ := askServer(t, sock, stderr)
	want := []string{"--model", "m.gguf", "--unix-socket", filepath.Join(dir, "upstream.sock")}
	if !slices.Equal(args, want) {
		t.Fatalf("the server got %q, want %q", args, want)
	}
}

func TestTheServiceExitsWithStatus1WhenTheServerExits(t *testing.T) {
	dir, err := os.MkdirTemp("", "ll")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	cmd, stderr, _ := startWithServer(t, dir, "--exit-now")
	err = cmd.Wait()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 1 {
		t.Fatalf("the service ended with %v, want status 1; stderr %s", err, stderr.String())
	}
	if !strings.Contains(stderr.String(), "exit status 3") {
		t.Errorf("the error does not name the server's exit state: %s", stderr.String())
	}
}

func TestTheServiceStopsTheServerAtSIGTERM(t *testing.T) {
	dir, err := os.MkdirTemp("", "ll")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	cmd, stderr, sock := startWithServer(t, dir)
	_, pid := askServer(t, sock, stderr)
	cmd.Process.Signal(syscall.SIGTERM)
	if err := cmd.Wait(); err != nil {
		t.Fatalf("the service ended with %v, want status 0; stderr %s", err, stderr.String())
	}
	if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
		t.Errorf("the server's process %d is not gone: %v", pid, err)
	}
}

func TestACallReachesTheServerOnUpstreamSockInTheDirectoryForTemporaryFiles(t *testing.T) {
	dir, err := os.MkdirTemp("", "ll")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	ln, err := net.Listen("unix", filepath.Join(dir, "upstream.sock"))
	if err != nil {
		t.Fatal(err)
	}
	var got string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = r.Method + " " + r.URL.Path + " " + string(b)
		io.WriteString(w, `{"type":"message"}`)
	}))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	defer srv.Close()

	sock := filepath.Join(dir, "llama.sock")
	data, _ := json.Marshal([]string{"--name", "main.llama"})
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "SEALAB_TEST_MAIN="+string(data), "SEALAB_TEST_SOCKET="+sock, "TMPDIR="+dir)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	stop := func() {
		if !stopped {
			stopped = true
			cmd.Process.Signal(syscall.SIGTERM)
			cmd.Wait()
		}
	}
	defer stop()
	for i := 0; ; i++ {
		if c, err := net.Dial("unixpacket", sock); err == nil {
			c.Close()
			break
		}
		if i == 200 {
			t.Fatalf("no socket after 4 seconds: %s", stderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	client := servicetest.Client(t, sock, servicetest.Delivery{Caller: "/ab/cd", Name: "main.llama"})
	resp, err := client.Post("http://sealab/Messages", "application/json", strings.NewReader(`{"a":1}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || got != `POST /v1/messages {"a":1}` {
		t.Fatalf("answer %d %q, the server got %q; stderr %s", resp.StatusCode, b, got, stderr.String())
	}
	stop() // Wait returns after the copy of the child's stderr ends.
	if !strings.Contains(stderr.String(), "upstream.sock") {
		t.Errorf("the start line does not name the upstream: %s", stderr.String())
	}
}

func TestTheServiceStartsNoServerWhenTheRemovalFails(t *testing.T) {
	dir, err := os.MkdirTemp("", "ll")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	// A directory that is not empty: Remove refuses it.
	up := filepath.Join(dir, "upstream.sock")
	if err := os.MkdirAll(filepath.Join(up, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd, stderr, _ := startWithServer(t, dir)
	err = cmd.Wait()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 1 {
		t.Fatalf("the service ended with %v, want status 1; stderr %s", err, stderr.String())
	}
	if !strings.Contains(stderr.String(), "directory not empty") {
		t.Errorf("the error does not name the removal: %s", stderr.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
		t.Error("the service started the server")
	}
}

func TestTheServiceStopsTheServerAfterAnErrorOfTheSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "ll")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "missing", "llama.sock")
	// The upstream is in dir, which exists: the stand-in listens, and only the
	// service's signal ends it.
	upstream := filepath.Join(dir, "upstream.sock")
	argv := []string{"--name", "main.llama", "--upstream", upstream, "--server", linkServer(t, dir)}
	cmd, stderr := startService(t, dir, sock, argv)
	err = cmd.Wait()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 1 {
		t.Fatalf("the service ended with %v, want status 1; stderr %s", err, stderr.String())
	}
	if !strings.Contains(stderr.String(), "bind") {
		t.Errorf("the error does not name the bind: %s", stderr.String())
	}
	// The stand-in's command line holds the upstream path, which is in dir.
	procs, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, p := range procs {
		b, _ := os.ReadFile(p)
		if strings.Contains(string(b), fakeServerName) && strings.Contains(string(b), dir) {
			t.Errorf("the server's process still runs: %s", p)
		}
	}
}
