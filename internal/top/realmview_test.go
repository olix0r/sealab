package top

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// clockMin is the time of a span that starts ms after noon, as a line of the
// view of a realm shows it.
func clockMin(ms int) string {
	at := noon.Add(time.Duration(ms) * time.Millisecond).Local()
	if at.Format("01-02") != time.Now().Format("01-02") {
		return at.Format("01-02 15:04")
	}
	return at.Format("15:04")
}

// jobs is n traces of one span each, job-0 the oldest, and the last open when
// open is true. A trace is the id of 32 digits that its number makes.
func jobs(n int, open bool) (map[string][]readapi.Span, []string) {
	traces := map[string][]readapi.Span{}
	var lines []string
	for i := range n {
		id := fmt.Sprintf("%032x", i+1)
		s := sp("/x", "task", sid(i+1), "", fmt.Sprintf("job-%d", i), i*60000, 100)
		s.Open = open && i == n-1
		traces[id] = []readapi.Span{s}
		lines = append(lines, exportLine("/x", otlpSpan(id, sid(i+1), fmt.Sprintf("job-%d", i))))
	}
	return traces, lines
}

// realmHost is a host with the tasks d, w1 and w2 of driverTrace, whose Trace
// gives the spans by trace, and whose Follow of "/" gives the lines.
func realmHost(traces map[string][]readapi.Span, lines ...string) *host {
	h := tracesHost(traces)
	h.realms = `{"realms":[{"id":"r","name":"team"}]}`
	h.tasks = teamTasks
	h.byPath = map[string][]string{"/": lines}
	return h
}

func hostScreen(t *testing.T, h *host, w, rows int, opts ...Option) tcell.SimulationScreen {
	t.Helper()
	sim, _ := sizedView(t, serveHost(t, h), rex.View{Kind: rex.Host}, w, rows, opts...)
	return sim
}

// A team's trace is one line with its +N. Right shows the tasks, and Left
// folds them to the one line. A task is the end of this tree: Right on it
// shows no turn and starts no Follow, and its view has the spans.
func TestATeamsTraceInTheViewOfTheHostUnfoldsToItsTasksAlone(t *testing.T) {
	// A view of two traces opens none by itself.
	traces, lines := jobs(1, false)
	traces[traceID] = driverTrace()
	h := realmHost(traces, append(lines, exportLine(dPath, otlpSpan(traceID, sid(2), otlp.TaskSpanName)))...)
	sim := hostScreen(t, h, 140, 30)
	wait(t, sim, "job-0")
	wait(t, sim, clockMin(0), "team driver-earlyanswer", "2.0s", "+12")
	screenLacks(t, sim, "worker")
	screenLacks(t, sim, "sealab.task/Spawn")
	clickOn(t, sim, "driver-earlyanswer")
	selected(t, sim, "driver-earlyanswer")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "  worker", "+4")
	wait(t, sim, "  reviewer", "+4")
	before := text(sim)
	key(sim, tcell.KeyRight, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "worker")
	key(sim, tcell.KeyRight, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "reviewer")
	if got := text(sim); !reflect.DeepEqual(got, before) {
		t.Errorf("Right on a task changed the lines:\n%s\nbefore:\n%s", strings.Join(got, "\n"), strings.Join(before, "\n"))
	}
	if got := h.follows(); len(got) != 1 || got[0] != "/ traces" {
		t.Errorf("Follow was called for %q", got)
	}
	clickOn(t, sim, "driver-earlyanswer")
	selected(t, sim, "driver-earlyanswer")
	key(sim, tcell.KeyLeft, 0)
	waitFor(t, "one line again", func() bool {
		return !strings.Contains(strings.Join(text(sim), "\n"), "worker")
	})
	wait(t, sim, "driver-earlyanswer", "+12")
}

