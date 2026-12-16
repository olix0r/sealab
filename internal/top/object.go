package top

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"sealab/internal/rex"
)

// smallRows is the height of a screen below which the upper part of a view
// is one line with no border, so that a small pane shows its stream.
const smallRows = 24

// headText is the upper part of a view: its lines, and the parts of the one
// line that a small pane shows, the id first.
type headText struct {
	rows  [][2]string
	short []string
}

// row adds a line to the upper part.
func (h *headText) row(name, value string) { h.rows = append(h.rows, [2]string{name, value}) }

// usageText writes the memory and the processor time of a view, or "" when
// it has neither. The parts of the one line are the same text.
func usageText(mem, usec *uint64) (full string, short []string) {
	var use []string
	if mem != nil {
		use = append(use, "memory "+bytesOf(*mem))
		short = append(short, bytesOf(*mem))
	}
	if usec != nil {
		use = append(use, "processor time "+clock(*usec))
		short = append(short, clock(*usec))
	}
	return dash(strings.Join(use, ", ")), short
}

// reading is what one read of a subject gave.
type reading struct {
	// head is the upper part, or nil when the read of it failed.
	head *headText
	// snap is the lists, when this read took them.
	snap *snapshot
	// err is why a read failed, and listErr why the lists failed.
	err, listErr error
	// gone says that the subject is removed, and done that the view reads
	// it no more.
	gone, done bool
}

// subject is what a view shows: a task, a realm or the host.
type subject interface {
	// word names the subject in the title and in the line of status.
	word() string
	// first is the upper part before the first read.
	first() headText
	// read reads the subject once.
	read(ctx context.Context, c *client) reading
	// line returns the line of the tree that the subject is, in snap.
	line(snap *snapshot) (line, bool)
}

// subjectOf returns the subject of a view of Rex.
func subjectOf(v rex.View) subject {
	switch v.Kind {
	case rex.Realm:
		return &realmSubject{id: v.ID}
	case rex.Host:
		return hostSubject{}
	}
	return &taskSubject{id: v.ID}
}

// taskShow is a task as sealab.task answers Show.
type taskShow struct {
	ID          string    `json:"id"`
	Label       string    `json:"label"`
	Realm       string    `json:"realm"`
	Image       string    `json:"image"`
	Word        string    `json:"word"`
	State       string    `json:"state"`
	ExitCode    *int      `json:"exit_code"`
	Reason      string    `json:"reason"`
	StartedAt   time.Time `json:"started_at"`
	EndedAt     time.Time `json:"ended_at"`
	MemoryBytes *uint64   `json:"memory_bytes"`
	CPUUsec     *uint64   `json:"cpu_usec"`
}

func (s *taskShow) ended() bool {
	return s.State == "exited" || s.State == "failed" || s.State == "stopped"
}

// taskSubject is a task. It reads the lists once, to find the path of the
// task, and Show until the task has ended.
type taskSubject struct {
	id     string
	listed bool
}

func (s *taskSubject) word() string { return rex.Task }

func (s *taskSubject) first() headText {
	return headText{rows: [][2]string{{"task", s.id}}, short: []string{s.id}}
}

func (s *taskSubject) read(ctx context.Context, c *client) reading {
	var r reading
	var t taskShow
	err := c.call(ctx, "POST", "/sealab.task/Show", map[string]any{"task": s.id, "usage": true}, &t)
	switch {
	case isCode(err, "not_found"):
		r.gone, r.done = true, true
	case err != nil:
		r.err = err
	default:
		r.head = t.head(s.id)
		r.done = t.ended()
	}
	if !s.listed {
		if r.snap, r.listErr = c.lists(ctx, time.Now()); r.listErr == nil {
			s.listed = true
		}
	}
	r.done = r.done && (s.listed || r.gone)
	return r
}

func (s *taskSubject) line(snap *snapshot) (line, bool) {
	for _, l := range snap.lines(nil) {
		if l.kind == taskLine && l.name == s.id {
			return l, true
		}
	}
	return line{}, false
}

