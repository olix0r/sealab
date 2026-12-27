package top

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

// redraw draws the tree on the screen and shows it.
func redraw(v *view, s tcell.Screen) {
	v.tree.Draw(s)
	s.Show()
}

// markView returns a tree of n tasks, running or not, drawn on a screen of w
// by h, with its mark and the screen. The clock of the mark is the test's.
func markView(t *testing.T, w, h, n int, state string) (*view, tcell.SimulationScreen) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	v := newView(ctx, newClient(""))
	snap := &snapshot{at: time.Now(), realms: []realm{{ID: "rrrr0001", Name: "team"}}, reader: "x"}
	for i := range n {
		snap.tasks = append(snap.tasks, task{ID: fmt.Sprintf("tttt%04d", i), Realm: "team", Label: "work", State: state})
	}
	v.endedShown = true
	// The tree grows with n: the realm does not fold when its tasks ended.
	v.folded["realm team"] = false
	v.update(snap, nil)
	sim := initialized(w, h)
	v.tree.SetRect(0, 0, w, h)
	redraw(v, sim)
	return v, sim
}

// The mark covers no text, and gives way when the table grows or the pane
// shrinks: the drawing is chosen again at each draw.
func TestTheMarkNeverCoversTextAndGivesWay(t *testing.T) {
	for n := 1; n < 30; n++ {
		v, sim := markView(t, 100, 30, n, "exited")
		marked := text(sim)
		v.tree.mark = nil
		bare := initialized(100, 30)
		redraw(v, bare)
		for y, line := range text(bare) {
			for x, r := range []rune(line) {
				// The border is the tether's, and the mark's own cells are no text.
				inside := x > 0 && x < 99 && y > 0 && y < 29
				if inside && r != ' ' && []rune(marked[y])[x] != r {
					t.Fatalf("%d tasks, mark %q: the mark covers %q at %d, %d", n, v.logo.shown, r, x, y)
				}
			}
		}
	}
	v, sim := markView(t, 100, 30, 3, "exited")
	if v.logo.shown != "life" {
		t.Fatalf("a short tree has the mark %q, want life", v.logo.shown)
	}
	seen := map[string]bool{}
	for _, w := range []int{64, 58} {
		for n := 1; n < 30; n++ {
			v, _ := markView(t, w, 30, n, "exited")
			seen[v.logo.shown] = true
		}
	}
	if !seen["tiny"] || !seen["bar"] || !seen["life"] {
		t.Errorf("a growing table gives the drawings %v, want each of the three", seen)
	}
	v.tree.SetRect(0, 0, 100, 9)
	sim.SetSize(100, 9)
	redraw(v, sim)
	if v.logo.shown == "life" {
		t.Errorf("a pane of 9 rows still has the life")
	}
}

// A screen that cannot show braille keeps the border of now.
type noBraille struct{ tcell.SimulationScreen }

func (noBraille) CanDisplay(r rune, _ bool) bool { return r < '⠀' || r > '⣿' }

