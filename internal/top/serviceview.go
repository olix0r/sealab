package top

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"tangled.org/olix0r.net/sealab/internal/find"
	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
)

// serviceFacts is what the lists and Show of the realm say of a name.
type serviceFacts struct {
	protocol string
	// source is where the name leads, and to the name of the host that it leads
	// to. Both are empty on the host.
	source, to string
	// held says that the realm, or the host, holds the name.
	held bool
	// realm is the whole name of the realm, and path the path of its calls: the
	// path of the realm, or "/" for the host.
	realm, path string
	// daemon is the id of the task that serves the name, or of the task
	// of the daemon that serves it, and daemonWhy says why there is none.
	daemon, daemonWhy string
}

// factsOf reads what the lists in snap and Show of the realm say of name. A
// realm that is removed is gone. With no realm the facts are those of the host,
// and Show is asked only for a name that its list lacks.
func (c *client) factsOf(ctx context.Context, snap *snapshot, realm, name string) (f serviceFacts, gone bool, err error) {
	if realm == "" {
		f.path, f.daemonWhy = "/", "d opens the task that serves a name that a realm holds"
		for _, s := range snap.services {
			if find.URL(s.name) == find.URL(name) {
				f.held, f.protocol = true, s.protocol
			}
		}
		if f.held {
			return f, false, nil
		}
		// The list has no entry for a broken bind, and Show has.
		var own realmShow
		if err := c.sys(ctx, find.Realm, "Show", map[string]any{}, &own); err != nil {
			return f, false, err
		}
		for _, s := range own.Services {
			if find.URL(s.Name) == find.URL(name) {
				f.held, f.protocol = true, s.Protocol
			}
		}
		return f, false, nil
	}
	var rs realmShow
	switch err := c.sys(ctx, find.Realm, "Show", map[string]any{"realm": realm}, &rs); {
	case isCode(err, "not_found"):
		return f, true, nil
	case err != nil:
		return f, false, err
	}
	line, ok := (&realmSubject{id: realm}).line(snap)
	if !ok {
		return f, true, nil
	}
	f.path, f.realm = line.path, rs.Name
	for _, s := range rs.Services {
		if find.URL(s.Name) == find.URL(name) {
			f.held, f.protocol, f.to, f.source = true, s.Protocol, s.To, cmp.Or(s.Source, s.To)
		}
	}
	f.daemonWhy = "no daemon and no task of this realm serves " + name
	// A task that serves the name is its server.
	if id, ok := strings.CutPrefix(f.source, "task "); ok {
		f.daemon, f.daemonWhy = id, ""
		return f, false, nil
	}
	// A daemon serves the name in the realm itself, or the source is a path: from
	// this realm, with "./" first, or with a leading "/" from the root, which at
	// a task's socket is the task's realm, with the empty name.
	dealm, served := rs.Name, strings.TrimPrefix(name, "/")
	if source := strings.TrimPrefix(f.source, "./"); strings.Contains(source, "/") {
		i := strings.LastIndex(source, "/")
		dealm, served = source[:i], source[i+1:]
		if strings.HasPrefix(source, "/") {
			dealm = strings.TrimPrefix(dealm, "/")
		} else {
			dealm = rs.Name + "/" + dealm
		}
	} else if source != f.source {
		// "./NAME" is a name that the realm serves.
		served = source
	}
	found := func(realm string, is func(daemon) bool) bool {
		for _, t := range snap.tasks {
			if t.daemon && t.of.Realm == realm && is(t.of) {
				if t.of.Task != "" {
					f.daemon, f.daemonWhy = t.of.Task, ""
				} else {
					f.daemonWhy = "the daemon " + t.of.Name + " has no running task"
				}
				return true
			}
		}
		return false
	}
	// named reports whether the daemon d serves name for this service: only a
	// source leads to a local name.
	named := func(d daemon, name string) bool {
		return slices.Contains(d.Serve, name) && (!d.Local || f.source != "")
	}
	// serves looks for the daemon that serves the name in the realm. A realm
	// with no such daemon may have a task that serves it: Show of that realm
	// says so.
	serves := func(in, name string) {
		if found(in, func(d daemon) bool { return named(d, strings.TrimPrefix(name, "/")) }) {
			return
		}
		var below realmShow
		if err := c.sys(ctx, find.Realm, "Show", map[string]any{"realm": in}, &below); err != nil {
			return
		}
		i := slices.IndexFunc(below.Services, func(s holdService) bool { return find.URL(s.Name) == find.URL(name) })
		if i < 0 || below.Services[i].To != "" {
			return
		}
		if id, ok := strings.CutPrefix(below.Services[i].Source, "task "); ok {
			f.daemon, f.daemonWhy = id, ""
		}
	}
	if dealm == rs.Name {
		found(dealm, func(d daemon) bool { return named(d, served) })
	} else {
		serves(dealm, served)
	}
	return f, false, nil
}

