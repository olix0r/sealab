package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"golang.org/x/sys/unix"
	"golang.org/x/term"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
	"tangled.org/olix0r.net/sealab/internal/top"
)

// sealab top with no terminal fails with one line and the status 1, and
// starts no view: a pipe, /dev/null and a buffer are no terminal.
func TestTopWithNoTerminalFails(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); w.Close(); null.Close() })
	env := at("/nonexistent/s.sock")
	for what, in := range map[string]struct {
		stdin  io.Reader
		stdout io.Writer
	}{
		"buffers":                   {&bytes.Buffer{}, &bytes.Buffer{}},
		"pipes":                     {r, w},
		"a pipe in":                 {r, &bytes.Buffer{}},
		"/dev/null":                 {null, null},
		"a pipe in, a terminal out": {r, ptyOf(t)},
	} {
		var stderr bytes.Buffer
		code := Run([]string{"top"}, in.stdin, in.stdout, &stderr, env)
		if code != 1 || strings.Count(stderr.String(), "\n") != 1 || !strings.HasPrefix(stderr.String(), "sealab: unavailable: sealab top needs a terminal") {
			t.Errorf("%s: status %d, stderr %q", what, code, stderr.String())
		}
	}
}

// sealab top takes one REALM, and its help says what it shows.
func TestTopTakesOneRealmAndHasAHelp(t *testing.T) {
	env := at("/nonexistent/s.sock")
	var stdout, stderr bytes.Buffer
	if code := Run([]string{"top", "extra", "more"}, &bytes.Buffer{}, &stdout, &stderr, env); code != 2 || !strings.Contains(stderr.String(), `"sealab top" takes one NAME, and "more" is a second`) {
		t.Errorf("sealab top extra more: status %d, stderr %q", code, stderr.String())
	}
	for _, args := range [][]string{{"top", "--help"}, {"top", "-h"}, {"help", "top"}} {
		stdout.Reset()
		if code := Run(args, &bytes.Buffer{}, &stdout, &stderr, env); code != 0 || stdout.String() != topViewHelp {
			t.Errorf("sealab %s: status %d, stdout %q", strings.Join(args, " "), code, stdout.String())
		}
	}
	if !strings.Contains(topViewHelp, "\n  e                    show or hide the tasks that ended\n") {
		t.Errorf("the help of top lacks the key e:\n%s", topViewHelp)
	}
	if !strings.Contains(topViewHelp, "The mark in the corner blinks while a task runs, and plays for a busy Linker.\n") {
		t.Errorf("the help of top does not say what the mark does:\n%s", topViewHelp)
	}
	if !strings.Contains(topViewHelp, "The colors are those of the terminal's theme; NO_COLOR turns them off.\n") {
		t.Errorf("the help of top does not say where its colors come from:\n%s", topViewHelp)
	}
	for _, want := range []string{"run, stop, exit, fail, lost", "\n  i  "} {
		if !strings.Contains(topViewHelp, want) {
			t.Errorf("the help of top lacks %q:\n%s", want, topViewHelp)
		}
	}
	if !strings.Contains(unbroken(topViewHelp), "45s, 12m, 3h or 13d") {
		t.Errorf("the help of top does not say how it shows a wait:\n%s", topViewHelp)
	}
	for _, gone := range []string{"Tab", "stream of", "detail"} {
		if strings.Contains(topViewHelp, gone) {
			t.Errorf("the help of top names %q, which top no longer has", gone)
		}
	}
	if !strings.Contains(topHelp(), "  top               "+firstLine(topViewHelp)+"\n") {
		t.Errorf("the top help lacks the line of top:\n%s", topHelp())
	}
}

// ptyOf returns the terminal side of a new pseudo-terminal, which is not
// the test's controlling terminal.
func ptyOf(t *testing.T) *os.File {
	t.Helper()
	_, pts := ptyPair(t)
	return pts
}

