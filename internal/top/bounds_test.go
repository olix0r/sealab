package top

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"sealab/internal/rex"
	"sealab/internal/telemetry/readapi"
)

// newTestView returns a view that does not run: its tables take the writes
// of the tests on the goroutine of the test.
func newTestView(t *testing.T) *view {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return newView(ctx, newClient("/nonexistent/s.sock"))
}

// newTestPane returns a stream that does not run, as newTestView does.
func newTestPane(t *testing.T) *streamPane {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return newStreamPane(ctx, tview.NewApplication(), newClient("/nonexistent/s.sock"))
}

// numbered returns n lines of the stream, named from first.
func numbered(first, n int) []spanLine {
	var out []spanLine
	for i := range n {
		out = append(out, note(fmt.Sprintf("line %d", first+i)))
	}
	return out
}

// nameAt returns the name of the line at row of the stream's table.
func nameAt(v *streamPane, row int) string { return v.stream.GetCell(row, nameCell).Text }

// A line keeps no more of its span than the bounds: its name is cut to
// its column, and its detail to maxDetail bytes, with each text to maxText
// bytes and each list to maxItems, each with a mark that says so.
func TestALineKeepsABoundedPartOfItsSpan(t *testing.T) {
	big := strings.Repeat("x", 2<<20)
	attrs := []any{}
	for i := range 3 * maxItems {
		attrs = append(attrs, map[string]any{"key": fmt.Sprintf("k%03d", i), "value": map[string]any{"stringValue": big}})
	}
	events := []any{}
	for range 3 * maxItems {
		events = append(events, map[string]any{"name": big})
	}
	l := lineOf("/p", "", map[string]any{"name": big, "startTimeUnixNano": "1", "endTimeUnixNano": "2", "attributes": attrs, "events": events})
	if w := len([]rune(l.cells[nameCell])); w != maxName {
		t.Errorf("the cell of a name of 2 MiB has %d characters, want %d", w, maxName)
	}
	if len(l.detail) > maxDetail+100 {
		t.Errorf("the detail has %d bytes, want at most about %d", len(l.detail), maxDetail)
	}
	for _, mark := range []string{"(cut: 2097152 bytes)", "the detail is cut at 32 KiB"} {
		if !strings.Contains(l.detail, mark) {
			t.Errorf("the detail lacks the mark %q", mark)
		}
	}
	small := []any{}
	for i := range maxItems + 2 {
		small = append(small, map[string]any{"key": fmt.Sprintf("k%03d", i), "value": map[string]any{"intValue": "1"}})
	}
	few := lineOf("/p", "", map[string]any{"name": "n", "attributes": small})
	if strings.Contains(few.detail, "k065") || !strings.Contains(few.detail, "… and 2 more attributes") {
		t.Errorf("a list of %d attributes is not cut at %d with a mark:\n%s", maxItems+2, maxItems, few.detail[len(few.detail)-200:])
	}
}

// A span with no end shows "open", in its line and in its detail.
func TestASpanWithNoEndIsOpen(t *testing.T) {
	l := lineOf("/p", "", map[string]any{"name": "n", "startTimeUnixNano": "1000"})
	if l.cells[durationCell] != "open" || !strings.Contains(l.detail, "duration   open") {
		t.Errorf("a span with no end shows %q, and the detail:\n%s", l.cells[durationCell], l.detail)
	}
}

