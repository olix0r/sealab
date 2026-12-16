package top

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/rivo/uniseg"

	"sealab/internal/rex"
	"sealab/internal/telemetry/readapi"
)

// The bounds of the view of a trace. A span is what its sender wrote, as in
// the stream: each text of a line is cut when the line is made.
const (
	// maxTraceSpans is the most spans that the view holds.
	maxTraceSpans = 10000
	// maxFollows is the most calls of Follow that run at once.
	maxFollows = 8
	// maxIndent is the most levels that a line indents: a tree that is
	// unfolded to a great depth keeps its lines on the screen.
	maxIndent = 32
	// minBar is the least cells that the bar has, with its two edges.
	minBar = 10
	// toolAttr is the attribute that names the tool of a span.
	toolAttr = "gen_ai.tool.name"
	// The marks of an error: the span's own, and one that a fold hides.
	ownMark, hiddenMark = "error", "(err)"
)

// attrInfo is what an export of a task says of one of its spans.
type attrInfo struct {
	// detail is the span's whole detail, as the stream shows it, cut.
	detail string
	// tool is the value of the attribute that names the tool.
	tool string
}

// followState is a call of Follow of the path of a task.
type followState struct {
	cancel context.CancelFunc
	done   bool
}

// traceView is the view of a trace: its spans as a tree, and the detail of a
// span in place of the tree.
type traceView struct {
	*detailPane
	ctx    context.Context
	cancel context.CancelFunc
	app    *tview.Application
	c      *client
	nav    *nav
	// every is the time between two reads.
	every time.Duration
	id    string
	// seek is the span that the view starts on, or empty.
	seek  string
	leave func()

	tree   *fitTable
	status *tview.TextView
	root   *tview.Flex

	// The fields below are read and written on the application's goroutine
	// alone, but dirty.
	reader string
	// taskAt holds the tasks of the lists by their path, known the ids of
	// the tasks, and labels their labels.
	taskAt map[string]taskInfo
	known  map[string]bool
	labels map[string]string
	tr     *tree
	// read says that a read gave a tree, and at is the time of that read.
	read    bool
	at      time.Time
	count   int
	cut     bool
	err     string
	note    string
	unfold  map[spanKey]bool
	lines   []tline
	rows    []spanLine
	picked  spanKey
	hasPick bool
	filling bool
	// attrs holds what the exports said of the spans, missing the spans of
	// a task that ended and whose exports have none, and follows the calls
	// of Follow by the path of the task.
	attrs     map[spanKey]attrInfo
	missing   map[spanKey]bool
	follows   map[string]*followState
	followErr string
	sem       chan struct{}
	dirty     atomic.Bool
}

// taskInfo is a task of the lists.
type taskInfo struct {
	id    string
	ended bool
}

// newTraceView makes the view of the trace that target names. It shows
// nothing until start. Esc calls leave at the tree, when leave is not nil.
func newTraceView(ctx context.Context, app *tview.Application, c *client, n *nav, target rex.View, leave func()) *traceView {
	ctx, cancel := context.WithCancel(ctx)
	tv := &traceView{ctx: ctx, cancel: cancel, app: app, c: c, nav: n, every: pollEvery, id: strings.ToLower(target.ID), seek: strings.ToLower(target.Span), leave: leave,
		unfold: map[spanKey]bool{}, attrs: map[spanKey]attrInfo{}, missing: map[spanKey]bool{}, follows: map[string]*followState{}, sem: make(chan struct{}, maxFollows)}
	tv.tree = &fitTable{Table: tview.NewTable().SetSelectedStyle(selectedStyle).SetSelectable(false, false), fit: func(int) { tv.fill() }}
	tv.tree.SetBorder(true).SetTitle(" trace " + tv.id + " ")
	tv.tree.SetSelectionChangedFunc(func(row, _ int) {
		if !tv.filling && row >= 0 && row < len(tv.lines) {
			tv.picked, tv.hasPick = tv.lines[row].s.key, true
		}
	})
	tv.tree.SetSelectedFunc(func(row, _ int) { tv.openLine(row) })
	// As in the stream, the second of two quick clicks on two lines selects
	// its line and opens nothing.
	tv.tree.double = func(row int) {
		if selected, _ := tv.tree.GetSelection(); row != selected {
			if row >= 0 && row < len(tv.lines) {
				tv.tree.Select(row, 0)
			}
			return
		}
		tv.openLine(row)
	}
	tv.status = tview.NewTextView().SetDynamicColors(false).SetRegions(false).SetWrap(false)
	tv.detailPane = newDetailPane(app, tv.tree, tv.tree)
	tv.items = func() []spanLine { return tv.rows }
	tv.fill = func() { tv.fillTree() }
	tv.pick = func(i int) { tv.tree.Select(i, 0) }
	tv.onShow = func(i int) { tv.want(tv.lines[i].s.key.path) }
	tv.root = tview.NewFlex().SetDirection(tview.FlexRow).AddItem(tv.right, 0, 1, true).AddItem(tv.status, 1, 0, false)
	tv.fillStatus()
	return tv
}

