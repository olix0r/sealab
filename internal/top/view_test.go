package top

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"

	"sealab/internal/rex"
	"sealab/internal/telemetry/readapi"
)

func init() { pollEvery = 50 * time.Millisecond }

// exportLine is a line of Follow with one export of the spans, each a span
// of OTLP's JSON.
func exportLine(path string, spans ...string) string {
	return `{"export":{"resourceSpans":[{"resource":{},"scopeSpans":[{"scope":{},"spans":[` + strings.Join(spans, ",") + `]}]}]},"path":"` + path + `","signal":"traces","at":"2026-12-14T12:00:00Z","cursor":"c"}`
}

// span is a span of OTLP's JSON that starts at noon and lasts ms
// milliseconds, with more members.
func span(name string, ms int, more string) string {
	start := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC).UnixNano()
	end := start + int64(ms)*int64(time.Millisecond)
	s := `{"traceId":"0af7651916cd43dd8448eb211c80319c","spanId":"b7ad6b7169203331","name":"` + name + `","startTimeUnixNano":"` + itoa(start) + `","endTimeUnixNano":"` + itoa(end) + `"`
	if more != "" {
		s += "," + more
	}
	return s + "}"
}

func itoa(n int64) string {
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func teamHost() *host {
	return &host{read: "main.read", realms: meteredRealms, tasks: fourTasks, feed: make(chan string, 16), usage: readapi.UsageOutput{Rows: []readapi.UsageRow{
		row("/rrrr0001/tttt0001", "big", 5, 10, 244, 81587, 1219, "2026-12-14T11:58:30Z"),
	}}}
}

// The screen has the tree with the state, the memory, the model calls with
// their tokens of each line, and the processor once two reads
// give a rate.
func TestTheScreenShowsTheTreeWithWhatEachLineUses(t *testing.T) {
	h := teamHost()
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "NAME", "STATE", "CPU", "TIME", "MEM", "CALLS", "IN", "OUT", "MODEL")
	wait(t, sim, "tttt0001 lead", "running", "0:00:01", "16.0 MiB", "5", "82.8k", "244", "big")
	wait(t, sim, "team", "0:00:03", "25.0 MiB", "5")
	wait(t, sim, "tttt0003 worker", "running", "8.0 MiB")
	// The processor of the lead: the stand-in's count does not move, so its
	// rate is 0 from the second read on.
	wait(t, sim, "tttt0001 lead", "running", "0%", "16.0 MiB")
	for _, l := range text(sim) {
		if strings.Contains(l, "tttt0004") {
			t.Errorf("a task that ended and called no model has a line: %q", l)
		}
	}
}

// sealab top starts no Follow: a key and a click select a line, and the
// tree shows the selection.
func TestTopStartsNoFollow(t *testing.T) {
	h := teamHost()
	sim, _ := screen(t, serveHost(t, h))
	selected(t, sim, "idle")
	key(sim, tcell.KeyRune, 'j')
	selected(t, sim, "team")
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "sub")
	y := rowOf(t, sim, "tttt0001 lead")
	sim.InjectMouse(4, y, tcell.Button1, tcell.ModNone)
	sim.InjectMouse(4, y, tcell.ButtonNone, tcell.ModNone)
	selected(t, sim, "tttt0001 lead")
	time.Sleep(3 * pollEvery)
	if f := h.follows(); len(f) != 0 {
		t.Errorf("sealab top started the Follows %q", f)
	}
	for _, l := range text(sim) {
		if strings.Contains(l, "stream") {
			t.Errorf("sealab top shows a stream: %q", l)
		}
	}
}

// The stream shows the spans of each export as it comes, with their time,
// their path, their name, their duration and a mark for an error, and a
// note where exports are gone.
func TestTheStreamShowsTheSpansOfEachExportAsTheyCome(t *testing.T) {
	h := teamHost()
	sim, _ := viewScreen(t, serveHost(t, h), rex.View{Kind: rex.Host})
	wait(t, sim, "stream of TOTAL")
	h.feed <- `{}`
	h.feed <- exportLine("/rrrr0003/tttt0004", span("first call", 1500, ""), span("tool", 20, `"status":{"code":2,"message":"no"}`))
	wait(t, sim, "1.5s", "first call", "tttt0004")
	wait(t, sim, "20ms", "error", "tool", "tttt0004")
	h.feed <- `{"gone":true}`
	wait(t, sim, "older exports are gone")
	h.feed <- exportLine("/rrrr0003/tttt0004", span("later", 3, ""))
	wait(t, sim, "3ms", "later")
	// A long name is cut, and the duration stays on the screen.
	h.feed <- exportLine("/rrrr0003/tttt0004", span("a name "+strings.Repeat("long ", 20), 4, ""))
	wait(t, sim, "4ms", "a name long")
}

