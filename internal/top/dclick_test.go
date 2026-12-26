package top

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// toolTrace is the spans of a task with one turn, which has one tool for each
// of ids, in order. The tool of id n has the name "tool-n".
func toolTrace(ids ...int) []readapi.Span {
	out := agentTrace(leadPath, 0, 1, true)[:3]
	for i, id := range ids {
		out = append(out, sp(leadPath, "task", sid(id), sid(10), fmt.Sprintf("tool-%d", id), 100+i*10, 5))
	}
	return out
}

// taskOfTools shows the view of a task with a tool for each of ids. Show of
// the task answers when gate is closed. set changes the tools.
func taskOfTools(t *testing.T, gate <-chan struct{}, ids ...int) (sim tcell.SimulationScreen, s *rextest.Stub, socket string, set func(ids ...int)) {
	t.Helper()
	traces := map[string][]readapi.Span{traceA: toolTrace(ids...)}
	h := tracesHost(traces)
	h.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`"`, 1)
	h.before = func(_, path string, _ []byte) {
		if path == "/sealab.task/Show" {
			<-gate
		}
	}
	sim, s, socket = withRex(t, h, rex.View{Kind: rex.Task, ID: "tttt0001"})
	selected(t, sim, fmt.Sprintf("tool-%d", ids[len(ids)-1]))
	return sim, s, socket, func(ids ...int) { setTrace(h, traceA, toolTrace(ids...), traces) }
}

func toolTarget(id int) rex.View { return rex.View{Kind: rex.Span, ID: traceA, Span: sid(id)} }

// shown is a gate that is open: Show of the task answers at once.
func shown() <-chan struct{} {
	gate := make(chan struct{})
	close(gate)
	return gate
}

// readsOften makes each view that the test starts read again soon.
func readsOften(t *testing.T) {
	old := pollEvery
	pollEvery = 100 * time.Millisecond
	t.Cleanup(func() { pollEvery = old })
}

// opensNothing says that no call of rex comes.
func opensNothing(t *testing.T, s *rextest.Stub) {
	t.Helper()
	// The screen shows no change to wait for.
	time.Sleep(300 * time.Millisecond)
	if got := s.Calls(); len(got) != 0 {
		t.Errorf("rex got %q, want no call", got)
	}
}

// The lines can move between the two clicks of a double click, as when Show of
// a task answers. A double click at one row of the screen opens the line of
// its first click, and not the line that is there now.
func TestADoubleClickOpensTheLineOfItsFirstClickAfterTheLinesMove(t *testing.T) {
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	sim, s, socket, _ := taskOfTools(t, gate, 100, 101, 102, 103, 104, 105, 106, 107, 108, 109, 110, 111)
	y := rowOf(t, sim, "tool-109")
	tap(sim, 4, y, tcell.ModNone)
	selected(t, sim, "tool-109")
	release()
	wait(t, sim, " detail ")
	if moved := rowOf(t, sim, "tool-109"); moved == y || !strings.Contains(text(sim)[y], "tool-") {
		t.Fatalf("row %d holds %q and tool-109 is on row %d: the case needs another tool on the row", y, text(sim)[y], moved)
	}
	tap(sim, 4, y, tcell.ModNone)
	callsAre(t, s, openView(socket, "below", ownBlock, toolTarget(109)))
	selected(t, sim, "tool-109")
}

// The selection follows a newer last line between the two clicks: the double
// click opens the line of the first click.
func TestADoubleClickOpensTheLineOfItsFirstClickAfterANewLastLine(t *testing.T) {
	readsOften(t)
	sim, s, socket, set := taskOfTools(t, shown(), 100, 101)
	wait(t, sim, " detail ")
	key(sim, tcell.KeyUp, 0)
	selected(t, sim, "tool-100")
	y := rowOf(t, sim, "tool-101")
	tap(sim, 4, y, tcell.ModNone)
	selected(t, sim, "tool-101")
	set(100, 101, 102)
	selected(t, sim, "tool-102")
	tap(sim, 4, y, tcell.ModNone)
	callsAre(t, s, openView(socket, "below", ownBlock, toolTarget(101)))
	selected(t, sim, "tool-101")
}

// The line of the first click is gone before the second: the double click
// opens nothing, also when another line takes its row and the selection.
func TestADoubleClickOnALineThatIsGoneOpensNothing(t *testing.T) {
	readsOften(t)
	sim, s, _, set := taskOfTools(t, shown(), 100, 101)
	wait(t, sim, " detail ")
	key(sim, tcell.KeyUp, 0)
	selected(t, sim, "tool-100")
	y := rowOf(t, sim, "tool-101")
	tap(sim, 4, y, tcell.ModNone)
	selected(t, sim, "tool-101")
	set(100, 102)
	selected(t, sim, "tool-102")
	tap(sim, 4, y, tcell.ModNone)
	opensNothing(t, s)
}

// Two quick clicks at two rows are no double click on a line: the second
// selects its line, also after the lines moved.
func TestTwoClicksAtTwoRowsOpenNothingAfterTheLinesMove(t *testing.T) {
	readsOften(t)
	sim, s, _, set := taskOfTools(t, shown(), 100, 101, 102)
	wait(t, sim, " detail ")
	first, second := rowOf(t, sim, "tool-100"), rowOf(t, sim, "tool-101")
	tap(sim, 4, first, tcell.ModNone)
	selected(t, sim, "tool-100")
	set(100, 101, 102, 103)
	wait(t, sim, "tool-103")
	tap(sim, 4, second, tcell.ModNone)
	selected(t, sim, "tool-101")
	opensNothing(t, s)
}

// The first click of a double click can be in another part of the view. A
// click on a line that is older than tview's time for a double click is then
// not the first one.
func TestAnOldClickIsNotTheFirstOfADoubleClick(t *testing.T) {
	app, c := tview.NewApplication(), newClient("")
	tv := newTraceView(t.Context(), app, c, newNav(t.Context(), app, c, nil), rex.View{ID: traceA}, nil)
	tv.noPoll = true
	tv.take1(traceRead{snap: &snapshot{at: time.Now(), reader: "x"}, parts: []tracePart{{id: traceA, spans: toolTrace(100, 101, 102)}}, got: true, path: leadPath, at: time.Now()})
	for _, s := range tv.tr.spans {
		tv.unfold[s.key] = true
	}
	tv.rebuild()
	tv.tree.clicked(1)
	tv.clicked.at = tv.clicked.at.Add(-2 * tview.DoubleClickInterval)
	tv.tree.Select(2, 0)
	tv.tree.double(3)
	if row, _ := tv.tree.GetSelection(); row != 3 {
		t.Errorf("the double click selects row %d, want 3", row)
	}
}
