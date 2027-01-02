package cli

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/connectclient/connecttest"
	"tangled.org/olix0r.net/sealab/internal/find/findtest"
	"tangled.org/olix0r.net/sealab/internal/proxy"
	"tangled.org/olix0r.net/sealab/service"
)

// asProxyDir makes the test binary be "sealab" with its arguments, and gives
// the directory of the unix addresses.
const asProxyDir = "SEALAB_TEST_PROXY_DIR"

func TestMain(m *testing.M) {
	if dir := os.Getenv(asProxyDir); dir != "" {
		proxyAt.dir = dir
		os.Exit(Run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.LookupEnv))
	}
	os.Exit(m.Run())
}

// proxyService runs "sealab proxy" with args against a stand-in realm, with
// addresses of its own, and returns the realm, the status and what the run
// wrote. DIR of the command's text is the directory of the unix addresses, and
// OTLP the address of OTLP.
func proxyService(t *testing.T, args ...string) (realm *findtest.Stand, status int, stdout, stderr string) {
	t.Helper()
	return proxyServiceWith(t, func(stand *findtest.Stand) http.Handler { return stand }, args...)
}

// proxyServiceWith is proxyService with the handler that wrap makes of the realm.
func proxyServiceWith(t *testing.T, wrap func(*findtest.Stand) http.Handler, args ...string) (realm *findtest.Stand, status int, stdout, stderr string) {
	t.Helper()
	realm = &findtest.Stand{Layout: findtest.Paths, Described: map[string]string{
		"/x/otlp": "opentelemetry.io/otlp/v1", "/x/other": "example.com/other/v1", "/x/none": "",
	}}
	l := connecttest.New(t)
	l.Realm(wrap(realm))
	dir, err := os.MkdirTemp("", "sp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	otlp := ln.Addr().String()
	ln.Close()
	was := proxyAt
	t.Cleanup(func() { proxyAt = was })
	proxyAt.dir, proxyAt.otlp, proxyAt.kinds = dir, otlp, slices.Clone(proxy.Kinds)
	for i := range args {
		args[i] = strings.NewReplacer("DIR", dir, "OTLP", otlp).Replace(args[i])
	}
	out, _ := os.Create(filepath.Join(dir, "stdout"))
	errOut, _ := os.Create(filepath.Join(dir, "stderr"))
	defer out.Close()
	defer errOut.Close()
	env := func(k string) (string, bool) {
		if k == "SEALAB_SOCKET" {
			return l.Socket, true
		}
		return "", false
	}
	status = Run(append([]string{"proxy"}, args...), nil, out, errOut, env)
	o, _ := os.ReadFile(out.Name())
	e, _ := os.ReadFile(errOut.Name())
	return realm, status, string(o), string(e)
}

const postMessages = `curl -sS --unix-socket DIR/anthropic.sock -d '{}' http://localhost/v1/messages; `

// The command gets the one address of the service at PATH, and "sealab proxy"
// ends with its status.
func TestSealabProxyServesTheAddressOfOneServiceWhileTheCommandRuns(t *testing.T) {
	for _, dashes := range [][]string{{"--"}, nil} {
		args := append([]string{"/s/messages"}, dashes...)
		// No address of OTLP is there: the realm holds the intake, and PATH is
		// not it.
		realm, status, out, errs := proxyService(t, append(args, "sh", "-c", postMessages+"curl -s http://OTLP/v1/traces -d '{}' || exit 3")...)
		if status != 3 || out != "{}" || errs != "" {
			t.Fatalf("status %d, stdout %q, stderr %q", status, out, errs)
		}
		if realm.Count("POST /s/messages/Messages") != 1 || realm.Count("POST /s/telemetry/Traces") != 0 {
			t.Errorf("the realm saw %v", realm.Seen())
		}
	}
}

func TestSealabProxyOfAServiceOfOTLPServesTheAddressOfOTLP(t *testing.T) {
	for _, path := range []string{"/s/telemetry", "/x/otlp", "x/otlp"} {
		realm, status, _, errs := proxyService(t, path, "--", "curl", "-sS", "-d", "{}", "http://OTLP/v1/traces")
		if status != 0 || errs != "" {
			t.Fatalf("%s: status %d, stderr %q", path, status, errs)
		}
		if want := "POST /" + strings.TrimPrefix(path, "/") + "/Traces"; realm.Count(want) != 1 {
			t.Errorf("%s: the realm saw %v", path, realm.Seen())
		}
	}
}

// A PATH that the realm does not hold, and a protocol with no address, are one
// line and the status 1, and COMMAND does not start.
func TestSealabProxyRefusesAPathThatItCannotServeBeforeTheCommandStarts(t *testing.T) {
	for path, want := range map[string]string{
		"/s/absent":        "sealab proxy: this realm holds no name /s/absent\n",
		"/x/other":         "sealab proxy: /x/other has the protocol example.com/other/v1, which has no local address\n",
		"/x/none":          "sealab proxy: /x/none states no protocol, so it has no local address\n",
		"/x//y":            `sealab proxy: "/x//y" is not a path` + "\n",
		"./y":              `sealab proxy: "./y" is not a path` + "\n",
		"/sys/task":        "sealab proxy: /sys/task has the protocol sealab.olix0r.net/task/v1, which has no local address\n",
		"/sys/telemetry/x": "sealab proxy: this realm holds no name /sys/telemetry/x\n",
	} {
		_, status, out, errs := proxyService(t, path, "--", "sh", "-c", "echo ran")
		if status != 1 || out != "" || errs != want {
			t.Errorf("%s: status %d, stdout %q, stderr %q", path, status, out, errs)
		}
	}
}

// A command that fails gets the lines about the calls that failed after it, and
// one that ends with 0 gets none.
func TestSealabProxyWritesTheNotesOfACommandThatFails(t *testing.T) {
	for _, want := range []int{0, 3} {
		_, status, _, errs := proxyServiceWith(t, func(stand *findtest.Stand) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					service.WriteError(w, service.Errorf(service.Unavailable, "the stand-in is down"))
					return
				}
				stand.ServeHTTP(w, r)
			})
		}, "/s/messages", "sh", "-c", postMessages+"exit "+strconv.Itoa(want))
		noted := strings.Contains(errs, "sealab-proxy: ") && strings.Contains(errs, "the stand-in is down")
		if status != want || noted != (want != 0) {
			t.Errorf("status %d, stderr %q", status, errs)
		}
	}
}

