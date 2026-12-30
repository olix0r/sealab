//go:build cgo

package telemetry

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// The command refuses a setting that it cannot serve, with one line that
// names what it needs.
func TestTheCommandRefusesWhatItCannotServe(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"nothing":            {nil, "it needs --socket and --state"},
		"an argument":        {[]string{"--socket", "/s", "--state", dir, "more"}, "no argument"},
		"a relative socket":  {[]string{"--socket", "s", "--state", dir}, "absolute --socket"},
		"a relative state":   {[]string{"--socket", "/s", "--state", "d"}, "absolute --state"},
		"a relative forward": {[]string{"--socket", "/s", "--state", dir, "--forward-socket", "f"}, "absolute --forward-socket"},
		"no bytes":           {[]string{"--socket", "/s", "--state", dir, "--max-bytes", "0"}, "at least 1"},
		"no bytes of rows":   {[]string{"--socket", "/s", "--state", dir, "--max-rows-bytes", "0"}, "--max-rows-bytes of at least 1"},
		"an absent state":    {[]string{"--socket", "/s", "--state", filepath.Join(dir, "absent")}, "the directory of the store"},
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := Run(c.args, &stdout, &stderr); code != 1 {
				t.Fatalf("the status is %d, want 1", code)
			}
			if !strings.Contains(stderr.String(), c.want) || !strings.HasPrefix(stderr.String(), CommandName+": ") {
				t.Fatalf("the error is %q, want one that says %q", stderr.String(), c.want)
			}
		})
	}
	var stdout, stderr bytes.Buffer
	if code := Run([]string{"--help"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "-forward-socket string") {
		t.Fatalf("--help: status %d, stdout %q", code, stdout.String())
	}
}

// socketIn returns the path of a socket in a new directory. The path is short:
// the path of a unix socket has a bound.
func socketIn(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "tel")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "service.sock")
}

// The command serves its two names on one socket: it keeps an export that comes
// for the one, answers a reader who comes for the other, refuses a delivery of
// any other name and a call of the one name on a connection of the other, and
// stops when its context ends.
func TestTheCommandServesAndStops(t *testing.T) {
	dir := t.TempDir()
	socket := socketIn(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	var stderr bytes.Buffer
	go func() {
		done <- serve(ctx, []string{"--socket", socket, "--state", dir}, io.Discard, &stderr)
	}()
	post := func(c *http.Client, path, body string) *http.Response {
		t.Helper()
		resp, err := c.Post("http://sealab"+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatalf("%s: %v; the command wrote %s", path, err, &stderr)
		}
		return resp
	}
	// The intake reads the speaker of CONNECT; the read service ignores it.
	intake := servicetest.Client(t, socket, servicetest.Delivery{Caller: "/ab/cd", Name: svcName, Speaker: true})
	reader := servicetest.Client(t, socket, servicetest.Delivery{Caller: "/ab", Name: readName})
	resp := post(intake, "/Traces", tracesOf(callSpan(spanID(1), call{"m", noon, 1, 2, 3, 4})))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the answer is %d", resp.StatusCode)
	}
	if values, _ := attributes(t, kept(t, dir, "traces")[0], "resourceSpans", 0); values["sealab.path"] != "/ab/cd" {
		t.Fatalf("the kept export has %v", values)
	}
	resp = post(reader, "/Usage", `{}`)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"path":"/cd"`) || !strings.Contains(string(body), `"output_tokens":2`) {
		t.Fatalf("Usage of the reader: the answer is %d %s", resp.StatusCode, body)
	}
	for _, name := range []string{"telemetry", "write", "sealab.telemetry.write"} {
		_, server := servicetest.Pair(t)
		reply := servicetest.Reply(t, servicetest.Send(t, socket, servicetest.Delivery{Caller: "/", Name: name}.Message(), server))
		// REFUSE, with the code not_found.
		if !strings.HasPrefix(string(reply), "\x03\x00\x09not_found") {
			t.Errorf("%s: the answer is %q, want REFUSE not_found", name, reply)
		}
	}
	for path, c := range map[string]*http.Client{"/Usage": intake, "/Traces": reader} {
		resp := post(c, path, `{}`)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s of the other name: the answer is %d, want 404", path, resp.StatusCode)
		}
	}
	intake.CloseIdleConnections()
	reader.CloseIdleConnections()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the command ended with %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the command did not stop")
	}
}

// A socket that another program serves is not taken
// from it: the command ends, and the other program serves on.
func TestTheCommandTakesNoSocketThatAnotherProgramServes(t *testing.T) {
	taken := socketIn(t)
	other, err := net.Listen("unixpacket", taken)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	go func() {
		for {
			c, err := other.Accept()
			if err != nil {
				return
			}
			io.WriteString(c, "the other program")
			c.Close()
		}
	}()
	bounded, cancelBounded := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancelBounded()
	err = serve(bounded, []string{"--socket", taken, "--state", t.TempDir()}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), taken) || !strings.Contains(err.Error(), "another program") {
		t.Fatalf("the command ended with %v, want an error that names %s and another program", err, taken)
	}
	c, err := net.Dial("unixpacket", taken)
	if err != nil {
		t.Fatalf("the other program no longer serves its socket: %v", err)
	}
	defer c.Close()
	if said, _ := io.ReadAll(c); string(said) != "the other program" {
		t.Fatalf("the socket answers %q, want the other program", said)
	}
	// A socket that a program left behind is taken: nothing serves it.
	dir := t.TempDir()
	socket := filepath.Join(dir, "s.sock")
	ln, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: socket, Net: "unixpacket"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	ln.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, []string{"--socket", socket, "--state", dir}, io.Discard, io.Discard)
	}()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if c, err := net.Dial("unixpacket", socket); err == nil {
			c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the command does not serve on a socket that a program left behind")
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("the command ends with %v", err)
	}
}

// A program that is slow still holds its socket: a socket whose queue of
// connections is full refuses none, and it is served.
func TestASocketWithAFullQueueIsServed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.sock")
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: path}); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Listen(fd, 0); err != nil {
		t.Fatal(err)
	}
	// The program accepts nothing, so its queue fills.
	full := false
	for range 16 {
		c, err := net.DialTimeout("unix", path, time.Second)
		if err != nil {
			full = true
			break
		}
		defer c.Close()
	}
	if !full {
		t.Skip("the queue of the socket does not fill on this system")
	}
	if !served(path) {
		t.Fatal("a socket with a full queue is not served, so the command would take it from its program")
	}
	// A socket that a program left behind, and a path with nothing, are not.
	syscall.Close(fd)
	if served(path) || served(path+".absent") {
		t.Fatal("a socket that nothing serves is served")
	}
}
