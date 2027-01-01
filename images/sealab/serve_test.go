package sealab

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/host"
)

// served is a python3 program that serves the name graph in a directory of
// its own.
type served struct {
	name   string
	dir    string
	socket string
	pid    int
	mu     sync.Mutex
	stderr bytes.Buffer
	client *http.Client
}

// log gives what the program wrote to standard error so far.
func (s *served) log() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stderr.String()
}

// serveProgram serves the name graph with these endpoints. It reads the
// directory from SERVE_DIR.
const serveProgram = `
import os, subprocess, sys, threading, sealab

def cluster(body):
    return {"cluster": "c-" + body.get("did", "")}

def boom(body):
    raise RuntimeError("the secret detail")

def refuse(body):
    raise sealab.Error("already_exists", "it is there")

def odd(body):
    raise sealab.Error("teapot", "short and stout")

def unknown(body):
    raise sealab.Error("unknown", "it may have happened")

def who(body):
    in_thread = []
    t = threading.Thread(target=lambda: in_thread.append(sealab.caller()))
    t.start()
    t.join()
    return {"caller": sealab.caller(), "thread": in_thread[0]}

def nodict(body):
    return [1]

if "CONN_TIMEOUT" in os.environ: sealab._CONN_TIMEOUT = float(os.environ["CONN_TIMEOUT"])
if "MAX_CONNECTIONS" in os.environ: sealab._MAX_CONNECTIONS = int(os.environ["MAX_CONNECTIONS"])
if "OTLP_TIMEOUT" in os.environ: sealab._OTLP_TIMEOUT = float(os.environ["OTLP_TIMEOUT"])
def rest(body):
    return {"rest": sealab.rest()}

gate = threading.Event()

def block(body):
    gate.wait(30)
    return {"blocked": True}

def release(body):
    gate.set()
    return {}

def large(body):
    return {"large": "x" * (8 << 20)}

# The sockets above its standard three that a program holds, then "end", which
# shows that the program ran.
SOCKETS = """
import os, stat
for fd in range(3, 256):
    try:
        if stat.S_ISSOCK(os.fstat(fd).st_mode):
            print(fd)
    except OSError:
        pass
print("end")
"""

def descriptors(body):
    child = subprocess.run([sys.executable, "-S", "-c", SOCKETS], close_fds=False, capture_output=True, text=True)
    return {"sockets": child.stdout.split()}

# The endpoints of MORE are apart, so that the description stays as it is for
# the other tests.
more = {}
if "MORE" in os.environ:
    more = {
        "WhoAll": sealab.Endpoint(who, "Has a name that starts with Who."),
        "Large": sealab.Endpoint(large, "Gives 8 MiB."),
        "Descriptors": sealab.Endpoint(descriptors, "Lists the sockets of a program."),
    }

schema = {"type": "object"}
sealab.serve(os.environ.get("NAME", "graph"), "Answers questions about the follow graph.", {
    "Cluster": sealab.Endpoint(cluster, "Gives the cluster of a DID.", schema, {"type": "object"}, [{"input": {}, "output": {}}]),
    "NoExamples": sealab.Endpoint(cluster, "Has schemas and no examples.", schema, {"type": "object"}),
    "Plain": sealab.Endpoint(cluster, "Has no schema."),
    "Boom": sealab.Endpoint(boom, "Raises."),
    "Refuse": sealab.Endpoint(refuse, "Refuses."),
    "Odd": sealab.Endpoint(odd, "Raises an odd code."),
    "Unknown": sealab.Endpoint(unknown, "Raises unknown."),
    "NoDict": sealab.Endpoint(nodict, "Gives a list."),
    "Who": sealab.Endpoint(who, "Says the caller."),
    "Rest": sealab.Endpoint(rest, "Says the rest of the path.", takes_rest=True),
    "Block": sealab.Endpoint(block, "Waits."),
    "Release": sealab.Endpoint(release, "Releases."),
    **more,
}, directory=os.environ["SERVE_DIR"], %s)
`

