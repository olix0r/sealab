package top

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"tangled.org/olix0r.net/sealab/internal/find"
	"tangled.org/olix0r.net/sealab/internal/rex"
)

// smallRows is the height of a screen below which the upper part of a view
// is one line with no border, so that a small pane shows its spans, or in a
// view of a realm what the realm holds.
const smallRows = 24

// headText is the upper part of a view: its lines, and the parts of the one
// line that a small pane shows, the id first.
type headText struct {
	rows  [][2]string
	short []string
	// state is the count of the parts of short up to the state of a task.
	state int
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
	// holds is what the realm holds, or the detail of the task, when the read of
	// Show gave it.
	holds []holdSection
	// tethers are the tethers that the task started with, and lost says that
	// the host lost the task.
	tethers []holdTether
	lost    bool
	// gone says that the subject is removed, and done that the view reads
	// it no more.
	gone, done bool
}

// subject is what a view shows: a task, a realm or the root.
type subject interface {
	// word names the subject in the title and in the line of status.
	word() string
	// first is the upper part before the first read.
	first() headText
	// read reads the subject once.
	read(ctx context.Context, c *client) reading
}

// lined is a subject that the tree of its spans reads by the line of the
// lists that it is.
type lined interface {
	word() string
	// line returns the line of the tree that the subject is, in snap.
	line(snap *snapshot) (line, bool)
}

// subjectOf returns the subject of a view of Rex.
func subjectOf(v rex.View) subject {
	switch v.Kind {
	case rex.Realm:
		return &realmSubject{id: v.ID}
	case rex.Host:
		return rootSubject{}
	}
	return &taskSubject{id: v.ID}
}

// taskShow is a task as /sys/task answers Show.
type taskShow struct {
	ID      string   `json:"id"`
	Label   string   `json:"label"`
	Realm   string   `json:"realm"`
	Image   string   `json:"image"`
	Word    string   `json:"word"`
	Network string   `json:"network"`
	Devices []string `json:"devices"`
	// Args are the arguments of the start. The view reads no variable of it:
	// a value can be a token.
	Args []string `json:"args"`
	// Tethers are the tethers that the task started with.
	Tethers     []holdTether `json:"tethers"`
	State       string       `json:"state"`
	ExitCode    *int         `json:"exit_code"`
	Reason      string       `json:"reason"`
	StartedAt   time.Time    `json:"started_at"`
	EndedAt     time.Time    `json:"ended_at"`
	MemoryBytes *uint64      `json:"memory_bytes"`
	CPUUsec     *uint64      `json:"cpu_usec"`
	// OutputDropped counts the bytes of the output that the Runner dropped
	// past its limit.
	OutputDropped int64 `json:"output_dropped"`
	// Serve are the names that the task's start gave it to serve, and Local
	// says that they are local.
	Serve []string `json:"serve"`
	Local bool     `json:"local"`
}

func (s *taskShow) ended() bool {
	return s.State == "exited" || s.State == "failed" || s.State == "stopped"
}

// taskSubject is a task. It reads Show until the task has ended.
type taskSubject struct{ id string }

func (s *taskSubject) word() string { return rex.Task }

func (s *taskSubject) first() headText {
	return headText{rows: [][2]string{{"task", s.id}}, short: []string{s.id}}
}

func (s *taskSubject) read(ctx context.Context, c *client) reading {
	var r reading
	var t taskShow
	err := c.sys(ctx, find.Task, "Show", map[string]any{"task": s.id, "usage": true}, &t)
	switch {
	case isCode(err, "not_found"):
		r.gone, r.done = true, true
	case err != nil:
		r.err = err
	default:
		r.head, r.holds = t.head(s.id), t.holds()
		r.tethers, r.lost = t.Tethers, t.Reason == "lost"
		r.done = t.ended()
	}
	return r
}

// holds returns the sections of the part detail of a task, but those of the
// facts, which objView puts before its tethers.
func (t *taskShow) holds() []holdSection {
	sections := []holdSection{commandSection(t.Args)}
	if len(t.Tethers) > 0 {
		sections = append(sections, newHoldSection(holdTethers, tetherRows(t.Tethers)))
	}
	return sections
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
	if t.Network != "" {
		h.row("network", t.Network)
	}
	if len(t.Devices) > 0 {
		h.row("devices", strings.Join(t.Devices, ", "))
	}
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
	h.state = len(h.short)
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

// realmShow is a realm as /sys/realm answers Show.
type realmShow struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	MemoryMax    uint64  `json:"memory_max"`
	ProcessesMax uint64  `json:"processes_max"`
	CPUMax       uint64  `json:"cpu_max"`
	MemoryBytes  *uint64 `json:"memory_bytes"`
	CPUUsec      *uint64 `json:"cpu_usec"`
	// The members that the realm holds. Env keeps the names alone: the view
	// shows no value.
	Services []holdService              `json:"services"`
	Volumes  []holdVolume               `json:"volumes"`
	Images   []holdImage                `json:"images"`
	Networks []holdNetwork              `json:"networks"`
	Tethers  []holdTether               `json:"tethers"`
	Devices  []holdDevice               `json:"devices"`
	Env      map[string]json.RawMessage `json:"env"`
	Daemons  []holdDaemon               `json:"daemons"`
}

