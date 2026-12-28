package cli

import (
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/unix"

	"tangled.org/olix0r.net/sealab/internal/find"
	"tangled.org/olix0r.net/sealab/internal/linker"
)

// namedTask is a stand-in for the directory of a task with sockets of calls:
// the realm socket, which a stand-in Linker serves, and below call/ the
// sockets of names, which stand-ins for the other end serve.
type namedTask struct {
	dir, sock string
	linker    *http.Server
	mu        sync.Mutex
	saw       []string
}

// lines answers a stream of two lines, and between them restarts the stand-in
// Linker, which cuts each connection that the Linker holds.
func (n *namedTask) lines(w http.ResponseWriter) {
	io.WriteString(w, "one\n")
	w.(http.Flusher).Flush()
	n.linker.Close()
	io.WriteString(w, "two\n")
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
			n.lines(w)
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

// name makes the socket of a name. It binds below the descriptor of the
// socket's directory, as the Linker does, so the path of the socket can be
// longer than an address holds.
func (n *namedTask) name(t *testing.T, name string) {
	t.Helper()
	path := filepath.Join(n.dir, "call", name+".sock")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	at, err := unix.Open(filepath.Dir(path), unix.O_PATH|unix.O_DIRECTORY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(at) })
	ln, err := net.Listen("unix", "/proc/self/fd/"+strconv.Itoa(at)+"/"+filepath.Base(path))
	if err != nil {
		t.Fatal(err)
	}
	srv := linker.NewServer(n.handler(name), slog.New(slog.DiscardHandler))
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
}

// A streamed call in a task goes on the socket of its name, so a restart of
// the Linker does not cut it. The description stays the Linker's.
func TestAStreamedCallOfANameWithASocketOutlivesTheLinker(t *testing.T) {
	n := newNamedTask(t)
	n.name(t, "model/anthropic")
	code, out, errb := runAt(n.sock, "service", "call", "/model/anthropic/Messages", "{}")
	if code != 0 || out != "one\ntwo\n" {
		t.Errorf("exit %d, output %q: %s", code, out, errb)
	}
	want := []string{"sealab GET /model/anthropic", "model/anthropic POST /Messages"}
	if got := n.seen(); !slices.Equal(got, want) {
		t.Errorf("saw %q, want %q", got, want)
	}
}

// Each way in which the command calls an endpoint takes the socket of the
// name: a call of an endpoint with schemas, a verb of a service of the system,
// and Run, which has a client of its own.
func TestEachCallOfAnEndpointTakesTheSocketOfItsName(t *testing.T) {
	for _, c := range []struct {
		name, want string
		args       []string
	}{
		{"demo.Echo", "demo.Echo POST /Ping", []string{"service", "call", "demo.Echo/Ping"}},
		{"sys/task", "sys/task POST /List", []string{"task", "list"}},
		{"sys/task", "sys/task POST /Run", []string{"task", "run", "base"}},
	} {
		n := newNamedTask(t)
		n.name(t, c.name)
		_, _, errb := runAt(n.sock, c.args...)
		got := n.seen()
		if !slices.Contains(got, c.want) || slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "sealab POST") }) {
			t.Errorf("%v: saw %q, want %q and no POST on the realm socket: %s", c.args, got, c.want, errb)
		}
	}
}

// A name has no socket that the command can dial when no file is there, when
// the file is no socket, and when the path of the socket is longer than an
// address holds. The call then goes on the realm socket.
func TestACallOfANameWithNoSocketGoesOnTheRealmSocket(t *testing.T) {
	long := strings.Repeat("a", 60) + "/" + strings.Repeat("b", 60)
	for _, c := range []struct {
		what, name string
		make       func(*testing.T, *namedTask)
	}{
		{"no file", "demo.Echo", func(*testing.T, *namedTask) {}},
		{"no socket", "demo.Echo", func(t *testing.T, n *namedTask) {
			os.Mkdir(filepath.Join(n.dir, "call"), 0o700)
			if err := os.WriteFile(filepath.Join(n.dir, "call", "demo.Echo.sock"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"a long path", long, func(t *testing.T, n *namedTask) { n.name(t, long) }},
	} {
		n := newNamedTask(t)
		c.make(t, n)
		to, path := nameSocket(n.sock, "/"+c.name+"/Ping")
		if to != n.sock || path != "/"+c.name+"/Ping" {
			t.Errorf("%s: the call goes to %s with %s", c.what, to, path)
		}
	}
	// And the command calls so.
	n := newNamedTask(t)
	code, _, errb := runAt(n.sock, "service", "call", "demo.Echo/Ping")
	if code != 0 || !slices.Contains(n.seen(), "sealab POST /demo.Echo/Ping") {
		t.Errorf("exit %d, saw %q: %s", code, n.seen(), errb)
	}
}
