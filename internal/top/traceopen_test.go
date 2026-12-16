package top

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"sealab/internal/rex"
	"sealab/internal/rex/rextest"
	"sealab/internal/telemetry/otlp"
	"sealab/internal/telemetry/readapi"
)

func strAttr(k, v string) string {
	return `{"key":"` + k + `","value":{"stringValue":"` + v + `"}}`
}

// otlpSpan is a span of an export with the trace and the span ids that the
// test gives.
func otlpSpan(trace, id, name string, attrs ...string) string {
	return `{"traceId":"` + trace + `","spanId":"` + id + `","name":"` + name + `","startTimeUnixNano":"1797249600000000000","endTimeUnixNano":"1797249601000000000","attributes":[` + strings.Join(attrs, ",") + `]}`
}

// The attributes come from Follow of the task's path: a tool's name shows
// after the span's name, and the detail holds the attributes.
func TestTheAttributesComeFromFollowOfTheTasksPath(t *testing.T) {
	h := traceHost(driverTrace())
	h.byPath = map[string][]string{dPath: {exportLine(dPath, otlpSpan(traceID, sid(3), "session", strAttr(toolAttr, "Bash"), strAttr("x.y", "hello")))}}
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "sealab.task driver-earlyanswer")
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "session Bash")
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "session Bash")
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "x.y = hello")
	wait(t, sim, "span 3 of 5")
	if got := h.follows(); !reflect.DeepEqual(got, []string{dPath + " traces"}) {
		t.Errorf("Follow was called for %q", got)
	}
}

// A Follow of a task that ended ends at the first line that says that the
// call lives, and the span that the export does not hold says that the store
// no longer holds its attributes. The Follow starts no more.
func TestAFollowOfAnEndedTaskEndsAndAMissingSpanSaysSo(t *testing.T) {
	old := retryFirst
	retryFirst = 50 * time.Millisecond
	t.Cleanup(func() { retryFirst = old })
	h := traceHost(driverTrace())
	h.byPath = map[string][]string{w2Path: {exportLine(w2Path, otlpSpan(traceID, sid(20+101), "session", strAttr("x.y", "kept"))), `{}`}}
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "sealab.task reviewer")
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "sealab.task reviewer")
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "the store no longer holds the attributes of this span")
	time.Sleep(500 * time.Millisecond)
	if got := h.follows(); !reflect.DeepEqual(got, []string{w2Path + " traces"}) {
		t.Errorf("Follow was called for %q", got)
	}
}

// At most 8 calls of Follow run at once: the others wait.
func TestAtMostEightFollowsRunAtOnce(t *testing.T) {
	var spans []readapi.Span
	tasks := `{"tasks":[`
	for i := range 10 {
		id := "t" + string(rune('0'+i))
		if i > 0 {
			tasks += ","
		}
		tasks += `{"id":"` + id + `","realm":"team","state":"running"}`
		spans = append(spans,
			sp("/r/"+id, "system", sid(i*10+1), "", otlp.TaskSpanName, i, 100),
			sp("/r/"+id, "task", sid(i*10+2), sid(i*10+1), "session", i, 10))
	}
	h := traceHost(spans)
	h.tasks = tasks + `]}`
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "sealab.task t9")
	for range 10 {
		key(sim, tcell.KeyRight, 0)
		key(sim, tcell.KeyDown, 0)
		key(sim, tcell.KeyDown, 0)
	}
	waitFor(t, "eight calls", func() bool { return len(h.follows()) == 8 })
	time.Sleep(300 * time.Millisecond)
	if got := len(h.follows()); got != 8 {
		t.Errorf("%d calls of Follow run at once, want 8", got)
	}
}

// o on a span in the stream opens its trace with that span selected, with
// the whole arguments of rex.
func TestOOnASpanOpensItsTraceInANewPane(t *testing.T) {
	h := teamHost()
	h.byPath = nil
	s := rextest.New(t, "")
	socket := serveHost(t, h)
	sim, _ := sizedView(t, socket, rex.View{Kind: rex.Host}, 140, 30, WithRex(stubRex(t, s, socket)))
	wait(t, sim, "stream of TOTAL")
	h.feed <- exportLine("/rrrr0003/tttt0004", otlpSpan(traceID, sid(3), "first"), otlpSpan(traceID, sid(4), "second"))
	wait(t, sim, "second")
	clickOn(t, sim, "second")
	rune_(sim, 'o')
	waitFor(t, "the call", func() bool { return len(s.Calls()) == 1 })
	want := openView(socket, "below", ownBlock, rex.View{Kind: rex.Trace, ID: traceID, Span: sid(4)})
	if got := s.Calls()[0]; !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
	// In the detail, o does the same, and a second open gives the focus.
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "span 2 of 2")
	rune_(sim, 'o')
	waitFor(t, "the second call", func() bool { return len(s.Calls()) == 2 })
	if got, want := s.Calls()[1], []string{"block", "focus", pane(1)}; !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
}