// serviceRead is what one read of a service gave.
type serviceRead struct {
	snap  *snapshot
	facts serviceFacts
	// read is what GET of the name says, and at its path. haveRead says that a
	// read gave an answer.
	read     described
	at       string
	haveRead bool
	// gone says that the realm is removed.
	gone bool
	err  error
	// served are the calls that Calls gave, and haveServed says that it gave
	// an answer.
	served     []intoCall
	haveServed bool
}

// serviceView is the view of a service: its facts above, and below them one
// line for each call into its name from the path and below, the newest last.
type serviceView struct {
	*traceData
	nav   *nav
	name  string
	realm string
	leave func()

	head  *tview.TextView
	table *fitTable
	// hold shows the set of the name and who holds its server, and sides reads
	// them. inHold says that hold has the focus.
	hold   *holdView
	sides  *sidesView
	inHold bool
	status *statusBar
	root   *tview.Flex

	// served holds the keys of the calls of the last answer of Calls, which is
	// read on the application's goroutine alone: an answer gives each call
	// that it gave before, and only the new ones join the view.
	served map[intoKey]bool

	// pend holds the calls that Follow gave since the last tick.
	pendMu sync.Mutex
	pend   []intoCall

	// The fields below are read and written on the application's goroutine
	// alone. described is what GET of the name says, at the path at.
	facts        serviceFacts
	described    described
	at           string
	read         bool
	removed      bool
	callers      map[string]caller
	following    bool
	calls        []intoCall
	dropped      int
	err          string
	note         string
	noteFailed   bool
	small, sized bool
	// picked is the call of the selected line, when hasPick says that there
	// is one, and filling says that fill writes the table.
	picked  intoKey
	hasPick bool
	filling bool
}

// newServiceView makes the view of the service that target names. It shows
// nothing until start.
func newServiceView(ctx context.Context, app *tview.Application, c *client, n *nav, target rex.View, leave func()) *serviceView {
	sv := &serviceView{traceData: newTraceData(ctx, app, c, ""), nav: n, name: target.ID, realm: target.Realm, leave: leave}
	sv.noPoll = true
	sv.update, sv.redraw, sv.showStatus, sv.more = func(traceRead) {}, func() {}, sv.fillStatus, func() bool { return false }
	sv.onTick = sv.tick
	sv.head = tview.NewTextView().SetDynamicColors(false).SetRegions(false).SetWrap(false)
	sv.head.SetTitle(strongTitle(" service "))
	sv.table = &fitTable{Table: tview.NewTable().SetSelectedStyle(selectedStyle).SetSelectable(true, false).SetFixed(1, 0)}
	sv.table.SetBorder(true).SetTitle(strongTitle(" calls "))
	sv.table.SetSelectedFunc(func(row, _ int) { sv.openTrace(row - 1) })
	sv.table.SetSelectionChangedFunc(func(row, _ int) {
		if !sv.filling && row >= 1 && row <= len(sv.calls) {
			sv.picked, sv.hasPick = sv.calls[row-1].key(), true
		}
	})
	sv.sides = newSidesView(sv.ctx, c, sv.queue, "")
	sv.sides.home = sv.realm
	// The read of the name by its host name is pollService's.
	sv.sides.reads, sv.sides.wants = sv.readsBy, sv.wants
	sv.sides.changed = func() { sv.fillHold(); sv.fillHead(); sv.fillStatus() }
	sv.hold = newHoldView(nil)
	sv.hold.table.SetTitle(strongTitle(" holders "))
	sv.hold.toggle = sv.sides.toggle
	sv.hold.open = 0
	sv.hold.table.SetFocusFunc(func() { sv.inHold = true; sv.hold.focus(true); sv.fillStatus() })
	sv.hold.table.SetBlurFunc(func() { sv.inHold = false; sv.hold.focus(false); sv.fillStatus() })
	sv.status = newStatusBar()
	sv.root = tview.NewFlex().SetDirection(tview.FlexRow).AddItem(sv.head, 1, 0, false).AddItem(sv.hold.table, 0, 0, false).AddItem(sv.table, 0, 1, true).AddItem(sv.status, 1, 0, false)
	sv.layout(0, smallRows)
	sv.fillHead()
	sv.fillStatus()
	return sv
}

