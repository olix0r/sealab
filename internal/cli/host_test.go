package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/connectclient"
	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// standInRunner serves one socket for both of the Runner's services, as the
// Runner does, and records each request. It answers List with no task, holds
// Wait until the caller goes, and answers every other call with {}.
type standInRunner struct {
	sock string
	mu   sync.Mutex
	seen []string
}

func newStandInRunner(t *testing.T, dir string) *standInRunner {
	t.Helper()
	r := &standInRunner{sock: filepath.Join(dir, "runner.sock")}
	h := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.seen = append(r.seen, req.Method+" "+req.URL.EscapedPath())
		r.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch p := req.URL.EscapedPath(); {
		case p == "/"+runner.ReadService+"/List":
			io.WriteString(w, `{"tasks":[]}`)
		case p == "/"+runner.ReadService+"/Wait":
			<-req.Context().Done()
		default:
			io.WriteString(w, `{}`)
		}
	})
	serveHTTP(t, r.sock, h)
	return r
}

func (r *standInRunner) requests() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.seen)
}

// dirLinker is a Linker as the command linker makes it, with a socket of the
// telemetry service.
type dirLinker struct {
	telemetry string
	runner    *standInRunner
	root      string
}

func newDirLinker(t *testing.T) *dirLinker {
	t.Helper()
	dir, err := os.MkdirTemp("", "dl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	dl := &dirLinker{telemetry: filepath.Join(dir, "telemetry.sock")}
	dl.runner = newStandInRunner(t, dir)
	if err := os.MkdirAll(filepath.Join(dir, "realms"), 0o755); err != nil {
		t.Fatal(err)
	}
	l, err := startLinker(linkerFlags{
		socket:    filepath.Join(dir, "linker.sock"),
		realms:    filepath.Join(dir, "realms"),
		state:     filepath.Join(dir, "state"),
		telemetry: dl.telemetry,
		runner:    dl.runner.sock,
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	dl.root = filepath.Join(dir, "root.sock")
	stop := serveRoot(t, dl.root, l)
	t.Cleanup(func() { stop(); l.Close() })
	return dl
}

// serveRoot serves the root of l on a unix socket at path, as the command
// linker does, until the returned function or the end of the test.
func serveRoot(t *testing.T, path string, l *linker.Linker) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- service.ServeUnixWith(ctx, path, linker.NewServer(l.Root(), slog.New(slog.DiscardHandler)), l.Listener)
	}()
	var once sync.Once
	stop := func() { once.Do(func() { cancel(); <-done }) }
	t.Cleanup(stop)
	waitForSocket(t, "unix", path)
	return stop
}

// serveFor serves h as the server of a name on the socket at path, which takes
// the deliveries of connect/v1, until the returned function or the end of the
// test, and the socket goes with it. The name is that of the file NAME.sock. h
// sees the path of a call below /NAME.
func serveFor(t *testing.T, path string, h http.Handler) func() {
	t.Helper()
	return serveNames(t, path, h, strings.TrimSuffix(filepath.Base(path), ".sock"))
}

// serveNames is serveFor for a socket whose server has another name than its
// file, or more than one.
func serveNames(t *testing.T, path string, h http.Handler, names ...string) func() {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- service.ServeAt(ctx, path, linker.NewServer(h, slog.New(slog.DiscardHandler)), names...)
	}()
	var once sync.Once
	stop := func() { once.Do(func() { cancel(); <-done }) }
	t.Cleanup(stop)
	waitForSocket(t, "unixpacket", path)
	// The Linker dials the socket of a task only with this mode.
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	return stop
}

