package top

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"tangled.org/olix0r.net/sealab/internal/rex"
)

// pollEvery is the time between two reads of the lists and of Usage.
var pollEvery = 2 * time.Second

// foldAfter is how long a realm in which something ran stays open after the
// last read that saw it run. The next task of a team starts some seconds
// after the last one ends, and a tree that folds and unfolds in that gap
// jumps.
var foldAfter = 30 * time.Second

const (
	// drawEvery is the least time between two draws of a tree of spans: the
	// attributes that arrive between them are written at the second, so a
	// replay of many exports is not as many fills.
	drawEvery = 100 * time.Millisecond
)

// retryFirst and retryMost bound the wait before a Follow that ended starts
// again: the wait doubles from the first to the most, and is the first
// again after a Follow that gave a line.
var retryFirst, retryMost = time.Second, 30 * time.Second

// Option changes what Run does.
type Option func(*config)

type config struct {
	rex   *rex.Rex
	realm string
}

// WithRex lets the view open a task, a realm or the host in a pane of Rex,
// as r says. Without it the view opens it in place of the tree.
func WithRex(r *rex.Rex) Option { return func(c *config) { c.rex = r } }

// WithRealm starts the tree at the realm with the id: its line stands in the
// place of the line /, and below it is what is below the realm.
func WithRealm(id string) Option { return func(c *config) { c.realm = id } }

// Run shows the view of the socket on screen until the user ends it, with q
// or Ctrl-C, or ctx ends. It changes nothing on the host. The caller starts
// screen with its Init and sees that error: tview's SetScreen calls Init,
// drops its error, and then panics on a screen that did not start.
func Run(ctx context.Context, socket string, screen tcell.Screen, opts ...Option) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var cfg config
	for _, o := range opts {
		o(&cfg)
	}
	v := newView(ctx, newClient(socket))
	v.nav.rex = cfg.rex
	v.realmID = cfg.realm
	return runApp(ctx, v.app, screen, func() { go v.poll(ctx); go v.watch(ctx) })
}

// runApp runs app on screen until it stops or ctx ends, and calls start
// when app is about to run.
func runApp(ctx context.Context, app *tview.Application, screen tcell.Screen, start func()) error {
	app.SetScreen(started{screen, screen.Colors() < 8, new(atomic.Bool)})
	// tview's EnableMouse sets the screen's mode only when the screen is
	// there, and its Run does so only for a screen that it makes: so after
	// SetScreen.
	app.EnableMouse(true)
	// The watch of ctx starts after the first draw: a Stop before Run would
	// make Run open a terminal of its own in place of screen.
	var once sync.Once
	app.SetAfterDrawFunc(func(tcell.Screen) {
		once.Do(func() {
			go func() {
				<-ctx.Done()
				app.Stop()
			}()
		})
	})
	start()
	return app.Run()
}

// started is a screen that its caller started: its Init does nothing. A
// screen of fewer than 8 colors, which is also what tcell says of a terminal
// with NO_COLOR set, shows no color: mono drops the colors of each cell and
// keeps its attributes.
type started struct {
	tcell.Screen
	mono bool
	// ended is set by Fini: a use of the screen after it races with the
	// terminal's restore.
	ended *atomic.Bool
}

func (s started) Fini() {
	s.ended.Store(true)
	s.Screen.Fini()
}

// finished says that Fini ran.
func (s started) finished() bool { return s.ended.Load() }

func (s started) SetContent(x, y int, r rune, comb []rune, style tcell.Style) {
	if s.mono {
		style = withoutColor(style)
	}
	s.Screen.SetContent(x, y, r, comb, style)
}

func (started) Init() error { return nil }

// EnableMouse asks the terminal for buttons, the wheel and drags, and never
// for movements, whatever flags the caller gives: tview asks for all events.
// A terminal can send Escape as one byte, tcell waits 50 ms for what follows
// it, and a movement in that time takes the Escape with it.
func (s started) EnableMouse(...tcell.MouseFlags) {
	s.Screen.EnableMouse(tcell.MouseButtonEvents | tcell.MouseDragEvents)
}

// view is the screen: the tree, and one line of status or of the filter
// below it.
type view struct {
	ctx context.Context
	// every is the time between two polls. The view reads pollEvery once,
	// when it is made, because a test sets pollEvery and poll can outlive Run.
	every  time.Duration
	app    *tview.Application
	c      *client
	panes  *tview.Flex
	tree   *fitTable
	logo   *logo
	status *statusBar
	filter *tview.InputField
	bottom *tview.Pages

	// The fields below are read and written on the application's goroutine
	// alone.
	snap     *snapshot
	err      string
	all      []line
	lastAll  []line
	shown    []line
	selected string
	filterOn string
	// folded holds the person's choice for each line that the person folded
	// or unfolded: true for folded. idle holds the keys of the realms that
	// fold with no choice, and busyAt the time of the last read that saw
	// something run below a realm. hiddenBy is the count of lines that each
	// fold hides, as the last fill of the tree left them. realmID, when it is
	// not empty, is the realm that the tree starts at, and gone says that the
	// lists no longer hold it.
	folded map[string]bool
	idle   map[string]bool
	busyAt map[string]time.Time
	// split holds the keys of the realms that the person split from the line
	// of their one daemon or task.
	split    map[string]bool
	hiddenBy map[string]int
	realmID  string
	gone     bool
	// endedShown says that the tree shows the tasks that ended. hidden is
	// the count of lines that the last fill of the tree left out for that,
	// and ended the count of lines of ended tasks in v.all.
	endedShown bool
	hidden     int
	ended      int
	cpuBefore  map[string]cpuRead
	filling    bool
	// note is the last thing that o did not do, or empty.
	note string
	// noteFailed says that note is a failure of a call of rex.
	noteFailed bool
	// nav opens a line's view in a pane of Rex or in place of the tree.
	nav *nav
}