// A trace id that is no id reaches no argument of rex, and the status says why.
func TestATraceIdOfASenderReachesNoArgumentOfRex(t *testing.T) {
	h := teamHost()
	s := rextest.New(t, "")
	socket := serveHost(t, h)
	sim, _ := sizedView(t, socket, rex.View{Kind: rex.Host}, 160, 30, WithRex(stubRex(t, s, socket)))
	wait(t, sim, "stream of TOTAL")
	h.feed <- exportLine("/rrrr0003/tttt0004",
		otlpSpan("--x", sid(3), "option"),
		otlpSpan(traceID[:31], sid(4), "short"),
		otlpSpan(traceID, sid(5)[:15], "shortspan"),
		otlpSpan(strings.Repeat("0", 32), sid(6), "zeros"))
	wait(t, sim, "zeros")
	for _, name := range []string{"option", "short", "shortspan", "zeros"} {
		clickOn(t, sim, name)
		rune_(sim, 'o')
		wait(t, sim, "o opens no trace")
	}
	// A line that is no span says so.
	h.mu.Lock()
	close(h.feed)
	h.mu.Unlock()
	time.Sleep(200 * time.Millisecond)
	if n := len(s.Calls()); n != 0 {
		t.Errorf("rex got %d calls: %q", n, s.Calls())
	}
}

// o on the line of a task in a trace opens the view of that task in a new
// pane; on another line it opens nothing and the status says why.
func TestOOnATaskInATraceOpensTheTask(t *testing.T) {
	h := traceHost(driverTrace())
	s := rextest.New(t, "")
	socket := serveHost(t, h)
	sim, _ := traceScreen(t, socket, 140, 30, "", WithRex(stubRex(t, s, socket)))
	wait(t, sim, "sealab.task/Spawn")
	rune_(sim, 'o')
	wait(t, sim, "this line is no task")
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "sealab.task driver-earlyanswer")
	rune_(sim, 'o')
	waitFor(t, "the call", func() bool { return len(s.Calls()) == 1 })
	if got, want := s.Calls()[0], open(socket, "below", ownBlock, "d"); !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
	if n := len(s.Calls()); n != 1 {
		t.Errorf("rex got %d calls", n)
	}
}

// With no Rex: the tree, a view of a task, its trace from a span of its
// stream, the view of a task from there, and Esc three times gives each
// view back as it was.
func TestWithNoRexTheViewsGoDeepAndEscGivesEachBack(t *testing.T) {
	h := traceHost(driverTrace())
	h.show = running
	h.byPath = map[string][]string{dPath: {exportLine(dPath, otlpSpan(traceID, sid(3), "session"))}}
	socket := serveHost(t, h)
	sim, _ := screen(t, socket)
	wait(t, sim, "d driver-earlyanswer")
	clickOn(t, sim, "d driver-earlyanswer")
	rune_(sim, 'o')
	wait(t, sim, "stream of d driver-earlyanswer")
	wait(t, sim, "session")
	rune_(sim, 'o')
	wait(t, sim, "trace "+traceID)
	selected(t, sim, "session")
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "sealab.task worker")
	rune_(sim, 'o')
	wait(t, sim, "stream of w1 worker")
	key(sim, tcell.KeyEscape, 0)
	wait(t, sim, "trace "+traceID)
	selected(t, sim, "sealab.task worker")
	key(sim, tcell.KeyEscape, 0)
	wait(t, sim, "stream of d driver-earlyanswer")
	selected(t, sim, "session")
	key(sim, tcell.KeyEscape, 0)
	wait(t, sim, "realms and tasks")
	selected(t, sim, "d driver-earlyanswer")
}

