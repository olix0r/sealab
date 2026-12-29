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

	"tangled.org/olix0r.net/sealab/service"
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
		"nothing":                       {nil, "it needs --name, --socket and --state"},
		"an argument":                   {[]string{"--name", "a.b", "--socket", "/s", "--state", dir, "more"}, "no argument"},
		"a relative socket":             {[]string{"--name", "a.b", "--socket", "s", "--state", dir}, "absolute --socket"},
		"a relative state":              {[]string{"--name", "a.b", "--socket", "/s", "--state", "d"}, "absolute --state"},
		"a relative forward":            {[]string{"--name", "a.b", "--socket", "/s", "--state", dir, "--forward-socket", "f"}, "absolute --forward-socket"},
		"no bytes":                      {[]string{"--name", "a.b", "--socket", "/s", "--state", dir, "--max-bytes", "0"}, "at least 1"},
		"no bytes of rows":              {[]string{"--name", "a.b", "--socket", "/s", "--state", dir, "--max-rows-bytes", "0"}, "--max-rows-bytes of at least 1"},
		"an absent state":               {[]string{"--name", "a.b", "--socket", "/s", "--state", filepath.Join(dir, "absent")}, "the directory of the store"},
		"a read name that is no name":   {[]string{"--name", "a.b", "--socket", "/x/a.b/s", "--state", dir, "--read-name", "a/b"}, `"a/b" is no service name`},
		"a read name with a space":      {[]string{"--name", "a.b", "--socket", "/x/a.b/s", "--state", dir, "--read-name", "x y"}, `"x y" is no service name`},
		"its own name as the read name": {[]string{"--name", "a.b", "--socket", "/x/a.b/s", "--state", dir, "--read-name", "a.b"}, "another name"},
		"a read name whose socket is the first socket": {[]string{"--name", "a.b", "--socket", "/x/c.d/service.sock", "--state", dir, "--read-name", "c.d"}, "is in the directory of the read name"},
		"a file where the read name's directory is":    {[]string{"--name", "a.b", "--socket", filepath.Join(dir, "a.b", "s"), "--state", dir, "--read-name", "a.file"}, "of the read service is absent"},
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

// The read service's socket has one place, and no flag names another.
func TestTheCommandHasNoFlagReadSocket(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := Run([]string{"--name", "a.b", "--socket", "/s", "--state", t.TempDir(), "--read-name", "a.c", "--read-socket", "/r"}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "flag provided but not defined: -read-socket") {
		t.Errorf("status %d, stderr %q", code, stderr.String())
	}
}