// serveTree serves h on the socket of the served name at path, as the server of
// each name below it too, which the package service refuses. h sees the path of
// the name and of the endpoint.
func serveTree(t *testing.T, path string, h http.Handler) {
	t.Helper()
	ln, err := listenTether(path)
	if err != nil {
		t.Fatal(err)
	}
	// The Linker dials the socket of a task only with this mode.
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() { close(done); ln.Close() })
	name := "/" + strings.TrimSuffix(filepath.Base(path), ".sock")
	go func() {
		for {
			d, err := ln.AcceptUnix()
			if err != nil {
				return
			}
			go func() {
				defer d.Close()
				conn, record, err := readConnect(d)
				if err != nil {
					return
				}
				// ACCEPT for h2c, with no task, and then SWITCHED.
				if _, err := d.Write([]byte{2, 1, 0, 0}); err != nil {
					conn.Close()
					return
				}
				if n, err := d.Read(make([]byte, 16)); err != nil || n != 1 {
					conn.Close()
					return
				}
				srv := linker.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					r = r.Clone(r.Context())
					r.URL.Path, r.URL.RawPath = name+record.rest+strings.TrimSuffix(r.URL.Path, "/"), ""
					h.ServeHTTP(w, r)
				}), slog.New(slog.DiscardHandler))
				l := &oneConn{conn: &earlyConn{Conn: conn, r: io.MultiReader(bytes.NewReader(record.early), conn)}, done: done}
				srv.Serve(l)
			}()
		}
	}()
}

// oneConn is a listener that accepts conn once, and then waits for done.
type oneConn struct {
	conn net.Conn
	done chan struct{}
}

func (l *oneConn) Accept() (net.Conn, error) {
	if c := l.conn; c != nil {
		l.conn = nil
		return c, nil
	}
	<-l.done
	return nil, net.ErrClosed
}

func (l *oneConn) Close() error   { return nil }
func (l *oneConn) Addr() net.Addr { return &net.UnixAddr{} }

// serveHTTP serves h over HTTP on a unix socket at path until the returned
// function or the end of the test, as the Runner's socket is served.
func serveHTTP(t *testing.T, path string, h http.Handler) func() {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- service.ServeUnix(ctx, path, linker.NewServer(h, slog.New(slog.DiscardHandler))) }()
	var once sync.Once
	stop := func() { once.Do(func() { cancel(); <-done }) }
	t.Cleanup(stop)
	waitForSocket(t, "unix", path)
	return stop
}

// passTo is the handler that passes each call on to the realm of socket.
func passTo(socket string) http.Handler {
	return connectclient.Forward(connectclient.From(context.Background(), socket))
}

// waitForSocket waits for the socket at path to listen. The file is there
// before the socket listens, so its presence is not enough.
func waitForSocket(t *testing.T, network, path string) {
	t.Helper()
	for range 200 {
		if c, err := net.Dial(network, path); err == nil {
			c.Close()
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no socket at %s", path)
}

type listing struct {
	Services []struct {
		Service  string          `json:"service"`
		Protocol string          `json:"protocol"`
		Error    json.RawMessage `json:"error"`
	} `json:"services"`
}

// client calls at the root of the Linker.
func (dl *dirLinker) client(t *testing.T) *http.Client {
	return &http.Client{Transport: connectclient.From(t.Context(), dl.root)}
}

func (dl *dirLinker) list(t *testing.T) listing {
	t.Helper()
	resp, err := dl.client(t).Get("http://sealab/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var l listing
	if err := json.NewDecoder(resp.Body).Decode(&l); err != nil {
		t.Fatal(err)
	}
	return l
}

func (l listing) names() []string {
	var n []string
	for _, s := range l.Services {
		n = append(n, s.Service)
	}
	return n
}

func (dl *dirLinker) post(t *testing.T, path string) int {
	t.Helper()
	resp, err := dl.client(t).Post("http://sealab"+path, "application/json", strings.NewReader(`{"id":"abcdefgh"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// The host's own socket holds the services of the system: the Linker's own five
// and the two of the telemetry service, which the Linker reaches at the socket
// of its flag. It never holds a service of the Runner, though the Linker gets
// one socket for both.
func TestTheHostsSocketHoldsTheSystemsNamesAndNotTheRunner(t *testing.T) {
	dl := newDirLinker(t)
	system := []string{"/sys/realm", "/sys/service", "/sys/task", "/sys/telemetry/read", "/sys/telemetry/write", "/sys/version", "/sys/volume", "/telemetry/read", "/telemetry/write"}
	if got := dl.list(t).names(); !slices.Equal(got, system) {
		t.Fatalf("the host's socket lists %v, want %v", got, system)
	}
	writes := []string{"/" + runner.WriteService + "/Stop", "/" + runner.WriteService + "/Start", "/" + runner.ReadService + "/List"}
	for _, path := range writes {
		if code := dl.post(t, path); code != http.StatusNotFound {
			t.Fatalf("%s answered %d, want 404", path, code)
		}
	}
	// The unit of telemetry can start later, and go.
	if code := dl.post(t, "/telemetry/read/Usage"); code != http.StatusServiceUnavailable {
		t.Fatalf("a call of telemetry that does not run answered %d", code)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- service.ServeAt(ctx, dl.telemetry, service.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{}`)
		})), linker.TelemetryWritePath, linker.TelemetryReadPath)
	}()
	waitForSocket(t, "unixpacket", dl.telemetry)
	for _, path := range []string{"/telemetry/read/Usage", "/sys/telemetry/write/Traces"} {
		if code := dl.post(t, path); code != http.StatusOK {
			t.Errorf("%s answered %d", path, code)
		}
	}
	cancel()
	<-done
	if code := dl.post(t, "/telemetry/read/Usage"); code != http.StatusServiceUnavailable {
		t.Errorf("a call of telemetry after its end answered %d", code)
	}
	// The Linker asks the Runner to keep the images of its own accord at its
	// start.
	for _, s := range dl.runner.requests() {
		if strings.Contains(s, runner.WriteService) && !strings.HasSuffix(s, "/KeepImages") {
			t.Fatalf("a request of the host's socket reached the Runner: %s", s)
		}
	}
}

