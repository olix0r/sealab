package top

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"tangled.org/olix0r.net/sealab/internal/rex"
)

// countedFlex is a root that counts its draws.
type countedFlex struct {
	*tview.Flex
	draws *atomic.Int32
}

func (c countedFlex) Draw(screen tcell.Screen) {
	c.draws.Add(1)
	c.Flex.Draw(screen)
}

// followedView returns a view of a trace of 66 turns that runs on a screen of
// 140 by 30, with the count of its rebuilds and of its whole draws. It reads
// no lists. Each of opts changes the view before it starts.
func followedView(t testing.TB, opts ...func(*traceView)) (tv *traceView, rebuilds, draws *atomic.Int32) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	app := tview.NewApplication()
	c := newClient("")
	tv = newTraceView(ctx, app, c, newNav(ctx, app, c, nil), rex.View{ID: traceA}, nil)
	tv.noPoll = true
	tv.take1(traceRead{snap: &snapshot{at: time.Now(), reader: "x"}, parts: []tracePart{{id: traceA, spans: agentTrace(leadPath, 0, 66, false)}}, got: true, path: leadPath, at: time.Now()})
	for _, s := range tv.tr.spans {
		tv.unfold[s.key] = true
	}
	tv.rebuild()
	rebuilds, draws = new(atomic.Int32), new(atomic.Int32)
	tv.redraw = func() { rebuilds.Add(1); tv.rebuild() }
	sim := initialized(140, 30)
	app.SetScreen(sim).SetRoot(countedFlex{tv.root, draws}, true)
	done := make(chan struct{})
	go func() { app.Run(); close(done) }()
	t.Cleanup(func() { cancel(); app.Stop(); <-done })
	for _, o := range opts {
		o(tv)
	}
	tv.traceData.start()
	// Wait for the first draw.
	for draws.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	return tv, rebuilds, draws
}

// toolLine is a line of Follow of the path that gives the tool of span n.
func toolLine(tb testing.TB, n int, tool string) followLine {
	tb.Helper()
	var l followLine
	if err := json.Unmarshal([]byte(toolExport(leadPath, traceA, n, tool, "go vet ./...")), &l); err != nil {
		tb.Fatal(err)
	}
	return l
}

// feed gives the lines of 1000 tools to the follow of the view, in one burst.
func feed(tb testing.TB, tv *traceView, e *followState, tool string) {
	tb.Helper()
	for i := range 1000 {
		tv.onLine(leadPath, e, toolLine(tb, 12+i%66*10, tool+string(rune('a'+i%66%26))))
	}
}

// A burst of lines of Follow gives one rebuild in one drawEvery, and each
// tool that a line named shows. The test is the clock of the view, so a slow
// host adds no tick.
func TestABurstOfLinesGivesOneRebuildInADrawEvery(t *testing.T) {
	ticks := make(chan time.Time)
	var every atomic.Int64
	tv, rebuilds, _ := followedView(t, func(tv *traceView) {
		tv.ticker = func(d time.Duration) (<-chan time.Time, func()) {
			every.Store(int64(d))
			return ticks, func() {}
		}
	})
	// tick returns when flush takes the tick, so after what it did at the one
	// before.
	tick := func() {
		t.Helper()
		select {
		case ticks <- time.Time{}:
		case <-time.After(waitMost):
			t.Fatal("flush takes no tick of the view's clock")
		}
	}
	e := &followState{cancel: func() {}}
	feed(t, tv, e, "Bash")
	if n := rebuilds.Load(); n != 0 {
		t.Errorf("a burst of 1000 lines gave %d rebuilds before a tick, want none", n)
	}
	tick()
	tick()
	tick()
	if n := rebuilds.Load(); n != 1 {
		t.Errorf("a burst of 1000 lines gave %d rebuilds, want 1", n)
	}
	if d := time.Duration(every.Load()); d != drawEvery {
		t.Errorf("flush ticks each %v, want %v", d, drawEvery)
	}
	// What the lines said is in the view.
	done := make(chan int, 1)
	tv.app.QueueUpdate(func() { done <- len(tv.attrs) })
	if n := <-done; n != 66 {
		t.Errorf("the view holds the attributes of %d spans, want 66", n)
	}
}

// Lines that say what the view shows already change nothing: no rebuild.
func TestLinesThatChangeNothingGiveNoRebuild(t *testing.T) {
	tv, rebuilds, _ := followedView(t)
	e := &followState{cancel: func() {}}
	feed(t, tv, e, "Bash")
	time.Sleep(3 * drawEvery)
	before := rebuilds.Load()
	feed(t, tv, e, "Bash")
	time.Sleep(3 * drawEvery)
	if n := rebuilds.Load(); n != before {
		t.Errorf("the same lines again gave %d more rebuilds, want none", n-before)
	}
}

// The lines of a burst are one update of the view.
func TestTheLinesOfABurstAreOneUpdate(t *testing.T) {
	e := &followState{}
	first := 0
	for i := range 100 {
		if e.gather(map[spanKey]attrInfo{{id: sid(i)}: {tool: "Bash"}}, []string{"t"}, i == 50) {
			first++
		}
	}
	if first != 1 {
		t.Errorf("a burst of 100 lines asks %d updates, want 1", first)
	}
	infos, traces, alive := e.take()
	if len(infos) != 100 || len(traces) != 100 || !alive {
		t.Errorf("the update holds %d spans, %d traces, alive %v, want 100, 100, true", len(infos), len(traces), alive)
	}
	if !e.gather(nil, nil, false) {
		t.Errorf("a line after the update does not ask a new one")
	}
}

// Spans that arrive above the selected line leave the selected line on its
// span, at the same row of the screen.
func TestSpansAboveTheSelectionLeaveItWhereItIs(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app := tview.NewApplication()
	c := newClient("")
	tv := newTraceView(ctx, app, c, newNav(ctx, app, c, nil), rex.View{ID: traceA}, nil)
	read := func(extra int) traceRead {
		spans := distinct(agentTrace(leadPath, 0, 66, false))
		for i := range extra {
			spans = append(spans, sp(leadPath, "task", sid(5000+i), sid(2), fmt.Sprintf("early %d", i), 1+i, 1))
		}
		return traceRead{snap: &snapshot{at: time.Now(), reader: "x"}, parts: []tracePart{{id: traceA, spans: spans}}, got: true, path: leadPath, at: time.Now()}
	}
	tv.take1(read(0))
	for _, s := range tv.tr.spans {
		tv.unfold[s.key] = true
	}
	tv.rebuild()
	sim := initialized(140, 30)
	tv.tree.SetRect(0, 0, 140, 30)
	tv.tree.Select(150, 0)
	tv.tree.Draw(sim)
	// The line stands in the middle of the screen.
	off, _ := tv.tree.GetOffset()
	tv.tree.SetOffset(off+10, 0)
	tv.tree.Draw(sim)
	row, _ := tv.tree.GetSelection()
	off, _ = tv.tree.GetOffset()
	key := tv.lines[row].s.key
	tv.take1(read(7))
	tv.tree.Draw(sim)
	row2, _ := tv.tree.GetSelection()
	off2, _ := tv.tree.GetOffset()
	if got := tv.lines[row2].s.key; got != key {
		t.Fatalf("the selection moved to the span %v, want %v", got, key)
	}
	if row2 == row || row2-off2 != row-off {
		t.Errorf("the selection is at row %d, offset %d; was row %d, offset %d: the screen moved", row2, off2, row, off)
	}
}
