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

func TestACellThatHoldsNoNameIsTheCount(t *testing.T) {
	long := strings.Repeat("N", 30)
	sock := serviceRoot(t, held("a", "-", long), held("b", "-", "Say"))
	want := "SERVICE  PROTOCOL  ENDPOINTS\n" +
		"a        -         +1\n" +
		"b        -         Say\n"
	if out := onTerminal(t, sock, 40, "service", "list"); out != want {
		t.Errorf("got\n%swant\n%s", out, want)
	}
}

func TestATableThatFitsIsNotTouched(t *testing.T) {
	sock := serviceRoot(t, held("tinker", "p/v1", numbered("Endpoint", 3)...))
	_, plain, _ := runAt(sock, "service", "list")
	// The widest line is as wide as the terminal.
	if out := onTerminal(t, sock, widest(plain), "service", "list"); out != plain {
		t.Errorf("got\n%swant\n%s", out, plain)
	}
}

func TestATerminalOfNoKnownWidthCutsNothing(t *testing.T) {
	sock := serviceRoot(t, held("tinker", "p/v1", numbered("Endpoint", 21)...))
	_, plain, _ := runAt(sock, "service", "list")
	if out := onTerminal(t, sock, 0, "service", "list"); out != plain {
		t.Errorf("got\n%swant\n%s", out, plain)
	}
}

// A value is cut only when the lists are at their smallest, and a name never.
func TestAValueIsCutAfterTheLists(t *testing.T) {
	protocol := "example.org/a/protocol/v1"
	name := "a.service.of.a.long.name"
	sock := serviceRoot(t, held(name, protocol, numbered("Endpoint", 21)...))
	want := "SERVICE                   PROTOCOL                   ENDPOINTS\n" +
		name + "  " + protocol + "  +21\n"
	if out := onTerminal(t, sock, 64, "service", "list"); out != want {
		t.Errorf("got\n%swant\n%s", out, want)
	}
	want = "SERVICE                   PROTOCOL        ENDPOINTS\n" +
		name + "  example.org/a…  +21\n"
	if out := onTerminal(t, sock, 51, "service", "list"); out != want {
		t.Errorf("got\n%swant\n%s", out, want)
	}
	// Too narrow for the name: the line is wider than the terminal.
	want = "SERVICE                   PROTOCOL  ENDPOINTS\n" +
		name + "  example…  +21\n"
	if out := onTerminal(t, sock, 20, "service", "list"); out != want {
		t.Errorf("got\n%swant\n%s", out, want)
	}
}

func TestOnATerminalRealmListCutsHolds(t *testing.T) {
	sock := answers(t, map[string]any{"/sealab.realm/List": obj{"realms": []obj{
		{"name": "team", "id": "8azi3trx", "services": named("name", numbered("service.", 12)), "tasks_running": 1},
	}}})
	for columns, want := range map[int]string{
		60: "REALM  ID        HOLDS                        RUNNING  ENDED\n" +
			"team   8azi3trx  service.01, service.02, +10  1        0\n",
		40: "REALM  ID        HOLDS  RUNNING  ENDED\n" +
			"team   8azi3trx  +12    1        0\n",
	} {
		if out := onTerminal(t, sock, columns, "realm", "list"); out != want {
			t.Errorf("%d columns: got\n%swant\n%s", columns, out, want)
		}
	}
}

func TestOnATerminalDaemonListCutsServeAndDevices(t *testing.T) {
	sock := answers(t, map[string]any{"/sealab.task/ListDaemons": obj{"daemons": []obj{{
		"name": "live", "id": "abcd1234", "realm": "team", "image": "localhost/sealab-work-claude:dev", "state": "running",
		"devices": numbered("gpu", 9), "serve": numbered("served.", 9),
	}}}})
	for columns, wants := range map[int][]string{
		140: {"live ", "abcd1234", "localhost/sealab-work-claude:dev", "gpu01, gpu02, +7", "served.01, +8"},
		// The lists are at their smallest, and then the image is cut.
		105: {"live ", "abcd1234", "localhost/", "…", " +9 "},
	} {
		out := onTerminal(t, sock, columns, "daemon", "list")
		if widest(out) > columns {
			t.Errorf("%d columns, got %d:\n%s", columns, widest(out), out)
		}
		for _, want := range wants {
			if !strings.Contains(out, want) {
				t.Errorf("%d columns: no %q in\n%s", columns, want, out)
			}
		}
	}
}