// ptyPair returns both sides of a new pseudo-terminal, as ptyOf makes it.
func ptyPair(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	ptmx, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	t.Cleanup(func() { ptmx.Close() })
	if err := unix.IoctlSetPointerInt(int(ptmx.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(int(ptmx.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	pts, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pts.Close() })
	if !term.IsTerminal(int(pts.Fd())) {
		t.Fatal("the pseudo-terminal is no terminal")
	}
	return ptmx, pts
}

// startsNot is a screen whose Init fails, as tcell's does with no
// /dev/tty.
type startsNot struct{ tcell.SimulationScreen }

func (startsNot) Init() error { return errors.New("open /dev/tty: no such device or address") }

// ended is a simulation screen that says when the view finished it.
type ended struct {
	tcell.SimulationScreen
	fini chan struct{}
}

func (e ended) Fini() {
	e.SimulationScreen.Fini()
	close(e.fini)
}

// useScreen makes sealab top use s until the end of the test.
func useScreen(t *testing.T, s tcell.Screen) {
	old := newScreen
	newScreen = func() (tcell.Screen, error) { return s, nil }
	t.Cleanup(func() { newScreen = old })
}

// A terminal that does not start ends sealab top with one line and the
// status 1.
func TestTopSaysATerminalThatDoesNotStart(t *testing.T) {
	useScreen(t, startsNot{tcell.NewSimulationScreen("")})
	pts := ptyOf(t)
	var stderr bytes.Buffer
	code := Run([]string{"top"}, pts, pts, &stderr, at("/nonexistent/s.sock"))
	if code != 1 || strings.Count(stderr.String(), "\n") != 1 || !strings.Contains(stderr.String(), "the terminal does not start: open /dev/tty") {
		t.Errorf("status %d, stderr %q", code, stderr.String())
	}
}

// SIGHUP ends sealab top with the status 0, and the view finishes its
// screen, which restores the terminal.
func TestTopEndsAtSIGHUP(t *testing.T) {
	// With no handler of its own, SIGHUP would end the test's process.
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, syscall.SIGHUP)
	t.Cleanup(func() { signal.Stop(guard) })
	asked := make(chan struct{}, 100)
	dir, err := os.MkdirTemp("", "top")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s.sock")
	serveFor(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case asked <- struct{}{}:
		default:
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, `{"code":"unavailable","message":"a stand-in"}`)
	}))
	sim := ended{tcell.NewSimulationScreen(""), make(chan struct{})}
	useScreen(t, sim)
	pts := ptyOf(t)
	done := make(chan int, 1)
	var stderr bytes.Buffer
	go func() { done <- Run([]string{"top"}, pts, pts, &stderr, at(socket)) }()
	select {
	case <-asked:
	case <-time.After(30 * time.Second):
		t.Fatal("the view read nothing")
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("SIGHUP ends sealab top with %d: %s", code, stderr.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("SIGHUP did not end sealab top")
	}
	select {
	case <-sim.fini:
	default:
		t.Error("the view did not finish its screen")
	}
}

// screenLines returns the lines of a simulation screen, read under its
// lock: GetContents gives the screen's own cells, which Show writes.
func screenLines(sim tcell.SimulationScreen) []string {
	cells, w, h := sim.GetContents()
	lock := sim.(sync.Locker)
	lock.Lock()
	defer lock.Unlock()
	lines := make([]string, h)
	for y := range h {
		var b strings.Builder
		for x := range w {
			if r := cells[y*w+x].Runes; len(r) > 0 {
				b.WriteString(strings.ReplaceAll(string(r), "\u034f", ""))
			} else {
				b.WriteByte(' ')
			}
		}
		lines[y] = b.String()
	}
	return lines
}

// waitScreen waits until a line of the screen holds each of the texts.
func waitScreen(t *testing.T, sim tcell.SimulationScreen, texts ...string) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		for _, l := range screenLines(sim) {
			all := true
			for _, x := range texts {
				all = all && strings.Contains(l, x)
			}
			if all {
				return
			}
		}
	}
	t.Fatalf("no line of the screen holds %q:\n%s", texts, strings.Join(screenLines(sim), "\n"))
}