func (sv *serviceView) frame() *frame {
	return &frame{root: sv.root, focus: func() tview.Primitive { return sv.table }, key: sv.key, hush: func() { sv.say("") }, layout: sv.layout, start: sv.start, stop: sv.cancel}
}

// start starts the reads.
func (sv *serviceView) start() {
	go sv.pollService()
	go sv.sides.run(holdersEvery)
	sv.traceData.start()
}

// pollService reads the facts each sv.every.
func (sv *serviceView) pollService() {
	var last serviceRead
	for {
		r := sv.readService(last)
		if sv.ctx.Err() != nil {
			return
		}
		last = r
		sv.queue(func() { sv.takeService(r) })
		if r.gone {
			return
		}
		select {
		case <-sv.ctx.Done():
			return
		case <-time.After(sv.every):
		}
	}
}

// readService reads the lists, and the facts of the name, and GET of the name
// until one read gives an answer. last is the read before.
func (sv *serviceView) readService(last serviceRead) serviceRead {
	r := serviceRead{read: last.read, at: last.at, haveRead: last.haveRead}
	if r.snap, r.err = sv.c.lists(sv.ctx, time.Now()); r.err != nil {
		return r
	}
	if r.facts, r.gone, r.err = sv.c.factsOf(sv.ctx, r.snap, sv.realm, sv.name); r.err != nil || r.gone {
		return r
	}
	if r.snap.reader != "" && r.facts.path != "" {
		if r.served, r.err = sv.c.servedCalls(sv.ctx, r.snap.reader, r.facts.path, sv.name); r.err != nil {
			return r
		}
		r.haveServed = true
	}
	if to := cmp.Or(r.facts.to, sv.hostName(r.facts)); !r.haveRead && to != "" {
		if d := sv.c.describe(sv.ctx, to); d.why == "" {
			r.read, r.at, r.haveRead = d, to, true
		}
	}
	return r
}

// wants returns the server of the name, for a read of the sides to ask who
// holds it.
func (sv *serviceView) wants(s *sides) []string {
	// The name can be below a set, which no Show gives.
	s.judge(ask{s.name(sv.realm), sv.name})
	if server, ok := s.serverOf(s.name(sv.realm), sv.name); ok {
		return []string{server}
	}
	return nil
}

// readsBy returns the path that a read of the sides reads the name by, when no
// name of the host leads to it: a path of the caller's own to its server.
func (sv *serviceView) readsBy(s *sides) string {
	realm := s.name(sv.realm)
	if e, ok := s.entry(realm, sv.name); !ok || e.To != "" || sv.realm == "" && s.shows[""] == nil {
		return ""
	}
	server, ok := s.serverOf(realm, sv.name)
	if !ok {
		return ""
	}
	return s.pathTo(server)
}

// hostName is the name of the root that the facts lead to: on
// the host, the name itself when it is held.
func (sv *serviceView) hostName(f serviceFacts) string {
	if sv.realm == "" && f.held {
		return sv.name
	}
	return ""
}

