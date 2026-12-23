package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
)

const (
	testProgram = "/opt/sealab/bin/sealab"
	testBlock   = "block:11111111-1111-1111-1111-111111111111"
)

// withProgram makes the path of this program a fixed one until the end of
// the test.
func withProgram(t *testing.T) {
	old := executable
	executable = func() (string, error) { return testProgram, nil }
	t.Cleanup(func() { executable = old })
}

// inRex runs the command line with the socket and the environment of a pane
// of Rex, whose rex is the stub, with no terminal.
func inRex(socket string, s *rextest.Stub, args ...string) (int, string, string) {
	env := s.Getenv(testBlock)
	var out, errb bytes.Buffer
	code := Run(args, strings.NewReader(""), &out, &errb, func(k string) (string, bool) {
		if k == "SEALAB_SOCKET" {
			return socket, true
		}
		return env(k)
	})
	return code, out.String(), errb.String()
}

func opened(socket, split, id string) []string {
	var a []string
	if split == "tab" {
		a = []string{"run", "-s", testBlock}
	} else {
		a = []string{"split", "-s", testBlock, "-b", testBlock, "--split=" + split}
	}
	return append(a, "--focus=false", "--json", "--label", "task "+id, "--env", "SEALAB_SOCKET="+socket, "--", testProgram, "view", "task", id)
}

// --open runs rex for the three places, with the task's id, and prints the id
// of the new pane alone, or an object with --json.
func TestViewTaskOpenOpensAPaneAndPrintsItsId(t *testing.T) {
	withProgram(t)
	h := newTaskHost(t)
	id := h.task(t, "daftpunk", "--label", "lead")
	s := rextest.New(t, "")
	pane := func(n int) string {
		return "block:00000000-0000-0000-0000-" + strings.Repeat("0", 11) + string(rune('0'+n))
	}
	for i, where := range []string{"right", "below", "tab"} {
		code, out, errb := inRex(h.root, s, "view", "task", "--open", where, "--realm", "daftpunk", "lead")
		if code != 0 || out != pane(i+1)+"\n" || errb != "" {
			t.Fatalf("--open %s: exit %d, stdout %q, stderr %q", where, code, out, errb)
		}
	}
	code, out, _ := inRex(h.root, s, "view", "task", "--open", "right", "--json", "--realm", "daftpunk", "lead")
	if code != 0 || out != `{"pane":"`+pane(4)+`"}`+"\n" {
		t.Errorf("--json: exit %d, stdout %q", code, out)
	}
	want := [][]string{opened(h.root, "right", id), opened(h.root, "below", id), opened(h.root, "tab", id), opened(h.root, "right", id)}
	if got := s.Calls(); !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
}

// A task that does not exist is refused with the error and the status of
// task show, and no pane opens.
func TestViewTaskOpenOfNoTaskOpensNoPane(t *testing.T) {
	withProgram(t)
	h := newTaskHost(t)
	s := rextest.New(t, "")
	code, _, errb := inRex(h.root, s, "view", "task", "--open", "right", "--realm", "daftpunk", "nothere")
	wcode, _, werrb := h.sealab("task", "show", "--realm", "daftpunk", "nothere")
	if code == 0 || code != wcode || errb != werrb {
		t.Errorf("view task: exit %d, %q; task show: exit %d, %q", code, errb, wcode, werrb)
	}
	if n := len(s.Calls()); n != 0 {
		t.Errorf("rex got %d calls", n)
	}
}

