package top

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"sealab/internal/rex"
	"sealab/internal/telemetry/otlp"
	"sealab/internal/telemetry/readapi"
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

// A team's trace is one line with its +N. Right shows the tasks, Right on a
// task its turns and then its tools with their commands, and Left folds each
// of them, and the trace to its one line.
func TestATeamsTraceInTheViewOfTheHostIsOneLineThatUnfoldsAndFolds(t *testing.T) {
	traces := map[string][]readapi.Span{traceID: driverTrace()}
	h := realmHost(traces, exportLine(dPath, otlpSpan(traceID, sid(2), otlp.TaskSpanName)))
	h.byPath[w1Path] = []string{exportLine(w1Path, otlpSpan(traceID, sid(10+103), "tool", jsonAttr(toolAttr, "Bash"), jsonAttr(commandAttr, "ls -l")))}
	sim := hostScreen(t, h, 140, 30)
	wait(t, sim, clockMin(0), "sealab.task driver-earlyanswer team", "2.0s", "+12")
	screenLacks(t, sim, "worker")
	screenLacks(t, sim, "sealab.task/Spawn")
	selected(t, sim, "driver-earlyanswer")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "  sealab.task worker", "+4")
	wait(t, sim, "  sealab.task reviewer", "+4")
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "sealab.task worker")
	key(sim, tcell.KeyRight, 0)
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyRight, 0)
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "Bash: ls -l")
	// Only now did a Follow of a task's path start.
	if got := h.follows(); !contains(got, w1Path+" traces") || contains(got, dPath+" traces") {
		t.Errorf("Follow was called for %q", got)
	}
	key(sim, tcell.KeyHome, 0)
	selected(t, sim, "driver-earlyanswer")
	key(sim, tcell.KeyLeft, 0)
	key(sim, tcell.KeyLeft, 0)
	waitFor(t, "one line again", func() bool {
		return !strings.Contains(strings.Join(text(sim), "\n"), "worker")
	})
	wait(t, sim, "driver-earlyanswer", "+12")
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
	wait(t, sim, "the newest 200 of 201 traces")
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
	wait(t, sim, "sealab.task lead team")
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, in := range h.traced {
		if in.Path != "/rrrr0001" {
			t.Errorf("Trace was called with the path %q", in.Path)
		}
	}
}

// A trace with no task has the line of its first span, and a realm with one
// trace opens it, by the rule of one line.
func TestARealmWithOneTraceOpensIt(t *testing.T) {
	traces := map[string][]readapi.Span{traceA: agentTrace(leadPath, 0, 1, false)}
	h := tracesHost(traces)
	h.realmShow = teamRealm
	h.byPath = map[string][]string{"/rrrr0001": {exportLine(leadPath, otlpSpan(traceA, sid(1), otlp.TaskSpanName))}}
	sim, _ := sizedView(t, serveHost(t, h), rex.View{Kind: rex.Realm, ID: "rrrr0001"}, 140, 30)
	wait(t, sim, "sealab.task lead team")
	wait(t, sim, "  session")
	wait(t, sim, "    turn")
	wait(t, sim, "      claude_code.llm_request")
	wait(t, sim, "      claude_code.tool")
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

// Enter opens the view of the span of the line, and o on a line of a trace,
// and on a span in it, opens the trace at that span.
func TestEnterAndOOnATraceLineOpenTheSpanAndTheTrace(t *testing.T) {
	traces := map[string][]readapi.Span{traceID: driverTrace()}
	h := realmHost(traces, exportLine(dPath, otlpSpan(traceID, sid(2), otlp.TaskSpanName)))
	sim, s, socket := withRex(t, h, rex.View{Kind: rex.Host})
	wait(t, sim, "driver-earlyanswer", "+12")
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s, openView(socket, "below", ownBlock, rex.View{Kind: rex.Span, ID: traceID, Span: sid(2)}))
	rune_(sim, 'o')
	callsAre(t, s,
		openView(socket, "below", ownBlock, rex.View{Kind: rex.Span, ID: traceID, Span: sid(2)}),
		openView(socket, "below", pane(1), rex.View{Kind: rex.Trace, ID: traceID, Span: sid(2)}))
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
	wait(t, sim, "sealab.task lead team")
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
			wait(t, sim, "sealab view "+map[string]string{rex.Task: "task", rex.Host: "realm", rex.Realm: "realm"}[v.Kind])
			wait(t, sim, "tool")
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
	wait(t, sim, "no spans: the read service gives a task its own calls and spans alone")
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
	wait(t, sim, "sealab view realm")
	close(h.feed)
	wait(t, sim, "the Follow of the exports of this path ended; it starts again in 1s")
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
	wait(t, sim, "the last read failed")
	h.mu.Lock()
	h.failTrace = false
	h.mu.Unlock()
	wait(t, sim, "job-0")
	wait(t, sim, "job-1")
	screenLacks(t, sim, "the last read failed")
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
	wait(t, sim, "the newest 200 of 202 traces")
	wait(t, sim, "job-201")
	key(sim, tcell.KeyHome, 0)
	wait(t, sim, "job-0", "open")
	screenLacks(t, sim, "job-1 ")
}
