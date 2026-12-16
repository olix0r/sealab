package cli

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// rawDescription describes a service with an endpoint in another format and
// one in the convention.
const rawDescription = `{"service":"demo.Raw","description":"Carries bytes.","endpoints":[
 {"name":"Bytes","description":"Echoes the body. It carries plain bytes, in no format of sealab's; use any HTTP client."},
 {"name":"Ping","description":"Answers with an empty object.","inputSchema":{"type":"object"},"outputSchema":{"type":"object"},"examples":[]}]}`

// rawCall is one call that the stand-in of demo.Raw received.
type rawCall struct {
	method, path  string
	length        int64
	chunked       bool
	contentType   string
	size          int64
	sum           [sha256.Size]byte
	transferCoded []string
}

// rawRealm serves demo.Raw. Its endpoint Bytes reads the whole body, then
// answers with answer(w).
type rawRealmT struct {
	sock  string
	mu    sync.Mutex
	calls []rawCall
	paths []string
}

func rawRealm(t *testing.T, answer func(w http.ResponseWriter)) *rawRealmT {
	t.Helper()
	r := &rawRealmT{}
	r.sock = unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		r.mu.Lock()
		r.paths = append(r.paths, q.Method+" "+q.URL.Path)
		r.mu.Unlock()
		switch q.URL.Path {
		case "/":
			io.WriteString(w, `{"about":"A realm.","services":[`+rawDescription+`]}`)
		case "/demo.Raw":
			io.WriteString(w, rawDescription)
		case "/demo.Raw/Bytes":
			h := sha256.New()
			n, _ := io.Copy(h, q.Body)
			c := rawCall{method: q.Method, path: q.URL.Path, length: q.ContentLength, size: n,
				contentType: q.Header.Get("Content-Type"), transferCoded: q.TransferEncoding}
			copy(c.sum[:], h.Sum(nil))
			r.mu.Lock()
			r.calls = append(r.calls, c)
			r.mu.Unlock()
			answer(w)
		default:
			w.WriteHeader(404)
			io.WriteString(w, `{"code":"not_found","message":"not found"}`)
		}
	}))
	return r
}

func (r *rawRealmT) posts() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var p []string
	for _, s := range r.paths {
		if strings.HasPrefix(s, "POST") {
			p = append(p, s)
		}
	}
	return p
}