type cpuRead struct {
	usec uint64
	at   time.Time
}

func newView(ctx context.Context, c *client) *view {
	v := &view{ctx: ctx, c: c, every: pollEvery, app: tview.NewApplication(), folded: map[string]bool{}, busyAt: map[string]time.Time{}, split: map[string]bool{}}
	// A table is selectable only while it holds a line: tview's Table looks
	// for a selectable row with no end when a key or a click moves the
	// selection of a table whose rows are selectable and that has none but
	// its fixed head, and the view then takes no key again.
	v.tree = &fitTable{Table: tview.NewTable().SetSelectedStyle(selectedStyle).SetSelectable(false, false).SetFixed(2, 0), fixed: 2, fit: func(int) { v.fillTree(); v.fillStatus() }}
	v.tree.double = v.doubleClick
	v.logo = newLogo()
	v.logo.ctx, v.logo.queue, v.logo.covered, v.logo.lock = ctx, v.queueOnly, v.covered, v.app
	v.logo.redraw = func() { go v.app.Draw() }
	v.tree.mark = v.logo
	v.tree.SetBorder(true).SetTitle(strongTitle(" realms and tasks "))
	v.tree.SetSelectionChangedFunc(func(row, _ int) {
		if i := lineAt(row, len(v.shown)); !v.filling && i >= 0 {
			v.selected = v.shown[i].key
		}
	})
	v.tree.SetSelectedFunc(func(int, int) { v.openSelected(line.viewOf) })
	v.status = newStatusBar()
	v.filter = tview.NewInputField().SetLabel("filter: ")
	v.filter.SetDoneFunc(func(key tcell.Key) {
		if key == tcell.KeyEnter {
			v.filterOn = v.filter.GetText()
		} else {
			v.filterOn = ""
		}
		v.bottom.SwitchToPage("status")
		v.app.SetFocus(v.tree)
		v.fillTree()
		v.fillStatus()
	})
	v.bottom = tview.NewPages().AddPage("status", v.status, true, true).AddPage("filter", v.filter, true, false)
	v.panes = tview.NewFlex().SetDirection(tview.FlexRow).AddItem(v.tree, 0, 1, true).AddItem(v.bottom, 1, 0, false)
	v.nav = newNav(ctx, v.app, c, nil)
	v.nav.start(&frame{root: v.panes, focus: func() tview.Primitive { return v.tree }, key: v.key, hush: func() { v.say("") }})
	v.fillStatus()
	return v
}

// key acts on the keys that hold for the whole screen, and passes the
// others to the pane that has the focus.
func (v *view) key(ev *tcell.EventKey) *tcell.EventKey {
	if v.app.GetFocus() == v.filter {
		return ev
	}
	switch {
	case ev.Key() == tcell.KeyRune && ev.Rune() == 'q':
		v.app.Stop()
	case letterOf(ev) == 'o':
		v.openSelected(line.viewOf)
	case letterOf(ev) == 't':
		v.openSelected(line.traceOf)
	case letterOf(ev) == 'p':
		v.openSelected(line.outputOf)
	case letterOf(ev) == 'u':
		v.openSelected(line.usageOf)
	case ev.Key() == tcell.KeyRune && ev.Rune() == '/':
		v.filter.SetText(v.filterOn)
		v.bottom.SwitchToPage("filter")
		v.app.SetFocus(v.filter)
	case ev.Key() == tcell.KeyLeft:
		v.fold()
	case ev.Key() == tcell.KeyRight:
		v.unfold()
	case ev.Key() == tcell.KeyRune && ev.Rune() == 'i':
		v.info()
	case ev.Key() == tcell.KeyRune && ev.Rune() == 'e':
		v.endedShown = !v.endedShown
		v.fillTree()
		v.fillStatus()
	case ev.Key() == tcell.KeyHome || ev.Key() == tcell.KeyRune && ev.Rune() == 'g':
		// The Table selects the line / and leaves the offset: show the first
		// line under the line /.
		v.tree.ScrollToBeginning()
		return ev
	case ev.Key() == tcell.KeyEscape:
		if v.filterOn != "" {
			v.filterOn = ""
			v.fillTree()
			v.fillStatus()
		}
	default:
		return ev
	}
	return nil
}

// queue runs f on the application's goroutine and draws, and returns when f
// is queued or ctx has ended.
func (v *view) queue(f func()) { queueOf(v.ctx, v.app.QueueUpdateDraw, f) }

// queueOnly is queue with no draw.
func (v *view) queueOnly(f func()) { queueOf(v.ctx, v.app.QueueUpdate, f) }