// realmSubject is a realm. It reads Show and the lists each time, as the
// realm lives long and tasks start below it, until the realm is removed.
type realmSubject struct {
	id string
	// below holds the names of the realms below it, as the last lists that
	// came give them.
	below []string
}

func (s *realmSubject) word() string { return rex.Realm }

func (s *realmSubject) first() headText {
	return headText{rows: [][2]string{{"realm", s.id}}, short: []string{s.id}}
}

func (s *realmSubject) read(ctx context.Context, c *client) reading {
	var r reading
	var rs realmShow
	err := c.sys(ctx, find.Realm, "Show", map[string]any{"realm": s.id, "usage": true}, &rs)
	switch {
	case isCode(err, "not_found"):
		r.gone, r.done = true, true
		return r
	case err != nil:
		r.err = err
	}
	r.snap, r.listErr = c.lists(ctx, time.Now())
	if err == nil {
		if r.snap != nil {
			s.below = r.snap.below(rs.Name)
		}
		r.head, r.holds = rs.head(s.below), rs.holds()
	}
	return r
}

// below returns the names of the realms below the realm name, each within it
// and in order: "work" for "team/work" below "team".
func (s *snapshot) below(name string) []string {
	var names []string
	for _, r := range s.realms {
		if rest, ok := strings.CutPrefix(r.Name, name+"/"); ok {
			names = append(names, rest)
		}
	}
	slices.Sort(names)
	return names
}

func (s *realmSubject) line(snap *snapshot) (line, bool) {
	for _, l := range snap.lines(nil) {
		if l.kind == realmLine && l.id == s.id {
			return l, true
		}
	}
	return line{}, false
}

