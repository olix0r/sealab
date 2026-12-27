// Package sealab holds the tests of the files of the image sealab. It has no code.
package sealab

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type seen struct{ method, path, ctype, body string }

// pythonLimit bounds each run of python3 in these tests.
const pythonLimit = 60 * time.Second

// runPython runs program in the python interpreter py with env, and returns
// its combined output. A module that hangs fails its test, and holds no suite.
// The WaitDelay bounds the wait for the pipes after the kill.
func runPython(py, program string, env []string, limit time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, py, "-S", "-B", "-c", program)
	cmd.Env = env
	cmd.WaitDelay = time.Second
	return cmd.CombinedOutput()
}

func TestPythonThatLoopsFailsWithinItsLimit(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is missing")
	}
	start := time.Now()
	_, err = runPython(py, "while True: pass", nil, time.Second)
	if err == nil {
		t.Fatal("a program that loops returned no error")
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("the run took %v, want at most 10s", d)
	}
}

// run serves h on a unix socket and runs program in python3 with the module on
// the path and socket in SEALAB_SOCKET. The program prints one JSON value.
func run(t *testing.T, h http.HandlerFunc, socket string, program string) map[string]any {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is missing")
	}
	dir, err := os.MkdirTemp("", "sl")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if socket == "" {
		socket = filepath.Join(dir, "s.sock")
		l, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{Handler: h}
		go srv.Serve(l)
		defer srv.Close()
	}
	here, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	out, err := runPython(py, program, []string{"PYTHONPATH=" + here, "SEALAB_SOCKET=" + socket}, pythonLimit)
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return got
}

const tryCall = `
import json, sealab
try:
    r = sealab.%s
    print(json.dumps({"ok": r}))
except sealab.Error as e:
    print(json.dumps({"code": e.code, "message": e.message, "status": e.status, "str": str(e)}))
`

func answer(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		io.WriteString(w, body)
	}
}

func TestCallSucceeds(t *testing.T) {
	var s seen
	got := run(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s = seen{r.Method, r.URL.Path, r.Header.Get("Content-Type"), string(b)}
		io.WriteString(w, `{"a":[1,2]}`)
	}, "", fmt.Sprintf(tryCall, `call("sealab.task", "List", {"realm": "h"})`))
	if want := (seen{"POST", "/sealab.task/List", "application/json", `{"realm": "h"}`}); s != want {
		t.Errorf("request %+v, want %+v", s, want)
	}
	if want := map[string]any{"ok": map[string]any{"a": []any{1.0, 2.0}}}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
}

// A part of a path below a server can hold a hyphen, and the module calls it as
// it is written.
func TestCallOfAPartWithAHyphenBelowAServer(t *testing.T) {
	var s seen
	run(t, func(w http.ResponseWriter, r *http.Request) {
		s = seen{method: r.Method, path: r.URL.Path}
		io.WriteString(w, `{}`)
	}, "", fmt.Sprintf(tryCall, `call("/peers/apple/apple-press", "Press", {})`))
	if want := (seen{method: "POST", path: "/peers/apple/apple-press/Press"}); s != want {
		t.Errorf("request %+v, want %+v", s, want)
	}
}

func TestErrorsInSealabsForm(t *testing.T) {
	got := run(t, answer(409, `{"code":"already_exists","message":"m"}`), "", fmt.Sprintf(tryCall, `call("a", "B", {})`))
	if got["code"] != "already_exists" || got["message"] != "m" || got["status"] != 409.0 || got["str"] != "already_exists: m" {
		t.Errorf("got %v", got)
	}
	got = run(t, answer(500, `{"code":"unknown","message":"m"}`), "", fmt.Sprintf(tryCall, `call("a", "B", {})`))
	if got["code"] != "unknown" || got["message"] != "m" || got["status"] != 500.0 {
		t.Errorf("unknown: %v", got)
	}
	got = run(t, answer(418, `{"code":"teapot","message":"m"}`), "", fmt.Sprintf(tryCall, `call("a", "B", {})`))
	if got["code"] != "internal" || got["message"] != `m (code "teapot")` || got["status"] != 418.0 {
		t.Errorf("unknown code: %v", got)
	}
	got = run(t, answer(418, `{"code":"te\"a","message":"m"}`), "", fmt.Sprintf(tryCall, `call("a", "B", {})`))
	if got["code"] != "internal" || got["message"] != `m (code "te\"a")` || got["status"] != 418.0 {
		t.Errorf("unknown code with a quote: %v", got)
	}
}

func TestErrorInAServicesOwnForm(t *testing.T) {
	const body = `{"type":"error","error":{"type":"invalid_request_error","message":"bad"}}`
	got := run(t, answer(400, body), "", fmt.Sprintf(tryCall, `call("anthropic", "v1/messages", {})`))
	if got["code"] != "internal" || got["message"] != body || got["status"] != 400.0 {
		t.Errorf("got %v", got)
	}
}

func TestNameThatTheRealmLacks(t *testing.T) {
	got := run(t, answer(404, `{"code":"not_found","message":"not found"}`), "", fmt.Sprintf(tryCall, `call("nope", "X", {})`))
	if got["code"] != "not_found" || got["message"] != "not found" || got["status"] != 404.0 {
		t.Errorf("got %v", got)
	}
}

func TestAnswerThatIsNotJSON(t *testing.T) {
	got := run(t, answer(200, `not json`), "", fmt.Sprintf(tryCall, `call("a", "B", {})`))
	if got["code"] != "internal" || got["status"] != 200.0 {
		t.Errorf("got %v", got)
	}
}

func TestNoSocket(t *testing.T) {
	got := run(t, nil, "/nonexistent/s.sock", fmt.Sprintf(tryCall, `call("a", "B", {})`))
	msg, _ := got["message"].(string)
	if got["code"] != "unavailable" || got["status"] != nil || !strings.HasPrefix(msg, "cannot reach the socket /nonexistent") {
		t.Errorf("got %v", got)
	}
}

// The service takes the call and the connection breaks in the answer: the call
// may have acted, so it is not unavailable.
func TestAnswerThatBreaks(t *testing.T) {
	got := run(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		c, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\nab")
		c.Close()
	}, "", fmt.Sprintf(tryCall, `call("a", "B", {})`))
	msg, _ := got["message"].(string)
	if got["code"] != "internal" || got["status"] != nil || !strings.HasPrefix(msg, "the call of /a/B broke: IncompleteRead") {
		t.Errorf("got %v", got)
	}
}

func TestNames(t *testing.T) {
	var s seen
	got := run(t, func(w http.ResponseWriter, r *http.Request) {
		s = seen{method: r.Method, path: r.URL.Path}
		io.WriteString(w, `{"about":"x","realm":"r","services":[],"images":[],"volumes":[]}`)
	}, "", fmt.Sprintf(tryCall, `names()`))
	if s.method != "GET" || s.path != "/" {
		t.Errorf("request %+v", s)
	}
	ok, _ := got["ok"].(map[string]any)
	if ok["realm"] != "r" || len(ok) != 5 {
		t.Errorf("got %v", got)
	}
}

func TestSocketChoice(t *testing.T) {
	prog := `
import json, os, sealab
sealab._TASK_SOCKET = "/task.sock"
a = sealab._socket()
os.environ["SEALAB_SOCKET"] = ""
b = sealab._socket()
print(json.dumps({"a": a, "b": b}))
`
	got := run(t, nil, "/env.sock", prog)
	if got["a"] != "/env.sock" || got["b"] != "/task.sock" {
		t.Errorf("got %v", got)
	}
}
