package top

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

const (
	// leadPath is the path of the task tttt0001 of teamHost.
	leadPath = "/rrrr0001/tttt0001"
	traceA   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	traceB   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	traceC   = "cccccccccccccccccccccccccccccccc"
)

// tracesHost is a teamHost whose Trace answers by the trace id: the spans of
// the trace that are at the path of the call or below it.
func tracesHost(traces map[string][]readapi.Span) *host {
	h := teamHost()
	h.show = running
	h.trace = func(in readapi.TraceInput) readapi.TraceOutput {
		var out readapi.TraceOutput
		for _, s := range traces[in.TraceID] {
			if in.Path == "" || in.Path == "/" || s.Path == in.Path || strings.HasPrefix(s.Path, in.Path+"/") {
				out.Spans = append(out.Spans, s)
			}
		}
		return out
	}
	return h
}

// setTrace changes the spans of a trace that tracesHost gives.
func setTrace(h *host, id string, spans []readapi.Span, traces map[string][]readapi.Span) {
	h.mu.Lock()
	defer h.mu.Unlock()
	traces[id] = spans
}

// agentTrace is the spans of an agent's task at the path: its life, a session,
// and turns turns, each with a model call and a tool. Span ids start at base.
func agentTrace(path string, base, turns int, open bool) []readapi.Span {
	life := sp(path, "system", sid(base+1), "", otlp.TaskSpanName, 0, 100000)
	life.Open = open
	out := []readapi.Span{life, sp(path, "task", sid(base+2), sid(base+1), "session", 10, 90000)}
	for i := range turns {
		turn := sid(base + 10 + i*10)
		out = append(out,
			sp(path, "task", turn, sid(base+2), "turn", 20+i*1000, 900),
			sp(path, "task", sid(base+11+i*10), turn, "claude_code.llm_request", 30+i*1000, 400),
			sp(path, "task", sid(base+12+i*10), turn, "claude_code.tool", 500+i*1000, 300))
	}
	return out
}

// toolExport is the line of Follow that names a tool of the span.
func toolExport(path, trace string, span int, tool, command string) string {
	return exportLine(path, otlpSpan(trace, sid(span), "claude_code.tool", jsonAttr(toolAttr, tool), jsonAttr(commandAttr, command)))
}

// anchor is a time of the day that the views of today show as HH:MM.
func clockOf(ms int) string {
	return noon.Add(time.Duration(ms) * time.Millisecond).Local().Format("15:04:05")
}

func taskTreeScreen(t *testing.T, h *host, id string, w, rows int, opts ...Option) (tcell.SimulationScreen, <-chan error) {
	t.Helper()
	return sizedView(t, serveHost(t, h), rex.View{Kind: rex.Task, ID: id}, w, rows, opts...)
}

// A task with one turn opens on the lines of its turn: its own line is not
// there, and each line has the time of its start, in local time.
func TestATaskWithOneTurnOpensOnTheLinesOfTheTurn(t *testing.T) {
	traces := map[string][]readapi.Span{traceA: agentTrace(leadPath, 0, 1, true)}
	h := tracesHost(traces)
	h.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`"`, 1)
	h.byPath = map[string][]string{leadPath: {toolExport(leadPath, traceA, 12, "Bash", "go vet ./...")}}
	sim, _ := taskTreeScreen(t, h, "tttt0001", 140, 30)
	wait(t, sim, clockOf(10), "session")
	wait(t, sim, clockOf(20), "turn")
	wait(t, sim, clockOf(30), "claude_code.llm_request", "0.4s")
	wait(t, sim, clockOf(500), "Bash: go vet ./...", "0.3s")
	screenLacks(t, sim, "sealab.task")
	wait(t, sim, "spans")
	// The Trace calls are of the task's path and its trace.
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, in := range h.traced {
		if in.Path != leadPath || in.TraceID != traceA {
			t.Errorf("Trace was called with %+v", in)
		}
	}
}

// A task with two turns opens on its session and its two turns, and no
// deeper; a task with no span yet shows no line and opens when its first
// spans come.
func TestATaskWithTwoTurnsOpensOnTheSessionAndATaskWithNoSpanOpensLater(t *testing.T) {
	traces := map[string][]readapi.Span{traceA: agentTrace(leadPath, 0, 2, true)}
	h := tracesHost(traces)
	h.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`"`, 1)
	sim, _ := taskTreeScreen(t, h, "tttt0001", 140, 30)
	wait(t, sim, "session")
	wait(t, sim, "  turn", "+2")
	screenLacks(t, sim, "llm_request")

	traces2 := map[string][]readapi.Span{traceA: nil}
	h2 := tracesHost(traces2)
	h2.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`"`, 1)
	sim, _ = taskTreeScreen(t, h2, "tttt0001", 140, 30)
	wait(t, sim, "0 spans")
	time.Sleep(200 * time.Millisecond)
	screenLacks(t, sim, "session")
	setTrace(h2, traceA, agentTrace(leadPath, 0, 1, true), traces2)
	wait(t, sim, "session")
	wait(t, sim, "claude_code.tool")
}