// serve starts the program with extra keywords for serve, and waits for the
// socket. The first sight of the socket must show its final mode. The program
// has the socket of a linker of its own, unless env names another.
func serve(t *testing.T, extra string, env ...string) *served {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is missing")
	}
	dir, err := os.MkdirTemp("", "sl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	here, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	name := "graph"
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, "NAME="); ok {
			name = v
		}
	}
	s := &served{name: name, dir: dir, socket: filepath.Join(dir, name+".sock")}
	ctx, cancel := context.WithTimeout(context.Background(), pythonLimit)
	t.Cleanup(cancel)
	// The umask is strict, so that a mode of 0666 is the module's doing.
	cmd := exec.CommandContext(ctx, py, "-S", "-B", "-c", "import os; os.umask(0o077)\n"+strings_(serveProgram, extra))
	cmd.Env = append([]string{"PYTHONPATH=" + here, "SERVE_DIR=" + dir, "SEALAB_SOCKET=" + startLinker(t, &linker{}).socket}, env...)
	cmd.Stderr = lockedWriter{&s.mu, &s.stderr}
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	s.pid = cmd.Process.Pid
	exited := make(chan struct{})
	go func() { cmd.Wait(); close(exited) }()
	t.Cleanup(func() { cancel(); <-exited })
	deadline := time.Now().Add(20 * time.Second)
	for {
		fi, err := os.Lstat(s.socket)
		if err == nil {
			if fi.Mode() != os.ModeSocket|0o666 {
				t.Fatalf("the socket has mode %v, want %v", fi.Mode(), os.ModeSocket|0o666)
			}
			break
		}
		select {
		case <-exited:
			deadline = time.Now()
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("no socket: %s", s.log())
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Each connection of the client is one delivery.
	// A delivery that fails ends the goroutine of the dial and no test, so the
	// client bounds each request.
	s.client = &http.Client{Timeout: pythonLimit / 2, Transport: &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		return deliver(t, s, record{name: s.name}).switched().client, nil
	}}}
	t.Cleanup(s.client.CloseIdleConnections)
	return s
}

func strings_(program, extra string) string { return strings.Replace(program, "%s", extra, 1) }

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// do sends a request on a delivered connection, and gives the status, the
// header and the body.
func (s *served) do(t *testing.T, method, path, body string, header ...string) (int, http.Header, string) {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	return s.doBody(t, method, path, r, header...)
}

func (s *served) doBody(t *testing.T, method, path string, body io.Reader, header ...string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequest(method, "http://sealab"+path, body)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Add(header[i], header[i+1])
	}
	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, string(b)
}

func decode(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("%v: %q", err, s)
	}
	return m
}

func TestServeDescribesTheName(t *testing.T) {
	s := serve(t, `protocol="example.com/graph/v1"`)
	status, h, body := s.do(t, "GET", "/", "")
	if status != 200 || !strings.HasPrefix(h.Get("Content-Type"), "application/json") {
		t.Fatalf("status %d, type %q: %s", status, h.Get("Content-Type"), body)
	}
	got := decode(t, body)
	if got["service"] != "graph" || got["description"] != "Answers questions about the follow graph." || got["protocol"] != "example.com/graph/v1" {
		t.Errorf("description %v", got)
	}
	eps := got["endpoints"].([]any)
	if len(eps) != 12 {
		t.Fatalf("%d endpoints: %v", len(eps), eps)
	}
	byName := map[string]map[string]any{}
	for _, e := range eps {
		m := e.(map[string]any)
		byName[m["name"].(string)] = m
	}
	c := byName["Cluster"]
	if c["description"] != "Gives the cluster of a DID." || c["inputSchema"] == nil || c["outputSchema"] == nil || c["examples"] == nil {
		t.Errorf("Cluster %v", c)
	}
	if x, ok := byName["NoExamples"]["examples"].([]any); !ok || len(x) != 0 {
		t.Errorf("NoExamples has examples %v, want []", byName["NoExamples"]["examples"])
	}
	p := byName["Plain"]
	if _, ok := p["inputSchema"]; ok {
		t.Errorf("Plain has a schema: %v", p)
	}
	if _, ok := p["outputSchema"]; ok {
		t.Errorf("Plain has a schema: %v", p)
	}
	if _, ok := p["examples"]; ok {
		t.Errorf("Plain has examples: %v", p)
	}
}

