package top

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"sealab/internal/rex"
	"sealab/internal/rex/rextest"
)

// spanTarget returns the view of the span id of the trace.
func spanTarget(id int) rex.View { return rex.View{Kind: rex.Span, ID: traceID, Span: sid(id)} }

func closeOf(p string) []string { return []string{"block", "close", p} }
func focusOf(p string) []string { return []string{"block", "focus", p} }

// traceWithRex shows the tree of driverTrace, with the stub for rex.
func traceWithRex(t *testing.T, behave string) (tcell.SimulationScreen, *rextest.Stub, string) {
	t.Helper()
	h := traceHost(driverTrace())
	s := rextest.New(t, behave)
	socket := serveHost(t, h)
	sim, _ := traceScreen(t, socket, 140, 30, "", WithRex(stubRex(t, s, socket)))
	wait(t, sim, "sealab.task/Spawn")
	selected(t, sim, "sealab.task/Spawn")
	return sim, s, socket
}

// callsAre waits for the calls of rex and says whether they are the whole
// arguments of want, in order.
func callsAre(t *testing.T, s *rextest.Stub, want ...[]string) {
	t.Helper()
	waitFor(t, "the calls of rex", func() bool { return len(s.Calls()) >= len(want) })
	time.Sleep(100 * time.Millisecond)
	if got := s.Calls(); !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
}

// Enter on a span opens the view of the span in a pane below this one, and
// the tree stays as it is. A second span opens below the first pane, and then
// the first pane closes, so one view keeps one pane for a span. Enter on the
// span that opened last does the same and gives the new pane the focus.
func TestEnterOpensAPaneForASpanAndEachNextOneReplacesIt(t *testing.T) {
	sim, s, socket := traceWithRex(t, "")
	before := text(sim)
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s, openView(socket, "below", ownBlock, spanTarget(1)))
	if got := text(sim); !reflect.DeepEqual(got, before) {
		t.Errorf("Enter changed the tree:\n%s\nbefore:\n%s", strings.Join(got, "\n"), strings.Join(before, "\n"))
	}
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "sealab.task driver-earlyanswer")
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s,
		openView(socket, "below", ownBlock, spanTarget(1)),
		openView(socket, "below", pane(1), spanTarget(2)),
		closeOf(pane(1)))
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s,
		openView(socket, "below", ownBlock, spanTarget(1)),
		openView(socket, "below", pane(1), spanTarget(2)),
		closeOf(pane(1)),
		openView(socket, "below", pane(2), spanTarget(2)),
		closeOf(pane(2)),
		focusOf(pane(4)))
	selected(t, sim, "sealab.task driver-earlyanswer")
}

// When the pane of the span is gone, the next span opens where a new view
// opens, and no close follows.
func TestEnterAfterThePaneOfTheSpanIsGoneOpensWhereANewViewOpens(t *testing.T) {
	sim, s, socket := traceWithRex(t, `case "$1 $3" in "split `+pane(1)+`") exit 3;; esac`)
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s, openView(socket, "below", ownBlock, spanTarget(1)))
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "sealab.task driver-earlyanswer")
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s,
		openView(socket, "below", ownBlock, spanTarget(1)),
		openView(socket, "below", pane(1), spanTarget(2)),
		openView(socket, "below", ownBlock, spanTarget(2)))
	screenLacks(t, sim, "the pane is gone")
	// The new pane is the one that the next span replaces.
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s,
		openView(socket, "below", ownBlock, spanTarget(1)),
		openView(socket, "below", pane(1), spanTarget(2)),
		openView(socket, "below", ownBlock, spanTarget(2)),
		openView(socket, "below", pane(3), spanTarget(110)),
		closeOf(pane(3)))
}