// poll reads the socket each v.every until ctx ends.
func (v *view) poll(ctx context.Context) {
	for {
		snap, err := v.c.read(ctx, time.Now())
		if ctx.Err() != nil {
			return
		}
		v.queue(func() { v.update(snap, err) })
		select {
		case <-ctx.Done():
			return
		case <-time.After(v.every):
		}
	}
}

// update shows a new snapshot. A read that failed keeps the tree of the
// last one, and the status says the error.
func (v *view) update(snap *snapshot, err error) {
	if err != nil {
		v.err = err.Error()
		v.fillStatus()
		return
	}
	v.err = ""
	v.snap = snap
	cpu := map[string]float64{}
	next := map[string]cpuRead{}
	// The ids of realms and of tasks share one space.
	rate := func(id string, usec *uint64) {
		if usec == nil {
			return
		}
		next[id] = cpuRead{*usec, snap.at}
		if b, ok := v.cpuBefore[id]; ok && *usec >= b.usec && snap.at.After(b.at) {
			cpu[id] = float64(*usec-b.usec) / 1e6 / snap.at.Sub(b.at).Seconds()
		}
	}
	for _, r := range snap.realms {
		rate(r.ID, r.CPUUsec)
	}
	for _, t := range snap.tasks {
		rate(t.ID, t.CPUUsec)
	}
	v.cpuBefore = next
	v.all = snap.treeLines(cpu)
	if v.realmID != "" {
		if scoped, ok := scopedTo(v.all, v.realmID); ok {
			v.all, v.gone = scoped, false
		} else {
			// The realm is removed: the tree keeps the last picture.
			v.all, v.gone = v.lastAll, true
		}
		v.lastAll = v.all
	}
	v.rest(snap.at)
	v.fillTree()
	v.fillStatus()
	v.logo.shape(v.work())
	v.logo.work(v.running())
}

// rest sets v.idle from the lines of the read at the time at: the realms
// below which nothing runs, and nothing ran for foldAfter. A realm that no
// read saw run has nothing to wait for.
func (v *view) rest(at time.Time) {
	busy := busyRealms(v.all)
	v.idle = map[string]bool{}
	for _, l := range v.all {
		if l.kind != realmLine {
			continue
		}
		last, seen := v.busyAt[l.key]
		switch {
		case busy[l.key]:
			v.busyAt[l.key] = at
		case !seen || at.Sub(last) >= foldAfter:
			v.idle[l.key] = true
		}
	}
}

// busyRealms returns the keys of the lines that have, at any depth below them,
// a task that has not ended or a daemon in any state.
func busyRealms(all []line) map[string]bool {
	busy := map[string]bool{}
	var above []line
	for _, l := range all {
		for len(above) > 0 && above[len(above)-1].depth >= l.depth {
			above = above[:len(above)-1]
		}
		if l.kind == daemonLine || l.kind == taskLine && !l.ended() {
			for _, a := range above {
				busy[a.key] = true
			}
		}
		above = append(above, l)
	}
	return busy
}

// folds returns the lines to fold: those that the person folded, and each
// idle realm that the person did not unfold and that does not hold the
// selected line.
func (v *view) folds() map[string]bool {
	folds := maps.Clone(v.folded)
	holds := map[string]bool{}
	for _, a := range linesAbove(v.all, v.selected) {
		holds[a.key] = true
	}
	for key := range v.idle {
		if _, chosen := v.folded[key]; !chosen && !holds[key] {
			folds[key] = true
		}
	}
	return folds
}

// works says that the line is of a task or a daemon that runs: the line of a
// daemon stands for its task, which then has no line of its own.
func (l line) works() bool {
	return (l.kind == taskLine || l.kind == daemonLine) && l.state == "running"
}

// running says that a task or a daemon of the tree runs.
func (v *view) running() bool {
	if v.gone {
		return false
	}
	for _, l := range v.all {
		if l.works() {
			return true
		}
	}
	return false
}

// covered says that another view has the screen in place of the tree.
func (v *view) covered() bool { return len(v.nav.frames) > 1 }