// The units of the system have Notify=true in [Container], so that a start comes back when the program serves.
func TestTheUnitsOfTheSystemHaveNotifyInContainer(t *testing.T) {
	for _, name := range []string{"sealab-linker.container", "sealab-runner.container", "sealab-telemetry.container"} {
		data, err := os.ReadFile("../../units/" + name)
		if err != nil {
			t.Fatal(err)
		}
		section, found := "", false
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "[") {
				section = strings.TrimSpace(line)
			}
			if section == "[Container]" && strings.TrimSpace(line) == "Notify=true" {
				found = true
			}
		}
		if !found {
			t.Errorf("%s has no Notify=true in [Container]", name)
		}
	}
}

// The Linker's unit runs the Linker with arguments that the Linker takes. It
// mounts each directory that they name at the same path, and makes each
// directory that it mounts before the start. The unit of telemetry does the
// same, serves on the socket that the Linker names, and starts before it.
func TestTheLinkersUnitRunsTheLinkerOnTheDirectoriesThatItMounts(t *testing.T) {
	// read returns the lines, the arguments and the mounts of a unit.
	read := func(name string) (lines, argv []string, mounts map[string]string) {
		data, err := os.ReadFile("../../units/" + name + ".container")
		if err != nil {
			t.Fatal(err)
		}
		var made []string
		mounts = map[string]string{}
		lines = strings.Split(string(data), "\n")
		for _, line := range lines {
			key, value, _ := strings.Cut(line, "=")
			switch key {
			case "Exec":
				argv = shellWords(t, value)
			case "Volume":
				from, to, _ := strings.Cut(value, ":")
				mounts[from] = to
			case "ExecStartPre":
				if w := shellWords(t, value); len(w) > 2 && w[0] == "/usr/bin/mkdir" && w[1] == "-p" {
					made = append(made, w[2:]...)
				}
			}
		}
		for from := range mounts {
			if !slices.Contains(made, from) {
				t.Errorf("the unit %s does not make %s before the start: %v", name, from, made)
			}
		}
		return lines, argv, mounts
	}
	_, argv, mounts := read("sealab-linker")
	if len(argv) == 0 || argv[0] != "linker" {
		t.Fatalf("the unit runs %q", argv)
	}
	f, err := parseLinker(argv[1:], io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("the Linker refuses the unit's arguments %q: %v", argv[1:], err)
	}
	for _, dir := range []string{filepath.Dir(f.socket), f.realms, f.state, filepath.Dir(f.telemetry), filepath.Dir(f.runner)} {
		if mounts[dir] != dir {
			t.Errorf("the unit does not mount %s at the same path: %v", dir, mounts)
		}
	}
	lines, argv, mounts := read("sealab-telemetry")
	const store = "%S/sealab/services/sealab.telemetry.write"
	if want := []string{"--socket", f.telemetry, "--state", store}; !slices.Equal(argv, want) {
		t.Errorf("the unit of telemetry runs %q, want %q", argv, want)
	}
	if dir := filepath.Dir(f.telemetry); mounts[dir] != dir || mounts[store] != store {
		t.Errorf("the unit of telemetry mounts %v", mounts)
	}
	for _, want := range []string{"Before=sealab-linker.service", "Network=none", "ReadOnly=true", "DropCapability=all", "NoNewPrivileges=true", "Pull=never", "Image=localhost/sealab-svc-telemetry:dev", "Restart=always"} {
		if !slices.Contains(lines, want) {
			t.Errorf("the unit of telemetry lacks %q", want)
		}
	}
}