// sockets returns the path of the socket of the intake and of that of the
// read service, each in the directory of its name, which it makes. The paths
// are short: the path of a unix socket has a bound.
func sockets(t *testing.T) (socket, readSocket string) {
	t.Helper()
	services, err := os.MkdirTemp("", "tel")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(services) })
	for _, name := range []string{svcName, readName} {
		if err := os.Mkdir(filepath.Join(services, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(services, svcName, "service.sock"), filepath.Join(services, readName, "service.sock")
}

// The command serves each service on its own socket, keeps an export that
// the one takes, answers a reader on the other, and stops when its context
// ends. A socket answers for its own name alone.
func TestTheCommandServesAndStops(t *testing.T) {
	dir := t.TempDir()
	socket, readSocket := sockets(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	var stderr bytes.Buffer
	go func() {
		done <- serve(ctx, []string{"--name", svcName, "--socket", socket, "--read-name", readName, "--state", dir}, io.Discard, &stderr)
	}()
	clientOf := func(socket string) *http.Client {
		return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}}}
	}
	post := func(c *http.Client, path, scope, body string) (*http.Response, error) {
		req, err := http.NewRequest("POST", "http://sealab"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(service.ScopeHeader, scope)
		// The intake reads the speaker header; the read service ignores it.
		req.Header.Set(service.SpeakerHeader, service.SpeakerSystem)
		return c.Do(req)
	}
	intake, reader := clientOf(socket), clientOf(readSocket)
	defer intake.CloseIdleConnections()
	defer reader.CloseIdleConnections()
	var resp *http.Response
	deadline := time.Now().Add(5 * time.Second)
	for {
		var err error
		if resp, err = post(intake, "/"+svcName+"/Traces", "/ab/cd", tracesOf(callSpan(spanID(1), call{"m", noon, 1, 2, 3, 4}))); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the service does not answer: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the answer is %d", resp.StatusCode)
	}
	if values, _ := attributes(t, kept(t, dir, "traces")[0], "resourceSpans", 0); values["sealab.path"] != "/ab/cd" {
		t.Fatalf("the kept export has %v", values)
	}
	for {
		var err error
		if resp, err = post(reader, "/"+readName+"/Usage", "/ab", `{}`); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the read service does not answer: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"path":"/cd"`) || !strings.Contains(string(body), `"output_tokens":2`) {
		t.Fatalf("Usage on the read socket: the answer is %d %s", resp.StatusCode, body)
	}
	for name, try := range map[string]func() (*http.Response, error){
		"the read service on the socket of the intake": func() (*http.Response, error) { return post(intake, "/"+readName+"/Usage", "/", `{}`) },
		"the intake on the socket of the read service": func() (*http.Response, error) { return post(reader, "/"+svcName+"/Traces", "/", `{}`) },
	} {
		resp, err := try()
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: the answer is %d, want 404", name, resp.StatusCode)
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

// With a read name, the read service's socket is where the Linker finds the
// service of that name: in the directory of the name, beside the directory of
// the service's own socket, under the same file name. A unit of the host
// mounts both directories and names no socket of the second.
func TestTheReadSocketIsBesideTheServicesOwn(t *testing.T) {
	socket, want := sockets(t)
	services := filepath.Dir(filepath.Dir(socket))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	var stderr bytes.Buffer
	go func() {
		done <- serve(ctx, []string{"--name", svcName, "--socket", socket, "--read-name", readName, "--state", t.TempDir()}, io.Discard, &stderr)
	}()
	c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", want)
	}}}
	defer c.CloseIdleConnections()
	deadline := time.Now().Add(5 * time.Second)
	for {
		req, _ := http.NewRequest("POST", "http://sealab/"+readName+"/Usage", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(service.ScopeHeader, "/")
		resp, err := c.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Errorf("Usage at %s answers %d", want, resp.StatusCode)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no read service answers at %s: %v; the command wrote %s", want, err, stderr.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("the command ends with %v", err)
	}

	// A directory that is absent is an error that names it: the unit lacks
	// the second name.
	err := serve(context.Background(), []string{"--name", svcName, "--socket", socket, "--read-name", "main.absent", "--state", t.TempDir()}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), filepath.Join(services, "main.absent")) {
		t.Fatalf("with no directory of the read name the command ends with %v, want an error that names the directory", err)
	}
}

// A name has one program. A socket that another program serves is not taken
// from it: the command ends, and the other program serves on.
func TestTheCommandTakesNoSocketThatAnotherProgramServes(t *testing.T) {
	for _, which := range []string{"the intake", "the read service"} {
		t.Run(which, func(t *testing.T) {
			socket, readSocket := sockets(t)
			taken := map[string]string{"the intake": socket, "the read service": readSocket}[which]
			ln, err := net.Listen("unix", taken)
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			go func() {
				for {
					c, err := ln.Accept()
					if err != nil {
						return
					}
					io.WriteString(c, "the other program")
					c.Close()
				}
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			err = serve(ctx, []string{"--name", svcName, "--socket", socket, "--read-name", readName, "--state", t.TempDir()}, io.Discard, io.Discard)
			if err == nil || !strings.Contains(err.Error(), taken) || !strings.Contains(err.Error(), "another program") {
				t.Fatalf("the command ended with %v, want an error that names %s and another program", err, taken)
			}
			c, err := net.Dial("unix", taken)
			if err != nil {
				t.Fatalf("the other program no longer serves its socket: %v", err)
			}
			defer c.Close()
			if said, _ := io.ReadAll(c); string(said) != "the other program" {
				t.Fatalf("the socket answers %q, want the other program", said)
			}
		})
	}
	// A socket that a program left behind is taken: nothing serves it.
	dir := t.TempDir()
	socket := filepath.Join(dir, "s.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	ln.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, []string{"--name", svcName, "--socket", socket, "--state", dir}, io.Discard, io.Discard)
	}()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if c, err := net.Dial("unix", socket); err == nil {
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