// The stream keeps its last maxStream lines. Lines that arrive mark the
// stream and do not fill it: the next flush does. A selection in the
// middle stays on its line when old lines go, and a selection on the last
// line moves to the new last.
func TestTheStreamKeepsItsLastLinesAndItsSelection(t *testing.T) {
	v := newTestPane(t)
	v.add(numbered(0, maxStream+1)...)
	if len(v.lines) != maxStream || v.lines[0].cells[nameCell] != "line 1" {
		t.Fatalf("the stream holds %d lines from %q, want %d from line 1", len(v.lines), v.lines[0].cells[nameCell], maxStream)
	}
	if v.stream.GetRowCount() > 1 || !v.dirty.Load() {
		t.Errorf("add filled the table, with %d rows, or did not mark it", v.stream.GetRowCount())
	}
	v.fillStream()
	v.stream.Select(500, 0)
	held := nameAt(v, 500)
	v.add(numbered(maxStream+1, 10)...)
	v.fillStream()
	if row, _ := v.stream.GetSelection(); nameAt(v, row) != held {
		t.Errorf("the selection moved from %q to %q", held, nameAt(v, row))
	}
	v.stream.Select(maxStream, 0)
	v.add(numbered(maxStream+11, 1)...)
	v.fillStream()
	if row, _ := v.stream.GetSelection(); row != maxStream || nameAt(v, row) != fmt.Sprintf("line %d", maxStream+11) {
		t.Errorf("a selection on the last line is on row %d, %q", row, nameAt(v, row))
	}
}

// The processor of a task is the rate of two reads of its time; a counter
// that goes down, as of a task that started again, gives no rate.
func TestTheProcessorIsARateOfTwoReads(t *testing.T) {
	v := newTestView(t)
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	read := func(usec uint64, at time.Time) *snapshot {
		return &snapshot{at: at, realms: []realm{{ID: "rrrr0001", Name: "team"}}, tasks: []task{{ID: "tttt0001", Realm: "team", State: "running", CPUUsec: &usec}}}
	}
	cpuOf := func() (float64, bool) {
		for _, l := range v.all {
			if l.name == "tttt0001" {
				return l.use.cpu, l.use.hasCPU
			}
		}
		t.Fatal("no line of the task")
		return 0, false
	}
	v.update(read(1_000_000, at), nil)
	if _, has := cpuOf(); has {
		t.Errorf("a first read gives a rate")
	}
	v.update(read(4_000_000, at.Add(2*time.Second)), nil)
	if cpu, has := cpuOf(); !has || cpu != 1.5 {
		t.Errorf("3 s of processor in 2 s gives %v %v, want 1.5", cpu, has)
	}
	v.update(read(500_000, at.Add(4*time.Second)), nil)
	if cpu, has := cpuOf(); has {
		t.Errorf("a counter that goes down gives %v", cpu)
	}
}

// The processor of a realm is the rate of two reads of its time, by its id,
// as a task's is; its line shows no rate on the first read.
func TestTheProcessorOfARealmIsARateOfTwoReads(t *testing.T) {
	v := newTestView(t)
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	read := func(usec uint64, at time.Time) *snapshot {
		return &snapshot{at: at, realms: []realm{{ID: "rrrr0001", Name: "team", CPUUsec: &usec}}}
	}
	cpuOf := func() (float64, bool) {
		for _, l := range v.all {
			if l.name == "team" {
				return l.use.cpu, l.use.hasCPU
			}
		}
		t.Fatal("no line of the realm")
		return 0, false
	}
	v.update(read(1_000_000, at), nil)
	if _, has := cpuOf(); has {
		t.Errorf("a first read gives a rate")
	}
	v.update(read(4_000_000, at.Add(2*time.Second)), nil)
	if cpu, has := cpuOf(); !has || cpu != 1.5 {
		t.Errorf("3 s of processor in 2 s gives %v %v, want 1.5", cpu, has)
	}
}

// The time of a line is whole seconds as H:MM:SS.
func TestTheTimeIsWrittenAsHoursMinutesSeconds(t *testing.T) {
	for usec, want := range map[uint64]string{0: "0:00:00", 3_000_000: "0:00:03", 3_999_999: "0:00:03", 5066 * 1e6: "1:24:26", 100 * 3600 * 1e6: "100:00:00"} {
		if got := clock(usec); got != want {
			t.Errorf("clock(%d) is %q, want %q", usec, got, want)
		}
	}
}