func (tv *traceView) frame() *frame {
	return &frame{root: tv.root, focus: func() tview.Primitive { return tv.tree }, key: tv.key, start: tv.start, stop: tv.cancel}
}

// start starts the reads.
func (tv *traceView) start() {
	go tv.flush()
	go tv.poll()
}

func (tv *traceView) queue(f func())     { queueOf(tv.ctx, tv.app.QueueUpdateDraw, f) }
func (tv *traceView) queueOnly(f func()) { queueOf(tv.ctx, tv.app.QueueUpdate, f) }

// flush draws the tree again, at most each drawEvery, when exports gave
// attributes that the tree does not show.
func (tv *traceView) flush() {
	tick := time.NewTicker(drawEvery)
	defer tick.Stop()
	for {
		select {
		case <-tv.ctx.Done():
			return
		case <-tick.C:
		}
		if tv.dirty.Swap(false) {
			tv.queue(tv.rebuild)
		}
	}
}

// traceRead is what one read gave.
type traceRead struct {
	snap  *snapshot
	spans []readapi.Span
	// more says that the trace has more spans than maxTraceSpans.
	more bool
	// got says that the read of Trace gave an answer.
	got bool
	err error
	at  time.Time
}

// poll reads the lists and the trace each tv.every, until a read finds no open
// span: such a trace does not change. A read that failed is read again.
func (tv *traceView) poll() {
	for {
		r := tv.readOnce()
		if tv.ctx.Err() != nil {
			return
		}
		tv.queue(func() { tv.update(r) })
		if r.got {
			open := false
			for _, s := range r.spans {
				open = open || s.Open
			}
			if !open {
				return
			}
		}
		select {
		case <-tv.ctx.Done():
			return
		case <-time.After(tv.every):
		}
	}
}

// readOnce reads the lists, and then the parts of Trace until the last or
// until the trace has maxTraceSpans spans.
func (tv *traceView) readOnce() traceRead {
	r := traceRead{at: time.Now()}
	if r.snap, r.err = tv.c.lists(tv.ctx, r.at); r.err != nil {
		return r
	}
	if r.snap.reader == "" {
		r.err = errors.New("no service of the protocol " + readapi.Protocol + " answers at " + tv.c.socket)
		return r
	}
	in := readapi.TraceInput{TraceID: tv.id}
	for part := 0; ; part++ {
		var out readapi.TraceOutput
		if r.err = tv.c.call(tv.ctx, "POST", "/"+r.snap.reader+"/Trace", in, &out); r.err != nil {
			return r
		}
		r.spans = append(r.spans, out.Spans...)
		if len(r.spans) > maxTraceSpans {
			r.spans, r.more = r.spans[:maxTraceSpans], true
		}
		if out.Cursor == "" || r.more {
			r.more = r.more || out.Cursor != ""
			r.got = true
			return r
		}
		if part+1 == maxParts {
			r.err = fmt.Errorf("/%s/Trace has more than %d parts", r.snap.reader, maxParts)
			return r
		}
		in.Cursor = out.Cursor
	}
}

// update shows a read. A read that failed keeps what the view showed, and
// says the error.
func (tv *traceView) update(r traceRead) {
	if r.err != nil {
		tv.err = r.err.Error()
		tv.fillStatus()
		return
	}
	tv.err = ""
	tv.reader = r.snap.reader
	tv.takeLists(r.snap)
	tv.tr, tv.count, tv.cut, tv.at = buildTree(r.spans), len(r.spans), r.more, r.at
	first := !tv.read
	tv.read = true
	if first && tv.seek != "" {
		tv.seekSpan()
	}
	tv.rebuild()
	tv.finishFollows()
}