// A close that fails leaves the new pane open, and the line of status says
// what failed.
func TestACloseThatFailsLeavesTheNewPaneAndSaysSo(t *testing.T) {
	sim, s, socket := traceWithRex(t, `if [ "$1" = block ] && [ "$2" = close ]; then echo 'no way' >&2; exit 1; fi`)
	key(sim, tcell.KeyEnter, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "sealab.task driver-earlyanswer")
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s,
		openView(socket, "below", ownBlock, spanTarget(1)),
		openView(socket, "below", pane(1), spanTarget(2)),
		closeOf(pane(1)))
	wait(t, sim, "no way")
	// The view goes on, and the next span replaces the new pane.
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s,
		openView(socket, "below", ownBlock, spanTarget(1)),
		openView(socket, "below", pane(1), spanTarget(2)),
		closeOf(pane(1)),
		openView(socket, "below", pane(2), spanTarget(110)),
		closeOf(pane(2)))
}

// A pane that is already gone when it closes is no failure.
func TestACloseOfAPaneThatIsGoneIsNoFailure(t *testing.T) {
	sim, s, socket := traceWithRex(t, `if [ "$1" = block ] && [ "$2" = close ]; then exit 3; fi`)
	key(sim, tcell.KeyEnter, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "sealab.task driver-earlyanswer")
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s,
		openView(socket, "below", ownBlock, spanTarget(1)),
		openView(socket, "below", pane(1), spanTarget(2)),
		closeOf(pane(1)))
	time.Sleep(200 * time.Millisecond)
	screenLacks(t, sim, "gone")
}

// o on a task after a span opened opens its pane below the pane of the span,
// and no Enter on a span closes the pane of a task.
func TestOOnATaskOpensBelowThePaneOfTheSpanAndASpanClosesNoTask(t *testing.T) {
	sim, s, socket := traceWithRex(t, "")
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s, openView(socket, "below", ownBlock, spanTarget(1)))
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "sealab.task driver-earlyanswer")
	rune_(sim, 'o')
	callsAre(t, s,
		openView(socket, "below", ownBlock, spanTarget(1)),
		open(socket, "below", pane(1), "d"))
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "sealab.task worker")
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s,
		openView(socket, "below", ownBlock, spanTarget(1)),
		open(socket, "below", pane(1), "d"),
		openView(socket, "below", pane(1), spanTarget(110)),
		closeOf(pane(1)))
	// The pane of the task d is still there: o gives it the focus.
	key(sim, tcell.KeyUp, 0)
	rune_(sim, 'o')
	callsAre(t, s,
		openView(socket, "below", ownBlock, spanTarget(1)),
		open(socket, "below", pane(1), "d"),
		openView(socket, "below", pane(1), spanTarget(110)),
		closeOf(pane(1)),
		focusOf(pane(2)))
	// The pane of the span took the place of the old one, which was the
	// newest before the task: a new task opens below the newest pane.
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "sealab.task reviewer")
	rune_(sim, 'o')
	callsAre(t, s,
		openView(socket, "below", ownBlock, spanTarget(1)),
		open(socket, "below", pane(1), "d"),
		openView(socket, "below", pane(1), spanTarget(110)),
		closeOf(pane(1)),
		focusOf(pane(2)),
		open(socket, "below", pane(2), "w2"))
}

// With no Rex: a trace, a span, Right in the span, and Esc give the tree
// back with the selection, the folds and the scroll that it had.
func TestWithNoRexEscFromASpanGivesTheTreeBackAsItWas(t *testing.T) {
	h := traceHost(driverTrace())
	sim, _ := traceScreen(t, serveHost(t, h), 140, 8, "")
	wait(t, sim, "sealab.task driver-earlyanswer")
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "    session")
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "sealab.task worker")
	key(sim, tcell.KeyRight, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "        session")
	key(sim, tcell.KeyRight, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "turn")
	before := text(sim)
	if strings.Contains(strings.Join(before, "\n"), "Spawn") {
		t.Fatalf("the tree is not scrolled:\n%s", strings.Join(before, "\n"))
	}
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "span turn", "of")
	key(sim, tcell.KeyRight, 0)
	key(sim, tcell.KeyEscape, 0)
	wait(t, sim, "sealab view trace")
	if got := text(sim); !reflect.DeepEqual(got, before) {
		t.Errorf("the tree is not as it was:\n%s\nbefore:\n%s", strings.Join(got, "\n"), strings.Join(before, "\n"))
	}
}

