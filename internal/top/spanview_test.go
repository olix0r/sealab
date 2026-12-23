package top

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// spanScreen runs the view of the span of the trace traceID on a screen of w
// by h.
func spanScreen(t *testing.T, socket string, w, h int, span string, opts ...Option) (tcell.SimulationScreen, <-chan error) {
	t.Helper()
	return sizedView(t, socket, rex.View{Kind: rex.Span, ID: traceID, Span: span}, w, h, opts...)
}

// threeTools is a task with a turn that has three tools, and a second root.
func threeTools() []readapi.Span {
	return []readapi.Span{
		sp("/", "system", sid(1), "", "root-a", 0, 500),
		sp("/", "system", sid(2), "", "root-b", 10, 500),
		sp(w1Path, "system", sid(10), sid(1), otlp.TaskSpanName, 20, 400),
		sp(w1Path, "task", sid(11), sid(10), "turn", 30, 300),
		sp(w1Path, "task", sid(12), sid(11), "tool-one", 40, 10),
		sp(w1Path, "task", sid(13), sid(11), "tool-two", 50, 10),
		sp(w1Path, "task", sid(14), sid(11), "tool-three", 60, 10),
	}
}

// The view fills the pane with the detail of the span, and the title has the
// name of the span and counts the spans with the same parent, in the order of
// the tree. Left and Right move, and do nothing at the first and at the last.
func TestTheViewOfASpanStepsAmongTheSpansOfOneParent(t *testing.T) {
	h := traceHost(threeTools())
	sim, _ := spanScreen(t, serveHost(t, h), 140, 30, sid(13))
	wait(t, sim, "span tool-two", "2 of 3")
	wait(t, sim, "span       "+sid(13))
	wait(t, sim, "path", w1Path)
	key(sim, tcell.KeyLeft, 0)
	wait(t, sim, "span tool-one", "1 of 3")
	wait(t, sim, "span       "+sid(12))
	key(sim, tcell.KeyLeft, 0)
	// A key that does nothing is followed by one that does something: the
	// view has taken the first by then.
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "span tool-two", "2 of 3")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "span tool-three", "3 of 3")
	key(sim, tcell.KeyRight, 0)
	key(sim, tcell.KeyLeft, 0)
	wait(t, sim, "span tool-two", "2 of 3")
	screenLacks(t, sim, "tool-three  ")
}

// A span with no parent in the trace has the other spans at the left edge for
// its siblings, as the tree has them.
func TestASpanWithNoParentHasTheRootsForSiblings(t *testing.T) {
	h := traceHost(threeTools())
	sim, _ := spanScreen(t, serveHost(t, h), 140, 30, sid(1))
	wait(t, sim, "span root-a", "1 of 2")
	key(sim, tcell.KeyLeft, 0)
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "span root-b", "2 of 2")
	key(sim, tcell.KeyRight, 0)
	key(sim, tcell.KeyLeft, 0)
	wait(t, sim, "span root-a", "1 of 2")
}

// With the same id in two paths, the view takes the span that "view trace
// --span" takes: the first of the answer of Trace.
func TestTheSpanOfAnIdInTwoPathsIsTheFirst(t *testing.T) {
	spans := []readapi.Span{
		sp("/q", "task", sid(5), "", "second-path", 5, 10),
		sp("/p", "task", sid(5), "", "first-path", 0, 10),
	}
	h := traceHost(spans)
	sim, _ := spanScreen(t, serveHost(t, h), 140, 30, sid(5))
	wait(t, sim, "span second-path")
	screenLacks(t, sim, "span first-path")
}

// Esc in a view with no view before it ends the program, and the line of
// status says so.
func TestEscInASpanWithNoViewBeforeEndsTheProgram(t *testing.T) {
	h := traceHost(threeTools())
	sim, done := spanScreen(t, serveHost(t, h), 140, 30, sid(13))
	wait(t, sim, "span tool-two")
	wait(t, sim, spanKeysText)
	key(sim, tcell.KeyEscape, 0)
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("the view ends with %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Esc does not end the view")
	}
}

