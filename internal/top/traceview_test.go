package top

import (
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

const (
	traceID = "0af7651916cd43dd8448eb211c80319c"
	// The paths of driverTrace: the realm r, the task d, and below d the
	// tasks w1 and w2.
	dPath, w1Path, w2Path = "/r/d", "/r/d/w1", "/r/d/w2"
	teamTasks             = `{"tasks":[
	 {"id":"d","realm":"team","label":"driver-earlyanswer","state":"running"},
	 {"id":"w1","realm":"team","below":"d","label":"worker","state":"running"},
	 {"id":"w2","realm":"team","below":"d","label":"reviewer","state":"exited"}]}`
)

// pagedTrace gives h the answer of Trace that holds h.spans in parts of
// 1000, the cursor being the index of the next span.
func pagedTrace(h *host) *host {
	h.trace = func(in readapi.TraceInput) readapi.TraceOutput {
		from, _ := strconv.Atoi(in.Cursor)
		to := min(from+1000, len(h.spans))
		out := readapi.TraceOutput{Spans: h.spans[from:to]}
		if to < len(h.spans) {
			out.Cursor = strconv.Itoa(to)
		}
		return out
	}
	return h
}

// traceHost is a host with the tasks d, w1 and w2 and a read service that
// gives the spans of driverTrace.
func traceHost(spans []readapi.Span) *host {
	h := &host{read: "sealab.telemetry.read", realms: `{"realms":[{"id":"r","name":"team"}]}`, tasks: teamTasks, feed: make(chan string, 16), spans: spans}
	return pagedTrace(h)
}

func setSpans(h *host, spans []readapi.Span) {
	h.mu.Lock()
	h.spans = spans
	h.mu.Unlock()
}

func traceScreen(t *testing.T, socket string, w, h int, span string, opts ...Option) (tcell.SimulationScreen, <-chan error) {
	t.Helper()
	return sizedView(t, socket, rex.View{Kind: rex.Trace, ID: traceID, Span: span}, w, h, opts...)
}

// screenHas says that no line of the screen holds x.
func screenLacks(t *testing.T, sim tcell.SimulationScreen, x string) {
	t.Helper()
	for _, l := range text(sim) {
		if strings.Contains(l, x) {
			t.Fatalf("a line of the screen holds %q: %q", x, l)
		}
	}
}

// The first picture is the tasks alone, each folded with its count, and Right
// and Left unfold and fold a line. The view reads no Follow before an
// unfold, and then one of the path of the task.
func TestTheFirstPictureOfATraceHasTheTasksAndRightUnfolds(t *testing.T) {
	h := traceHost(driverTrace())
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "driver-earlyanswer", "2.0s", "|", "+2")
	wait(t, sim, "  worker", "1.0s", "|", "+4")
	wait(t, sim, "  reviewer", "|", "+4")
	screenLacks(t, sim, "sealab.task/Spawn")
	screenLacks(t, sim, "session")
	wait(t, sim, "trace "+traceID)
	wait(t, sim, "16 spans")
	time.Sleep(200 * time.Millisecond)
	if got := h.follows(); len(got) != 0 {
		t.Fatalf("a Follow before an unfold: %q", got)
	}
	selected(t, sim, "driver-earlyanswer")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "  session")
	waitFor(t, "the Follow of the task's path", func() bool { return len(h.follows()) > 0 })
	if got := h.follows(); !reflect.DeepEqual(got, []string{dPath + " traces"}) {
		t.Fatalf("Follow was called for %q", got)
	}
	key(sim, tcell.KeyLeft, 0)
	waitFor(t, "the fold", func() bool {
		for _, l := range text(sim) {
			if strings.Contains(l, "session") {
				return false
			}
		}
		return true
	})
	selected(t, sim, "driver-earlyanswer")
	// On a folded line Left goes to the line above it in the tree.
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyLeft, 0)
	selected(t, sim, "driver-earlyanswer")
}

