package top

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

const (
	// maxTraces is the most traces that the view of a realm holds, and
	// maxExports the count of the newest exports that it asks for.
	maxTraces  = 200
	maxExports = 1000
	// maxReads is the most calls of Trace that run at once in a view of a
	// realm.
	maxReads = 8
)

// entry is a trace of the view of a realm. A folded trace keeps its first
// line alone: the span that is the line, and the count of the other spans.
type entry struct {
	id  string
	seq int
	// need says that the view wants the trace read, reading that a call of
	// Trace is under way, have that a read gave the line below, and failed
	// that the last read gave an error.
	need, reading, have, failed bool
	// unfolded says that the view shows the first picture of the trace, which
	// is then in spans.
	unfolded bool
	spans    []readapi.Span
	// head is the span of the line, and others counts the other spans of the
	// trace that show on no line of the fold, othersErr says that one of
	// them is an error, and open that a span of the trace is open.
	head      readapi.Span
	headKey   spanKey
	others    int
	othersErr bool
	open      bool
	start     time.Time
}

// realmState is what a view of a realm or of the host keeps of its traces.
type realmState struct {
	sub  lined
	path string
	// entries are the traces by id, seq numbers them by the time of their last
	// export, and evicted holds the ids that left for the bound.
	entries  map[string]*entry
	seq      int
	inflight int
	evicted  map[string]bool
	byHead   map[spanKey]*entry
	// following says that the Follow of the path started. listed says that the
	// lists were read. lastNew is when a trace that the view did not know came.
	following, listed bool
	lastNew           time.Time
	// starting says that the view waits to open its one trace, until a person
	// unfolds or folds one. The tick reads it off the application's goroutine.
	starting atomic.Bool
	// pend holds the traces that exports named since the last tick. The Follow
	// writes it, and the tick reads it.
	pendMu  sync.Mutex
	pend    []string
	pendSet map[string]bool
}

func newRealmState(sub lined) *realmState {
	rs := &realmState{sub: sub, entries: map[string]*entry{}, evicted: map[string]bool{}, byHead: map[spanKey]*entry{}, pendSet: map[string]bool{}}
	rs.starting.Store(true)
	return rs
}

// newObjTree makes the tree of the view of a task, of a realm or of the host.
func newObjTree(tv *traceView, sub subject) {
	tv.starting = true
	tv.follow = true
	tv.bars = false
	tv.tree.SetTitle(strongTitle(" spans "))
	switch sub.word() {
	case rex.Task:
		tv.kind = taskKind
		id := sub.(*taskSubject).id
		tv.ownTask = id
		tv.plan = func(snap *snapshot) (string, []string, error) { return tv.taskPlan(id, snap) }
		tv.accept = func(string) bool { return true }
		tv.onTraces = tv.foundTraces
		tv.hides = func(s *tspan) bool { return s.isLife() && tv.path != "" && s.key.path == tv.path }
		tv.more = func() bool { return tv.anyOpen() || tv.path != "" && !tv.taskEnded(tv.path) }
	default:
		tv.kind = realmKind
		tv.rs = newRealmState(sub.(lined))
		tv.noPoll = true
		tv.accept = func(string) bool { return true }
		tv.onTick = tv.realmTick
		tv.realmFact = tv.realmStatus
	}
	tv.fillStatus()
}

// taskPlan says the path of the task and the traces to read: the task's own
// and those that an export of its path named. It runs off the application's
// goroutine.
func (tv *traceView) taskPlan(id string, snap *snapshot) (string, []string, error) {
	path, why := "", "the lists do not hold this task"
	for _, l := range snap.lines(nil) {
		if l.kind == taskLine && l.name == id {
			path, why = l.path, l.noPath
			break
		}
	}
	var ids []string
	for _, t := range snap.tasks {
		if t.ID == id && rex.IsTraceID(strings.ToLower(t.TraceID)) {
			ids = append(ids, strings.ToLower(t.TraceID))
		}
	}
	tv.foundMu.Lock()
	defer tv.foundMu.Unlock()
	for _, f := range tv.found {
		if !slices.Contains(ids, f) {
			ids = append(ids, f)
		}
	}
	if path == "" {
		path = tv.lastPath
	}
	tv.lastPath = path
	if path == "" {
		// Trace with no path reads the caller's own spans at a task's socket.
		return "", nil, noPathError("no spans: " + why)
	}
	return path, ids, nil
}