// fillTree writes the lines that the filter keeps, or with no filter the
// lines that are not hidden, and keeps the selection
// on the line that it was on. When that line is gone, the first line is
// selected.
func (v *view) fillTree() {
	v.ended = 0
	for _, l := range v.all {
		if l.ended() {
			v.ended++
		}
	}
	// When the task on the selected line of a realm ended, the selection goes to
	// the task, which then stays as any selected task that ended.
	if l, ok := v.selectedLine(); ok && l.one != nil {
		for _, o := range v.all {
			if o.key == l.one.key && o.ended() {
				v.selected = o.key
			}
		}
	}
	switch {
	case v.filterOn != "":
		v.shown, v.hiddenBy = filtered(v.all, v.filterOn), nil
		v.hidden = len(v.all) - len(v.shown)
	default:
		// A selection below a fold moves to the line of the fold, and then
		// the tree leaves out the tasks that ended but that one.
		v.selected = foldAbove(v.all, v.folded, v.selected)
		base := v.all
		if !v.endedShown {
			base = withoutEnded(v.all, v.selected)
		}
		v.hidden = len(v.all) - len(base)
		if !v.endedShown {
			base = joined(base, v.split, v.selected)
			// A fold of a joined line would hide nothing now, and a line of it
			// later with no word on the screen.
			for _, l := range base {
				if l.one != nil && v.folded[l.key] {
					delete(v.folded, l.key)
				}
			}
		}
		v.shown, v.hiddenBy = withoutFolded(base, v.folds())
	}
	v.filling = true
	defer func() { v.filling = false }()
	v.tree.Clear()
	// A Table keeps its end in sight after any draw that has room to spare,
	// and the first draw, with only the head, has. A new line would then
	// scroll the selection out of sight. SetOffset keeps the offset and
	// ends that. ScrollToBeginning would not do: it sets the offset to 0, and
	// a tree that the user scrolled would jump at each poll.
	v.tree.SetOffset(v.tree.GetOffset())
	v.tree.SetSelectable(len(v.shown) > 0, false)
	rows := [][]string{treeHead[:]}
	cellsOf := make([][]string, len(v.shown))
	usage := v.snap != nil && v.snap.noUsage == ""
	at := 0
	for i, l := range v.shown {
		id, name := l.idName()
		name = strings.Repeat("  ", l.depth) + name
		more := ""
		if n := v.hiddenBy[l.key]; n > 0 {
			more = " +" + strconv.Itoa(n)
		}
		cells := []string{id, l.nameCell(name, maxTreeName-len(more)) + more, cell(dash(cmp.Or(l.stateText, l.state)), maxTreeState), cell(l.imageOf(), maxImage), l.boxOf(), l.networkOf(), cell(l.devicesOf(), maxDevices), "-", "-", "-", "-", "-", "-", "-"}
		if l.use.hasCPU {
			cells[colCPU] = fmt.Sprintf("%.0f%%", l.use.cpu*100)
		}
		if l.use.hasUsec {
			cells[colTime] = clock(l.use.usec)
		}
		if l.use.hasMem {
			cells[colMem] = bytesOf(l.use.mem)
		}
		if usage && l.counted {
			sums := v.foldedSums(l)
			cells[colCalls], cells[colIn], cells[colOut] = count(sums.calls), count(plus(sums.input, plus(sums.cacheRead, sums.cacheWrite))), count(sums.output)
			cells[colModel] = cell(modelsOf(sums), maxModel)
		}
		cellsOf[i] = cells
		if l.key == v.selected {
			at = i
		}
	}
	// the line / is the last line, and its row is the one under the head.
	rowLines := []line{{}}
	if n := len(cellsOf); n > 0 {
		rows = append(rows, cellsOf[n-1])
		rows = append(rows, cellsOf[:n-1]...)
		rowLines = append(rowLines, v.shown[n-1])
		rowLines = append(rowLines, v.shown[:n-1]...)
	}
	nameWidth, shown := fitColumns(rows, v.tree.width)
	for i, cells := range rows {
		col := 0
		for j, text := range cells {
			if !shown[j] {
				continue
			}
			c := tview.NewTableCell(text).SetStyle(cellStyle(rowLines[i], i == 0, shown[colState], j, text))
			switch {
			case i == 0:
				c.SetSelectable(false)
			case j == colName:
				c.SetMaxWidth(nameWidth)
			case j >= colCPU && j != colModel:
				c.SetAlign(tview.AlignRight)
			}
			v.tree.SetCell(i, col, c)
			col++
		}
	}
	if len(v.shown) == 0 {
		return
	}
	v.tree.Select(rowAt(at, len(v.shown)), 0)
	v.selected = v.shown[at].key
}

// nameCell returns the text of the column NAME for name, which is the name of
// l with its indentation, cut to max cells. On a shared line the part of the
// realm has a tag with the color of a realm, and the rest has the style of the
// cell.
func (l line) nameCell(name string, max int) string {
	if l.one == nil {
		return cell(name, max)
	}
	shown := bound(name, max)
	realm := oneLine(strings.Repeat("  ", l.depth) + l.name)
	rest, ok := strings.CutPrefix(shown, realm)
	if !ok {
		// The cut is in the part of the realm.
		return inPlace(guard(shown))
	}
	return inPlace(guard(realm)) + guard(rest)
}

// cellStyle returns the style of column j of the row of line l, or of the head
// for head: the head is quiet, a realm is a place, the line / is strong, the state
// has the role of the state, a zero and the "-" of an empty cell are quiet,
// and a model is a model. The name of a shared line has the style of the name of
// its task or daemon (see nameCell). The id and the name of a task that failed
// have the role failed, and those of a task that ended well are quiet. They take
// the role of the state only where the column of the state shows its short form.
func cellStyle(l line, head, stateShown bool, j int, text string) tcell.Style {
	switch {
	case head:
		return styleOf(roleQuiet)
	case j == colName && l.one != nil:
		return cellStyle(*l.one, false, stateShown, j, text)
	case j <= colName && (l.kind == realmLine || l.kind == topLine):
		return styleOf(rolePlace)
	case j <= colName && l.kind == totalLine:
		return styleOf(roleStrong)
	case j == colState || j <= colName && (l.kind == taskLine || l.kind == daemonLine):
		if r, ok := l.stateRole(); ok && (j == colState || r != roleRunning && stateShown) {
			return styleOf(r)
		}
	case j == colModel && text != "-":
		return styleOf(roleModel)
	}
	if j > colName && quietText(text) {
		return styleOf(roleQuiet)
	}
	return textStyle
}

