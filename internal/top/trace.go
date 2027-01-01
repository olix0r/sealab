package top

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/rivo/uniseg"

	"tangled.org/olix0r.net/sealab/internal/rex"
)

// MaxTraceSpans is the most spans that the view of a trace and the view of a
// span hold.
const MaxTraceSpans = 10000

// The bounds of the view of a trace. A span is what its sender wrote: each
// text of a line is cut when the line is made.
const (
	// maxTraceSpans is the most spans that the view holds, and MaxTraceSpans
	// says it to "sealab view span".
	maxTraceSpans = MaxTraceSpans
	// maxFollows is the most calls of Follow that run at once.
	maxFollows = 8
	// maxIndent is the most levels that a line indents: a tree that is
	// unfolded to a great depth keeps its lines on the screen.
	maxIndent = 32
	// minBar is the least cells that the bar has, with its two edges.
	minBar = 10
	// toolAttr is the attribute that names the tool of a span.
	toolAttr = "gen_ai.tool.name"
	// commandAttr and fileAttr are the attributes of Claude Code that say what
	// a tool ran, and maxCommand is the most cells of that text on a line.
	commandAttr, fileAttr = "full_command", "file_path"
	maxCommand            = 120
	// minCommand is the cells of a command that a line keeps before the
	// columns after the name lose their place.
	minCommand = 20
	// maxRealm is the most cells of the name of a realm on a line.
	maxRealm = 40
	// The marks of an error: the span's own, and one that a fold hides.
	ownMark, hiddenMark = "error", "(err)"
)

// The views that the tree of spans is. A view of a trace draws one trace, a
// view of a task the traces of one task, with the time of each line, and a
// view of a realm or of the host one line for each trace.
type viewKind int

const (
	traceKind viewKind = iota
	taskKind
	realmKind
)

// traceView is the tree of spans of a view.
type traceView struct {
	*traceData
	nav *nav
	// seek is the span that the view starts on, or empty.
	seek  string
	leave func()

	tree   *fitTable
	status *statusBar
	root   *tview.Flex

	// The fields below are read and written on the application's goroutine
	// alone. note is the answer to a key that did nothing, lack says why the
	// view has no spans, and missed that the trace lacks the span to start on.
	note       string
	noteFailed bool
	lack       string
	missed     string
	// listErr is why the last read of the lists failed, in a view of a realm.
	listErr string
	// showErr is why the last read of the subject failed.
	showErr string
	// factsErr is why a read of the facts of a task's tethers failed.
	factsErr string
	unfold   map[spanKey]bool
	lines    []tline
	picked   spanKey
	hasPick  bool
	filling  bool
	// clicked is the span of the line of the last click, with the row of the
	// screen and the time of that click.
	clicked struct {
		key spanKey
		y   int
		at  time.Time
	}
	// fills counts the whole writes of the table.
	fills int
	// realms holds the realm that each line shows.
	realms []string
	// bars says that a line has the bar of its time.
	bars bool
	// ownTask is the id of the task that a view of a task shows, or empty.
	ownTask string
	kind    viewKind
	// follow says that the selection of the last line moves to the new last
	// line when data comes. starting says that the view has not shown a line
	// yet, so that a view that would start with one line unfolds it.
	follow, starting bool
	// times holds the time that each line starts with, or nil.
	times []string
	// rs is the state of a view of a realm.
	rs *realmState
	// holdKeys, when it is not nil, are the keys of the bar while the part
	// that shows what a realm holds has the focus.
	holdKeys []barKey
	// inner says that Esc gives back what the realm holds: a small pane shows
	// the traces in its place.
	inner bool
	// realmFact is what a view of a realm says at the right of the line of
	// status when nothing lasts.
	realmFact func() (cut, count string)
}

