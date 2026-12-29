package cli

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/connectclient"
)

// typedDescription describes a service with an endpoint in another format and
// one in the convention, which takes pairs.
const typedDescription = `{"service":"demo.Typed","description":"Takes bodies.","endpoints":[
 {"name":"Raw","description":"Carries bytes."},
 {"name":"Say","description":"Says.","inputSchema":{"type":"object","properties":{"text":{"type":"string"}}},"outputSchema":{"type":"object"},"examples":[]}]}`

// "service call" says that its body is JSON when it is one JSON value, and
// says nothing of any other body. It does not look at a stream.
func TestAPICallSaysThatItsBodyIsJSON(t *testing.T) {
	var mu sync.Mutex
	var types []string
	var body string
	sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.Method == http.MethodGet {
			io.WriteString(w, typedDescription)
			return
		}
		b, _ := io.ReadAll(q.Body)
		mu.Lock()
		types, body = q.Header.Values("Content-Type"), string(b)
		mu.Unlock()
		io.WriteString(w, `{}`)
	}))
	dir := t.TempDir()
	file := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// redirected is standard input that is a file, of which the caller has
	// read skip bytes.
	redirected := func(name, text string, skip int64) io.Reader {
		f, err := os.Open(file(name, text))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		if _, err := f.Seek(skip, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		return f
	}
	const json = "application/json"
	raw := "demo.Typed/Raw"
	for _, c := range []struct {
		name       string
		args       []string
		stdin      io.Reader
		body, want string
	}{
		{"an object", []string{raw, `{"a":1}`}, nil, `{"a":1}`, json},
		{"a brace that is no JSON", []string{raw, `{a}`}, nil, `{a}`, ""},
		{"pairs", []string{"demo.Typed/Say", "text=hi"}, nil, `{"text":"hi"}`, json},
		{"no body", []string{raw}, nil, "", ""},
		{"a file of an array", []string{raw, "@" + file("array", " [1,{\"a\":\"b\"}]\n")}, nil, " [1,{\"a\":\"b\"}]\n", json},
		{"a file of a number", []string{raw, "@" + file("number", "1e400")}, nil, "1e400", json},
		{"a file with a name twice", []string{raw, "@" + file("twice", `{"a":1,"a":2}`)}, nil, `{"a":1,"a":2}`, json},
		{"a file with a lone surrogate", []string{raw, "@" + file("surrogate", `{"a":"\ud83d"}`)}, nil, `{"a":"\ud83d"}`, json},
		{"a file of bytes", []string{raw, "@" + file("bytes", "\x00\x01\x02")}, nil, "\x00\x01\x02", ""},
		{"a file of two values", []string{raw, "@" + file("lines", "{}\n{}\n")}, nil, "{}\n{}\n", ""},
		{"a file cut short", []string{raw, "@" + file("cut", `{"a":1`)}, nil, `{"a":1`, ""},
		{"a file with a comma after", []string{raw, "@" + file("comma", `{},`)}, nil, `{},`, ""},
		{"an empty file", []string{raw, "@" + file("empty", "")}, nil, "", ""},
		{"a stream", []string{raw, "-"}, strings.NewReader(`{"a":1}`), `{"a":1}`, ""},
		{"a redirected file", []string{raw, "-"}, redirected("object", `skip{"a":1}`, 4), `{"a":1}`, json},
		{"a redirected file of bytes", []string{raw, "-"}, redirected("abc", "abc", 0), "abc", ""},
	} {
		stdin := c.stdin
		if stdin == nil {
			stdin = strings.NewReader("")
		}
		var out, errb bytes.Buffer
		if code := Run(append([]string{"service", "call"}, c.args...), stdin, &out, &errb, at(sock)); code != 0 {
			t.Errorf("%s: exit %d, stderr %q", c.name, code, errb.String())
			continue
		}
		mu.Lock()
		if got := strings.Join(types, ","); got != c.want || body != c.body {
			t.Errorf("%s: the service saw type %q and body %q, want %q and %q", c.name, got, body, c.want, c.body)
		}
		mu.Unlock()
	}
}

// "task output" sends its body through the same function, and so says that it
// is JSON.
func TestTaskOutputSaysThatItsBodyIsJSON(t *testing.T) {
	var mu sync.Mutex
	var types []string
	h := newTaskHost(t)
	id := h.task(t, "daftpunk")
	h.runner.print(id, "kept\n")
	connect := connectclient.New(h.root, "")
	t.Cleanup(connect.Close)
	linker := connectclient.Forward(connect)
	sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if strings.HasSuffix(q.URL.Path, "/Output") {
			mu.Lock()
			types = append(types, q.Header.Get("Content-Type"))
			mu.Unlock()
		}
		linker.ServeHTTP(w, q)
	}))
	if code, out, errb := runAt(sock, "task", "output", id); code != 0 || out != "kept\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
	mu.Lock()
	defer mu.Unlock()
	// One call reads standard output, and one reads standard error.
	if strings.Join(types, ",") != "application/json,application/json" {
		t.Errorf("Output got the content types %q", types)
	}
}