// The tree has its head in row 0 and its last line, the line /, in row 1: both
// are fixed rows. The other lines follow from row 2, in their order.

// rowAt returns the row of line i of n lines.
func rowAt(i, n int) int {
	if i == n-1 {
		return 1
	}
	return i + 2
}

// lineAt returns the line of a row for n lines, or -1 for the head and for a
// row below the last line.
func lineAt(row, n int) int {
	switch {
	case row < 1 || row > n:
		return -1
	case row == 1:
		return n - 1
	}
	return row - 2
}

// filtered returns the lines whose id, name, label, state, kind word or running
// task holds text, with the lines above each of them, and the lines of the
// removed paths and of the total. An empty text keeps every line. A text with a
// mark is also looked for in the name as the tree writes it, and in the name
// that a task or a daemon has when it shares the line of its realm: no line is
// shared while a filter holds.
func filtered(all []line, text string) []line {
	if text == "" {
		return all
	}
	text = strings.ToLower(text)
	marked := strings.ContainsAny(text, "/#&")
	keep := make([]bool, len(all))
	var above []int
	for i, l := range all {
		for len(above) > 0 && all[above[len(above)-1]].depth >= l.depth {
			above = above[:len(above)-1]
		}
		var realm *line
		for _, a := range above {
			if all[a].kind == realmLine {
				realm = &all[a]
			}
		}
		if l.kind == removedLine || l.kind == totalLine || l.kind == topLine || strings.Contains(strings.ToLower(l.id+" "+l.name+" "+l.label+" "+l.state+" "+l.kindWord()+" "+l.task), text) || marked && strings.Contains(strings.ToLower(l.markedNames(realm)), text) {
			keep[i] = true
			for _, a := range above {
				keep[a] = true
			}
		}
		if l.kind == realmLine || l.kind == taskLine || l.kind == daemonLine {
			above = append(above, i)
		}
	}
	var out []line
	for i, l := range all {
		if keep[i] {
			out = append(out, l)
		}
	}
	return out
}

// markedNames is the name of the line as the tree writes it, and for a task or a
// daemon in realm also the name of the line that the two can share.
func (l line) markedNames(realm *line) string {
	_, name := l.idName()
	if realm != nil && (l.kind == taskLine || l.kind == daemonLine) {
		shared := *realm
		shared.one = &l
		_, both := shared.idName()
		name += " " + both
	}
	return name
}

// stateRole returns the role of the state of the line: the role of the state
// of a task, and for a daemon that waits after a run that failed the role
// failed.
func (l line) stateRole() (role, bool) {
	if l.one != nil {
		return l.one.stateRole()
	}
	if l.kind == daemonLine && l.failed {
		return roleFailed, true
	}
	return stateRole(l.state)
}

// ended says that the line is of a task that ended.
func (l line) ended() bool {
	return l.kind == taskLine && (l.state == "exited" || l.state == "failed" || l.state == "stopped")
}

// withoutEnded returns the lines of all but the tasks that ended. It keeps
// an ended task that has a task below it that has not ended, so that the
// tree keeps its shape, and the line with the key selected with the lines
// above it, so that a task that ends under the user's eye stays.
func withoutEnded(all []line, selected string) []line {
	keep := make([]bool, len(all))
	var above []int
	for i, l := range all {
		for len(above) > 0 && all[above[len(above)-1]].depth >= l.depth {
			above = above[:len(above)-1]
		}
		if !l.ended() || l.key == selected {
			keep[i] = true
			for _, a := range above {
				keep[a] = true
			}
		}
		above = append(above, i)
	}
	var out []line
	for i, l := range all {
		if keep[i] {
			out = append(out, l)
		}
	}
	return out
}

// foldable says that a line can fold: the line of a realm, and the line of a
// task but the task of a task's own socket. the line / and removed are neither.
func (l line) foldable() bool {
	return l.kind == realmLine || (l.kind == taskLine || l.kind == daemonLine) && l.key != "self"
}

// scopedTo returns the lines of the tree that starts at the realm with the id:
// the lines below the realm, at the left edge, and last the line of the realm,
// which stands in the place of the line /. It says no when the lines hold no such
// realm.
func scopedTo(all []line, id string) ([]line, bool) {
	for i, l := range all {
		if l.kind != realmLine || l.id != id {
			continue
		}
		var out []line
		for _, below := range all[i+1:] {
			if below.depth <= l.depth {
				break
			}
			below.depth -= l.depth + 1
			out = append(out, below)
		}
		l.kind, l.depth, l.name = topLine, 0, strings.TrimPrefix(l.key, "realm ")
		return append(out, l), true
	}
	return nil, false
}

