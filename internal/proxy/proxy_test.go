package proxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/inference/anthropic"
	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// unixClient is an HTTP client of the unix socket at path.
func unixClient(socket string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}
}

// realm is a stand-in for the realm socket. It records each request that
// reaches it.
type realm struct {
	mu       sync.Mutex
	requests []seenRequest
	services []string
	// protocols gives a service its protocol in GET /. A service that it
	// does not name has none, unless it is one of the system's two, which
	// have their own.
	protocols map[string]string
	// servers marks the services whose entry in GET / has "server": true.
	servers map[string]bool
	// down gives a service an error entry in GET /, with this message and
	// no protocol, as the Linker lists a service that does not answer.
	down   map[string]string
	answer http.HandlerFunc
	// through takes each request but GET / before the stand-in reads it, and
	// answers it: a test sends the call on to a service.
	through http.Handler
}

// anthropicService is the realm's name that the kind anthropic calls by default.
const anthropicService = "anthropic"

// placeholder is the credential that a client sends. It is no key.
const placeholder = "sealab-placeholder-not-a-key"

type seenRequest struct {
	method, uri string
	header      http.Header
	sum         [32]byte
	length      int64
}

func (rl *realm) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == "/" {
		var entries []map[string]any
		for _, s := range rl.services {
			e := map[string]any{"service": s, "description": "x", "endpoints": []any{}}
			if m, ok := rl.down[s]; ok {
				entries = append(entries, map[string]any{"service": s, "error": map[string]string{"code": "unavailable", "message": m}})
				continue
			}
			if p, ok := rl.protocols[s]; ok {
				if p != "" {
					e["protocol"] = p
				}
			} else {
				if p := map[string]string{linker.RealmService: linker.RealmProtocol, linker.TaskService: linker.TaskProtocol}[s]; p != "" {
					e["protocol"] = p
				}
			}
			if rl.servers[s] {
				e["server"] = true
			}
			entries = append(entries, e)
		}
		json.NewEncoder(w).Encode(map[string]any{"about": "a realm", "realm": map[string]any{"name": "daftpunk", "task": "t1"}, "services": entries})
		return
	}
	// As today's Linker, the stand-in has no path of a set or of the system.
	if r.Method == http.MethodGet && (r.URL.Path == "/model" || r.URL.Path == "/telemetry/write") {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"code":"not_found","message":"not found"}`)
		return
	}
	if rl.through != nil {
		rl.through.ServeHTTP(w, r)
		return
	}
	h := sha256.New()
	n, _ := io.Copy(h, r.Body)
	seen := seenRequest{method: r.Method, uri: r.URL.RequestURI(), header: r.Header.Clone(), length: n}
	copy(seen.sum[:], h.Sum(nil))
	rl.mu.Lock()
	rl.requests = append(rl.requests, seen)
	rl.mu.Unlock()
	if rl.answer != nil {
		rl.answer(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	io.WriteString(w, `{"type":"message"}`)
}

func (rl *realm) seen() []seenRequest {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	return slices.Clone(rl.requests)
}

// anthropicProxy serves the kind anthropic in front of rl, as Run serves it, and
// returns a client of its address and its notes.
func anthropicProxy(t *testing.T, rl *realm) (*http.Client, *Notes) {
	t.Helper()
	client, _, notes := anthropicProxyStill(t, rl, linker.StillTimeout)
	return client, notes
}

// anthropicProxyStill is anthropicProxy with the stillness still, and also returns the
// path of the address.
func anthropicProxyStill(t *testing.T, rl *realm, still time.Duration) (*http.Client, string, *Notes) {
	t.Helper()
	notes := NewNotes()
	client, _, path := proxyKind(t, rl, "anthropic", still, notes)
	return client, path, notes
}

// shortDir is a temporary directory with a short path, because the path of a
// unix socket has at most 107 bytes and t.TempDir holds the test's name.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ag")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

type syncBuffer struct {
	mu sync.Mutex
	bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.Write(p)
}

func TestAModelCallBecomesACallOfTheInstanceOnTheRealmSocket(t *testing.T) {
	rl := &realm{answer: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "2")
		w.Header().Set("X-Should-Retry", "true")
		w.Header().Set("Request-Id", "req_1")
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`)
	}}
	client, notes := anthropicProxy(t, rl)
	body := []byte(`{"model":"m","stream":true,"messages":[]}`)
	req, _ := http.NewRequest(http.MethodPost, "http://localhost/v1/messages?beta=true", bytes.NewReader(body))
	req.Header.Set("Anthropic-Version", "2023-06-01")
	req.Header.Set("Anthropic-Beta", "a,b")
	req.Header.Set("X-Api-Key", placeholder)
	req.Header.Set("X-Claude-Code-Session-Id", "s1")
	req.Header.Set("Keep-Alive", "timeout=5")
	req.Header.Set("Connection", "X-Hop")
	req.Header.Set("X-Hop", "gone")
	req.Header.Set("Sealab-Realm", "/forged")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	answer, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "2" ||
		resp.Header.Get("X-Should-Retry") != "true" || resp.Header.Get("Request-Id") != "req_1" {
		t.Errorf("answer: %d %v", resp.StatusCode, resp.Header)
	}
	if string(answer) != `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}` {
		t.Errorf("answer body: %s", answer)
	}
	seen := rl.seen()
	if len(seen) != 1 {
		t.Fatalf("the realm saw %d requests", len(seen))
	}
	s := seen[0]
	if s.method != http.MethodPost || s.uri != "/anthropic/Messages?beta=true" {
		t.Errorf("the realm saw %s %s", s.method, s.uri)
	}
	if s.sum != sha256.Sum256(body) || s.length != int64(len(body)) {
		t.Errorf("the body changed: %d bytes", s.length)
	}
	for name, want := range map[string]string{
		"Anthropic-Version":        "2023-06-01",
		"Anthropic-Beta":           "a,b",
		"X-Api-Key":                placeholder,
		"X-Claude-Code-Session-Id": "s1",
		"Keep-Alive":               "",
		"X-Hop":                    "",
		"Sealab-Realm":             "",
	} {
		if got := s.header.Get(name); got != want {
			t.Errorf("header %s: %q, want %q", name, got, want)
		}
	}
	if lines := notes.Lines(); len(lines) != 0 {
		t.Errorf("an answer of the provider's is no note of the proxy's: %q", lines)
	}
}

