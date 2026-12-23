package cli

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
)

// view service --open opens a pane for the name, with the id of the realm that
// holds it, whether the command line names the realm by its name or by its id,
// and with no --realm on the host's socket a pane for the host's service.
func TestViewServiceOpenOpensAPaneForTheRealmAndTheHost(t *testing.T) {
	withProgram(t)
	h := newTaskHost(t)
	id := h.realmID(t, "daftpunk")
	s := rextest.New(t, "")
	for i, args := range [][]string{{"--realm", "daftpunk"}, {"--realm", id}, {}, {"--json"}} {
		code, out, errb := inRex(h.root, s, append([]string{"view", "service", "--open", "right"}, append(args, "sealab.task")...)...)
		want := "block:00000000-0000-0000-0000-00000000000" + string(rune('1'+i)) + "\n"
		if len(args) == 1 && args[0] == "--json" {
			want = `{"pane":"` + strings.TrimSuffix(want, "\n") + `"}` + "\n"
		}
		if code != 0 || out != want || errb != "" {
			t.Fatalf("%q: exit %d, stdout %q, stderr %q", args, code, out, errb)
		}
	}
	want := [][]string{
		openedView(h.root, "service sealab.task", "view", "service", "sealab.task", "--realm", id),
		openedView(h.root, "service sealab.task", "view", "service", "sealab.task", "--realm", id),
		openedView(h.root, "service sealab.task", "view", "service", "sealab.task"),
		openedView(h.root, "service sealab.task", "view", "service", "sealab.task"),
	}
	if got := s.Calls(); !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
}

// A realm that does not exist is refused as realm show refuses it, and a name
// that the realm or the host does not hold is not_found; no pane opens.
func TestViewServiceOfNoRealmOrNoNameOpensNoPane(t *testing.T) {
	withProgram(t)
	h := newTaskHost(t)
	s := rextest.New(t, "")
	code, _, errb := inRex(h.root, s, "view", "service", "--open", "right", "--realm", "nothere", "sealab.task")
	wcode, _, werrb := h.sealab("realm", "show", "nothere")
	if code == 0 || code != wcode || errb != werrb {
		t.Errorf("view service: exit %d, %q; realm show: exit %d, %q", code, errb, wcode, werrb)
	}
	for _, args := range [][]string{{"--realm", "daftpunk", "nothere"}, {"nothere"}} {
		code, out, errb := inRex(h.root, s, append([]string{"view", "service", "--open", "right"}, args...)...)
		if code != 1 || out != "" || !strings.HasPrefix(errb, "sealab: not_found: ") || !strings.Contains(errb, "holds no") || !strings.Contains(errb, "nothere") {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, code, out, errb)
		}
	}
	if n := len(s.Calls()); n != 0 {
		t.Errorf("rex got %d calls", n)
	}
}

// At a task's socket, view service needs --realm, and says so as a misuse
// before any pane opens.
func TestViewServiceAtATasksSocketNeedsARealm(t *testing.T) {
	withProgram(t)
	h := newTaskHost(t)
	h.must(t, "realm", "bind", "daftpunk", "--bind", "sealab.realm")
	id := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "daftpunk", "runs"))
	s := rextest.New(t, "")
	code, out, errb := inRex(filepath.Join(h.realms, id, "sealab.sock"), s, "view", "service", "--open", "right", "sealab.realm")
	if code != 2 || out != "" || !strings.Contains(errb, `"sealab view service" needs --realm at a task's socket`) {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
	if n := len(s.Calls()); n != 0 {
		t.Errorf("rex got %d calls", n)
	}
}

// The misuses of view realm hold: a place that is none, a NAME that is none or
// is two, --near and --last without what they need; and with no terminal and
// no --json the view fails with the code unavailable.
func TestViewServiceMisuseAndNoTerminal(t *testing.T) {
	for _, c := range []struct{ args, want string }{
		{"view service --open left t", `--open takes right, below or tab, and "left" is none`},
		{"view service", `needs NAME`},
		{"view service a b", `takes one NAME, and "b" is a second`},
		{"view service a/b", `NAME is a service name`},
		{"view service --near block:00000000-0000-0000-0000-000000000001 a", `--near needs --open`},
		{"view service --last 1 a", `--last needs --json`},
		{"view service --json --last 0 a", `--last takes a whole number above 0`},
	} {
		var out, errb bytes.Buffer
		if code := Run(strings.Fields(c.args), strings.NewReader(""), &out, &errb, at("/nonexistent/s.sock")); code != 2 || !strings.Contains(out.String()+errb.String(), c.want) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", c.args, code, out.String(), errb.String())
		}
	}
	h := newRowsHost(t)
	code, out, errb := h.run("view", "service", "bsky.read")
	if code != 1 || out != "" || !strings.HasPrefix(errb, "sealab: unavailable: sealab view service needs a terminal") || strings.Count(errb, "\n") != 1 {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// --json without --open prints the calls as one object, the newest last, and
// --last keeps the newest and counts the others; a name of the host reads the
// path "/", where a call that a realm made under another name is one too.
func TestViewServiceJSONPrintsTheCalls(t *testing.T) {
	h := newRowsHost(t)
	code, out, errb := h.run("view", "service", "--json", "--realm", "team", "bsky.read")
	want := `{"service":"bsky.read","calls":[{"start":"2026-12-14T12:00:00Z","caller":"worker","task":"w1","endpoint":"Profile","status":200,"duration_ns":300000000,"bytes_up":512,"trace_id":"` + jsonTraceA + `","span_id":"` + spanN(0, 9) + `"}]}` + "\n"
	if code != 0 || errb != "" || out != want {
		t.Errorf("exit %d, stdout\n%q\nwant\n%q\nstderr %q", code, out, want, errb)
	}
	code, out, errb = h.run("view", "service", "--json", "--last", "1", "bsky.read")
	var got struct {
		Calls   []json.RawMessage
		Omitted int
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || code != 0 || errb != "" || len(got.Calls) != 1 || got.Omitted != 1 {
		t.Errorf("at the host: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	h.mu.Lock()
	followed := strings.Join(h.followed, "\n")
	h.mu.Unlock()
	if !strings.Contains(followed, `"path":"/"`) || !strings.Contains(followed, `"last":1000`) {
		t.Errorf("Follow was called with\n%s", followed)
	}
	code, out, _ = h.run("view", "service", "--json", "--realm", "team", "nothere")
	if code != 1 || !strings.HasPrefix(errorLine(out), "sealab: not_found: ") {
		t.Errorf("a name that the realm lacks: exit %d, stdout %q", code, out)
	}
}