// joined returns the lines with one line for each realm that holds one line, of
// a daemon or of a task that has not ended: the line of the realm, with the
// state, the image, the network and the devices of the other. A realm
// in split keeps both, and so does one whose other line has the key selected: the view
// never moves the selection to another line while the selected one can show.
func joined(all []line, split map[string]bool, selected string) []line {
	var out []line
	for i := 0; i < len(all); i++ {
		l := all[i]
		if l.kind == realmLine && !split[l.key] && i+1 < len(all) {
			b := all[i+1]
			alone := b.depth == l.depth+1 && (i+2 == len(all) || all[i+2].depth <= l.depth)
			if alone && b.runs() && !b.ended() && b.key != selected {
				l.one, l.state, l.stateText = &b, b.state, b.stateText
				l.detail = cmp.Or(b.detail, l.detail)
				i++
			}
		}
		out = append(out, l)
	}
	return out
}

// foldAbove returns the key of the outermost folded line above the line with
// the key selected, or selected when no fold hides that line.
func foldAbove(all []line, folded map[string]bool, selected string) string {
	for _, a := range linesAbove(all, selected) {
		if folded[a.key] && a.foldable() {
			return a.key
		}
	}
	return selected
}

// linesAbove returns the lines above the line with the key, the outermost
// first, or none when all holds no such line.
func linesAbove(all []line, key string) []line {
	var above []line
	for _, l := range all {
		for len(above) > 0 && above[len(above)-1].depth >= l.depth {
			above = above[:len(above)-1]
		}
		if l.key == key {
			return above
		}
		above = append(above, l)
	}
	return nil
}

// withoutFolded returns the lines of all but those below a folded line, and
// the count of the lines that the fold of each hides.
func withoutFolded(all []line, folded map[string]bool) ([]line, map[string]int) {
	var out []line
	hidden := map[string]int{}
	skip, by := -1, ""
	for _, l := range all {
		if skip >= 0 && l.depth > skip {
			hidden[by]++
			continue
		}
		skip = -1
		out = append(out, l)
		if folded[l.key] && l.foldable() {
			skip, by = l.depth, l.key
		}
	}
	return out, hidden
}

// foldedSums returns the calls of a line: its own, and for a folded task or
// a daemon with a live task those of the tasks below it, which its fold hides.
func (v *view) foldedSums(l line) sums {
	if l.kind != taskLine && l.task == "" || !v.folded[l.key] || v.filterOn != "" {
		return l.sums
	}
	s := l.sums
	in := false
	for _, o := range v.all {
		switch {
		case o.key == l.key:
			in = true
		case in && o.depth > l.depth:
			s.add(o.sums)
		case in:
			return s
		}
	}
	return s
}

// at returns the index in v.shown of the selected line, or -1.
func (v *view) at() int {
	for i, l := range v.shown {
		if l.key == v.selected {
			return i
		}
	}
	return -1
}

// fold folds the selected line when it has lines below it and is not folded.
// On a folded line, and on one with nothing to fold, it selects the line
// above it in the tree.
func (v *view) fold() {
	i := v.at()
	if i < 0 {
		return
	}
	l := v.shown[i]
	if v.split[l.key] && v.filterOn == "" && !v.endedShown {
		delete(v.split, l.key)
		v.fillTree()
		v.fillStatus()
		// A realm that holds more than one line now folds as any other.
		if i = v.at(); v.shown[i].one != nil {
			// The Left undoes the Right: the realm has no choice of the
			// person any more.
			delete(v.folded, l.key)
			return
		}
	}
	if l.foldable() && !v.folded[l.key] && v.filterOn == "" && i+1 < len(v.shown) && v.shown[i+1].depth > l.depth {
		v.folded[l.key] = true
		v.fillTree()
		v.fillStatus()
		return
	}
	for j := i - 1; j >= 0; j-- {
		if v.shown[j].depth < l.depth {
			v.tree.Select(rowAt(j, len(v.shown)), 0)
			return
		}
	}
}

// unfold unfolds the selected line when it is folded, and splits the line that
// stands for a realm and its one daemon or task.
func (v *view) unfold() {
	if l, ok := v.selectedLine(); ok && l.one != nil {
		v.split[l.key] = true
		v.folded[l.key] = false
		v.fillTree()
		v.fillStatus()
		return
	}
	if i := v.at(); i >= 0 && (v.folded[v.shown[i].key] || v.hiddenBy[v.shown[i].key] > 0) {
		v.folded[v.shown[i].key] = false
		v.fillTree()
		v.fillStatus()
	}
}

// fillStatus writes the line of status: the keys and one fact, or the text
// that takes the line.
func (v *view) fillStatus() {
	failed := v.err
	if v.snap != nil && v.snap.reader != "" && v.snap.noUsage != "" {
		failed = cmp.Or(failed, v.snap.noUsage)
	}
	fact, warn := v.fact()
	v.status.set(topKeys(v.filterOn != ""), fact, takesOf(v.note, failed))
	v.status.warn = warn
	v.status.failed = v.noteFailed && v.note != ""
}

// fact returns the state that lasts, and else the count of the tasks that
// ended. Of two states the first of these shows: the realm is removed, no
// read service answers, a filter holds. It says whether a person should know
// the fact.
func (v *view) fact() (string, bool) {
	switch {
	case v.gone:
		return "removed", true
	case v.snap != nil && v.snap.reader == "":
		return "no read service", true
	case v.filterOn != "":
		return "filter " + v.filterOn, false
	case !v.endedShown && v.hidden > 0:
		return fmt.Sprintf("%d ended", v.hidden), false
	case v.endedShown && v.ended > 0:
		return fmt.Sprintf("%d ended", v.ended), false
	}
	return "", false
}