// Enter on a span opens its detail: its ids, its status, and its attributes
// and events as the export holds them. A control character and a tag of
// tview's in a sender's text reach the screen as text. Esc goes back.
func TestTheDetailOfASpan(t *testing.T) {
	h := teamHost()
	sim, _ := viewScreen(t, serveHost(t, h), rex.View{Kind: rex.Host})
	wait(t, sim, "stream of TOTAL")
	attrs := `"attributes":[{"key":"tool_name","value":{"stringValue":"Bash"}},{"key":"input","value":{"stringValue":"ls\u001b[2J [red]x"}},{"key":"n","value":{"intValue":"3"}}]`
	events := `"events":[{"timeUnixNano":"1797249600500000000","name":"output","attributes":[{"key":"bytes","value":{"intValue":"12"}}]}]`
	h.feed <- exportLine("/rrrr0003/tttt0004", span("claude_code.tool [blue]", 40, attrs+","+events))
	wait(t, sim, "claude_code.tool [blue]")
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "name", "claude_code.tool [blue]")
	wait(t, sim, "trace", "0af7651916cd43dd8448eb211c80319c")
	wait(t, sim, "tool_name = Bash")
	wait(t, sim, "input = ls?[2J [red]x")
	wait(t, sim, "n = 3")
	wait(t, sim, "12:00:00.500000 output")
	wait(t, sim, "bytes = 12")
	key(sim, tcell.KeyEscape, 0)
	wait(t, sim, "stream of TOTAL")
	for _, l := range text(sim) {
		if strings.Contains(l, "tool_name") {
			t.Errorf("the detail stays after Esc: %q", l)
		}
	}
}

// A Follow that ends with an error, and one that the service ends, are
// said in the line of state, with the wait before the stream starts again
// by itself. The stream keeps its lines, the next Follow starts after the
// cursor of the last line, and the wait grows after a Follow that gave no
// line.
func TestAFollowThatEndsStartsAgain(t *testing.T) {
	h := teamHost()
	sim, _ := viewScreen(t, serveHost(t, h), rex.View{Kind: rex.Host})
	wait(t, sim, "stream of TOTAL")
	h.feed <- exportLine("/rrrr0003/tttt0004", span("kept", 1, ""))
	h.feed <- `{"error":{"code":"unavailable","message":"the store\u0007 stops"}}`
	wait(t, sim, "kept")
	wait(t, sim, "the stream failed: Follow ends with unavailable: the store?")
	wait(t, sim, "starts again in 1s")
	waitFor(t, "a second Follow after the cursor", func() bool {
		c := h.cursors()
		return len(c) == 2 && c[0] == "" && c[1] == "c"
	})
	wait(t, sim, "kept")
	h.mu.Lock()
	close(h.feed)
	h.mu.Unlock()
	wait(t, sim, "the stream ended; it starts again in 2s")
}

// With no read service at the socket, the tree has the realms and the tasks
// with their memory and no usage, and the status says why.
func TestWithNoReadServiceTheTreeStaysAndTheStatusSaysWhy(t *testing.T) {
	h := &host{realms: twoRealms, tasks: fourTasks}
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "tttt0001 lead", "running", "16.0 MiB", "-", "-", "-")
	wait(t, sim, "sealab top", "no usage: no service of the protocol")
}

// A Usage that fails leaves the tree, and the status says the error without
// its control characters.
func TestAUsageThatFailsIsSaidAndTheTreeStays(t *testing.T) {
	h := &host{read: "main.read", realms: twoRealms, tasks: fourTasks, usageError: "the store\x1b[2J cannot\x07 be read"}
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "tttt0001 lead", "running")
	wait(t, sim, "no usage: /main.read/Usage answers 503 unavailable: the store?[2J cannot? be read")
}

// A socket that stops answering keeps the last tree, and the status says
// the error.
func TestAReadThatFailsKeepsTheTree(t *testing.T) {
	h := teamHost()
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "tttt0001 lead")
	h.mu.Lock()
	h.failList = true
	h.mu.Unlock()
	wait(t, sim, "the last read failed: /sealab.realm/List answers 503 unavailable: the Runner does not answer")
	wait(t, sim, "tttt0001 lead")
}

// A terminal that changes size gets the view at its new size.
func TestATerminalThatChangesSizeIsDrawnAgain(t *testing.T) {
	h := teamHost()
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "tttt0001 lead")
	sim.SetSize(70, 12)
	sim.PostEvent(tcell.NewEventResize(70, 12))
	waitFor(t, "the screen at 70 by 12", func() bool {
		lines := text(sim)
		return len(lines) == 12 && utf8.RuneCountInString(lines[0]) == 70 && inOrder(strings.Join(lines, "\n"), []string{"realms and tasks", "TOTAL", "idle"})
	})
}

// The filter keeps the lines that match and the lines above them.
func TestSlashFiltersTheTree(t *testing.T) {
	h := teamHost()
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "idle")
	key(sim, tcell.KeyRune, '/')
	for _, r := range "worker" {
		key(sim, tcell.KeyRune, r)
	}
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "filter worker")
	waitFor(t, "the tree without idle and the lead", func() bool {
		all := strings.Join(text(sim), "\n")
		return !strings.Contains(all, "idle") && !strings.Contains(all, "tttt0001") && strings.Contains(all, "tttt0003 worker")
	})
	key(sim, tcell.KeyEscape, 0)
	wait(t, sim, "tttt0001 lead")
}

// q ends the view, and Run returns with no error.
func TestQEndsTheView(t *testing.T) {
	sim, done := screen(t, serveHost(t, teamHost()))
	wait(t, sim, "tttt0001 lead")
	key(sim, tcell.KeyRune, 'q')
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run ends with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("q did not end the view")
	}
}