func TestEventsPassAsTheyArrive(t *testing.T) {
	next := make(chan struct{})
	rl := &realm{answer: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for i := range 3 {
			fmt.Fprintf(w, "event: e\ndata: %d\n\n", i)
			http.NewResponseController(w).Flush()
			<-next
		}
	}}
	client, _ := anthropicProxy(t, rl)
	resp, err := client.Post("http://localhost/v1/messages", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)
	for i := range 3 {
		var got []string
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				t.Fatalf("event %d: %v", i, err)
			}
			if line == "\n" {
				break
			}
			got = append(got, line)
		}
		if want := []string{"event: e\n", fmt.Sprintf("data: %d\n", i)}; !slices.Equal(got, want) {
			t.Fatalf("event %d: %q", i, got)
		}
		// The next event is sent only after this one has arrived.
		next <- struct{}{}
	}
}

func TestABodyAndAnAnswerFarAbove1MiBPassWhole(t *testing.T) {
	const size = 8 << 20
	answer := bytes.Repeat([]byte("0123456789abcdef"), size/16)
	rl := &realm{answer: func(w http.ResponseWriter, r *http.Request) { w.Write(answer) }}
	client, _ := anthropicProxy(t, rl)
	body := bytes.Repeat([]byte("fedcba9876543210"), size/16)
	resp, err := client.Post("http://localhost/v1/messages?beta=true", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	n, err := io.Copy(h, resp.Body)
	resp.Body.Close()
	if err != nil || n != size || [32]byte(h.Sum(nil)) != sha256.Sum256(answer) {
		t.Errorf("the answer: %d bytes, %v", n, err)
	}
	seen := rl.seen()
	if len(seen) != 1 || seen[0].length != size || seen[0].sum != sha256.Sum256(body) {
		t.Errorf("the body did not pass whole")
	}
}

// anthropicErrorOf reads an error in the provider's format.
func anthropicErrorOf(t *testing.T, body []byte) (kind, message string) {
	t.Helper()
	var e struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &e); err != nil || e.Type != "error" {
		t.Errorf("not an error of the provider's format: %q", body)
	}
	return e.Error.Type, e.Error.Message
}

// rawCall writes one request of HTTP/1.1 as it is on conn, and returns the
// status line of the answer.
func rawCall(t *testing.T, conn net.Conn, br *bufio.Reader, request string) string {
	t.Helper()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatal(err)
	}
	// The answer to a HEAD has no body, whatever its head says.
	method, _, _ := strings.Cut(request, " ")
	resp, err := http.ReadResponse(br, &http.Request{Method: method})
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.Status
}

func TestOptionsStarGetsTheProxysNotFound(t *testing.T) {
	rl := &realm{}
	_, path, _ := anthropicProxyStill(t, rl, linker.StillTimeout)
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if got := rawCall(t, conn, bufio.NewReader(conn), "OPTIONS * HTTP/1.1\r\nHost: localhost\r\n\r\n"); !strings.HasPrefix(got, "404") {
		t.Errorf("OPTIONS *: %s", got)
	}
	if n := len(rl.seen()); n != 0 {
		t.Errorf("the realm socket got %d requests", n)
	}
}

func TestTheAddressClosesAStillConnection(t *testing.T) {
	_, path, _ := anthropicProxyStill(t, &realm{}, 200*time.Millisecond)
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	br := bufio.NewReader(conn)
	if got := rawCall(t, conn, br, "HEAD /api/hello HTTP/1.1\r\nHost: localhost\r\n\r\n"); !strings.HasPrefix(got, "200") {
		t.Fatalf("hello: %s", got)
	}
	started := time.Now()
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := br.ReadByte(); err != io.EOF {
		t.Fatalf("a still connection: %v", err)
	}
	if d := time.Since(started); d > 3*time.Second {
		t.Errorf("the close took %v", d)
	}
}

func TestAnErrorStreamPassesAsItArrives(t *testing.T) {
	// An error answer with the content type of sealab's own, which is a
	// stream, passes as it arrives once it is too long to be sealab's.
	next := make(chan struct{})
	rl := &realm{answer: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		w.Write(bytes.Repeat([]byte(" "), 8<<10))
		http.NewResponseController(w).Flush()
		<-next
		io.WriteString(w, "{}")
	}}
	client, _ := anthropicProxy(t, rl)
	resp, err := client.Post("http://localhost/v1/messages", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if _, err := io.ReadFull(resp.Body, make([]byte, 8<<10)); err != nil {
		t.Fatal(err)
	}
	close(next)
	if rest, _ := io.ReadAll(resp.Body); string(rest) != "{}" {
		t.Errorf("the rest: %q", rest)
	}
}