// TestServeDescriptionPassesTheLinkersRules states the rules of checkDescription
// (internal/linker/root.go) for an endpoint, so that the description of each
// shape of endpoint is held to them: no schemas and no examples, or both
// schemas and a list of examples with an input and an output each.
func TestServeDescriptionPassesTheLinkersRules(t *testing.T) {
	s := serve(t, ``)
	_, _, body := s.do(t, "GET", "/", "")
	for _, e := range decode(t, body)["endpoints"].([]any) {
		m := e.(map[string]any)
		in, hasIn := m["inputSchema"]
		out, hasOut := m["outputSchema"]
		examples, hasExamples := m["examples"]
		if !hasIn && !hasOut {
			if hasExamples {
				t.Errorf("%v: no schemas and examples", m)
			}
			continue
		}
		if !hasIn || !hasOut {
			t.Errorf("%v: one schema of the two", m)
			continue
		}
		if i, ok := in.(map[string]any); !ok || i["type"] != "object" {
			t.Errorf("%v: inputSchema is not an object with type object", m)
		}
		if _, ok := out.(map[string]any); !ok {
			t.Errorf("%v: outputSchema is not an object", m)
		}
		list, ok := examples.([]any)
		if !ok {
			t.Errorf("%v: no list of examples", m)
		}
		for _, x := range list {
			if xm, ok := x.(map[string]any); !ok || xm["input"] == nil || xm["output"] == nil {
				t.Errorf("%v: an example lacks an input or an output", m)
			}
		}
	}
}

func TestServeDescriptionHasNoProtocolByDefault(t *testing.T) {
	s := serve(t, ``)
	_, _, body := s.do(t, "GET", "/", "")
	if _, ok := decode(t, body)["protocol"]; ok {
		t.Errorf("protocol in %s", body)
	}
}

func TestServeCallsAnEndpoint(t *testing.T) {
	s := serve(t, ``)
	status, h, body := s.do(t, "POST", "/Cluster", `{"did":"d1"}`, "Content-Type", "application/json")
	if status != 200 || !strings.HasPrefix(h.Get("Content-Type"), "application/json") || decode(t, body)["cluster"] != "c-d1" {
		t.Errorf("status %d, type %q: %s", status, h.Get("Content-Type"), body)
	}
	// An empty body is {}.
	status, _, body = s.do(t, "POST", "/Cluster", "")
	if status != 200 || decode(t, body)["cluster"] != "c-" {
		t.Errorf("empty body: %d %s", status, body)
	}
	// A body of unknown length comes in chunks.
	status, _, body = s.doBody(t, "POST", "/Cluster", io.NopCloser(strings.NewReader(`{"did":"d2"}`)))
	if status != 200 || decode(t, body)["cluster"] != "c-d2" {
		t.Errorf("chunked body: %d %s", status, body)
	}
}

