package top

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
)

const (
	ownBlock = "block:11111111-1111-1111-1111-111111111111"
	program  = "/opt/sealab/bin/sealab"
)

// pane is the pane that the n-th call of the stub opens.
func pane(n int) string { return fmt.Sprintf("block:00000000-0000-0000-0000-%012d", n) }

// stubRex returns a Rex that runs the stub.
func stubRex(t *testing.T, s *rextest.Stub, socket string) *rex.Rex {
	t.Helper()
	r, err := rex.Find(s.Getenv(ownBlock), program, socket)
	if err != nil {
		t.Fatal(err)
	}
	r.Timeout = 2 * time.Second
	return r
}

// open returns the arguments of the call of rex that opens the view of the
// task id in a pane next to near, "right" or "below".
func open(socket, where, near, id string) []string {
	return openView(socket, where, near, rex.View{Kind: rex.Task, ID: id})
}

// openView returns the arguments of the call of rex that opens v in a pane
// next to near, "right" or "below".
func openView(socket, where, near string, v rex.View) []string {
	label, command := "task "+v.ID, []string{"view", "task", v.ID}
	switch v.Kind {
	case rex.Output:
		label, command = "output "+v.ID, []string{"view", "output", v.ID}
	case rex.Realm:
		label, command = "realm "+v.ID, []string{"view", "realm", v.ID}
	case rex.Host:
		label, command = "realm /", []string{"view", "realm"}
	case rex.Usage:
		label, command = "usage host", []string{"view", "usage"}
		if v.ID != "" {
			label, command = "usage "+v.ID, []string{"view", "usage", v.ID}
		}
	case rex.UsageTask:
		label, command = "usage "+v.ID, []string{"view", "usage", "--task", v.ID}
	case rex.Span:
		label, command = "span "+v.Span[:8], []string{"view", "span", v.ID, v.Span}
	case rex.Service:
		label, command = "service "+v.ID, []string{"view", "service", v.ID}
		if v.Realm != "" {
			command = append(command, "--realm", v.Realm)
		}
	case rex.Trace:
		label, command = "trace "+v.ID[:8], []string{"view", "trace", v.ID}
		if v.Span != "" {
			command = append(command, "--span", v.Span)
		}
	}
	return append([]string{"split", "-s", near, "-b", near, "--split=" + where, "--focus=false", "--json", "--label", label, "--env", "SEALAB_SOCKET=" + socket, "--", program}, command...)
}

// tap presses and releases the left button at x, y with mod. tview takes the
// release as a click when no click waits for its second, and else as a double
// click, wherever the two are. A double click leaves no click waiting, and
// TestMain lets a click wait longer than any run.
func tap(sim tcell.SimulationScreen, x, y int, mod tcell.ModMask) {
	sim.InjectMouse(x, y, tcell.Button1, mod)
	sim.InjectMouse(x, y, tcell.ButtonNone, mod)
}

// clickAt clicks once at x, y, when no click waits, and leaves none waiting:
// the tap off the screen is the second of the click, and reaches no line.
func clickAt(sim tcell.SimulationScreen, x, y int) {
	tap(sim, x, y, tcell.ModNone)
	tap(sim, -1, -1, tcell.ModNone)
}

// clickOn selects the line that holds x, as a click does, and returns its row.
func clickOn(t *testing.T, sim tcell.SimulationScreen, x string) int {
	t.Helper()
	y := rowOf(t, sim, x)
	clickAt(sim, 4, y)
	return y
}

func rune_(sim tcell.SimulationScreen, r rune) { key(sim, tcell.KeyRune, r) }

func callsOf(s *rextest.Stub) func() int { return func() int { return len(s.Calls()) } }