// Usage answers many rows in parts, and the tree holds all of them.
func TestTheTreeHoldsEachPartOfUsage(t *testing.T) {
	h := &host{read: "main.read", realms: twoRealms, tasks: fourTasks, parts: map[string]readapi.UsageOutput{
		"":    {Rows: []readapi.UsageRow{row("/rrrr0001/tttt0001", "big", 1, 1, 1, 1, 1, "2026-12-14T12:00:00Z")}, More: "one"},
		"one": {Rows: []readapi.UsageRow{row("/rrrr0001/tttt0001", "small", 2, 2, 2, 2, 2, "2026-12-14T12:00:00Z")}, More: "two"},
		"two": {Rows: []readapi.UsageRow{row("/rrrr0001/tttt0002", "big", 4, 4, 4, 4, 4, "2026-12-14T12:00:00Z")}},
	}}
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "TOTAL", "7", "21", "7")
}

// The view reads at most maxParts parts of one answer of Usage, and then
// says that it has no usage: a part of the sums would look whole.
func TestTheViewReadsABoundedCountOfParts(t *testing.T) {
	old := maxParts
	maxParts = 3
	t.Cleanup(func() { maxParts = old })
	one := readapi.UsageOutput{Rows: []readapi.UsageRow{row("/rrrr0001/tttt0001", "big", 1, 1, 1, 1, 1, "2026-12-14T12:00:00Z")}, More: "again"}
	h := &host{read: "main.read", realms: twoRealms, tasks: fourTasks, parts: map[string]readapi.UsageOutput{"": one, "again": one}}
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "no usage: /main.read/Usage has more than 3 parts")
	wait(t, sim, "tttt0001 lead", "running", "16.0 MiB", "-", "-", "-")
	h.mu.Lock()
	asked := len(h.asked)
	h.mu.Unlock()
	if asked%3 != 0 {
		t.Errorf("the view asked Usage %d times, want 3 for each read", asked)
	}
}

// An export that the view cannot read is a short note in the stream, and
// its reason is on the line of state, whole.
func TestAnExportThatTheViewCannotReadIsSaid(t *testing.T) {
	h := teamHost()
	sim, _ := viewScreen(t, serveHost(t, h), rex.View{Kind: rex.Host})
	wait(t, sim, "stream of TOTAL")
	h.feed <- `{"export":"no export","path":"/rrrr0003/tttt0004","cursor":"c"}`
	wait(t, sim, "an export it cannot read")
	wait(t, sim, "the view cannot read an export: json: cannot unmarshal string")
}

// Run ends with no error when its context ends.
func TestRunEndsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	sim := initialized(80, 25)
	go func() { done <- Run(ctx, serveHost(t, teamHost()), sim) }()
	wait(t, sim, "realms and tasks")
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run ends with %v", err)
		}
	case <-time.After(waitMost):
		t.Fatal("Run did not end with its context")
	}
}

// counted is a screen that counts the calls of its EnableMouse: tcell's
// screen of a terminal sends the terminal no mode of the mouse until then.
type counted struct {
	tcell.SimulationScreen
	mice *atomic.Int32
	// flags, when it is not nil, takes the flags of each call.
	flags *flagLog
}

// flagLog is the flags that a screen was asked for, one entry for each call.
type flagLog struct {
	mu   sync.Mutex
	list []tcell.MouseFlags
}

func (l *flagLog) add(f tcell.MouseFlags) { l.mu.Lock(); l.list = append(l.list, f); l.mu.Unlock() }

func (l *flagLog) get() []tcell.MouseFlags {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.list)
}

func (c counted) EnableMouse(f ...tcell.MouseFlags) {
	c.mice.Add(1)
	if c.flags != nil {
		var all tcell.MouseFlags
		for _, x := range f {
			all |= x
		}
		c.flags.add(all)
	}
	c.SimulationScreen.EnableMouse(f...)
}

// The view turns on the mouse of the screen that it takes.
func TestTheViewTurnsOnTheMouse(t *testing.T) {
	sim := initialized(80, 25)
	mice := &atomic.Int32{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, serveHost(t, teamHost()), counted{SimulationScreen: sim, mice: mice}) }()
	wait(t, sim, "realms and tasks")
	cancel()
	<-done
	if mice.Load() == 0 {
		t.Error("the view did not turn on the mouse")
	}
}

