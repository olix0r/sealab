package top

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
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
	wait(t, sim, "driver-earlyanswer")
	selected(t, sim, "driver-earlyanswer")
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
	callsAre(t, s, openView(socket, "below", ownBlock, spanTarget(2)))
	if got := text(sim); !reflect.DeepEqual(got, before) {
		t.Errorf("Enter changed the tree:\n%s\nbefore:\n%s", strings.Join(got, "\n"), strings.Join(before, "\n"))
	}
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "worker")
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s,
		openView(socket, "below", ownBlock, spanTarget(2)),
		openView(socket, "below", pane(1), spanTarget(110)),
		closeOf(pane(1)))
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s,
		openView(socket, "below", ownBlock, spanTarget(2)),
		openView(socket, "below", pane(1), spanTarget(110)),
		closeOf(pane(1)),
		openView(socket, "below", pane(2), spanTarget(110)),
		closeOf(pane(2)),
		focusOf(pane(4)))
	selected(t, sim, "worker")
}

// When the pane of the span is gone, the next span opens where a new view
// opens, and no close follows.
func TestEnterAfterThePaneOfTheSpanIsGoneOpensWhereANewViewOpens(t *testing.T) {
	sim, s, socket := traceWithRex(t, `case "$1 $3" in "split `+pane(1)+`") exit 3;; esac`)
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s, openView(socket, "below", ownBlock, spanTarget(2)))
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "worker")
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s,
		openView(socket, "below", ownBlock, spanTarget(2)),
		openView(socket, "below", pane(1), spanTarget(110)),
		openView(socket, "below", ownBlock, spanTarget(110)))
	screenLacks(t, sim, "the pane is gone")
	// The new pane is the one that the next span replaces.
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s,
		openView(socket, "below", ownBlock, spanTarget(2)),
		openView(socket, "below", pane(1), spanTarget(110)),
		openView(socket, "below", ownBlock, spanTarget(110)),
		openView(socket, "below", pane(3), spanTarget(120)),
		closeOf(pane(3)))
}

// A close that fails leaves the new pane open, and the line of status says
// what failed.
func TestACloseThatFailsLeavesTheNewPaneAndSaysSo(t *testing.T) {
	sim, s, socket := traceWithRex(t, `if [ "$1" = block ] && [ "$2" = close ]; then echo 'no way' >&2; exit 1; fi`)
	key(sim, tcell.KeyEnter, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "worker")
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s,
		openView(socket, "below", ownBlock, spanTarget(2)),
		openView(socket, "below", pane(1), spanTarget(110)),
		closeOf(pane(1)))
	wait(t, sim, "no way")
	// The view goes on, and the next span replaces the new pane.
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s,
		openView(socket, "below", ownBlock, spanTarget(2)),
		openView(socket, "below", pane(1), spanTarget(110)),
		closeOf(pane(1)),
		openView(socket, "below", pane(2), spanTarget(120)),
		closeOf(pane(2)))
}

// A pane that is already gone when it closes is no failure.
func TestACloseOfAPaneThatIsGoneIsNoFailure(t *testing.T) {
	sim, s, socket := traceWithRex(t, `if [ "$1" = block ] && [ "$2" = close ]; then exit 3; fi`)
	key(sim, tcell.KeyEnter, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "worker")
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s,
		openView(socket, "below", ownBlock, spanTarget(2)),
		openView(socket, "below", pane(1), spanTarget(110)),
		closeOf(pane(1)))
	time.Sleep(200 * time.Millisecond)
	screenLacks(t, sim, "gone")
}

// o on a task after a span opened opens its pane below the pane of the span,
// and no Enter on a span closes the pane of a task.
func TestOOnATaskOpensBelowThePaneOfTheSpanAndASpanClosesNoTask(t *testing.T) {
	sim, s, socket := traceWithRex(t, "")
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s, openView(socket, "below", ownBlock, spanTarget(2)))
	rune_(sim, 'o')
	callsAre(t, s,
		openView(socket, "below", ownBlock, spanTarget(2)),
		open(socket, "below", pane(1), "d"))
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "worker")
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s,
		openView(socket, "below", ownBlock, spanTarget(2)),
		open(socket, "below", pane(1), "d"),
		openView(socket, "below", pane(1), spanTarget(110)),
		closeOf(pane(1)))
	// The pane of the task d is still there: o gives it the focus.
	key(sim, tcell.KeyUp, 0)
	rune_(sim, 'o')
	callsAre(t, s,
		openView(socket, "below", ownBlock, spanTarget(2)),
		open(socket, "below", pane(1), "d"),
		openView(socket, "below", pane(1), spanTarget(110)),
		closeOf(pane(1)),
		focusOf(pane(2)))
	// The pane of the span took the place of the old one, which was the
	// newest before the task: a new task opens below the newest pane.
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "reviewer")
	rune_(sim, 'o')
	callsAre(t, s,
		openView(socket, "below", ownBlock, spanTarget(2)),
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
	sim, _ := traceScreen(t, serveHost(t, h), 140, 7, "")
	wait(t, sim, "driver-earlyanswer")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "  session")
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "worker")
	key(sim, tcell.KeyRight, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "          session")
	key(sim, tcell.KeyRight, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "             turn")
	before := text(sim)
	if strings.Contains(strings.Join(before, "\n"), "driver-earlyanswer") {
		t.Fatalf("the tree is not scrolled:\n%s", strings.Join(before, "\n"))
	}
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "span turn", "of")
	key(sim, tcell.KeyRight, 0)
	key(sim, tcell.KeyEscape, 0)
	wait(t, sim, "⏎ Span  o Task")
	if got := text(sim); !reflect.DeepEqual(got, before) {
		t.Errorf("the tree is not as it was:\n%s\nbefore:\n%s", strings.Join(got, "\n"), strings.Join(before, "\n"))
	}
}