// head is the upper part of the view of r. It names the realms below r when
// there are any.
func (r *realmShow) head(below []string) *headText {
	h := &headText{short: []string{r.ID, r.Name}}
	h.row("realm", r.Name)
	h.row("id", r.ID)
	if len(below) > 0 {
		h.row("below", strings.Join(below, ", "))
	}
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

// rootSubject is the root on the host: the realm of the path "/", with every
// realm and task below it. Show with no realm gives what it holds, and the
// lists give its memory and processor time, which that Show does not.
type rootSubject struct{}

func (rootSubject) word() string { return rex.Realm }

func (rootSubject) first() headText {
	return headText{rows: [][2]string{{"realm", "/"}}, short: []string{"/"}}
}

func (rootSubject) read(ctx context.Context, c *client) reading {
	var r reading
	var rs realmShow
	r.err = c.sys(ctx, find.Realm, "Show", map[string]any{}, &rs)
	if r.err == nil {
		r.holds = slices.DeleteFunc(rs.holds(), func(s holdSection) bool {
			// The root can hold no variable and no daemon.
			return s.word == holdVariables || s.word == holdDaemons
		})
	}
	r.snap, r.listErr = c.lists(ctx, time.Now())
	if r.listErr != nil {
		return r
	}
	h := &headText{short: []string{"/"}}
	h.row("realm", "/")
	// The realms directly below: with every depth the line would be cut.
	var below []string
	for _, x := range r.snap.realms {
		if !strings.Contains(x.Name, "/") {
			below = append(below, x.Name)
		}
	}
	if slices.Sort(below); len(below) > 0 {
		h.row("below", strings.Join(below, ", "))
	}
	l, _ := rootSubject{}.line(r.snap)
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
	return r
}

func (rootSubject) line(snap *snapshot) (line, bool) {
	lines := snap.lines(nil)
	return lines[len(lines)-1], true
}

// objView is the view of a subject: a few lines about it above the tree of
// its spans.
type objView struct {
	cancel context.CancelFunc
	ctx    context.Context
	c      *client
	app    *tview.Application
	// every is the time between two reads, as in view.
	every time.Duration
	sub   subject
	tv    *traceView
	head  *tview.TextView
	// hold shows what a realm holds, or the detail of a task, below head, and
	// is nil for another subject.
	hold *holdView
	// sides shows what a realm serves and who holds it, and is nil for another
	// subject.
	sides *sidesView
	root  *tview.Flex

	// The fields below are read and written on the application's goroutine
	// alone.
	// facts reads the facts of a task with tethers, and is nil for another
	// subject. tethers, lost and order are what its sections are written from,
	// and refused and refusedBad what a small pane says of them.
	facts      *facts
	tethers    []holdTether
	lost       bool
	order      map[string][]placeKey
	refused    string
	refusedBad bool
	text       headText
	holds      []holdSection
	err        string
	removed    bool
	// small says that the upper part is its one line, and sized that layout
	// has set it.
	small, sized bool
	// traces says that a small pane shows the traces of a realm, or the spans of
	// a task, in the place of the part hold.
	traces bool
}

// newObjView makes the view of sub, which reads c. It shows nothing until
// start.
func newObjView(ctx context.Context, app *tview.Application, c *client, nav *nav, sub subject, leave func()) *objView {
	ctx, cancel := context.WithCancel(ctx)
	tv := newTraceView(ctx, app, c, nav, rex.View{}, leave)
	newObjTree(tv, sub)
	o := &objView{ctx: ctx, cancel: cancel, c: c, app: app, every: pollEvery, sub: sub, tv: tv, text: sub.first()}
	o.head = tview.NewTextView().SetDynamicColors(false).SetRegions(false).SetWrap(false)
	o.head.SetTitle(strongTitle(" " + sub.word() + " "))
	o.root = tview.NewFlex().SetDirection(tview.FlexRow).AddItem(o.head, 1, 0, false)
	switch sub.word() {
	case rex.Task:
		o.hold = newHoldView(nil)
		o.hold.table.SetTitle(strongTitle(" detail "))
		o.head.SetDynamicColors(true)
		o.order = map[string][]placeKey{}
		o.hold.moved = o.fillHold
	case rex.Realm:
		// The view of a service of the root has no realm.
		var id string
		r, isRealm := sub.(*realmSubject)
		if isRealm {
			id = r.id
		}
		o.hold = newHoldView(func(name string) {
			nav.open(rex.View{Kind: rex.Service, ID: strings.TrimPrefix(name, "/"), Realm: id}, tv)
		})
		o.hold.hides = true
		if isRealm {
			o.sides = newSidesView(ctx, c, func(f func()) { queueOf(ctx, app.QueueUpdateDraw, f) }, id)
			o.sides.changed = func() { o.fillHold(); o.fillHead() }
			o.hold.toggle = o.sides.toggle
		}
	}
	if o.hold != nil {
		o.hold.table.SetFocusFunc(func() { o.showPart(o.inHold()) })
		// The table calls this while HasFocus still says true.
		o.hold.table.SetBlurFunc(func() { o.showPart(o.small && !o.traces) })
		o.root.AddItem(o.hold.table, 0, 0, false)
	}
	o.root.AddItem(tv.tree, 0, 1, true).AddItem(tv.status, 1, 0, false)
	o.layout(0, smallRows)
	return o
}

// frame is the view as a view of the screen.
func (o *objView) frame() *frame {
	return &frame{root: o.root, focus: func() tview.Primitive { return o.tv.tree }, key: o.key, hush: func() { o.tv.say("") }, layout: o.layout, start: o.start, stop: o.cancel}
}

// start starts the reads.
func (o *objView) start() {
	go o.poll()
	if o.sides != nil {
		go o.sides.run(holdersEvery)
	}
	o.tv.traceData.start()
}

// poll reads the subject each o.every, until the read says that it is done,
// or ctx ends.
func (o *objView) poll() {
	for {
		r := o.sub.read(o.ctx, o.c)
		if o.ctx.Err() != nil {
			return
		}
		queueOf(o.ctx, o.app.QueueUpdateDraw, func() { o.update(r) })
		if r.done {
			return
		}
		select {
		case <-o.ctx.Done():
			return
		case <-time.After(o.every):
		}
	}
}

// update shows a reading. A read that failed keeps what the view showed, and
// says the error.
func (o *objView) update(r reading) {
	err := r.err
	if err == nil {
		err = r.listErr
	}
	o.tv.showErr = ""
	if r.err != nil && !r.gone {
		o.tv.showErr = r.err.Error()
	}
	switch {
	case r.gone:
		o.removed = true
		o.tv.lack = "removed"
		if o.tv.rs != nil {
			// The view of a removed realm reads the lists no more.
			clear(o.tv.running)
			o.tv.rebuild()
		}
		if o.sides != nil {
			o.sides.stop()
		}
	case err != nil:
		o.err = err.Error()
	default:
		o.err = ""
	}
	if r.head != nil {
		o.text = *r.head
	}
	if r.holds != nil && o.hold != nil {
		o.holds, o.tethers, o.lost = r.holds, r.tethers, r.lost
		if len(r.tethers) > 0 && o.facts == nil {
			o.startFacts()
		}
		o.fillHold()
	}
	switch {
	case r.snap != nil && o.tv.rs != nil:
		o.tv.listed(r.snap)
	case r.listErr != nil && o.tv.rs != nil && !o.tv.rs.following:
		o.tv.listErr = "the lists: " + r.listErr.Error()
	}
	o.tv.fillStatus()
	o.fillHead()
}

// fillHold writes what the realm holds, with what it serves after what it
// reaches.
func (o *objView) fillHold() {
	if o.holds == nil {
		return
	}
	sections := o.holds
	if o.sides != nil {
		sections = slices.Insert(slices.Clone(sections), 1, o.sides.serves())
	}
	if o.facts != nil {
		f := o.facts.sections(o.tethers, o.order, o.hold.in, o.lost)
		sections = slices.Insert(slices.Clone(sections), 1, f.refused, f.opened)
		o.refused, o.refusedBad = f.note, f.bad
		o.tv.factsErr = ""
		if f.err != "" {
			o.tv.factsErr = "the facts of the tethers: " + f.err
		}
	}
	// Until a person moves in the detail of a task, the refusals show, or else
	// the tethers.
	if o.sub.word() == rex.Task && !o.hold.touched {
		o.hold.open = -1
		for _, word := range []string{holdTethers, holdRefused} {
			i := slices.IndexFunc(sections, func(s holdSection) bool { return s.word == word })
			if i >= 0 && (word == holdTethers || sections[i].bad) {
				o.hold.open = i
			}
		}
	}
	o.hold.set(sections)
}

// startFacts starts the reads of the facts of the task.
func (o *objView) startFacts() {
	o.facts = newFacts()
	id := o.sub.(*taskSubject).id
	go o.facts.read(o.ctx, o.c, id)
	go func() {
		for {
			select {
			case <-o.ctx.Done():
				return
			case <-o.facts.changed:
			}
			// What arrives within drawEvery is one change of the screen.
			select {
			case <-o.ctx.Done():
				return
			case <-time.After(drawEvery):
			}
			queueOf(o.ctx, o.app.QueueUpdateDraw, func() {
				o.fillHold()
				o.fillHead()
				o.tv.fillStatus()
			})
		}
	}()
}

// fillHead writes the upper part: the lines of the subject, and then what
// went wrong. A small pane has one line, with what went wrong after the id.
func (o *objView) fillHead() {
	var note [2]string
	var short string
	switch {
	case o.removed:
		note = [2]string{"removed", "the " + o.sub.word() + " is removed; the view keeps what it showed and reads it no more"}
		short = "removed"
	case o.err != "":
		note = [2]string{"failed", "the last read failed: " + o.err}
		short = "read failed: " + o.err
	}
	held := ""
	if o.sides != nil {
		held = o.sides.note()
	}
	if o.small {
		parts := o.text.short[:1:1]
		if short != "" {
			parts = append(parts, short)
		}
		if held != "" {
			parts = append(parts, "held by: "+held)
		}
		rest := o.text.short[1:]
		if o.refused == "" {
			o.head.SetText(cell(strings.Join(append(parts, rest...), "  "), 1024))
			return
		}
		// The refusals follow the state.
		at := max(o.text.state-1, 0)
		note := cell(o.refused, maxWhere)
		if o.refusedBad {
			note = paint(note)
		}
		text := cell(strings.Join(append(parts, rest[:at]...), "  "), 1024) + "  " + note
		if after := rest[at:]; len(after) > 0 {
			text += "  " + cell(strings.Join(after, "  "), 1024)
		}
		o.head.SetText(text)
		return
	}
	var b strings.Builder
	line := func(name, value string) { fmt.Fprintf(&b, "%-8s%s\n", name, cell(value, 200)) }
	for _, r := range o.text.rows {
		line(r[0], r[1])
	}
	if held != "" {
		line("held by", held)
	}
	if note[0] != "" {
		line(note[0], note[1])
	}
	o.head.SetText(b.String())
}

// layout sizes the upper part for a screen of width by height: its lines and
// its border, or in a screen below smallRows one line with no border.
func (o *objView) layout(width, height int) {
	if small := height < smallRows; small != o.small || !o.sized {
		// A small pane of a task opens on its spans.
		o.small, o.sized, o.traces = small, true, small && o.sub.word() == rex.Task
		o.head.SetBorder(!small)
		o.fillHead()
		if o.hold != nil {
			o.showPart(o.inHold())
		}
	}
	rows := 1
	if !o.small {
		rows = strings.Count(o.head.GetText(false), "\n") + 2
	}
	o.root.ResizeItem(o.head, rows, 0)
	if o.hold != nil {
		o.hold.size(width, height)
		switch {
		case !o.small:
			// A part that is taller than the pane scrolls: the flex would draw
			// its last lines below the screen. The spans of a task keep their
			// border and three lines, as a part can open by itself.
			keep := 1
			if o.sub.word() == rex.Task {
				keep += 5
			}
			o.root.ResizeItem(o.hold.table, max(min(o.hold.height(), height-rows-keep), 0), 0)
			o.root.ResizeItem(o.tv.tree, 0, 1)
		case o.traces:
			o.root.ResizeItem(o.hold.table, 0, 0)
			o.root.ResizeItem(o.tv.tree, 0, 1)
		default:
			o.root.ResizeItem(o.hold.table, 0, 1)
			o.root.ResizeItem(o.tv.tree, 0, 0)
		}
	}
}

// inHold says that the keys act on the part that shows what the realm holds:
// in a small pane the part that shows, and else the one that has the focus.
// It asks the table and not the application, whose lock a draw holds.
func (o *objView) inHold() bool {
	if o.small {
		return !o.traces
	}
	return o.hold.table.HasFocus()
}

// showPart shows the keys of the part that the keys act on, and with in, which
// says that this is what the realm holds, the selection there.
func (o *objView) showPart(in bool) {
	o.hold.focus(in)
	task := o.sub.word() == rex.Task
	o.tv.holdKeys, o.tv.inner = nil, o.small && o.traces && !task
	switch {
	case in && task:
		o.tv.holdKeys = detailKeys(o.tv.leave != nil)
	case in:
		o.tv.holdKeys = holdKeys(o.tv.leave != nil, o.small)
	}
	o.tv.fillStatus()
}

// key takes the keys of the part that they act on, and passes the others to
// the tree's keys. Tab moves between the part that shows what a realm holds
// and the tree. A small pane shows one of the two: smallKey has its keys.
func (o *objView) key(ev *tcell.EventKey) *tcell.EventKey {
	switch {
	case o.hold == nil:
		return o.tv.key(ev)
	case ev.Key() == tcell.KeyCtrlC:
		// The application ends at a Ctrl-C that the view passes on.
		return ev
	case o.small:
		return o.smallKey(ev)
	case ev.Key() == tcell.KeyTab && o.inHold():
		o.app.SetFocus(o.tv.tree)
		return nil
	case ev.Key() == tcell.KeyTab:
		o.app.SetFocus(o.hold.table)
		return nil
	case o.inHold():
		if !o.hold.key(ev) {
			// The keys of the tree act on the tree's selection: no other key
			// moves the lines of the part that has the focus.
			o.tv.key(ev)
		}
		return nil
	}
	return o.tv.key(ev)
}

// smallKey is key for a small pane. t and Tab show the traces in the place of
// what the realm holds, and Esc and Tab give that back. A key that acts on a
// trace does nothing while the traces do not show. Tab alone moves between the
// spans and the detail of a task, and each other key acts as in a large pane.
func (o *objView) smallKey(ev *tcell.EventKey) *tcell.EventKey {
	esc, tab := ev.Key() == tcell.KeyEscape, ev.Key() == tcell.KeyTab
	task := o.sub.word() == rex.Task
	switch {
	case task && tab:
		o.traces = !o.traces
	case task:
		o.focusPart()
		if o.inHold() && o.hold.key(ev) {
			return nil
		}
		return o.tv.key(ev)
	case o.traces && (esc || tab):
		o.traces = false
	case !o.traces && (tab || letterOf(ev) == 't'):
		o.traces = true
	case o.traces:
		// layout runs inside the draw, which holds the application's lock, so
		// a key gives the focus to the part that shows.
		o.focusPart()
		return o.tv.key(ev)
	default:
		o.focusPart()
		if !o.hold.key(ev) && (letterOf(ev) == 'q' || esc && o.tv.leave != nil) {
			o.tv.key(ev)
		}
		return nil
	}
	o.focusPart()
	o.showPart(o.inHold())
	return nil
}

// focusPart gives the focus to the part that a small pane shows.
func (o *objView) focusPart() {
	var part tview.Primitive = o.tv.tree
	if o.inHold() {
		part = o.hold.table
	}
	if o.app.GetFocus() != part {
		o.app.SetFocus(part)
	}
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