// No view asks the terminal for the movements of the mouse: a terminal can
// send Escape as one byte, and a movement in the 50 ms that tcell waits for
// what follows it takes the Escape with it. Each view asks for buttons, the
// wheel and drags alone.
func TestNoViewAsksForTheMovementsOfTheMouse(t *testing.T) {
	want := tcell.MouseButtonEvents | tcell.MouseDragEvents
	run := func(name string, start func(ctx context.Context, sim tcell.Screen, socket string) error, shows string) {
		sim := initialized(100, 30)
		log := &flagLog{}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		socket := serveHost(t, traceHost(driverTrace()))
		go func() { done <- start(ctx, counted{SimulationScreen: sim, mice: &atomic.Int32{}, flags: log}, socket) }()
		wait(t, sim, shows)
		cancel()
		<-done
		got := log.get()
		if len(got) == 0 {
			t.Errorf("%s: the view did not turn on the mouse", name)
		}
		for _, f := range got {
			if f != want {
				t.Errorf("%s asks for the flags %b, want %b", name, f, want)
			}
		}
	}
	run("top", func(ctx context.Context, sim tcell.Screen, socket string) error { return Run(ctx, socket, sim) }, "realms and tasks")
	run("trace", func(ctx context.Context, sim tcell.Screen, socket string) error {
		return RunView(ctx, socket, sim, rex.View{Kind: rex.Trace, ID: traceID})
	}, "trace "+traceID)
}

// Enter opens the detail of the span that the selected row shows, also
// when lines arrived past the bound after the last fill.
func TestEnterOpensTheSpanThatTheRowShows(t *testing.T) {
	v := newTestPane(t)
	spans := func(first, n int) []spanLine {
		var out []spanLine
		for i := range n {
			out = append(out, lineOf("/p", "", map[string]any{"name": fmt.Sprintf("span %d", first+i)}))
		}
		return out
	}
	v.add(spans(0, maxStream)...)
	v.fillStream()
	v.stream.Select(10, 0)
	shown := nameAt(v, 10)
	v.add(spans(maxStream, 5)...)
	v.stream.InputHandler()(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone), func(tview.Primitive) {})
	if got := v.detail.GetText(false); !strings.Contains(got, "name       "+shown+"\n") {
		t.Errorf("Enter on %q opens:\n%s", shown, got)
	}
}

// A cell holds at most 8 bytes for each of its cells: one letter with
// many marks that join it has the width of one cell.
func TestACellHasABoundOfBytes(t *testing.T) {
	marks := "a" + strings.Repeat("́", 2048)
	if got := cell(marks, 32); len(got) > 8*32 || !strings.HasSuffix(got, "…") {
		t.Errorf("a cell of one letter and 2048 marks has %d bytes", len(got))
	}
}

// After a Follow that gave a line, the wait before the next is the first
// again.
func TestTheWaitIsTheFirstAfterAFollowThatGaveALine(t *testing.T) {
	h := teamHost()
	sim, _ := viewScreen(t, serveHost(t, h), rex.View{Kind: rex.Host})
	wait(t, sim, "stream of TOTAL")
	h.mu.Lock()
	close(h.feed)
	h.mu.Unlock()
	wait(t, sim, "the stream ended; it starts again in 2s")
	one := make(chan string, 1)
	one <- exportLine("/rrrr0003/tttt0004", span("late", 1, ""))
	close(one)
	h.mu.Lock()
	h.feed = one
	h.mu.Unlock()
	wait(t, sim, "late")
	wait(t, sim, "the stream ended; it starts again in 1s")
}

// A Follow that starts again at the cursor of a line "gone" gets that
// line again: the stream says the gap once.
func TestAGapIsSaidOnce(t *testing.T) {
	h := teamHost()
	h.first = `{"gone":true}`
	sim, _ := viewScreen(t, serveHost(t, h), rex.View{Kind: rex.Host})
	wait(t, sim, "older exports are gone")
	h.mu.Lock()
	close(h.feed)
	h.mu.Unlock()
	waitFor(t, "three Follows", func() bool { return len(h.follows()) >= 3 })
	n := 0
	for _, l := range text(sim) {
		n += strings.Count(l, "older exports are gone")
	}
	if n != 1 {
		t.Errorf("the stream says the gap %d times", n)
	}
}