// serveRead serves a stand-in of the read service on the host, as name: its
// Usage gives 3 calls of the path "/", its Follow gives one span of "/" and
// then holds, and it keeps the body of each call.
func (h *testHost) serveRead(t *testing.T, name string) func() []string {
	t.Helper()
	var mu sync.Mutex
	var asked []string
	endpoint := func(n string) string {
		return `{"name":"` + n + `","description":"A stand-in.","inputSchema":{"type":"object"},"outputSchema":{"type":"object"},"examples":[{"input":{},"output":{}}]}`
	}
	desc := `{"service":"` + name + `","protocol":"` + readapi.Protocol + `","description":"A stand-in of the read service.","endpoints":[` + endpoint("Usage") + `,` + endpoint("Follow") + `]}`
	serveFor(t, filepath.Join(h.services, name, host.SocketName), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, desc)
			return
		}
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		asked = append(asked, r.URL.Path+" "+string(body))
		mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/Usage"):
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"rows":[{"path":"/","model":"m","calls":3,"input_tokens":1,"output_tokens":2,"first":"2026-12-15T12:00:00Z","last":"2026-12-15T12:00:00Z"}],"cursor":"1"}`)
		case strings.HasSuffix(r.URL.Path, "/Follow"):
			w.Header().Set("Content-Type", "application/x-ndjson")
			io.WriteString(w, `{"export":{"resourceSpans":[{"scopeSpans":[{"spans":[{"name":"own span","startTimeUnixNano":"1","endTimeUnixNano":"2"}]}]}]},"path":"/","signal":"traces","at":"2026-12-15T12:00:00Z","cursor":"1"}`+"\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(asked)
	}
}

// At a task's socket, the view shows the realms and the tasks that the task
// lists, with no calls, and the task itself on the first line under the line /, with the
// calls of its own path, "/": the read service gives a task that path alone.
// The view starts one Follow, of "/" with last 1, for its mark.
func TestTopInATaskShowsTheTaskItself(t *testing.T) {
	h := newTaskHost(t)
	asked := h.serveRead(t, "sealab.telemetry.read")
	h.must(t, "realm", "bind", "daftpunk", "--bind", "/sealab.realm", "--bind", "/sealab.telemetry.read")
	id := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "daftpunk", "runs"))
	h.must(t, "realm", "new", "inner", "--realm", "daftpunk")
	sim := tcell.NewSimulationScreen("")
	if err := sim.Init(); err != nil {
		t.Fatal(err)
	}
	sim.SetSize(140, 30)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- top.Run(ctx, filepath.Join(h.realms, id, "sealab.sock"), sim) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	waitScreen(t, sim, id, "this task", "3")
	waitScreen(t, sim, "inner")
	for _, l := range screenLines(sim) {
		// The lists do not say the image, the network and the devices of this
		// task. One "-" is the state, and the next field is the processor or the
		// "-" of a processor with no figure, further right than the cell of NET.
		if _, rest, ok := strings.Cut(l, "this task"); ok {
			head := ""
			for _, h := range screenLines(sim) {
				if strings.Contains(h, "STATE") && strings.Contains(h, "NET") {
					head = h
				}
			}
			at := len([]rune(l[:len(l)-len(rest)]))
			from, to := len([]rune(head[:strings.Index(head, "IMAGE")])), len([]rune(head[:strings.Index(head, "CPU")]))
			// CPU stands at the right of its cell, which is wider than the word.
			if cells := []rune(l); from <= at || strings.TrimSpace(string(cells[from:to-2])) != "" {
				t.Errorf("the line of this task is %q, want an empty IMAGE, NET and DEV", l)
			}
		}
	}
	for _, l := range screenLines(sim) {
		left := strings.Split(l, "║")
		if len(left) > 1 && strings.Contains(left[1], "inner") {
			// The first field is the id of the realm.
			if got := strings.TrimSuffix(strings.Join(strings.Fields(left[1])[1:], " "), " ⢸"); got != "inner/ - - - - - - - -" {
				t.Errorf("the line of a realm in a task is %q, want no figure", got)
			}
		}
	}
	waitScreen(t, sim, "  /  ", "3")
	// The screen can be whole before the call of Follow arrives.
	got := ""
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if got = strings.Join(asked(), "\n"); strings.Contains(got, "/Follow") || time.Now().After(end) {
			break
		}
	}
	if strings.Count(got, "/Follow") != 1 || !strings.Contains(got, `/Follow {"path":"/","signals":["traces"],"last":1}`) || !strings.Contains(got, `/Usage {}`) {
		t.Errorf("the read service had the calls:\n%s", got)
	}
}

// sealab top takes the options of the verbs of view: --json without --open and
// a place that is none are misuses, as are two realms; with --open it needs no
// terminal and prints the pane.
func TestTopOpenHasTheFormOfView(t *testing.T) {
	withProgram(t)
	s := rextest.New(t, "")
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"top", "--json"}, "--json needs --open"},
		{[]string{"top", "--open", "left"}, `--open takes right, below or tab, and "left" is none`},
		{[]string{"top", "--open", "right", "extra", "more"}, `"sealab top" takes one NAME, and "more" is a second`},
		{[]string{"top", "--open", "right", "--realm", "r", "extra"}, `NAME is "extra" and --realm is "r"; name one realm`},
		{[]string{"top", "--open", "right", "--", "x"}, `"sealab top" takes no arguments after --`},
		{[]string{"top", "--open", "right", "--x"}, `"--x" is not a flag of "sealab top"`},
	} {
		for _, asJSON := range []bool{false, true} {
			args := c.args
			if asJSON {
				args = append([]string{"top", "--json"}, args[1:]...)
			}
			code, out, errb := inRex("/nonexistent/s.sock", s, args...)
			var e struct{ Code, Message string }
			if out != "" {
				json.Unmarshal([]byte(out), &e)
				errb = e.Message
			}
			if code != 2 || !strings.Contains(errb, c.want) || (out != "") != (asJSON || slices.Contains(c.args, "--json")) || (out != "" && e.Code != "invalid_argument") {
				t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, out, errb)
			}
		}
	}
	if n := len(s.Calls()); n != 0 {
		t.Errorf("rex got %d calls", n)
	}
	code, out, errb := inRex("/nonexistent/s.sock", s, "top", "--open", "tab", "--json")
	if want := `{"pane":"block:00000000-0000-0000-0000-000000000001"}` + "\n"; code != 0 || out != want || errb != "" {
		t.Errorf("--open tab --json: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	for _, option := range []string{"--open WHERE", "--near PANE", "--json"} {
		if !strings.Contains(topViewHelp, "  "+option) {
			t.Errorf("the help of top lacks %q", option)
		}
	}
}

// sealab top REALM opens a pane for the id of the realm, by its name, by its id
// and by --realm, with the whole arguments of rex; a realm that does not exist
// opens no pane and is refused as "sealab realm show" refuses it.
func TestTopOfARealmOpensAPaneForItsId(t *testing.T) {
	withProgram(t)
	h := newTaskHost(t)
	id := h.realmID(t, "daftpunk")
	s := rextest.New(t, "")
	for i, args := range [][]string{{"daftpunk"}, {id}, {"--realm", "daftpunk"}, {}} {
		code, out, errb := inRex(h.root, s, append([]string{"top", "--open", "right"}, args...)...)
		if want := "block:00000000-0000-0000-0000-00000000000" + string(rune('1'+i)) + "\n"; code != 0 || out != want || errb != "" {
			t.Fatalf("%q: exit %d, stdout %q, stderr %q", args, code, out, errb)
		}
	}
	want := [][]string{
		openedView(h.root, "top "+id, "top", id),
		openedView(h.root, "top "+id, "top", id),
		openedView(h.root, "top "+id, "top", id),
		openedView(h.root, "top", "top"),
	}
	if got := s.Calls(); !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
	code, _, errb := inRex(h.root, s, "top", "--open", "right", "nothere")
	wcode, _, werrb := h.sealab("realm", "show", "nothere")
	if code == 0 || code != wcode || errb != werrb {
		t.Errorf("top: exit %d, %q; realm show: exit %d, %q", code, errb, wcode, werrb)
	}
	if n := len(s.Calls()); n != len(want) {
		t.Errorf("rex got %d calls", n)
	}
}

// sealab top REALM starts the tree at the realm: its line is there, the line / is
// not, and q ends the view.
func TestTopOfARealmStartsAtTheRealmAndQEndsIt(t *testing.T) {
	h := newTaskHost(t)
	sim := tcell.NewSimulationScreen("")
	if err := sim.Init(); err != nil {
		t.Fatal(err)
	}
	sim.SetSize(140, 30)
	useScreen(t, started{sim})
	pts := ptyOf(t)
	done := make(chan int, 1)
	var stderr bytes.Buffer
	go func() { done <- Run([]string{"top", "daftpunk"}, pts, pts, &stderr, at(h.root)) }()
	waitScreen(t, sim, "NAME", "STATE")
	waitScreen(t, sim, "daftpunk")
	cells, w, ht := sim.GetContents()
	for y := range ht {
		var line strings.Builder
		for _, c := range cells[y*w : (y+1)*w] {
			line.WriteString(string(c.Runes))
		}
		if strings.Contains(line.String(), "  /  ") {
			t.Errorf("the tree has the line /: %q", line.String())
		}
	}
	sim.InjectKey(tcell.KeyRune, 'q', tcell.ModNone)
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("q ends the view with %d: %s", code, stderr.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("q did not end the view")
	}
}

// A write of the pane's id to a closed pipe ends top --open with 141. Only a
// process of its own shows this: on its standard output, a write to a closed
// pipe kills a process of Go that does not ignore SIGPIPE.
func TestTopOpenToAClosedPipeExits141(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "sealab")
	if out, err := exec.Command("go", "build", "-buildvcs=false", "-o", bin, "../../cmd/sealab").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	s := rextest.New(t, "")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	r.Close()
	var errb bytes.Buffer
	cmd := exec.Command(bin, "top", "--open", "tab")
	cmd.Env = []string{"SEALAB_SOCKET=/nonexistent/s.sock", "REX_BLOCK=" + testBlock, "PATH=" + s.Dir + string(os.PathListSeparator) + os.Getenv("PATH")}
	cmd.Stdout, cmd.Stderr = w, &errb
	err = cmd.Run()
	if code := cmd.ProcessState.ExitCode(); code != 141 || errb.Len() != 0 {
		t.Errorf("exit %d (%v), stderr %q, want 141 and no error", code, err, errb.String())
	}
	if n := len(s.Calls()); n != 1 {
		t.Errorf("rex got %d calls, want 1", n)
	}
}
