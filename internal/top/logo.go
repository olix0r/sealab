package top

import (
	"context"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

// The mark of brand/, drawn in braille in the bottom right corner of the
// tree's box, one dot for each cell of the drawing. Its tether is the right
// border, and runs on along the top border to the title. The mark rests when
// no task runs, in a form that follows the running tasks (see form.go), blinks
// when one runs, and plays the Game of Life when the Linker is busy or the
// tasks change (see "The view of a host" in docs/reference/telemetry.md).

// The drawings, from the first that fits.
const (
	markLife = "life"
	markTiny = "tiny"
	markBar  = "bar"
)

// A dot is a cell of the drawing: a character of braille is 2 dots wide and
// 4 high, and the mark with a life is 12 characters by 6, so 24 dots by 24.
// The tiny mark is 8 by 4, so 16 by 16.
const dots = 24

// kinds holds what stands at each dot: the row is y and the column x.
type kinds [dots][dots]uint8

// The kind of a dot.
const (
	dotNone = iota
	dotTrail
	dotWall
	dotTether
	dotLive
	dotCall
)

// grid holds the live cells of the chamber.
type grid [dots][dots]bool

// A wall of 2 dots stands around a chamber of 17 by 17 dots, with 2 dots of
// space above the wall and a tether of 1 dot at the right. The chamber
// stands at x and y from lifeWall to lifeSide-lifeWall below lifeUp.
const (
	lifeSide, lifeWall, lifeUp = 21, 2, 2
	lifeX, lifeY               = lifeSide / 2, lifeUp + lifeSide/2
	chamberLow, chamberHigh    = lifeWall, lifeSide - lifeWall
)

// The last row and the last column of the chamber share their characters
// with the wall: their cells live, and do not show.
const hiddenX, hiddenY = chamberHigh - 1, lifeUp + chamberHigh - 1

// reflect8 returns the cells of offs with the 8 mirrorings of the square
// around the centre.
func reflect8(offs [][2]int) grid {
	var g grid
	for _, o := range offs {
		for _, p := range [][2]int{o, {o[1], o[0]}} {
			for _, i := range []int{p[0], -p[0]} {
				for _, j := range []int{p[1], -p[1]} {
					g[lifeY+j][lifeX+i] = true
				}
			}
		}
	}
	return g
}

// pulsar is where the chamber rests when no task runs. Running tasks give
// it another form (see form.go).
var pulsar = reflect8([][2]int{{2, 1}, {2, 6}, {3, 1}, {3, 6}, {4, 1}, {4, 6}})

// seeds are what a call disturbs. After each, the pattern blooms for 14 to 17
// generations in this chamber and settles to the pulsar. The list is fixed:
// a seed chosen at random could settle to another pattern, or to none.
var seeds = [][][2]int{
	{{5, 0}, {8, 6}, {8, 4}, {4, 4}, {8, 2}, {6, 1}},
	{{6, 5}, {2, 1}, {5, 0}, {5, 5}, {4, 4}, {8, 0}, {5, 4}, {8, 3}, {7, 6}},
	{{4, 0}, {2, 2}, {8, 1}, {5, 3}, {3, 2}, {7, 7}, {3, 3}},
	{{0, 0}, {3, 0}, {2, 2}, {8, 6}, {2, 0}, {7, 5}, {4, 3}, {5, 4}, {8, 1}},
	{{5, 4}, {2, 1}, {8, 3}, {7, 5}, {7, 7}, {5, 5}, {5, 0}},
	{{4, 3}, {8, 6}, {2, 0}, {8, 8}, {1, 1}, {7, 4}, {5, 4}, {7, 7}},
	{{2, 0}, {0, 0}, {3, 1}, {3, 3}, {8, 5}},
	{{5, 0}, {1, 0}, {4, 0}, {7, 6}, {7, 3}, {8, 8}, {7, 7}, {4, 2}, {3, 3}},
}

// seeded returns the pulsar disturbed by seed i: the cells of the seed
// change.
func seeded(i int) grid {
	g, flip := pulsar, reflect8(seeds[i])
	for y := range g {
		for x := range g[y] {
			g[y][x] = g[y][x] != flip[y][x]
		}
	}
	return g
}

// bloom returns the next generation of g by the rules of the Game of Life,
// in a chamber that has dead cells around it.
func bloom(g grid) grid {
	var next grid
	for y := lifeUp + lifeWall; y < lifeUp+chamberHigh; y++ {
		for x := chamberLow; x < chamberHigh; x++ {
			n := 0
			for j := -1; j < 2; j++ {
				for i := -1; i < 2; i++ {
					if (i != 0 || j != 0) && g[y+j][x+i] {
						n++
					}
				}
			}
			next[y][x] = n == 3 || n == 2 && g[y][x]
		}
	}
	return next
}

// The small mark of grids.json, without its first two rows: idle and active.
var smallIdle = []string{
	"##############.=", "##############.=", "##__________##.=", "##__________##.=",
	"##___o__o___##.=", "##__oo__oo__...=", "##__________====", "##__________....",
	"##__oo__oo__##..", "##___o__o___##..", "##__________##..", "##__________##..",
	"##############..", "##############..",
}
var smallActive = []string{
	"##############.+",
	"##############.+",
	"##__________##.+",
	"##__oo__oo__##.+",
	"##_o--__--o_##.+",
	"##_o-____-o_...+",
	"##____oo____++++",
	"##____oo____....",
	"##_o-____-o_##..",
	"##_o--__--o_##..",
	"##__oo__oo__##..",
	"##__________##..",
	"##############..",
	"##############..",
}

// The parts of a drawing that no motion changes, made once: the wall, the
// tether and, for the tiny mark, each grid. lifeBase has the tether as
// dotTether, and lifeTether lists its dots.
var (
	lifeBase   kinds
	lifeTether [][2]int
	tinyBase   [2]kinds
)

func init() {
	for y := lifeUp; y < lifeUp+lifeSide; y++ {
		for x := range lifeSide {
			inner := x >= lifeWall && x < lifeSide-lifeWall && y >= lifeUp+lifeWall && y < lifeUp+lifeSide-lifeWall
			// The wall has a gap at the right, where the tether comes in.
			if !inner && (x < lifeSide-lifeWall || y < lifeY-1 || y > lifeY+1) {
				lifeBase[y][x] = dotWall
			}
		}
	}
	for x := lifeSide - lifeWall; x < dots; x++ {
		lifeBase[lifeY][x] = dotTether
		lifeTether = append(lifeTether, [2]int{x, lifeY})
	}
	for n, grid := range [][]string{smallIdle, smallActive} {
		for j, line := range grid {
			for i, c := range line {
				// The drawing is 14 rows high: 2 dots of space stand above it.
				tinyBase[n][j+2][i] = map[rune]uint8{'#': dotWall, 'o': dotLive, '=': dotTether, '+': dotCall}[c]
			}
		}
	}
}

// The phases of a call.
const (
	rests = iota
	comesIn
	blooms
	goesOut
)

const (
	frameEvery = time.Second / 12
	blinkEvery = 350 * time.Millisecond
	pulseRows  = 4
	// busyKeeps is how long the work that the Linker told of keeps a bloom
	// going.
	busyKeeps = 2 * time.Second
)

// pixel is one character of the picture of the mark.
type pixel struct {
	r     rune
	style tcell.Style
}

// markPicture is the characters of the mark: 12 by 6, or 8 by 4.
type markPicture [6][12]pixel

// logo is the mark and what moves in it. The application's goroutine alone
// reads and writes it, but for the clock, which sees ctx, queue and wake.
type logo struct {
	// shown is the drawing of the last draw: markLife, markTiny or markBar,
	// or empty when it drew none. x, y, cols and rows are the place of the
	// mark, and height the length of the tether in characters. The tether
	// runs from the cell from of the top border, which stands at row top, to
	// the right border, at column right, and down to the row end.
	shown            string
	x, y, cols, rows int
	height           int
	from, top        int
	right, end       int
	// screen is the screen of the last draw.
	screen tcell.Screen

	live  grid
	trail [dots][dots]uint8
	// form is where the chamber rests. want is the form of the work now, and
	// wantSeed the seed that blooms into it; names is that work, and shaped
	// says that the mark has seen some.
	form, want, wantSeed grid
	names                []string
	shaped               bool
	// rest counts the frames that the form still stands between two blooms.
	rest int
	// seed is the index of the seed of the last bloom, or -1.
	seed int

	phase, at int
	// until is when the work that the Linker told of is over.
	until time.Time

	// running says that a task runs: one dot of the chamber then differs at
	// times, blink while blinks is set.
	running, blinks bool
	blink           [2]int

	// pic is the picture of the drawing named by picOf, kept until the mark
	// moves; nil when none is.
	pic   *markPicture
	picOf string

	// covered says that another view has the screen in place of the tree.
	covered func() bool
	// lock is the application's lock. A step takes it to paint, as a draw of
	// tview does, because Stop takes it before it finalizes the screen.
	lock sync.Locker
	// intn returns a number from 0 below n.
	intn func(int) int

	// The clock runs while moving is set. ctx ends it, and queue runs a
	// function on the application's goroutine, and draws nothing. redraw asks
	// for a whole draw. A nil ctx is a mark with no clock. wake ends the wait
	// of the clock early.
	moving bool
	ctx    context.Context
	queue  func(func())
	redraw func()
	now    func() time.Time
	wake   chan struct{}
}

func newLogo() *logo {
	return &logo{live: pulsar, form: pulsar, want: pulsar, wantSeed: pulsar, seed: -1, intn: rand.IntN, wake: make(chan struct{}, 1), now: time.Now}
}

// fits returns the first drawing that covers no text, for a box at x, y of
// w by h.
func (l *logo) fits(screen tcell.Screen, x, y, w, h int) string {
	empty := func(cols, rows int) bool {
		if w < 3*cols || h < rows+4 {
			return false
		}
		// One row and two columns of air.
		for j := y + h - rows - 1; j < y+h-1; j++ {
			for i := x + w - cols - 2; i < x+w-1; i++ {
				if r, _, _, _ := screen.GetContent(i, j); r != ' ' && r != 0 {
					return false
				}
			}
		}
		return true
	}
	switch {
	case empty(12, 6):
		return markLife
	case empty(8, 4):
		return markTiny
	}
	return markBar
}

// draw draws the mark over the box at x, y of w by h, after the box.
func (l *logo) draw(screen tcell.Screen, x, y, w, h int) {
	l.shown = ""
	if w < 4 || h < 4 || !screen.CanDisplay('⣿', false) {
		return
	}
	l.shown = l.fits(screen, x, y, w, h)
	right, bottom := x+w-1, y+h-1
	l.cols, l.rows = 0, 0
	end := bottom + 1
	switch l.shown {
	case markLife:
		l.cols, l.rows = 12, 6
		end = bottom - l.rows + 1 + lifeY/4
	case markTiny:
		l.cols, l.rows = 8, 4
		end = bottom - l.rows + 1 + 2
	}
	l.x, l.y = right-l.cols+1, bottom-l.rows+1
	l.screen, l.top, l.right, l.end = screen, y, right, end

	// The tether, from the title along the top border, round the corner, and
	// down to the mark: it takes the cells of the border that the mark
	// leaves, and never a cell of the title.
	from := right
	for from > x+1 {
		if r, _, _, _ := screen.GetContent(from-1, y); r != tview.Borders.Horizontal && r != tview.Borders.HorizontalFocus {
			break
		}
		from--
	}
	l.from = from
	l.height = right - from + 1 + max(end-y-1, 0)
	l.paint(screen)
}

// paint draws the cells of the mark and of its tether, and no other, in the
// place that the last draw gave them.
func (l *logo) paint(screen tcell.Screen) {
	across, right, y, from, end := l.right-l.from, l.right, l.top, l.from, l.end
	head := -100
	switch l.phase {
	case comesIn:
		head = l.at
	case goesOut:
		head = l.height - l.at
	}
	for i := range l.height {
		style := textStyle
		if i > head-pulseRows && i < head+pulseRows || l.phase == blooms && l.shown == markBar && (i+l.at)%8 < 3 {
			style = styleOf(roleRunning).Bold(true)
		}
		switch {
		case i < across:
			screen.SetContent(from+i, y, '⠒', nil, style)
		case i == across:
			screen.SetContent(right, y, '⢲', nil, style)
		default:
			screen.SetContent(right, y+i-across, '⢸', nil, style)
		}
	}
	if l.shown == markBar {
		return
	}
	if l.pic == nil || l.picOf != l.shown {
		l.pic, l.picOf = l.picture(), l.shown
	}
	for j := range l.rows {
		for i := range l.cols {
			// The cells of the border above the mark's tether stay.
			if cx, cy := l.x+i, l.y+j; cx != right || cy >= end {
				screen.SetContent(cx, cy, l.pic[j][i].r, nil, l.pic[j][i].style)
			}
		}
	}
}

// advance steps the mark, and draws the cells of the mark alone. It asks for a
// whole draw when no draw placed the mark: the mark has no cells then.
func (l *logo) advance(now time.Time) time.Duration {
	d := l.step(now)
	if l.covered != nil && l.covered() {
		return d
	}
	if l.screen != nil && l.shown != "" {
		if l.lock != nil {
			l.lock.Lock()
			defer l.lock.Unlock()
		}
		if s, ok := l.screen.(interface{ finished() bool }); ok && s.finished() {
			return d
		}
		l.paint(l.screen)
		l.screen.Show()
	} else if l.redraw != nil {
		l.redraw()
	}
	return d
}

// dots returns the kind of each dot of the drawing that shows.
func (l *logo) dots() kinds {
	// With no task, the chamber has the color of its wall.
	live := uint8(dotLive)
	if !l.running && l.phase == rests {
		live = dotWall
	}
	var k kinds
	var blink [2]int
	if l.shown == markLife {
		k = lifeBase
		if l.phase == blooms {
			for _, d := range lifeTether {
				k[d[1]][d[0]] = dotCall
			}
		}
		for y := range k {
			for x := range k[y] {
				switch {
				case l.live[y][x]:
					k[y][x] = live
				case l.trail[y][x] > 0 && k[y][x] == dotNone:
					k[y][x] = dotTrail
				}
			}
		}
		for i := chamberLow; i < chamberHigh; i++ {
			k[lifeUp+chamberHigh-1][i], k[lifeUp+lifeWall+i-chamberLow][hiddenX] = dotNone, dotNone
		}
		blink = [2]int{chamberLow + l.blink[0]%16, lifeUp + lifeWall + l.blink[1]%16}
	} else {
		n := 0
		if l.phase == blooms && l.at/3%2 == 0 {
			n = 1
		}
		k = tinyBase[n]
		for y := range k {
			for x := range k[y] {
				if k[y][x] == dotLive {
					k[y][x] = live
				}
			}
		}
		blink = [2]int{2 + l.blink[0]%10, 4 + l.blink[1]%10}
	}
	if l.blinks && l.phase == rests {
		if k[blink[1]][blink[0]] == dotNone {
			k[blink[1]][blink[0]] = dotLive
		} else {
			k[blink[1]][blink[0]] = dotNone
		}
	}
	return k
}

// picture draws the characters of the mark from its dots. A character that
// holds a dot of the wall has the color of the text, always; else it is
// green for a live dot or a call, and blue for a trail.
func (l *logo) picture() *markPicture {
	k := l.dots()
	bits := [4][2]rune{{1, 8}, {2, 16}, {4, 32}, {64, 128}}
	var p markPicture
	for j := range l.rows {
		for i := range l.cols {
			var b rune
			var wall, green, trail bool
			for dy := range 4 {
				for dx := range 2 {
					switch k[j*4+dy][i*2+dx] {
					case dotNone:
						continue
					case dotWall:
						wall = true
					case dotLive, dotCall:
						green = true
					case dotTrail:
						trail = true
					}
					b |= bits[dy][dx]
				}
			}
			r := '⠀' + b
			if b == 0 {
				r = ' '
			}
			style := textStyle
			switch {
			case wall:
			case green:
				style = styleOf(roleRunning)
			case trail:
				style = styleOf(rolePlace)
			}
			p[j][i] = pixel{r, style}
		}
	}
	return &p
}

// hit says that x, y is on the mark.
func (l *logo) hit(x, y int) bool {
	return (l.shown == markLife || l.shown == markTiny) && x >= l.x && x < l.x+l.cols && y >= l.y && y < l.y+l.rows
}

// poke says that the Linker is busy: a call comes in, or the bloom goes on.
func (l *logo) poke(now time.Time) {
	l.until = now.Add(busyKeeps)
	if l.phase == rests {
		l.phase, l.at = comesIn, 0
		l.signal()
	}
	l.kick()
}

// cycle plays one whole call from its start.
func (l *logo) cycle() {
	l.phase, l.at, l.live, l.trail, l.pic = comesIn, 0, l.form, [dots][dots]uint8{}, nil
	l.signal()
	l.kick()
}

// work says whether a task runs.
func (l *logo) work(running bool) {
	if l.running != running {
		l.running, l.pic = running, nil
	}
	if running || l.phase != rests {
		l.kick()
	}
}

// signal ends the wait of the clock, so that a call starts at once.
func (l *logo) signal() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// kick starts the clock, unless it runs or another view covers the tree. The
// clock steps the mark until it rests and no task runs.
func (l *logo) kick() {
	if l.moving || l.ctx == nil || l.covered != nil && l.covered() {
		return
	}
	l.moving = true
	go l.clock()
}

// clock steps the mark on the application's goroutine, and waits for the
// time that each step names, until a step names none or ctx ends.
func (l *logo) clock() {
	next := make(chan time.Duration, 1)
	for {
		l.queue(func() { next <- l.advance(l.now()) })
		var d time.Duration
		select {
		case d = <-next:
		case <-l.ctx.Done():
			return
		}
		if d == 0 {
			return
		}
		select {
		case <-l.ctx.Done():
			return
		case <-l.wake:
		case <-time.After(d):
		}
	}
}

// step moves the mark by one frame, and returns the time to the next one, or
// 0 for none: then the clock stops, and kick starts it.
func (l *logo) step(now time.Time) time.Duration {
	if l.covered != nil && l.covered() {
		l.moving = false
		return 0
	}
	l.pic = nil
	if l.phase == rests {
		if !l.running {
			l.moving, l.blinks = false, false
			return 0
		}
		l.blinks = !l.blinks
		l.blink = [2]int{l.intn(16), l.intn(16)}
		if l.blinks {
			return blinkEvery
		}
		return 2*blinkEvery + time.Duration(l.intn(900))*time.Millisecond
	}
	l.at++
	for y := range l.trail {
		for x, v := range l.trail[y] {
			if v > 0 {
				l.trail[y][x]--
			}
		}
	}
	if l.phase == blooms {
		// The first frame plants the seed, also when the work is over. No
		// count of frames may keep a bloom going after that: some forms
		// settle in 8 generations, and would bloom a second time.
		over := l.at > 1 && now.After(l.until)
		if l.grow(over) && over {
			l.phase, l.at = goesOut, 0
		}
		return frameEvery
	}
	l.at += l.height / 10
	switch {
	case l.phase == comesIn && l.at > l.height:
		l.phase, l.at, l.rest = blooms, 0, 0
	case l.phase == goesOut && l.at > l.height+pulseRows:
		// The work may have changed while the pulse went up.
		l.phase, l.at = rests, 0
		if l.form != l.want {
			l.phase = blooms
		}
	}
	return frameEvery
}

// grow moves the chamber by one generation, and says whether the form of the
// work stands. While the work is not over, a new bloom disturbs the form
// after a short rest. The bloom of the pulsar has a seed of the list, and
// never the one before; the bloom of another form has the seed of its work.
// A form that is not the form of the work gives way after the rest, also when
// the work is over.
func (l *logo) grow(over bool) bool {
	var next grid
	switch {
	case l.live != l.form:
		next, l.rest = bloom(l.live), 3
	case l.rest > 0 || over && l.form == l.want:
		l.rest = max(l.rest-1, 0)
		return l.form == l.want
	default:
		l.form = l.want
		if l.form != pulsar {
			next = l.wantSeed
			break
		}
		i := l.intn(len(seeds) - 1)
		if i >= l.seed && l.seed >= 0 {
			i++
		}
		l.seed, next = i, seeded(i)
	}
	for y := range next {
		for x := range next[y] {
			switch {
			case next[y][x]:
				l.trail[y][x] = 0
			case l.live[y][x]:
				l.trail[y][x] = 3
			}
		}
	}
	l.live = next
	return next == l.form && l.form == l.want
}