// newTraceView makes the view of the trace that target names. It shows
// nothing until start. Esc calls leave at the tree, when leave is not nil.
func newTraceView(ctx context.Context, app *tview.Application, c *client, n *nav, target rex.View, leave func()) *traceView {
	tv := &traceView{traceData: newTraceData(ctx, app, c, strings.ToLower(target.ID)), nav: n, seek: strings.ToLower(target.Span), leave: leave, unfold: map[spanKey]bool{}, bars: true}
	tv.update, tv.redraw, tv.showStatus, tv.more = tv.take1, tv.rebuild, tv.fillStatus, tv.anyOpen
	tv.tree = &fitTable{Table: tview.NewTable().SetSelectedStyle(selectedStyle).SetSelectable(false, false), fit: func(int) { tv.fillTree() }}
	tv.tree.SetBorder(true).SetTitle(strongTitle(" trace " + tv.id + " "))
	tv.tree.SetSelectionChangedFunc(func(row, _ int) {
		if !tv.filling && row >= 0 && row < len(tv.lines) {
			tv.picked, tv.hasPick = tv.lines[row].s.key, true
		}
	})
	tv.tree.SetSelectedFunc(func(row, _ int) { tv.openLine(row) })
	tv.tree.clicked = func(row int) {
		if row >= 0 && row < len(tv.lines) {
			tv.clicked.key, tv.clicked.y, tv.clicked.at = tv.lines[row].s.key, tv.tree.y, time.Now()
		}
	}
	// A double click at one row of the screen opens the line of its first
	// click: the lines can move between the two. The second of two quick
	// clicks at two rows selects its line and opens nothing.
	tv.tree.double = func(row int) {
		// tview gives a double click only this soon after a click. An older
		// click of this table is not the first one: a click in another part is.
		if first := tv.clicked; first.y == tv.tree.y && time.Since(first.at) <= tview.DoubleClickInterval {
			if i := tv.indexOfKey(first.key); i >= 0 {
				tv.tree.Select(i, 0)
				tv.openLine(i)
			}
			return
		}
		if selected, _ := tv.tree.GetSelection(); row != selected {
			if row >= 0 && row < len(tv.lines) {
				tv.tree.Select(row, 0)
			}
			return
		}
		tv.openLine(row)
	}
	tv.status = newStatusBar()
	tv.root = tview.NewFlex().SetDirection(tview.FlexRow).AddItem(tv.tree, 0, 1, true).AddItem(tv.status, 1, 0, false)
	tv.fillStatus()
	return tv
}

func (tv *traceView) frame() *frame {
	return &frame{root: tv.root, focus: func() tview.Primitive { return tv.tree }, key: tv.key, hush: func() { tv.say("") }, start: tv.traceData.start, stop: tv.cancel}
}

// take1 shows a read.
func (tv *traceView) take1(r traceRead) {
	first, ok := tv.take(r)
	if !ok {
		tv.fillStatus()
		return
	}
	if first && tv.seek != "" {
		tv.seekSpan()
	}
	if tv.kind == taskKind {
		tv.want(tv.path)
	}
	tv.refresh()
	tv.openOne()
	tv.finishFollows()
}

// openOne unfolds the line of a view that would start with one line, and
// then the only line below it, and so on, until a line has more than one line
// below it or nothing. An agent's task so opens on the lines of its turn.
func (tv *traceView) openOne() {
	if !tv.starting || len(tv.lines) == 0 {
		return
	}
	tv.lines = tv.tr.opening(tv.lines, tv.unfold, func(s *tspan) { tv.want(s.key.path) })
	tv.starting = false
	if tv.follow {
		tv.picked, tv.hasPick = tv.lines[len(tv.lines)-1].s.key, true
	}
	tv.rebuild()
}

// anyOpen says that a span of the trace is open: such a trace changes.
func (tv *traceView) anyOpen() bool {
	return tv.tr.times().running
}

// seekSpan selects the first span of the id that the view starts on, with
// the lines above it unfolded, or says that the trace holds none.
func (tv *traceView) seekSpan() {
	for _, s := range tv.tr.spans {
		if s.key.id == tv.seek {
			// A call that started one task has no line: its task has.
			s = s.through()
			tv.picked, tv.hasPick = s.key, true
			tv.reveal(s)
			return
		}
	}
	tv.missed = "no span " + tv.seek
}

// reveal unfolds each line above s, and opens the repeats that hold s or one
// of the spans above it.
func (tv *traceView) reveal(s *tspan) {
	for c := s; c != nil; c = c.parent {
		if c != s {
			tv.unfoldSpan(c)
		}
		p := c.parent
		for p != nil && tv.tr.skipped(p) {
			p = p.parent
		}
		if p != nil {
			tv.unfold[groupKey(p, c)] = true
		}
	}
}

// unfoldSpan unfolds a line, and reads the attributes of its task.
func (tv *traceView) unfoldSpan(s *tspan) {
	tv.unfold[s.key] = true
	tv.want(s.key.path)
}

// rebuild writes the tree again from the lists and the spans. The selection
// stays on the line that shows its span: when no line shows that span, as
// when a tool comes below a member of repeats, the lines above it unfold and
// the repeats that hold it open.
func (tv *traceView) rebuild() { tv.rebuildAt(false) }

