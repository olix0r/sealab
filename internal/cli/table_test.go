package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// onTerminal runs the command line with its standard output on a terminal that
// reports columns columns, and returns what the terminal got.
func onTerminal(t *testing.T, sock string, columns int, args ...string) string {
	t.Helper()
	ptmx, pts := ptyPair(t)
	if err := unix.IoctlSetWinsize(int(pts.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: 40, Col: uint16(columns)}); err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 1)
	go func() {
		var b bytes.Buffer
		// The read ends with an error when the terminal side is closed.
		io.Copy(&b, ptmx)
		got <- strings.ReplaceAll(b.String(), "\r\n", "\n")
	}()
	var errb bytes.Buffer
	if code := Run(args, strings.NewReader(""), pts, &errb, at(sock)); code != 0 {
		t.Fatalf("%q: exit %d: %s", args, code, errb.String())
	}
	pts.Close()
	return <-got
}

// answers serves the answer of each path, as JSON.
func answers(t *testing.T, byPath map[string]any) string {
	t.Helper()
	return unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a, ok := byPath[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"code":"not_found","message":"no such path"}`)
			return
		}
		json.NewEncoder(w).Encode(a)
	}))
}

type obj = map[string]any

// numbered is n names: stem01, stem02 and so on.
func numbered(stem string, n int) []string {
	var names []string
	for i := 1; i <= n; i++ {
		names = append(names, stem+strconv.Itoa(100 + i)[1:])
	}
	return names
}

func named(member string, names []string) []obj {
	var out []obj
	for _, n := range names {
		out = append(out, obj{member: n})
	}
	return out
}

func widest(out string) int {
	n := 0
	for _, l := range strings.Split(out, "\n") {
		n = max(n, utf8.RuneCountInString(l))
	}
	return n
}

func serviceRoot(t *testing.T, services ...obj) string {
	return answers(t, map[string]any{"/": obj{"services": services}})
}

func held(name, protocol string, endpoints ...string) obj {
	return obj{"service": name, "protocol": protocol, "endpoints": named("name", endpoints)}
}

func TestOnATerminalServiceListCutsEndpointsAtAName(t *testing.T) {
	sock := serviceRoot(t, held("tinker", "p/v1", numbered("Endpoint", 21)...), held("one", "p/v1", "Say"))
	want := "SERVICE  PROTOCOL  ENDPOINTS\n" +
		"tinker   p/v1      Endpoint01, Endpoint02, Endpoint03, +18\n" +
		"one      p/v1      Say\n"
	if out := onTerminal(t, sock, 60, "service", "list"); out != want {
		t.Errorf("got\n%swant\n%s", out, want)
	}
	// A pipe gets each name.
	_, out, _ := runAt(sock, "service", "list")
	if !strings.Contains(out, strings.Join(numbered("Endpoint", 21), ", ")) || strings.Contains(out, "+") {
		t.Errorf("off a terminal:\n%s", out)
	}
	// And so does --json, on a terminal too.
	_, plain, _ := runAt(sock, "service", "list", "--json")
	if out := onTerminal(t, sock, 40, "service", "list", "--json"); out != plain {
		t.Errorf("--json on a terminal:\n%swant\n%s", out, plain)
	}
}