// o opens the selected task in a pane below the pane of the tree, and each
// next one below the newest pane that still exists.
func TestOOpensEachTaskInANewPane(t *testing.T) {
	s := rextest.New(t, "")
	socket := serveHost(t, teamHost())
	sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
	splitSub(t, sim)
	wait(t, sim, "tttt0001   lead")
	clickOn(t, sim, "tttt0001   lead")
	rune_(sim, 'o')
	waitFor(t, "the first call", func() bool { return len(s.Calls()) == 1 })
	clickOn(t, sim, "tttt0003     worker")
	rune_(sim, 'o')
	waitFor(t, "the second call", func() bool { return len(s.Calls()) == 2 })
	rune_(sim, 'e')
	wait(t, sim, "tttt0002")
	clickOn(t, sim, "tttt0002")
	// The third pane is gone: the stand-in answers 3 for it and for no
	// other pane.
	s.Behave(`[ "$1" = split ] && [ "$3" = ` + pane(3) + ` ] && exit 3`)
	rune_(sim, 'o')
	waitFor(t, "the third call", func() bool { return len(s.Calls()) == 3 })
	// The realm idle holds ended tasks alone: e shows its line folded.
	clickOn(t, sim, "idle/ +1")
	key(sim, tcell.KeyRight, 0)
	clickOn(t, sim, "tttt0004")
	rune_(sim, 'o')
	waitFor(t, "the fifth call", func() bool { return len(s.Calls()) == 5 })
	want := [][]string{
		open(socket, "below", ownBlock, "tttt0001"),
		open(socket, "below", pane(1), "tttt0003"),
		open(socket, "below", pane(2), "tttt0002"),
		open(socket, "below", pane(3), "tttt0004"),
		open(socket, "below", pane(2), "tttt0004"),
	}
	if got := s.Calls(); !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
}

// A label is its sender's text: it reaches no argument of rex.
func TestALabelReachesNoArgumentOfRex(t *testing.T) {
	h := teamHost()
	h.tasks = `{"tasks":[{"id":"tttt0005","realm":"team","label":"--x; $(y)","state":"running"}]}`
	s := rextest.New(t, "")
	socket := serveHost(t, h)
	sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
	clickOn(t, sim, "tttt0005")
	rune_(sim, 'o')
	waitFor(t, "the call", func() bool { return len(s.Calls()) == 1 })
	if got, want := s.Calls()[0], open(socket, "below", ownBlock, "tttt0005"); !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
}

// A second open of a task gives the focus to its pane, and opens a new pane
// when the focus ends with 3.
func TestASecondOpenFocusesThePaneOfTheTask(t *testing.T) {
	s := rextest.New(t, "")
	socket := serveHost(t, teamHost())
	sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
	clickOn(t, sim, "tttt0001   lead")
	rune_(sim, 'o')
	waitFor(t, "the first call", func() bool { return len(s.Calls()) == 1 })
	rune_(sim, 'o')
	waitFor(t, "the focus", func() bool { return len(s.Calls()) == 2 })
	s.Behave(`[ "$1" = block ] && exit 3`)
	rune_(sim, 'o')
	waitFor(t, "the new pane", func() bool { return len(s.Calls()) == 4 })
	want := [][]string{
		open(socket, "below", ownBlock, "tttt0001"),
		{"block", "focus", pane(1)},
		{"block", "focus", pane(1)},
		open(socket, "below", ownBlock, "tttt0001"),
	}
	if got := s.Calls(); !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
}

// A double click opens the task of its line when that line is the selected
// one, and only selects the line when it is another: tview gives the second
// of two quick clicks as a double click, on any line.
func TestADoubleClickOpensOnlyTheSelectedLine(t *testing.T) {
	s := rextest.New(t, "")
	socket := serveHost(t, teamHost())
	sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
	wait(t, sim, "tttt0001   lead")
	splitSub(t, sim)
	lead, worker := rowOf(t, sim, "tttt0001   lead"), rowOf(t, sim, "tttt0003     worker")
	tap(sim, 4, lead, tcell.ModNone)
	tap(sim, 4, worker, tcell.ModNone)
	selected(t, sim, "tttt0003     worker")
	time.Sleep(300 * time.Millisecond)
	if n := len(s.Calls()); n != 0 {
		t.Fatalf("a double click on another line made %d calls of rex: %q", n, s.Calls())
	}
	// The next click is a click again; the one after it makes the double.
	doubleClickWith(t, sim, "tttt0003     worker", tcell.ModNone)
	waitFor(t, "a call of rex", func() bool { return len(s.Calls()) == 1 })
	if got, want := s.Calls()[0], open(socket, "below", ownBlock, "tttt0003"); !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
	// A double click opens a line that was not the selected one too: its
	// first click selects the line.
	doubleClickWith(t, sim, "tttt0001   lead", tcell.ModNone)
	waitFor(t, "a second call of rex", func() bool { return len(s.Calls()) == 2 })
}