// A stand-in command is a program of sh, so that a test never starts the test
// binary as a child: a child that did not know that it is the stand-in would
// run the whole suite again.
//
// run holds a run of the proxy with such a command. Its Environ is made up,
// and holds the directory of the test as DIR.
type run struct {
	c      Config
	dir    string
	stdout *os.File
	stderr *os.File
}

func newRun(t *testing.T, sock, script string) *run {
	t.Helper()
	dir := shortDir(t)
	stdout, _ := os.Create(filepath.Join(dir, "stdout"))
	stderr, _ := os.Create(filepath.Join(dir, "stderr"))
	t.Cleanup(func() { stdout.Close(); stderr.Close() })
	return &run{dir: dir, stdout: stdout, stderr: stderr, c: Config{
		Socket:  sock,
		kinds:   ownKinds(t),
		Dir:     filepath.Join(dir, "addr"),
		Path:    "/bin/sh",
		Args:    []string{"sh", "-c", script},
		Environ: []string{"PATH=/usr/bin:/bin", "DIR=" + dir},
		Stdout:  stdout,
		Stderr:  stderr,
		Signals: make(chan os.Signal, 1),
		// No file, whatever the host of the test has.
		caFile: filepath.Join(dir, "no-ca"),
	}}
}

func (r *run) out() string    { return readFile(r.stdout.Name()) }
func (r *run) errput() string { return readFile(r.stderr.Name()) }
func (r *run) path(name string) string {
	return filepath.Join(r.dir, name)
}
func (r *run) ran() bool {
	_, err := os.Stat(r.path("ran"))
	return err == nil
}

func readFile(path string) string {
	data, _ := os.ReadFile(path)
	return string(data)
}