// Two traces that use the same ids are apart: a sender chooses its ids, and a
// span stands below no span, and no task, of another trace.
func TestASpanStandsBelowNoSpanOfAnotherTrace(t *testing.T) {
	life := sp("/a", "system", sid(1), "", otlp.TaskSpanName, 0, 100)
	tr := buildForest([]tracePart{
		{traceA, []readapi.Span{life}},
		{traceB, []readapi.Span{sp("/b", "task", sid(2), sid(1), "other", 10, 10), sp("/a", "task", sid(3), "", "later", 20, 10)}},
	})
	if len(tr.roots) != 3 {
		t.Errorf("%d spans stand at the left edge, want 3", len(tr.roots))
	}
	tr = buildForest([]tracePart{{traceA, []readapi.Span{life}}, {traceB, []readapi.Span{life}}})
	if len(tr.roots) != 2 {
		t.Errorf("two traces with the same span have %d lines, want 2", len(tr.roots))
	}
}

// Two traces whose first spans have the same path and the same id have a line
// each in the view of the host.
func TestTwoTracesWithTheSameSpanHaveALineEach(t *testing.T) {
	traces := map[string][]readapi.Span{
		traceA: {sp("/x", "task", sid(1), "", "one", 0, 100)},
		traceB: {sp("/x", "task", sid(1), "", "two", 60000, 100)},
	}
	sim := hostScreen(t, realmHost(traces, exportLine("/x", otlpSpan(traceA, sid(1), "one")), exportLine("/x", otlpSpan(traceB, sid(1), "two"))), 140, 30)
	wait(t, sim, "2 traces")
	wait(t, sim, " one ")
	wait(t, sim, " two ")
}

// A person who folds the one trace of a view before the view opens it by
// itself has the last word: the trace stays folded.
func TestAViewDoesNotOpenATraceThatAPersonFolded(t *testing.T) {
	h := realmHost(map[string][]readapi.Span{traceID: driverTrace()},
		exportLine(dPath, otlpSpan(traceID, sid(2), otlp.TaskSpanName)), exportLine("/x", otlpSpan(traceA, sid(900), "gone")))
	// The view waits while the read of a second trace fails. Then the service
	// holds no such trace, and the view has one.
	h.failTraces = map[string]bool{traceA: true}
	sim := hostScreen(t, h, 140, 30)
	wait(t, sim, "driver-earlyanswer", "+12")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "  worker", "+4")
	key(sim, tcell.KeyHome, 0)
	selected(t, sim, "driver-earlyanswer")
	key(sim, tcell.KeyLeft, 0)
	wait(t, sim, "driver-earlyanswer", "+12")
	wait(t, sim, "read failed: ")
	h.mu.Lock()
	h.failTraces = nil
	h.mu.Unlock()
	wait(t, sim, "1 trace")
	time.Sleep(10 * drawEvery)
	wait(t, sim, "team driver-earlyanswer", "+12")
	screenLacks(t, sim, "worker")
}

func contains(list []string, x string) bool {
	for _, l := range list {
		if l == x {
			return true
		}
	}
	return false
}

// Two traces, one that runs: the newest is last and selected, the view
// follows a third that comes, and it does not move when another line is
// selected.
func TestTheViewOfTheHostKeepsTheNewestTraceLastAndFollowsIt(t *testing.T) {
	traces, lines := jobs(2, true)
	h := realmHost(traces, lines...)
	sim := hostScreen(t, h, 140, 30)
	wait(t, sim, "job-0", "0.1s")
	wait(t, sim, "job-1", "open")
	selected(t, sim, "job-1")
	var order []string
	for _, l := range text(sim) {
		if strings.Contains(l, "job-") {
			order = append(order, l)
		}
	}
	if len(order) != 2 || !strings.Contains(order[0], "job-0") || !strings.Contains(order[1], "job-1") {
		t.Errorf("the traces are not in the order of their starts: %q", order)
	}
	third, more := jobs(3, true)
	h.mu.Lock()
	for id, s := range third {
		traces[id] = s
	}
	h.mu.Unlock()
	h.feed <- more[2]
	wait(t, sim, "job-2")
	selected(t, sim, "job-2")
	key(sim, tcell.KeyUp, 0)
	selected(t, sim, "job-1")
	fourth, more := jobs(4, true)
	h.mu.Lock()
	for id, s := range fourth {
		traces[id] = s
	}
	h.mu.Unlock()
	h.feed <- more[3]
	wait(t, sim, "job-3")
	time.Sleep(200 * time.Millisecond)
	selected(t, sim, "job-1")
}

