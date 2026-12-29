package sealab

import (
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// A task has one socket. The module makes each call on it, also when a socket
// call/NAME.sock is beside it.
func TestThePythonClientCallsEachNameOnTheSocketOfTheTask(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is missing")
	}
	dir, err := os.MkdirTemp("", "sl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	var mu sync.Mutex
	var saw []string
	listen := func(name, path string) {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		l, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			mu.Lock()
			saw = append(saw, name+" "+r.Method+" "+r.URL.Path)
			mu.Unlock()
			if !strings.HasSuffix(r.URL.Path, "/Stream") {
				io.WriteString(w, "{}")
				return
			}
			w.Header().Set("Content-Type", "application/x-ndjson")
			io.WriteString(w, `{"n":1}`+"\n")
		})}
		go srv.Serve(l)
		t.Cleanup(func() { srv.Close() })
	}
	sock := filepath.Join(dir, "sealab.sock")
	listen("sealab", sock)
	listen("name", filepath.Join(dir, "call", "model", "anthropic.sock"))
	here, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	program := `
import sealab
sealab.call("/model/anthropic", "Count", {})
print(*[line["n"] for line in sealab.stream("model/anthropic", "Stream", {})])
`
	out, err := runPython(py, program, []string{"PYTHONPATH=" + here, "SEALAB_SOCKET=" + sock}, pythonLimit)
	if err != nil || strings.TrimSpace(string(out)) != "1" {
		t.Errorf("%v: %s", err, out)
	}
	want := []string{"sealab POST /model/anthropic/Count", "sealab POST /model/anthropic/Stream"}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(saw, want) {
		t.Errorf("saw %q, want %q", saw, want)
	}
}
