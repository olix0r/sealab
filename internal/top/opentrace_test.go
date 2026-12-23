package top

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// tracedHost is teamHost with the trace of the task lead in the lists, in
// capitals, and a trace for the read service to give.
func tracedHost() *host {
	h := teamHost()
	h.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+strings.ToUpper(traceA)+`"`, 1)
	h.trace = func(readapi.TraceInput) readapi.TraceOutput {
		return readapi.TraceOutput{Spans: agentTrace(leadPath, 0, 1, true)}
	}
	return h
}

// t in the tree opens the trace of the selected task in a pane, as o opens
// its view, and a second t gives that pane the focus.
func TestTInTheTreeOpensTheTraceOfTheTask(t *testing.T) {
	s := rextest.New(t, "")
	socket := serveHost(t, tracedHost())
	sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
	clickOn(t, sim, "tttt0001   lead")
	rune_(sim, 't')
	waitFor(t, "the trace", func() bool { return len(s.Calls()) == 1 })
	rune_(sim, 'o')
	waitFor(t, "the task", func() bool { return len(s.Calls()) == 2 })
	rune_(sim, 't')
	waitFor(t, "the focus", func() bool { return len(s.Calls()) == 3 })
	want := [][]string{
		openView(socket, "below", ownBlock, rex.View{Kind: rex.Trace, ID: traceA}),
		open(socket, "below", pane(1), "tttt0001"),
		focusOf(pane(1)),
	}
	if got := s.Calls(); !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
}

// With no Rex, t shows the trace in place of the tree, and Esc gives the tree
// back.
func TestTWithNoRexOpensTheTraceInPlaceOfTheTree(t *testing.T) {
	sim, _ := screen(t, serveHost(t, tracedHost()))
	clickOn(t, sim, "tttt0001   lead")
	rune_(sim, 't')
	wait(t, sim, "⏎ Span  o Task")
	key(sim, tcell.KeyEscape, 0)
	wait(t, sim, "realms and tasks")
	selected(t, sim, "tttt0001   lead")
}

// On a line that names no trace, t opens nothing and says why.
func TestTOnALineWithNoTraceSaysWhy(t *testing.T) {
	s := rextest.New(t, "")
	socket := serveHost(t, tracedHost())
	sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
	splitSub(t, sim)
	for _, c := range []struct{ line, why string }{
		{"team", "this line is no task: t opens the trace of a task"},
		{"tttt0003     worker", "the lists give no trace of this task"},
		{rootRow, "this line is no task"},
	} {
		clickOn(t, sim, c.line)
		rune_(sim, 't')
		wait(t, sim, c.why)
	}
	if n := len(s.Calls()); n != 0 {
		t.Errorf("rex got %d calls", n)
	}
}

// At a task's socket the read service gives a task its own spans alone, so t
// on the line of another task opens nothing.
func TestTAtATasksSocketOpensNoTraceOfAnotherTask(t *testing.T) {
	h := tracedHost()
	h.self = "ssss0001"
	sim, _ := screen(t, serveHost(t, h))
	clickOn(t, sim, "tttt0001   lead")
	rune_(sim, 't')
	wait(t, sim, noPathInTask)
}