// With 30 folded traces of which one runs, no trace that ended is read again,
// the one that runs is, and no Follow is of a task's path.
func TestAFoldedTraceThatEndedIsReadOnce(t *testing.T) {
	traces, lines := jobs(30, true)
	h := realmHost(traces, lines...)
	sim := hostScreen(t, h, 140, 40)
	wait(t, sim, "job-29", "open")
	reads := func() map[string]int {
		h.mu.Lock()
		defer h.mu.Unlock()
		m := map[string]int{}
		for _, in := range h.traced {
			m[in.TraceID]++
		}
		return m
	}
	last := fmt.Sprintf("%032x", 30)
	waitFor(t, "the trace that runs is read again", func() bool { return reads()[last] >= 3 })
	for id, n := range reads() {
		if id != last && n != 1 {
			t.Errorf("the trace %s was read %d times, want 1", id, n)
		}
	}
	for _, f := range h.follows() {
		if f != "/ traces" {
			t.Errorf("Follow was called for %q", f)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, in := range h.traced {
		if in.Path != "/" {
			t.Errorf("Trace was called with the path %q", in.Path)
		}
	}
}

// 201 traces: the view holds the newest 200, says so, and reads the oldest
// not at all.
func TestTheViewOfTheHostHoldsTheNewest200Traces(t *testing.T) {
	traces, lines := jobs(201, false)
	h := realmHost(traces, lines...)
	sim := hostScreen(t, h, 140, 30)
	wait(t, sim, "job-200")
	wait(t, sim, "newest 200 of 201 traces")
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, in := range h.traced {
		if in.TraceID == fmt.Sprintf("%032x", 1) {
			t.Error("the oldest trace was read")
		}
	}
}

// A trace that the service no longer holds has no line, and the other traces
// show.
func TestATraceThatTheServiceNoLongerHoldsHasNoLine(t *testing.T) {
	traces, lines := jobs(2, false)
	delete(traces, fmt.Sprintf("%032x", 1))
	h := realmHost(traces, lines...)
	sim := hostScreen(t, h, 140, 30)
	wait(t, sim, "job-1")
	wait(t, sim, "1 trace")
	screenLacks(t, sim, "job-0")
}

// A trace of which the caller reads a part has the line of that part, and
// +N counts the spans of the part alone.
func TestATraceThatTheCallerReadsAPartOfCountsThePart(t *testing.T) {
	spans := agentTrace(leadPath, 0, 1, false)
	spans = append(spans, sp("/rrrr0002/elsewhere", "task", sid(900), "", "not-here", 0, 10))
	traces := map[string][]readapi.Span{traceA: spans}
	h := tracesHost(traces)
	h.realmShow = teamRealm
	h.byPath = map[string][]string{"/rrrr0001": {exportLine(leadPath, otlpSpan(traceA, sid(1), otlp.TaskSpanName))}}
	sim, _ := sizedView(t, serveHost(t, h), rex.View{Kind: rex.Realm, ID: "rrrr0001"}, 140, 30)
	wait(t, sim, "team lead")
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, in := range h.traced {
		if in.Path != "/rrrr0001" {
			t.Errorf("Trace was called with the path %q", in.Path)
		}
	}
}

// A view with one trace opens it: it shows the tasks of the trace, and no
// turn.
func TestAViewWithOneTraceShowsItsTasks(t *testing.T) {
	h := realmHost(map[string][]readapi.Span{traceID: driverTrace()}, exportLine(dPath, otlpSpan(traceID, sid(2), otlp.TaskSpanName)))
	sim := hostScreen(t, h, 140, 30)
	wait(t, sim, "driver-earlyanswer", "+2")
	wait(t, sim, "  worker", "+4")
	wait(t, sim, "  reviewer", "+4")
	screenLacks(t, sim, "session")
}

// When a line is of another day than today, each line has the day too.
func TestWhenALineIsOfAnotherDayEachLineHasTheDay(t *testing.T) {
	now := time.Now()
	old := now.Add(-72 * time.Hour)
	s := sp("/x", "task", sid(1), "", "old-job", 0, 100)
	s.Start = old.UTC().Format(time.RFC3339Nano)
	n := sp("/x", "task", sid(2), "", "new-job", 0, 100)
	n.Start = now.UTC().Format(time.RFC3339Nano)
	traces := map[string][]readapi.Span{traceA: {s}, traceB: {n}}
	h := realmHost(traces, exportLine("/x", otlpSpan(traceA, sid(1), "old-job")), exportLine("/x", otlpSpan(traceB, sid(2), "new-job")))
	sim := hostScreen(t, h, 140, 30)
	wait(t, sim, old.Local().Format("01-02 15:04"), "old-job")
	wait(t, sim, now.Local().Format("01-02 15:04"), "new-job")
}

// A view of a realm leads to a task or to a trace, and never to a span: Enter
// on the line of a task opens the view of the task, and o opens the trace at
// it. Enter on a task that the lists do not hold, or on a line that is no
// task's, opens the trace.
func TestEnterInTheViewOfTheHostOpensTheTaskAndOTheTrace(t *testing.T) {
	traces, lines := jobs(1, false)
	traces[traceID] = driverTrace()
	h := realmHost(traces, append(lines, exportLine(dPath, otlpSpan(traceID, sid(2), otlp.TaskSpanName)))...)
	h.tasks = `{"tasks":[{"id":"d","realm":"team","label":"driver-earlyanswer","state":"running"}]}`
	sim, s, socket := withRex(t, h, rex.View{Kind: rex.Host})
	wait(t, sim, "job-0")
	wait(t, sim, "driver-earlyanswer", "+12")
	wait(t, sim, realmKeysText)
	clickOn(t, sim, "driver-earlyanswer")
	selected(t, sim, "driver-earlyanswer")
	key(sim, tcell.KeyEnter, 0)
	want := [][]string{openView(socket, "below", ownBlock, rex.View{Kind: rex.Task, ID: "d"})}
	callsAre(t, s, want...)
	rune_(sim, 'o')
	want = append(want, openView(socket, "below", pane(1), rex.View{Kind: rex.Trace, ID: traceID, Span: sid(2)}))
	callsAre(t, s, want...)
	// t does the same as o: the trace has its pane, which gets the focus.
	rune_(sim, 't')
	want = append(want, focusOf(pane(2)))
	callsAre(t, s, want...)
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "  w1")
	clickOn(t, sim, "  w1")
	selected(t, sim, "w1")
	key(sim, tcell.KeyEnter, 0)
	want = append(want, openView(socket, "below", pane(2), rex.View{Kind: rex.Trace, ID: traceID, Span: sid(110)}))
	callsAre(t, s, want...)
	clickOn(t, sim, "job-0")
	selected(t, sim, "job-0")
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s, append(want, openView(socket, "below", pane(4), rex.View{Kind: rex.Trace, ID: fmt.Sprintf("%032x", 1), Span: sid(1)}))...)
}