func (t *taskShow) head(id string) *headText {
	h := &headText{short: []string{id}}
	h.row("task", id)
	if t.Label != "" {
		h.row("label", t.Label)
		h.short = append(h.short, t.Label)
	}
	if t.Realm != "" {
		h.row("realm", t.Realm)
	}
	image := t.Image
	if t.Word != "" {
		image = t.Word + "=" + t.Image
	}
	h.row("image", image)
	state := dash(t.State)
	short := state
	if t.ended() {
		if t.ExitCode != nil {
			state += fmt.Sprintf(", status %d", *t.ExitCode)
			short = state
		}
		reason := t.Reason
		if reason == "self" {
			reason = "by itself"
		}
		state += ", reason " + dash(reason)
	}
	h.row("state", state)
	h.short = append(h.short, short)
	when := "started " + t.StartedAt.Local().Format("2006-01-02 15:04:05")
	if t.StartedAt.IsZero() {
		when = "-"
	} else if t.ended() && !t.EndedAt.IsZero() {
		when += ", ended " + t.EndedAt.Local().Format("15:04:05")
	}
	h.row("time", when)
	h.short = append(h.short, when)
	use, parts := usageText(t.MemoryBytes, t.CPUUsec)
	h.row("usage", use)
	h.short = append(h.short, parts...)
	return h
}

// realmShow is a realm as sealab.realm answers Show.
type realmShow struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	MemoryMax    uint64  `json:"memory_max"`
	ProcessesMax uint64  `json:"processes_max"`
	CPUMax       uint64  `json:"cpu_max"`
	MemoryBytes  *uint64 `json:"memory_bytes"`
	CPUUsec      *uint64 `json:"cpu_usec"`
}

// realmSubject is a realm. It reads Show and the lists each time, as the
// realm lives long and tasks start below it, until the realm is removed.
type realmSubject struct{ id string }

func (s *realmSubject) word() string { return rex.Realm }

func (s *realmSubject) first() headText {
	return headText{rows: [][2]string{{"realm", s.id}}, short: []string{s.id}}
}

func (s *realmSubject) read(ctx context.Context, c *client) reading {
	var r reading
	var rs realmShow
	err := c.call(ctx, "POST", "/sealab.realm/Show", map[string]any{"realm": s.id, "usage": true}, &rs)
	switch {
	case isCode(err, "not_found"):
		r.gone, r.done = true, true
		return r
	case err != nil:
		r.err = err
	default:
		r.head = rs.head()
	}
	r.snap, r.listErr = c.lists(ctx, time.Now())
	return r
}

func (s *realmSubject) line(snap *snapshot) (line, bool) {
	for _, l := range snap.lines(nil) {
		if l.kind == realmLine && l.id == s.id {
			return l, true
		}
	}
	return line{}, false
}

func (r *realmShow) head() *headText {
	h := &headText{short: []string{r.ID, r.Name}}
	h.row("realm", r.Name)
	h.row("id", r.ID)
	limit := func(n uint64, text func(uint64) string) string {
		if n == 0 {
			return "-"
		}
		return text(n)
	}
	h.row("limits", fmt.Sprintf("memory %s, processes %s, cpus %s",
		limit(r.MemoryMax, bytesOf),
		limit(r.ProcessesMax, func(n uint64) string { return strconv.FormatUint(n, 10) }),
		limit(r.CPUMax, func(n uint64) string { return strconv.FormatFloat(float64(n)/1000, 'f', -1, 64) })))
	use, parts := usageText(r.MemoryBytes, r.CPUUsec)
	h.row("usage", use)
	h.short = append(h.short, parts...)
	return h
}

// hostSubject is the host: every realm and task, the path "/".
type hostSubject struct{}

func (hostSubject) word() string { return rex.Host }

func (hostSubject) first() headText {
	return headText{rows: [][2]string{{"host", "every realm and task"}}, short: []string{"host"}}
}

func (hostSubject) read(ctx context.Context, c *client) reading {
	var r reading
	r.snap, r.listErr = c.lists(ctx, time.Now())
	if r.listErr == nil {
		l, _ := hostSubject{}.line(r.snap)
		h := &headText{short: []string{"host"}}
		h.row("host", "every realm and task")
		var mem, usec *uint64
		if l.use.hasMem {
			mem = &l.use.mem
		}
		if l.use.hasUsec {
			usec = &l.use.usec
		}
		use, parts := usageText(mem, usec)
		h.row("usage", use)
		h.short = append(h.short, parts...)
		r.head = h
	}
	return r
}

func (hostSubject) line(snap *snapshot) (line, bool) {
	lines := snap.lines(nil)
	return lines[len(lines)-1], true
}

