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
	l := startLinker(t, &linker{handler: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/Stream" {
			io.WriteString(w, "{}")
			return
		}
		ndjson(`{"n":1}`)(w, r)
	}})
	var mu sync.Mutex
	var beside []string
	path := filepath.Join(filepath.Dir(l.socket), "call", "model", "anthropic.sock")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	decoy, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		beside = append(beside, r.Method+" "+r.URL.Path)
	})}
	go srv.Serve(decoy)
	t.Cleanup(func() { srv.Close() })
	here, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	program := `
import sealab
sealab.call("/model/anthropic", "Count", {})
print(*[line["n"] for line in sealab.stream("model/anthropic", "Stream", {})])
`
	out, err := runPython(py, program, []string{"PYTHONPATH=" + here, "SEALAB_SOCKET=" + l.socket}, pythonLimit)
	if err != nil || strings.TrimSpace(string(out)) != "1" {
		t.Errorf("%v: %s", err, out)
	}
	want := []string{"1 /model/anthropic POST /Count", "1 /model/anthropic POST /Stream"}
	mu.Lock()
	defer mu.Unlock()
	if _, saw := l.paths(); !slices.Equal(saw, want) || len(beside) != 0 {
		t.Errorf("saw %q, want %q, and %q beside the socket", saw, want, beside)
	}
}