// removedHost is teamHost with the calls of a path that the lists no longer
// hold, which the tree shows on the line "removed".
func removedHost() *host {
	h := teamHost()
	h.usage.Rows = append(h.usage.Rows, row("/rrrr0009/tttt0009", "big", 1, 1, 1, 1, 1, "2026-12-14T11:58:30Z"))
	return h
}

// On the line "removed", o, Enter and a double click open nothing, and the
// status says that the line has no spans.
func TestTheLineRemovedHasNoStreamToOpen(t *testing.T) {
	for _, how := range []string{"o", "Enter", "double click"} {
		s := rextest.New(t, "")
		socket := serveHost(t, removedHost())
		sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
		clickOn(t, sim, "removed")
		switch how {
		case "o":
			rune_(sim, 'o')
		case "Enter":
			key(sim, tcell.KeyEnter, 0)
		default:
			doubleClickWith(t, sim, "removed", tcell.ModNone)
		}
		wait(t, sim, "this line has no spans")
		if n := len(s.Calls()); n != 0 {
			t.Errorf("%s: %d calls of rex", how, n)
		}
	}
}

// Enter, o and a double click each open a task, a realm and the line / in a new
// pane, with the id of the task or of the realm in the arguments of rex, and
// none for the host.
func TestEnterOAndADoubleClickOpenATaskARealmAndTotal(t *testing.T) {
	for _, how := range []string{"o", "Enter", "double click"} {
		s := rextest.New(t, "")
		socket := serveHost(t, teamHost())
		sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
		wait(t, sim, "tttt0001   lead")
		for i, c := range []struct{ line string }{{"tttt0001   lead"}, {"team"}, {rootRow}} {
			clickOn(t, sim, c.line)
			switch how {
			case "o":
				rune_(sim, 'o')
			case "Enter":
				key(sim, tcell.KeyEnter, 0)
			default:
				doubleClickWith(t, sim, c.line, tcell.ModNone)
			}
			waitFor(t, how+" on "+c.line, func() bool { return len(s.Calls()) == i+1 })
		}
		want := [][]string{
			openView(socket, "below", ownBlock, rex.View{Kind: rex.Task, ID: "tttt0001"}),
			openView(socket, "below", pane(1), rex.View{Kind: rex.Realm, ID: "rrrr0001"}),
			openView(socket, "below", pane(2), rex.View{Kind: rex.Host}),
		}
		if got := s.Calls(); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: rex got\n%q\nwant\n%q", how, got, want)
		}
	}
}

// The name of a realm is its sender's text: the arguments of rex hold its
// id and no part of its name. (The Runner allows no name that starts with a
// "-"; the stand-in does.)
func TestARealmNameReachesNoArgumentOfRex(t *testing.T) {
	h := teamHost()
	h.realms = `{"realms":[{"id":"rrrr0009","name":"--x; $(y)"}]}`
	s := rextest.New(t, "")
	socket := serveHost(t, h)
	sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
	clickOn(t, sim, "--x; $(y)")
	rune_(sim, 'o')
	waitFor(t, "the call", func() bool { return len(s.Calls()) == 1 })
	if got, want := s.Calls()[0], openView(socket, "below", ownBlock, rex.View{Kind: rex.Realm, ID: "rrrr0009"}); !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
}

// At a task's socket the task's own line opens its view, and each line that
// has no spans there, the line / too, opens nothing and says why.
func TestAtATasksSocketOnlyTheTasksOwnLineOpens(t *testing.T) {
	h := teamHost()
	h.self = "tttt0001"
	s := rextest.New(t, "")
	socket := serveHost(t, h)
	sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
	splitSub(t, sim)
	clickOn(t, sim, rootRow)
	rune_(sim, 'o')
	wait(t, sim, "this line has no spans: the read service gives a task its own calls and spans alone")
	clickOn(t, sim, "tttt0003     worker")
	rune_(sim, 'o')
	wait(t, sim, "this line has no spans")
	if n := len(s.Calls()); n != 0 {
		t.Fatalf("%d calls of rex: %q", n, s.Calls())
	}
	clickOn(t, sim, "this task")
	rune_(sim, 'o')
	waitFor(t, "the call", func() bool { return len(s.Calls()) == 1 })
	if got, want := s.Calls()[0], open(socket, "below", ownBlock, "tttt0001"); !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
}