// takeService shows a read.
func (sv *serviceView) takeService(r serviceRead) {
	sv.err = ""
	switch {
	case r.err != nil:
		sv.err = r.err.Error()
	case r.gone:
		sv.removed = true
		sv.sides.stop()
	default:
		sv.facts, sv.described, sv.at, sv.read = r.facts, r.read, r.at, true
		if r.read.set && sv.sides.members[r.at] == nil {
			sv.sides.members[r.at] = &r.read
		}
		sv.callers = callersOf(r.snap)
		sv.reader = r.snap.reader
		sv.noReader = r.snap.reader == ""
		if !sv.following && sv.reader != "" && sv.facts.path != "" {
			sv.following = true
			path := sv.facts.path
			go sv.followOn(sv.ctx, path, sv.reader, maxExports, nil, "the Follow of the calls into this name", func(fl followLine) {
				if calls := callsInto(fl, path, sv.name); len(calls) > 0 {
					sv.pendMu.Lock()
					sv.pend = append(sv.pend, calls...)
					sv.pendMu.Unlock()
				}
			})
		}
	}
	sv.fillHold()
	sv.fillHead()
	if r.haveServed {
		sv.takeServed(r.served)
	}
	sv.fill(false)
	sv.fillStatus()
}

// takeServed adds the calls of an answer of Calls that the answer before did
// not give.
func (sv *serviceView) takeServed(calls []intoCall) {
	given := map[intoKey]bool{}
	var added []intoCall
	for _, c := range calls {
		given[c.key()] = true
		if !sv.served[c.key()] {
			added = append(added, c)
		}
	}
	sv.served = given
	if len(added) > 0 {
		sv.add(added)
	}
}

// theSet returns the path of the set that the name is, or "".
func (sv *serviceView) theSet() string {
	if sv.described.set {
		return sv.at
	}
	if s := sv.sides.sides; s != nil {
		for p, d := range s.described {
			if d.set {
				return p
			}
		}
	}
	return ""
}

// server returns the server of the name, when the reads of the sides say it.
func (sv *serviceView) server() (string, bool) {
	s := sv.sides.sides
	if s == nil {
		return "", false
	}
	return s.serverOf(s.name(sv.realm), sv.name)
}

// fillHold writes the set of the name, and who holds its server.
func (sv *serviceView) fillHold() {
	var sections []holdSection
	if p := sv.theSet(); p != "" {
		sections = append(sections, newHoldSection("set", sv.sides.memberRows(p, 0, 0)))
	}
	switch server, ok := sv.server(); {
	case sv.sides.sides == nil:
		sections = append(sections, holdSection{word: "held by", unread: true})
	case ok:
		held := newHoldSection("held by", sv.holderRows(sv.sides.sides.holders(server)))
		held.open = sv.sides.sides.cut
		sections = append(sections, held)
	}
	sv.hold.set(sections)
}

// holderRows are the lines of the holders: the realm and the path. Enter on
// one opens the view of the realm. At a task's socket, "/" is the task's own
// realm: the view of rex.Host is of the host alone, so "/" opens nothing.
func (sv *serviceView) holderRows(holders []holder) []holdRow {
	var rows []holdRow
	for _, h := range holders {
		label, target := cmp.Or(h.realm, realmLabel("")), rex.View{Kind: rex.Host}
		if h.realm != "" {
			target = rex.View{Kind: rex.Realm, ID: h.id}
		}
		p := "/" + h.path
		if h.below != "" {
			p += " → " + strings.TrimPrefix(h.below, "^")
		}
		enter := func() { sv.nav.open(target, sv) }
		if h.realm == "" && sv.sides.sides.snap.self != "" {
			enter = func() { sv.say("/ is the task's own realm, which has no view") }
		}
		rows = append(rows, holdRow{name: label, cells: []string{label, p}, enter: enter})
	}
	return rows
}

// tick runs on each tick of flush, off the application's goroutine: the calls
// that Follow gave since the last tick join the view.
func (sv *serviceView) tick() {
	sv.pendMu.Lock()
	calls := sv.pend
	sv.pend = nil
	sv.pendMu.Unlock()
	if len(calls) > 0 {
		sv.queue(func() { sv.add(calls) })
	}
}

// add takes calls, and holds the newest maxCalls.
func (sv *serviceView) add(calls []intoCall) {
	follow := len(sv.calls) > 0 && sv.hasPick && sv.picked == sv.calls[len(sv.calls)-1].key()
	all, dropped := newestCalls(append(slices.Clone(sv.calls), calls...), maxCalls)
	sv.dropped += dropped
	sv.calls = all
	// The upper part says nothing of no calls once the view holds one.
	sv.fillHead()
	sv.fill(follow)
	sv.fillStatus()
}

