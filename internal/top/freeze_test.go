package top

import (
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/rex"
)

// moves are the keys that move a selection in tview's Table.
var moves = []struct {
	k tcell.Key
	r rune
}{
	{tcell.KeyDown, 0}, {tcell.KeyUp, 0}, {tcell.KeyPgDn, 0}, {tcell.KeyPgUp, 0},
	{tcell.KeyHome, 0}, {tcell.KeyEnd, 0}, {tcell.KeyRune, 'j'}, {tcell.KeyRune, 'k'},
	{tcell.KeyRune, 'g'}, {tcell.KeyRune, 'G'}, {tcell.KeyEnter, 0},
}

// ends presses q and fails the test unless the view ends within a bound:
// a view that loops on its event goroutine reads no key again.
func ends(t *testing.T, sim tcell.SimulationScreen, done <-chan error) {
	t.Helper()
	key(sim, tcell.KeyRune, 'q')
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the view takes no key: q does not end it")
	}
}

// A table with no line takes each key and click that moves a selection as
// nothing: the tree of spans of a view with no span, the tree before its
// first read, and the tree under a filter that matches nothing.
func TestATableWithNoLineTakesEachKey(t *testing.T) {
	t.Run("the spans with Enter", func(t *testing.T) {
		sim, done := viewScreen(t, serveHost(t, teamHost()), rex.View{Kind: rex.Host})
		wait(t, sim, "spans")
		key(sim, tcell.KeyEnter, 0)
		for _, m := range moves {
			key(sim, m.k, m.r)
		}
		ends(t, sim, done)
	})
	t.Run("the spans with a click", func(t *testing.T) {
		sim, done := viewScreen(t, serveHost(t, teamHost()), rex.View{Kind: rex.Host})
		y := rowOf(t, sim, " spans ")
		sim.InjectMouse(10, y+2, tcell.Button1, tcell.ModNone)
		sim.InjectMouse(10, y+2, tcell.ButtonNone, tcell.ModNone)
		sim.InjectMouse(10, y+1, tcell.Button1, tcell.ModNone)
		sim.InjectMouse(10, y+1, tcell.ButtonNone, tcell.ModNone)
		for _, m := range moves {
			key(sim, m.k, m.r)
		}
		ends(t, sim, done)
	})
	t.Run("the tree before a read", func(t *testing.T) {
		sim, done := screen(t, serveHost(t, &host{failList: true}))
		wait(t, sim, "read failed: ")
		for _, m := range moves {
			key(sim, m.k, m.r)
		}
		ends(t, sim, done)
	})
	t.Run("the tree under a filter", func(t *testing.T) {
		sim, done := screen(t, serveHost(t, teamHost()))
		wait(t, sim, "idle")
		key(sim, tcell.KeyRune, '/')
		for _, r := range "zzz" {
			key(sim, tcell.KeyRune, r)
		}
		key(sim, tcell.KeyEnter, 0)
		wait(t, sim, "filter zzz")
		for _, m := range moves {
			key(sim, m.k, m.r)
		}
		ends(t, sim, done)
	})
}
