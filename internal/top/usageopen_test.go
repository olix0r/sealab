package top

import (
	"github.com/gdamore/tcell/v2"
	"reflect"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
)

// u opens the usage of a task, of a realm and of the line / in a new pane, with the
// id of the task or of the realm in the arguments of rex, and none for the
// host; each next pane opens below the newest one.
func TestUOpensTheUsageOfATaskARealmAndTotal(t *testing.T) {
	s := rextest.New(t, "")
	socket := serveHost(t, teamHost())
	sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
	wait(t, sim, "tttt0001   lead")
	for i, line := range []string{"tttt0001   lead", "team", rootRow} {
		clickOn(t, sim, line)
		rune_(sim, 'u')
		waitFor(t, "u on "+line, func() bool { return len(s.Calls()) == i+1 })
	}
	want := [][]string{
		openView(socket, "below", ownBlock, rex.View{Kind: rex.UsageTask, ID: "tttt0001"}),
		openView(socket, "below", pane(1), rex.View{Kind: rex.Usage, ID: "rrrr0001"}),
		openView(socket, "below", pane(2), rex.View{Kind: rex.Usage}),
	}
	if got := s.Calls(); !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
	// A second u on a line gives the focus to its pane.
	clickOn(t, sim, "team")
	rune_(sim, 'u')
	waitFor(t, "the focus", func() bool { return len(s.Calls()) == 4 })
	if got, want := s.Calls()[3], []string{"block", "focus", pane(2)}; !reflect.DeepEqual(got, want) {
		t.Errorf("the second u made %q, want %q", got, want)
	}
}

// On the line "removed", and on a line that has no path, u opens nothing and
// the line of status says why.
func TestUOnALineWithNoPathOpensNothing(t *testing.T) {
	s := rextest.New(t, "")
	socket := serveHost(t, removedHost())
	sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
	clickOn(t, sim, "removed")
	rune_(sim, 'u')
	wantTaken(t, sim, "this line has no path to count: "+noPathKnown)
	if n := len(s.Calls()); n != 0 {
		t.Errorf("%d calls of rex: %q", n, s.Calls())
	}
	// At a task's socket the line / has no path, and the task's own line has one.
	h := teamHost()
	h.self = "ssss0001"
	s = rextest.New(t, "")
	socket = serveHost(t, h)
	sim, _ = screen(t, socket, WithRex(stubRex(t, s, socket)))
	clickOn(t, sim, rootRow)
	rune_(sim, 'u')
	wantTaken(t, sim, "this line has no path to count: "+noPathInTask)
	clickOn(t, sim, "ssss0001")
	rune_(sim, 'u')
	callsAre(t, s, openView(socket, "below", ownBlock, rex.View{Kind: rex.UsageTask, ID: "ssss0001"}))
}

// With no Rex, u shows the usage in place of the tree, and Esc gives the tree
// back.
func TestUWithNoRexOpensTheUsageInPlaceOfTheTree(t *testing.T) {
	sim, _ := topScreen(t, serveHost(t, teamHost()), 110)
	clickOn(t, sim, "team")
	rune_(sim, 'u')
	wait(t, sim, "usage  team  24 h")
	wait(t, sim, "big")
	wantBar(t, sim, 110, "q Quit  Esc Back  ←→ Window", "5 calls")
	key(sim, tcell.KeyEscape, 0)
	wait(t, sim, "tttt0001   lead")
}