// The view of the host starts a Follow of "/" with the last 1,000 exports.
func TestTheViewOfTheHostFollowsTheRootWithTheLast1000(t *testing.T) {
	traces, lines := jobs(1, false)
	h := realmHost(traces, lines...)
	sim := hostScreen(t, h, 140, 30)
	wait(t, sim, "job-0")
	if got := h.lasts(); len(got) != 1 || got[0] != maxExports {
		t.Errorf("Follow asked last %v, want %d", got, maxExports)
	}
}

// The tasks that the lists hold as running name traces that the view shows
// with no export.
func TestATraceOfARunningTaskShowsWithNoExport(t *testing.T) {
	traces := map[string][]readapi.Span{traceA: agentTrace(leadPath, 0, 1, true)}
	h := tracesHost(traces)
	h.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`"`, 1)
	sim, _ := sizedView(t, serveHost(t, h), rex.View{Kind: rex.Host}, 140, 30)
	wait(t, sim, "team lead")
}

// Each view at 44 columns and 18 rows, at 30 columns, and at 5 rows keeps a
// line and its status.
func TestTheViewsOfATaskAndOfARealmInSmallPanes(t *testing.T) {
	for _, size := range [][2]int{{44, 18}, {30, 30}, {140, 5}} {
		traces := map[string][]readapi.Span{traceA: agentTrace(leadPath, 0, 1, true)}
		h := tracesHost(traces)
		h.realmShow = teamRealm
		h.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`"`, 1)
		for _, v := range []rex.View{{Kind: rex.Task, ID: "tttt0001"}, {Kind: rex.Host}, {Kind: rex.Realm, ID: "rrrr0001"}} {
			sim, _ := sizedView(t, serveHost(t, h), v, size[0], size[1])
			wait(t, sim, "q Quit")
			if v.Kind != rex.Task && size[1] < smallRows {
				// What the realm holds shows first.
				rune_(sim, 't')
			}
			wait(t, sim, map[string]string{rex.Task: "tool", rex.Host: "lead", rex.Realm: "lead"}[v.Kind])
			for _, l := range text(sim) {
				if w := len([]rune(l)); w > size[0] {
					t.Errorf("%s at %dx%d: a line of %d characters: %q", v.Kind, size[0], size[1], w, l)
				}
			}
		}
	}
}

