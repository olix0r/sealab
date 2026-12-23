package top

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// barRow returns the line that a pane of width cells shows: the keys at the
// left and the fact at the right.
func barRow(keys, fact string, width int) string {
	pad := width - len([]rune(keys)) - len([]rune(fact))
	return keys + strings.Repeat(" ", max(pad, 1)) + fact
}

// lastRow returns the last row of the screen, without its trailing spaces.
func lastRow(sim tcell.SimulationScreen) string {
	rows := text(sim)
	return strings.TrimRight(rows[len(rows)-1], " ")
}

// wantBar waits until the last row of the screen is the line of keys and
// fact, and fails with the last row it saw.
func wantBar(t *testing.T, sim tcell.SimulationScreen, width int, keys, fact string) {
	t.Helper()
	want := barRow(keys, fact, width)
	deadline := time.Now().Add(waitMost)
	for lastRow(sim) != want {
		if time.Now().After(deadline) {
			t.Fatalf("the last row is\n%q\nwant\n%q", lastRow(sim), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// wantTaken waits until the last row of the screen is exactly want.
func wantTaken(t *testing.T, sim tcell.SimulationScreen, want string) {
	t.Helper()
	deadline := time.Now().Add(waitMost)
	for lastRow(sim) != want {
		if time.Now().After(deadline) {
			t.Fatalf("the last row is\n%q\nwant\n%q", lastRow(sim), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// topScreen runs the tree on a simulation screen of width by 30.
func topScreen(t *testing.T, socket string, width int, opts ...Option) (tcell.SimulationScreen, <-chan error) {
	t.Helper()
	sim := initialized(width, 30)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	ended := make(chan struct{})
	go func() {
		done <- Run(ctx, socket, sim, opts...)
		close(ended)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
			t.Error("the view did not end")
		}
	})
	return sim, done
}

const (
	topKeysText    = "q Quit  ←→ Fold  ⏎ Open  t Trace  p Output  u Usage  i Info  / Filter  e Ended"
	taskKeysText   = "q Quit  ←→ Fold  nN Sibling  ⏎ Span  t Trace  p Output"
	realmKeysText  = "q Quit  ←→ Fold  nN Sibling  ⏎ Task  t Trace  p Output"
	traceKeysText  = "q Quit  ←→ Fold  nN Sibling  ⏎ Span  o Task  p Output"
	spanKeysText   = "q Quit  ←→ Step  t Trace"
	outputKeysText = "q Quit  ↑↓ Scroll  l Log"
)

// The last line of each view is its keys at the left and one fact at the
// right, at 110 cells.
func TestTheLastLineOfEachViewIsItsKeysAndOneFact(t *testing.T) {
	const w = 110
	traces := map[string][]readapi.Span{traceA: agentTrace(leadPath, 0, 1, true)}
	h := tracesHost(traces)
	h.realmShow = teamRealm
	h.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`"`, 1)
	h.byPath = map[string][]string{leadPath: {toolExport(leadPath, traceA, 12, "Bash", "go vet ./...")}}
	socket := serveHost(t, h)

	t.Run("top", func(t *testing.T) {
		sim, _ := topScreen(t, serveHost(t, endedHost()), w)
		wantBar(t, sim, w, topKeysText, "2 ended")
	})
	t.Run("task", func(t *testing.T) {
		sim, _ := sizedView(t, socket, rex.View{Kind: rex.Task, ID: "tttt0001"}, w, 30)
		wantBar(t, sim, w, taskKeysText, "5 spans")
	})
	t.Run("realm", func(t *testing.T) {
		sim, _ := sizedView(t, socket, rex.View{Kind: rex.Realm, ID: "rrrr0001"}, w, 30)
		wantBar(t, sim, w, realmKeysText, "1 trace")
	})
	t.Run("trace", func(t *testing.T) {
		sim, _ := traceScreen(t, serveHost(t, traceHost(driverTrace())), w, 30, "")
		wantBar(t, sim, w, traceKeysText, "16 spans")
	})
	t.Run("span", func(t *testing.T) {
		sim, _ := spanScreen(t, serveHost(t, traceHost(threeTools())), w, 30, sid(13))
		wantBar(t, sim, w, spanKeysText, "2 of 3 siblings")
	})
	t.Run("output", func(t *testing.T) {
		p := newPrinter(numbered(0, 10), "a log line\n")
		p.end = true
		sim, _ := sizedView(t, serveHost(t, p.hostOf()), outputTarget, w, 30)
		wantBar(t, sim, w, outputKeysText, "exited 3  30m16s")
		rune_(sim, 'l')
		wantBar(t, sim, w, "q Quit  ↑↓ Scroll  l Output", "exited 3  30m16s")
	})
}

// A view that another view opened, with no Rex, has Esc Back after q Quit.
func TestAViewThatAnotherOpenedHasEscBack(t *testing.T) {
	const w = 110
	h := tracesHost(map[string][]readapi.Span{traceA: agentTrace(leadPath, 0, 1, true)})
	h.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`"`, 1)
	sim, _ := topScreen(t, serveHost(t, h), w)
	clickOn(t, sim, "tttt0001   lead")
	rune_(sim, 'o')
	wait(t, sim, "claude_code.tool")
	wantBar(t, sim, w, "q Quit  Esc Back  ←→ Fold  nN Sibling  ⏎ Span  t Trace  p Output", "5 spans")
}

// So has each other kind of view.
func TestEachKindOfViewThatAnotherOpenedHasEscBack(t *testing.T) {
	const w = 110
	h := tracesHost(map[string][]readapi.Span{traceA: agentTrace(leadPath, 0, 1, true)})
	h.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`"`, 1)
	p := newPrinter("the report\n", "")
	h.show, h.output, h.realmShow = p.show, p.output, teamRealm
	socket := serveHost(t, h)
	for _, c := range []struct {
		name, line string
		press      func(sim tcell.SimulationScreen)
		want       string
	}{
		{"realm", "team", func(sim tcell.SimulationScreen) { rune_(sim, 'o') }, realmKeysText},
		{"trace", "tttt0001   lead", func(sim tcell.SimulationScreen) { rune_(sim, 't') }, traceKeysText},
		{"output", "tttt0001   lead", func(sim tcell.SimulationScreen) { rune_(sim, 'p') }, outputKeysText},
		{"span", "tttt0001   lead", func(sim tcell.SimulationScreen) {
			rune_(sim, 't')
			wait(t, sim, "⏎ Span  o Task")
			wait(t, sim, "lead open |")
			key(sim, tcell.KeyEnter, 0)
		}, spanKeysText},
	} {
		t.Run(c.name, func(t *testing.T) {
			sim, _ := topScreen(t, socket, w)
			clickOn(t, sim, c.line)
			c.press(sim)
			wait(t, sim, strings.Replace(c.want, "q Quit  ", "q Quit  Esc Back  ", 1))
			key(sim, tcell.KeyEscape, 0)
		})
	}
}

// The key is reversed, and its word is not, in the terminal's own colors.
func TestTheKeyIsReversedAndTheWordIsNot(t *testing.T) {
	sim, _ := topScreen(t, serveHost(t, endedHost()), 110)
	wait(t, sim, "q Quit")
	waitFor(t, "the keys reversed and their words not", func() bool {
		cells, w, h := sim.GetContents()
		lock := sim.(sync.Locker)
		lock.Lock()
		defer lock.Unlock()
		row := cells[(h-1)*w : h*w]
		var got strings.Builder
		for _, c := range row {
			fg, bg, attr := c.Style.Decompose()
			if fg != tcell.ColorDefault || bg != tcell.ColorDefault {
				return false
			}
			if attr&tcell.AttrReverse != 0 {
				got.WriteString(cellText(c))
			}
		}
		return got.String() == "q←→⏎tpui/e"
	})
}

// The answer to a key that did nothing takes the whole line and goes at the
// next key and at a click, and a failed read shows again after it.
func TestTheAnswerToAKeyTakesTheLineAndGoesAtTheNextKeyOrClick(t *testing.T) {
	const why = "this line is no task: t opens the trace of a task"
	h := teamHost()
	sim, _ := topScreen(t, serveHost(t, h), 110)
	wait(t, sim, topKeysText)
	splitSub(t, sim)
	clickOn(t, sim, "team")
	rune_(sim, 't')
	wantTaken(t, sim, why)
	key(sim, tcell.KeyDown, 0)
	wait(t, sim, topKeysText)
	rune_(sim, 't')
	wantTaken(t, sim, why)
	clickOn(t, sim, "tttt0001   lead")
	wait(t, sim, topKeysText)

	h.mu.Lock()
	h.failList = true
	h.mu.Unlock()
	clickOn(t, sim, "team")
	rune_(sim, 't')
	wantTaken(t, sim, why)
	key(sim, tcell.KeyDown, 0)
	wantTaken(t, sim, "read failed: /sealab.realm/List answers 503 unavailable: the Runner does not answer")
	h.mu.Lock()
	h.failList = false
	h.mu.Unlock()
	wait(t, sim, topKeysText)
}

// What an error and a filter bring has no escape character, no newline and
// no tag of tview on the line.
func TestTheLineHoldsNoControlCharacterOfAnError(t *testing.T) {
	h := &host{read: "sealab.telemetry.read", realms: twoRealms, tasks: fourTasks, usageError: "the store\x1b[2J\n[red]cannot[:::https://x[]"}
	sim, _ := topScreen(t, serveHost(t, h), 140)
	wantTaken(t, sim, "read failed: no usage: /sealab.telemetry.read/Usage answers 503 unavailable: the store?[2J?[red]cannot[:::https://x[]")
}
