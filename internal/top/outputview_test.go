package top

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"sealab/internal/rex"
	"sealab/internal/rex/rextest"
	"sealab/internal/telemetry/readapi"
)

// asked is the body of one call of Output.
type asked struct {
	Task, Stream string
	From         int64
	Follow       bool
}

// printer is a task that prints: it answers Show and Output as the Linker
// does. A call with follow gives what the task printed and what it prints,
// until the task ends.
type printer struct {
	mu      sync.Mutex
	bytes   map[string]string
	end     bool
	dropped int64
	gone    bool
	// fail is the count of calls of Output to answer with unavailable, and
	// cut closes each call that lives when it changes.
	fail  int
	cut   int
	calls []asked
}

func (p *printer) set(f func()) { p.mu.Lock(); defer p.mu.Unlock(); f() }

func (p *printer) print(stream, s string) { p.set(func() { p.bytes[stream] += s }) }

// callsOf lists the calls of Output for the stream.
func (p *printer) callsOf(stream string) []asked {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []asked
	for _, c := range p.calls {
		if c.Stream == stream {
			out = append(out, c)
		}
	}
	return out
}

func (p *printer) show(id string) (int, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gone {
		return 404, `{"code":"not_found","message":"no such task"}`
	}
	if !p.end {
		return 200, `{"id":"` + id + `","label":"lead","realm":"team","state":"running","started_at":"2026-12-14T11:00:00Z"}`
	}
	return 200, fmt.Sprintf(`{"id":%q,"label":"lead","realm":"team","state":"exited","exit_code":3,"started_at":"2026-12-14T11:00:00Z","ended_at":"2026-12-14T11:30:16Z","output_dropped":%d}`, id, p.dropped)
}