// A line with nothing to unfold does nothing on Right.
func TestRightOnALineWithNothingToUnfoldDoesNothing(t *testing.T) {
	h := traceHost([]readapi.Span{sp(w1Path, "system", sid(1), "", otlp.TaskSpanName, 0, 100)})
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "worker")
	selected(t, sim, "worker")
	key(sim, tcell.KeyRight, 0)
	time.Sleep(200 * time.Millisecond)
	selected(t, sim, "worker")
	if got := h.follows(); len(got) != 0 {
		t.Errorf("Follow after a Right on a line with nothing to unfold: %q", got)
	}
}

// The view never follows the path of a realm or "/", also when the view of
// a span at such a path opens. The span has what Trace says.
func TestTheViewNeverFollowsARealmOrTheRoot(t *testing.T) {
	spans := []readapi.Span{
		sp("/", "system", sid(1), "", "sealab.task/Spawn", 0, 200),
		sp("/r", "system", sid(2), sid(1), "realm call", 10, 100),
		sp("/r/d", "system", sid(3), sid(2), otlp.TaskSpanName, 20, 100),
	}
	spans[1].Facts = map[string]string{"gen_ai.system": "anthropic"}
	spans[1].Links = []readapi.Link{{TraceID: traceID, SpanID: sid(77)}}
	h := traceHost(spans)
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "sealab.task/Spawn")
	// The line at "/" unfolds too, with no Follow.
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "realm call")
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "realm call")
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "span realm call", "1 of 1")
	wait(t, sim, "path", "/r")
	wait(t, sim, "gen_ai.system = anthropic")
	wait(t, sim, sid(77))
	key(sim, tcell.KeyEscape, 0)
	selected(t, sim, "realm call")
	time.Sleep(200 * time.Millisecond)
	if got := h.follows(); len(got) != 0 {
		t.Errorf("a Follow of %q", got)
	}
}

// A ring of two spans, a span that is its own parent and one id in two paths
// end, each span shows once.
func TestARingAndAnOwnParentEndOnTheScreen(t *testing.T) {
	spans := []readapi.Span{
		sp("/p", "task", sid(1), sid(2), "ring-a", 0, 10),
		sp("/p", "task", sid(2), sid(1), "ring-b", 1, 10),
		sp("/p", "task", sid(3), sid(3), "self", 2, 10),
		sp("/p", "task", sid(4), sid(3), "child", 2, 10),
		sp("/q", "task", sid(1), "", "other-path", 3, 10),
	}
	h := traceHost(spans)
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "5 spans")
	wait(t, sim, "ring-a", "+1")
	wait(t, sim, "self", "+1")
	wait(t, sim, "other-path")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "ring-b")
	for _, name := range []string{"ring-a", "ring-b", "self", "child", "other-path"} {
		n := 0
		for _, l := range text(sim) {
			if strings.Contains(l, name) {
				n++
			}
		}
		if n > 1 {
			t.Errorf("%s shows on %d lines", name, n)
		}
	}
}

// A trace of 1,001 spans arrives in two parts, read by the cursor of the
// first.
func TestATraceOfMoreThanOnePartIsReadByItsCursor(t *testing.T) {
	var spans []readapi.Span
	for i := range 1001 {
		spans = append(spans, sp("/p", "task", sid(i+1), "", "span", i, 1))
	}
	h := traceHost(spans)
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "1001 spans")
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.traced) < 2 || h.traced[0].Cursor != "" || h.traced[1].Cursor != "1000" || h.traced[0].TraceID != traceID {
		t.Errorf("Trace was called with %+v", h.traced)
	}
}

// A trace of more than 10,000 spans shows the first 10,000 and says so.
func TestATraceOfMoreThanTheBoundSaysSo(t *testing.T) {
	var spans []readapi.Span
	for i := range maxTraceSpans + 1 {
		spans = append(spans, sp("/p", "task", sid(i+1), "", "span", i, 1))
	}
	h := traceHost(spans)
	sim, _ := traceScreen(t, serveHost(t, h), 200, 30, "")
	wait(t, sim, "first 10000 spans")
}