func waitFor(t *testing.T, path string) {
	t.Helper()
	for range 500 {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s never appeared", path)
}

// holdScript is a command that records that it ran, says whether the address
// was there when it started, waits for the file go, and exits with 3.
const holdScript = `: > "$DIR/ran"
if [ -S "$DIR/addr/anthropic.sock" ]; then : > "$DIR/up"; fi
: > "$DIR/ready"
while [ ! -e "$DIR/go" ]; do sleep 0.02; done
exit 3`

// during runs the proxy with the command of holdScript, calls f once the
// command waits, and returns the proxy's status and error.
func (r *run) during(t *testing.T, f func()) (int, error) {
	t.Helper()
	type result struct {
		status int
		err    error
	}
	done := make(chan result, 1)
	go func() {
		status, err := Run(context.Background(), r.c)
		done <- result{status, err}
	}()
	select {
	case res := <-done:
		return res.status, res.err
	case <-func() chan struct{} {
		ch := make(chan struct{})
		go func() {
			for range 500 {
				if _, err := os.Stat(r.path("ready")); err == nil {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			close(ch)
		}()
		return ch
	}():
	}
	f()
	os.WriteFile(r.path("go"), nil, 0o600)
	select {
	case res := <-done:
		return res.status, res.err
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not end")
		return 0, nil
	}
}

func (r *run) anthropicAddress() *http.Client {
	return unixClient(filepath.Join(r.c.Dir, "anthropic.sock"))
}

// holdsAnthropic is a realm that holds each service, and gives each one that is
// no service of the system the protocol of the kind anthropic.
func holdsAnthropic(services ...string) *realm {
	protocols := map[string]string{}
	for _, s := range services {
		if s != linker.RealmService && s != linker.TaskService && !strings.HasPrefix(s, "sealab.") {
			protocols[s] = anthropic.Protocol
		}
	}
	return &realm{services: services, protocols: protocols}
}

// runBounded runs the proxy and fails the test, by an assertion, when Run does
// not end within a few seconds. It then ends the stand-in command of
// holdScript, so that none stays behind.
func (r *run) runBounded(t *testing.T) (int, error) {
	t.Helper()
	return r.runWithin(t, 3*time.Second)
}

func (r *run) runWithin(t *testing.T, limit time.Duration) (int, error) {
	t.Helper()
	type result struct {
		status int
		err    error
	}
	done := make(chan result, 1)
	go func() {
		status, err := Run(context.Background(), r.c)
		done <- result{status, err}
	}()
	select {
	case res := <-done:
		return res.status, res.err
	case <-time.After(limit):
		os.WriteFile(r.path("go"), nil, 0o600)
		<-done
		t.Fatal("Run did not end: it started the command and waited for it")
		return 0, nil
	}
}

// With the host's bundle of certificate authorities, the command gets the two
// variables that name it. One that is set stays, also when it is empty.
func TestTheCommandIsPointedAtTheCertificatesThatTheTaskHas(t *testing.T) {
	sock := servicetest.Listen(t, holdsAnthropic(anthropicService))
	ca := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(ca, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		file, want string
		env        []string
	}{
		{ca, ca + "|" + ca, nil},
		{ca, "/mine|" + ca, []string{"SSL_CERT_FILE=/mine"}},
		{ca, ca + "|", []string{"GIT_SSL_CAINFO="}},
		{ca, "|/mine", []string{"SSL_CERT_FILE=", "GIT_SSL_CAINFO=/mine"}},
		{ca + ".absent", "unset|unset", nil},
	} {
		r := newRun(t, sock, `printf '%s|%s' "${SSL_CERT_FILE-unset}" "${GIT_SSL_CAINFO-unset}"`)
		r.c.Environ, r.c.caFile = c.env, c.file
		if status, err := Run(context.Background(), r.c); err != nil || status != 0 || r.out() != c.want {
			t.Errorf("%q with %q: status %d, %v, stdout %q, want %q", c.env, c.file, status, err, r.out(), c.want)
		}
	}
}

// The command gets the environment of the configuration, and exactly it: not
// the test's, and nothing that the proxy adds in a task with no certificates.
func TestTheCommandGetsExactlyTheEnvironmentOfTheConfig(t *testing.T) {
	t.Setenv("SEALAB_TEST_CANARY", "sealab-test-canary-7f3a")
	sock := servicetest.Listen(t, holdsAnthropic(anthropicService))
	r := newRun(t, sock, `printf '%s|%s|%s' "$A" "${SEALAB_TEST_CANARY-unset}" "${ANTHROPIC_UNIX_SOCKET-unset}"`)
	r.c.Environ = []string{"PATH=/usr/bin:/bin", "A=1"}
	status, err := Run(context.Background(), r.c)
	if err != nil || status != 0 || r.out() != "1|unset|unset" {
		t.Errorf("status %d, %v, stdout %q", status, err, r.out())
	}
	// With no environment, the command has none.
	r = newRun(t, sock, `printf '%s' "${A-unset}"`)
	r.c.Environ = nil
	if status, err := Run(context.Background(), r.c); err != nil || status != 0 || r.out() != "unset" {
		t.Errorf("nil Environ: status %d, %v, stdout %q", status, err, r.out())
	}
}

func TestTheCommandHasTheStandardInputOfTheConfigOrDevNull(t *testing.T) {
	sock := servicetest.Listen(t, holdsAnthropic(anthropicService))
	r := newRun(t, sock, `cat; echo to-stderr >&2`)
	if status, err := Run(context.Background(), r.c); err != nil || status != 0 || r.out() != "" || r.errput() != "to-stderr\n" {
		t.Errorf("no stdin: status %d, %v, stdout %q, stderr %q", status, err, r.out(), r.errput())
	}
	r = newRun(t, sock, `cat`)
	in, _ := os.Create(r.path("in"))
	in.WriteString("from the run\n")
	in.Seek(0, 0)
	r.c.Stdin = in
	if status, err := Run(context.Background(), r.c); err != nil || status != 0 || r.out() != "from the run\n" {
		t.Errorf("stdin: status %d, %v, stdout %q", status, err, r.out())
	}
}

func TestRunServesTheKindBeforeTheCommandStartsAndExitsWithItsStatus(t *testing.T) {
	rl := holdsAnthropic(anthropicService, "sealab.runner.Read")
	rl.answer = func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "the model's answer\n") }
	sock := servicetest.Listen(t, rl)
	r := newRun(t, sock, holdScript)
	var answer string
	status, err := r.during(t, func() {
		resp, err := r.anthropicAddress().Post("http://localhost/v1/messages?beta=true", "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Error(err)
			return
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		answer = string(body)
	})
	if err != nil || status != 3 {
		t.Fatalf("status %d, %v", status, err)
	}
	if _, err := os.Stat(r.path("up")); err != nil {
		t.Errorf("the address was not there when the command started")
	}
	if answer != "the model's answer\n" || r.errput() != "" {
		t.Errorf("answer %q, stderr %q", answer, r.errput())
	}
	if reqs := rl.seen(); len(reqs) != 1 || reqs[0].uri != "/anthropic/Messages?beta=true" {
		t.Errorf("the realm saw %+v", reqs)
	}
	info, err := os.Stat(r.c.Dir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the directory of the addresses: %v, %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(r.c.Dir, "anthropic.sock")); err == nil {
		t.Errorf("the address is there after the end")
	}
}

func TestTheVariableNamesTheRealmsServiceAndAnEmptyOneIsTheDefault(t *testing.T) {
	k, _ := Lookup("anthropic")
	if k.ServiceVar() != "SEALAB_PROXY_ANTHROPIC_SERVICE" {
		t.Errorf("the variable is %s", k.ServiceVar())
	}
	for _, c := range []struct {
		env  string
		want string
	}{
		{"SEALAB_PROXY_ANTHROPIC_SERVICE=team.anthropic", "/team.anthropic/Messages"},
		{"SEALAB_PROXY_ANTHROPIC_SERVICE=apple-press", "/apple-press/Messages"},
		{"SEALAB_PROXY_ANTHROPIC_SERVICE=", "/anthropic/Messages"},
	} {
		rl := holdsAnthropic("anthropic", "team.anthropic", "apple-press")
		sock := servicetest.Listen(t, rl)
		r := newRun(t, sock, holdScript)
		r.c.Environ = append(r.c.Environ, c.env)
		status, err := r.during(t, func() {
			resp, err := r.anthropicAddress().Post("http://localhost/v1/messages", "application/json", strings.NewReader("{}"))
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
		})
		if err != nil || status != 3 {
			t.Fatalf("%s: status %d, %v", c.env, status, err)
		}
		if reqs := rl.seen(); len(reqs) != 1 || reqs[0].uri != c.want {
			t.Errorf("%s: the realm saw %+v, want %s", c.env, reqs, c.want)
		}
	}
}

// A name that the maker of the realm must bind: the line says what to run.
func TestAKindThatIsRequiredAndNotServedEndsBeforeTheCommand(t *testing.T) {
	const bindLine = "sealab realm bind REALM --bind "
	const variable = "SEALAB_PROXY_ANTHROPIC_SERVICE"
	held := "is held by a service of another protocol"
	// A bind of a held name is taken when no task runs: the line must not say that it is refused.
	refused := "is refused"
	for _, c := range []struct {
		name     string
		realm    *realm
		env      string
		require  bool
		contains []string
		lacks    []string
	}{
		{"variable, absent", holdsAnthropic("anthropic"), variable + "=team.anthropic", false,
			[]string{"holds no name team.anthropic", bindLine + "team.anthropic=SOURCE", anthropic.Protocol, "the realm daftpunk"},
			[]string{"bind daftpunk"}},
		{"variable, another protocol", &realm{services: []string{"team.anthropic"}, protocols: map[string]string{"team.anthropic": "example.org/other/v1"}}, variable + "=team.anthropic", false,
			[]string{held, "example.org/other/v1", "under another name", variable},
			[]string{"--bind team.anthropic=", "bind daftpunk", refused}},
		{"variable, no protocol", &realm{services: []string{"team.anthropic"}, protocols: map[string]string{"team.anthropic": ""}}, variable + "=team.anthropic", false,
			[]string{held, "no protocol", "under another name", variable},
			[]string{"--bind team.anthropic=", refused}},
		{"variable, down", &realm{services: []string{"team.anthropic"}, down: map[string]string{"team.anthropic": "the service cannot be reached"}}, variable + "=team.anthropic", false,
			[]string{"unavailable now", "the service cannot be reached"},
			[]string{"realm bind"}},
		{"require, default absent", holdsAnthropic("sealab.task", "team.anthropic"), "", true,
			[]string{"holds no name anthropic", bindLine + "anthropic=SOURCE", "sealab realm show"}, nil},
		{"require, default of another protocol", &realm{services: []string{"anthropic"}, protocols: map[string]string{"anthropic": "example.org/other/v1"}}, "", true,
			[]string{held, "example.org/other/v1", "under another name", variable},
			[]string{"--bind anthropic=", refused}},
		{"variable, no valid name", holdsAnthropic("anthropic"), variable + "=x; rm -rf /", false,
			[]string{variable, "not a valid name"},
			[]string{"realm bind", "--bind"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			sock := servicetest.Listen(t, c.realm)
			r := newRun(t, sock, holdScript)
			if c.env != "" {
				r.c.Environ = append(r.c.Environ, c.env)
			}
			if c.require {
				r.c.Require = []string{"anthropic"}
			}
			status, err := r.runBounded(t)
			if err == nil || status != 1 || strings.Contains(err.Error(), "\n") {
				t.Fatalf("status %d, %v; want 1 and one line", status, err)
			}
			for _, w := range c.contains {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("the line %q lacks %q", err, w)
				}
			}
			for _, w := range c.lacks {
				if strings.Contains(err.Error(), w) {
					t.Errorf("the line %q holds %q", err, w)
				}
			}
			if r.ran() || r.errput() != "" {
				t.Errorf("the command ran (%v) or the proxy wrote %q", r.ran(), r.errput())
			}
		})
	}
}

func TestAnUnknownKindIsAnError(t *testing.T) {
	r := newRun(t, servicetest.Listen(t, holdsAnthropic(anthropicService)), holdScript)
	r.c.Require = []string{"nonesuch"}
	if status, err := Run(context.Background(), r.c); err == nil || status != 1 || !strings.Contains(err.Error(), `"nonesuch"`) || r.ran() {
		t.Errorf("status %d, %v, ran %v", status, err, r.ran())
	}
}

func TestADefaultNameThatTheRealmDoesNotHoldIsNoError(t *testing.T) {
	sock := servicetest.Listen(t, holdsAnthropic("sealab.task", "team.anthropic"))
	r := newRun(t, sock, `: > "$DIR/ran"; exit 4`)
	status, err := Run(context.Background(), r.c)
	if err != nil || status != 4 || !r.ran() || r.errput() != "" {
		t.Errorf("status %d, %v, ran %v, stderr %q", status, err, r.ran(), r.errput())
	}
	if _, err := os.Stat(filepath.Join(r.c.Dir, "anthropic.sock")); err == nil {
		t.Errorf("the kind is served")
	}
}

func TestADefaultNameOfAnotherProtocolIsNotServedAndIsSaid(t *testing.T) {
	sock := servicetest.Listen(t, &realm{services: []string{"anthropic"}, protocols: map[string]string{"anthropic": "example.org/other/v1"}})
	r := newRun(t, sock, `: > "$DIR/ran"; exit 4`)
	status, err := Run(context.Background(), r.c)
	if err != nil || status != 4 || !r.ran() {
		t.Fatalf("status %d, %v, ran %v", status, err, r.ran())
	}
	if e := r.errput(); strings.Count(e, "\n") != 1 || !strings.HasPrefix(e, "sealab-proxy: ") || !strings.Contains(e, "not served") || !strings.Contains(e, "example.org/other/v1") {
		t.Errorf("stderr %q", e)
	}
	if _, err := os.Stat(filepath.Join(r.c.Dir, "anthropic.sock")); err == nil {
		t.Errorf("the kind is served")
	}
}

// A realm socket that is absent or answers nothing serves no kind. The command
// still runs, unless a kind is required.
func TestARealmSocketThatGivesNoAnswerServesNoKind(t *testing.T) {
	hang := make(chan struct{})
	hung := servicetest.Listen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-hang:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(hang) })
	notJSON := servicetest.Listen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "no") }))
	for name, sock := range map[string]string{
		"absent":   filepath.Join(shortDir(t), "none.sock"),
		"hangs":    hung,
		"not JSON": notJSON,
	} {
		t.Run(name, func(t *testing.T) {
			r := newRun(t, sock, `: > "$DIR/ran"; exit 4`)
			r.c.ReadTimeout = 200 * time.Millisecond
			started := time.Now()
			status, err := Run(context.Background(), r.c)
			if err != nil || status != 4 || !r.ran() {
				t.Fatalf("status %d, %v, ran %v", status, err, r.ran())
			}
			if e := r.errput(); strings.Count(e, "\n") != 1 || !strings.Contains(e, "no kind is served") || !strings.Contains(e, "realm socket") {
				t.Errorf("stderr %q", e)
			}
			if d := time.Since(started); d > 3*time.Second {
				t.Errorf("the read took %v", d)
			}
			for _, tweak := range []func(*Config){
				func(c *Config) { c.Require = []string{"anthropic"} },
				func(c *Config) { c.Environ = append(c.Environ, "SEALAB_PROXY_ANTHROPIC_SERVICE=anthropic") },
			} {
				r := newRun(t, sock, `: > "$DIR/ran"`)
				r.c.ReadTimeout = 200 * time.Millisecond
				tweak(&r.c)
				status, err := Run(context.Background(), r.c)
				if err == nil || status != 1 || strings.Contains(err.Error(), "\n") || !strings.Contains(err.Error(), "realm socket") || r.ran() {
					t.Errorf("status %d, %v, ran %v", status, err, r.ran())
				}
			}
		})
	}
}