// Enter and a double click show the detail of a span of the trace, with the
// keys of the stream; the second of two quick clicks on two lines selects its
// line and opens nothing.
func TestTheDetailOfASpanOfATrace(t *testing.T) {
	h := traceHost(driverTrace())
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "sealab.task worker")
	clickOn(t, sim, "sealab.task/Spawn")
	clickOn(t, sim, "sealab.task worker")
	time.Sleep(300 * time.Millisecond)
	screenLacks(t, sim, "span 1 of")
	selected(t, sim, "sealab.task worker")
	time.Sleep(600 * time.Millisecond)
	clickOn(t, sim, "sealab.task worker")
	clickOn(t, sim, "sealab.task worker")
	wait(t, sim, "span 3 of 4")
	wait(t, sim, "path", w1Path)
	key(sim, tcell.KeyLeft, 0)
	wait(t, sim, "span 2 of 4")
	key(sim, tcell.KeyRight, 0)
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "span 4 of 4")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "span 4 of 4")
	key(sim, tcell.KeyEscape, 0)
	selected(t, sim, "sealab.task reviewer")
}

// A task that the lists no longer hold has the attributes of its spans from
// Follow of its path, and the Follow of it ends when it has them.
func TestARemovedTasksAttributesComeFromFollow(t *testing.T) {
	h := traceHost(driverTrace())
	h.tasks = `{"tasks":[{"id":"d","realm":"team","label":"driver-earlyanswer","state":"running"}]}`
	h.byPath = map[string][]string{w2Path: {exportLine(w2Path, otlpSpan(traceID, sid(20+101), "session", strAttr("x.y", "kept")))}}
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "sealab.task d")
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "sealab.task")
	key(sim, tcell.KeyRight, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "session")
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "x.y = kept")
	if got := h.follows(); !reflect.DeepEqual(got, []string{w2Path + " traces"}) {
		t.Errorf("Follow was called for %q", got)
	}
}

// The detail keeps the attributes of a span to the bound of the detail of a
// stream, 32 KiB, and not less.
func TestTheDetailOfATraceKeepsTheStreamsBound(t *testing.T) {
	var attrs []string
	for i := range 6 {
		attrs = append(attrs, strAttr("k"+strconv.Itoa(i), strings.Repeat("x", 3000)+strconv.Itoa(i)))
	}
	h := traceHost(driverTrace())
	h.byPath = map[string][]string{dPath: {exportLine(dPath, otlpSpan(traceID, sid(3), "session", attrs...))}}
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "sealab.task driver-earlyanswer")
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyRight, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "session")
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "k0 = ")
	tail := func() bool {
		for _, l := range text(sim) {
			if strings.Contains(l, "k5") {
				return true
			}
		}
		return false
	}
	for range 40 {
		if tail() {
			return
		}
		key(sim, tcell.KeyPgDn, 0)
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("the detail lacks the sixth attribute, 18 KB in")
}

// A Trace that fails keeps the tree and says so in the line of status.
func TestAFailedReadOfTheTraceKeepsTheTree(t *testing.T) {
	life := sp(w1Path, "system", sid(1), "", otlp.TaskSpanName, 0, 0)
	life.Open = true
	h := traceHost([]readapi.Span{life})
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "sealab.task worker")
	h.mu.Lock()
	h.failTrace = true
	h.mu.Unlock()
	wait(t, sim, "the last read failed")
	wait(t, sim, "sealab.task worker")
}

// A Follow of a task that runs goes on, and starts again after a cut from the
// cursor of its last line.
func TestAFollowOfARunningTaskStartsAgainAfterACut(t *testing.T) {
	old := retryFirst
	retryFirst = 50 * time.Millisecond
	t.Cleanup(func() { retryFirst = old })
	h := traceHost(driverTrace())
	h.byPath = map[string][]string{w1Path: {exportLine(w1Path, otlpSpan(traceID, sid(10+101), "session", strAttr("x.y", "kept")))}}
	close(h.feed)
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "sealab.task worker")
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyRight, 0)
	waitFor(t, "a second Follow from the cursor", func() bool {
		c := h.cursors()
		return len(c) >= 2 && c[0] == "" && c[1] == "c"
	})
}

// A detail stays on its span when a read puts a span above it.
func TestTheDetailStaysOnItsSpanAcrossARead(t *testing.T) {
	life := sp(w1Path, "system", sid(1), "", otlp.TaskSpanName, 10, 0)
	life.Open = true
	child := sp(w1Path, "task", sid(2), sid(1), "session", 20, 10)
	h := traceHost([]readapi.Span{life, child})
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "sealab.task worker")
	key(sim, tcell.KeyRight, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "session")
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "span 2 of 2")
	setSpans(h, []readapi.Span{sp("/", "system", sid(9), "", "sealab.task/Spawn", 0, 5), life, child})
	wait(t, sim, "span 3 of 3")
	wait(t, sim, "span       "+sid(2))
}