// takeLists takes the tasks of the lists: their paths, ids and labels.
func (tv *traceView) takeLists(snap *snapshot) {
	tv.taskAt, tv.known, tv.labels = map[string]taskInfo{}, map[string]bool{}, map[string]string{}
	for _, t := range snap.tasks {
		tv.known[t.ID] = true
		tv.labels[t.ID] = t.Label
	}
	for _, l := range snap.lines(nil) {
		// The path "/" is a realm's or the host's, or the task's own at a
		// task's socket: the view reads no stream of it.
		if l.kind == taskLine && l.path != "" && l.path != "/" {
			tv.taskAt[l.path] = taskInfo{l.name, l.ended()}
		}
	}
}

// seekSpan selects the first span of the id that the view starts on, with
// the lines above it unfolded, or says that the trace holds none.
func (tv *traceView) seekSpan() {
	for _, s := range tv.tr.spans {
		if s.key.id == tv.seek {
			tv.picked, tv.hasPick = s.key, true
			tv.reveal(s)
			return
		}
	}
	tv.note = "the trace holds no span " + tv.seek + ": the view starts as without it"
}

// reveal unfolds each line above s.
func (tv *traceView) reveal(s *tspan) {
	for p := s.parent; p != nil; p = p.parent {
		tv.unfoldSpan(p)
	}
}

// unfoldSpan unfolds a line, and reads the attributes of its task.
func (tv *traceView) unfoldSpan(s *tspan) {
	tv.unfold[s.key] = true
	tv.want(s.key.path)
}

// rebuild writes the tree again from the lists and the spans. The selection
// stays on its span: when a fold hides that span, as when a tool comes below
// its turn, the lines above it unfold. The detail stays on its span.
func (tv *traceView) rebuild() {
	if tv.tr == nil {
		return
	}
	var shown spanKey
	hadShown := tv.shown > 0 && tv.shown <= len(tv.lines)
	if hadShown {
		shown = tv.lines[tv.shown-1].s.key
	}
	tv.lines = tv.tr.lines(tv.unfold)
	if s, ok := tv.tr.byKey[tv.picked]; ok && tv.hasPick && tv.indexOfKey(s.key) < 0 {
		tv.reveal(s)
		tv.lines = tv.tr.lines(tv.unfold)
	}
	if hadShown {
		if i := tv.indexOfKey(shown); i >= 0 {
			tv.shown = i + 1
		}
	}
	tv.fillTree()
	tv.fillStatus()
}

// indexOfKey returns the index of the line of the span, or -1.
func (tv *traceView) indexOfKey(k spanKey) int {
	for i, l := range tv.lines {
		if l.s.key == k {
			return i
		}
	}
	return -1
}