// The Runner's unit runs the Runner with arguments that the Runner takes, as it
// ships: the path of sealab-tether is the one at which "cargo install --locked
// --path tether" puts the program.
func TestTheRunnersUnitGivesTheRunnerSealabTetherWhereCargoPutsIt(t *testing.T) {
	data, err := os.ReadFile("../../units/sealab-runner.container")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	// The specifiers of systemd in the unit.
	specifiers := strings.NewReplacer("%t", dir, "%S", dir, "%h", "/home/me")
	var argv []string
	for _, line := range strings.Split(string(data), "\n") {
		if value, ok := strings.CutPrefix(line, "Exec="); ok {
			argv = shellWords(t, specifiers.Replace(value))
		}
	}
	if len(argv) == 0 || argv[0] != "runner" {
		t.Fatalf("the unit runs %q", argv)
	}
	for _, p := range []string{"sealab/realms", "sealab/output"} {
		if err := os.MkdirAll(filepath.Join(dir, p), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	r, _, _, err := parseRunner(argv[1:], io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("the Runner refuses the unit's arguments %q: %v", argv[1:], err)
	}
	if want := "/home/me/.cargo/bin/sealab-tether"; r.SealabTether != want {
		t.Errorf("the unit gives the program %q, want %q", r.SealabTether, want)
	}
}

// The Linker starts with no socket of telemetry, and refuses one that is no
// absolute path.
func TestALinkerTakesAnAbsoluteSocketOfTelemetry(t *testing.T) {
	for telemetry, starts := range map[string]bool{"": true, "relative.sock": false} {
		dir, err := os.MkdirTemp("", "tl")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		os.MkdirAll(filepath.Join(dir, "realms"), 0o700)
		l, err := startLinker(linkerFlags{socket: filepath.Join(dir, "linker.sock"), realms: filepath.Join(dir, "realms"), state: filepath.Join(dir, "state"), telemetry: telemetry, runner: newStandInRunner(t, dir).sock}, slog.New(slog.DiscardHandler))
		if (err == nil) != starts {
			t.Errorf("a Linker with --telemetry %q: %v", telemetry, err)
		}
		if err == nil {
			l.Close()
		}
	}
}

// The commands of host read no program of the machine of the tests. A test that
// wants a host sets installRoot.
func init() { installRoot = "/nonexistent" }

// A unit of v0.1.0-rc.4 can hold the flag --calls. The Linker takes it with any
// value, does nothing with it, and says so in its log. At its start it removes
// the directory calls of that version.
func TestALinkerWithTheFlagCallsStartsAndWarns(t *testing.T) {
	for flag, warns := range map[string]bool{"": false, "--calls": true, "--calls=true": true, "--calls=false": true} {
		dir, err := os.MkdirTemp("", "dpx-calls")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		old := filepath.Join(dir, "calls")
		for _, d := range []string{old, filepath.Join(dir, "r")} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(old, "ab12.conns"), []byte("[]"), 0o600); err != nil {
			t.Fatal(err)
		}
		args := []string{"--socket", filepath.Join(dir, "linker.sock"), "--realms", filepath.Join(dir, "r"), "--state", filepath.Join(dir, "t"), "--runner", filepath.Join(dir, "u")}
		if flag != "" {
			args = append(args, flag)
		}
		f, err := parseLinker(args, io.Discard, io.Discard)
		if err != nil {
			t.Fatalf("%q: %v", flag, err)
		}
		log := &syncBuffer{}
		l, err := startLinker(f, slog.New(slog.NewTextHandler(log, nil)))
		if err != nil {
			t.Fatalf("%q: %v", flag, err)
		}
		l.Close()
		if got := strings.Contains(log.String(), "--calls does nothing"); got != warns {
			t.Errorf("%q: the log:\n%s", flag, log.String())
		}
		if _, err := os.Lstat(old); !os.IsNotExist(err) {
			t.Errorf("%q: after the start, the directory calls: %v", flag, err)
		}
	}
}
