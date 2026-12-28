package sealab

import (
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
)

// The module calls a name on the socket call/NAME.sock beside the realm
// socket, with the path from the endpoint on, so a restart of the Linker does
// not cut a stream there. A GET, a name with no socket, and a name whose
// socket's path is longer than an address holds are on the realm socket.
func TestThePythonClientCallsANameOnItsSocket(t *testing.T) {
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
	var linker *http.Server
	long := strings.Repeat("a", 60) + "/" + strings.Repeat("b", 60)
	listen := func(name, path string) *http.Server {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		// The bind is below the descriptor of the directory, so that the
		// path of the socket can be longer than an address holds.
		at, err := syscall.Open(filepath.Dir(path), syscall.O_DIRECTORY, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { syscall.Close(at) })
		l, err := net.Listen("unix", "/proc/self/fd/"+strconv.Itoa(at)+"/"+filepath.Base(path))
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
			w.(http.Flusher).Flush()
			linker.Close()
			io.WriteString(w, `{"n":2}`+"\n")
		})}
		go srv.Serve(l)
		t.Cleanup(func() { srv.Close() })
		return srv
	}
	sock := filepath.Join(dir, "sealab.sock")
	linker = listen("sealab", sock)
	listen("model/anthropic", filepath.Join(dir, "call", "model", "anthropic.sock"))
	listen("long", filepath.Join(dir, "call", long+".sock"))
	here, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	program := `
import sealab
sealab.call("/model/anthropic", "Count", {})
sealab.call("model/anthropic", "Count/a/b", {})
sealab.call("other", "Count", {})
sealab.call("` + long + `", "Count", {})
sealab.names()
print(*[line["n"] for line in sealab.stream("model/anthropic", "Stream", {})])
`
	out, err := runPython(py, program, []string{"PYTHONPATH=" + here, "SEALAB_SOCKET=" + sock}, pythonLimit)
	if err != nil || strings.TrimSpace(string(out)) != "1 2" {
		t.Errorf("%v: %s", err, out)
	}
	want := []string{
		"model/anthropic POST /Count",
		"model/anthropic POST /Count/a/b",
		"sealab POST /other/Count",
		"sealab POST /" + long + "/Count",
		"sealab GET /",
		"model/anthropic POST /Stream",
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(saw, want) {
		t.Errorf("saw %q, want %q", saw, want)
	}
}