func TestAPIListAndDescribeRenderAnEndpointWithoutSchemas(t *testing.T) {
	r := rawRealm(t, func(http.ResponseWriter) {})
	code, out, errb := runAt(r.sock, "service", "list")
	if code != 0 || !regexp.MustCompile(`(?m)^demo\.Raw +- +Bytes`).MatchString(out) {
		t.Fatalf("list: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	code, out, errb = runAt(r.sock, "service", "describe", "demo.Raw")
	if code != 0 {
		t.Fatalf("describe service: exit %d, stderr %q", code, errb)
	}
	for _, want := range []string{"  Bytes  Echoes the body.\n", "  Ping   Answers with an empty object.\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("describe of the service lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "no schemas") {
		t.Errorf("describe of the service holds an endpoint whole:\n%s", out)
	}
	code, out, errb = runAt(r.sock, "service", "describe", "demo.Raw/Bytes")
	if code != 0 {
		t.Fatalf("describe: exit %d, stderr %q", code, errb)
	}
	for _, want := range []string{"Echoes the body.", "no format of sealab's", "no schemas", "another format", "sealab service call demo.Raw/Bytes @FILE"} {
		if !strings.Contains(out, want) {
			t.Errorf("describe lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "null") || strings.Contains(out, "Input:") {
		t.Errorf("describe shows schemas that are absent:\n%s", out)
	}
}

// A body for an endpoint without schemas is sent as given: a file with its
// length, standard input in chunks, or no body. Neither the body nor the
// answer has a limit, and the answer is copied as it is.
func TestAPICallOnAnEndpointWithoutSchemasSendsTheBodyAsGiven(t *testing.T) {
	const size = 20 << 20 // above maxAnswer
	big := bytes.Repeat([]byte("0123456789abcdef"), size/16)
	file := filepath.Join(t.TempDir(), "body")
	if err := os.WriteFile(file, big, 0o600); err != nil {
		t.Fatal(err)
	}
	r := rawRealm(t, func(w http.ResponseWriter) { w.Write(big) })
	want := sha256.Sum256(big)

	code, out, errb := runAt(r.sock, "service", "call", "demo.Raw/Bytes", "@"+file)
	if code != 0 || out != string(big) {
		t.Fatalf("@FILE: exit %d, %d bytes out, stderr %q", code, len(out), errb)
	}
	code, out, errb = runInAt(r.sock, string(big), "service", "call", "demo.Raw/Bytes", "-")
	if code != 0 || out != string(big) {
		t.Fatalf("-: exit %d, %d bytes out, stderr %q", code, len(out), errb)
	}
	code, _, errb = runAt(r.sock, "service", "call", "demo.Raw/Bytes")
	if code != 0 {
		t.Fatalf("no body: exit %d, stderr %q", code, errb)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.calls) != 3 {
		t.Fatalf("calls %+v", r.calls)
	}
	if c := r.calls[0]; c.length != size || c.size != size || c.sum != want || c.contentType != "" {
		t.Errorf("@FILE: the service saw length %d, %d bytes, type %q", c.length, c.size, c.contentType)
	}
	if c := r.calls[1]; c.size != size || c.sum != want {
		t.Errorf("-: the service saw %d bytes", c.size)
	}
	if c := r.calls[2]; c.length != 0 || c.size != 0 {
		t.Errorf("no body: the service saw length %d, %d bytes", c.length, c.size)
	}
}

// syncBuffer is a writer that a test reads while a command writes to it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// The answer of an endpoint without schemas reaches standard output as it
// arrives, before the answer has ended.
func TestAPICallCopiesAStreamAsItArrives(t *testing.T) {
	next := make(chan struct{})
	r := rawRealm(t, func(w http.ResponseWriter) {
		io.WriteString(w, "data: 1\n\n")
		w.(http.Flusher).Flush()
		<-next
		io.WriteString(w, "data: 2\n\n")
	})
	var out, errb syncBuffer
	done := make(chan int)
	go func() {
		done <- Run([]string{"service", "call", "demo.Raw/Bytes"}, strings.NewReader(""), &out, &errb, at(r.sock))
	}()
	deadline := time.Now().Add(5 * time.Second)
	for out.String() != "data: 1\n\n" {
		if time.Now().After(deadline) {
			close(next)
			t.Fatalf("stdout %q before the answer ended", out.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(next)
	if code := <-done; code != 0 || out.String() != "data: 1\n\ndata: 2\n\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
}

// The help says that a whole body may be given as '{...}': for an endpoint
// without schemas it is sent as given, with its length.
func TestAPICallOnAnEndpointWithoutSchemasSendsAWholeBodyAsGiven(t *testing.T) {
	r := rawRealm(t, func(w http.ResponseWriter) { io.WriteString(w, "done") })
	body := `{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`
	code, out, errb := runAt(r.sock, "service", "call", "demo.Raw/Bytes", body)
	if code != 0 || out != "done" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.calls) != 1 || r.calls[0].length != int64(len(body)) || r.calls[0].sum != sha256.Sum256([]byte(body)) {
		t.Fatalf("the service saw %+v", r.calls)
	}
}

func TestAPICallOnAnEndpointWithoutSchemasTakesNoPair(t *testing.T) {
	r := rawRealm(t, func(http.ResponseWriter) {})
	for name, args := range map[string][]string{
		"a pair":         {"text=a"},
		"a file, a pair": {"@x", "a=1"},
	} {
		code, out, errb := runAt(r.sock, append([]string{"service", "call", "demo.Raw/Bytes"}, args...)...)
		if code != 2 || out != "" || errb == "" {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", name, code, out, errb)
		}
	}
	if p := r.posts(); len(p) != 0 {
		t.Fatalf("calls went out: %v", p)
	}
}

// An error of the Linker's shape is an error of the command. An answer of the
// format's own that is not 200 goes to standard output as it is, and the
// command fails.
func TestAPICallOnAnEndpointWithoutSchemasReportsAnError(t *testing.T) {
	r := rawRealm(t, func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, `{"code":"unavailable","message":"the service cannot be reached"}`)
	})
	code, out, errb := runAt(r.sock, "service", "call", "demo.Raw/Bytes")
	if code != 1 || out != "" || errb != "sealab: unavailable: the service cannot be reached\n" {
		t.Errorf("a Linker error: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	own := `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`
	r = rawRealm(t, func(w http.ResponseWriter) {
		w.WriteHeader(529)
		io.WriteString(w, own)
	})
	code, out, errb = runAt(r.sock, "service", "call", "demo.Raw/Bytes")
	if code != 1 || out != own || !strings.Contains(errb, "529") {
		t.Errorf("the format's error: exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// The client follows no redirect: a redirect is an error, and the place that
// it names gets no request.
func TestTheClientFollowsNoRedirect(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		mu.Lock()
		paths = append(paths, q.Method+" "+q.URL.Path)
		mu.Unlock()
		switch q.URL.Path {
		case "/demo.Raw":
			io.WriteString(w, rawDescription)
		case "/elsewhere":
			io.WriteString(w, `{"about":"followed","services":[]}`)
		default:
			http.Redirect(w, q, "/elsewhere", http.StatusTemporaryRedirect)
		}
	}))
	for _, args := range [][]string{
		{"service", "list"},
		{"service", "describe", "demo.Other"},
		{"service", "call", "demo.Raw/Ping"},
		{"service", "call", "demo.Raw/Bytes"},
	} {
		code, out, errb := runAt(sock, args...)
		if code != 1 || strings.Contains(out, "followed") || !strings.Contains(errb, "redirect") {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, out, errb)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	for _, p := range paths {
		if p == "GET /elsewhere" || p == "POST /elsewhere" {
			t.Fatalf("the client followed a redirect: %v", paths)
		}
	}
}

// An answer above maxAnswer of an endpoint with schemas is an error, and not
// an answer that is cut short.
func TestAPICallRefusesAnAnswerAboveTheLimit(t *testing.T) {
	big := `{"x":"` + strings.Repeat("a", maxAnswer) + `"}`
	sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path == "/demo.Raw" {
			io.WriteString(w, rawDescription)
			return
		}
		io.WriteString(w, big)
	}))
	code, out, errb := runAt(sock, "service", "call", "demo.Raw/Ping")
	if code != 1 || out != "" || !strings.Contains(errb, fmt.Sprint(maxAnswer>>20)+" MiB") {
		t.Errorf("exit %d, %d bytes out, stderr %q", code, len(out), errb)
	}
}

// An answer that has a code but not the members of an error in the shape of
// docs/realm-contract.md, "Errors", is the format's own, and goes to standard
// output as it is.
func TestAPICallPassesAnErrorOfTheFormatThatHasACode(t *testing.T) {
	own := `{"code":"quota","remaining":0}`
	r := rawRealm(t, func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, own)
	})
	code, out, errb := runAt(r.sock, "service", "call", "demo.Raw/Bytes")
	if code != 1 || out != own || !strings.Contains(errb, "429") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// An answer other than 200 that is not JSON reaches standard output as it
// arrives, before it has ended.
func TestAPICallCopiesAnErrorThatIsNotJSONAsItArrives(t *testing.T) {
	next := make(chan struct{})
	r := rawRealm(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(529)
		io.WriteString(w, "overloaded\n")
		w.(http.Flusher).Flush()
		<-next
		io.WriteString(w, "try later\n")
	})
	var out, errb syncBuffer
	done := make(chan int)
	go func() {
		done <- Run([]string{"service", "call", "demo.Raw/Bytes"}, strings.NewReader(""), &out, &errb, at(r.sock))
	}()
	deadline := time.Now().Add(5 * time.Second)
	for out.String() != "overloaded\n" {
		if time.Now().After(deadline) {
			close(next)
			t.Fatalf("stdout %q before the answer ended", out.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(next)
	if code := <-done; code != 1 || out.String() != "overloaded\ntry later\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
}

// The client asks for no encoding of the answer, and so gets the answer as
// the service writes it.
func TestAPICallAsksForNoEncoding(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		mu.Lock()
		asked = append(asked, q.URL.Path+" "+q.Header.Get("Accept-Encoding"))
		mu.Unlock()
		switch q.URL.Path {
		case "/demo.Raw":
			io.WriteString(w, rawDescription)
		default:
			io.WriteString(w, "answer")
		}
	}))
	if code, out, errb := runAt(sock, "service", "call", "demo.Raw/Bytes"); code != 0 || out != "answer" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, a := range asked {
		if !strings.HasSuffix(a, " ") {
			t.Errorf("the request %s asked for an encoding", a)
		}
	}
}

// A call to the system's own service is refused with --realm, so the line
// that describe prints for an endpoint without schemas names no realm.
func TestDescribeOfAnEndpointWithoutSchemasNamesTheRealmOnlyWhereACallTakesIt(t *testing.T) {
	render := func(svc string) string {
		var b bytes.Buffer
		ep := &endpoint{Name: "Output", Description: "Streams."}
		if err := renderEndpoint(&b, svc, ep, "daftpunk", 80); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	out := render("sealab.task")
	if !strings.Contains(out, "sealab service call sealab.task/Output @FILE") || strings.Contains(out, "--realm") {
		t.Errorf("sealab.task line names the realm:\n%s", out)
	}
	if out := render("demo.Raw"); !strings.Contains(out, "--realm daftpunk") {
		t.Errorf("demo.Raw line lacks the realm:\n%s", out)
	}
}

func TestDescribeIndexKeepsAnEndpointWholeWhenNoFullStopEndsIt(t *testing.T) {
	d := &description{Service: "sealab.task", Endpoints: []*endpoint{
		{Name: "Go", Description: "Goes with no full stop"},
		{Name: "Longer", Description: "Goes on and on and on and on and on. Never seen."},
		{Name: "Bare"},
		{Name: "Mixed", Description: "Use api.v1? Yes! Continue.\tHide this."},
	}}
	render := func(svc, realm string) string {
		d.Service = svc
		var b bytes.Buffer
		if err := renderService(&b, d, realm, 34); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	out := render("demo.Raw", "daftpunk")
	for _, want := range []string{
		"\n  Go      Goes with no full stop\n",
		"\n  Longer  Goes on and on and on\n          and on and on.\n",
		"\n  Bare\n",
		"\n  Mixed   Use api.v1? Yes!\n          Continue.\n",
		"\nFor one endpoint: sealab service describe --realm daftpunk demo.Raw/ENDPOINT\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("index lacks %q:\n%s", want, out)
		}
	}
	if out := render("sealab.task", "daftpunk"); !strings.HasSuffix(out, "For one endpoint: sealab service describe --realm daftpunk sealab.task/ENDPOINT\n") {
		t.Errorf("sealab.task last line:\n%s", out)
	}
}

func TestDescribeIndexOfAServiceWithoutEndpointsKeepsTheLastLine(t *testing.T) {
	var b bytes.Buffer
	d := &description{Service: "demo.Empty", Endpoints: []*endpoint{}}
	if err := renderService(&b, d, "", 80); err != nil {
		t.Fatal(err)
	}
	if want := "For one endpoint: sealab service describe demo.Empty/ENDPOINT\n"; !strings.HasSuffix(b.String(), want) {
		t.Errorf("last line lacks %q:\n%s", want, b.String())
	}
}
