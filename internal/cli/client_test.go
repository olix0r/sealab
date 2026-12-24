package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/linker"
)

// The stand-in realm below answers the JSON that the realm contract defines.
// It holds two invented services, so that no test depends on a real one.

const answerRoot = `{
 "about": "This realm answers HTTP on a unix socket. GET / lists services.",
 "services": [
  {"service":"demo.Echo","description":"Echoes what it is given.",
   "endpoints":[
    {"name":"Say","description":"Says the text back. Fails when the text is empty.",
     "inputSchema":{"type":"object","properties":{
       "text":{"type":"string","description":"The text to say."},
       "times":{"type":"integer","description":"How many times."},
       "ratio":{"type":"number","description":"A ratio."},
       "loud":{"type":"boolean","description":"Whether to shout."},
       "words":{"type":"array","items":{"type":"string"},"description":"Words to add."},
       "env":{"type":"object","additionalProperties":{"type":"string"},"description":"Variables."},
       "nested":{"type":"object","properties":{"a":{"type":"integer"}},"description":"A nested object."},
       "pairs":{"type":"array","items":{"type":"object"},"description":"Objects in a list."}
      },"required":["text"]},
     "outputSchema":{"type":"object","properties":{"said":{"type":"string"}}},
     "examples":[
      {"input":{"text":"hi","times":2,"words":["a","b c"]},"output":{"said":"hi hi"}},
      {"input":{"nested":{"a":1},"text":"hi"},"output":{}}
     ]},
    {"name":"Ping","description":"Answers with an empty object.",
     "inputSchema":{"type":"object"},
     "outputSchema":{"type":"object"},"examples":[]},
    {"name":"Pretty","description":"Answers with indented JSON.",
     "inputSchema":{"type":"object"},
     "outputSchema":{"type":"object"},"examples":[]}
   ]},
  {"service":"demo.Gone","error":{"code":"unavailable","message":"cannot reach demo.Gone"}}
 ]
}`

type seen struct{ method, path, body string }

type realm struct {
	sock string
	reqs []seen
}

func (r *realm) paths() []string {
	var p []string
	for _, s := range r.reqs {
		p = append(p, s.method+" "+s.path)
	}
	return p
}

func fakeRealm(t *testing.T) *realm {
	t.Helper()
	r := &realm{}
	h := http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		b, _ := io.ReadAll(q.Body)
		r.reqs = append(r.reqs, seen{q.Method, q.URL.Path, string(b)})
		switch q.URL.Path {
		case "/":
			io.WriteString(w, answerRoot)
		case "/demo.Echo":
			// The description of one service is its entry in the root answer.
			io.WriteString(w, echoDescription())
		case "/demo.Echo/Say":
			io.WriteString(w, `{"said":"hi hi"}`+"\n")
		case "/demo.Echo/Ping":
			io.WriteString(w, "{}\n")
		case "/demo.Echo/Pretty":
			io.WriteString(w, "{\n  \"said\": \"hi\",\n  \"n\": [1, 2]\n}\n")
		default:
			w.WriteHeader(404)
			io.WriteString(w, `{"code":"not_found","message":"not found"}`+"\n")
		}
	})
	r.sock = unixListen(t, h)
	return r
}

func unixListen(t *testing.T, h http.Handler) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "r.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := linker.NewServer(todays(h), slog.New(slog.DiscardHandler))
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return sock
}