func TestTheReadOfTheRealmWaitsAtMostTheDefaultTimeout(t *testing.T) {
	if ReadTimeout > 10*time.Second {
		t.Errorf("ReadTimeout is %v, more than a few seconds", ReadTimeout)
	}
}

func TestAStaleSocketIsReplacedAndTheDirectoryIsClosedToOthers(t *testing.T) {
	sock := servicetest.Listen(t, holdsAnthropic(anthropicService))
	r := newRun(t, sock, holdScript)
	// An earlier run of the proxy in the same container left the socket,
	// in a directory that others could enter.
	os.MkdirAll(r.c.Dir, 0o755)
	os.Chmod(r.c.Dir, 0o755)
	stale, err := net.Listen("unix", filepath.Join(r.c.Dir, "anthropic.sock"))
	if err != nil {
		t.Fatal(err)
	}
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	stale.Close()
	status, err := r.during(t, func() {
		resp, err := r.anthropicAddress().Head("http://localhost/api/hello")
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Errorf("the address answers %v, %v", resp, err)
		}
	})
	if err != nil || status != 3 {
		t.Fatalf("status %d, %v", status, err)
	}
	if info, err := os.Stat(r.c.Dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the directory: %v, %v", info, err)
	}
}

func TestTheNotesOfFailedCallsGoToStderrOnlyWhenTheCommandFails(t *testing.T) {
	for _, c := range []struct {
		script string
		notes  bool
	}{
		{holdScript, true},
		{strings.Replace(holdScript, "exit 3", "exit 0", 1), false},
	} {
		rl := holdsAnthropic(anthropicService)
		rl.answer = func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"code":"not_found","message":"not found"}`+"\n")
		}
		r := newRun(t, servicetest.Listen(t, rl), c.script)
		r.during(t, func() {
			resp, err := r.anthropicAddress().Post("http://localhost/v1/messages", "application/json", strings.NewReader("{}"))
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
		})
		e := r.errput()
		if c.notes != (strings.Contains(e, "sealab-proxy: the realm socket answered not_found")) || (!c.notes && e != "") {
			t.Errorf("notes %v: stderr %q", c.notes, e)
		}
	}
}

func TestAStopDuringTheReadEndsTheProxyAndStartsNoCommand(t *testing.T) {
	release := make(chan struct{})
	sock := servicetest.Listen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// GET / of a Linker that does not answer.
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(release) })
	r := newRun(t, sock, holdScript)
	signals := make(chan os.Signal, 1)
	r.c.Signals = signals
	done := make(chan int, 1)
	go func() {
		status, _ := Run(context.Background(), r.c)
		done <- status
	}()
	time.Sleep(100 * time.Millisecond)
	signals <- syscall.SIGTERM
	select {
	case status := <-done:
		if status != 128+int(syscall.SIGTERM) {
			t.Errorf("status %d, want %d", status, 128+int(syscall.SIGTERM))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not end at the stop")
	}
	if r.ran() {
		t.Errorf("the command started")
	}
}

func TestASignalReachesTheCommandAndRunEndsWithItsStatus(t *testing.T) {
	sock := servicetest.Listen(t, holdsAnthropic(anthropicService))
	r := newRun(t, sock, `trap 'exit 7' TERM; : > "$DIR/ready"; while :; do sleep 0.02; done`)
	signals := make(chan os.Signal, 1)
	r.c.Signals = signals
	done := make(chan int)
	go func() {
		status, _ := Run(context.Background(), r.c)
		done <- status
	}()
	waitFor(t, r.path("ready"))
	signals <- syscall.SIGTERM
	select {
	case status := <-done:
		if status != 7 {
			t.Errorf("status %d, want the command's 7", status)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not end after SIGTERM")
	}
}

func TestACommandThatIgnoresTheStopIsKilledAndAKilledCommandGives128AndTheSignal(t *testing.T) {
	sock := servicetest.Listen(t, holdsAnthropic(anthropicService))
	r := newRun(t, sock, `trap '' TERM; : > "$DIR/ready"; while :; do sleep 0.02; done`)
	signals := make(chan os.Signal, 1)
	r.c.Signals = signals
	r.c.KillAfter = 200 * time.Millisecond
	done := make(chan int)
	go func() {
		status, _ := Run(context.Background(), r.c)
		done <- status
	}()
	waitFor(t, r.path("ready"))
	signals <- syscall.SIGTERM
	select {
	case status := <-done:
		if status != 128+int(syscall.SIGKILL) {
			t.Errorf("status %d, want %d", status, 128+int(syscall.SIGKILL))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not end")
	}
}

func TestACommandThatDoesNotStartIsAnError(t *testing.T) {
	r := newRun(t, servicetest.Listen(t, holdsAnthropic(anthropicService)), "")
	r.c.Path, r.c.Args = r.path("no-such-program"), []string{"no-such-program"}
	if status, err := Run(context.Background(), r.c); err == nil || status != 126 {
		t.Errorf("status %d, %v", status, err)
	}
}

func TestADirectoryThatIsALinkIsRefused(t *testing.T) {
	sock := servicetest.Listen(t, holdsAnthropic(anthropicService))
	r := newRun(t, sock, holdScript)
	target := filepath.Join(r.dir, "target")
	os.Mkdir(target, 0o755)
	os.Chmod(target, 0o755)
	os.Symlink(target, r.c.Dir)
	r.c.Require = []string{"anthropic"}
	status, err := r.runBounded(t)
	if err == nil || status != 1 || strings.Contains(err.Error(), "\n") || !strings.Contains(err.Error(), "link") || r.ran() {
		t.Errorf("status %d, %v, ran %v", status, err, r.ran())
	}
	if info, _ := os.Stat(target); info.Mode().Perm() != 0o755 {
		t.Errorf("the mode of the directory behind the link is %v", info.Mode().Perm())
	}
}

// The Linker answers GET / after at most DescribeTimeout, when a service of the
// realm never describes itself. The proxy must wait for that answer.
func TestTheReadWaitsForTheLinkersAnswerBesideAServiceThatNeverDescribesItself(t *testing.T) {
	if testing.Short() {
		t.Skip("the Linker's bound is a few seconds")
	}
	stuck := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	anthropicService := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"service":"anthropic","protocol":%q,"description":"A stand-in.","endpoints":[{"name":"Messages","description":"Calls.","inputSchema":{"type":"object","additionalProperties":false},"outputSchema":{"type":"object"},"examples":[{"input":{},"output":{}}]}]}`, anthropic.Protocol)
	})
	path, err := service.ParseRealmPath("/demo1234")
	if err != nil {
		t.Fatal(err)
	}
	realm, err := linker.NewRealm("demo", path, linker.Services{"anthropic": anthropicService, "slow.S": stuck}, []string{"anthropic", "slow.S"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := newRun(t, servicetest.Listen(t, realm), `: > "$DIR/ran"; exit 4`)
	r.c.Require = []string{"anthropic"}
	status, err := r.runWithin(t, 20*time.Second)
	if err != nil || status != 4 || !r.ran() {
		t.Errorf("status %d, %v, ran %v", status, err, r.ran())
	}
}

func TestTheReadTimeoutIsTheLinkersBoundAndAMargin(t *testing.T) {
	if ReadTimeout <= linker.DescribeTimeout {
		t.Errorf("ReadTimeout %v does not exceed the Linker's DescribeTimeout %v", ReadTimeout, linker.DescribeTimeout)
	}
}

// A stop that arrives after the read and before the start starts nothing.
func TestAStopAfterTheReadStartsNoCommand(t *testing.T) {
	sock := servicetest.Listen(t, holdsAnthropic(anthropicService))
	// The command inherits an ignored SIGTERM, so a command that starts runs
	// to its end whatever the proxy passes on.
	signal.Ignore(syscall.SIGTERM)
	t.Cleanup(func() { signal.Reset(syscall.SIGTERM) })
	r := newRun(t, sock, `: > "$DIR/ran"; exit 9`)
	signals := make(chan os.Signal, 1)
	r.c.Signals = signals
	r.c.beforeStart = func() { signals <- syscall.SIGTERM }
	status, err := r.runBounded(t)
	if err != nil || status != 128+int(syscall.SIGTERM) || r.ran() {
		t.Errorf("status %d, %v, ran %v", status, err, r.ran())
	}
}

func TestACommandThatCannotBeStartedGives126(t *testing.T) {
	r := newRun(t, servicetest.Listen(t, holdsAnthropic(anthropicService)), "")
	script := r.path("script")
	os.WriteFile(script, []byte("#!/no/such/interpreter\n"), 0o755)
	r.c.Path, r.c.Args = script, []string{"script"}
	if status, err := Run(context.Background(), r.c); err == nil || status != 126 {
		t.Errorf("status %d, %v", status, err)
	}
}

func TestANoteIsKeyedByTheKindAndTheCode(t *testing.T) {
	n := NewNotes()
	n.add("one", "not_found", "a")
	n.add("one", "not_found", "a again")
	n.add("two", "not_found", "b")
	if got := n.Lines(); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("notes %q", got)
	}
}