// q ends the view too.
func TestQEndsASpanView(t *testing.T) {
	h := traceHost(threeTools())
	sim, done := spanScreen(t, serveHost(t, h), 140, 30, sid(13))
	wait(t, sim, "span tool-two")
	ends(t, sim, done)
}

// o opens the trace at the span that shows, in a new pane with Rex.
func TestOInASpanOpensTheTraceAtTheSpan(t *testing.T) {
	h := traceHost(threeTools())
	s := rextest.New(t, "")
	socket := serveHost(t, h)
	sim, _ := spanScreen(t, socket, 140, 30, sid(13), WithRex(stubRex(t, s, socket)))
	wait(t, sim, "span tool-two")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "span tool-three")
	rune_(sim, 'o')
	waitFor(t, "the call", func() bool { return len(s.Calls()) == 1 })
	want := openView(socket, "below", ownBlock, rex.View{Kind: rex.Trace, ID: traceID, Span: sid(14)})
	if got := s.Calls()[0]; !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
	// t does the same: the trace has its pane, which gets the focus.
	rune_(sim, 't')
	callsAre(t, s, want, focusOf(pane(1)))
}

// With no Rex, o opens the trace in place of the span, and Esc gives the span
// back.
func TestWithNoRexOInASpanOpensTheTraceAndEscGivesTheSpanBack(t *testing.T) {
	h := traceHost(threeTools())
	sim, _ := spanScreen(t, serveHost(t, h), 140, 30, sid(13))
	wait(t, sim, "span tool-two")
	rune_(sim, 'o')
	wait(t, sim, "trace "+traceID)
	selected(t, sim, "tool-two")
	key(sim, tcell.KeyEscape, 0)
	wait(t, sim, "span tool-two", "2 of 3")
}

// The view never follows the path of a realm or "/".
func TestASpanAtARealmOrTheRootStartsNoFollow(t *testing.T) {
	spans := []readapi.Span{
		sp("/", "system", sid(1), "", "at-root", 0, 200),
		sp("/r", "system", sid(2), "", "at-realm", 10, 100),
	}
	for _, id := range []string{sid(1), sid(2)} {
		h := traceHost(spans)
		sim, _ := spanScreen(t, serveHost(t, h), 140, 30, id)
		wait(t, sim, "span at-", " of 2")
		wait(t, sim, "span       "+id)
		time.Sleep(300 * time.Millisecond)
		if got := h.follows(); len(got) != 0 {
			t.Errorf("a Follow of %q for %s", got, id)
		}
	}
}

// The attributes of a task's span come by Follow of the task's path alone.
func TestASpanOfATaskReadsItsAttributesByFollowOfItsPath(t *testing.T) {
	h := traceHost(threeTools())
	h.byPath = map[string][]string{w1Path: {exportLine(w1Path, otlpSpan(traceID, sid(13), "tool-two", strAttr("x.y", "hello")))}}
	sim, _ := spanScreen(t, serveHost(t, h), 140, 30, sid(13))
	wait(t, sim, "x.y = hello")
	if got := h.follows(); !reflect.DeepEqual(got, []string{w1Path + " traces"}) {
		t.Errorf("Follow was called for %q", got)
	}
}