// todays is h as today's Linker: it answers GET of a path of the system with
// not_found, so that a stand-in sees the calls alone.
func todays(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && (strings.HasPrefix(r.URL.Path, "/sys/") || strings.HasPrefix(r.URL.Path, "/telemetry/")) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"code":"not_found","message":"not found"}`)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func echoDescription() string {
	s := answerRoot
	i := strings.Index(s, `{"service":"demo.Echo"`)
	j := strings.Index(s, `  {"service":"demo.Gone"`)
	d := strings.TrimSpace(s[i:j])
	return strings.TrimSuffix(d, ",")
}

func noEnv(string) (string, bool) { return "", false }

func lookup(env map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := env[k]; return v, ok }
}

func run(args ...string) (code int, out, errb string) {
	return runIn("", args...)
}

// runAt runs the command line at the socket sock.
func runAt(sock string, args ...string) (code int, out, errb string) {
	return runInAt(sock, "", args...)
}

func runInAt(sock, stdin string, args ...string) (code int, out, errb string) {
	var o, e bytes.Buffer
	code = Run(args, strings.NewReader(stdin), &o, &e, at(sock))
	return code, o.String(), e.String()
}

func runIn(stdin string, args ...string) (code int, out, errb string) {
	var o, e bytes.Buffer
	code = Run(args, strings.NewReader(stdin), &o, &e, noEnv)
	return code, o.String(), e.String()
}

// service list prints a table: each service with its protocol and its
// endpoints, and a service that does not answer marked so.
func TestServiceListIsATable(t *testing.T) {
	r := fakeRealm(t)
	code, out, errb := runAt(r.sock, "service", "list")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb)
	}
	want := "SERVICE    PROTOCOL                                 ENDPOINTS\n" +
		"demo.Echo  -                                        Say, Ping, Pretty\n" +
		"demo.Gone  does not answer: cannot reach demo.Gone  -\n"
	if out != want {
		t.Errorf("list:\n%s\nwant:\n%s", out, want)
	}
}

func TestAPIListJSONIsRaw(t *testing.T) {
	r := fakeRealm(t)
	code, out, _ := runAt(r.sock, "service", "list", "--json")
	if code != 0 || strings.TrimSpace(out) != answerRoot {
		t.Errorf("exit %d, out %q", code, out)
	}
}

func TestAPIDescribeService(t *testing.T) {
	r := fakeRealm(t)
	code, out, errb := runAt(r.sock, "service", "describe", "demo.Echo")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb)
	}
	want := "demo.Echo\n\nEchoes what it is given.\n\n" +
		"  Say     Says the text back.\n" +
		"  Ping    Answers with an empty object.\n" +
		"  Pretty  Answers with indented JSON.\n\n" +
		"For one endpoint: sealab service describe demo.Echo/ENDPOINT\n"
	if out != want {
		t.Errorf("describe output:\n%s\nwant:\n%s", out, want)
	}
	if got := r.paths(); len(got) != 1 || got[0] != "GET /demo.Echo" {
		t.Errorf("requests %v", got)
	}
}

func TestAPIDescribeEndpoint(t *testing.T) {
	r := fakeRealm(t)
	code, out, errb := runAt(r.sock, "service", "describe", "demo.Echo/Ping")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb)
	}
	if !strings.Contains(out, "Answers with an empty object.") || strings.Contains(out, "demo.Echo/Say") || strings.Contains(out, "Echoes what it is given.") {
		t.Errorf("output:\n%s", out)
	}
}

func TestAPIDescribeJSON(t *testing.T) {
	r := fakeRealm(t)
	_, out, _ := runAt(r.sock, "service", "describe", "--json", "demo.Echo")
	if strings.TrimSpace(out) != echoDescription() {
		t.Errorf("service: %q", out)
	}
	_, out, _ = runAt(r.sock, "service", "describe", "--json", "demo.Echo/Ping")
	if !strings.HasPrefix(strings.TrimSpace(out), `{"name":"Ping"`) || strings.Contains(out, "Say") {
		t.Errorf("endpoint: %q", out)
	}
}

func TestAPIDescribeUnknownEndpointListsEndpoints(t *testing.T) {
	r := fakeRealm(t)
	code, out, errb := runAt(r.sock, "service", "describe", "demo.Echo/Shout")
	if code != 1 || out != "" {
		t.Errorf("exit %d, stdout %q", code, out)
	}
	t.Logf("stderr:\n%s", errb)
	for _, want := range []string{"no endpoint Shout", "Say, Ping, Pretty"} {
		if !strings.Contains(errb, want) {
			t.Errorf("stderr lacks %q: %s", want, errb)
		}
	}
}

func bodyOf(t *testing.T, r *realm) string {
	t.Helper()
	if len(r.reqs) != 2 || r.reqs[0].method != "GET" || r.reqs[0].path != "/demo.Echo" ||
		r.reqs[1].method != "POST" || r.reqs[1].path != "/demo.Echo/Say" {
		t.Fatalf("requests %v", r.paths())
	}
	return r.reqs[1].body
}

func TestAPICallTypesPairsBySchema(t *testing.T) {
	r := fakeRealm(t)
	code, out, errb := runAt(r.sock, "service", "call", "demo.Echo/Say",
		"text=a=b", "times=3", "ratio=0.5", "loud=true",
		"words=-x", "words=y z", "env.HOME=/root", "env.K=v=w")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb)
	}
	want := `{"env":{"HOME":"/root","K":"v=w"},"loud":true,"ratio":0.5,"text":"a=b","times":3,"words":["-x","y z"]}`
	if got := bodyOf(t, r); got != want {
		t.Errorf("body %s, want %s", got, want)
	}
	if out != `{"said":"hi hi"}`+"\n" {
		t.Errorf("stdout %q", out)
	}
}

func TestAPICallNoPairsSendsEmptyObject(t *testing.T) {
	r := fakeRealm(t)
	code, _, errb := runAt(r.sock, "service", "call", "demo.Echo/Ping")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb)
	}
	if n := len(r.reqs); n != 2 || r.reqs[1].body != "{}" {
		t.Errorf("requests %+v", r.reqs)
	}
}

func TestAPICallFlagsMayFollowArguments(t *testing.T) {
	r := fakeRealm(t)
	code, _, errb := runAt(r.sock, "service", "call", "demo.Echo/Say", "text=x", "--json")
	if code != 0 || bodyOf(t, r) != `{"text":"x"}` {
		t.Errorf("exit %d: %s", code, errb)
	}
}

func TestAPICallUnknownKeyTeaches(t *testing.T) {
	r := fakeRealm(t)
	code, out, errb := runAt(r.sock, "service", "call", "demo.Echo/Say", "txt=hi")
	t.Logf("stderr:\n%s", errb)
	if code != 2 || out != "" || strings.Count(errb, "\n") != 4 {
		t.Errorf("exit %d, stdout %q", code, out)
	}
	for _, want := range []string{`"txt"`, "text (required)", "times", "words", "\nUsage:\n  sealab service call [options] SERVICE/ENDPOINT [KEY=VALUE]... | BODY\n"} {
		if !strings.Contains(errb, want) {
			t.Errorf("stderr lacks %q", want)
		}
	}
	if strings.Contains(errb, "The text to say.") {
		t.Errorf("stderr prints the schema's prose: %q", errb)
	}
	for _, s := range r.reqs {
		if s.method == "POST" {
			t.Errorf("a call went out: %+v", s)
		}
	}
}

func TestAPICallMissingRequiredTeaches(t *testing.T) {
	r := fakeRealm(t)
	code, _, errb := runAt(r.sock, "service", "call", "demo.Echo/Say", "times=1")
	t.Logf("stderr:\n%s", errb)
	// It names the member, and prints no schema.
	want := "sealab: invalid_argument: demo.Echo/Say needs the member text\n\nUsage:\n  sealab service call [options] SERVICE/ENDPOINT [KEY=VALUE]... | BODY\n"
	if code != 2 || errb != want {
		t.Errorf("exit %d, stderr %q, want %q", code, errb, want)
	}
	if len(r.reqs) != 1 {
		t.Errorf("requests %v", r.paths())
	}
}

func TestAPICallBadValueNamesMemberAndType(t *testing.T) {
	r := fakeRealm(t)
	for _, c := range []struct{ pair, member, typ string }{
		{"times=many", "times", "integer"},
		{"ratio=x", "ratio", "number"},
		{"loud=yes", "loud", "boolean"},
	} {
		code, _, errb := runAt(r.sock, "service", "call", "demo.Echo/Say", "text=a", c.pair)
		t.Logf("stderr:\n%s", errb)
		if code != 2 || !strings.Contains(errb, c.member) || !strings.Contains(errb, c.typ) {
			t.Errorf("%s: exit %d, stderr %q", c.pair, code, errb)
		}
	}
}

const callUsage = "  sealab service call [options] SERVICE/ENDPOINT [KEY=VALUE]... | BODY\n"

func TestAPICallComplexMemberPointsToBody(t *testing.T) {
	r := fakeRealm(t)
	for _, pair := range []string{"nested=1", "nested.a=1", "pairs=x"} {
		code, _, errb := runAt(r.sock, "service", "call", "demo.Echo/Say", "text=a", pair)
		t.Logf("stderr:\n%s", errb)
		if code != 2 || !strings.Contains(errb, "the whole body as one argument '{...}'") || !strings.HasSuffix(errb, "\n\nUsage:\n"+callUsage) || strings.Count(errb, "\n") != 4 {
			t.Errorf("%s: exit %d, stderr %q", pair, code, errb)
		}
	}
}

func TestAPICallShapeErrors(t *testing.T) {
	r := fakeRealm(t)
	for name, args := range map[string][]string{
		"no equals":       {"text"},
		"scalar twice":    {"text=a", "text=b"},
		"object by plain": {"text=a", "env=x"},
		"dotted scalar":   {"text.a=b"},
	} {
		code, _, errb := runAt(r.sock, append([]string{"service", "call", "demo.Echo/Say"}, args...)...)
		if code != 2 || errb == "" {
			t.Errorf("%s: exit %d, stderr %q", name, code, errb)
		}
	}
}

// onlyCall checks that the description went out, and then one call with this
// body as given. The command reads the description to learn whether the
// endpoint has schemas, and does not change a body.
func onlyCall(t *testing.T, r *realm, body string) {
	t.Helper()
	if len(r.reqs) != 2 || r.reqs[0] != (seen{"GET", "/demo.Echo", ""}) || r.reqs[1] != (seen{"POST", "/demo.Echo/Say", body}) {
		t.Errorf("requests %+v, want the description and one call with body %q", r.reqs, body)
	}
}

func TestAPICallBodyArgumentIsSentAsGiven(t *testing.T) {
	r := fakeRealm(t)
	code, out, errb := runAt(r.sock, "service", "call", "demo.Echo/Say", `{"anything": [1]}`)
	if code != 0 || out != `{"said":"hi hi"}`+"\n" {
		t.Fatalf("exit %d, out %q, err %q", code, out, errb)
	}
	onlyCall(t, r, `{"anything": [1]}`)
}

func TestAPICallBodyArgumentMayContainEquals(t *testing.T) {
	r := fakeRealm(t)
	code, _, errb := runAt(r.sock, "service", "call", "demo.Echo/Say", `{"text":"a=b"}`)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb)
	}
	onlyCall(t, r, `{"text":"a=b"}`)
}

func TestAPICallBodyFromFile(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "body.json")
	equals := filepath.Join(dir, "a=b.json")
	for _, f := range []string{plain, equals} {
		if err := os.WriteFile(f, []byte(`{"text":"file"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{plain, equals} {
		r := fakeRealm(t)
		code, _, errb := runAt(r.sock, "service", "call", "demo.Echo/Say", "@"+f)
		if code != 0 {
			t.Fatalf("%s: exit %d: %s", f, code, errb)
		}
		onlyCall(t, r, `{"text":"file"}`+"\n")
	}
}

func TestAPICallBodyFromStdin(t *testing.T) {
	r := fakeRealm(t)
	code, _, errb := runInAt(r.sock, `{"text":"in"}`, "service", "call", "demo.Echo/Say", "-")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb)
	}
	onlyCall(t, r, `{"text":"in"}`)
}

// A pair is a pair whatever its value starts with.
func TestAPICallPairValueMayLookLikeABody(t *testing.T) {
	r := fakeRealm(t)
	code, _, errb := runAt(r.sock, "service", "call", "demo.Echo/Say",
		`text={"a":1}`, "words=@file", "words=-", "words={x}")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb)
	}
	want := `{"text":"{\"a\":1}","words":["@file","-","{x}"]}`
	if got := bodyOf(t, r); got != want {
		t.Errorf("body %s, want %s", got, want)
	}
}