// foundTraces takes the traces that an export of the task's path named, and
// wakes the poll for one that is new.
func (tv *traceView) foundTraces(ids []string) {
	tv.foundMu.Lock()
	changed := false
	for _, id := range ids {
		if !slices.Contains(tv.found, id) {
			tv.found = append(tv.found, id)
			changed = true
		}
	}
	tv.foundMu.Unlock()
	if changed {
		tv.idle.Store(false)
		select {
		case tv.nudge <- struct{}{}:
		default:
		}
	}
}

// listed takes the lists that the subject read: the labels and the realms, the
// path of the realm, and the traces of the tasks that run.
func (tv *traceView) listed(snap *snapshot) {
	rs := tv.rs
	tv.takeLists(snap)
	tv.reader = snap.reader
	rs.listed = true
	line, ok := rs.sub.line(snap)
	tv.listErr = ""
	switch {
	case !ok:
		tv.lack = "removed"
	case snap.reader == "":
		tv.lack = "no read service"
	case line.path == "":
		tv.lack = line.noPath
	default:
		tv.lack = ""
		rs.path = line.path
		if !rs.following {
			rs.following = true
			go tv.runDiscover(rs.path, snap.reader)
		}
	}
	tv.fillStatus()
	if rs.path != "" {
		traces := map[string]string{}
		for _, t := range snap.tasks {
			traces[t.ID] = strings.ToLower(t.TraceID)
		}
		for _, l := range snap.lines(nil) {
			if id := traces[l.name]; l.kind == taskLine && !l.ended() && rex.IsTraceID(id) && at(l.path, rs.path) && rs.entries[id] == nil {
				rs.get(id).need = true
			}
		}
	}
	for _, e := range rs.entries {
		if e.open || e.failed {
			e.need = true
		}
	}
	tv.kick()
	tv.rebuildRealm(false)
}

// at says that path is the path of the view or below it.
func at(path, base string) bool {
	return path != "" && (base == "/" || path == base || strings.HasPrefix(path, base+"/"))
}

// get returns the entry of a trace, and makes it, with the bound of the
// traces, when the view does not hold it. It marks the trace as read again.
// The bound takes no trace that runs or that the person unfolded, so with
// more than maxTraces of them the view holds more.
func (rs *realmState) get(id string) *entry {
	e, ok := rs.entries[id]
	if !ok {
		rs.lastNew = time.Now()
		rs.seq++
		e = &entry{id: id, seq: rs.seq}
		rs.entries[id] = e
		for len(rs.entries) > maxTraces {
			var old *entry
			for _, c := range rs.entries {
				if c != e && !c.unfolded && !c.open && (old == nil || c.seq < old.seq) {
					old = c
				}
			}
			if old == nil {
				break
			}
			rs.evicted[old.id] = true
			delete(rs.entries, old.id)
		}
	}
	delete(rs.evicted, id)
	rs.seq++
	e.seq = rs.seq
	return e
}

// runDiscover follows the exports of the path of the view, from the newest
// 1,000, and gives the traces that they name to the tick.
func (tv *traceView) runDiscover(path, reader string) {
	tv.followOn(tv.ctx, path, reader, maxExports, nil, "the Follow of the exports of this path", func(fl followLine) {
		tv.rs.addPending(tracesOf(fl))
	})
}

// addPending holds the traces of one line of Follow for the next tick. One
// tick takes them all: a tick that took a part could read a trace of that part
// before the view knew the newer ones of the line.
func (rs *realmState) addPending(ids []string) {
	rs.pendMu.Lock()
	defer rs.pendMu.Unlock()
	for _, id := range ids {
		if !rs.pendSet[id] {
			rs.pendSet[id] = true
			rs.pend = append(rs.pend, id)
		}
	}
}

// tracesOf returns the ids of the traces that the spans of a line of Follow
// name, in order. A sender writes the export, so the reads take any shape.
func tracesOf(l followLine) []string {
	if len(l.Export) == 0 {
		return nil
	}
	var export struct {
		ResourceSpans []struct {
			ScopeSpans []struct {
				Spans []struct {
					TraceID string `json:"traceId"`
				} `json:"spans"`
			} `json:"scopeSpans"`
		} `json:"resourceSpans"`
	}
	if json.Unmarshal(l.Export, &export) != nil {
		return nil
	}
	var out []string
	for _, rs := range export.ResourceSpans {
		for _, ss := range rs.ScopeSpans {
			for _, sp := range ss.Spans {
				if id := strings.ToLower(sp.TraceID); rex.IsTraceID(id) && !slices.Contains(out, id) {
					out = append(out, id)
				}
			}
		}
	}
	return out
}