// objView is the view of a subject: a few lines about it above the stream of
// its spans.
type objView struct {
	*streamPane
	cancel context.CancelFunc
	// every is the time between two reads, as in view.
	every time.Duration
	sub   subject
	head  *tview.TextView
	root  *tview.Flex
	// leave is what Esc does at the stream, or nil when Esc does nothing
	// there.
	leave func()
	// nav opens the trace of a span.
	nav *nav
	// status is the line of status, and note what o did not do, or empty.
	status *tview.TextView
	note   string

	// The fields below are read and written on the application's goroutine
	// alone.
	text    headText
	err     string
	removed bool
	// small says that the upper part is its one line, and sized that layout
	// has set it.
	small, sized bool
	// started says that the stream has a path, and reader is the read
	// service that the stream follows.
	started bool
	reader  string
}

// newObjView makes the view of sub, which reads c. It shows nothing until
// start.
func newObjView(ctx context.Context, app *tview.Application, c *client, nav *nav, sub subject, leave func()) *objView {
	ctx, cancel := context.WithCancel(ctx)
	tv := &objView{streamPane: newStreamPane(ctx, app, c), cancel: cancel, every: pollEvery, sub: sub, leave: leave, nav: nav, text: sub.first()}
	tv.head = tview.NewTextView().SetDynamicColors(false).SetRegions(false).SetWrap(false)
	tv.head.SetTitle(" " + sub.word() + " ")
	tv.status = tview.NewTextView().SetDynamicColors(false).SetRegions(false).SetWrap(false)
	tv.fillStatus()
	tv.root = tview.NewFlex().SetDirection(tview.FlexRow).AddItem(tv.head, 1, 0, false).AddItem(tv.right, 0, 1, true).AddItem(tv.status, 1, 0, false)
	tv.layout(smallRows)
	return tv
}

// fillStatus writes the line of status: what o did not do first, and the
// socket last.
func (tv *objView) fillStatus() {
	esc := "Esc closes the detail of a span"
	if tv.leave != nil {
		esc = "Esc closes the detail of a span, and else goes back to the view before"
	}
	verb := "sealab view task"
	if tv.sub.word() != rex.Task {
		verb = "sealab view realm"
	}
	keys := verb + "  q quits, Enter or a double click shows a span, o opens its trace, " + esc
	if tv.note != "" {
		keys = verb + "  " + tv.note + "  ·  q quits, o opens its trace, " + esc
	}
	tv.status.SetText(cell(keys+"  ·  "+tv.c.socket, 1024))
}

// say shows text in the line of status, or clears it when text is empty.
func (tv *objView) say(text string) {
	tv.note = text
	tv.fillStatus()
}

// frame is the view as a view of the screen.
func (tv *objView) frame() *frame {
	return &frame{root: tv.root, focus: func() tview.Primitive { return tv.stream }, key: tv.key, layout: tv.layout, start: tv.start, stop: tv.stop}
}

// openTrace opens the trace of the span that the detail shows, or else of
// the selected line of the stream.
func (tv *objView) openTrace() {
	var l spanLine
	if page, _ := tv.right.GetFrontPage(); page == "detail" {
		i, ok := tv.indexOf(tv.shown)
		if !ok {
			tv.say("the span has left the stream: o opens the trace of a span in the stream")
			return
		}
		l = tv.lines[i]
	} else {
		row, _ := tv.stream.GetSelection()
		i := row - 1 - tv.dropped
		if row < 1 || i < 0 || i >= len(tv.lines) {
			return
		}
		l = tv.lines[i]
	}
	target, why := l.traceView()
	if why != "" {
		tv.say(why)
		return
	}
	tv.nav.open(target, tv.say)
}

// traceView returns the view that opens the trace of the span of the line,
// or why the line opens none. The ids are a sender's text: only ids of the
// form that "sealab view trace" takes go on.
func (l spanLine) traceView() (rex.View, string) {
	switch {
	case l.detail == "":
		return rex.View{}, "this line is no span: o opens the trace of a span"
	case !rex.IsTraceID(l.traceID) || !rex.IsSpanID(l.spanID):
		return rex.View{}, "this span has no trace id of 32 and span id of 16 hexadecimal digits: o opens no trace"
	}
	return rex.View{Kind: rex.Trace, ID: strings.ToLower(l.traceID), Span: strings.ToLower(l.spanID)}, ""
}

// start starts the reads and the stream.
func (tv *objView) start() {
	go tv.flush(tv.ctx)
	go tv.poll()
}

// stop ends what start started.
func (tv *objView) stop() { tv.cancel() }