func TestAPICallRefusesToMixInputs(t *testing.T) {
	for name, args := range map[string][]string{
		"body then pair": {"demo.Echo/Say", `{"text":"a"}`, "times=1"},
		"pair then body": {"demo.Echo/Say", "times=1", `{"text":"a"}`},
		"file and pair":  {"demo.Echo/Say", "@x.json", "times=1"},
		"stdin and pair": {"demo.Echo/Say", "-", "times=1"},
		"two bodies":     {"demo.Echo/Say", `{"text":"a"}`, `{"text":"b"}`},
	} {
		r := fakeRealm(t)
		code, out, errb := runAt(r.sock, append([]string{"service", "call"}, args...)...)
		if code != 2 || out != "" || !strings.Contains(errb, "stands alone; give the body or only KEY=VALUE pairs") || len(r.reqs) != 0 {
			t.Errorf("%s: exit %d, stdout %q, stderr %q, requests %v", name, code, out, errb, r.paths())
		}
	}
}

func TestAPICallBodyFileErrors(t *testing.T) {
	r := fakeRealm(t)
	missing := filepath.Join(t.TempDir(), "nope.json")
	code, _, errb := runAt(r.sock, "service", "call", "demo.Echo/Say", "@"+missing)
	if code != 1 || !strings.Contains(errb, missing) || len(r.reqs) != 0 {
		t.Errorf("missing file: exit %d, stderr %q, requests %v", code, errb, r.paths())
	}
	code, _, errb = runAt(r.sock, "service", "call", "demo.Echo/Say", "@")
	if code != 2 || !strings.Contains(errb, "@FILE") || len(r.reqs) != 0 {
		t.Errorf("empty path: exit %d, stderr %q, requests %v", code, errb, r.paths())
	}
}