func TestServeErrors(t *testing.T) {
	s := serve(t, ``)
	big := `{"did":"` + strings.Repeat("a", 1<<20) + `"}`
	for _, c := range []struct {
		name, method, path, body string
		status                   int
		code                     string
	}{
		{"unknown endpoint", "POST", "/Nope", `{}`, 404, "not_found"},
		{"lower case endpoint", "POST", "/cluster", `{}`, 404, "not_found"},
		{"a name before the endpoint", "POST", "/other/Cluster", `{}`, 404, "not_found"},
		{"empty part below an endpoint", "POST", "/Cluster//x", `{}`, 404, "not_found"},
		{"not JSON", "POST", "/Cluster", `{`, 400, "invalid_argument"},
		{"array", "POST", "/Cluster", `[]`, 400, "invalid_argument"},
		{"null", "POST", "/Cluster", `null`, 400, "invalid_argument"},
		{"trailing text", "POST", "/Cluster", `{} x`, 400, "invalid_argument"},
		{"body above 1 MiB", "POST", "/Cluster", big, 400, "invalid_argument"},
		{"GET of an endpoint", "GET", "/Cluster", "", 400, "invalid_argument"},
		{"POST of the name", "POST", "/", `{}`, 400, "invalid_argument"},
		{"DELETE of the name", "DELETE", "/", "", 400, "invalid_argument"},
		{"PUT of an endpoint", "PUT", "/Cluster", "", 400, "invalid_argument"},
		{"DELETE of another path", "DELETE", "/other", "", 404, "not_found"},
		{"PUT of an unknown endpoint", "PUT", "/Nope", "", 404, "not_found"},
		{"sealab.Error", "POST", "/Refuse", `{}`, 409, "already_exists"},
		{"sealab.Error with an unknown code", "POST", "/Odd", `{}`, 500, "internal"},
		{"sealab.Error unknown", "POST", "/Unknown", `{}`, 500, "internal"},
		{"other exception", "POST", "/Boom", `{}`, 500, "internal"},
		{"answer that is no object", "POST", "/NoDict", `{}`, 500, "internal"},
	} {
		status, h, body := s.do(t, c.method, c.path, c.body)
		if status != c.status || !strings.HasPrefix(h.Get("Content-Type"), "application/json") {
			t.Errorf("%s: status %d, type %q, want %d: %s", c.name, status, h.Get("Content-Type"), c.status, body)
			continue
		}
		got := decode(t, body)
		if got["code"] != c.code {
			t.Errorf("%s: %s, want code %s", c.name, body, c.code)
		}
		if m, _ := got["message"].(string); m == "" {
			t.Errorf("%s: no message in %s", c.name, body)
		}
		if len(got) != 2 {
			t.Errorf("%s: members other than code and message: %s", c.name, body)
		}
	}
	_, _, body := s.do(t, "POST", "/Refuse", `{}`)
	if decode(t, body)["message"] != "it is there" {
		t.Errorf("message %s", body)
	}
	_, _, body = s.do(t, "POST", "/Boom", `{}`)
	if strings.Contains(body, "secret") || strings.Contains(body, "Traceback") {
		t.Errorf("the caller sees the cause: %s", body)
	}
	// The server goes on after each error.
	if status, _, _ := s.do(t, "POST", "/Cluster", `{}`); status != 200 {
		t.Errorf("status %d after errors", status)
	}
	if log := s.log(); !strings.Contains(log, "Traceback") || !strings.Contains(log, "the secret detail") {
		t.Errorf("no traceback on standard error: %q", log)
	}
}

func TestAFunctionLearnsTheCallersPath(t *testing.T) {
	s := serve(t, ``)
	for _, path := range []string{"/ab1/zz", "/", "/cd2"} {
		d := deliver(t, s, record{caller: path}).switched()
		for range 2 {
			status, body := d.do("POST", "/Who", `{}`)
			if status != 200 {
				t.Fatalf("status %d: %s", status, body)
			}
			if got := decode(t, body); got["caller"] != path || got["thread"] != nil {
				t.Errorf("a call of %s gives %s", path, body)
			}
		}
	}
	if got := run(t, nil, "/none.sock", `import json, sealab; print(json.dumps({"caller": sealab.caller()}))`); got["caller"] != nil {
		t.Errorf("outside a call, the caller is %v", got["caller"])
	}
}

func TestServeSocketHasMode0666(t *testing.T) {
	// serve checks the mode at the first sight of the socket, under a umask of 077.
	s := serve(t, ``)
	fi, err := os.Lstat(s.socket)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode() != os.ModeSocket|0o666 {
		t.Errorf("mode %v", fi.Mode())
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("the directory holds %d entries, want the socket alone", len(entries))
	}
}

func TestServeRefusesANameBeforeItBinds(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is missing")
	}
	here, _ := filepath.Abs(".")
	long := strings.Repeat("a", 85)
	for _, name := range []string{"", "1a", "a b", "a/b", "a..b", ".a", "a.", "a-", "A-b", "a_b-c", "a-" + strings.Repeat("b", 62), "é", long, "a\n"} {
		dir := t.TempDir()
		out, err := runPython(py, `
import os, sealab
try:
    sealab.serve(os.environ["NAME"], "d", {}, directory=os.environ["SERVE_DIR"])
except ValueError:
    print("ValueError")
`, []string{"PYTHONPATH=" + here, "SERVE_DIR=" + dir, "NAME=" + name}, pythonLimit)
		if err != nil || strings.TrimSpace(string(out)) != "ValueError" {
			t.Errorf("name %q: %v: %s", name, err, out)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Errorf("name %q: left %d files", name, len(entries))
		}
	}
	// The longest name and a name of several parts are served, and a name that
	// starts with sealab, or is spelled as a name of before, is a name like any
	// other.
	for _, name := range []string{strings.Repeat("a", 84), "team.graph_2", "sealab", "Sealab.x", "sealab.task", "sealab.telemetry.read", "apple-press", "a-b-c", "a" + strings.Repeat("-", 61) + "b"} {
		s := serveNamed(t, name)
		if status, _, _ := s.do(t, "GET", "/", ""); status != 200 {
			t.Errorf("name %q: status %d", name, status)
		}
	}
}