func TestSealabProxyUsageAndCommandsThatCannotStart(t *testing.T) {
	for _, c := range []struct {
		args   []string
		status int
		line   string
	}{
		{nil, 2, "proxy needs PATH and COMMAND"},
		{[]string{"/s/messages"}, 2, "proxy needs PATH and COMMAND"},
		{[]string{"/s/messages", "--"}, 2, "proxy needs PATH and COMMAND"},
		{[]string{"--nonesuch", "/s/messages", "true"}, 2, "unknown option --nonesuch"},
		{[]string{"/s/messages", "no-such-command-of-sealab"}, 127, "no-such-command-of-sealab"},
		{[]string{"/s/messages", "--help"}, 127, `sealab proxy: COMMAND, "--help", is no program of the image` + "\n"},
		{[]string{"/s/messages", "/"}, 126, "cannot run"},
	} {
		_, status, out, errs := proxyService(t, c.args...)
		if status != c.status || out != "" || !strings.Contains(errs, c.line) {
			t.Errorf("%q: status %d, stdout %q, stderr %q", c.args, status, out, errs)
		}
	}
	for _, args := range [][]string{{"proxy", "--help"}, {"proxy", "-h"}, {"help", "proxy"}} {
		if code, out, _ := run(args...); code != 0 || !strings.Contains(out, "sealab proxy PATH [--] COMMAND [ARG]...") {
			t.Errorf("%q: status %d, %q", args, code, out)
		}
	}
}

// A process of "sealab proxy" gives COMMAND its standard input, passes a signal
// on to it, and ends by the signal that ends it.
func TestSealabProxyAsAProcessPassesItsStreamAndSignalAndEndsAsTheCommandDoes(t *testing.T) {
	l := connecttest.New(t)
	l.Realm(&findtest.Stand{Layout: findtest.Paths})
	dir, err := os.MkdirTemp("", "sp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The sleep bounds a COMMAND that no TERM reaches, and holds no pipe.
	cmd := exec.Command(self, "proxy", "/s/messages", "--", "sh", "-c",
		`trap 'echo TERM; kill $!; trap - TERM; kill -TERM $$' TERM
sleep 10 >/dev/null 2>&1 &
read line; echo "got $line"; wait`)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "SEALAB_SOCKET=" + l.Socket, asProxyDir + "=" + dir}
	cmd.Stdin = strings.NewReader("a line\n")
	var errs strings.Builder
	cmd.Stderr = &errs
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill() })
	r := bufio.NewReader(out)
	if line, err := r.ReadString('\n'); line != "got a line\n" {
		t.Errorf("COMMAND wrote %q, %v", line, err)
	}
	cmd.Process.Signal(syscall.SIGTERM)
	rest, _ := io.ReadAll(r)
	cmd.Wait()
	ws := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if string(rest) != "TERM\n" || !ws.Signaled() || ws.Signal() != syscall.SIGTERM {
		t.Errorf("COMMAND wrote %q, status %#x, stderr %q", rest, ws, errs.String())
	}
}

// The Linker answers unavailable to the read of a path whose bind is broken:
// sealab proxy says so of the name, with no bind command.
func TestSealabProxySaysThatABrokenNameIsUnavailableNow(t *testing.T) {
	_, status, out, errs := proxyServiceWith(t, func(*findtest.Stand) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			service.WriteError(w, service.Errorf(service.Unavailable, "no task serves this name now"))
		})
	}, "/s/messages", "--", "sh", "-c", "echo ran")
	want := "sealab proxy: the realm socket cannot describe the name /s/messages now: no task serves this name now\n"
	if status != 1 || out != "" || errs != want {
		t.Errorf("status %d, stdout %q, stderr %q, want %q", status, out, errs, want)
	}
}