// With --json, call prints the answer as it came, and an error as one JSON
// object on standard output, with nothing on standard error.
func TestServiceCallJSON(t *testing.T) {
	r := fakeRealm(t)
	code, out, errb := runAt(r.sock, "service", "call", "--json", "demo.Echo/Pretty")
	if code != 0 || out != "{\n  \"said\": \"hi\",\n  \"n\": [1, 2]\n}\n" || errb != "" {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
	code, out, errb = runAt(r.sock, "service", "call", "--json", "demo.Echo/Shout")
	var e map[string]string
	if code != 1 || errb != "" || json.Unmarshal([]byte(out), &e) != nil || len(e) != 2 || e["code"] != "not_found" || e["message"] == "" || strings.Count(out, "\n") != 1 {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// Standard output that is not a terminal gets one line, whatever the realm sends.
func TestAPICallOutputIsOneLineWhenNotATerminal(t *testing.T) {
	r := fakeRealm(t)
	code, out, errb := runAt(r.sock, "service", "call", "demo.Echo/Pretty", "{}")
	if code != 0 || out != `{"said":"hi","n":[1,2]}`+"\n" {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

func TestAPICallUnknownEndpointListsEndpoints(t *testing.T) {
	r := fakeRealm(t)
	code, _, errb := runAt(r.sock, "service", "call", "demo.Echo/Shout")
	if code != 1 || !strings.Contains(errb, "Say") || !strings.Contains(errb, "Ping") {
		t.Errorf("exit %d, stderr %q", code, errb)
	}
}

func TestErrorAnswer(t *testing.T) {
	r := fakeRealm(t)
	code, out, errb := runAt(r.sock, "service", "describe", "no.Such")
	if code != 1 || out != "" {
		t.Errorf("exit %d, stdout %q", code, out)
	}
	if errb != "sealab: not_found: the host holds no service no.Such; it holds demo.Echo, demo.Gone\n" {
		t.Errorf("stderr %q", errb)
	}
	// The CLI prints the socket's invalid_argument message on one line.
	sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		w.WriteHeader(400)
		io.WriteString(w, `{"code":"invalid_argument","message":"bad body"}`)
	}))
	code, _, errb = runAt(sock, "service", "call", "x.Y/Z", "{}")
	if code != 1 || errb != "sealab: invalid_argument: bad body\n" {
		t.Errorf("exit %d, stderr %q", code, errb)
	}
	sock = unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		w.WriteHeader(500)
		io.WriteString(w, `{"code":"unknown","message":"may exist"}`)
	}))
	code, _, errb = runAt(sock, "service", "call", "x.Y/Z", "{}")
	if code != 1 || errb != "sealab: unknown: may exist\n" {
		t.Errorf("exit %d, stderr %q", code, errb)
	}
	// An unknown code is internal.
	sock = unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		w.WriteHeader(418)
		io.WriteString(w, `{"code":"teapot","message":"short"}`)
	}))
	_, _, errb = runAt(sock, "service", "call", "x.Y/Z", "{}")
	if !strings.HasPrefix(errb, "sealab: internal: ") {
		t.Errorf("stderr %q", errb)
	}
}