// The traces are the task's own and those that the exports of its path name,
// and the attributes come from the Follow of that path.
func TestATasksTracesAreItsOwnAndThoseThatItsExportsName(t *testing.T) {
	traces := map[string][]readapi.Span{
		traceA: agentTrace(leadPath, 0, 1, false),
		traceB: {sp(leadPath, "task", sid(500), "", "other-unit", 50000, 100)},
	}
	h := tracesHost(traces)
	h.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`"`, 1)
	h.byPath = map[string][]string{leadPath: {exportLine(leadPath, otlpSpan(traceB, sid(500), "other-unit"))}}
	sim, _ := taskTreeScreen(t, h, "tttt0001", 140, 30)
	wait(t, sim, "other-unit", "0.1s")
	wait(t, sim, "session")
	if got := h.follows(); !onlyPath(got, leadPath) {
		t.Errorf("Follow was called for %q", got)
	}
}

// The newest line is the last, and the view follows it while it is selected;
// another selection stays on its span.
func TestTheViewOfATaskFollowsItsLastLine(t *testing.T) {
	spans := func(n int) []readapi.Span {
		var out []readapi.Span
		for i := range n {
			out = append(out, sp(leadPath, "task", sid(i+1), "", fmt.Sprintf("unit-%d", i), i*1000, 10))
		}
		return out
	}
	traces := map[string][]readapi.Span{traceA: spans(2)}
	h := tracesHost(traces)
	h.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`"`, 1)
	sim, _ := taskTreeScreen(t, h, "tttt0001", 140, 30)
	wait(t, sim, "unit-0")
	wait(t, sim, "unit-1")
	selected(t, sim, "unit-1")
	setTrace(h, traceA, spans(3), traces)
	wait(t, sim, "unit-2")
	selected(t, sim, "unit-2")
	key(sim, tcell.KeyUp, 0)
	selected(t, sim, "unit-1")
	setTrace(h, traceA, spans(4), traces)
	wait(t, sim, "unit-3")
	time.Sleep(200 * time.Millisecond)
	selected(t, sim, "unit-1")
}

// While the task runs the view reads Trace; when it has ended and no span is
// open, it reads no more.
func TestTheViewOfATaskReadsTraceWhileItRunsAndThenNoMore(t *testing.T) {
	traces := map[string][]readapi.Span{traceA: agentTrace(leadPath, 0, 1, false)}
	h := tracesHost(traces)
	h.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`"`, 1)
	count := func() int { h.mu.Lock(); defer h.mu.Unlock(); return len(h.traced) }
	sim, _ := taskTreeScreen(t, h, "tttt0001", 140, 30)
	wait(t, sim, "session")
	waitFor(t, "a third read of Trace", func() bool { return count() >= 3 })
	h.mu.Lock()
	h.tasks = strings.Replace(h.tasks, `"state":"running"`, `"state":"exited"`, 1)
	h.mu.Unlock()
	time.Sleep(10 * pollEvery)
	n := count()
	time.Sleep(10 * pollEvery)
	if got := count(); got != n {
		t.Errorf("Trace was read %d times after the task ended", got-n)
	}
}

// Enter opens the view of the span, and o opens its trace at that span.
func TestEnterAndOOnASpanOfATaskOpenTheSpanAndTheTrace(t *testing.T) {
	traces := map[string][]readapi.Span{traceA: agentTrace(leadPath, 0, 1, true)}
	h := tracesHost(traces)
	h.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`"`, 1)
	sim, s, socket := withRex(t, h, rex.View{Kind: rex.Task, ID: "tttt0001"})
	wait(t, sim, "session")
	selected(t, sim, "claude_code.tool")
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s, openView(socket, "below", ownBlock, rex.View{Kind: rex.Span, ID: traceA, Span: sid(12)}))
	rune_(sim, 'o')
	callsAre(t, s,
		openView(socket, "below", ownBlock, rex.View{Kind: rex.Span, ID: traceA, Span: sid(12)}),
		openView(socket, "below", pane(1), rex.View{Kind: rex.Trace, ID: traceA, Span: sid(12)}))
	// t does the same as o: the trace has its pane, which gets the focus.
	rune_(sim, 't')
	callsAre(t, s,
		openView(socket, "below", ownBlock, rex.View{Kind: rex.Span, ID: traceA, Span: sid(12)}),
		openView(socket, "below", pane(1), rex.View{Kind: rex.Trace, ID: traceA, Span: sid(12)}),
		focusOf(pane(2)))
}

// withRex runs the view v of the host with the stand-in of rex.
func withRex(t *testing.T, h *host, v rex.View) (tcell.SimulationScreen, *rextest.Stub, string) {
	t.Helper()
	s := rextest.New(t, "")
	socket := serveHost(t, h)
	sim, _ := sizedView(t, socket, v, 140, 30, WithRex(stubRex(t, s, socket)))
	return sim, s, socket
}