// The general parts take the provider's own words from the kind.
func TestTheGeneralPartsTakeTheProvidersWordsFromTheKind(t *testing.T) {
	k := Kind{Name: "other", Protocol: "example.org/other/v1", Calls: []Call{{Path: "/other/call", Endpoint: "Other"}}, Warmup: "/other/hello",
		Failure: func(status int, code, message string) any {
			return fmt.Sprintf("OTHER %d %s %s", status, code, message)
		}}
	if text := k.explain("svc", "Other", "unavailable", "down"); !strings.Contains(text, "svc/Other") || strings.Contains(text, "Messages") {
		t.Errorf("explain: %q", text)
	}
	rec := httptest.NewRecorder()
	tr := &translator{ResponseWriter: rec, kind: k, service: "svc", endpoint: "Other"}
	tr.Header().Set("Content-Type", "application/json")
	tr.WriteHeader(http.StatusNotFound)
	tr.Write([]byte(`{"code":"not_found","message":"no"}`))
	notes := NewNotes()
	tr.finish(notes)
	if body := rec.Body.String(); !strings.HasPrefix(body, `"OTHER 404 not_found sealab: `) || strings.Contains(body, "invalid_request_error") {
		t.Errorf("the answer is %q", body)
	}
	// relayHandler reads the endpoint, the path and the warm-up of the kind.
	rl := &realm{}
	sock := servicetest.Listen(t, rl)
	srv := httptest.NewServer(relayHandler(k, sock, "svc", notes))
	t.Cleanup(srv.Close)
	if resp, err := http.Post(srv.URL+"/other/call", "application/json", strings.NewReader("{}")); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
	}
	if reqs := rl.seen(); len(reqs) != 1 || reqs[0].uri != "/svc/Other" {
		t.Errorf("the realm saw %+v", reqs)
	}
	req, _ := http.NewRequest(http.MethodHead, srv.URL+"/other/hello", nil)
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != http.StatusOK {
		t.Errorf("warm-up: %v, %v", resp, err)
	}
}