// fill writes the lines of the calls. The selection stays on its call, and
// with follow, or while it is on none, it moves to the last line.
func (sv *serviceView) fill(follow bool) {
	sv.filling = true
	defer func() { sv.filling = false }()
	last := len(sv.calls) > 0 && (follow || !sv.hasPick)
	sv.table.Clear()
	for col, h := range []string{"TIME", "CALLER", "ENDPOINT", "STATUS", "DURATION", "UP", "DOWN"} {
		sv.table.SetCell(0, col, tview.NewTableCell(h).SetStyle(styleOf(roleQuiet)).SetSelectable(false).SetAlign(alignOf(col)))
	}
	day := otherDay(sv.calls)
	row := 0
	for i, c := range sv.calls {
		for col, text := range callCells(c, callerAt(c.path, sv.callers), day) {
			tc := tview.NewTableCell(cell(text, 60)).SetAlign(alignOf(col))
			if col == 3 && c.err {
				tc.SetStyle(styleOf(roleFailed))
			}
			sv.table.SetCell(i+1, col, tc)
		}
		if sv.hasPick && c.key() == sv.picked {
			row = i + 1
		}
	}
	switch {
	case len(sv.calls) == 0:
	case last:
		sv.picked, sv.hasPick = sv.calls[len(sv.calls)-1].key(), true
		sv.table.Select(len(sv.calls), 0)
	default:
		sv.table.Select(max(row, 1), 0)
	}
}

// alignOf aligns the columns of the numbers, from DURATION, to the right.
func alignOf(col int) int {
	if col >= 4 {
		return tview.AlignRight
	}
	return tview.AlignLeft
}

// leadsToIntake reports whether the name leads to the intake of telemetry of
// the system, as Explain says. The spelling of the name does not say it: a realm
// can bind /s/telemetry to another server. In a task, Explain stops above the
// task's realm. The view then takes a path below /sys for what it says, also
// though a maker can bind it to another server.
func (sv *serviceView) leadsToIntake() bool {
	s := sv.sides.sides
	if s == nil {
		return false
	}
	to := s.reached[ask{s.name(sv.realm), sv.name}]
	return path.Join(strings.TrimPrefix(to.server, "^"), to.rest) == "/sys/"+otlp.WriteName
}

// spanless reports whether name is a service of the system of whose calls the
// Linker makes no span, other than the intake of telemetry.
func spanless(name string) bool {
	key := strings.TrimPrefix(name, "/")
	return key != linker.TelemetryWritePath && linker.NoSpan(key)
}

// fillHead writes the upper part: the name, the protocol, the source, the
// endpoints, and what went wrong.
func (sv *serviceView) fillHead() {
	var b strings.Builder
	line := func(name, value string) { fmt.Fprintf(&b, "%-10s%s\n", name, cell(value, 200)) }
	f := sv.facts
	short := []string{sv.name}
	line("service", sv.name)
	if sv.read {
		line("protocol", dash(f.protocol))
		short = append(short, dash(f.protocol))
		if sv.realm != "" {
			line("realm", dash(f.realm))
			line("source", dash(f.source))
		}
		if sv.theSet() == "" {
			line("endpoints", dash(strings.Join(sv.described.endpoints, ", ")))
		}
	}
	held := sv.sides.note()
	if _, ok := sv.server(); !ok && sv.sides.sides != nil && sv.read && f.held {
		why := "Explain names no server of this name"
		if sv.sides.sides.cut {
			why = stopped
		}
		held = strings.TrimPrefix(held+"; "+why, "; ")
	}
	if held != "" {
		line("held by", held)
		short = append(short, "held by: "+held)
	}
	switch {
	case sv.removed:
		line("removed", "the realm is removed; the view keeps what it showed and reads it no more")
		short = append(short, "removed")
	case sv.err != "":
		line("failed", "the last read failed: "+sv.err)
		short = append(short, "read failed: "+sv.err)
	case sv.read && !f.held:
		holder := "host"
		if sv.realm != "" {
			holder = "realm"
		}
		line("missing", "the "+holder+" holds no name "+sv.name)
	case sv.read && len(sv.calls) == 0 && (sv.leadsToIntake() || spanless(sv.name)):
		why := "the Linker makes no span of a call of " + sv.name + ", so this view shows none"
		line("no calls", why)
		short = append(short, why)
	}
	if sv.small {
		sv.head.SetText(cell(strings.Join(short, "  "), 1024))
		return
	}
	sv.head.SetText(b.String())
}