// A description that is JSON and does not decode is not "not JSON": the
// message says that it cannot be decoded, and keeps the decoder's reason.
func TestDescribeOfADescriptionThatDoesNotDecode(t *testing.T) {
	sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		switch q.URL.Path {
		case "/":
			io.WriteString(w, answerRoot)
		case "/demo.Bad":
			io.WriteString(w, `{"service":"demo.Bad","endpoints":[{"name":"Go","inputSchema":{"type":"object","required":"x"}}]}`)
		default:
			w.WriteHeader(404)
		}
	}))
	code, out, errb := runAt(sock, "service", "describe", "demo.Bad")
	if code != 1 || out != "" {
		t.Errorf("exit %d, stdout %q", code, out)
	}
	if !strings.Contains(errb, "cannot be decoded") || !strings.Contains(errb, "unmarshal") {
		t.Errorf("stderr %q", errb)
	}
}

func TestConnectFailureNamesSocket(t *testing.T) {
	code, _, errb := runAt("/nonexistent/x.sock", "service", "list")
	if code != 1 || !strings.Contains(errb, "/nonexistent/x.sock") {
		t.Errorf("exit %d, stderr %q", code, errb)
	}
}

func TestPrintAnswerIndentsOnlyOnRequestAndElseCompacts(t *testing.T) {
	var b bytes.Buffer
	printAnswer(&b, []byte(`{"a":[1,2]}`), false)
	if b.String() != `{"a":[1,2]}`+"\n" {
		t.Errorf("compact: %q", b.String())
	}
	b.Reset()
	printAnswer(&b, []byte("{\n \"a\": [1, 2]\n}\n"), false)
	if b.String() != `{"a":[1,2]}`+"\n" {
		t.Errorf("indented answer, one line wanted: %q", b.String())
	}
	b.Reset()
	printAnswer(&b, []byte(`{"a":[1,2]}`), true)
	if !strings.Contains(b.String(), "\n  \"a\": [") {
		t.Errorf("indented: %q", b.String())
	}
	b.Reset()
	printAnswer(&b, []byte("not json"), true)
	if b.String() != "not json\n" {
		t.Errorf("not JSON: %q", b.String())
	}
	if isTerminal(&b) {
		t.Error("a buffer is not a terminal")
	}
}