// An orphan stands below the life of its task. A tool that comes before its
// turn moves below the turn when the turn comes, and the selection stays on
// it.
func TestAToolBeforeItsTurnMovesBelowTheTurnAndStaysSelected(t *testing.T) {
	life := sp(w1Path, "system", sid(1), "", otlp.TaskSpanName, 0, 0)
	life.Open = true
	tool := sp(w1Path, "task", sid(3), sid(2), "tool", 20, 5)
	h := traceHost([]readapi.Span{life, tool})
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "worker", "open")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "  tool")
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "tool")
	turn := sp(w1Path, "task", sid(2), sid(1), "turn", 10, 100)
	setSpans(h, []readapi.Span{life, turn, tool})
	wait(t, sim, "  turn › tool")
	selected(t, sim, "turn › tool")
}

// An open task's bar reaches the right edge of the bar.
func TestAnOpenTasksBarReachesTheRightEdge(t *testing.T) {
	life := sp(w1Path, "system", sid(1), "", otlp.TaskSpanName, 0, 0)
	life.Open = true
	closed := sp(w2Path, "system", sid(2), "", otlp.TaskSpanName, 0, 100)
	h := traceHost([]readapi.Span{life, closed})
	sim, _ := traceScreen(t, serveHost(t, h), 100, 30, "")
	open := wait(t, sim, "worker", "open")
	if !regexp.MustCompile(`█\|`).MatchString(open) {
		t.Errorf("the bar of an open task does not reach the edge: %q", open)
	}
	ended := wait(t, sim, "reviewer")
	if regexp.MustCompile(`█\|`).MatchString(ended) {
		t.Errorf("the bar of a span that ended reaches the edge: %q", ended)
	}
}

// A trace with an open span reads the trace and the lists again, and one with
// none reads no more.
func TestATraceReadsAgainWhileASpanIsOpen(t *testing.T) {
	life := sp(w1Path, "system", sid(1), "", otlp.TaskSpanName, 0, 0)
	life.Open = true
	h := traceHost([]readapi.Span{life})
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "worker")
	count := func() int { h.mu.Lock(); defer h.mu.Unlock(); return len(h.traced) }
	waitFor(t, "a third read", func() bool { return count() >= 3 })
	life.Open, life.DurationNS = false, 1e8
	setSpans(h, []readapi.Span{life})
	wait(t, sim, "0.1s")
	time.Sleep(300 * time.Millisecond)
	n := count()
	time.Sleep(300 * time.Millisecond)
	if got := count(); got != n {
		t.Errorf("Trace was read %d times after the last span ended", got-n)
	}
}

// --span selects a span deep in a folded task, with the lines above it
// unfolded, and says so when the trace holds none.
func TestSpanStartsOnASpanDeepInAFoldedTask(t *testing.T) {
	h := traceHost(driverTrace())
	// The first tool of w2 has the id 120+3.
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, sid(10*2+103))
	wait(t, sim, "      tool")
	selected(t, sim, "      tool")
	for _, l := range text(sim) {
		if strings.Contains(l, "worker") && strings.Contains(l, "+4") {
			return
		}
	}
	t.Errorf("the task that is not above the span is not folded:\n%s", strings.Join(text(sim), "\n"))
}

func TestSpanThatTheTraceDoesNotHoldSaysSo(t *testing.T) {
	h := traceHost(driverTrace())
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, sid(999))
	wait(t, sim, "no span "+sid(999))
	wait(t, sim, "driver-earlyanswer", "+2")
}

// A narrow pane drops the bar first, then the count of the hidden spans,
// then the mark of an error, and cuts the name last.
func TestANarrowPaneDropsTheBarThenTheCountThenTheMark(t *testing.T) {
	in := driverTrace()
	in[len(in)-1].Error = true
	type shown struct{ bar, hid, mark bool }
	for width, want := range map[int]shown{140: {true, true, true}, 50: {true, true, true}, 45: {false, true, true}, 37: {false, false, true}, 32: {false, false, false}} {
		h := traceHost(in)
		sim, _ := traceScreen(t, serveHost(t, h), width, 30, "")
		wait(t, sim, "team   reviewer")
		var got shown
		for _, l := range text(sim) {
			if strings.Contains(l, "reviewer") {
				got = shown{strings.Contains(l, "|"), strings.Contains(l, "+4"), strings.Contains(l, "(err)")}
			}
		}
		if got != want {
			t.Errorf("width %d shows %+v, want %+v:\n%s", width, got, want, strings.Join(text(sim), "\n"))
		}
	}
}