// realmTick runs on each tick of flush, off the application's goroutine: the
// traces that exports named since the last tick are read once, and the view
// that waits to start looks whether it may.
func (tv *traceView) realmTick() {
	rs := tv.rs
	rs.pendMu.Lock()
	ids := rs.pend
	rs.pend, rs.pendSet = nil, map[string]bool{}
	rs.pendMu.Unlock()
	if len(ids) == 0 && !rs.starting.Load() {
		return
	}
	tv.queueOnly(func() {
		for _, id := range ids {
			rs.get(id).need = true
		}
		tv.kick()
		tv.settle()
	})
}

// kick starts the reads that wait, the newest trace first, at most maxReads
// at once.
func (tv *traceView) kick() {
	rs := tv.rs
	var waiting []*entry
	for _, e := range rs.entries {
		if e.need && !e.reading {
			waiting = append(waiting, e)
		}
	}
	slices.SortFunc(waiting, func(a, b *entry) int { return b.seq - a.seq })
	for _, e := range waiting {
		if rs.inflight >= maxReads || tv.reader == "" || rs.path == "" {
			return
		}
		e.need, e.reading = false, true
		rs.inflight++
		go func(reader, path, id string) {
			spans, _, err := tv.readTrace(reader, id, path, maxTraceSpans)
			if tv.ctx.Err() != nil {
				return
			}
			tv.queue(func() { tv.entryRead(id, spans, err) })
		}(tv.reader, rs.path, e.id)
	}
}

// entryRead takes a read of a trace. A trace that the service no longer
// holds, which reads as no span, leaves the view.
func (tv *traceView) entryRead(id string, spans []readapi.Span, err error) {
	rs := tv.rs
	rs.inflight--
	e, ok := rs.entries[id]
	fresh := ok && !e.have
	if ok {
		// The next read of the lists asks for a failed trace again.
		e.reading, e.failed = false, err != nil
	}
	tv.err = ""
	switch {
	case err != nil:
		tv.err = err.Error()
	case !ok:
	case len(spans) == 0:
		delete(rs.entries, id)
	default:
		e.take(spans)
	}
	tv.kick()
	tv.rebuildRealm(fresh)
	tv.settle()
}

// take shows the spans of a read: the line, the count, and the spans when the
// trace is unfolded.
func (e *entry) take(spans []readapi.Span) {
	t := buildForest([]tracePart{{e.id, spans}})
	// The line is the first task, and else the first span.
	var life, any *tspan
	for _, s := range t.spans {
		if any == nil || s.start.Before(any.start) {
			any = s
		}
		if s.isLife() && (life == nil || s.start.Before(life.start)) {
			life = s
		}
	}
	head := cmp.Or(life, any)
	e.have, e.open, e.others, e.othersErr = true, false, 0, false
	e.headKey, e.start = head.key, head.start
	for _, s := range t.spans {
		e.open = e.open || s.open
		if s != head && !s.collapsed() {
			e.others++
			e.othersErr = e.othersErr || s.err
		}
	}
	for _, r := range spans {
		if (spanKey{e.id, r.Path, r.Speaker, r.SpanID}) == head.key {
			e.head = r
			break
		}
	}
	e.spans = nil
	if e.unfolded {
		e.spans = spans
	}
}

// rebuildRealm makes the tree from the lines of the folded traces and the
// spans of the unfolded, the oldest first. A selection on the last line moves
// to a new last line when follow says that a new trace came: a trace that the
// person unfolded has more lines, and none of them is newer.
func (tv *traceView) rebuildRealm(follow bool) {
	rs := tv.rs
	var have []*entry
	for _, e := range rs.entries {
		if e.have {
			have = append(have, e)
		}
	}
	var total int
	tv.tr, total = rs.forest(have)
	tv.count, tv.at, tv.read = total, time.Now(), len(have) > 0
	tv.rebuildAt(follow && tv.follow)
	tv.finishFollows()
}