// maxTreeName is the most cells of a line's name in the tree, and maxTitle
// of the name of a span in the title of its view.
const (
	maxTreeName = 48
	maxModel    = 24
	// maxTreeState holds the first letters of a state and the time to a
	// daemon's next start, as "never" and "100d".
	maxTreeState = 6
	// maxDevices is the most cells of the words of a line's devices, and
	// maxImage of the word of its image.
	maxDevices = 12
	maxImage   = 16
	maxTitle   = 32
)

// treeHead names the tree's columns, and treeStays is the order in which
// they stay on a narrow pane: the name, the state, the memory, the processor
// and the time, then the calls, the tokens out and in, the model, the id, the
// sandbox mark, the network, the image and the devices.
var (
	treeHead  = [14]string{"ID", "NAME", "STATE", "IMAGE", "BOX", "NET", "DEV", "CPU", "TIME", "MEM", "CALLS", "IN", "OUT", "MODEL"}
	treeStays = []int{colName, colState, colMem, colCPU, colTime, colCalls, colOut, colIn, colModel, colID, colBox, colNet, colImage, colDev}
)

// The columns of the tree, in the order that they show.
const (
	colID = iota
	colName
	colState
	colImage
	colBox
	colNet
	colDev
	colCPU
	colTime
	colMem
	colCalls
	colIn
	colOut
	colModel
)

// idName returns the id of the line for the column ID, and its name for the
// column NAME. The name of a realm ends in "/", that of a daemon starts with "&",
// and that of a task is its label, which can be empty. A realm that shares its
// line has the name REALM#LABEL with a task and REALM&NAME with a daemon, and
// only the mark after REALM when the other name is empty or repeats that of the
// realm. A name and a label hold none of the three marks. A line with no id, as
// the line /, has an empty one.
func (l line) idName() (id, name string) {
	if l.one != nil {
		one, mark := l.one.label, "#"
		if l.one.kind == daemonLine {
			mark = "&"
		}
		if one == l.name[strings.LastIndex(l.name, "/")+1:] {
			one = ""
		}
		return l.id, l.name + mark + one
	}
	switch l.kind {
	case taskLine:
		return l.name, l.label
	case daemonLine:
		return l.name, "&" + l.label
	case realmLine, topLine:
		return l.id, l.name + "/"
	}
	return l.id, l.name
}

// modelsOf writes the models of s for the MODEL column: the name of the one
// model, "N models" for more, and "-" for none. A name with a "/", as
// llama.cpp gives the path of its file, shows the part after the last "/"
// when that part is not empty.
func modelsOf(s sums) string {
	switch len(s.models) {
	case 0:
		return "-"
	case 1:
		for m := range s.models {
			if i := strings.LastIndex(m, "/"); i >= 0 && i < len(m)-1 {
				m = m[i+1:]
			}
			return m
		}
	}
	return fmt.Sprintf("%d models", len(s.models))
}

// clock writes usec microseconds as whole seconds, H:MM:SS.
func clock(usec uint64) string {
	s := usec / 1e6
	return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
}

// fitColumns chooses the columns of rows that a pane of width cells shows
// whole, in the order of treeStays, up to the first that does not fit: so
// no column is cut, and none shows after one that a narrower pane drops.
// The name is cut to leave room for the state and the memory. A width of
// 0, before the first draw, shows each column. It returns the width of the
// name and the columns that stay.
func fitColumns(rows [][]string, width int) (int, []bool) {
	widths := make([]int, len(treeHead))
	for _, r := range rows {
		for j, text := range r {
			// A tag of a name takes no cell.
			widths[j] = max(widths[j], tview.TaggedStringWidth(text))
		}
	}
	shown := make([]bool, len(treeHead))
	shown[colName] = true
	name := widths[colName]
	if width == 0 {
		for j := range shown {
			shown[j] = true
		}
		return name, shown
	}
	name = max(min(name, width-widths[colState]-widths[colMem]-2), 8)
	used := name
	for _, j := range treeStays[1:] {
		if used+1+widths[j] > width {
			break
		}
		shown[j] = true
		used += 1 + widths[j]
	}
	return name, shown
}

// fitTable is a table that acts on a double click, and, when it has a fit,
// knows its width when it draws: fit fills it again for a new width, so that
// its columns fit.
type fitTable struct {
	*tview.Table
	fit   func(width int)
	width int
	// double acts on a double click on row.
	double func(row int)
	// clicked, when it is not nil, runs after the table took a click on row.
	clicked func(row int)
	// y is the row of the screen of the click that clicked or double acts on.
	y int
	// click, when it is not nil, acts on a click on row in the place of the
	// table, whose selection a click below the last line moves. With it, a
	// click and a double click outside the inner rectangle have the row -1.
	click func(row int)
	// step, when it is not nil, takes a step of the wheel in the place of
	// wheel. The caller then owns the selection, and the lines follow it at
	// each draw, also in a table with no focus.
	step func(by int)
	// mark is the mark in the corner of the box.
	mark *logo
	// fixed is the count of the first rows that do not scroll.
	fixed int
}

