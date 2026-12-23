package top

import (
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// No test writes retryFirst or maxParts again: Run does not wait for the
// goroutines that follow and that poll, so one of an earlier view can still read
// them after the test's cleanup. maxParts is above the parts of each answer
// that a test gives whole.
func init() { pollEvery, retryFirst, maxParts = 50*time.Millisecond, 20*time.Millisecond, 20 }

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
	return &host{read: "sealab.telemetry.read", realms: meteredRealms, tasks: fourTasks, feed: make(chan string, 16), usage: readapi.UsageOutput{Rows: []readapi.UsageRow{
		row("/rrrr0001/tttt0001", "big", 5, 10, 244, 81587, 1219, "2026-12-14T11:58:30Z"),
	}}}
}

// The screen has the tree with the state, the memory, the model calls with
// their tokens of each line, and the processor once two reads
// give a rate.
func TestTheScreenShowsTheTreeWithWhatEachLineUses(t *testing.T) {
	h := teamHost()
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "NAME", "STATE", "IMAGE", "NET", "DEV", "CPU", "TIME", "MEM", "CALLS", "IN", "OUT", "MODEL")
	wait(t, sim, "tttt0001   lead", "run", "0:00:01", "16.0 MiB", "5", "82.8k", "244", "big")
	wait(t, sim, "team", "0:00:03", "25.0 MiB", "5")
	wait(t, sim, "rrrr0002   sub#worker", "run", "8.0 MiB")
	splitSub(t, sim)
	wait(t, sim, "tttt0003     worker", "run", "8.0 MiB")
	// The processor of the lead: the stand-in's count does not move, so its
	// rate is 0 from the second read on.
	wait(t, sim, "tttt0001   lead", "run", "0%", "16.0 MiB")
	for _, l := range text(sim) {
		if strings.Contains(l, "tttt0004") {
			t.Errorf("a task that ended and called no model has a line: %q", l)
		}
	}
}

// sealab top starts one Follow, for the mark, and no other: a key and a click
// select a line, and the tree shows the selection.
func TestTopStartsOneFollowForTheMark(t *testing.T) {
	h := teamHost()
	sim, _ := screen(t, serveHost(t, h))
	selected(t, sim, "idle")
	key(sim, tcell.KeyRune, 'j')
	selected(t, sim, "team")
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "sub")
	y := rowOf(t, sim, "tttt0001   lead")
	sim.InjectMouse(4, y, tcell.Button1, tcell.ModNone)
	sim.InjectMouse(4, y, tcell.ButtonNone, tcell.ModNone)
	selected(t, sim, "tttt0001   lead")
	time.Sleep(3 * pollEvery)
	if f := h.follows(); !slices.Equal(f, []string{"/ traces"}) {
		t.Errorf("sealab top started the Follows %q, want one of / for the mark", f)
	}
	for _, l := range text(sim) {
		if strings.Contains(l, "stream") {
			t.Errorf("sealab top shows a stream: %q", l)
		}
	}
}

// With no read service at the socket, the tree has the realms and the tasks
// with their memory and no usage, and the status says why.
func TestWithNoReadServiceTheTreeStaysAndTheStatusSaysWhy(t *testing.T) {
	h := &host{realms: twoRealms, tasks: fourTasks}
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "tttt0001   lead", "run", "16.0 MiB", "-", "-", "-")
	wantBar(t, sim, 140, topKeysText, "no read service")
}

// A Usage that fails leaves the tree, and the status says the error without
// its control characters.
func TestAUsageThatFailsIsSaidAndTheTreeStays(t *testing.T) {
	h := &host{read: "sealab.telemetry.read", realms: twoRealms, tasks: fourTasks, usageError: "the store\x1b[2J cannot\x07 be read"}
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "tttt0001   lead", "run")
	wait(t, sim, "no usage: /sealab.telemetry.read/Usage answers 503 unavailable: the store?[2J cannot? be read")
}

// A socket that stops answering keeps the last tree, and the status says
// the error.
func TestAReadThatFailsKeepsTheTree(t *testing.T) {
	h := teamHost()
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "tttt0001   lead")
	h.mu.Lock()
	h.failList = true
	h.mu.Unlock()
	wait(t, sim, "read failed: /sealab.realm/List answers 503 unavailable: the Runner does not answer")
	wait(t, sim, "tttt0001   lead")
}

// A terminal that changes size gets the view at its new size.
func TestATerminalThatChangesSizeIsDrawnAgain(t *testing.T) {
	h := teamHost()
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "tttt0001   lead")
	sim.SetSize(70, 12)
	sim.PostEvent(tcell.NewEventResize(70, 12))
	waitFor(t, "the screen at 70 by 12", func() bool {
		lines := text(sim)
		return len(lines) == 12 && utf8.RuneCountInString(lines[0]) == 70 && inOrder(strings.Join(lines, "\n"), []string{"realms and tasks", "║/  ", "idle"})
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
		return !strings.Contains(all, "idle") && !strings.Contains(all, "tttt0001") && strings.Contains(all, "tttt0003     worker")
	})
	key(sim, tcell.KeyEscape, 0)
	wait(t, sim, "tttt0001   lead")
}

// q ends the view, and Run returns with no error.
func TestQEndsTheView(t *testing.T) {
	sim, done := screen(t, serveHost(t, teamHost()))
	wait(t, sim, "tttt0001   lead")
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