// The names of REALMS have a comma and no space between them.
func TestOnATerminalVolumeListCutsRealmsAndThenDirectory(t *testing.T) {
	list := func(directory string) string {
		return answers(t, map[string]any{"/sealab.volume/List": obj{"volumes": []obj{{
			"name": "src", "directory": directory, "realms": named("realm", numbered("realm", 9)),
		}}}})
	}
	want := "VOLUME  OWNER  REALMS              DIRECTORY\n" +
		"src     -      realm01,realm02,+7  /srv/data\n"
	if out := onTerminal(t, list("/srv/data"), 45, "volume", "list"); out != want {
		t.Errorf("got\n%swant\n%s", out, want)
	}
	want = "VOLUME  OWNER  REALMS  DIRECTORY\n" +
		"src     -      +9      /srv/dddddddddddddddd…\n"
	if out := onTerminal(t, list("/srv/"+strings.Repeat("d", 60)), 45, "volume", "list"); out != want {
		t.Errorf("got\n%swant\n%s", out, want)
	}
}

func TestOnATerminalEachTableOfRealmShowFits(t *testing.T) {
	long := "localhost/" + strings.Repeat("s", 80)
	show := obj{
		"name": "team", "id": "8azi3trx",
		"services": []obj{{"name": "anthropic", "protocol": "p/v1", "source": long}},
		"images":   []obj{{"image": "a-long-word-of-an-image", "source": long}},
		"networks": []obj{{"network": "net", "source": long}},
		"devices":  []obj{{"device": "gpu", "source": long}},
		"volumes":  []obj{{"name": "src", "path": "/vol/" + strings.Repeat("p", 80), "mode": "rw", "source": long}},
		"env":      obj{"A_VARIABLE": strings.Repeat("v", 80)},
		"realms":   []obj{{"name": "team/below", "id": "zzzz0000", "services": named("name", numbered("service.", 12))}},
		"tasks":    []obj{{"id": "6f9yphxl", "image": "base", "state": "running", "devices": numbered("gpu", 20)}},
	}
	sock := answers(t, map[string]any{"/sealab.realm/Show": show, "/": obj{"services": []obj{}}})
	for _, args := range [][]string{{"realm", "show", "team"}, {"realm", "show", "team", "other"}} {
		out := onTerminal(t, sock, 70, args...)
		if widest(out) > 70 {
			t.Errorf("%q: %d columns:\n%s", args, widest(out), out)
		}
		for _, want := range []string{"a-long-word-of-an-image", "A_VARIABLE", "team/below", "6f9yphxl", "service.01, service.02, +10", "gpu01, ", "vvv…", "/vol/pp", "sss…"} {
			if !strings.Contains(out, want) {
				t.Errorf("%q: no %q in\n%s", args, want, out)
			}
		}
		// IMAGE is a header of cuts. As the first column of its table, it stays
		// whole, also when SOURCE gets narrower than it.
		out = onTerminal(t, sock, 40, args...)
		if want := "\na-long-word-of-an-image  localhost/ssss…\n"; !strings.Contains(out, want) {
			t.Errorf("%q: 40 columns: no %q in\n%s", args, want, out)
		}
	}
}

// In a task, realm show with no NAME reads GET / and writes its tables too.
func TestOnATerminalRealmShowOfTheOwnRealmFits(t *testing.T) {
	sock := answers(t, map[string]any{"/": obj{
		"realm": obj{"name": "team", "task": "6f9yphxl"}, "services": []obj{},
		"images": []obj{{"image": "base", "source": "localhost/" + strings.Repeat("s", 80)}},
	}})
	if out := onTerminal(t, sock, 40, "realm", "show"); widest(out) > 40 || !strings.Contains(out, "sss…") {
		t.Errorf("%d columns:\n%s", widest(out), out)
	}
}

func TestTheHelpOfAListSaysWhereTheWholeListIs(t *testing.T) {
	for noun, want := range map[string]string{
		"daemon":  "\"sealab daemon show NAME --realm REALM\" gives each name",
		"service": "\"sealab service describe NAME\" gives each endpoint",
		"realm":   "\"sealab realm show NAME\" gives what a realm holds",
	} {
		_, out, _ := run(noun, "list", "--help")
		if !strings.Contains(oneLine(out), want) {
			t.Errorf("%s list --help does not say %q:\n%s", noun, want, out)
		}
	}
}