// layout sizes the upper part for a screen of height rows, as the view of a
// subject does.
func (sv *serviceView) layout(width, height int) {
	if small := height < smallRows; small != sv.small || !sv.sized {
		sv.small, sv.sized = small, true
		sv.head.SetBorder(!small)
		sv.fillHead()
	}
	rows := 1
	if !sv.small {
		rows = strings.Count(sv.head.GetText(false), "\n") + 2
	}
	sv.root.ResizeItem(sv.head, rows, 0)
	sv.hold.size(width, height)
	// The calls keep their head and one line.
	sv.root.ResizeItem(sv.hold.table, max(min(sv.hold.height(), height-rows-5), 0), 0)
}

// fillStatus writes the line of status.
func (sv *serviceView) fillStatus() {
	fact, warn := "", false
	switch {
	case sv.removed:
		fact, warn = "removed", true
	case sv.noReader:
		fact, warn = "no read service", true
	case sv.read && sv.facts.path == "":
		fact, warn = "no path to read", true
	case sv.dropped > 0:
		fact, warn = fmt.Sprintf("newest %d of %d calls", len(sv.calls), len(sv.calls)+sv.dropped), true
	case sv.followErr != "":
		fact, warn = "Follow starts again", true
	case len(sv.calls) == 1:
		fact = "1 call"
	case len(sv.calls) > 0:
		fact = fmt.Sprintf("%d calls", len(sv.calls))
	}
	keys := serviceKeys(sv.leave != nil)
	if sv.inHold {
		keys = holdKeys(sv.leave != nil, false)
	}
	sv.status.set(keys, fact, takesOf(sv.note, sv.err))
	sv.status.warn = warn
	sv.status.failed = sv.noteFailed && sv.note != ""
}

// say shows text in the line of status, or clears it when text is empty.
func (sv *serviceView) say(text string) {
	sv.note, sv.noteFailed = text, false
	sv.fillStatus()
}

// fail shows text in the line of status as a failure.
func (sv *serviceView) fail(text string) {
	sv.note, sv.noteFailed = text, true
	sv.fillStatus()
}

// key acts on the keys of the view: q ends it, Esc goes back, o opens the task
// that called, and d the task that serves the name, or the task of its daemon.
// Enter opens the trace of the call, by the table. Tab moves between the calls
// and the set and the holders, which take their keys while they have the focus.
func (sv *serviceView) key(ev *tcell.EventKey) *tcell.EventKey {
	switch {
	case ev.Key() == tcell.KeyTab && sv.inHold:
		sv.app.SetFocus(sv.table)
	case ev.Key() == tcell.KeyTab && len(sv.hold.sections) > 0:
		sv.app.SetFocus(sv.hold.table)
	case sv.inHold && sv.hold.key(ev):
	case ev.Key() == tcell.KeyRune && ev.Rune() == 'q':
		sv.app.Stop()
	case ev.Key() == tcell.KeyEscape:
		if sv.leave != nil {
			sv.leave()
		} else {
			sv.app.Stop()
		}
	case letterOf(ev) == 'o':
		sv.openTask()
	case letterOf(ev) == 'd':
		sv.openDaemon()
	default:
		return ev
	}
	return nil
}

// selected returns the call of the selected line.
func (sv *serviceView) selected() (intoCall, bool) {
	i := slices.IndexFunc(sv.calls, func(c intoCall) bool { return sv.hasPick && c.key() == sv.picked })
	if i < 0 {
		return intoCall{}, false
	}
	return sv.calls[i], true
}

// openTrace opens the trace of the call of line i at the call's span.
func (sv *serviceView) openTrace(i int) {
	if i < 0 || i >= len(sv.calls) {
		return
	}
	c := sv.calls[i]
	if !rex.IsTraceID(c.trace) || !rex.IsSpanID(c.span) {
		sv.say("this call has no trace id of 32 and span id of 16 hexadecimal digits: it opens no trace")
		return
	}
	sv.nav.open(rex.View{Kind: rex.Trace, ID: c.trace, Span: c.span}, sv)
}