// With no Rex, o shows the view of the task in place of the tree, Esc gives
// the tree back, and q ends the program from the view of a task.
func TestWithNoRexOShowsTheTaskAndEscGivesTheTreeBack(t *testing.T) {
	h := teamHost()
	h.show = func(id string) (int, string) {
		return 200, `{"id":"` + id + `","label":"lead","realm":"team","image":"docker.io/library/ubuntu:24.04","word":"base","state":"running"}`
	}
	socket := serveHost(t, h)
	sim, done := screen(t, socket)
	clickOn(t, sim, "tttt0001   lead")
	rune_(sim, 'o')
	wait(t, sim, "base=docker.io/library/ubuntu:24.04")
	for _, l := range text(sim) {
		if strings.Contains(l, "realms and tasks") {
			t.Fatalf("the tree stays under the view of the task: %q", l)
		}
	}
	key(sim, tcell.KeyEscape, 0)
	wait(t, sim, "realms and tasks")
	selected(t, sim, "tttt0001   lead")
	rune_(sim, 'o')
	wait(t, sim, "base=docker.io/library/ubuntu:24.04")
	rune_(sim, 'q')
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Error("q does not end the program in the view of a task")
	}
}

// An open of a task takes the message of an earlier open that opened nothing.
func TestAnOpenOfATaskClearsTheNote(t *testing.T) {
	h := removedHost()
	h.show = func(id string) (int, string) {
		return 200, `{"id":"` + id + `","label":"lead","realm":"team","image":"docker.io/library/ubuntu:24.04","word":"base","state":"running"}`
	}
	socket := serveHost(t, h)
	sim, _ := screen(t, socket)
	clickOn(t, sim, "removed")
	rune_(sim, 'o')
	wait(t, sim, "this line has no spans")
	clickOn(t, sim, "tttt0001   lead")
	rune_(sim, 'o')
	wait(t, sim, "base=docker.io/library/ubuntu:24.04")
	key(sim, tcell.KeyEscape, 0)
	wait(t, sim, "realms and tasks")
	for _, l := range text(sim) {
		if strings.Contains(l, "this line has no spans") {
			t.Fatalf("the note stays after an open of a task: %q", l)
		}
	}
}

// A rex that fails is said in the status and the view goes on; the message
// goes at the next open that succeeds.
func TestARexThatFailsIsSaidAndTheViewGoesOn(t *testing.T) {
	s := rextest.New(t, `echo 'Error: no server' >&2; exit 1`)
	socket := serveHost(t, teamHost())
	sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
	clickOn(t, sim, "tttt0001   lead")
	rune_(sim, 'o')
	wait(t, sim, "rex split failed: Error: no server")
	rune_(sim, 'e')
	wait(t, sim, "tttt0002")
	s.Behave("")
	rune_(sim, 'o')
	waitFor(t, "an open that succeeds", func() bool { return len(s.Calls()) == 2 })
	waitFor(t, "the message goes", func() bool {
		for _, l := range text(sim) {
			if strings.Contains(l, "no server") {
				return false
			}
		}
		return true
	})
}

// A rex that does not end is stopped after its time; the view takes keys
// meanwhile, and says so.
func TestARexThatDoesNotEndLeavesTheViewAlive(t *testing.T) {
	s := rextest.New(t, `sleep 30`)
	socket := serveHost(t, teamHost())
	r := stubRex(t, s, socket)
	r.Timeout = 1500 * time.Millisecond
	sim, done := screen(t, socket, WithRex(r))
	clickOn(t, sim, "tttt0001   lead")
	rune_(sim, 'o')
	rune_(sim, 'e')
	wait(t, sim, "tttt0002")
	wait(t, sim, "did not end")
	select {
	case err := <-done:
		t.Errorf("the view ended: %v", err)
	default:
	}
}

// Each key shows in 100 columns, and a read that fails takes the whole line.
func TestTheStatusHasTheKeysAndAFailedReadTakesTheLine(t *testing.T) {
	h := teamHost()
	sim := sized(t, serveHost(t, h), 100, 30)
	wait(t, sim, topKeysText)
	h.mu.Lock()
	h.failList = true
	h.mu.Unlock()
	wantTaken(t, sim, "read failed: /sealab.realm/List answers 503 unavailable: the Runner does not answer")
	h.mu.Lock()
	h.failList = false
	h.mu.Unlock()
	wait(t, sim, topKeysText)
}