// An open span that ends while the view shows it shows its end, and the
// attributes that come after the end show, with the scroll kept.
func TestAnOpenSpanThatEndsKeepsItsScrollAndGetsItsAttributes(t *testing.T) {
	life := sp(w1Path, "task", sid(1), "", "session", 0, 0)
	life.Open = true
	life.Facts = map[string]string{}
	for i := range 30 {
		life.Facts["fact"+strconv.Itoa(100+i)] = "v"
	}
	h := traceHost([]readapi.Span{life})
	sim, _ := spanScreen(t, serveHost(t, h), 140, 12, sid(1))
	wait(t, sim, "span session", "1 of 1")
	wait(t, sim, "fact100 = v")
	screenLacks(t, sim, "duration   1")
	key(sim, tcell.KeyPgDn, 0)
	waitFor(t, "the scroll", func() bool {
		for _, l := range text(sim) {
			if strings.Contains(l, "span       "+sid(1)) {
				return false
			}
		}
		return true
	})
	ended := life
	ended.Open, ended.DurationNS = false, 1e8
	setSpans(h, []readapi.Span{ended})
	// The end shows in the top of the detail, and the pane stays scrolled
	// down: no line of the top shows until the view scrolls up.
	time.Sleep(300 * time.Millisecond)
	screenLacks(t, sim, "span       "+sid(1))
	// An export holds each fact that Trace gives.
	attrs := []string{strAttr("x.y", "after")}
	for i := range 30 {
		attrs = append(attrs, strAttr("fact"+strconv.Itoa(100+i), "v"))
	}
	h.feed <- exportLine(w1Path, otlpSpan(traceID, sid(1), "session", attrs...))
	time.Sleep(300 * time.Millisecond)
	screenLacks(t, sim, "span       "+sid(1))
	key(sim, tcell.KeyEnd, 0)
	wait(t, sim, "x.y = after")
}

// An open span ends in the view without a key: the view reads again.
func TestAnOpenSpansEndShowsWithNoKey(t *testing.T) {
	life := sp(w1Path, "system", sid(1), "", otlp.TaskSpanName, 0, 0)
	life.Open = true
	h := traceHost([]readapi.Span{life})
	sim, _ := spanScreen(t, serveHost(t, h), 140, 30, sid(1))
	wait(t, sim, "span sealab.task")
	screenLacks(t, sim, "duration   1")
	ended := life
	ended.Open, ended.DurationNS = false, 1e8
	setSpans(h, []readapi.Span{ended})
	wait(t, sim, "duration   1")
}

// While the parent of the span is open a span after it can come, so the view
// reads again; when neither is open it reads no more.
func TestASpanReadsWhileItsParentIsOpenAndNoMore(t *testing.T) {
	life := sp(w1Path, "system", sid(1), "", otlp.TaskSpanName, 0, 0)
	life.Open = true
	child := sp(w1Path, "task", sid(2), sid(1), "first", 10, 10)
	h := traceHost([]readapi.Span{life, child})
	sim, _ := spanScreen(t, serveHost(t, h), 140, 30, sid(2))
	wait(t, sim, "span first", "1 of 1")
	count := func() int { h.mu.Lock(); defer h.mu.Unlock(); return len(h.traced) }
	waitFor(t, "a third read", func() bool { return count() >= 3 })
	later := sp(w1Path, "task", sid(3), sid(1), "later", 20, 10)
	setSpans(h, []readapi.Span{life, child, later})
	wait(t, sim, "span first", "1 of 2")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "span later", "2 of 2")
	ended := life
	ended.Open, ended.DurationNS = false, 1e8
	setSpans(h, []readapi.Span{ended, child, later})
	// The view reads once more, sees that nothing is open, and stops.
	time.Sleep(400 * time.Millisecond)
	n := count()
	time.Sleep(300 * time.Millisecond)
	if got := count(); got != n {
		t.Errorf("Trace was read %d times after the span and its parent ended", got-n)
	}
}

// A trace that holds no span of the id says so, and a pane of 30 columns and
// one of 5 rows show the span.
func TestASpanThatTheTraceDoesNotHoldSaysSo(t *testing.T) {
	h := traceHost(threeTools())
	sim, _ := spanScreen(t, serveHost(t, h), 140, 30, sid(999))
	wait(t, sim, "no span "+sid(999))
}

func TestASpanInAPaneOf30ColumnsAndOf5Rows(t *testing.T) {
	h := traceHost(threeTools())
	sim, _ := spanScreen(t, serveHost(t, h), 30, 30, sid(13))
	wait(t, sim, "span tool-two")
	wait(t, sim, "tool-two")
	sim, _ = spanScreen(t, serveHost(t, h), 140, 5, sid(13))
	wait(t, sim, "span tool-two", "2 of 3")
	wait(t, sim, "←→ Step")
}