// A pane of 30 columns has the realm, the name and the duration. A narrower one
// drops the realm, and then cuts the name.
func TestAPaneOf30ColumnsKeepsTheRealmAndTheDuration(t *testing.T) {
	sim, _ := traceScreen(t, serveHost(t, traceHost(driverTrace())), 30, 30, "")
	wait(t, sim, "team driver-earlyanswer 2.0s")
	wait(t, sim, "team   worker", "1.0s")
	screenLacks(t, sim, "|")
	sim, _ = traceScreen(t, serveHost(t, traceHost(driverTrace())), 20, 30, "")
	wait(t, sim, "║driver-early… 2.0s")
	wait(t, sim, "║  worker", "1.0s")
}

func TestAPaneOf5RowsShowsALineAndTheStatus(t *testing.T) {
	h := traceHost(driverTrace())
	sim, _ := traceScreen(t, serveHost(t, h), 140, 5, "")
	wait(t, sim, "driver-earlyanswer")
	wait(t, sim, "⏎ Span  o Task")
}

// The line of a task has the label that Trace gives, else the label of the
// lists, else its id: a task that is in no list has its label, and the label
// that Trace gives is the one that shows.
func TestTheLineOfATaskHasTheLabelThatTraceGives(t *testing.T) {
	spans := []readapi.Span{
		sp("/", "system", sid(1), "", "sealab.task/Spawn", 0, 200),
		sp("/r/gone", "system", sid(2), sid(1), otlp.TaskSpanName, 10, 100),
		sp("/r/d", "system", sid(3), sid(1), otlp.TaskSpanName, 20, 100),
		sp("/r/none", "system", sid(4), sid(1), otlp.TaskSpanName, 30, 100),
	}
	spans[1].Label = "removed-bot"
	spans[2].Label = "from-trace"
	h := traceHost(spans)
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "removed-bot")
	wait(t, sim, "from-trace")
	wait(t, sim, " none ")
	screenLacks(t, sim, "driver-earlyanswer")
	screenLacks(t, sim, " gone ")
}

// --span with the id of a call that started one task selects the line of that
// task, because the call has no line.
func TestSpanOfACallThatStartedOneTaskSelectsItsTask(t *testing.T) {
	h := traceHost(driverTrace())
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, sid(1))
	wait(t, sim, "driver-earlyanswer")
	selected(t, sim, "driver-earlyanswer")
	screenLacks(t, sim, "no span ")
}

// A duration of a minute or more has its hours, minutes and seconds, as Go
// writes it; a shorter one has seconds with one decimal, or milliseconds.
func TestTheDurationOfASpan(t *testing.T) {
	for _, c := range []struct {
		dur  time.Duration
		want string
	}{
		{52 * time.Millisecond, "52ms"},
		{100 * time.Millisecond, "0.1s"},
		{1640 * time.Millisecond, "1.6s"},
		{59940 * time.Millisecond, "59.9s"},
		{59960 * time.Millisecond, "1m0s"},
		{540300 * time.Millisecond, "9m0s"},
		{1951200 * time.Millisecond, "32m31s"},
		{2*time.Hour + 5*time.Second, "2h0m5s"},
	} {
		if got := (&traceView{}).durOf(&tspan{dur: c.dur}); got != c.want {
			t.Errorf("the duration %v shows as %q, want %q", c.dur, got, c.want)
		}
	}
	if got := (&traceView{}).durOf(&tspan{open: true}); got != "open" {
		t.Errorf("the duration of an open span shows as %q", got)
	}
}