func TestATerminalWithoutBrailleKeepsTheBorder(t *testing.T) {
	v, sim := markView(t, 100, 30, 3, "exited")
	plain := initialized(100, 30)
	v.tree.mark = nil
	redraw(v, plain)
	v.tree.mark = v.logo
	redraw(v, noBraille{sim})
	want := text(plain)
	// The border of a focused tree and of a plain one may differ: both
	// screens drew the same tree, so they match.
	if got := text(sim); !slices.Equal(got, want) {
		t.Errorf("a screen with no braille shows:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if v.logo.shown != "" || v.logo.hit(99, 29) {
		t.Errorf("the mark %q shows and is hit", v.logo.shown)
	}
}

// At rest, with no task that runs, nothing moves and no timer runs.
func TestAtRestNothingMoves(t *testing.T) {
	l := newLogo()
	if d := l.step(time.Unix(100, 0)); d != 0 || l.moving {
		t.Errorf("step at rest gives %v and moving %v, want 0 and false", d, l.moving)
	}
	v, _ := markView(t, 100, 30, 3, "exited")
	if v.logo.running || v.logo.moving {
		t.Errorf("a tree of tasks that ended has running %v and moving %v", v.logo.running, v.logo.moving)
	}
	v, _ = markView(t, 100, 30, 3, "running")
	if !v.logo.running {
		t.Errorf("a tree with a task that runs has no running")
	}
}

// While another view covers the tree in the same pane, the mark moves
// nothing.
func TestWhileAnotherViewCoversTheTreeTheMarkMovesNothing(t *testing.T) {
	l := newLogo()
	covered := true
	l.covered = func() bool { return covered }
	now := time.Unix(100, 0)
	l.poke(now)
	before := *l
	if d := l.step(now.Add(frameEvery)); d != 0 || l.moving {
		t.Errorf("a covered mark steps %v, moving %v", d, l.moving)
	}
	if l.at != before.at || l.phase != before.phase || l.live != before.live {
		t.Errorf("a covered mark moved")
	}
	covered = false
	if d := l.step(now.Add(2 * frameEvery)); d != frameEvery {
		t.Errorf("an uncovered mark steps %v", d)
	}

	v, _ := markView(t, 100, 30, 3, "running")
	if v.covered() {
		t.Errorf("the tree is covered with no view above it")
	}
	v.nav.push(&frame{root: tview.NewBox(), focus: func() tview.Primitive { return v.tree }, key: v.key})
	if !v.covered() {
		t.Errorf("the tree is not covered by a view in its place")
	}
}

// Under a realm scope only the tasks of that realm's tree make the mark blink,
// and a removed realm makes none blink.
func TestOnlyTheTasksOfTheScopeRealmRunTheMark(t *testing.T) {
	v := newTestView(t)
	v.realmID = "rrrr0002"
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	realms := []realm{{ID: "rrrr0001", Name: "a"}, {ID: "rrrr0002", Name: "b"}}
	read := func(tasks ...task) *snapshot { return &snapshot{at: at, realms: realms, tasks: tasks} }
	v.update(read(task{ID: "tttt0001", Realm: "a", State: "running"}, task{ID: "tttt0002", Realm: "b", State: "exited"}), nil)
	if v.running() {
		t.Errorf("a task outside the realm made the tree run")
	}
	v.update(read(task{ID: "tttt0001", Realm: "a", State: "running"}, task{ID: "tttt0002", Realm: "b", State: "running"}), nil)
	if !v.running() {
		t.Errorf("a running task of the realm did not make the tree run")
	}
	v.update(&snapshot{at: at, realms: realms[:1], tasks: []task{{ID: "tttt0001", Realm: "a", State: "running"}}}, nil)
	if !v.gone || v.running() {
		t.Errorf("a removed realm: gone %v, running %v", v.gone, v.running())
	}
}

// recordScreen is a screen that lists each cell that SetContent writes.
type recordScreen struct {
	tcell.Screen
	set [][2]int
}

func (r *recordScreen) SetContent(x, y int, primary rune, combining []rune, style tcell.Style) {
	r.set = append(r.set, [2]int{x, y})
	r.Screen.SetContent(x, y, primary, combining, style)
}

// A step of the mark that changes only the mark writes the cells of the mark
// and of its tether, and no other cell.
func TestAStepOfTheMarkWritesNoCellOutsideTheMark(t *testing.T) {
	for _, size := range [][2]int{{100, 30}, {30, 10}, {20, 10}} {
		v, sim := markView(t, size[0], size[1], 3, "running")
		rec := &recordScreen{Screen: sim}
		l := v.logo
		v.tree.Draw(rec)
		now := time.Unix(100, 0)
		l.poke(now)
		for i := range 40 {
			rec.set = nil
			now = now.Add(frameEvery)
			l.advance(now)
			if len(rec.set) == 0 {
				t.Fatalf("%dx%d, mark %q, step %d: the step wrote no cell", size[0], size[1], l.shown, i)
			}
			for _, c := range rec.set {
				onTether := c[0] == size[0]-1 || c[1] == 0 && c[0] >= l.from
				if !onTether && !l.hit(c[0], c[1]) {
					t.Fatalf("%dx%d, mark %q, step %d: the step wrote the cell %v outside the mark", size[0], size[1], l.shown, i, c)
				}
			}
		}
	}
}

// A step shows the same cells that a whole draw shows.
func TestAStepOfTheMarkShowsWhatAWholeDrawShows(t *testing.T) {
	v, sim := markView(t, 100, 30, 3, "running")
	l := v.logo
	now := time.Unix(100, 0)
	l.poke(now)
	for range 25 {
		now = now.Add(frameEvery)
		l.advance(now)
		sim.Show()
		got := text(sim)
		whole := initialized(100, 30)
		redraw(v, whole)
		l.screen = sim
		if want := text(whole); !slices.Equal(got, want) {
			t.Fatalf("at step %d the screen is\n%s\nwant\n%s", l.at, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}

// A mark that no draw has placed asks for a whole draw.
func TestAMarkNotDrawnAsksForAWholeDraw(t *testing.T) {
	l := newLogo()
	asked := 0
	l.redraw = func() { asked++ }
	l.poke(time.Unix(100, 0))
	l.advance(time.Unix(100, 0).Add(frameEvery))
	if asked != 1 {
		t.Errorf("a mark with no draw asked %d times for a whole draw, want 1", asked)
	}
}

// A step while another view covers the tree writes no cell: the screen is the
// other view's.
func TestACoveredStepWritesNoCell(t *testing.T) {
	v, sim := markView(t, 100, 30, 3, "running")
	rec := &recordScreen{Screen: sim}
	l := v.logo
	v.tree.Draw(rec)
	l.poke(time.Unix(100, 0))
	l.covered = func() bool { return true }
	rec.set = nil
	if d := l.advance(time.Unix(100, 0).Add(frameEvery)); d != 0 {
		t.Errorf("a covered step names the time %v, want 0", d)
	}
	if len(rec.set) != 0 {
		t.Errorf("a covered step wrote %d cells, want 0", len(rec.set))
	}
}

// endedScreen is a screen that says that Fini ran.
type endedScreen struct {
	tcell.Screen
}

func (endedScreen) finished() bool { return true }

// A step writes no cell on a screen that Stop finalized.
func TestAStepAfterFiniWritesNoCell(t *testing.T) {
	v, sim := markView(t, 100, 30, 3, "running")
	rec := &recordScreen{Screen: sim}
	l := v.logo
	v.tree.Draw(rec)
	l.poke(time.Unix(100, 0))
	l.screen = endedScreen{rec}
	rec.set = nil
	l.advance(time.Unix(100, 0).Add(frameEvery))
	if len(rec.set) != 0 {
		t.Errorf("a step after Fini wrote %d cells, want 0", len(rec.set))
	}
}