func TestServeRefusesAnEndpointBeforeItBinds(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is missing")
	}
	here, _ := filepath.Abs(".")
	for _, key := range []string{`"a.b"`, `"1a"`, `""`, `"a b"`, `3`} {
		dir := t.TempDir()
		out, err := runPython(py, `
import os, sealab
try:
    sealab.serve("graph", "d", {`+key+`: sealab.Endpoint(print, "d")}, directory=os.environ["SERVE_DIR"])
except ValueError:
    print("ValueError")
`, []string{"PYTHONPATH=" + here, "SERVE_DIR=" + dir}, pythonLimit)
		if err != nil || strings.TrimSpace(string(out)) != "ValueError" {
			t.Errorf("endpoint %s: %v: %s", key, err, out)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Errorf("endpoint %s: left %d files", key, len(entries))
		}
	}
	dir := t.TempDir()
	out, err := runPython(py, `
import os, sealab
try:
    sealab.serve("graph", "d", {"A": print}, directory=os.environ["SERVE_DIR"])
except TypeError:
    print("TypeError")
`, []string{"PYTHONPATH=" + here, "SERVE_DIR=" + dir}, pythonLimit)
	if err != nil || strings.TrimSpace(string(out)) != "TypeError" {
		t.Errorf("not an Endpoint: %v: %s", err, out)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("not an Endpoint: left %d files", len(entries))
	}
}

// serveNamed serves the name with no endpoint.
func serveNamed(t *testing.T, name string, env ...string) *served {
	t.Helper()
	return serve(t, ``, append([]string{"NAME=" + name}, env...)...)
}

func TestServeRefusesABadProtocol(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is missing")
	}
	here, _ := filepath.Abs(".")
	for _, p := range []string{"", "graph", "Example.com/graph/v1", "example.com/graph", "example.com/graph/v1\n", "example.com/" + strings.Repeat("a", 120) + "/v1", "1"} {
		dir := t.TempDir()
		out, err := runPython(py, `
import os, sealab
try:
    sealab.serve("graph", "d", {}, directory=os.environ["SERVE_DIR"], protocol=os.environ["P"])
except ValueError:
    print("ValueError")
`, []string{"PYTHONPATH=" + here, "SERVE_DIR=" + dir, "P=" + p}, pythonLimit)
		if err != nil || strings.TrimSpace(string(out)) != "ValueError" {
			t.Errorf("protocol %q: %v: %s", p, err, out)
		}
	}
}

func TestEndpointHasBothSchemasOrNeither(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is missing")
	}
	here, _ := filepath.Abs(".")
	out, err := runPython(py, `
import sealab
f = lambda b: {}
sealab.Endpoint(f, "d")
sealab.Endpoint(f, "d", {"type": "object"}, {"type": "object"})
for kw in ({"input_schema": {"type": "object"}}, {"output_schema": {"type": "object"}}):
    try:
        sealab.Endpoint(f, "d", **kw)
        print("no error", kw)
    except ValueError:
        pass
print("done")
`, []string{"PYTHONPATH=" + here}, pythonLimit)
	if err != nil || strings.TrimSpace(string(out)) != "done" {
		t.Errorf("%v: %s", err, out)
	}
}

func TestEndpointRefusesWhatTheLinkerRefuses(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is missing")
	}
	here, _ := filepath.Abs(".")
	out, err := runPython(py, `
import sealab
f = lambda b: {}
o = {"type": "object"}
for kw in (
    {"examples": []},
    {"examples": [{"input": {}, "output": {}}]},
    {"input_schema": {}, "output_schema": o},
    {"input_schema": {"type": "string"}, "output_schema": o},
    {"input_schema": [], "output_schema": o},
    {"input_schema": o, "output_schema": []},
    {"input_schema": o, "output_schema": "x"},
):
    try:
        sealab.Endpoint(f, "d", **kw)
        print("no error", kw)
    except ValueError:
        pass
sealab.Endpoint(f, "d", o, {})
sealab.Endpoint(f, "d", o, o, [])
print("done")
`, []string{"PYTHONPATH=" + here}, pythonLimit)
	if err != nil || strings.TrimSpace(string(out)) != "done" {
		t.Errorf("%v: %s", err, out)
	}
}