// With no Rex, --open fails with the code unavailable and the status 1; a
// rex that fails gives the first line of its standard error.
func TestViewTaskOpenWithNoRexOrABadRexFails(t *testing.T) {
	withProgram(t)
	h := newTaskHost(t)
	h.task(t, "daftpunk", "--label", "lead")
	for what, env := range map[string]Getenv{
		"no block":              lookup(map[string]string{"SEALAB_SOCKET": h.root}),
		"no rex":                lookup(map[string]string{"SEALAB_SOCKET": h.root, "REX_BLOCK": testBlock, "PATH": t.TempDir()}),
		"a block that is empty": lookup(map[string]string{"SEALAB_SOCKET": h.root, "REX_BLOCK": "", "PATH": rextest.New(t, "").Dir}),
	} {
		var out, errb bytes.Buffer
		code := Run([]string{"view", "task", "--open", "right", "--realm", "daftpunk", "lead"}, strings.NewReader(""), &out, &errb, env)
		if code != 1 || out.Len() != 0 || !strings.HasPrefix(errb.String(), "sealab: unavailable: ") || strings.Count(errb.String(), "\n") != 1 {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", what, code, out.String(), errb.String())
		}
	}
	s := rextest.New(t, "printf 'Error: no server\\nmore\\n' >&2; exit 4")
	code, out, errb := inRex(h.root, s, "view", "task", "--open", "right", "--realm", "daftpunk", "lead")
	if code != 1 || out != "" || errb != "sealab: unavailable: rex split failed: Error: no server\n" {
		t.Errorf("a rex that fails: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	s = rextest.New(t, "echo 'Error: block target \"block:1\" not found' >&2; exit 3")
	code, out, errb = inRex(h.root, s, "view", "task", "--open", "right", "--realm", "daftpunk", "lead")
	if code != 1 || out != "" || !strings.HasPrefix(errb, "sealab: unavailable: ") || !strings.Contains(errb, `block target "block:1" not found`) {
		t.Errorf("a rex that ends with 3: exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// A place that is none is a misuse.
func TestViewTaskMisuse(t *testing.T) {
	for _, c := range []struct{ args, want string }{
		{"view task --open left t", `--open takes right, below or tab, and "left" is none`},
		{"view task", `needs TASK`},
	} {
		var out, errb bytes.Buffer
		// A misuse with --json is an object on standard output.
		if code := Run(strings.Fields(c.args), strings.NewReader(""), &out, &errb, at("/nonexistent/s.sock")); code != 2 || !strings.Contains(out.String()+errb.String(), c.want) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", c.args, code, out.String(), errb.String())
		}
	}
}

// With no terminal the view fails with the code unavailable.
func TestViewTaskWithNoTerminalFails(t *testing.T) {
	var out, errb bytes.Buffer
	code := Run([]string{"view", "task", "t"}, strings.NewReader(""), &out, &errb, at("/nonexistent/s.sock"))
	if code != 1 || !strings.HasPrefix(errb.String(), "sealab: unavailable: sealab view task needs a terminal") || strings.Count(errb.String(), "\n") != 1 {
		t.Errorf("exit %d, stderr %q", code, errb.String())
	}
}

// The view shows the task that the reference names, and q ends it with 0.
func TestViewTaskShowsTheTaskAndQEndsIt(t *testing.T) {
	h := newTaskHost(t)
	id := h.task(t, "daftpunk", "--label", "lead")
	sim := tcell.NewSimulationScreen("")
	if err := sim.Init(); err != nil {
		t.Fatal(err)
	}
	sim.SetSize(140, 30)
	useScreen(t, started{sim})
	pts := ptyOf(t)
	done := make(chan int, 1)
	var stderr bytes.Buffer
	go func() {
		done <- Run([]string{"view", "task", "--realm", "daftpunk", "lead"}, pts, pts, &stderr, at(h.root))
	}()
	waitScreen(t, sim, "task", id)
	waitScreen(t, sim, "label", "lead")
	waitScreen(t, sim, "state", "running")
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

// sealab top in a pane of Rex opens the task with o through rex, with the
// path of this program and the absolute path of its socket.
func TestTopOpensATaskThroughRex(t *testing.T) {
	withProgram(t)
	h := newTaskHost(t)
	id := h.task(t, "daftpunk", "--label", "lead")
	sim := tcell.NewSimulationScreen("")
	if err := sim.Init(); err != nil {
		t.Fatal(err)
	}
	sim.SetSize(140, 30)
	useScreen(t, started{sim})
	pts := ptyOf(t)
	s := rextest.New(t, "")
	env := s.Getenv(testBlock)
	done := make(chan int, 1)
	go func() {
		done <- Run([]string{"top"}, pts, io.Writer(pts), io.Discard, func(k string) (string, bool) {
			if k == "SEALAB_SOCKET" {
				return h.root, true
			}
			return env(k)
		})
	}()
	click := func(text string) {
		for y, l := range screenLines(sim) {
			if strings.Contains(l, text) {
				sim.InjectMouse(4, y, tcell.Button1, tcell.ModNone)
				sim.InjectMouse(4, y, tcell.ButtonNone, tcell.ModNone)
			}
		}
	}
	// The realm and its one task are one line, which Right splits.
	waitScreen(t, sim, "#lead")
	click("#lead")
	sim.InjectKey(tcell.KeyRight, 0, tcell.ModNone)
	waitScreen(t, sim, id, "lead")
	click(id)
	sim.InjectKey(tcell.KeyRune, 'o', tcell.ModNone)
	deadline := time.Now().Add(30 * time.Second)
	for len(s.Calls()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got, want := s.Calls(), [][]string{opened(filepath.Clean(h.root), "below", id)}; !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
	sim.InjectKey(tcell.KeyRune, 'q', tcell.ModNone)
	<-done
}

// started is a screen that its test started: the command's Init does
// nothing, and does not race with the test's reads.
type started struct{ tcell.Screen }

func (started) Init() error { return nil }

// realmID returns the id of the realm name.
func (h *testHost) realmID(t *testing.T, name string) string {
	t.Helper()
	var r struct{ ID string }
	if err := json.Unmarshal([]byte(h.must(t, "realm", "show", "--json", name)), &r); err != nil || r.ID == "" {
		t.Fatalf("the id of %s: %q, %v", name, r.ID, err)
	}
	return r.ID
}

// openedView returns the arguments of the call of rex that opens a view with
// the label and the command at the right of the pane of the test.
func openedView(socket, label string, command ...string) []string {
	a := []string{"split", "-s", testBlock, "-b", testBlock, "--split=right", "--focus=false", "--json", "--label", label, "--env", "SEALAB_SOCKET=" + socket, "--", testProgram}
	return append(a, command...)
}

// view realm --open opens a pane for the id of the realm, whether the
// command line names it by its name or by its id, and with no REALM on the
// host's socket a pane for the host.
func TestViewRealmOpenOpensAPaneForTheIdAndTheHost(t *testing.T) {
	withProgram(t)
	h := newTaskHost(t)
	id := h.realmID(t, "daftpunk")
	s := rextest.New(t, "")
	for i, args := range [][]string{{"daftpunk"}, {id}, {}, {"--json"}} {
		code, out, errb := inRex(h.root, s, append([]string{"view", "realm", "--open", "right"}, args...)...)
		want := "block:00000000-0000-0000-0000-00000000000" + string(rune('1'+i)) + "\n"
		if len(args) == 1 && args[0] == "--json" {
			want = `{"pane":"` + strings.TrimSuffix(want, "\n") + `"}` + "\n"
		}
		if code != 0 || out != want || errb != "" {
			t.Fatalf("%q: exit %d, stdout %q, stderr %q", args, code, out, errb)
		}
	}
	want := [][]string{
		openedView(h.root, "realm "+id, "view", "realm", id),
		openedView(h.root, "realm "+id, "view", "realm", id),
		openedView(h.root, "realm /", "view", "realm"),
		openedView(h.root, "realm /", "view", "realm"),
	}
	if got := s.Calls(); !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
}

// A realm that does not exist is refused with the error and the status of
// realm show, and no pane opens.
func TestViewRealmOpenOfNoRealmOpensNoPane(t *testing.T) {
	withProgram(t)
	h := newTaskHost(t)
	s := rextest.New(t, "")
	code, _, errb := inRex(h.root, s, "view", "realm", "--open", "right", "nothere")
	wcode, _, werrb := h.sealab("realm", "show", "nothere")
	if code == 0 || code != wcode || errb != werrb {
		t.Errorf("view realm: exit %d, %q; realm show: exit %d, %q", code, errb, wcode, werrb)
	}
	if n := len(s.Calls()); n != 0 {
		t.Errorf("rex got %d calls", n)
	}
}

// At a task's socket, view realm needs REALM, and says so as a misuse before
// any pane opens.
func TestViewRealmAtATasksSocketNeedsARealm(t *testing.T) {
	withProgram(t)
	h := newTaskHost(t)
	h.must(t, "realm", "bind", "daftpunk", "--bind", "sealab.realm")
	id := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "daftpunk", "runs"))
	s := rextest.New(t, "")
	code, out, errb := inRex(filepath.Join(h.realms, id, "sealab.sock"), s, "view", "realm", "--open", "right")
	if code != 2 || out != "" || !strings.Contains(errb, `"sealab view realm" needs REALM at a task's socket`) {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
	if n := len(s.Calls()); n != 0 {
		t.Errorf("rex got %d calls", n)
	}
}

// A place that is none is a misuse; with no
// terminal and no --json the view fails with the code unavailable.
func TestViewRealmMisuseAndNoTerminal(t *testing.T) {
	for _, c := range []struct{ args, want string }{
		{"view realm --open left t", `--open takes right, below or tab, and "left" is none`},
		{"view realm a b", `takes one NAME`},
	} {
		var out, errb bytes.Buffer
		if code := Run(strings.Fields(c.args), strings.NewReader(""), &out, &errb, at("/nonexistent/s.sock")); code != 2 || !strings.Contains(out.String()+errb.String(), c.want) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", c.args, code, out.String(), errb.String())
		}
	}
	var out, errb bytes.Buffer
	code := Run([]string{"view", "realm", "t"}, strings.NewReader(""), &out, &errb, at("/nonexistent/s.sock"))
	if code != 1 || !strings.HasPrefix(errb.String(), "sealab: unavailable: sealab view realm needs a terminal") || strings.Count(errb.String(), "\n") != 1 {
		t.Errorf("exit %d, stderr %q", code, errb.String())
	}
}

// The view shows the realm that the reference names, and q ends it with 0.
func TestViewRealmShowsTheRealmAndQEndsIt(t *testing.T) {
	h := newTaskHost(t)
	id := h.realmID(t, "daftpunk")
	sim := tcell.NewSimulationScreen("")
	if err := sim.Init(); err != nil {
		t.Fatal(err)
	}
	sim.SetSize(140, 30)
	useScreen(t, started{sim})
	pts := ptyOf(t)
	done := make(chan int, 1)
	var stderr bytes.Buffer
	go func() { done <- Run([]string{"view", "realm", "daftpunk"}, pts, pts, &stderr, at(h.root)) }()
	waitScreen(t, sim, "realm", "daftpunk")
	waitScreen(t, sim, "id", id)
	waitScreen(t, sim, "limits")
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

// A path of this program that is unknown has one code in the message.
func TestViewOpenWithAnUnknownProgramFailsWithOneCode(t *testing.T) {
	old := executable
	executable = func() (string, error) { return "", errors.New("no path") }
	t.Cleanup(func() { executable = old })
	h := newTaskHost(t)
	h.task(t, "daftpunk", "--label", "lead")
	s := rextest.New(t, "")
	code, out, errb := inRex(h.root, s, "view", "task", "--open", "right", "--realm", "daftpunk", "lead")
	if code != 1 || out != "" || errb != "sealab: unavailable: the path of this program is unknown: no path\n" {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

const nearPane = "block:22222222-2222-2222-2222-222222222222"

// withNear is the arguments of rex for a view that opens at where beside the
// pane near.
func withNear(a []string, where, near string) []string {
	out := slices.Clone(a)
	for i, s := range out {
		switch {
		case strings.HasPrefix(s, "--split="):
			out[i] = "--split=" + where
		case s == testBlock:
			out[i] = near
		}
	}
	return out
}

// --near splits the pane that it names, and not the pane of the caller, for
// each verb of view and for top, at the right and below.
func TestViewAndTopOpenNearAPane(t *testing.T) {
	withProgram(t)
	h := newTaskHost(t)
	taskID := h.task(t, "daftpunk", "--label", "lead")
	realmID := h.realmID(t, "daftpunk")
	traceSock, _ := traceSocket(t, "sealab.telemetry.read", someSpan())
	for _, c := range []struct {
		name, socket string
		args         []string
		want         []string
	}{
		{"task", h.root, []string{"view", "task", "--realm", "daftpunk", "lead"}, opened(h.root, "right", taskID)},
		{"realm", h.root, []string{"view", "realm", "daftpunk"}, openedView(h.root, "realm "+realmID, "view", "realm", realmID)},
		{"host", h.root, []string{"view", "realm"}, openedView(h.root, "realm /", "view", "realm")},
		{"trace", traceSock, []string{"view", "trace", testTrace}, openedTrace(traceSock, "right", testTrace)},
		{"top", h.root, []string{"top"}, openedView(h.root, "top", "top")},
	} {
		s := rextest.New(t, "")
		for _, where := range []string{"right", "below"} {
			for _, near := range []string{"", nearPane} {
				args := append(slices.Clone(c.args), "--open", where)
				want := withNear(c.want, where, testBlock)
				if near != "" {
					args = append(args, "--near", near)
					want = withNear(c.want, where, near)
				}
				code, out, errb := inRex(c.socket, s, args...)
				calls := s.Calls()
				if !strings.HasPrefix(out, "block:") || code != 0 || errb != "" || len(calls) == 0 || !reflect.DeepEqual(calls[len(calls)-1], want) {
					t.Errorf("%s %v: exit %d, stdout %q, stderr %q, rex got\n%q\nwant\n%q", c.name, args, code, out, errb, calls, want)
				}
			}
		}
	}
}

// --near without --open, with --open tab, and with a text that is no pane id
// is a misuse, with --json and without, and rex is not called. A label, an
// option and a short id are no pane id.
func TestNearMisuseCallsNoRex(t *testing.T) {
	withProgram(t)
	s := rextest.New(t, "")
	for _, verb := range [][]string{{"view", "task", "t"}, {"view", "realm", "t"}, {"view", "trace", testTrace}, {"top"}} {
		for _, extra := range [][]string{
			{"--near", nearPane},
			{"--open", "tab", "--near", nearPane},
			{"--open", "right", "--near", "main"},
			{"--open", "right", "--near", "--x"},
			{"--open", "right", "--near="},
			{"--open", "below", "--near", "block:1"},
			{"--open", "below", "--near", nearPane + "0"},
		} {
			for _, asJSON := range []bool{false, true} {
				args := append(slices.Clone(verb), extra...)
				if asJSON {
					args = append(args, "--json")
				}
				code, out, errb := inRex("/nonexistent/s.sock", s, args...)
				if asJSON {
					if code != 2 || errb != "" || !strings.HasPrefix(out, `{"code":"invalid_argument","message":"`) || strings.Count(out, "\n") != 1 {
						t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, out, errb)
					}
				} else if code != 2 || out != "" || !strings.HasPrefix(errb, "sealab: invalid_argument: --near ") {
					t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, out, errb)
				}
			}
		}
	}
	if calls := s.Calls(); len(calls) != 0 {
		t.Errorf("rex got %q", calls)
	}
}

// A pane that is gone fails with not_found and the status 1, and names the
// pane; every other failure of rex stays unavailable.
func TestNearAPaneThatIsGoneIsNotFound(t *testing.T) {
	withProgram(t)
	h := newTaskHost(t)
	h.task(t, "daftpunk", "--label", "lead")
	gone := rextest.New(t, "echo 'Error: block target not found' >&2; exit 3")
	other := rextest.New(t, "echo 'Error: no server' >&2; exit 4")
	for _, where := range []string{"right", "below"} {
		for _, verb := range [][]string{{"view", "task", "--realm", "daftpunk", "lead"}, {"top"}} {
			args := append(slices.Clone(verb), "--open", where, "--near", nearPane)
			code, out, errb := inRex(h.root, gone, args...)
			if code != 1 || out != "" || !strings.HasPrefix(errb, "sealab: not_found: ") || !strings.Contains(errb, nearPane) || strings.Count(errb, "\n") != 1 {
				t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, out, errb)
			}
			code, out, _ = inRex(h.root, gone, append(args, "--json")...)
			if code != 1 || !strings.HasPrefix(out, `{"code":"not_found","message":"`) || !strings.Contains(out, nearPane) {
				t.Errorf("%v --json: exit %d, stdout %q", args, code, out)
			}
			code, out, errb = inRex(h.root, other, args...)
			if code != 1 || out != "" || !strings.HasPrefix(errb, "sealab: unavailable: ") {
				t.Errorf("%v with another failure: exit %d, stdout %q, stderr %q", args, code, out, errb)
			}
			// A gone pane of the caller, with no --near, is not a pane that the caller named.
			code, out, errb = inRex(h.root, gone, slices.Clone(args[:len(args)-2])...)
			if code != 1 || out != "" || !strings.HasPrefix(errb, "sealab: unavailable: ") {
				t.Errorf("%v with no --near: exit %d, stdout %q, stderr %q", args[:len(args)-2], code, out, errb)
			}
		}
	}
}
