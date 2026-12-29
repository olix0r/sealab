package cli

import (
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

	"tangled.org/olix0r.net/sealab/internal/find"
	"tangled.org/olix0r.net/sealab/internal/linker"
)

// namedTask is a stand-in for the directory of a task: the realm socket, which
// a stand-in Linker serves, and below call/ sockets that the command must not
// take.
type namedTask struct {
	dir, sock string
	linker    *http.Server
	mu        sync.Mutex
	saw       []string
}

func (n *namedTask) handler(socket string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.mu.Lock()
		n.saw = append(n.saw, socket+" "+r.Method+" "+r.URL.Path)
		n.mu.Unlock()
		switch r.URL.Path {
		case "/":
			io.WriteString(w, `{"about":"A task.","realm":{},"services":[],"images":[{"name":"base"}]}`)
		case "/model/anthropic":
			io.WriteString(w, `{"service":"/model/anthropic","description":"A model.","endpoints":[{"name":"Messages","description":"Streams."}]}`)
		case "/demo.Echo":
			io.WriteString(w, echoDescription())
		case "/sys/task":
			io.WriteString(w, `{"service":"/sys/task","protocol":"`+find.Task.Protocol+`","endpoints":[]}`)
		case "/Messages", "/model/anthropic/Messages":
			io.WriteString(w, "one\ntwo\n")
		case "/Ping", "/demo.Echo/Ping":
			io.WriteString(w, "{}\n")
		case "/List", "/sys/task/List":
			io.WriteString(w, `{"tasks":[]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"code":"not_found","message":"not found"}`)
		}
	})
}

func (n *namedTask) seen() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.saw)
}

func newNamedTask(t *testing.T) *namedTask {
	t.Helper()
	dir, err := os.MkdirTemp("", "sl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	n := &namedTask{dir: dir, sock: filepath.Join(dir, "sealab.sock")}
	ln, err := net.Listen("unix", n.sock)
	if err != nil {
		t.Fatal(err)
	}
	n.linker = linker.NewServer(n.handler("sealab"), slog.New(slog.DiscardHandler))
	go n.linker.Serve(ln)
	t.Cleanup(func() { n.linker.Close() })
	return n
}

// name makes a socket call/NAME.sock.
func (n *namedTask) name(t *testing.T, name string) {
	t.Helper()
	path := filepath.Join(n.dir, "call", name+".sock")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := linker.NewServer(n.handler(name), slog.New(slog.DiscardHandler))
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
}

// A task has one socket. Each way in which the command calls an endpoint takes
// it, also when a socket call/NAME.sock is beside it: a streamed call, a call
// of an endpoint with schemas, a verb of a service of the system, and Run,
// which has a client of its own.
func TestEachCallOfAnEndpointTakesTheSocketOfTheTask(t *testing.T) {
	for _, c := range []struct {
		name, want string
		args       []string
	}{
		{"model/anthropic", "sealab POST /model/anthropic/Messages", []string{"service", "call", "/model/anthropic/Messages", "{}"}},
		{"demo.Echo", "sealab POST /demo.Echo/Ping", []string{"service", "call", "demo.Echo/Ping"}},
		{"sys/task", "sealab POST /sys/task/List", []string{"task", "list"}},
		{"sys/task", "sealab POST /sys/task/Run", []string{"task", "run", "base"}},
	} {
		n := newNamedTask(t)
		n.name(t, c.name)
		_, _, errb := runAt(n.sock, c.args...)
		got := n.seen()
		if !slices.Contains(got, c.want) || slices.ContainsFunc(got, func(s string) bool { return !strings.HasPrefix(s, "sealab ") }) {
			t.Errorf("%v: saw %q, want %q and nothing on another socket: %s", c.args, got, c.want, errb)
		}
	}
}