func TestSocketChoiceOrder(t *testing.T) {
	dir, err := os.MkdirTemp("", "sl")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	inContainer := filepath.Join(dir, "sealab.sock")
	old := containerSocket
	containerSocket = inContainer
	defer func() { containerSocket = old }()

	env := map[string]string{"SEALAB_SOCKET": "/env.sock", "XDG_RUNTIME_DIR": "/xdg"}
	xdg := "/xdg/sealab/linker/linker.sock"

	if got, _ := socketPath(lookup(env)); got != "/env.sock" {
		t.Errorf("env: %q", got)
	}
	delete(env, "SEALAB_SOCKET")
	if got, _ := socketPath(lookup(env)); got != xdg {
		t.Errorf("xdg while the container path is absent: %q", got)
	}
	if err := os.WriteFile(inContainer, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _ := socketPath(lookup(env)); got != inContainer {
		t.Errorf("container path: %q", got)
	}
	if got, _ := socketPath(lookup(map[string]string{"SEALAB_SOCKET": "/env.sock"})); got != "/env.sock" {
		t.Errorf("env over container path: %q", got)
	}
	os.Remove(inContainer)
	if _, err := socketPath(noEnv); err == nil {
		t.Error("no socket available, but no error")
	}
}

// A misuse of a verb of service exits 2 with one line and the usage of the verb.
func TestServiceMisuse(t *testing.T) {
	r := fakeRealm(t)
	const nounUsage = "  sealab service VERB [options] [ARGUMENT]...\n"
	for _, c := range []struct {
		args  []string
		usage string
	}{
		{[]string{"service", "describe"}, "  sealab service describe [options] SERVICE[/ENDPOINT]\n"},
		{[]string{"service", "call"}, callUsage},
		{[]string{"service", "call", "NoSlash"}, callUsage},
		{[]string{"service", "list", "extra"}, "  sealab service list [options]\n"},
		{[]string{"service", "bogus"}, nounUsage},
	} {
		code, out, errb := runAt(r.sock, c.args...)
		if code != 2 || out != "" || !strings.HasPrefix(errb, "sealab: invalid_argument: ") || !strings.HasSuffix(errb, "\n\nUsage:\n"+c.usage) {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", c.args, code, out, errb)
		}
	}
	if len(r.reqs) != 0 {
		t.Errorf("a misuse made the calls %v", r.paths())
	}
}

func TestWrapBreaksOnSpacesAndKeepsWords(t *testing.T) {
	got := wrap("one two three four five\n\nsix  seven\n  indented text that is long enough to wrap", 12)
	want := "one two\nthree four\nfive\n\nsix seven\n  indented\n  text that\n  is long\n  enough to\n  wrap"
	if got != want {
		t.Errorf("wrap:\n%s\nwant:\n%s", got, want)
	}
	if got := wrap("a /run/sealab/sealab.sock b", 5); got != "a\n/run/sealab/sealab.sock\nb" {
		t.Errorf("a long word is cut or moved: %q", got)
	}
	if got := wrap("short", 80); got != "short" {
		t.Errorf("short text: %q", got)
	}
}

const longRoot = `{"about":"This realm answers HTTP on a unix socket at /run/sealab/sealab.sock. A GET of / lists the services that the realm holds, and a GET of a service lists its endpoints.",
 "services":[{"service":"demo.Long","description":"Serves /run/sealab/sealab.sock and calls sealab.runner.Read. A second sentence says more and must not show in the table, because it is long.","endpoints":[
  {"name":"Go","description":"Goes. Then stops.","inputSchema":{"type":"object"},"outputSchema":{"type":"object"},"examples":[]}]}]}`

// service list prints its table and no page of prose before it.
func TestServiceListPrintsNoProseBeforeItsTable(t *testing.T) {
	sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, longRoot) }))
	code, out, errb := runAt(sock, "service", "list")
	if code != 0 || errb != "" {
		t.Fatalf("exit %d, stderr %q", code, errb)
	}
	if !strings.HasPrefix(out, "SERVICE ") || strings.Contains(out, "This realm answers") {
		t.Fatalf("the list does not begin with its table:\n%s", out)
	}
}

func TestDescribeIndexWrapsTheDescription(t *testing.T) {
	d := &description{}
	if err := json.Unmarshal([]byte(`{"service":"demo.Long","description":"`+strings.Repeat("word ", 30)+`end.","endpoints":[{"name":"Go","description":"Goes.","inputSchema":{"type":"object","description":"A schema description that is long long long long long long long long long long long long long long."},"outputSchema":{"type":"object"},"examples":[]}]}`), d); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	renderService(&b, d, "", 40)
	lines := strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
	last := lines[len(lines)-1]
	if last != "For one endpoint: sealab service describe demo.Long/ENDPOINT" {
		t.Errorf("last line %q", last)
	}
	for _, l := range lines[:len(lines)-1] {
		if len(l) > 40 {
			t.Errorf("a line is %d columns: %q", len(l), l)
		}
	}
}

func TestWidthIs80UnlessStdoutIsATerminal(t *testing.T) {
	var b bytes.Buffer
	if got := outputWidth(&b, func(string) (string, bool) { return "120", true }); got != 80 {
		t.Errorf("width %d for a buffer, want 80", got)
	}
}

func TestTheListShowsTheProtocolOfAService(t *testing.T) {
	root := `{"about":"a realm","services":[` +
		`{"service":"main.anthropic","protocol":"anthropic.com/messages/v1","description":"Passes a call.","endpoints":[{"name":"Messages","description":"Calls."}]},` +
		`{"service":"gone.one","protocol":"anthropic.com/messages/v1","error":{"code":"unavailable","message":"down"}},` +
		`{"service":"test.plain","description":"Runs tasks.","endpoints":[{"name":"Run","description":"Runs."},{"name":"List","description":"Lists."}]}]}`
	sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, root) }))
	code, out, errb := runAt(sock, "service", "list")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb)
	}
	for _, want := range []string{
		`(?m)^SERVICE +PROTOCOL +ENDPOINTS$`,
		`(?m)^main\.anthropic +anthropic\.com/messages/v1 +Messages$`,
		`(?m)^gone\.one +does not answer: down +-$`,
		`(?m)^test\.plain +- +Run, List$`,
	} {
		if !regexp.MustCompile(want).MatchString(out) {
			t.Errorf("the list lacks %q:\n%s", want, out)
		}
	}
}

// namesSchema is the schema of a member that takes a list of names or an
// object of names, as the member services of sealab.linker.Realm/Start does.
const namesSchema = `{"name":"Start","description":"Starts.","inputSchema":{"type":"object","properties":{
  "services":{"type":["array","object"],"items":{"type":"string"},"uniqueItems":true,"additionalProperties":{"type":"string"},"description":"The names."}}},
  "outputSchema":{"type":"object"},"examples":[]}`