// poll reads the subject each tv.every, until the read says that it is
// done, or ctx ends.
func (tv *objView) poll() {
	for {
		r := tv.sub.read(tv.ctx, tv.c)
		if tv.ctx.Err() != nil {
			return
		}
		tv.queue(func() { tv.update(r) })
		if r.done {
			return
		}
		select {
		case <-tv.ctx.Done():
			return
		case <-time.After(tv.every):
		}
	}
}

// update shows a reading. A read that failed keeps what the view showed, and
// says the error.
func (tv *objView) update(r reading) {
	err := r.err
	if err == nil {
		err = r.listErr
	}
	switch {
	case r.gone:
		tv.removed = true
	case err != nil:
		tv.err = err.Error()
	default:
		tv.err = ""
	}
	if r.head != nil {
		tv.text = *r.head
	}
	switch {
	case r.snap != nil:
		tv.listed(r.snap)
	case r.listErr != nil && !tv.started:
		tv.setState("no stream: the view cannot read the lists: " + r.listErr.Error())
	}
	tv.fillHead()
}

// listed takes the lists: it starts the stream of the subject's path, and
// starts it again for a new read service. A task that started since keeps
// its place in the stream, and gets its label.
func (tv *objView) listed(snap *snapshot) {
	tv.setLabels(snap)
	l, ok := tv.sub.line(snap)
	if !ok {
		l.noPath = "the lists do not hold this " + tv.sub.word()
	}
	if !tv.started || snap.reader != tv.reader || l.path != tv.following {
		tv.started, tv.reader = true, snap.reader
		tv.follow(l.path, l.noPath, " stream of "+cell(l.title(), maxTitle)+" ", snap)
	}
}

// fillHead writes the upper part: the lines of the subject, and then what
// went wrong. A small pane has one line, with what went wrong after the id.
func (tv *objView) fillHead() {
	var note [2]string
	var short string
	switch {
	case tv.removed:
		note = [2]string{"removed", "the " + tv.sub.word() + " is removed; the view keeps what it showed and reads it no more"}
		short = "removed"
	case tv.err != "":
		note = [2]string{"failed", "the last read failed: " + tv.err}
		short = "read failed: " + tv.err
	}
	if tv.small {
		parts := tv.text.short[:1:1]
		if short != "" {
			parts = append(parts, short)
		}
		parts = append(parts, tv.text.short[1:]...)
		tv.head.SetText(cell(strings.Join(parts, "  "), 1024))
		return
	}
	var b strings.Builder
	line := func(name, value string) { fmt.Fprintf(&b, "%-8s%s\n", name, cell(value, 200)) }
	for _, r := range tv.text.rows {
		line(r[0], r[1])
	}
	if note[0] != "" {
		line(note[0], note[1])
	}
	tv.head.SetText(b.String())
}

// layout sizes the upper part for a screen of height rows: its lines and
// its border, or in a screen below smallRows one line with no border.
func (tv *objView) layout(height int) {
	if small := height < smallRows; small != tv.small || !tv.sized {
		tv.small, tv.sized = small, true
		tv.head.SetBorder(!small)
		tv.fillHead()
	}
	rows := 1
	if !tv.small {
		rows = strings.Count(tv.head.GetText(false), "\n") + 2
	}
	tv.root.ResizeItem(tv.head, rows, 0)
}

// key acts on the keys that hold for the whole screen, and passes the
// others to the pane that has the focus.
func (tv *objView) key(ev *tcell.EventKey) *tcell.EventKey {
	switch {
	case ev.Key() == tcell.KeyRune && ev.Rune() == 'q':
		tv.app.Stop()
	case ev.Key() == tcell.KeyRune && ev.Rune() == 'o':
		tv.openTrace()
	case ev.Key() == tcell.KeyEscape:
		if !tv.closeDetail() && tv.leave != nil {
			tv.leave()
		}
	case tv.detailKey(ev):
	default:
		return ev
	}
	return nil
}

// RunView shows the view of v on screen until the user ends it, with q or
// Ctrl-C, or ctx ends. The caller starts screen with its Init, as for Run.
// The view opens other views in place of itself.
func RunView(ctx context.Context, socket string, screen tcell.Screen, v rex.View, opts ...Option) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var cfg config
	for _, o := range opts {
		o(&cfg)
	}
	app := tview.NewApplication()
	n := newNav(ctx, app, newClient(socket), cfg.rex)
	f := n.build(v, nil)
	n.start(f)
	return runApp(ctx, app, screen, f.start)
}
