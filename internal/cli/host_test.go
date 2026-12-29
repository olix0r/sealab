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
	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/inference/anthropic"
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

// dirLinker is a Linker on a directory of the host's services, as the command
// linker makes it.
type dirLinker struct {
	services string
	runner   *standInRunner
	root     string
}

func newDirLinker(t *testing.T) *dirLinker {
	t.Helper()
	dir, err := os.MkdirTemp("", "dl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	dl := &dirLinker{services: filepath.Join(dir, "s")}
	dl.runner = newStandInRunner(t, dir)
	for _, d := range []string{"realms", "s"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	l, err := startLinker(linkerFlags{
		socket:   filepath.Join(dir, "linker.sock"),
		realms:   filepath.Join(dir, "realms"),
		state:    filepath.Join(dir, "state"),
		services: dl.services,
		runner:   dl.runner.sock,
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	dl.root = filepath.Join(dir, "root.sock")
	stop := serveRoot(t, dl.root, l)
	t.Cleanup(func() { stop(); l.Close() })
	return dl
}

// serve serves the service called name at its socket in the directory, with
// a description that states protocol, and returns a function that stops it.
func (dl *dirLinker) serve(t *testing.T, name, protocol string) func() {
	t.Helper()
	return serveFor(t, filepath.Join(dl.services, name, host.SocketName), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			io.WriteString(w, `{"service":"`+name+`","protocol":"`+protocol+`","description":"A service of the host.","endpoints":[]}`)
			return
		}
		io.WriteString(w, `{"from":"`+name+`"}`)
	}))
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
// test, and the socket goes with it. The name is that of the directory for the
// socket of a service of the host, and else that of the file NAME.sock. h sees
// the path of a call below /NAME.
func serveFor(t *testing.T, path string, h http.Handler) func() {
	t.Helper()
	name := strings.TrimSuffix(filepath.Base(path), ".sock")
	if filepath.Base(path) == host.SocketName {
		name = filepath.Base(filepath.Dir(path))
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- service.ServeAt(ctx, path, name, linker.NewServer(h, slog.New(slog.DiscardHandler)))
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

// The host's own socket holds every service of the directory and the system's
// five services, as the directory is at each request. It never holds a service
// of the Runner, though the Linker gets one socket for both, and whatever the
// directory holds.
func TestTheHostsSocketHoldsTheServicesAndTheSystemsNamesAndNotTheRunner(t *testing.T) {
	dl := newDirLinker(t)
	system := []string{"/sys/realm", "/sys/service", "/sys/task", "/sys/version", "/sys/volume"}
	if got := dl.list(t).names(); !slices.Equal(got, system) {
		t.Fatalf("with no service the host's socket lists %v", got)
	}
	writes := []string{"/" + runner.WriteService + "/Stop", "/" + runner.WriteService + "/Start", "/" + runner.ReadService + "/List"}
	for _, path := range writes {
		if code := dl.post(t, path); code != http.StatusNotFound {
			t.Fatalf("%s answered %d, want 404", path, code)
		}
	}

	// A service that starts is listed at its next listing, with the
	// protocol of its own description, and a call reaches it.
	dl.serve(t, "main.anthropic", anthropic.Protocol)
	stopOther := dl.serve(t, "team.other", "example.org/other/v1")
	got := dl.list(t)
	if !slices.Equal(got.names(), []string{"/main.anthropic", "/sys/realm", "/sys/service", "/sys/task", "/sys/version", "/sys/volume", "/team.other"}) {
		t.Fatalf("the host's socket lists %v", got.names())
	}
	if got.Services[0].Protocol != anthropic.Protocol || got.Services[6].Protocol != "example.org/other/v1" || got.Services[1].Protocol != "sealab.olix0r.net/realm/v1" || got.Services[3].Protocol != "sealab.olix0r.net/task/v1" {
		t.Fatalf("the protocols are %+v", got.Services)
	}
	if code := dl.post(t, "/main.anthropic/Messages"); code != http.StatusOK {
		t.Fatalf("a call of a service of the host answered %d", code)
	}

	// A service that stops leaves its directory: it is listed as
	// unavailable, and a call of it answers unavailable.
	stopOther()
	got = dl.list(t)
	if len(got.Services) != 7 || got.Services[6].Service != "/team.other" || got.Services[6].Error == nil {
		t.Fatalf("after a stop the host's socket lists %+v", got.Services)
	}
	if code := dl.post(t, "/team.other/Call"); code != http.StatusServiceUnavailable {
		t.Fatalf("a call of a stopped service answered %d", code)
	}
	// Its directory goes, and its name goes with it.
	if err := os.Remove(filepath.Join(dl.services, "team.other")); err != nil {
		t.Fatal(err)
	}
	if got := dl.list(t).names(); slices.Contains(got, "/team.other") {
		t.Fatalf("after its directory went the host's socket lists %v", got)
	}

	// No entry of the directory gives a name of the system's or a name
	// that starts with sealab, and no link leads out of it, though each
	// socket here answers.
	for _, name := range []string{runner.WriteService, runner.ReadService, "Sealab.runner.Write", "sealab.linker.Realm", "Sealab.task", "sealabx"} {
		dl.serve(t, name, "example.org/x/v1")
	}
	if err := os.Mkdir(filepath.Join(dl.services, "linked"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dl.runner.sock, filepath.Join(dl.services, "linked", host.SocketName)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(dl.runner.sock), filepath.Join(dl.services, "alias")); err != nil {
		t.Fatal(err)
	}
	if got := dl.list(t).names(); !slices.Equal(got, []string{"/main.anthropic", "/sys/realm", "/sys/service", "/sys/task", "/sys/version", "/sys/volume"}) {
		t.Fatalf("the host's socket lists %v", got)
	}
	for _, path := range append(writes, "/Sealab.runner.Write/Stop", "/sealabx/Call", "/linked/Call", "/alias/Call") {
		if code := dl.post(t, path); code != http.StatusNotFound {
			t.Fatalf("%s answered %d, want 404", path, code)
		}
	}
	for _, s := range dl.runner.requests() {
		if strings.Contains(s, runner.WriteService) || strings.Contains(s, "linked") || strings.Contains(s, "alias") {
			t.Fatalf("a request of the host's socket reached the Runner: %s", s)
		}
	}
}

// The units of the Linker and the Runner have Notify=true in [Container], so that a start comes back when the program serves.
func TestTheUnitsOfTheLinkerAndTheRunnerHaveNotifyInContainer(t *testing.T) {
	for _, name := range []string{"sealab-linker.container", "sealab-runner.container"} {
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
// directory that it mounts before the start. The directory of the host's
// services is where a printed unit's service serves.
func TestTheLinkersUnitRunsTheLinkerOnTheDirectoriesThatItMounts(t *testing.T) {
	data, err := os.ReadFile("../../units/sealab-linker.container")
	if err != nil {
		t.Fatal(err)
	}
	var argv, made []string
	mounts := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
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
	if len(argv) == 0 || argv[0] != "linker" {
		t.Fatalf("the unit runs %q", argv)
	}
	f, err := parseLinker(argv[1:], io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("the Linker refuses the unit's arguments %q: %v", argv[1:], err)
	}
	for _, dir := range []string{filepath.Dir(f.socket), f.realms, f.state, f.services, filepath.Dir(f.runner)} {
		if mounts[dir] != dir {
			t.Errorf("the unit does not mount %s at the same path: %v", dir, mounts)
		}
	}
	for from := range mounts {
		if !slices.Contains(made, from) {
			t.Errorf("the unit does not make %s before the start: %v", from, made)
		}
	}
	unit, err := host.Unit(host.UnitSpec{Name: "a", Image: "localhost/a:dev"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(unit, f.services+"/a/"+host.SocketName) {
		t.Fatalf("a printed unit does not serve below the Linker's %s:\n%s", f.services, unit)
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

func TestALinkerNeedsADirectoryOfServices(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "realms"), 0o700)
	os.WriteFile(filepath.Join(dir, "file"), nil, 0o600)
	os.Mkdir(filepath.Join(dir, "real"), 0o700)
	os.Symlink(filepath.Join(dir, "real"), filepath.Join(dir, "link"))
	for _, services := range []string{"", "relative", filepath.Join(dir, "absent"), filepath.Join(dir, "file"), filepath.Join(dir, "link")} {
		l, err := startLinker(linkerFlags{socket: filepath.Join(dir, "linker.sock"), realms: filepath.Join(dir, "realms"), state: filepath.Join(dir, "state"), services: services, runner: filepath.Join(dir, "runner.sock")}, slog.New(slog.DiscardHandler))
		if err == nil {
			l.Close()
			t.Errorf("the Linker started on the services %q", services)
		}
	}
}

// "host unit" reads no program of the machine of the tests: with no such root,
// each test has the unit of a host with its programs in /usr/bin. A test that
// wants another host sets installRoot.
func init() { installRoot = "/nonexistent" }

// noSystemctl puts a systemctl first on the PATH that leaves a mark when it
// runs, and returns the mark's path.
func noSystemctl(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	mark := filepath.Join(bin, "ran")
	if err := os.WriteFile(filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\ntouch "+mark+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return mark
}

// host unit prints one unit on standard output and does nothing else: it
// writes no file, keeps no state and calls no systemctl.
func TestHostUnitPrintsAUnitAndDoesNothingElse(t *testing.T) {
	mark := noSystemctl(t)
	home, runtime := t.TempDir(), t.TempDir()
	env := lookup(map[string]string{"HOME": home, "XDG_RUNTIME_DIR": runtime, "XDG_CONFIG_HOME": filepath.Join(home, ".config")})
	want, err := host.Unit(host.UnitSpec{
		Name: "main.anthropic", Image: "localhost/sealab-svc-anthropic:dev",
		Secret: "/home/u/.config/sealab/secrets/main.anthropic", Network: true,
		Args: []string{"--kind", "key", "--network", "--", "--image=x"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"host", "unit", "main.anthropic", "--image", "localhost/sealab-svc-anthropic:dev", "--secret", "/home/u/.config/sealab/secrets/main.anthropic", "--network", "--", "--kind", "key", "--network", "--", "--image=x"},
		{"host", "unit", "--network", "--image=localhost/sealab-svc-anthropic:dev", "main.anthropic", "--secret=/home/u/.config/sealab/secrets/main.anthropic", "--", "--kind", "key", "--network", "--", "--image=x"},
	} {
		var out, errb strings.Builder
		if code := Run(args, strings.NewReader(""), &out, &errb, env); code != 0 {
			t.Fatalf("%v: exit %d: %s", args, code, errb.String())
		}
		if out.String() != want || errb.Len() != 0 {
			t.Fatalf("%v printed\n%s\nand on standard error %q; want\n%s", args, out.String(), errb.String(), want)
		}
	}
	for _, d := range []string{home, runtime} {
		if entries, _ := os.ReadDir(d); len(entries) != 0 {
			t.Fatalf("host unit wrote into %s: %v", d, entries)
		}
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("host unit ran systemctl")
	}
}

func TestHostUnitRefusesWhatItCannotPrint(t *testing.T) {
	mark := noSystemctl(t)
	img := "--image=localhost/a:dev"
	for _, args := range [][]string{
		{"host", "unit"},
		{"host", "unit", img},
		{"host", "unit", "a"},
		{"host", "unit", "a", "b", img},
		{"host", "unit", "a", img, "extra"},
		{"host", "unit", "sealab.runner.Write", img},
		{"host", "unit", "a", "--image=ubuntu"},
		{"host", "unit", "a", img, "--secret=relative"},
		{"host", "unit", "a", img, "--", "two words"},
		{"host", "unit", "a", img, "--", "--socket=/elsewhere"},
		{"host", "unit", "a", img, "--no-such-flag"},
		{"host", "unit", "a", img, "--network", "--host-network"},
		{"host", "unit", "a", img, "--calls", "b"},
		{"host", "unit", "a", img, "--state", "--", "--state=/x"},
		{"host", "apply"},
		{"host", "schema"},
	} {
		var out, errb strings.Builder
		if code := Run(args, strings.NewReader(""), &out, &errb, noEnv); code == 0 || out.Len() != 0 || errb.Len() == 0 {
			t.Errorf("%v: exit %d, printed %q, and on standard error %q", args, code, out.String(), errb.String())
		}
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("host unit ran systemctl")
	}
}

// host unit passes the host's network and a state to the unit.
func TestHostUnitGivesTheHostsNetworkAndAState(t *testing.T) {
	want, err := host.Unit(host.UnitSpec{Name: "git.sealab", Image: "localhost/sealab-svc-git:dev", HostNetwork: true, State: true, Args: []string{"--allow", "refs/heads/a/*"}})
	if err != nil {
		t.Fatal(err)
	}
	var out, errb strings.Builder
	args := []string{"host", "unit", "git.sealab", "--image", "localhost/sealab-svc-git:dev", "--host-network", "--state", "--", "--allow", "refs/heads/a/*"}
	if code := Run(args, strings.NewReader(""), &out, &errb, noEnv); code != 0 || out.String() != want {
		t.Fatalf("exit %d, printed\n%s\nwant\n%s\n%s", code, out.String(), want, errb.String())
	}
}

// host unit passes a second name to the unit, which then has the directory
// of that name too.
func TestHostUnitGivesASecondName(t *testing.T) {
	want, err := host.Unit(host.UnitSpec{Name: "main.telemetry", Also: "main.telemetry_read", Image: "localhost/sealab-svc-telemetry:dev", State: true, Args: []string{"--read-name", "main.telemetry_read"}})
	if err != nil {
		t.Fatal(err)
	}
	var out, errb strings.Builder
	args := []string{"host", "unit", "main.telemetry", "--also", "main.telemetry_read", "--image", "localhost/sealab-svc-telemetry:dev", "--state", "--", "--read-name", "main.telemetry_read"}
	if code := Run(args, strings.NewReader(""), &out, &errb, noEnv); code != 0 || out.String() != want {
		t.Fatalf("exit %d, printed\n%s\nwant\n%s\n%s", code, out.String(), want, errb.String())
	}
	if !strings.Contains(out.String(), "Volume=%t/sealab/services/main.telemetry_read:") {
		t.Fatalf("the unit does not mount the directory of the second name:\n%s", out.String())
	}
	// An empty second name is no second name, as an empty --secret is no
	// secret: the unit is the unit without the flag.
	plain, err := host.Unit(host.UnitSpec{Name: "a.b", Image: "localhost/a:dev"})
	if err != nil {
		t.Fatal(err)
	}
	for _, flag := range [][]string{{"--also", ""}, {"--also="}} {
		out.Reset()
		errb.Reset()
		args := append([]string{"host", "unit", "a.b", "--image", "localhost/a:dev"}, flag...)
		if code := Run(args, strings.NewReader(""), &out, &errb, noEnv); code != 0 || out.String() != plain {
			t.Fatalf("%v: exit %d, printed\n%s\nwant the unit with no second name\n%s", flag, code, out.String(), errb.String())
		}
	}
	// A second name that is the first is refused.
	out.Reset()
	errb.Reset()
	if code := Run([]string{"host", "unit", "a.b", "--also", "a.b", "--image", "localhost/a:dev"}, strings.NewReader(""), &out, &errb, noEnv); code == 0 || out.String() != "" {
		t.Fatalf("a second name that is the first: exit %d, printed %q", code, out.String())
	}
}

func TestHostUnitGivesAGPUAndADataDirectory(t *testing.T) {
	want, err := host.Unit(host.UnitSpec{Name: "llama", Image: "localhost/sealab-svc-llama:dev", GPU: true, Data: "/srv/models", Args: []string{"--", "--model", "/run/sealab/data/m.gguf"}})
	if err != nil {
		t.Fatal(err)
	}
	var out, errb strings.Builder
	args := []string{"host", "unit", "llama", "--image", "localhost/sealab-svc-llama:dev", "--gpu", "--data", "/srv/models", "--", "--", "--model", "/run/sealab/data/m.gguf"}
	if code := Run(args, strings.NewReader(""), &out, &errb, noEnv); code != 0 || out.String() != want {
		t.Fatalf("exit %d, printed\n%s\nwant\n%s\n%s", code, out.String(), want, errb.String())
	}
}

// host unit names mkdir where the host has its programs.
func TestHostUnitNamesMkdirWhereTheHostHasIt(t *testing.T) {
	old := installRoot
	t.Cleanup(func() { installRoot = old })
	installRoot = t.TempDir()
	podman := filepath.Join(installRoot, "run/current-system/sw/bin/podman")
	if err := os.MkdirAll(filepath.Dir(podman), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(podman, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	var out, errb strings.Builder
	if code := Run([]string{"host", "unit", "a", "--image", "localhost/a:dev"}, strings.NewReader(""), &out, &errb, noEnv); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "\nExecStartPre=/run/current-system/sw/bin/mkdir ") || strings.Contains(out.String(), "/usr/bin/") {
		t.Errorf("%s", out.String())
	}
}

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
		services, old := filepath.Join(dir, "s"), filepath.Join(dir, "calls")
		for _, d := range []string{services, old, filepath.Join(dir, "r")} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(old, "ab12.conns"), []byte("[]"), 0o600); err != nil {
			t.Fatal(err)
		}
		args := []string{"--socket", filepath.Join(dir, "linker.sock"), "--realms", filepath.Join(dir, "r"), "--state", filepath.Join(dir, "t"), "--services", services, "--runner", filepath.Join(dir, "u")}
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