func TestAnErrorOfSealabsOwnHasExactlyTheMembersCodeAndMessage(t *testing.T) {
	for body, ok := range map[string]bool{
		`{"code":"a","message":"m"}` + "\n":                   true,
		`{"Code":"a","message":"m"}`:                          false,
		`{"code":"a","code":"b","message":"m"}`:               false,
		`{"code":"a","message":"m","message":"n"}`:            false,
		`{"code":"a","message":"m","type":"error"}`:           false,
		`{"code":"a","message":"m"}{"code":"b"}`:              false,
		`{"code":"a"}`:                                        false,
		`{"code":null,"message":"m"}`:                         false,
		`{"type":"error","error":{"type":"x","message":"m"}}`: false,
	} {
		if _, _, got := sealabError([]byte(body)); got != ok {
			t.Errorf("%s: %v, want %v", body, got, ok)
		}
	}
}

// kind returns the run's kind of that name, with the address of the run's own.
func (r *run) kind(name string) Kind {
	for _, k := range r.c.kinds {
		if k.Name == name {
			return k
		}
	}
	panic("the run has no kind " + name)
}

// The proxy's address speaks HTTP/1.1 alone: the HTTP/2 preface gets no
// SETTINGS frame.
func TestTheProxyAddressAnswersNoHTTP2(t *testing.T) {
	rl := &realm{answer: func(w http.ResponseWriter, r *http.Request) {}}
	_, network, address := proxyKind(t, rl, "anthropic", linker.StillTimeout, nil)
	conn, err := net.Dial(network, address)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(2 * time.Second))
	io.WriteString(conn, "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n\x00\x00\x00\x04\x00\x00\x00\x00\x00")
	head := make([]byte, 9)
	n, _ := io.ReadFull(conn, head)
	// A SETTINGS frame has the type 4 at the fourth byte.
	if n == 9 && head[3] == 4 && !strings.HasPrefix(string(head), "HTTP/") {
		t.Fatalf("the proxy answered the preface with frames: % x", head)
	}
}

// The proxy relays to a provider, so no header of a call whose name starts
// with Sealab- passes it, in any letter case.
func TestTheProxyRelaysNoSealabHeader(t *testing.T) {
	rl := holdsAnthropic()
	client, _ := anthropicProxy(t, rl)
	req, err := http.NewRequest("POST", "http://anthropic/v1/messages", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Sealab-Duplex", "1")
	req.Header.Set(service.ScopeHeader, "/forged")
	req.Header["sealab-anything"] = []string{"x"}
	req.Header.Set("Sealabs-Own", "kept")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	seen := rl.seen()
	if len(seen) != 1 {
		t.Fatalf("%d requests reached the socket", len(seen))
	}
	for name := range seen[0].header {
		if strings.HasPrefix(strings.ToLower(name), "sealab-") {
			t.Errorf("the socket received %s: %q", name, seen[0].header[name])
		}
	}
	if seen[0].header.Get("Sealabs-Own") != "kept" {
		t.Errorf("the socket received Sealabs-Own %q, want the caller's", seen[0].header.Get("Sealabs-Own"))
	}
}