func TestServeAnswersTwoCallsAtOnce(t *testing.T) {
	s := serve(t, ``)
	done := make(chan string, 1)
	go func() {
		_, _, body := s.do(t, "POST", "/Block", `{}`)
		done <- body
	}()
	// Block holds a thread until Release runs; both must end.
	time.Sleep(200 * time.Millisecond)
	if status, _, _ := s.do(t, "POST", "/Release", `{}`); status != 200 {
		t.Fatalf("Release: status %d", status)
	}
	select {
	case body := <-done:
		if decode(t, body)["blocked"] != true {
			t.Errorf("Block answered %s", body)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Block did not end")
	}
}

func TestServeAgreesWithTheLinkersDial(t *testing.T) {
	s := serve(t, ``)
	c, err := host.DialPacketBelow(context.Background(), s.dir, "graph.sock")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fd, client := pair(t)
	d := offer(t, c.(*net.UnixConn), record{}.message(), client, fd).switched()
	if status, body := d.do("POST", "/Cluster", `{"did":"d3"}`); status != 200 || decode(t, body)["cluster"] != "c-d3" {
		t.Errorf("status %d: %s", status, body)
	}
}

func TestServeClosesAStalledBody(t *testing.T) {
	s := serve(t, ``, "CONN_TIMEOUT=1")
	d := deliver(t, s, record{}).switched()
	c := d.client
	io.WriteString(c, "POST /Cluster HTTP/1.1\r\nHost: x\r\nContent-Length: 100\r\n\r\n{\"did\"")
	// Another call succeeds while the first stalls.
	if status, _, _ := s.do(t, "POST", "/Cluster", `{}`); status != 200 {
		t.Errorf("status %d while a body stalls", status)
	}
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	start := time.Now()
	n, err := io.Copy(io.Discard, c)
	if err != nil {
		t.Fatalf("the server did not close the stalled connection: %v", err)
	}
	if n != 0 {
		t.Errorf("the server sent %d bytes on a stalled connection, want none", n)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the server closed after %v, want about 1s", d)
	}
}

// The test stops the server, so that nothing accepts, and dials 256
// deliveries at once. A listen backlog below 256 makes a connect fail with
// EAGAIN, or wait, before the 256th.
func TestServeListensWithTheBacklogOfTheCap(t *testing.T) {
	s := serve(t, ``)
	if err := syscall.Kill(s.pid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	defer syscall.Kill(s.pid, syscall.SIGCONT)
	for i := 0; i < 256; i++ {
		c, err := (&net.Dialer{Timeout: 2 * time.Second}).Dial("unixpacket", s.socket)
		if err != nil {
			t.Fatalf("connect %d of 256 failed: %v", i+1, err)
		}
		defer c.Close()
	}
}

// The Linker reads the description, and it refuses the member first_line.
func TestServeDescriptionHasNoFirstLine(t *testing.T) {
	s := serve(t, ``)
	_, _, body := s.do(t, "GET", "/", "")
	if _, ok := decode(t, body)["first_line"]; ok {
		t.Errorf("first_line in %s", body)
	}
}

// A read of a negative size is a read to the end of the connection, past the
// bound of a body.
func TestServeRefusesAChunkOfANegativeSize(t *testing.T) {
	s := serve(t, ``)
	d := deliver(t, s, record{}).switched()
	c := d.client
	io.WriteString(c, "POST /Who HTTP/1.1\r\nHost: sealab\r\nTransfer-Encoding: chunked\r\n\r\n-1\r\n{}")
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatalf("no answer while the connection is open: %v", err)
	}
	defer resp.Body.Close()
	if b, _ := io.ReadAll(resp.Body); resp.StatusCode != 400 || decode(t, string(b))["code"] != "invalid_argument" {
		t.Errorf("%d %s", resp.StatusCode, b)
	}
}
