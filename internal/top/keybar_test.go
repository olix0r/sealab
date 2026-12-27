package top

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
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
	taskKeysText   = "q Quit  ←→ Fold  ⏎ Span  Tab Detail  t Trace  p Output"
	realmKeysText  = "q Quit  ←→ Fold  nN Sibling  ⏎ Task  t Trace  p Output"
	spanKeysText   = "q Quit  ←→ Step  t Trace"
	outputKeysText = "q Quit  ↑↓ Scroll  l Log"
)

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