// refresh is rebuild for data that came: a selection on the last line moves
// to the new last line, in a view that follows.
func (tv *traceView) refresh() { tv.rebuildAt(tv.follow) }

func (tv *traceView) rebuildAt(follow bool) {
	if tv.tr == nil {
		return
	}
	atEnd := follow && (!tv.hasPick || len(tv.lines) == 0 || tv.lines[len(tv.lines)-1].s.key == tv.picked)
	was := -1
	if tv.hasPick {
		was = tv.indexOfKey(tv.picked)
	}
	tv.lines = tv.tr.lines(tv.unfold)
	if s, ok := tv.tr.byKey[tv.picked]; ok && tv.hasPick && tv.indexOfKey(s.key) < 0 {
		tv.reveal(s)
		tv.lines = tv.tr.lines(tv.unfold)
	}
	if atEnd && len(tv.lines) > 0 {
		tv.picked, tv.hasPick = tv.lines[len(tv.lines)-1].s.key, true
	}
	// The selected line keeps its place on the screen: lines that come above
	// it move the offset by as many rows.
	if now := tv.indexOfKey(tv.picked); was >= 0 && now >= 0 && now != was {
		off, col := tv.tree.GetOffset()
		tv.tree.SetOffset(max(off+now-was, 0), col)
	}
	tv.fillTree()
	tv.fillStatus()
}

// indexOfKey returns the index of the line of the span: the line that has it
// as its span, and else the line of the repeats or of the chain that holds it,
// or -1.
func (tv *traceView) indexOfKey(k spanKey) int {
	for i, l := range tv.lines {
		if l.s.key == k {
			return i
		}
	}
	for i, l := range tv.lines {
		if l.holds(k) {
			return i
		}
	}
	return -1
}