// A plain pair adds a name to the list; a dotted pair binds a name of the
// object; with both, each plain name binds under itself.
func TestPairsWriteAListOrAnObjectOfNames(t *testing.T) {
	var ep endpoint
	if err := json.Unmarshal([]byte(namesSchema), &ep); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		pairs []string
		want  string
	}{
		{[]string{"services=a.A", "services=b.B"}, `{"services":["a.A","b.B"]}`},
		{[]string{"services.anthropic=team.anthropic"}, `{"services":{"anthropic":"team.anthropic"}}`},
		{[]string{"services.anthropic.cheap=team.anthropic"}, `{"services":{"anthropic.cheap":"team.anthropic"}}`},
		{[]string{"services=a.A", "services.anthropic=team.anthropic"}, `{"services":{"a.A":"a.A","anthropic":"team.anthropic"}}`},
		{[]string{"services.anthropic=team.anthropic", "services=a.A"}, `{"services":{"a.A":"a.A","anthropic":"team.anthropic"}}`},
	} {
		got, err := buildBody("x.Y/Start", &ep, c.pairs)
		if err != nil || string(got) != c.want {
			t.Errorf("%v: %s %v, want %s", c.pairs, got, err, c.want)
		}
	}
	for _, pairs := range [][]string{
		{"services.anthropic=a.A", "services.anthropic=b.B"},
		{"services=a.A", "services.a.A=b.B"},
		{"services.a.A=b.B", "services=a.A"},
		{"services.=a.A"},
	} {
		if got, err := buildBody("x.Y/Start", &ep, pairs); err == nil {
			t.Errorf("%v: %s, want an error", pairs, got)
		}
	}
	if got := ep.InputSchema.Properties["services"].typeName(); got != "array of string or object of strings" {
		t.Errorf("the type is %q", got)
	}
	for input, want := range map[string]string{
		`{"services":["a.A","b.B"]}`:                  "services=a.A services=b.B",
		`{"services":{"anthropic":"team.anthropic"}}`: "services.anthropic=team.anthropic",
	} {
		pairs, ok := examplePairs(ep.InputSchema, json.RawMessage(input))
		if !ok || strings.Join(pairs, " ") != want {
			t.Errorf("the pairs of %s are %v %v, want %s", input, pairs, ok, want)
		}
	}
}

func TestDescribeEndpointPrintsOneEntryForEachMember(t *testing.T) {
	r := fakeRealm(t)
	code, out, errb := runAt(r.sock, "service", "describe", "demo.Echo/Say")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb)
	}
	want := `== demo.Echo/Say

Says the text back. Fails when the text is empty.

Input:
  env       object of strings
            Variables.
  loud      boolean
            Whether to shout.
  nested    object
            A nested object.
  nested.a  integer
  pairs     array
            Objects in a list.
  ratio     number
            A ratio.
  text      string, required
            The text to say.
  times     integer
            How many times.
  words     array of string
            Words to add.

Output:
  said  string

Example 1:
  $ sealab service call demo.Echo/Say text=hi times=2 words=a 'words=b c'
  {
    "said": "hi hi"
  }

Example 2:
  $ sealab service call demo.Echo/Say '{"nested":{"a":1},"text":"hi"}'
  {}

For the schemas whole: sealab service describe --json demo.Echo/Say
`
	if out != want {
		t.Errorf("output:\n%s\nwant:\n%s", out, want)
	}
}

func TestDescribeEndpointWrapsEntriesAndKeepsTheRealmForASystemService(t *testing.T) {
	d := &description{}
	if err := json.Unmarshal([]byte(`{"service":"sealab.task","endpoints":[{"name":"Go","description":"Goes.",
"inputSchema":{"type":"object","properties":{"jobs":{"type":"array","description":"Jobs to run in order, one after the other. The rest is cut.","items":{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"integer","description":"A count of runs."}},"required":["a"]}}}},
"outputSchema":{"type":"object","required":"x"},"examples":[]}]}`), d); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := renderEndpoint(&b, d.Service, d.Endpoints[0], "daftpunk", 40); err != nil {
		t.Fatal(err)
	}
	got := b.String()
	if !strings.Contains(got, "  jobs      array\n            Jobs to run in order, one\n            after the other.\n  jobs[].a  string, required\n  jobs[].b  integer\n            A count of runs.\n") {
		t.Errorf("entries:\n%s", got)
	}
	if !strings.Contains(got, "\nOutput:\n  {\n    \"required\": \"x\",\n    \"type\": \"object\"\n  }\n") {
		t.Errorf("output part:\n%s", got)
	}
	if !strings.HasSuffix(got, "\nFor the schemas whole: sealab service describe --json --realm daftpunk sealab.task/Go\n") {
		t.Errorf("last line:\n%s", got)
	}
}