// At a task's socket the lists give a task but the caller's own no path, and
// Trace with no path would read the caller's own spans: the view of another
// task reads no Trace and says why it has no spans.
func TestTheViewOfAnotherTaskAtATasksSocketReadsNoTrace(t *testing.T) {
	traces := map[string][]readapi.Span{traceA: agentTrace(leadPath, 0, 1, true)}
	h := tracesHost(traces)
	h.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`"`, 1)
	h.self = "tttt0003"
	sim, _ := taskScreen(t, serveHost(t, h), "tttt0001")
	wait(t, sim, "the read service gives a task its own calls and spans alone")
	wantBar(t, sim, 140, taskKeysText, "no spans: the read service gives a task its own calls and spans alone")
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.traced) != 0 {
		t.Errorf("the view read Trace: %v", h.traced)
	}
}

// The Follow that names the traces of a realm says so when it ends, and starts
// again.
func TestTheFollowOfTheExportsOfARealmSaysItsOwnEnd(t *testing.T) {
	traces, _ := jobs(1, false)
	h := tracesHost(traces)
	h.realms = `{"realms":[{"id":"r","name":"team"}]}`
	sim := hostScreen(t, h, 140, 30)
	wait(t, sim, "⏎ Task  t Trace")
	close(h.feed)
	wait(t, sim, "Follow starts again")
	for _, l := range text(sim) {
		if strings.Contains(l, "stream of the attributes") {
			t.Errorf("a line of status names the attributes: %q", l)
		}
	}
}

// A trace whose read failed is read again, with no export that names it: a
// trace that ended has no other chance.
func TestATraceWhoseReadFailedIsReadAgain(t *testing.T) {
	traces, lines := jobs(2, false)
	h := realmHost(traces, lines...)
	h.failTrace = true
	sim := hostScreen(t, h, 140, 30)
	wait(t, sim, "read failed: ")
	h.mu.Lock()
	h.failTrace = false
	h.mu.Unlock()
	wait(t, sim, "job-0")
	wait(t, sim, "job-1")
	screenLacks(t, sim, "read failed: ")
}

// A trace that runs stays in the view when 200 newer ones come: it says what
// runs now.
func TestATraceThatRunsStaysAmong200NewerOnes(t *testing.T) {
	traces, lines := jobs(202, false)
	first := fmt.Sprintf("%032x", 1)
	traces[first][0].Open = true
	h := realmHost(traces, lines[:2]...)
	sim := hostScreen(t, h, 140, 30)
	wait(t, sim, "job-0", "open")
	wait(t, sim, "job-1")
	for _, l := range lines[2:] {
		h.feed <- l
	}
	wait(t, sim, "newest 200 of 202 traces")
	wait(t, sim, "job-201")
	key(sim, tcell.KeyHome, 0)
	wait(t, sim, "job-0", "open")
	screenLacks(t, sim, "job-1 ")
}
