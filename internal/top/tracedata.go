package top

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rivo/tview"

	"tangled.org/olix0r.net/sealab/internal/find"
	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
	"tangled.org/olix0r.net/sealab/service"
)

// traceData is what the view of a trace and the view of a span read alike:
// the lists and the spans of one trace, read each d.every while the view needs
// them, and the attributes of the spans, read by Follow of the path of a task.
type traceData struct {
	ctx    context.Context
	cancel context.CancelFunc
	app    *tview.Application
	c      *client
	// every is the time between two reads.
	every time.Duration
	id    string
	// update shows a read, and redraw shows the attributes that exports gave
	// since the last draw. showStatus writes the line of status. more says that
	// the trace can still change in a way that the view shows: a read that
	// gave a tree and finds none reads no more. The four run on the
	// application's goroutine.
	update     func(traceRead)
	redraw     func()
	showStatus func()
	more       func() bool
	// idle says that more found nothing to wait for.
	idle atomic.Bool
	// plan, when it is not nil, says for a read of the lists the path of the
	// calls of Trace and the traces to read; the view of a trace reads its own,
	// at no path. accept says that a trace is one whose attributes the view
	// keeps, and onTraces takes the traces that an export of a task names.
	// hides is the tree's.
	plan     func(*snapshot) (path string, ids []string, err error)
	accept   func(trace string) bool
	onTraces func(ids []string)
	hides    func(*tspan) bool
	// nudge wakes the poll that waits: a trace came that it has not read.
	nudge chan struct{}
	// onTick runs on each tick of flush, off the application's goroutine.
	onTick func()
	// ticker makes the clock of flush: its ticks, and the call that ends
	// them. A test is its own clock.
	ticker func(every time.Duration) (ticks <-chan time.Time, stop func())
	// noPoll says that the view reads its traces another way. path is the
	// path of the last read of Trace.
	noPoll bool
	path   string
	// found holds the traces that an export of the task's path named, and
	// lastPath the path that the lists last gave. The poll reads both.
	foundMu  sync.Mutex
	found    []string
	lastPath string

	// The fields below are read and written on the application's goroutine
	// alone, but dirty.
	reader string
	// taskAt holds the tasks of the lists by their path, known the ids of
	// the tasks, and labels their labels.
	taskAt map[string]taskInfo
	known  map[string]bool
	// running holds the ids of the tasks that start or run, by the lists. At a
	// task's socket it holds "" too: the id of a span of the caller's own path,
	// "/".
	running map[string]bool
	labels  map[string]string
	// realmAt holds the whole names of the realms of the lists by their
	// paths.
	realmAt map[string]string
	tr      *tree
	// read says that a read gave a tree, and at is the time of that read.
	read  bool
	at    time.Time
	count int
	cut   bool
	err   string
	// noReader says that no read service answers at the socket.
	noReader bool
	// noPath says why the plan has no path to read, or is empty.
	noPath string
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

// noPathError is the failure of a plan that has no path to read. It is a
// state that lasts, and shows as the fact of the line of status.
type noPathError string

func (e noPathError) Error() string { return string(e) }

// errNoReader is the failure of a read at a socket with no read service.
var errNoReader = errors.New("no read service answers at the socket")

func newTraceData(ctx context.Context, app *tview.Application, c *client, id string) *traceData {
	ctx, cancel := context.WithCancel(ctx)
	d := &traceData{ctx: ctx, cancel: cancel, app: app, c: c, every: pollEvery, ticker: newTicker, id: id, nudge: make(chan struct{}, 1),
		attrs: map[spanKey]attrInfo{}, missing: map[spanKey]bool{}, follows: map[string]*followState{}, sem: make(chan struct{}, maxFollows)}
	d.accept = func(trace string) bool { return strings.EqualFold(trace, d.id) }
	return d
}

// start starts the reads.
func (d *traceData) start() {
	go d.flush()
	if !d.noPoll {
		go d.poll()
	}
}

// take takes a read, and says whether it gave a tree and whether that is the
// first. A read that failed keeps what the view showed, and says the error.
func (d *traceData) take(r traceRead) (first, ok bool) {
	d.noReader = errors.Is(r.err, errNoReader)
	var np noPathError
	d.noPath = ""
	if errors.As(r.err, &np) {
		d.noPath = string(np)
	}
	if r.err != nil {
		d.err = ""
		if !d.noReader && d.noPath == "" {
			d.err = r.err.Error()
		}
		return false, false
	}
	d.err = ""
	d.reader = r.snap.reader
	d.takeLists(r.snap)
	d.tr, d.count, d.cut, d.at = buildForest(r.parts), r.total(), r.more, r.at
	if r.path != "" {
		d.path = r.path
	}
	d.tr.hides = d.hides
	first = !d.read
	d.read = true
	d.idle.Store(!d.more())
	return first, true
}

func (d *traceData) queue(f func()) { queueOf(d.ctx, d.app.QueueUpdateDraw, f) }

func (d *traceData) queueOnly(f func()) { queueOf(d.ctx, d.app.QueueUpdate, f) }

// newTicker is the clock of a time.Ticker.
func newTicker(every time.Duration) (<-chan time.Time, func()) {
	t := time.NewTicker(every)
	return t.C, t.Stop
}

// flush draws the tree again, at most each drawEvery, when exports gave
// attributes that the tree does not show.
func (d *traceData) flush() {
	ticks, stop := d.ticker(drawEvery)
	defer stop()
	for {
		select {
		case <-d.ctx.Done():
			return
		case <-ticks:
		}
		if d.dirty.Swap(false) {
			d.queue(d.redraw)
		}
		if d.onTick != nil {
			d.onTick()
		}
	}
}

// traceRead is what one read gave.
type traceRead struct {
	snap  *snapshot
	parts []tracePart
	// more says that the trace has more spans than maxTraceSpans.
	more bool
	// got says that the read of Trace gave an answer, and path is the path of
	// its calls.
	got  bool
	path string
	err  error
	at   time.Time
}

// total is the count of the spans of the read.
func (r traceRead) total() int {
	n := 0
	for _, p := range r.parts {
		n += len(p.spans)
	}
	return n
}

// poll reads the lists and the trace each d.every, but while d.idle says that
// the trace does not change. A read that failed is read again.
func (d *traceData) poll() {
	for {
		if !d.idle.Load() {
			r := d.readOnce()
			if d.ctx.Err() != nil {
				return
			}
			d.queue(func() { d.update(r) })
		}
		select {
		case <-d.ctx.Done():
			return
		case <-time.After(d.every):
		case <-d.nudge:
		}
	}
}

// discover takes the traces that an export named, and wakes the poll when
// one of them is new to the view.
func (d *traceData) discover(ids []string) {
	if d.onTraces == nil || len(ids) == 0 {
		return
	}
	d.onTraces(ids)
}

// readOnce reads the lists, and then the parts of Trace until the last or
// until the trace has maxTraceSpans spans.
func (d *traceData) readOnce() traceRead {
	r := traceRead{at: time.Now()}
	if r.snap, r.err = d.c.lists(d.ctx, r.at); r.err != nil {
		return r
	}
	if r.snap.reader == "" {
		r.err = errNoReader
		return r
	}
	path, ids := "", []string{d.id}
	if d.plan != nil {
		var err error
		if path, ids, err = d.plan(r.snap); err != nil {
			r.err = err
			return r
		}
	}
	r.path = path
	room := maxTraceSpans
	for _, id := range ids {
		spans, more, err := d.readTrace(r.snap.reader, id, path, room)
		if err != nil {
			r.err = err
			return r
		}
		r.parts = append(r.parts, tracePart{id, spans})
		room -= len(spans)
		if r.more = r.more || more; room <= 0 {
			r.more = r.more || id != ids[len(ids)-1]
			break
		}
	}
	r.got = true
	return r
}

// readTrace reads the parts of Trace of one trace at a path until the last,
// or until the trace has room spans. It says that the trace has more.
func (d *traceData) readTrace(reader, id, path string, room int) (spans []readapi.Span, more bool, err error) {
	in := readapi.TraceInput{TraceID: id, Path: path}
	for part := 0; ; part++ {
		var out readapi.TraceOutput
		if err = d.c.call(d.ctx, "POST", find.URL(reader, "Trace"), in, &out); err != nil {
			return nil, false, err
		}
		spans = append(spans, out.Spans...)
		if len(spans) > room {
			spans, more = spans[:room], true
		}
		if out.Cursor == "" || more {
			return spans, more || out.Cursor != "", nil
		}
		if part+1 == maxParts {
			return nil, false, fmt.Errorf("%s has more than %d parts", find.URL(reader, "Trace"), maxParts)
		}
		in.Cursor = out.Cursor
	}
}

// takeLists takes the tasks of the lists: their paths, ids, labels and which
// of them run.
func (d *traceData) takeLists(snap *snapshot) {
	d.taskAt, d.known, d.labels, d.realmAt = map[string]taskInfo{}, map[string]bool{}, map[string]string{}, map[string]string{}
	realmOf := map[string]string{}
	d.running = map[string]bool{"": snap.self != ""}
	for _, t := range snap.tasks {
		d.running[t.ID] = t.State == "starting" || t.State == "running"
		d.known[t.ID] = true
		d.labels[t.ID] = t.Label
		realmOf[t.ID] = t.Realm
	}
	for _, l := range snap.lines(nil) {
		// The path "/" is a realm's or the host's, or the task's own at a
		// task's socket: the view reads no attributes of it.
		switch {
		case l.kind == taskLine && l.path != "" && l.path != "/":
			d.taskAt[l.path] = taskInfo{l.name, l.ended(), realmOf[l.name]}
		case l.kind == realmLine && l.path != "":
			d.realmAt[l.path] = strings.TrimPrefix(l.key, "realm ")
		}
	}
}

// taskID returns the id of the task whose life s is.
func taskID(s *tspan) string { return s.key.path[strings.LastIndex(s.key.path, "/")+1:] }

// labelOf returns the label of the task whose life s is: the one that Trace
// gives, and else the one of the lists. It is empty when the task has none.
func (d *traceData) labelOf(s *tspan) string { return cmp.Or(s.label, d.labels[taskID(s)]) }

// taskName returns the label of the task whose life s is, and its id when it
// has no label.
func (d *traceData) taskName(s *tspan) string { return cmp.Or(d.labelOf(s), taskID(s)) }

// realmName returns the whole name of the realm of the task whose life s is.
// The lists give it for a realm that they hold. Of a removed realm, Trace gives
// the last part, and the name of the realm above it stands before that, or
// "…" when nothing names the realm above.
func (d *traceData) realmName(s *tspan) string {
	if t, ok := d.taskAt[s.key.path]; ok && t.realm != "" {
		return t.realm
	}
	return d.realmAtPath(d.realmPath(s.key.path), s.realmName)
}

// realmPath returns the path of the realm of the task at path. A task that
// another task runs in its own realm is below the path of that task.
func (d *traceData) realmPath(path string) string {
	for {
		path = above(path)
		if !d.taskPath(path) {
			return path
		}
	}
}

// above returns the path above path, and the empty path above the first part.
func above(path string) string { return path[:max(strings.LastIndex(path, "/"), 0)] }

// realmAtPath returns the whole name of the realm at path, whose last part is
// own when the lists do not hold the realm.
func (d *traceData) realmAtPath(path, own string) string {
	if name := d.realmAt[path]; name != "" || path == "" || own == "" {
		return cmp.Or(name, own)
	}
	up := above(path)
	if up == "" {
		return own
	}
	part := ""
	for p, s := range d.tr.lives {
		if s.realmName != "" && d.realmPath(p) == up {
			part = s.realmName
			break
		}
	}
	return cmp.Or(d.realmAtPath(up, part), "…") + "/" + own
}

// docOf writes a span of an export as OTLP's JSON, from what Trace says of
// it. The facts and who chose the trace are attributes of the span that the
// store keeps after the export, so they stand as attributes, and only where
// the view has no export.
func (d *traceData) docOf(s *tspan) map[string]any {
	m := map[string]any{"name": s.name, "traceId": d.id, "spanId": s.key.id,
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
	var attrs []any
	for k, v := range s.facts {
		attrs = append(attrs, map[string]any{"key": k, "value": v})
	}
	if s.traceBy != "" {
		attrs = append(attrs, map[string]any{"key": service.TraceByAttr, "value": s.traceBy})
	}
	if attrs != nil {
		m["attributes"] = attrs
	}
	return m
}

// detailOf writes the detail of a span: what Trace says of it, and what its
// task's export says when the view has read it.
func (d *traceData) detailOf(s *tspan) string {
	a, hasAttrs := d.attrs[s.key]
	text := a.detail
	if !hasAttrs {
		text = detailOfSpan(s.key.path, d.docOf(s))
	}
	out := &detail{}
	if s.isLife() {
		out.field("task", d.taskName(s))
		out.field("realm", d.realmName(s))
	}
	out.write(text)
	out.field("speaker", s.key.speaker)
	if d.missing[s.key] {
		out.write("the store no longer holds the attributes of this span\n")
	}
	return out.String()
}

// want starts the read of the attributes of the spans of the path, when the
// path is a task's and no read of it started. It never starts one for the
// path of a realm or for "/": the export of that path holds every task below
// it.
func (d *traceData) want(path string) {
	if _, ok := d.follows[path]; ok || d.reader == "" {
		return
	}
	if !d.taskPath(path) {
		return
	}
	ctx, cancel := context.WithCancel(d.ctx)
	e := &followState{cancel: cancel}
	d.follows[path] = e
	go d.runFollow(ctx, path, d.reader, e)
}

// taskPath says that the path is a task's: the lists hold the task, or the
// tree holds the span of its life, as for a removed task.
func (d *traceData) taskPath(path string) bool {
	_, ok := d.taskAt[path]
	return ok || d.lifeAt(path) != nil
}

// lifeAt returns the span of a task's life at the path, or nil. The path "/"
// and the empty path are no task's.
func (d *traceData) lifeAt(path string) *tspan {
	if d.tr == nil || path == "" || path == "/" {
		return nil
	}
	return d.tr.lives[path]
}

// taskEnded says that the task at the path ended: by the lists, and for a
// task that they no longer hold, by the span of its life.
func (d *traceData) taskEnded(path string) bool {
	if t, ok := d.taskAt[path]; ok {
		return t.ended
	}
	l := d.lifeAt(path)
	return l != nil && !l.open
}

// runFollow follows the traces of the path, for the attributes of its
// spans. At most maxFollows run at once.
func (d *traceData) runFollow(ctx context.Context, path, reader string, e *followState) {
	// It asks no last: it needs the attributes of every span of the task.
	d.followOn(ctx, path, reader, 0, d.sem, "the stream of the attributes", func(fl followLine) { d.onLine(path, e, fl) })
}

// onLine takes a line of Follow of the path. The lines that arrive before the
// application's goroutine runs the update are one update: it takes all of
// them, and no line waits for a place in the queue of updates.
func (d *traceData) onLine(path string, e *followState, fl followLine) {
	infos, traces := attrsOf(fl, d.accept, false)
	alive := len(fl.Export) == 0 && !fl.Gone
	if !e.gather(infos, traces, alive) {
		return
	}
	d.queueOnly(func() {
		infos, traces, alive := e.take()
		d.discover(traces)
		d.followed(path, e, infos, alive)
	})
}

// followed takes what a line of Follow of the path said. A Follow of a task
// that ended ends when each span of the path that the tree holds has its
// attributes, or at the first line that says that the call lives.
func (d *traceData) followed(path string, e *followState, infos map[spanKey]attrInfo, alive bool) {
	if e.done {
		return
	}
	for k, a := range infos {
		old, ok := d.attrs[k]
		if !ok && len(d.attrs) >= maxTraceSpans {
			continue
		}
		d.attrs[k] = a
		// Only what the view shows makes it draw again.
		if !ok || old.detail != a.detail || old.tool != a.tool || old.cmd != a.cmd {
			d.dirty.Store(true)
		}
	}
	d.finishFollow(path, e, alive)
}

// finishFollow ends the Follow of a task that ended, when it may.
func (d *traceData) finishFollow(path string, e *followState, alive bool) {
	if e.done || !d.taskEnded(path) {
		return
	}
	var lacking []spanKey
	if d.tr != nil {
		for _, s := range d.tr.spans {
			// The view takes no span of a server from Follow, so it waits
			// for none.
			if _, ok := d.attrs[s.key]; s.key.path == path && s.key.speaker != speakerServer && !ok {
				lacking = append(lacking, s.key)
			}
		}
	}
	if len(lacking) > 0 && !alive {
		return
	}
	for _, k := range lacking {
		d.missing[k] = true
	}
	e.done = true
	e.cancel()
	d.dirty.Store(true)
}

// finishFollows ends the Follow of each task that the last read found
// ended and that has all its attributes.
func (d *traceData) finishFollows() {
	for path, e := range d.follows {
		d.finishFollow(path, e, false)
	}
}

// attrsOf reads one line of Follow: for each span of the trace in its export,
// the detail and the tool, and with keep the span itself. The reads take any
// shape, as spansOf does.
func attrsOf(l followLine, accept func(trace string) bool, keep bool) (map[spanKey]attrInfo, []string) {
	if len(l.Export) == 0 {
		return nil, nil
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
		return nil, nil
	}
	out := map[spanKey]attrInfo{}
	var traces []string
	for _, rs := range export.ResourceSpans {
		speaker := "task"
		for _, a := range rs.Resource.Attributes {
			if a["key"] == "sealab.speaker" {
				if v := anyValue(a["value"]); v == "system" || v == speakerServer {
					speaker = v
				}
			}
		}
		// A server chooses the ids of its spans, and Follow of the path of a
		// caller gives them: such a span would take the place of one of the
		// task's own.
		if speaker == speakerServer {
			continue
		}
		for _, ss := range rs.ScopeSpans {
			for _, sp := range ss.Spans {
				id, _ := sp["spanId"].(string)
				tid, _ := sp["traceId"].(string)
				if id == "" || !rex.IsTraceID(strings.ToLower(tid)) {
					continue
				}
				traces = append(traces, strings.ToLower(tid))
				if !accept(tid) {
					continue
				}
				info := attrInfo{detail: detailOfSpan(l.Path, sp)}
				var command, file string
				list, _ := sp["attributes"].([]any)
				for _, a := range list {
					m, _ := a.(map[string]any)
					switch m["key"] {
					case toolAttr:
						info.tool = anyValue(m["value"])
					case commandAttr:
						command = anyValue(m["value"])
					case fileAttr:
						file = anyValue(m["value"])
					}
				}
				info.cmd = commandOf(command, file)
				if keep {
					info.doc = sp
				}
				out[spanKey{strings.ToLower(tid), l.Path, speaker, strings.ToLower(id)}] = info
			}
		}
	}
	return out, traces
}

// attrInfo is what an export of a task says of one of its spans.
type attrInfo struct {
	// detail is the span's whole detail, cut.
	detail string
	// tool is the value of the attribute that names the tool, and cmd what it
	// ran: the first line of its command, or else of its file, bound to its
	// line.
	tool, cmd string
	// doc is the span of the export, when attrsOf was asked to keep it.
	doc map[string]any
}

// toolText returns the name of the tool and what it ran, each bound as a line
// shows it, or two empty texts for a span that names no tool.
func (a attrInfo) toolText() (tool, command string) {
	if a.tool == "" {
		return "", ""
	}
	return bound(a.tool, maxName), bound(a.cmd, maxCommand)
}

// commandOf returns the first line of the command, or else of the file, with
// no control character and at most maxCommand cells: both are a sender's.
func commandOf(command, file string) string {
	for _, text := range []string{command, file} {
		first, _, _ := strings.Cut(cutBytes(text, 8*maxCommand), "\n")
		if first = strings.TrimSpace(oneLine(strings.TrimRight(first, "\r"))); first != "" {
			return cut(first, maxCommand)
		}
	}
	return ""
}

// followState is a call of Follow of the path of a task.
type followState struct {
	cancel context.CancelFunc
	done   bool

	// The fields below hold the lines that the view has not taken: what they
	// said of the spans, the traces that they named, and whether one said
	// that the call lives. queued says that an update to take them is on its
	// way. mu guards them.
	mu     sync.Mutex
	infos  map[spanKey]attrInfo
	traces []string
	alive  bool
	queued bool
}

// gather adds what a line said to what the view has not taken, and says
// whether the caller must queue an update to take it: only the first line
// after a take must.
func (e *followState) gather(infos map[spanKey]attrInfo, traces []string, alive bool) (ask bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.infos == nil {
		e.infos = map[spanKey]attrInfo{}
	}
	maps.Copy(e.infos, infos)
	e.traces = append(e.traces, traces...)
	e.alive = e.alive || alive
	ask, e.queued = !e.queued, true
	return ask
}

// take returns what gather gathered, and starts again.
func (e *followState) take() (infos map[spanKey]attrInfo, traces []string, alive bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	infos, traces, alive = e.infos, e.traces, e.alive
	e.infos, e.traces, e.alive, e.queued = nil, nil, false, false
	return infos, traces, alive
}

// speakerServer is the speaker of a span that the server of a connection sent,
// which Trace gives at the path that made the connection.
const speakerServer = "server"

// taskInfo is a task of the lists.
type taskInfo struct {
	id    string
	ended bool
	// realm is the name of the task's realm in the lists.
	realm string
}