func (p *printer) output(w http.ResponseWriter, r *http.Request) {
	var in asked
	json.NewDecoder(r.Body).Decode(&in)
	p.mu.Lock()
	p.calls = append(p.calls, in)
	status, text := 0, ""
	switch {
	case p.gone:
		status, text = 404, `{"code":"not_found","message":"no such task"}`
	case p.fail > 0:
		p.fail--
		status, text = 503, `{"code":"unavailable","message":"the Runner does not answer"}`
	case in.From > int64(len(p.bytes[in.Stream])):
		status, text = 400, `{"code":"invalid_argument","message":"the output is shorter than from"}`
	}
	cut := p.cut
	p.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		io.WriteString(w, text)
		return
	}
	at := int(in.From)
	w.WriteHeader(200)
	for {
		p.mu.Lock()
		all, end, was := p.bytes[in.Stream], p.end, p.cut
		p.mu.Unlock()
		if was != cut {
			panic(http.ErrAbortHandler)
		}
		if at < len(all) {
			io.WriteString(w, all[at:])
			at = len(all)
		}
		w.(http.Flusher).Flush()
		if end || !in.Follow {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func newPrinter(out, log string) *printer {
	return &printer{bytes: map[string]string{"stdout": out, "stderr": log}}
}

// hostOf is teamHost with p in the place of the task tttt0001.
func (p *printer) hostOf() *host {
	h := teamHost()
	h.show, h.output = p.show, p.output
	return h
}

var outputTarget = rex.View{Kind: rex.Output, ID: "tttt0001"}

func quickRetry(t *testing.T) {
	first := retryFirst
	retryFirst = 20 * time.Millisecond
	t.Cleanup(func() { retryFirst = first })
}

// leaves waits until no line of the screen holds x.
func leaves(t *testing.T, sim tcell.SimulationScreen, x string) {
	t.Helper()
	waitFor(t, "the end of "+x, func() bool { return !strings.Contains(strings.Join(text(sim), "\n"), x) })
}

func numbered(from, to int) string {
	var b strings.Builder
	for i := from; i < to; i++ {
		fmt.Fprintf(&b, "line-%03d.\n", i)
	}
	return b.String()
}

// The output of a task that has ended shows from its first line, with the
// name of the task and how it ended. The view reads no log until l, and each
// stream keeps its own place.
func TestTheOutputOfAnEndedTaskShowsFromItsTop(t *testing.T) {
	p := newPrinter(numbered(0, 100), "a log line\n")
	p.end = true
	sim, done := viewScreen(t, serveHost(t, p.hostOf()), outputTarget)
	wait(t, sim, "line-000.")
	wait(t, sim, "output  lead  team")
	wantBar(t, sim, 140, outputKeysText, "exited 3  30m16s")
	if n := len(p.callsOf("stderr")); n != 0 {
		t.Errorf("the view read the log %d times before l", n)
	}
	key(sim, tcell.KeyDown, 0)
	leaves(t, sim, "line-000.")
	rune_(sim, 'l')
	wait(t, sim, "a log line")
	wait(t, sim, "log  lead  team")
	wantBar(t, sim, 140, "q Quit  ↑↓ Scroll  l Output", "exited 3  30m16s")
	leaves(t, sim, "line-001.")
	rune_(sim, 'l')
	wait(t, sim, "line-001.")
	leaves(t, sim, "line-000.")
	rune_(sim, 'G')
	wait(t, sim, "line-099.")
	if got, want := p.callsOf("stdout"), []asked{{"tttt0001", "stdout", 0, true}}; !reflect.DeepEqual(got, want) {
		t.Errorf("the calls for the output are %v, want %v", got, want)
	}
	key(sim, tcell.KeyEscape, 0)
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// A report that comes at the end of a task shows from its first line.
func TestAReportThatComesAtTheEndShowsFromItsTop(t *testing.T) {
	p := newPrinter("", "")
	sim, _ := viewScreen(t, serveHost(t, p.hostOf()), outputTarget)
	wait(t, sim, "(nothing printed yet; l shows the log)")
	wait(t, sim, "↑↓ Scroll", "running")
	p.set(func() { p.bytes["stdout"] = numbered(0, 100); p.end = true })
	wait(t, sim, "line-000.")
	leaves(t, sim, "nothing printed yet")
	wait(t, sim, "exited 3")
}

// Text that a task prints after its first moves the view to the end, until
// the person scrolls, and G follows the end again.
func TestTheOutputOfARunningTaskFollowsItsEndUntilAScroll(t *testing.T) {
	p := newPrinter(numbered(0, 50), "")
	sim, _ := viewScreen(t, serveHost(t, p.hostOf()), outputTarget)
	wait(t, sim, "line-000.")
	p.print("stdout", numbered(50, 100))
	wait(t, sim, "line-099.")
	key(sim, tcell.KeyUp, 0)
	leaves(t, sim, "line-099.")
	p.print("stdout", numbered(100, 150))
	rune_(sim, 'l')
	rune_(sim, 'l')
	wait(t, sim, "line-098.")
	leaves(t, sim, "line-149.")
	rune_(sim, 'G')
	wait(t, sim, "line-149.")
	p.print("stdout", numbered(150, 200))
	wait(t, sim, "line-199.")
}

// A person who scrolls before the second text keeps the place.
func TestAScrollBeforeTheSecondTextKeepsThePlace(t *testing.T) {
	for name, scroll := range map[string]func(tcell.SimulationScreen){
		"key":   func(sim tcell.SimulationScreen) { key(sim, tcell.KeyDown, 0) },
		"wheel": func(sim tcell.SimulationScreen) { wheel(sim, tcell.WheelDown, 5, 1) },
	} {
		t.Run(name, func(t *testing.T) {
			// The last line of the first text is the last one on the screen,
			// and the second text goes on in it: so the screen shows that the
			// second text came, and where the view stands.
			p := newPrinter(numbered(0, 27)+"line-027.", "")
			sim, _ := viewScreen(t, serveHost(t, p.hostOf()), outputTarget)
			wait(t, sim, "line-000.")
			scroll(sim)
			leaves(t, sim, "line-000.")
			p.set(func() { p.bytes["stdout"] += " and more\n" + numbered(28, 100); p.end = true })
			wait(t, sim, "line-027. and more")
			wait(t, sim, "line-001.")
		})
	}
}

// A follow that is cut goes on from the byte after the last one that the view
// has, and a follow of the log starts at the end of the log again, with no
// line twice.
func TestACutFollowOfTheOutputGoesOn(t *testing.T) {
	quickRetry(t)
	p := newPrinter("one\n", "log-one\n")
	sim, _ := viewScreen(t, serveHost(t, p.hostOf()), outputTarget)
	wait(t, sim, "║one")
	p.set(func() { p.cut++; p.bytes["stdout"] += "two\n" })
	wait(t, sim, "║two")
	rune_(sim, 'l')
	wait(t, sim, "log-one")
	p.set(func() { p.cut++; p.bytes["stderr"] += "log-two\n" })
	wait(t, sim, "log-two")
	if n := strings.Count(strings.Join(text(sim), "\n"), "log-one"); n != 1 {
		t.Errorf("the log shows its first line %d times", n)
	}
	if got := p.callsOf("stdout"); len(got) < 2 || got[1].From != 4 {
		t.Errorf("the calls for the output are %v, want the second from 4", got)
	}
	for _, c := range p.callsOf("stderr") {
		if c.From != 0 {
			t.Errorf("a call for the log has from %d", c.From)
		}
	}
}

// The log has a last read after the task's end, as a follow can end before
// the last lines reach it.
func TestTheLogIsReadOnceMoreAfterTheEnd(t *testing.T) {
	p := newPrinter("", "a\n")
	p.end = true
	sim, _ := viewScreen(t, serveHost(t, p.hostOf()), outputTarget)
	wait(t, sim, "(the task printed nothing; l shows the log)")
	rune_(sim, 'l')
	waitFor(t, "the last read", func() bool { return len(p.callsOf("stderr")) == 2 })
	if got := p.callsOf("stderr"); !got[0].Follow || got[1].Follow {
		t.Errorf("the calls for the log are %v, want a follow and then a read", got)
	}
	wait(t, sim, "║a ")
}

// A task that prints bytes and no text did not print nothing.
func TestAnOutputWithNoTextSaysSo(t *testing.T) {
	p := newPrinter("\x1b[2J\n", "")
	sim, _ := viewScreen(t, serveHost(t, p.hostOf()), outputTarget)
	wait(t, sim, "(no text in the 5 bytes that the task printed; l shows the log)")
	p.print("stdout", "text")
	wait(t, sim, "║text")
}

// A task that cuts its output short and writes it again makes the view read
// it from the start.
func TestAnOutputThatTheTaskCutShortIsReadAgain(t *testing.T) {
	quickRetry(t)
	p := newPrinter("a long first text\n", "")
	sim, _ := viewScreen(t, serveHost(t, p.hostOf()), outputTarget)
	wait(t, sim, "║a long first text")
	p.set(func() { p.cut++; p.bytes["stdout"] = "short\n" })
	wait(t, sim, "║short")
	leaves(t, sim, "a long first text")
}

// A read that fails shows in the line of status until one answers.
func TestAFailedReadOfTheOutputShowsAndHeals(t *testing.T) {
	quickRetry(t)
	p := newPrinter("one\n", "")
	p.fail = 5
	sim, _ := viewScreen(t, serveHost(t, p.hostOf()), outputTarget)
	wait(t, sim, "read failed: the output: ")
	if row := lastRow(sim); strings.Contains(row, "Quit") {
		t.Errorf("a failed read does not take the line: %q", row)
	}
	wait(t, sim, "║one")
	leaves(t, sim, "failed")
}

// The view says that the Runner cut the output, and that the task is removed.
func TestTheOutputSaysThatItIsCutAndThatTheTaskIsRemoved(t *testing.T) {
	p := newPrinter("one\n", "")
	p.end, p.dropped = true, 77
	sim, _ := viewScreen(t, serveHost(t, p.hostOf()), outputTarget)
	wantBar(t, sim, 140, outputKeysText, "cut by the Runner")
	p = newPrinter("one\n", "")
	sim, _ = viewScreen(t, serveHost(t, p.hostOf()), outputTarget)
	wait(t, sim, "║one")
	p.set(func() { p.gone = true; p.cut++ })
	wantBar(t, sim, 140, outputKeysText, "removed")
	wait(t, sim, "║one")
	p = newPrinter("", "")
	p.gone = true
	sim, _ = viewScreen(t, serveHost(t, p.hostOf()), outputTarget)
	wait(t, sim, "(the task is removed, and what it printed is gone")
}

// The bytes of a task are text of another program: no sequence of them
// reaches the terminal.
func TestPrintableLeavesOutWhatMovesATerminal(t *testing.T) {
	for in, want := range map[string]string{
		"plain [red] text\n\ttab":                           "plain [red] text\n\ttab",
		"\x1b[1;31mred\x1b[0m end":                          "red end",
		"a\x1b]8;;https://x.example\x1b\\link\x1b]8;;\x07b": "alinkb",
		"\x1b]52;c;aGk=\x07after":                           "after",
		"\x1b]0;a title with no end\nnext":                  "\nnext",
		"\x1b]0;a title\rtail\x1bPa\rb\x1b_c\rd":            "\ntail\nb\nd",
		"\x1bPdevice\x1b\\x\x1b(By\x1bcz":                   "xyz",
		"\x1b[31\nnext":                                     "\nnext",
		"\x1b]0;x\x1b[31mred":                               "red",
		"10%\r20%\r\ndone\r\n":                              "10%\n20%\ndone\n",
		"a\x00\x07\x08\x7f\u009b‮​ b":                       "a????????b",
		"\xff\xfe ok \xc3":                                  "�� ok �",
		"é 日本 é":                                           "é 日本 é",
		"e" + strings.Repeat("\u0301", 100) + "x":           "e" + strings.Repeat("\u0301", maxJoined-1) + "x",
		strings.Repeat("\u0e33", 100) + "\nx":               strings.Repeat("\u0e33", maxJoined) + "\nx",
		"end\x1b":                                           "end",
		"end\x1b[":                                          "end",
		"":                                                  "",
	} {
		if got := printable([]byte(in)); got != want {
			t.Errorf("printable(%q) is %q, want %q", in, got, want)
		}
	}
}

// The view holds the newest bytes of a long stream, and says how many older
// ones it has not.
func TestTheOutputHoldsTheNewestBytes(t *testing.T) {
	p := newPrinter(strings.Repeat("0123456789abcde\n", 3*maxPrinted/16)+"the last line\n", "")
	p.end = true
	sim, _ := viewScreen(t, serveHost(t, p.hostOf()), outputTarget)
	wait(t, sim, fmt.Sprintf("… %d older bytes are not here", 2*maxPrinted+14))
	rune_(sim, 'G')
	wait(t, sim, "the last line")
}

// p opens the output of a task from the tree, from the view of a task and
// from a trace, in a pane.
func TestPOpensTheOutputOfTheTask(t *testing.T) {
	target := func(id string) rex.View { return rex.View{Kind: rex.Output, ID: id} }
	t.Run("tree", func(t *testing.T) {
		s := rextest.New(t, "")
		socket := serveHost(t, tracedHost())
		sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
		splitSub(t, sim)
		clickOn(t, sim, "team")
		rune_(sim, 'p')
		wait(t, sim, "this line is no task: p opens the output of a task")
		clickOn(t, sim, "tttt0003     worker")
		rune_(sim, 'p')
		callsAre(t, s, openView(socket, "below", ownBlock, target("tttt0003")))
	})
	traces := func() *host {
		h := tracesHost(map[string][]readapi.Span{traceA: agentTrace(leadPath, 0, 1, true)})
		h.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`"`, 1)
		return h
	}
	for shows, v := range map[string]rex.View{
		"claude_code.tool": {Kind: rex.Task, ID: "tttt0001"},
		"team lead open |": {Kind: rex.Trace, ID: traceA},
	} {
		t.Run(v.Kind, func(t *testing.T) {
			sim, s, socket := withRex(t, traces(), v)
			wait(t, sim, shows)
			wait(t, sim, "p Output")
			rune_(sim, 'p')
			callsAre(t, s, openView(socket, "below", ownBlock, target("tttt0001")))
		})
	}
	t.Run("task with no spans", func(t *testing.T) {
		h := traces()
		h.read = ""
		sim, s, socket := withRex(t, h, rex.View{Kind: rex.Task, ID: "tttt0001"})
		wait(t, sim, "⏎ Span  t Trace")
		rune_(sim, 'p')
		callsAre(t, s, openView(socket, "below", ownBlock, target("tttt0001")))
	})
	t.Run("trace of no task of the lists", func(t *testing.T) {
		h := traces()
		h.tasks = `{"tasks":[]}`
		sim, s, _ := withRex(t, h, rex.View{Kind: rex.Trace, ID: traceA})
		wait(t, sim, "tttt0001 open |")
		rune_(sim, 'p')
		wait(t, sim, "the lists do not hold the task of this line: p opens no output")
		callsAre(t, s)
	})
}

// With no Rex, p shows the output in place of the tree, and Esc gives the
// tree back. At a task's socket this holds for each line of a task, its own
// too.
func TestPWithNoRexOpensTheOutputInPlaceOfTheTree(t *testing.T) {
	p := newPrinter("the report\n", "")
	h := p.hostOf()
	h.self = "ssss0001"
	sim, _ := screen(t, serveHost(t, h))
	clickOn(t, sim, "ssss0001")
	rune_(sim, 'p')
	wait(t, sim, "the report")
	if c := p.callsOf("stdout"); c[0].Task != "ssss0001" {
		t.Errorf("p on the task's own line reads %v", c)
	}
	key(sim, tcell.KeyEscape, 0)
	wait(t, sim, "realms and tasks")
	clickOn(t, sim, "tttt0001   lead")
	rune_(sim, 'p')
	wait(t, sim, "the report")
	wait(t, sim, "q Quit  Esc Back  ↑↓ Scroll")
	key(sim, tcell.KeyEscape, 0)
	wait(t, sim, "realms and tasks")
	selected(t, sim, "tttt0001   lead")
}