// The title cuts the name of the span as each text of a sender is cut.
func TestTheTitleCutsAnOverlongName(t *testing.T) {
	long := strings.Repeat("n", 200)
	h := traceHost([]readapi.Span{sp("/p", "task", sid(1), "", long, 0, 10)})
	sim, _ := spanScreen(t, serveHost(t, h), 140, 30, sid(1))
	l := wait(t, sim, "span nnn", "…", "1 of 1")
	if strings.Count(l, "n") > maxTitle {
		t.Errorf("the title holds the name whole: %q", l)
	}
}

// A read that puts a span before the shown one in the order of the tree keeps
// the view on its span.
func TestASpanViewStaysOnItsSpanAcrossARead(t *testing.T) {
	life := sp(w1Path, "system", sid(1), "", otlp.TaskSpanName, 10, 0)
	life.Open = true
	child := sp(w1Path, "task", sid(3), sid(1), "session", 30, 10)
	h := traceHost([]readapi.Span{life, child})
	sim, _ := spanScreen(t, serveHost(t, h), 140, 30, sid(3))
	wait(t, sim, "span session", "1 of 1")
	setSpans(h, []readapi.Span{life, sp(w1Path, "task", sid(2), sid(1), "earlier", 20, 5), child})
	wait(t, sim, "span session", "2 of 2")
	wait(t, sim, "span       "+sid(3))
}

// A fact is an attribute that the store keeps longer than the export. The
// detail has one list: the attributes of the export once the view has read
// them, and before that the facts and who chose the trace.
func TestTheFactsOfASpanAreAttributes(t *testing.T) {
	call := sp(w1Path, "system", sid(1), "", "svc/Call", 0, 5)
	call.TraceBy, call.Facts = "client", map[string]string{"gen_ai.usage.input_tokens": "7"}
	h := traceHost([]readapi.Span{sp(w1Path, "system", sid(2), "", otlp.TaskSpanName, 0, 9), call})
	sim, _ := spanScreen(t, serveHost(t, h), 140, 30, sid(1))
	wait(t, sim, "attributes")
	wait(t, sim, "  gen_ai.usage.input_tokens = 7")
	wait(t, sim, "  sealab.trace_by = client")
	screenLacks(t, sim, "facts")
	screenLacks(t, sim, "trace by")
	h.feed <- strings.Replace(exportLine(w1Path, otlpSpan(traceID, sid(1), "svc/Call", strAttr("gen_ai.usage.input_tokens", "7"), strAttr("x.y", "more"))),
		`"resource":{}`, `"resource":{"attributes":[`+strAttr("sealab.speaker", "system")+`]}`, 1)
	wait(t, sim, "  x.y = more")
	n := 0
	for _, l := range text(sim) {
		n += strings.Count(l, "gen_ai.usage.input_tokens = 7")
	}
	if n != 1 {
		t.Errorf("the fact shows %d times, want 1", n)
	}
}

// The span of a task's life says which task it is and in which realm, in the
// title and in the text.
func TestTheSpanOfATasksLifeNamesTheTaskAndItsRealm(t *testing.T) {
	life := sp("/q/gone", "system", sid(1), "", otlp.TaskSpanName, 0, 9)
	life.Label, life.RealmName = "removed-bot", "viewnear"
	sim, _ := spanScreen(t, serveHost(t, traceHost([]readapi.Span{life})), 140, 30, sid(1))
	wait(t, sim, "span sealab.task removed-bot: 1 of 1")
	wait(t, sim, "task       removed-bot")
	wait(t, sim, "realm      viewnear")
}

// A span with no sibling has no fact at the right of the line of status: "1
// of 1 siblings" says nothing.
func TestASpanWithNoSiblingHasNoFactInTheLineOfStatus(t *testing.T) {
	h := traceHost(threeTools())
	sim, _ := spanScreen(t, serveHost(t, h), 140, 30, sid(11))
	wait(t, sim, "span turn", "1 of 1")
	wantTaken(t, sim, spanKeysText)
}