// A double click on the selected line opens the span, and the second of two
// quick clicks on two lines selects its line and opens nothing.
func TestADoubleClickOnALineOpensItsSpan(t *testing.T) {
	sim, s, socket := traceWithRex(t, "")
	first, second := rowOf(t, sim, "driver-earlyanswer"), rowOf(t, sim, "worker")
	tap(sim, 4, first, tcell.ModNone)
	tap(sim, 4, second, tcell.ModNone)
	time.Sleep(300 * time.Millisecond)
	selected(t, sim, "worker")
	if n := len(s.Calls()); n != 0 {
		t.Fatalf("two clicks on two lines opened %d panes", n)
	}
	doubleClickWith(t, sim, "worker", tcell.ModNone)
	callsAre(t, s, openView(socket, "below", ownBlock, spanTarget(110)))
	// A double click opens a line that was not the selected one too: its
	// first click selects the line.
	doubleClickWith(t, sim, "driver-earlyanswer", tcell.ModNone)
	// The new pane takes the place of the pane of the span before it.
	waitFor(t, "the calls of a second span", func() bool { return len(s.Calls()) > 1 })
}

// A span whose id is no id of 16 hexadecimal digits opens no view, and the
// status says why.
func TestASpanWithNoIdOfTheFormOpensNoView(t *testing.T) {
	spans := driverTrace()
	spans[1].SpanID = "--x"
	h := traceHost(spans)
	s := rextest.New(t, "")
	socket := serveHost(t, h)
	sim, _ := traceScreen(t, socket, 140, 30, "", WithRex(stubRex(t, s, socket)))
	wait(t, sim, "driver-earlyanswer")
	key(sim, tcell.KeyEnter, 0)
	wantTaken(t, sim, "this span has no id of 16 hexadecimal digits: Enter opens no span")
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
	wait(t, sim, "driver-earlyanswer")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "  session")
	// On an unfolded line it folds.
	key(sim, tcell.KeyEscape, 0)
	waitFor(t, "the fold", func() bool { return !strings.Contains(strings.Join(text(sim), "\n"), "session") })
	selected(t, sim, "driver-earlyanswer")
	// On a folded line below another it selects that line and folds it.
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "  session")
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "session")
	key(sim, tcell.KeyEscape, 0)
	waitFor(t, "the fold of the line above", func() bool { return !strings.Contains(strings.Join(text(sim), "\n"), "session") })
	selected(t, sim, "driver-earlyanswer")
	// A folded task below a folded line selects that line.
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "worker")
	key(sim, tcell.KeyEscape, 0)
	selected(t, sim, "driver-earlyanswer")
	// At the left edge it does nothing, and the view goes on.
	key(sim, tcell.KeyEscape, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "worker")
	select {
	case err := <-done:
		t.Fatalf("Esc ended the view: %v", err)
	default:
	}
}

// With no view before it, the line of status has no Esc, for a view of a
// trace, of a task and of a realm.
func TestTheStatusHasNoEscWithNoViewBefore(t *testing.T) {
	h := traceHost(driverTrace())
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, traceKeysText)
	screenLacks(t, sim, "Esc")
	th := teamHost()
	th.show = running
	sim, _ = viewScreen(t, serveHost(t, th), rex.View{Kind: rex.Task, ID: "tttt0004"})
	wait(t, sim, taskKeysText)
	screenLacks(t, sim, "Esc")
	sim, _ = viewScreen(t, serveHost(t, teamHost()), rex.View{Kind: rex.Host})
	wait(t, sim, realmKeysText)
	screenLacks(t, sim, "Esc")
}