// A double click on the selected line opens the span, and the second of two
// quick clicks on two lines selects its line and opens nothing.
func TestADoubleClickOnALineOpensItsSpan(t *testing.T) {
	sim, s, socket := traceWithRex(t, "")
	clickOn(t, sim, "sealab.task/Spawn")
	clickOn(t, sim, "sealab.task worker")
	time.Sleep(300 * time.Millisecond)
	selected(t, sim, "sealab.task worker")
	if n := len(s.Calls()); n != 0 {
		t.Fatalf("two clicks on two lines opened %d panes", n)
	}
	time.Sleep(600 * time.Millisecond)
	clickOn(t, sim, "sealab.task worker")
	clickOn(t, sim, "sealab.task worker")
	callsAre(t, s, openView(socket, "below", ownBlock, spanTarget(110)))
}

// A span whose id is no id of 16 hexadecimal digits opens no view, and the
// status says why.
func TestASpanWithNoIdOfTheFormOpensNoView(t *testing.T) {
	spans := driverTrace()
	spans[0].SpanID = "--x"
	h := traceHost(spans)
	s := rextest.New(t, "")
	socket := serveHost(t, h)
	sim, _ := traceScreen(t, socket, 140, 30, "", WithRex(stubRex(t, s, socket)))
	wait(t, sim, "sealab.task/Spawn")
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "Enter opens no span")
	if n := len(s.Calls()); n != 0 {
		t.Errorf("rex got %d calls", n)
	}
}

// Esc in a trace with no view before it: it folds an unfolded line; on a
// folded line with a line above it, it selects that line and folds it; at the
// left edge it does nothing.
func TestEscInATreeFoldsAndGoesUp(t *testing.T) {
	h := traceHost(driverTrace())
	sim, done := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "sealab.task/Spawn")
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "    session")
	// On an unfolded line it folds.
	key(sim, tcell.KeyEscape, 0)
	waitFor(t, "the fold", func() bool { return !strings.Contains(strings.Join(text(sim), "\n"), "session") })
	selected(t, sim, "sealab.task driver-earlyanswer")
	// On a folded line below another it selects that line and folds it.
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "    session")
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "session")
	key(sim, tcell.KeyEscape, 0)
	waitFor(t, "the fold of the line above", func() bool { return !strings.Contains(strings.Join(text(sim), "\n"), "session") })
	selected(t, sim, "sealab.task driver-earlyanswer")
	// A folded task below a folded line selects that line.
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "sealab.task worker")
	key(sim, tcell.KeyEscape, 0)
	selected(t, sim, "sealab.task driver-earlyanswer")
	key(sim, tcell.KeyUp, 0)
	selected(t, sim, "sealab.task/Spawn")
	// At the left edge it does nothing, and the view goes on.
	key(sim, tcell.KeyEscape, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "sealab.task driver-earlyanswer")
	select {
	case err := <-done:
		t.Fatalf("Esc ended the view: %v", err)
	default:
	}
}

// With no view before it, the line of status names Esc with what it does, and
// the same holds for the views of a task and of a realm.
func TestTheStatusNamesEscWithWhatItDoes(t *testing.T) {
	h := traceHost(driverTrace())
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "sealab view trace", "Esc folds")
	screenLacks(t, sim, "Esc goes back")
	th := teamHost()
	th.show = running
	sim, _ = viewScreen(t, serveHost(t, th), rex.View{Kind: rex.Task, ID: "tttt0004"})
	wait(t, sim, "sealab view task", "Esc closes the detail of a span")
	screenLacks(t, sim, "Esc goes back")
	sim, _ = viewScreen(t, serveHost(t, teamHost()), rex.View{Kind: rex.Host})
	wait(t, sim, "sealab view realm", "Esc closes the detail of a span")
	screenLacks(t, sim, "Esc goes back")
}