// end returns the end of the span, or now for an open span.
func (s *tspan) end(now time.Time) time.Time {
	if s.open {
		return maxTime(now, s.start)
	}
	return s.start.Add(s.dur)
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// fillTree writes the lines of the tree to the table, for the width that the
// table has.
func (tv *traceView) fillTree() {
	tv.fills++
	tv.filling = true
	defer func() { tv.filling = false }()
	tv.tree.Clear()
	tv.realms, tv.times = tv.realmsOf(), tv.timesOf()
	// A Table keeps its end in sight after any draw that has room to spare:
	// SetOffset keeps the offset, as the tree of the realms does.
	tv.tree.SetOffset(tv.tree.GetOffset())
	tv.tree.SetSelectable(len(tv.lines) > 0, false)
	if tv.tr == nil || len(tv.lines) == 0 {
		return
	}
	t0, t1 := tv.tr.bounds(tv.at)
	cols := tv.layoutOf(tv.tree.width)
	for i := range tv.lines {
		for j, c := range tv.cellsOf(i, cols, t0, t1) {
			tv.tree.SetCell(i, j, c)
		}
	}
	at := 0
	if tv.hasPick {
		at = max(tv.indexOfKey(tv.picked), 0)
	}
	tv.tree.Select(at, 0)
	tv.picked, tv.hasPick = tv.lines[at].s.key, true
}

// cols is the layout of a line: the width of each column, and 0 for a
// column that the pane drops.
type cols struct {
	realm, name, dur, mark, bar, hid int
	// shortRealm says that a realm shows by the last part of its name.
	shortRealm bool
}

// layoutOf chooses the columns for a pane of width cells. A narrow pane
// shortens the realm of a task first, then drops the bar, then the count of
// the hidden spans, then the mark of an error, then the realm, and cuts the
// name last. The duration stays. A width of 0, before the first draw, is wide.
func (tv *traceView) layoutOf(width int) cols {
	if width == 0 {
		width = 120
	}
	full, short := 0, 0
	for _, r := range tv.realms {
		full = max(full, uniseg.StringWidth(r))
		short = max(short, uniseg.StringWidth(shortRealm(r)))
	}
	c, fit := tv.layoutAt(width, full)
	if fit == allFit {
		return c
	}
	if c, fit = tv.layoutAt(width, short); fit == nameCut {
		c, _ = tv.layoutAt(width, 0)
	}
	c.shortRealm = true
	return c
}

// The ways in which the columns fit a pane: each of them does, one of them is
// dropped, or the name has too few cells.
const (
	allFit = iota
	someFit
	nameCut
)

// layoutAt chooses the columns beside a column of the realm of the given
// width, and says how they fit. The command of a tool is cut before a column
// goes: it is longer than most names, and one of them would take the bars and
// the counts from every line.
func (tv *traceView) layoutAt(width, realm int) (out cols, fit int) {
	c := cols{realm: realm}
	least := 0
	if realm > 0 {
		width -= realm + 1
	}
	if len(tv.times) > 0 {
		width -= uniseg.StringWidth(tv.times[0]) + 1
	}
	for i, l := range tv.lines {
		p := tv.partsOf(i)
		c.name = max(c.name, uniseg.StringWidth(p.text(false)))
		p.command = cut(p.command, minCommand)
		least = max(least, uniseg.StringWidth(p.text(false)))
		c.dur = max(c.dur, uniseg.StringWidth(tv.lineDur(l)))
		if l.s.err || l.hiddenErr {
			c.mark = len(ownMark)
		}
		if l.hidden > 0 {
			c.hid = max(c.hid, len("+"+strconv.Itoa(l.hidden)))
		}
	}
	rest := 1 + c.dur
	for _, w := range []int{c.mark, c.hid} {
		if w > 0 {
			rest += 1 + w
		}
	}
	if tv.bars {
		rest += 1 + max(minBar, width/4)
	}
	c.name = min(c.name, max(least, width-rest))
	used := c.name + 1 + c.dur
	if used > width {
		c.name = max(width-1-c.dur, 1)
		return cols{realm: c.realm, name: c.name, dur: c.dur}, nameCut
	}
	out = cols{realm: c.realm, name: c.name, dur: c.dur}
	for _, step := range []struct {
		w   int
		set func(int)
	}{{c.mark, func(w int) { out.mark = w }}, {c.hid, func(w int) { out.hid = w }}} {
		if step.w == 0 {
			continue
		}
		if used+1+step.w > width {
			return out, someFit
		}
		used += 1 + step.w
		step.set(step.w)
	}
	if bar := width - used - 1; bar >= minBar && tv.bars {
		out.bar = bar
	}
	if out.bar == 0 && tv.bars {
		return out, someFit
	}
	return out, allFit
}

// nameParts are the texts of a line's name. Each is a sender's, and bound to
// its line.
type nameParts struct {
	// indent is the depth of the line, name the name of the span, more the
	// label of a task or the name of a tool, and command what the tool ran.
	// levels is what follows them on the line of a chain.
	indent, name, more, command, levels string
}

// text writes the parts. A short text drops the part of the name of the span
// up to its first dot, so that llm_request stays of claude_code.llm_request.
func (p nameParts) text(short bool) string {
	name := p.name
	if short {
		if _, after, ok := strings.Cut(name, "."); ok && after != "" {
			name = after
		}
	}
	more := p.more
	if p.command != "" {
		more += ": " + p.command
	}
	var out []string
	for _, part := range []string{name, more} {
		if part != "" {
			out = append(out, part)
		}
	}
	return p.indent + strings.Join(out, " ") + p.levels
}

// fit writes the parts in at most width cells: whole when they fit, and else
// short and cut at the end.
func (p nameParts) fit(width int) string {
	if text := p.text(false); uniseg.StringWidth(text) <= width {
		return text
	}
	return cut(p.text(true), width)
}

// partsOf returns the parts of the name of line i. The life of a task has the
// label of the task, or its id, in the place of the span's name, and a tool has
// the name of the tool, and what it ran after ": ". Repeats have the name, the
// count and the longest, and a chain has after its first span the names of its
// second level, "…", and its last. The span of a connection has what was asked
// and reached in the place of its name: see tspan.connect.
func (tv *traceView) partsOf(i int) nameParts {
	l := tv.lines[i]
	p := nameParts{indent: strings.Repeat("  ", min(l.depth, maxIndent)), name: cell(l.s.name, maxName)}
	if head, tail, ok := l.s.connect(); ok {
		p.name, p.more, p.command = "", cell(head, maxCommand), cell(tail, maxCommand)
	}
	if l.group != nil {
		count := fmt.Sprintf("×%d", len(l.group.members))
		if l.group.ended {
			count += fmt.Sprintf(" (longest %s)", durText(l.group.longest))
		}
		p.more = strings.TrimSpace(p.more + " " + count)
		return p
	}
	if l.s.isLife() {
		p.name, p.more = "", cell(tv.taskName(l.s), maxWhere)
	}
	if tool, command := tv.attrs[l.s.key].toolText(); tool != "" {
		p.name, p.more, p.command = "", cell(tool, maxName), cell(command, maxCommand)
	}
	for j, c := range l.chain {
		switch {
		case j == 1 || j == len(l.chain)-1:
			most := maxName
			if _, _, ok := c.connect(); ok {
				most = maxCommand
			}
			p.levels += " › " + cell(c.title(), most)
		case j == 2:
			p.levels += " › …"
		}
	}
	return p
}

// realmsOf returns the name of the realm of each line: the realm of a task
// for the line of its life, or "-" when nothing names it, and empty for
// another line, which is of the task above it.
func (tv *traceView) realmsOf() []string {
	out := make([]string, len(tv.lines))
	for i, l := range tv.lines {
		if l.s.isLife() {
			out[i] = cell(cutFront(oneLine(cmp.Or(tv.realmName(l.s), "-")), maxRealm), maxRealm)
		}
	}
	return out
}

// shortRealm returns the last part of the name of a realm, after "…/" when
// there are parts before it.
func shortRealm(name string) string {
	if i := strings.LastIndex(name, "/"); i >= 0 {
		return "…" + name[i:]
	}
	return name
}

// cutFront returns text cut to at most max cells at its front: the last part
// of the name of a realm says more than its first.
func cutFront(text string, max int) string {
	for uniseg.StringWidth(text) > max {
		rest := strings.TrimPrefix(text, "…")
		_, after, _, _ := uniseg.FirstGraphemeClusterInString(rest, -1)
		text = "…" + after
	}
	return text
}

// lineDur writes the duration of a line: of repeats, the total of the spans
// that ended. An open span, and repeats of which none ended, show "open" and
// an age. Repeats that run and whose ended spans took no time show "open"
// alone.
func (tv *traceView) lineDur(l tline) string {
	switch r := l.group; {
	case r != nil && r.open && !r.ended:
		return tv.openAge(r.members...)
	case r != nil && r.open && r.total == 0:
		return tv.openAge()
	case r != nil:
		return durText(r.total)
	case l.s.open:
		return tv.openAge(l.s)
	}
	return durText(l.s.dur)
}

// openAge writes "open" and the age of the earliest of the spans that is open
// in a task that runs, or "open" alone when there is none. The end of a span
// whose task ended, or that the lists do not hold, can be lost, and its age
// would count for ever.
func (tv *traceView) openAge(spans ...*tspan) string {
	var first time.Time
	for _, s := range spans {
		if s.open && tv.running[taskID(s)] && (first.IsZero() || s.start.Before(first)) {
			first = s.start
		}
	}
	if first.IsZero() {
		return fmt.Sprintf("%-*s", openWidth, "open")
	}
	return openText(tv.at.Sub(first))
}

// openWidth is the cells of the text of an open span: "open", a space and an
// age of at most 6 cells. Each such text has this width, so that the column
// does not move as an age counts up, and "open" stands at its left.
const openWidth = 11

// openText writes "open" and the age in its two greatest units, and from 100
// days on in days alone.
func openText(age time.Duration) string {
	age = max(age, 0)
	sec, min, hour := int(age/time.Second), int(age/time.Minute), int(age/time.Hour)
	var text string
	switch {
	case min < 1:
		text = fmt.Sprintf("%ds", sec)
	case hour < 1:
		text = fmt.Sprintf("%dm%02ds", min, sec%60)
	case hour < 24:
		text = fmt.Sprintf("%dh%02dm", hour, min%60)
	case hour < 100*24:
		text = fmt.Sprintf("%dd%02dh", hour/24, hour%24)
	default:
		text = fmt.Sprintf("%dd", hour/24)
	}
	return fmt.Sprintf("%-*s", openWidth, "open "+text)
}

// durText writes the duration of a span that ended. From a minute on it has
// hours, minutes and whole seconds: a long count of seconds is hard to read.
func durText(d time.Duration) string {
	if d < 100*time.Millisecond {
		return strconv.FormatInt(d.Milliseconds(), 10) + "ms"
	}
	if d.Round(100*time.Millisecond) >= time.Minute {
		return d.Round(time.Second).String()
	}
	return strconv.FormatFloat(d.Seconds(), 'f', 1, 64) + "s"
}

// roleOf returns the role of a line of the tree, or false for a line with
// none. A span that failed is failed, one that runs is running, a call of a
// model is a model, a call of a tool or of a service is a tool, and the life
// of a task that ended well is quiet.
func (tv *traceView) roleOf(l tline) (role, bool) {
	s := l.s
	tool, _ := tv.attrs[s.key].toolText()
	switch {
	case s.err:
		return roleFailed, true
	case l.running():
		return roleRunning, true
	case strings.HasSuffix(s.name, "llm_request"):
		return roleModel, true
	case tool != "" || strings.HasSuffix(s.name, ".tool") || s.key.speaker == speakerServer || s.key.speaker == "system" && !s.isLife():
		return roleTool, true
	case s.isLife():
		return roleQuiet, true
	}
	return 0, false
}

// cellsOf writes the cells of a line of the tree for the columns c: the time,
// the realm, the name, the duration, the mark of an error, the bar and the
// count of the hidden spans, each in the style of its role. The table puts a
// space between two cells.
func (tv *traceView) cellsOf(i int, c cols, t0, t1 time.Time) []*tview.TableCell {
	l := tv.lines[i]
	pad := func(text string, w int, right bool) string {
		if gap := w - uniseg.StringWidth(text); gap > 0 {
			if right {
				return strings.Repeat(" ", gap) + text
			}
			return text + strings.Repeat(" ", gap)
		}
		return text
	}
	var out []*tview.TableCell
	add := func(text string, r role, ok bool) {
		style := textStyle
		if ok {
			style = styleOf(r)
		}
		out = append(out, tview.NewTableCell(text).SetStyle(style))
	}
	lineRole, has := tv.roleOf(l)
	// A line that failed has its color where the column of the mark shows the
	// word: the color never stands alone.
	failed := has && lineRole == roleFailed && c.mark == 0
	has = has && !failed
	if len(tv.times) > 0 {
		add(tv.times[i], roleQuiet, true)
	}
	if c.realm > 0 {
		realm := tv.realms[i]
		if c.shortRealm {
			realm = shortRealm(realm)
		}
		add(pad(realm, c.realm, false), rolePlace, realm != "")
	}
	add(pad(tv.partsOf(i).fit(c.name), c.name, false), lineRole, has)
	add(pad(tv.lineDur(l), c.dur, true), 0, false)
	if c.mark > 0 {
		mark := ""
		switch {
		case l.s.err:
			mark = ownMark
		case l.hiddenErr:
			mark = hiddenMark
		}
		add(pad(mark, c.mark, false), roleFailed, mark != "")
	}
	if c.bar > 0 {
		// A bar is colored where its line failed or runs: a color of a model
		// or of a tool on a bar says nothing more than on the name.
		add("|"+tv.barOf(l, c.bar-2, t0, t1)+"|", lineRole, has && (lineRole == roleFailed || lineRole == roleRunning))
	}
	if c.hid > 0 {
		hid := ""
		if l.hidden > 0 {
			hid = "+" + strconv.Itoa(l.hidden)
		}
		add(pad(hid, c.hid, true), roleQuiet, hid != "")
	}
	return out
}

// timesOf returns the time that each line starts with, in local time, or nil
// for a view of a trace. A view of a task has the seconds. A view of a realm
// has the minutes, and the day too when a line is of another day than today.
func (tv *traceView) timesOf() []string {
	layout := "15:04:05"
	switch tv.kind {
	case traceKind:
		return nil
	case realmKind:
		layout = "15:04"
		today := time.Now().Format("01-02")
		for _, l := range tv.lines {
			if l.s.start.Local().Format("01-02") != today {
				layout = "01-02 15:04"
				break
			}
		}
	}
	out := make([]string, len(tv.lines))
	for i, l := range tv.lines {
		out[i] = l.s.start.Local().Format(layout)
	}
	return out
}

// barOf draws the time of a line within the time of the trace in w cells, at
// least one cell wide. The time of repeats is from the start of the first to
// the end of the last.
func (tv *traceView) barOf(l tline, w int, t0, t1 time.Time) string {
	start, end := l.s.start, l.s.end(tv.at)
	if r := l.group; r != nil {
		end = r.end
		if r.open {
			end = maxTime(tv.at, end)
		}
	}
	total := float64(t1.Sub(t0))
	if total <= 0 {
		total = 1
	}
	from := int(math.Floor(float64(start.Sub(t0)) / total * float64(w)))
	to := int(math.Ceil(float64(end.Sub(t0)) / total * float64(w)))
	from = min(max(from, 0), w-1)
	to = min(max(to, from+1), w)
	return strings.Repeat(" ", from) + strings.Repeat("█", to-from) + strings.Repeat(" ", w-to)
}

// fillStatus writes the line of status: the keys and one fact, or the text
// that takes the line. The title holds the id of the trace.
func (tv *traceView) fillStatus() {
	fact, warn := tv.fact()
	keys := tv.holdKeys
	if keys == nil {
		keys = spansKeys(tv.kind, tv.leave != nil || tv.inner)
	}
	tv.status.set(keys, fact, takesOf(tv.note, cmp.Or(tv.err, tv.listErr, tv.showErr, tv.factsErr)))
	tv.status.warn = warn
	tv.status.failed = tv.noteFailed && tv.note != ""
}

// fact returns the state that lasts, and else the count. Of two states the
// first of these shows: no span to read, the traces or the spans that the
// view cut, a Follow that starts again, a span that the trace lacks. It says
// whether a person should know the fact: a state is one, a count is not.
func (tv *traceView) fact() (string, bool) {
	cut, count := "", ""
	if tv.realmFact != nil {
		cut, count = tv.realmFact()
	}
	switch {
	case tv.lack != "":
		return tv.lack, true
	case tv.noReader:
		return "no read service", true
	case tv.noPath != "":
		return tv.noPath, true
	case cut != "":
		return cut, true
	case tv.cut:
		return fmt.Sprintf("first %d spans", maxTraceSpans), true
	case tv.followErr != "":
		return "Follow starts again", true
	case tv.missed != "":
		return tv.missed, true
	case tv.kind == realmKind:
		return count, false
	case tv.read && tv.count == 1:
		return "1 span", false
	case tv.read:
		return fmt.Sprintf("%d spans", tv.count), false
	}
	return "", false
}

// say shows text in the line of status, or clears it when text is empty.
func (tv *traceView) say(text string) {
	tv.note = text
	tv.noteFailed = false
	tv.fillStatus()
}

// fail shows text in the line of status as a failure.
func (tv *traceView) fail(text string) {
	tv.note, tv.noteFailed = text, true
	tv.fillStatus()
}

// key acts on the keys that hold for the whole screen, and passes the
// others to the pane that has the focus.
func (tv *traceView) key(ev *tcell.EventKey) *tcell.EventKey {
	switch {
	case ev.Key() == tcell.KeyRune && ev.Rune() == 'q':
		tv.traceData.app.Stop()
	case ev.Key() == tcell.KeyEscape:
		if tv.leave != nil {
			tv.leave()
		} else {
			tv.back()
		}
	case letterOf(ev) == 'o' && tv.kind == traceKind:
		tv.openTask()
	case letterOf(ev) == 'o' || letterOf(ev) == 't' && tv.kind != traceKind:
		tv.openTrace()
	case letterOf(ev) == 'p':
		tv.openOutput()
	case ev.Key() == tcell.KeyRight:
		tv.unfoldPicked()
	case ev.Key() == tcell.KeyLeft:
		tv.foldPicked()
	case ev.Key() == tcell.KeyRune && ev.Rune() == 'n':
		tv.step(1)
	case ev.Key() == tcell.KeyRune && ev.Rune() == 'N':
		tv.step(-1)
	default:
		return ev
	}
	return nil
}

// current returns the index of the selected line.
func (tv *traceView) current() (int, bool) {
	row, _ := tv.tree.GetSelection()
	return row, row >= 0 && row < len(tv.lines)
}

// unfoldPicked opens the selected line: a folded line shows its children, each
// folded, repeats show their spans, and a chain shows its levels. A line with
// nothing to open does nothing.
func (tv *traceView) unfoldPicked() {
	i, ok := tv.current()
	if !ok {
		return
	}
	l := tv.lines[i]
	keys := tv.tr.opens(l)
	if len(keys) == 0 {
		return
	}
	if tv.rs != nil {
		// A task is the end of this tree: its view has its spans.
		tv.rs.unfoldEntry(tv, l.s)
		return
	}
	for _, k := range keys {
		tv.unfold[k] = true
	}
	for _, s := range tv.membersOf(l) {
		tv.want(s.key.path)
	}
	tv.rebuild()
}

// membersOf returns the spans that a line stands for.
func (tv *traceView) membersOf(l tline) []*tspan {
	switch {
	case l.group != nil:
		return l.group.members
	case l.chain != nil:
		return l.chain
	}
	return []*tspan{l.s}
}

// foldPicked closes the selected line when it is open, and the repeats that it
// is a span of when it is not, and else selects the line of its parent.
func (tv *traceView) foldPicked() {
	i, ok := tv.current()
	if !ok {
		return
	}
	l := tv.lines[i]
	switch keys := tv.tr.shuts(l, tv.unfold); {
	case len(keys) > 0:
		for _, k := range keys {
			delete(tv.unfold, k)
		}
		tv.rebuild()
	case tv.rs != nil && tv.rs.foldEntry(tv, l.s):
	case l.member != nil:
		delete(tv.unfold, l.member.key)
		tv.rebuild()
	case l.up >= 0:
		tv.tree.Select(l.up, 0)
	}
}

// step selects the next sibling of the selected line, or with a negative way
// the previous one: the next line of the same parent, which skips all that the
// line holds. It does nothing at the last or the first sibling.
func (tv *traceView) step(way int) {
	i, ok := tv.current()
	if !ok {
		return
	}
	up := tv.lines[i].up
	for j := i + way; j >= 0 && j < len(tv.lines) && j != up; j += way {
		switch {
		case tv.lines[j].up == up:
			tv.tree.Select(j, 0)
			return
		case way > 0 && tv.lines[j].up < up:
			return
		}
	}
}

// back closes the selected line when it is open. A closed line that has a line
// of its parent selects that line and closes it, and a line at the left edge
// does nothing.
func (tv *traceView) back() {
	i, ok := tv.current()
	if !ok {
		return
	}
	l := tv.lines[i]
	switch keys := tv.tr.shuts(l, tv.unfold); {
	case len(keys) > 0:
		for _, k := range keys {
			delete(tv.unfold, k)
		}
	case tv.rs != nil && tv.rs.foldEntry(tv, l.s):
		return
	case l.member != nil:
		delete(tv.unfold, l.member.key)
	case l.up >= 0:
		above := tv.lines[l.up]
		tv.picked, tv.hasPick = above.s.key, true
		for _, k := range tv.tr.shuts(above, tv.unfold) {
			delete(tv.unfold, k)
		}
	default:
		return
	}
	tv.rebuild()
}

// openLine opens the view of the span of line i, in a new pane of Rex, or
// in place of the tree. In a view of a realm it opens the view of the task of
// the line, and the trace for a line that has no task with a view.
func (tv *traceView) openLine(i int) {
	if i < 0 || i >= len(tv.lines) {
		return
	}
	if tv.kind == realmKind {
		if s := tv.lines[i].s; s.isLife() && tv.known[taskID(s)] {
			tv.nav.open(rex.View{Kind: rex.Task, ID: taskID(s)}, tv)
		} else {
			tv.openTraceAt(s)
		}
		return
	}
	id := strings.ToLower(tv.lines[i].s.key.id)
	if !rex.IsSpanID(id) {
		tv.say("this span has no id of 16 hexadecimal digits: Enter opens no span")
		return
	}
	tv.nav.open(rex.View{Kind: rex.Span, ID: tv.lines[i].s.key.trace, Span: id}, tv)
}

// openTask opens the view of the task of the selected line, when the line is
// the life of a task that the lists hold.
func (tv *traceView) openTask() {
	i, ok := tv.current()
	if !ok {
		return
	}
	s := tv.lines[i].s
	id := taskID(s)
	switch {
	case !s.isLife():
		tv.say("this line is no task: o opens the view of a task from the line of a task")
	case !tv.known[id]:
		tv.say("the lists do not hold this task: o opens no view")
	default:
		tv.nav.open(rex.View{Kind: rex.Task, ID: id}, tv)
	}
}

// openOutput opens the output of the task in which the span of the selected
// line ran. In the view of a task it opens the output of that task for a line
// whose task the lists do not hold, and when there is no line.
func (tv *traceView) openOutput() {
	id := ""
	if i, ok := tv.current(); ok {
		id = taskID(tv.lines[i].s)
	}
	if !tv.known[id] {
		id = tv.ownTask
	}
	if id == "" {
		tv.say("the lists do not hold the task of this line: p opens no output")
		return
	}
	tv.nav.open(rex.View{Kind: rex.Output, ID: id}, tv)
}

// openTrace opens the trace of the selected line at its span, in a new pane
// of Rex or in place of the view.
func (tv *traceView) openTrace() {
	if i, ok := tv.current(); ok {
		tv.openTraceAt(tv.lines[i].s)
	}
}

// openTraceAt opens the trace of the span s at s.
func (tv *traceView) openTraceAt(s *tspan) {
	id := strings.ToLower(s.key.id)
	if !rex.IsTraceID(s.key.trace) || !rex.IsSpanID(id) {
		tv.say("this span has no trace id of 32 and span id of 16 hexadecimal digits: it opens no trace")
		return
	}
	tv.nav.open(rex.View{Kind: rex.Trace, ID: s.key.trace, Span: id}, tv)
}