// forest makes the tree of the traces that have a read, the oldest first, and
// counts their spans: a folded trace has its line, with the count of the rest.
func (rs *realmState) forest(have []*entry) (*tree, int) {
	slices.SortFunc(have, func(a, b *entry) int {
		if c := a.start.Compare(b.start); c != 0 {
			return c
		}
		return a.seq - b.seq
	})
	var parts []tracePart
	total := 0
	for _, e := range have {
		if e.unfolded && e.spans != nil {
			parts = append(parts, tracePart{e.id, e.spans})
			total += len(e.spans)
		} else {
			parts = append(parts, tracePart{e.id, []readapi.Span{e.head}})
			total += 1 + e.others
		}
	}
	t := buildForest(parts)
	clear(rs.byHead)
	for _, e := range have {
		rs.byHead[e.headKey] = e
		if !e.unfolded || e.spans == nil {
			if s := t.byKey[e.headKey]; s != nil {
				s.extra, s.extraErr = e.others, e.othersErr
			}
		}
	}
	return t, total
}

// unfoldEntry shows the first picture of the folded trace whose line is s, and
// does nothing for another line.
func (rs *realmState) unfoldEntry(tv *traceView, s *tspan) {
	if e := rs.byHead[s.key]; e != nil && !e.unfolded {
		rs.starting.Store(false)
		e.unfolded, e.need = true, true
		tv.kick()
	}
}

// foldEntry folds the unfolded trace whose line is s to its one line, when s
// is the first line of that trace, and says whether it did.
func (rs *realmState) foldEntry(tv *traceView, s *tspan) bool {
	e := rs.byHead[s.key]
	if e == nil || !e.unfolded {
		return false
	}
	rs.starting.Store(false)
	e.unfolded, e.spans = false, nil
	tv.rebuildRealm(false)
	return true
}

// settle shows the tasks of the one trace of a view that holds one, when the
// view has read the traces that its first Follow named and no more come. The
// person who used Right or Left before that has the last word.
func (tv *traceView) settle() {
	rs := tv.rs
	if !rs.starting.Load() || !rs.listed || time.Since(rs.lastNew) < 3*drawEvery || rs.inflight > 0 {
		return
	}
	var only *entry
	for _, e := range rs.entries {
		if e.need || !e.have {
			return
		}
		only = e
	}
	switch {
	case only == nil:
	case len(rs.entries) > 1:
		rs.starting.Store(false)
	case !only.unfolded:
		only.unfolded, only.need = true, true
		tv.kick()
	case only.spans != nil:
		rs.starting.Store(false)
		if n := len(tv.lines); n > 0 {
			tv.picked, tv.hasPick = tv.lines[n-1].s.key, true
			tv.rebuild()
		}
	}
}

// realmStatus says how many traces the view cut and how many it holds.
func (tv *traceView) realmStatus() (cut, count string) {
	rs := tv.rs
	switch n := len(rs.entries); {
	case len(rs.evicted) > 0:
		return fmt.Sprintf("newest %d of %d traces", n, n+len(rs.evicted)), ""
	case n == 1:
		return "", "1 trace"
	case n > 0:
		return "", fmt.Sprintf("%d traces", n)
	}
	return "", ""
}

// followOn follows the traces of path until ctx ends. A Follow that ends
// starts again after a wait, from the cursor of its last line: the wait
// doubles from retryFirst to retryMost, and is retryFirst again after a
// Follow that gave a line or lived longer than its wait. The first Follow
// asks for the newest last exports when last is above 0, and the oldest that
// the store keeps otherwise. subject names the Follow in the line of status. sem, when it is not nil, bounds the calls that
// run at once.
func (d *traceData) followOn(ctx context.Context, path, reader string, last int, sem chan struct{}, subject string, each func(followLine)) {
	cursor, wait := "", retryFirst
	for {
		if sem != nil {
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
		}
		got, began := false, time.Now()
		ask := 0
		if cursor == "" {
			ask = last
		}
		err := d.c.follow(d.ctx, reader, path, cursor, ask, false, func(fl followLine) {
			if fl.Cursor != "" {
				cursor = fl.Cursor
			}
			got = got || len(fl.Export) > 0
			each(fl)
		})
		if sem != nil {
			<-sem
		}
		if ctx.Err() != nil {
			return
		}
		if got || time.Since(began) > wait {
			wait = retryFirst
		}
		what := subject + " ended"
		if !errors.Is(err, io.EOF) {
			what = subject + " failed: " + err.Error()
		}
		what += "; it starts again in " + wait.String()
		d.queue(func() { d.followErr = what; d.showStatus() })
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		d.queue(func() { d.followErr = ""; d.showStatus() })
		wait = min(2*wait, retryMost)
	}
}