// openTask opens the view of the task that made the selected call, when the
// lists hold it.
func (sv *serviceView) openTask() {
	c, ok := sv.selected()
	if !ok {
		return
	}
	who := callerAt(c.path, sv.callers)
	if _, held := sv.callers[c.path]; !held {
		sv.say("the lists do not hold the task of this call: o opens no view")
		return
	}
	sv.nav.open(rex.View{Kind: rex.Task, ID: who.id}, sv)
}

// openDaemon opens the view of the task that serves the name, or of the
// task of its daemon, or says why there is none.
func (sv *serviceView) openDaemon() {
	if sv.facts.daemon == "" {
		sv.say(cmp.Or(sv.facts.daemonWhy, "the view has not read the daemons yet"))
		return
	}
	sv.nav.open(rex.View{Kind: rex.Task, ID: sv.facts.daemon}, sv)
}

// ServiceRows is the first picture of the view of a service, as rows: the
// calls into the name, the newest last.
type ServiceRows struct {
	Service string    `json:"service"`
	Calls   []CallRow `json:"calls"`
	// Omitted counts the older calls that the reading leaves out.
	Omitted int `json:"omitted,omitempty"`
}

// CallRow is a call of the view of a service. Caller is the label of the task
// that called, and else its id, or "host"; Task is the id of a task that the
// lists hold. A member that the span does not state is left out.
type CallRow struct {
	Start      string `json:"start"`
	Caller     string `json:"caller"`
	Task       string `json:"task,omitempty"`
	Endpoint   string `json:"endpoint,omitempty"`
	Status     int    `json:"status,omitempty"`
	DurationNS int64  `json:"duration_ns"`
	BytesUp    *int64 `json:"bytes_up,omitempty"`
	BytesDown  *int64 `json:"bytes_down,omitempty"`
	Error      bool   `json:"error,omitempty"`
	TraceID    string `json:"trace_id"`
	SpanID     string `json:"span_id"`
}

// ReadService reads the first picture of the view of the service that v
// names once: the newest last calls into it, or defaultRows when last is 0,
// from the newest maxExports exports at the path of the realm, or at "/" for
// the host.
func ReadService(ctx context.Context, socket string, v rex.View, last int) (*ServiceRows, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c := newClient(socket)
	snap, err := c.lists(ctx, time.Now())
	if err != nil {
		return nil, failed(err)
	}
	if snap.reader == "" {
		return nil, &Error{"unavailable", snap.noReader("the socket")}
	}
	f, gone, err := c.factsOf(ctx, snap, v.Realm, v.ID)
	switch {
	case err != nil:
		return nil, failed(err)
	case gone:
		return nil, &Error{"not_found", "the lists do not hold this realm"}
	case !f.held:
		return nil, &Error{"not_found", "the realm or the host holds no name " + v.ID}
	}
	rows := &ServiceRows{Service: v.ID, Calls: []CallRow{}}
	if f.path == "" {
		return rows, nil
	}
	var calls []intoCall
	err = c.follow(ctx, snap.reader, f.path, "", maxExports, true, func(fl followLine) { calls = append(calls, callsInto(fl, f.path, v.ID)...) })
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, failed(err)
	}
	served, err := c.servedCalls(ctx, snap.reader, f.path, v.ID)
	if err != nil {
		return nil, failed(err)
	}
	calls = append(calls, served...)
	calls, rows.Omitted = newestCalls(calls, cmp.Or(last, defaultRows))
	callers := callersOf(snap)
	for _, c := range calls {
		who := callerAt(c.path, callers)
		row := CallRow{Start: c.start.UTC().Format(time.RFC3339Nano), Caller: who.name(), Endpoint: c.endpoint, DurationNS: int64(c.dur), Error: c.err, TraceID: c.trace, SpanID: c.span}
		if _, held := callers[c.path]; held {
			row.Task = who.id
		}
		row.Status, _ = strconv.Atoi(c.status)
		if c.up >= 0 {
			row.BytesUp = &c.up
		}
		if c.down >= 0 {
			row.BytesDown = &c.down
		}
		rows.Calls = append(rows.Calls, row)
	}
	return rows, nil
}