// bounds returns the time of the trace: from the start of its first span to
// the end of its last, and to now for an open span.
func (tv *traceView) bounds() (t0, t1 time.Time) {
	for i, s := range tv.tr.spans {
		end := s.end(tv.at)
		if i == 0 || s.start.Before(t0) {
			t0 = s.start
		}
		if i == 0 || end.After(t1) {
			t1 = end
		}
	}
	return t0, t1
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
// table has, and the rows of the detail.
func (tv *traceView) fillTree() {
	tv.filling = true
	defer func() { tv.filling = false }()
	tv.tree.Clear()
	// A Table keeps its end in sight after any draw that has room to spare:
	// SetOffset keeps the offset, as the tree of the realms does.
	tv.tree.SetOffset(tv.tree.GetOffset())
	tv.tree.SetSelectable(len(tv.lines) > 0, false)
	tv.rows = make([]spanLine, len(tv.lines))
	if tv.tr == nil || len(tv.lines) == 0 {
		return
	}
	t0, t1 := tv.bounds()
	cols := tv.layoutOf(tv.tree.width)
	at := 0
	for i, l := range tv.lines {
		tv.tree.SetCell(i, 0, tview.NewTableCell(tv.textOf(l, cols, t0, t1)).SetSelectable(true))
		tv.rows[i] = spanLine{seq: i + 1, detail: tv.detailOf(l.s)}
		if tv.hasPick && l.s.key == tv.picked {
			at = i
		}
	}
	tv.tree.Select(at, 0)
	tv.picked, tv.hasPick = tv.lines[at].s.key, true
	if tv.shown != 0 {
		tv.titleDetail()
		if page, _ := tv.right.GetFrontPage(); page == "detail" && tv.shown <= len(tv.rows) {
			row, col := tv.detail.GetScrollOffset()
			tv.detail.SetText(tv.rows[tv.shown-1].detail).ScrollTo(row, col)
		}
	}
}

// cols is the layout of a line: the width of each column, and 0 for a
// column that the pane drops.
type cols struct{ name, dur, mark, bar, hid int }

// layoutOf chooses the columns for a pane of width cells. A narrow pane drops
// the bar first, then the count of the hidden spans, then the mark of an
// error, and cuts the name last. The duration stays. A width of 0, before the
// first draw, is wide.
func (tv *traceView) layoutOf(width int) cols {
	if width == 0 {
		width = 120
	}
	var c cols
	for _, l := range tv.lines {
		c.name = max(c.name, uniseg.StringWidth(tv.nameOf(l)))
		c.dur = max(c.dur, uniseg.StringWidth(tv.durOf(l.s)))
		if l.s.err || l.hiddenErr {
			c.mark = len(ownMark)
		}
		if l.hidden > 0 {
			c.hid = max(c.hid, len("+"+strconv.Itoa(l.hidden)))
		}
	}
	used := c.name + 1 + c.dur
	if used > width {
		c.name = max(width-1-c.dur, 1)
		return cols{name: c.name, dur: c.dur}
	}
	out := cols{name: c.name, dur: c.dur}
	for _, step := range []struct {
		w   int
		set func(int)
	}{{c.mark, func(w int) { out.mark = w }}, {c.hid, func(w int) { out.hid = w }}} {
		if step.w == 0 {
			continue
		}
		if used+1+step.w > width {
			return out
		}
		used += 1 + step.w
		step.set(step.w)
	}
	if bar := width - used - 1; bar >= minBar {
		out.bar = bar
	}
	return out
}

// nameOf writes the name of a line: indented by its depth, then the name
// of the span, and then the label of a task, or its id, and the name of a
// tool. Each text is a sender's, and is bound to its line.
func (tv *traceView) nameOf(l tline) string {
	name := strings.Repeat("  ", min(l.depth, maxIndent)) + cell(l.s.name, maxName)
	if more := tv.moreOf(l.s); more != "" {
		name += " " + cell(more, maxWhere)
	}
	return name
}

// moreOf is what follows the name of a span: for the span of a task's life the
// label that Trace gives, else the label of the lists, else the id of the
// task, and then the tool that an export names.
func (tv *traceView) moreOf(s *tspan) string {
	var more string
	if s.isLife() {
		id := s.key.path[strings.LastIndex(s.key.path, "/")+1:]
		more = id
		if label := cmp.Or(s.label, tv.labels[id]); label != "" {
			more = label
		}
	}
	if tool := tv.attrs[s.key].tool; tool != "" {
		more += " " + tool
	}
	return strings.TrimSpace(more)
}

// durOf writes the duration of a span, or "open".
func (tv *traceView) durOf(s *tspan) string {
	switch {
	case s.open:
		return "open"
	case s.dur < 100*time.Millisecond:
		return strconv.FormatInt(s.dur.Milliseconds(), 10) + "ms"
	}
	return strconv.FormatFloat(s.dur.Seconds(), 'f', 1, 64) + "s"
}

// textOf writes a line of the tree for the columns c.
func (tv *traceView) textOf(l tline, c cols, t0, t1 time.Time) string {
	pad := func(text string, w int, right bool) string {
		if gap := w - uniseg.StringWidth(text); gap > 0 {
			if right {
				return strings.Repeat(" ", gap) + text
			}
			return text + strings.Repeat(" ", gap)
		}
		return text
	}
	name := tv.nameOf(l)
	if uniseg.StringWidth(name) > c.name {
		name = cut(name, c.name)
	}
	parts := []string{pad(name, c.name, false), pad(tv.durOf(l.s), c.dur, true)}
	if c.mark > 0 {
		mark := ""
		switch {
		case l.s.err:
			mark = ownMark
		case l.hiddenErr:
			mark = hiddenMark
		}
		parts = append(parts, pad(mark, c.mark, false))
	}
	if c.bar > 0 {
		parts = append(parts, "|"+tv.barOf(l.s, c.bar-2, t0, t1)+"|")
	}
	if c.hid > 0 {
		hid := ""
		if l.hidden > 0 {
			hid = "+" + strconv.Itoa(l.hidden)
		}
		parts = append(parts, pad(hid, c.hid, true))
	}
	return strings.Join(parts, " ")
}

// barOf draws the time of a span within the time of the trace in w cells,
// at least one cell wide.
func (tv *traceView) barOf(s *tspan, w int, t0, t1 time.Time) string {
	total := float64(t1.Sub(t0))
	if total <= 0 {
		total = 1
	}
	from := int(math.Floor(float64(s.start.Sub(t0)) / total * float64(w)))
	to := int(math.Ceil(float64(s.end(tv.at).Sub(t0)) / total * float64(w)))
	from = min(max(from, 0), w-1)
	to = min(max(to, from+1), w)
	return strings.Repeat(" ", from) + strings.Repeat("█", to-from) + strings.Repeat(" ", w-to)
}

// detailOf writes the detail of a span: what Trace says of it, and what its
// task's export says when the view has read it.
func (tv *traceView) detailOf(s *tspan) string {
	a, hasAttrs := tv.attrs[s.key]
	text := a.detail
	if !hasAttrs {
		m := map[string]any{"name": s.name, "traceId": tv.id, "spanId": s.key.id,
			"startTimeUnixNano": strconv.FormatInt(s.start.UnixNano(), 10)}
		if s.parentID != "" {
			m["parentSpanId"] = s.parentID
		}
		if !s.open {
			m["endTimeUnixNano"] = strconv.FormatInt(s.start.Add(s.dur).UnixNano(), 10)
		}
		if s.err {
			m["status"] = map[string]any{"code": float64(2)}
		}
		var links []any
		for _, l := range s.links {
			links = append(links, map[string]any{"traceId": l.TraceID, "spanId": l.SpanID})
		}
		if links != nil {
			m["links"] = links
		}
		text = lineOf(s.key.path, "", m).detail
	}
	d := &detail{}
	d.write(text)
	d.field("speaker", s.key.speaker)
	d.field("trace by", s.traceBy)
	if len(s.facts) > 0 {
		d.write("facts\n")
		for _, k := range sortedKeys(s.facts) {
			d.value("  "+oneLine(cutBytes(k, maxText))+" = ", s.facts[k], "  ")
		}
	}
	if tv.missing[s.key] {
		d.write("the store no longer holds the attributes of this span\n")
	}
	return d.String()
}

// fillStatus writes the line of status: what went wrong first, and the
// socket last. The title holds the id of the trace.
func (tv *traceView) fillStatus() {
	var parts []string
	if tv.note != "" {
		parts = append(parts, tv.note)
	}
	if tv.err != "" {
		parts = append(parts, "the last read failed: "+tv.err)
	}
	if tv.followErr != "" {
		parts = append(parts, tv.followErr)
	}
	switch {
	case tv.cut:
		parts = append(parts, fmt.Sprintf("%d spans: the trace has more, and the view holds the first %d", tv.count, maxTraceSpans))
	case tv.read && tv.count == 1:
		parts = append(parts, "1 span")
	case tv.read:
		parts = append(parts, fmt.Sprintf("%d spans", tv.count))
	}
	esc := "Esc goes back"
	if tv.leave != nil {
		esc = "Esc goes back to the view before"
	}
	parts = append(parts, "q quits, Right unfolds, Left folds, Enter shows the span, o opens a task, "+esc, tv.c.socket)
	tv.status.SetText(cell("sealab view trace  "+strings.Join(parts, "  ·  "), 1024))
}

// say shows text in the line of status, or clears it when text is empty.
func (tv *traceView) say(text string) {
	tv.note = text
	tv.fillStatus()
}

// key acts on the keys that hold for the whole screen, and passes the
// others to the pane that has the focus.
func (tv *traceView) key(ev *tcell.EventKey) *tcell.EventKey {
	switch {
	case ev.Key() == tcell.KeyRune && ev.Rune() == 'q':
		tv.app.Stop()
	case ev.Key() == tcell.KeyEscape:
		if !tv.closeDetail() && tv.leave != nil {
			tv.leave()
		}
	case ev.Key() == tcell.KeyRune && ev.Rune() == 'o':
		tv.openTask()
	case tv.detailKey(ev):
	case ev.Key() == tcell.KeyRight:
		tv.unfoldPicked()
	case ev.Key() == tcell.KeyLeft:
		tv.foldPicked()
	default:
		return ev
	}
	return nil
}

// current returns the line that the detail shows, or else the selected
// line.
func (tv *traceView) current() (int, bool) {
	if page, _ := tv.right.GetFrontPage(); page == "detail" {
		return tv.shown - 1, tv.shown >= 1 && tv.shown <= len(tv.lines)
	}
	row, _ := tv.tree.GetSelection()
	return row, row >= 0 && row < len(tv.lines)
}

// unfoldPicked shows the children of the selected line, each folded. A line
// with nothing to unfold does nothing.
func (tv *traceView) unfoldPicked() {
	i, ok := tv.current()
	if !ok || tv.unfold[tv.lines[i].s.key] || tv.lines[i].hidden == 0 {
		return
	}
	tv.unfoldSpan(tv.lines[i].s)
	tv.rebuild()
}

// foldPicked folds the selected line when it is unfolded, and else selects
// the line above it on the screen.
func (tv *traceView) foldPicked() {
	i, ok := tv.current()
	if !ok {
		return
	}
	l := tv.lines[i]
	switch {
	case tv.unfold[l.s.key]:
		delete(tv.unfold, l.s.key)
		tv.rebuild()
	case l.up >= 0:
		tv.tree.Select(l.up, 0)
	}
}

// openLine shows the detail of line i, and reads the attributes of its task.
func (tv *traceView) openLine(i int) {
	if i < 0 || i >= len(tv.lines) {
		return
	}
	tv.openAt(i)
}

// openTask opens the view of the task of the selected line, when the line is
// the life of a task that the lists hold.
func (tv *traceView) openTask() {
	i, ok := tv.current()
	if !ok {
		return
	}
	s := tv.lines[i].s
	id := s.key.path[strings.LastIndex(s.key.path, "/")+1:]
	switch {
	case !s.isLife():
		tv.say("this line is no task: o opens the view of a task from the line of a task")
	case !tv.known[id]:
		tv.say("the lists do not hold this task: o opens no view")
	default:
		tv.nav.open(rex.View{Kind: rex.Task, ID: id}, tv.say)
	}
}

// want starts the read of the attributes of the spans of the path, when the
// path is a task's and no read of it started. A path is a task's when the
// lists hold the task or the tree holds the span of its life: a removed task
// is in the tree alone. It never starts one for the
// path of a realm or for "/": that stream holds every task below it.
func (tv *traceView) want(path string) {
	if _, ok := tv.follows[path]; ok || tv.reader == "" {
		return
	}
	if _, ok := tv.taskAt[path]; !ok && tv.lifeAt(path) == nil {
		return
	}
	ctx, cancel := context.WithCancel(tv.ctx)
	e := &followState{cancel: cancel}
	tv.follows[path] = e
	go tv.runFollow(ctx, path, tv.reader, e)
}

// lifeAt returns the span of a task's life at the path, or nil. The path "/"
// and the empty path are no task's.
func (tv *traceView) lifeAt(path string) *tspan {
	if tv.tr == nil || path == "" || path == "/" {
		return nil
	}
	for _, s := range tv.tr.spans {
		if s.key.path == path && s.isLife() {
			return s
		}
	}
	return nil
}

// taskEnded says that the task at the path ended: by the lists, and for a
// task that they no longer hold, by the span of its life.
func (tv *traceView) taskEnded(path string) bool {
	if t, ok := tv.taskAt[path]; ok {
		return t.ended
	}
	l := tv.lifeAt(path)
	return l != nil && !l.open
}

// runFollow follows the traces of the path, as the stream does: a Follow
// that ends starts again after a wait, from the cursor of its last line. At
// most maxFollows run at once.
func (tv *traceView) runFollow(ctx context.Context, path, reader string, e *followState) {
	cursor, wait := "", retryFirst
	for {
		select {
		case tv.sem <- struct{}{}:
		case <-ctx.Done():
			return
		}
		got, began := false, time.Now()
		// It asks no last: it needs the attributes of every span of the task.
		err := tv.c.follow(ctx, reader, path, cursor, 0, func(fl followLine) {
			if fl.Cursor != "" {
				cursor = fl.Cursor
			}
			infos := attrsOf(fl, tv.id)
			got = got || len(infos) > 0
			alive := len(fl.Export) == 0 && !fl.Gone
			tv.queueOnly(func() { tv.followed(path, e, infos, alive) })
		})
		<-tv.sem
		if ctx.Err() != nil {
			return
		}
		if got || time.Since(began) > wait {
			wait = retryFirst
		}
		what := "the stream of the attributes ended"
		if !errors.Is(err, io.EOF) {
			what = "the stream of the attributes failed: " + err.Error()
		}
		what += "; it starts again in " + wait.String()
		tv.queue(func() { tv.followErr = what; tv.fillStatus() })
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		tv.queue(func() { tv.followErr = ""; tv.fillStatus() })
		wait = min(2*wait, retryMost)
	}
}

// followed takes what a line of Follow of the path said. A Follow of a task
// that ended ends when each span of the path that the tree holds has its
// attributes, or at the first line that says that the call lives.
func (tv *traceView) followed(path string, e *followState, infos map[spanKey]attrInfo, alive bool) {
	if e.done {
		return
	}
	for k, a := range infos {
		if _, ok := tv.attrs[k]; ok || len(tv.attrs) < maxTraceSpans {
			tv.attrs[k] = a
			tv.dirty.Store(true)
		}
	}
	tv.finishFollow(path, e, alive)
}

// finishFollow ends the Follow of a task that ended, when it may.
func (tv *traceView) finishFollow(path string, e *followState, alive bool) {
	if e.done || !tv.taskEnded(path) {
		return
	}
	var lacking []spanKey
	if tv.tr != nil {
		for _, s := range tv.tr.spans {
			if _, ok := tv.attrs[s.key]; s.key.path == path && !ok {
				lacking = append(lacking, s.key)
			}
		}
	}
	if len(lacking) > 0 && !alive {
		return
	}
	for _, k := range lacking {
		tv.missing[k] = true
	}
	e.done = true
	e.cancel()
	tv.dirty.Store(true)
}

// finishFollows ends the Follow of each task that the last read found
// ended and that has all its attributes.
func (tv *traceView) finishFollows() {
	for path, e := range tv.follows {
		tv.finishFollow(path, e, false)
	}
}

// attrsOf reads one line of Follow: for each span of the trace in its export,
// the detail and the tool. The reads take any shape, as spansOf does.
func attrsOf(l followLine, trace string) map[spanKey]attrInfo {
	if len(l.Export) == 0 {
		return nil
	}
	var export struct {
		ResourceSpans []struct {
			Resource struct {
				Attributes []map[string]any `json:"attributes"`
			} `json:"resource"`
			ScopeSpans []struct {
				Spans []map[string]any `json:"spans"`
			} `json:"scopeSpans"`
		} `json:"resourceSpans"`
	}
	if json.Unmarshal(l.Export, &export) != nil {
		return nil
	}
	out := map[spanKey]attrInfo{}
	for _, rs := range export.ResourceSpans {
		speaker := "task"
		for _, a := range rs.Resource.Attributes {
			if a["key"] == "sealab.speaker" && anyValue(a["value"]) == "system" {
				speaker = "system"
			}
		}
		for _, ss := range rs.ScopeSpans {
			for _, sp := range ss.Spans {
				id, _ := sp["spanId"].(string)
				if tid, _ := sp["traceId"].(string); !strings.EqualFold(tid, trace) || id == "" {
					continue
				}
				info := attrInfo{detail: lineOf(l.Path, "", sp).detail}
				list, _ := sp["attributes"].([]any)
				for _, a := range list {
					if m, _ := a.(map[string]any); m["key"] == toolAttr {
						info.tool = anyValue(m["value"])
					}
				}
				out[spanKey{l.Path, speaker, strings.ToLower(id)}] = info
			}
		}
	}
	return out
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