func renderedEndpoint(t *testing.T, raw string) string {
	t.Helper()
	ep := &endpoint{}
	if err := json.Unmarshal([]byte(raw), ep); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := renderEndpoint(&b, "demo.X", ep, "", 80); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestDescribeEndpointPrintsAnOutputThatIsNoObjectAsJSON(t *testing.T) {
	for name, out := range map[string]string{
		"array":            `{"type":"array","items":{"type":"string"}}`,
		"union":            `{"type":["string","integer"]}`,
		"empty properties": `{"type":"array","items":{"type":"string"},"properties":{}}`,
		"items only":       `{"items":{"type":"string"}}`,
		"null member":      `{"type":"object","properties":{"a":null}}`,
	} {
		got := renderedEndpoint(t, `{"name":"Go","description":"Goes.","inputSchema":{"type":"object"},"outputSchema":`+out+`}`)
		var v any
		_ = json.Unmarshal([]byte(out), &v)
		want := "\nInput:\n  none\n\nOutput:\n" + indent(prettyJSON(v)) + "\n\nFor the schemas whole: sealab service describe --json demo.X/Go\n"
		if !strings.HasSuffix(got, want) {
			t.Errorf("%s:\n%s\nwant the end:\n%s", name, got, want)
		}
	}
}

func TestDescribeEndpointPrintsAnOutputWithNoMembersAsNone(t *testing.T) {
	got := renderedEndpoint(t, `{"name":"Go","description":"Goes.","inputSchema":{"type":"object"},"outputSchema":{}}`)
	want := "\nInput:\n  none\n\nOutput:\n  none\n\nFor the schemas whole:"
	if !strings.Contains(got, want) {
		t.Errorf("output:\n%s", got)
	}
}

func TestRenderEndpointPrintsNoneForAMissingInputSchema(t *testing.T) {
	ep := &endpoint{Name: "Go", Description: "Goes.", OutputSchema: json.RawMessage(`{"type":"object"}`)}
	var b bytes.Buffer
	if err := renderEndpoint(&b, "demo.X", ep, "", 80); err != nil {
		t.Fatal(err)
	}
	want := "\nInput:\n  none\n\nOutput:\n  none\n"
	if !strings.Contains(b.String(), want) {
		t.Errorf("output:\n%s", b.String())
	}
}

func TestDescribeEndpointPrintsAnInputWithANullMemberAsJSON(t *testing.T) {
	got := renderedEndpoint(t, `{"name":"Go","description":"Goes.","inputSchema":{"type":"object","properties":{"a":null}},"outputSchema":{"type":"object"}}`)
	want := "\nInput:\n  {\n    \"properties\": {\n      \"a\": null\n    },\n    \"type\": \"object\"\n  }\n\nOutput:\n  none\n"
	if !strings.Contains(got, want) {
		t.Errorf("output:\n%s", got)
	}
}

func TestDescribeEndpointOrdersDepthAndShowsNoRootDescription(t *testing.T) {
	got := renderedEndpoint(t, `{"name":"Go","description":"Goes.","inputSchema":{"type":"object","description":"Root words.","properties":{
"b":{"type":"object","properties":{"c":{"type":"object","properties":{"d":{"type":"string"}}}}},
"a":{"type":"array","items":{"type":"object","properties":{"x":{"type":"string"}}},"description":"A list."}}},
"outputSchema":{"type":"object"}}`)
	want := "\nInput:\n  a      array\n         A list.\n  a[].x  string\n  b      object\n  b.c    object\n  b.c.d  string\n\nOutput:\n  none\n"
	if !strings.Contains(got, want) || strings.Contains(got, "Root words") {
		t.Errorf("output:\n%s", got)
	}
}

func TestDescribeEndpointPrintsOwnPropertiesBeforeThoseOfItems(t *testing.T) {
	got := renderedEndpoint(t, `{"name":"Go","description":"Goes.","inputSchema":{"type":"object","properties":{
"record":{"type":"array","properties":{"child":{"type":"string"}},"items":{"type":"object","properties":{"child":{"type":"string"}}}}}},
"outputSchema":{"type":"object"}}`)
	own, item := strings.Index(got, "\n  record.child"), strings.Index(got, "\n  record[].child")
	if own < 0 || item < 0 || own > item {
		t.Errorf("record.child at %d, record[].child at %d:\n%s", own, item, got)
	}
}

func TestDescribeEndpointWrapsTheType(t *testing.T) {
	ep := &endpoint{}
	if err := json.Unmarshal([]byte(`{"name":"Go","description":"Goes.","inputSchema":{"type":"object","properties":{"abcdefghijklmnopqrstuv":{"type":["array","object"],"items":{"type":"string"},"additionalProperties":{"type":"string"}}}},"outputSchema":{"type":"object"}}`), ep); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := renderEndpoint(&b, "demo.X", ep, "", 40); err != nil {
		t.Fatal(err)
	}
	want := "\nInput:\n  abcdefghijklmnopqrstuv  array of\n                          string or\n                          object of\n                          strings\n"
	if !strings.Contains(b.String(), want) {
		t.Errorf("output:\n%s", b.String())
	}
}