// MouseHandler gives the focus to t, where the table would give it to
// itself: the view knows the tree as t.
func (t *fitTable) MouseHandler() func(tview.MouseAction, *tcell.EventMouse, func(tview.Primitive)) (bool, tview.Primitive) {
	h := t.Table.MouseHandler()
	return func(action tview.MouseAction, event *tcell.EventMouse, setFocus func(tview.Primitive)) (bool, tview.Primitive) {
		if x, y := event.Position(); t.mark != nil && t.mark.hit(x, y) && (action == tview.MouseLeftDown || action == tview.MouseLeftClick || action == tview.MouseLeftDoubleClick) {
			// A double click plays one call, and a single click does nothing:
			// it selects no line under the mark either.
			if action == tview.MouseLeftDoubleClick {
				t.mark.cycle()
			}
			return true, nil
		} else if action == tview.MouseLeftDoubleClick && t.double != nil && t.InRect(x, y) {
			t.y = y
			t.double(t.rowAt(x, y))
			return true, nil
		} else if action == tview.MouseLeftClick && t.click != nil && t.InRect(x, y) {
			t.click(t.rowAt(x, y))
			return true, nil
		} else if t.InRect(x, y) && action == tview.MouseScrollUp {
			t.wheel(-1)
			return true, nil
		} else if t.InRect(x, y) && action == tview.MouseScrollDown {
			t.wheel(1)
			return true, nil
		}
		consumed, capture := h(action, event, func(p tview.Primitive) {
			if p == t.Table {
				p = t
			}
			setFocus(p)
		})
		if x, y := event.Position(); action == tview.MouseLeftClick && t.clicked != nil && t.InRect(x, y) {
			t.y = y
			t.clicked(t.rowAt(x, y))
		}
		return consumed, capture
	}
}

// rowAt is the row that a click or a double click at x, y acts on.
func (t *fitTable) rowAt(x, y int) int {
	if t.click != nil && !t.InInnerRect(x, y) {
		// CellAt gives the bottom border the row of a line that does not show.
		return -1
	}
	row, _ := t.CellAt(x, y)
	return row
}

// wheel takes a step of the wheel: step has it, when there is one. Else it
// moves the lines and the selection by one step, so the selection keeps
// its place on the screen, and goes on to the first and the last line when the
// lines can move no more. The table alone would move the lines and leave the
// selection: the next fill selects that line again, and the lines jump back
// to it.
func (t *fitTable) wheel(by int) {
	if t.step != nil {
		t.step(by)
		return
	}
	off, offCol := t.GetOffset()
	row, col := t.GetSelection()
	if row < t.fixed && by > 0 {
		// The rows between a fixed row and the first one that shows are out
		// of sight: to select one of them brings the lines back to it.
		row = t.fixed + off - by
	} else {
		t.SetOffset(max(off+by, 0), offCol)
	}
	if to := row + by; to >= 0 && to < t.GetRowCount() && !t.GetCell(to, col).NotSelectable {
		row = to
	}
	t.Select(row, col)
}

func (t *fitTable) Draw(screen tcell.Screen) {
	if _, _, w, _ := t.GetInnerRect(); t.fit != nil && w != t.width {
		t.width = w
		t.fit(w)
	}
	if _, _, _, h := t.GetInnerRect(); t.step != nil && h > 0 {
		// The table follows its selection only while it is selectable. A table
		// whose lines did not fill it, as before the first read, shows its
		// last lines from then on. SetOffset ends that.
		row, _ := t.GetSelection()
		off, _ := t.GetOffset()
		t.SetOffset(min(max(off, row-h+1), row), 0)
	}
	t.Table.Draw(screen)
	if t.mark != nil {
		x, y, w, h := t.GetRect()
		t.mark.draw(screen, x, y, w, h)
	}
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// networkOf is the text of the column NET: the marks of the line, or empty for
// a line with no network and no tether. The key i names them. It is empty for
// the line of the task that the view runs in, which the lists lack.
func (l line) networkOf() string {
	if l.one != nil {
		return l.one.networkOf()
	}
	return l.network
}

// boxOf is the text of the column BOX: sandboxMark for a line under sandbox,
// and else empty.
func (l line) boxOf() string {
	if l.sandboxed {
		return sandboxMark
	}
	return ""
}

// devicesOf is the text of the column DEV: the words of the devices of a task or
// a daemon, or "-" for one with none, and the text of firstWord for a realm.
func (l line) devicesOf() string {
	switch {
	case l.one != nil:
		return l.one.devicesOf()
	case !l.runs():
		return l.devices
	}
	return dash(l.devices)
}

// imageOf is the text of the column IMAGE, and empty for a line that runs none.
func (l line) imageOf() string {
	if l.one != nil {
		return l.one.imageOf()
	}
	if !l.runs() {
		return ""
	}
	return dash(l.image)
}

// runs reports whether the lists say what the line runs: it is of a task or of
// a daemon, and not of the task that the view runs in.
func (l line) runs() bool {
	return (l.kind == taskLine || l.kind == daemonLine) && l.key != "self"
}
