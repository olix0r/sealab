package top

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// sized runs the view of the socket on a screen of width by height.
func sized(t *testing.T, socket string, width, height int) tcell.SimulationScreen {
	t.Helper()
	sim := initialized(width, height)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, socket, sim) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return sim
}

// busyHost is a host with one realm and twelve running tasks, each with one
// row of Usage.
func busyHost() *host { return busyHostOf(12) }

// busyHostOf is a host with one realm, team, and n tasks in it.
func busyHostOf(n int) *host {
	var tasks []string
	var rows []readapi.UsageRow
	for i := 1; i <= n; i++ {
		id := fmt.Sprintf("tttt%04d", i)
		tasks = append(tasks, `{"id":"`+id+`","realm":"team","state":"running"}`)
		rows = append(rows, row("/rrrr0001/"+id, "big", 1, 1, 1, 1, 1, "2026-12-14T12:00:00Z"))
	}
	return &host{read: "sealab.telemetry.read", feed: make(chan string, 16),
		realms: `{"realms":[{"id":"rrrr0001","name":"team"}]}`,
		tasks:  `{"tasks":[` + strings.Join(tasks, ",") + `]}`,
		usage:  readapi.UsageOutput{Rows: rows}}
}

// the line / is on the row under the head while the tree scrolls: at the start,
// on each line that Down reaches, and after End and PgDn.
func TestTotalStaysUnderTheHeadWhenTheTreeScrolls(t *testing.T) {
	sim := sized(t, serveHost(t, busyHost()), 80, 24)
	stays := func(when string) {
		t.Helper()
		waitFor(t, "the line / under the head "+when, func() bool {
			l := text(sim)[2]
			return inOrder(l, []string{rootRow, "12"})
		})
		if l := text(sim)[1]; !inOrder(l, []string{"NAME", "STATE"}) {
			t.Errorf("the head is not on its row %s: %q", when, l)
		}
	}
	selected(t, sim, "team")
	stays("at the start")
	for i := 1; i <= 12; i++ {
		key(sim, tcell.KeyDown, 0)
		selected(t, sim, fmt.Sprintf("tttt%04d", i))
		stays(fmt.Sprintf("at task %d", i))
	}
	key(sim, tcell.KeyUp, 0)
	key(sim, tcell.KeyEnd, 0)
	selected(t, sim, "tttt0012")
	stays("after End")
	key(sim, tcell.KeyPgUp, 0)
	key(sim, tcell.KeyPgDn, 0)
	selected(t, sim, "tttt0012")
	stays("after PgDn")
}

// Up from the first line selects the line /.
func TestUpFromTheFirstLineSelectsTotal(t *testing.T) {
	h := teamHost()
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "idle")
	key(sim, tcell.KeyUp, 0)
	selected(t, sim, rootRow)
}

// A click on the line /, which sits in a fixed row, selects it.
func TestAClickOnTotalSelectsIt(t *testing.T) {
	h := teamHost()
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "idle")
	y := rowOf(t, sim, rootRow)
	clickAt(sim, 4, y)
	selected(t, sim, rootRow)
}

// A new line below the rows that the pane holds does not scroll the tree:
// the selected realm stays under the line / and selected.
func TestANewLineDoesNotScrollTheTree(t *testing.T) {
	// Without A1, the bad draw lasts until the next poll: the long wait
	// holds it on the screen while the test reads it.
	// The restore runs after Run ends, because it is registered before sized, and the view read pollEvery when Run made it.
	old := pollEvery
	pollEvery = 400 * time.Millisecond
	t.Cleanup(func() { pollEvery = old })
	h := busyHostOf(6)
	sim := sized(t, serveHost(t, h), 80, 24)
	selected(t, sim, "team")
	waitFor(t, "the line / with 6 tasks", func() bool { return inOrder(text(sim)[2], []string{rootRow, "6"}) })
	more := busyHostOf(7)
	h.mu.Lock()
	h.tasks, h.usage = more.tasks, more.usage
	h.mu.Unlock()
	waitFor(t, "the line / with 7 tasks", func() bool { return inOrder(text(sim)[2], []string{rootRow, "7"}) })
	if l := text(sim)[3]; !inOrder(l, []string{"team"}) {
		t.Errorf("the row under the line / is not the realm: %q", l)
	}
	selected(t, sim, "team")
}

// g and Home show the first line under the line /, and the line / is selected.
func TestGAndHomeShowTheFirstLineUnderTotal(t *testing.T) {
	for _, press := range []func(tcell.SimulationScreen){
		func(sim tcell.SimulationScreen) { key(sim, tcell.KeyRune, 'g') },
		func(sim tcell.SimulationScreen) { key(sim, tcell.KeyHome, 0) },
	} {
		sim := sized(t, serveHost(t, busyHost()), 80, 24)
		selected(t, sim, "team")
		for i := 1; i <= 12; i++ {
			key(sim, tcell.KeyDown, 0)
			selected(t, sim, fmt.Sprintf("tttt%04d", i))
		}
		press(sim)
		selected(t, sim, rootRow)
		waitFor(t, "team under the line /", func() bool { return inOrder(text(sim)[3], []string{"team"}) })
	}
}
