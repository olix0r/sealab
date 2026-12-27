package top

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

// simCell returns the rune and the style of the cell x, y of the screen.
func simCell(sim tcell.SimulationScreen, x, y int) (rune, tcell.Style) {
	cells, w, _ := sim.GetContents()
	lock := sim.(sync.Locker)
	lock.Lock()
	defer lock.Unlock()
	c := cells[y*w+x]
	if len(c.Runes) == 0 {
		return ' ', c.Style
	}
	return c.Runes[0], c.Style
}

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

// The first drawing that fits shows, and a drawing that would cover text
// gives way.
func TestTheFirstDrawingThatFitsShows(t *testing.T) {
	for _, c := range []struct {
		name string
		w, h int
		text [2]int // a cell with text, or {-1, -1}
		want string
	}{
		{"wide and high", 40, 10, [2]int{-1, -1}, "life"},
		{"a column short for the life", 35, 10, [2]int{-1, -1}, "tiny"},
		{"a row short for the life", 40, 9, [2]int{-1, -1}, "tiny"},
		{"a column short for the tiny", 23, 10, [2]int{-1, -1}, "bar"},
		{"a row short for the tiny", 40, 7, [2]int{-1, -1}, "bar"},
		// Box 40 by 10: right 39, bottom 9; the life takes columns 28 to 39 and
		// rows 4 to 9, with air in row 3 and in columns 26 and 27.
		{"text in the row of air", 40, 10, [2]int{30, 3}, "tiny"},
		{"text in the first column of air", 40, 10, [2]int{27, 6}, "tiny"},
		{"text in the second column of air", 40, 10, [2]int{26, 6}, "tiny"},
		{"text just outside the air", 40, 10, [2]int{25, 6}, "life"},
		{"text under the life only", 40, 10, [2]int{28, 4}, "tiny"},
		{"text above the tiny", 40, 10, [2]int{34, 4}, "tiny"},
		{"text in the tiny", 40, 10, [2]int{34, 6}, "bar"},
	} {
		sim := initialized(c.w, c.h)
		if c.text[0] >= 0 {
			sim.SetContent(c.text[0], c.text[1], 'x', nil, tcell.StyleDefault)
		}
		l := newLogo()
		l.draw(sim, 0, 0, c.w, c.h)
		sim.Show()
		if l.shown != c.want {
			t.Errorf("%s: the mark is %q, want %q", c.name, l.shown, c.want)
		}
	}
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

// The tether is the right border from the mark up, the corner, and the top
// border back to the title.
func TestTheTetherIsTheBorderFromTheMarkToTheTitle(t *testing.T) {
	v, sim := markView(t, 60, 20, 2, "exited")
	if v.logo.shown != "life" {
		t.Fatalf("the mark is %q", v.logo.shown)
	}
	lines := []rune(text(sim)[0])
	title := strings.Index(string(lines), " realms and tasks ")
	if title < 0 {
		t.Fatalf("no title in %q", string(lines))
	}
	for x := title + len(" realms and tasks "); x < 59; x++ {
		if r, _ := simCell(sim, x, 0); r != '⠒' {
			t.Errorf("top border at %d is %q, want the tether", x, r)
		}
	}
	if r, _ := simCell(sim, 59, 0); r != '⢲' {
		t.Errorf("the corner is %q, want ⢲", r)
	}
	for y := 1; y < v.logo.y+3; y++ {
		if r, _ := simCell(sim, 59, y); r != '⢸' {
			t.Errorf("right border at row %d is %q, want the tether", y, r)
		}
	}
	// The rest of the border stays.
	if r, _ := simCell(sim, 0, 0); r != tview.Borders.TopLeft && r != tview.Borders.TopLeftFocus {
		t.Errorf("the left corner is %q", r)
	}
	if r, _ := simCell(sim, 5, 19); r != '─' && r != '═' {
		t.Errorf("the bottom border is %q", r)
	}
	if r, _ := simCell(sim, 0, 10); r != '│' && r != '║' {
		t.Errorf("the left border is %q", r)
	}
}

// The tether ends at the title: a box so narrow that the title reaches the
// corner keeps its title whole.
func TestTheTetherNeverCoversTheTitle(t *testing.T) {
	sim := initialized(30, 10)
	for x, r := range " realms and tasks " {
		sim.SetContent(1+x, 0, r, nil, tcell.StyleDefault)
	}
	for x := 19; x < 29; x++ {
		sim.SetContent(x, 0, tview.Borders.Horizontal, nil, tcell.StyleDefault)
	}
	l := newLogo()
	l.draw(sim, 0, 0, 30, 10)
	sim.Show()
	for x, want := range " realms and tasks " {
		if r, _ := simCell(sim, 1+x, 0); r != want {
			t.Errorf("the title cell %d is %q, want %q", x, r, want)
		}
	}
	if r, _ := simCell(sim, 19, 0); r != '⠒' {
		t.Errorf("the tether starts at %q, want ⠒ right after the title", r)
	}
	// With the title at the corner, the tether is the corner alone.
	sim = initialized(20, 10)
	for x, r := range " realms and tasks " {
		sim.SetContent(1+x, 0, r, nil, tcell.StyleDefault)
	}
	l.draw(sim, 0, 0, 20, 10)
	sim.Show()
	if r, _ := simCell(sim, 18, 0); r != ' ' {
		t.Errorf("the title ends at %q", r)
	}
	if r, _ := simCell(sim, 19, 0); r != '⢲' {
		t.Errorf("the corner is %q", r)
	}
}

// markCells returns the runes and the styles of the mark's cells.
func markCells(sim tcell.SimulationScreen, l *logo) (string, []tcell.Style) {
	var b strings.Builder
	var styles []tcell.Style
	for y := l.y; y < l.y+l.rows; y++ {
		for x := l.x; x < l.x+l.cols; x++ {
			r, s := simCell(sim, x, y)
			b.WriteRune(r)
			styles = append(styles, s)
		}
		b.WriteByte('\n')
	}
	return b.String(), styles
}

// holdsWall says that a character of the mark holds a dot of the wall.
func holdsWall(l *logo, i, j int) bool {
	base := lifeBase
	if l.shown == "tiny" {
		base = tinyBase[0]
	}
	for dy := range 4 {
		for dx := range 2 {
			if base[j*4+dy][i*2+dx] == dotWall {
				return true
			}
		}
	}
	return false
}

// A character that holds a dot of the wall has the color of the text,
// whatever moves, and the colors are the roles of the theme.
func TestACharacterWithAWallDotHasTheColorOfTheText(t *testing.T) {
	for _, mark := range []string{"life", "tiny"} {
		v, sim := markView(t, 100, 30, 3, "running")
		l := v.logo
		if mark == "tiny" {
			v, sim = markView(t, 34, 16, 1, "running")
			l = v.logo
		}
		if l.shown != mark {
			t.Fatalf("the mark is %q, want %q", l.shown, mark)
		}
		l.poke(time.Unix(100, 0))
		now := time.Unix(100, 0)
		greens := 0
		for f := range 80 {
			now = now.Add(frameEvery)
			l.step(now)
			if f%7 == 0 {
				l.work(true)
			}
			l.blinks = f%2 == 0
			redraw(v, sim)
			_, styles := markCells(sim, l)
			for j := range l.rows {
				for i := range l.cols {
					s := styles[j*l.cols+i]
					if s == styleOf(roleRunning) {
						greens++
					}
					if l.x+i == 99 || l.x+i == 29 {
						continue
					}
					if holdsWall(l, i, j) && s != textStyle {
						t.Fatalf("%s, frame %d: the character %d, %d holds a wall dot and has the style %v", mark, f, i, j, s)
					}
				}
			}
		}
		if greens == 0 {
			t.Errorf("%s: no character was ever green", mark)
		}
		for _, s := range []tcell.Style{styleOf(roleRunning), styleOf(rolePlace)} {
			if s == textStyle {
				t.Errorf("a role has the style of the text")
			}
		}
	}
}

// The last row and the last column of the chamber share their characters with
// the wall: their cells live, and do not show.
func TestTheLastRowAndColumnOfTheChamberDoNotShow(t *testing.T) {
	v, sim := markView(t, 100, 30, 3, "exited")
	l := v.logo
	redraw(v, sim)
	rest, _ := markCells(sim, l)
	for _, d := range [][2]int{{10, 20}, {18, 10}, {18, 20}, {2, 20}, {18, 4}} {
		l.live = pulsar
		l.live[d[1]][d[0]] = true
		l.pic = nil
		redraw(v, sim)
		if got, _ := markCells(sim, l); got != rest {
			t.Errorf("a live cell at %v shows:\n%s\nwant\n%s", d, got, rest)
		}
	}
	// A cell of the chamber that is not last shows.
	l.live = pulsar
	l.live[5][5] = true
	l.pic = nil
	redraw(v, sim)
	if got, _ := markCells(sim, l); got == rest {
		t.Errorf("a live cell at 5, 5 does not show")
	}
}

// With NO_COLOR, which makes the screen mono, the mark moves and has no color.
func TestWithNoColorTheMarkMovesAndHasNoColor(t *testing.T) {
	v, sim := markView(t, 100, 30, 3, "running")
	l := v.logo
	mono := started{sim, true, new(atomic.Bool)}
	now := time.Unix(100, 0)
	l.poke(now)
	seen := map[string]bool{}
	for range 60 {
		now = now.Add(frameEvery)
		l.step(now)
		redraw(v, mono)
		got, styles := markCells(sim, l)
		seen[got] = true
		for i, s := range styles {
			if fg, bg, _ := s.Decompose(); fg != tcell.ColorDefault || bg != tcell.ColorDefault {
				t.Fatalf("the cell %d has the colors %v %v", i, fg, bg)
			}
		}
	}
	if len(seen) < 10 {
		t.Errorf("the mark showed %d pictures in 60 frames", len(seen))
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

// With a task that runs, one dot of the chamber differs for 350 ms, then none
// for 0.7 to 1.6 s.
func TestARunningTaskBlinksOneDot(t *testing.T) {
	v, sim := markView(t, 100, 30, 3, "running")
	l := v.logo
	redraw(v, sim)
	rest, _ := markCells(sim, l)
	now := time.Unix(100, 0)
	for _, c := range [][2]int{{3, 4}, {12, 17}, {17, 19}, {2, 16}, {9, 9}} {
		l.blink = [2]int{c[0] - 2, c[1] - 4}
		l.blinks, l.pic = true, nil
		redraw(v, sim)
		got, _ := markCells(sim, l)
		diff := 0
		g, r := []rune(got), []rune(rest)
		for i := range g {
			if g[i] != r[i] {
				diff++
			}
		}
		if diff != 1 {
			t.Errorf("the dot %v changes %d characters, want 1", c, diff)
		}
	}
	l.blinks, l.pic = false, nil
	l.intn = func(n int) int { return n / 2 }
	l.work(true)
	if d := l.step(now); d != blinkEvery || !l.blinks {
		t.Errorf("the first step gives %v and blinks %v, want %v and true", d, l.blinks, blinkEvery)
	}
	for _, n := range []int{0, 450, 899} {
		l.intn = func(int) int { return n }
		l.blinks = true
		d := l.step(now)
		if d < 700*time.Millisecond || d > 1600*time.Millisecond || l.blinks {
			t.Errorf("the rest after a blink is %v (blinks %v), want 0.7 to 1.6 s", d, l.blinks)
		}
	}
	l.running = false
	if d := l.step(now); d != 0 || l.moving {
		t.Errorf("a task that ended leaves the mark at %v, moving %v", d, l.moving)
	}
}

// film plays the mark from a poke, one frame at a time, and returns the
// phases that it passed and the frames that it took.
func film(l *logo, now time.Time, max int) (phases []int, frames int) {
	for frames = 0; frames < max; frames++ {
		now = now.Add(frameEvery)
		d := l.step(now)
		if len(phases) == 0 || phases[len(phases)-1] != l.phase {
			phases = append(phases, l.phase)
		}
		if d == 0 {
			break
		}
		if l.phase != rests && d != frameEvery {
			panic(fmt.Sprintf("a frame of the film lasts %v", d))
		}
	}
	return phases, frames
}

// When the Linker is busy, a pulse goes down the tether, the chamber blooms
// and settles to the pulsar, and a pulse goes back up.
func TestWhenTheLinkerIsBusyTheMarkPlaysItsFilm(t *testing.T) {
	v, sim := markView(t, 100, 30, 3, "exited")
	l := v.logo
	now := time.Unix(100, 0)
	l.poke(now)
	if l.phase != comesIn {
		t.Fatalf("a poke at rest gives the phase %d, want %d", l.phase, comesIn)
	}
	pulsed := map[int]bool{}
	var phases []int
	for f := range 400 {
		now = now.Add(frameEvery)
		d := l.step(now)
		redraw(v, sim)
		if len(phases) == 0 || phases[len(phases)-1] != l.phase {
			phases = append(phases, l.phase)
		}
		if l.phase == comesIn || l.phase == goesOut {
			for y := 1; y < 20; y++ {
				if _, s := simCell(sim, 99, y); s == styleOf(roleRunning).Bold(true) {
					pulsed[l.phase] = true
				}
			}
		}
		if d == 0 {
			if f < 24 {
				t.Errorf("the film ends after %d frames", f)
			}
			break
		}
	}
	if want := []int{comesIn, blooms, goesOut, rests}; !slices.Equal(phases, want) {
		t.Errorf("the phases are %v, want %v", phases, want)
	}
	if !pulsed[comesIn] || !pulsed[goesOut] {
		t.Errorf("the pulse showed on the tether going down %v and up %v", pulsed[comesIn], pulsed[goesOut])
	}
	if l.live != pulsar {
		t.Errorf("the chamber does not end at the pulsar")
	}
	// A frame of the film lasts one twelfth of a second.
	if frameEvery != time.Second/12 {
		t.Errorf("the frame lasts %v", frameEvery)
	}
}

// While the Linker stays busy the chamber blooms again from another seed.
func TestWhileTheLinkerStaysBusyItBloomsFromAnotherSeed(t *testing.T) {
	l := newLogo()
	now := time.Unix(100, 0)
	l.poke(now)
	var used []int
	last := -1
	for range 1200 {
		now = now.Add(frameEvery)
		l.poke(now)
		l.step(now)
		if l.seed >= 0 && l.seed != last {
			used = append(used, l.seed)
			last = l.seed
		}
		if len(used) == 8 {
			break
		}
	}
	if len(used) < 8 {
		t.Fatalf("a busy Linker made %d blooms in 100 s", len(used))
	}
	for i := 1; i < len(used); i++ {
		if used[i] == used[i-1] {
			t.Errorf("the bloom %d has the seed %d again", i, used[i])
		}
	}
	// When the Linker is no longer busy the film ends.
	for range 400 {
		now = now.Add(frameEvery)
		if l.step(now) == 0 {
			return
		}
	}
	t.Errorf("the film does not end when the Linker is no longer busy")
}

// Each seed settles to the pulsar.
func TestEachSeedSettlesToThePulsar(t *testing.T) {
	if len(seeds) == 0 {
		t.Fatal("no seeds")
	}
	for i := range seeds {
		g := seeded(i)
		if g == pulsar {
			t.Errorf("seed %d leaves the pulsar as it is", i)
		}
		n := 0
		for ; g != pulsar && n < 60; n++ {
			g = bloom(g)
		}
		if g != pulsar || n < 3 {
			t.Errorf("seed %d reaches the pulsar after %d generations: %v", i, n, g == pulsar)
		}
	}
}

// The small mark is the grids of brand/ without their first two rows.
func TestTheSmallMarkIsTheGridsOfTheBrand(t *testing.T) {
	data, err := os.ReadFile("../../brand/grids.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct{ States map[string][]string }
	if err := json.Unmarshal(data, &g); err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string][]string{"idle": smallIdle, "active": smallActive} {
		if want := g.States[name][2:]; !slices.Equal(got, want) {
			t.Errorf("the small %s grid is\n%q\nwant\n%q", name, got, want)
		}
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

// A double click on the mark plays one whole call from its start, also while
// one plays; a single click does nothing; the wheel scrolls the tree.
func TestTheMouseOnTheMark(t *testing.T) {
	v, sim := markView(t, 100, 40, 60, "exited")
	l := v.logo
	if l.shown == "bar" || l.shown == "" {
		t.Fatalf("the mark is %q", l.shown)
	}
	x, y := l.x+3, l.y+2
	if !l.hit(x, y) || l.hit(l.x-1, y) || l.hit(x, l.y-1) {
		t.Errorf("hit is wrong at the mark's edge")
	}
	handle := func(action tview.MouseAction, x, y int) {
		ev := tcell.NewEventMouse(x, y, tcell.Button1, tcell.ModNone)
		v.tree.MouseHandler()(action, ev, func(tview.Primitive) {})
	}
	row, _ := v.tree.GetSelection()
	handle(tview.MouseLeftDown, x, y)
	handle(tview.MouseLeftClick, x, y)
	if l.phase != rests {
		t.Errorf("a single click on the mark plays the call")
	}
	if got, _ := v.tree.GetSelection(); got != row {
		t.Errorf("a click on the mark moved the selection from %d to %d", row, got)
	}
	handle(tview.MouseLeftDoubleClick, x, y)
	if l.phase != comesIn || l.at != 0 {
		t.Errorf("a double click gives the phase %d at %d, want %d at 0", l.phase, l.at, comesIn)
	}
	for range 20 {
		l.step(time.Unix(100, 0))
	}
	if l.phase == comesIn && l.at == 0 {
		t.Fatalf("the call does not play")
	}
	l.live[8][8] = !l.live[8][8]
	handle(tview.MouseLeftDoubleClick, x, y)
	if l.phase != comesIn || l.at != 0 || l.live != pulsar {
		t.Errorf("a double click while the call plays does not start it again")
	}
	off, _ := v.tree.GetOffset()
	handle(tview.MouseScrollDown, x, y)
	if now, _ := v.tree.GetOffset(); now != off+1 {
		t.Errorf("the wheel over the mark moved the offset from %d to %d", off, now)
	}
	_ = sim
}

// The mark is part of the tree's draw, and a picture of it is a fixed
// grid: the picture is kept between the draws of one generation.
func TestThePictureOfOneGenerationIsKept(t *testing.T) {
	v, sim := markView(t, 100, 30, 3, "exited")
	l := v.logo
	if l.pic == nil {
		t.Fatalf("no picture after a draw")
	}
	p := l.pic
	redraw(v, sim)
	if l.pic != p {
		t.Errorf("a draw at rest made a new picture")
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
