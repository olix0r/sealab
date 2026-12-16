package top

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rivo/tview"

	"sealab/internal/telemetry/readapi"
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

	// The fields below are read and written on the application's goroutine
	// alone, but dirty.
	reader string
	// taskAt holds the tasks of the lists by their path, known the ids of
	// the tasks, and labels their labels.
	taskAt map[string]taskInfo
	known  map[string]bool
	labels map[string]string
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

func newTraceData(ctx context.Context, app *tview.Application, c *client, id string) *traceData {
	ctx, cancel := context.WithCancel(ctx)
	return &traceData{ctx: ctx, cancel: cancel, app: app, c: c, every: pollEvery, id: id,
		attrs: map[spanKey]attrInfo{}, missing: map[spanKey]bool{}, follows: map[string]*followState{}, sem: make(chan struct{}, maxFollows)}
}

// start starts the reads.
func (d *traceData) start() {
	go d.flush()
	go d.poll()
}

// take takes a read, and says whether it gave a tree and whether that is the
// first. A read that failed keeps what the view showed, and says the error.
func (d *traceData) take(r traceRead) (first, ok bool) {
	if r.err != nil {
		d.err = r.err.Error()
		return false, false
	}
	d.err = ""
	d.reader = r.snap.reader
	d.takeLists(r.snap)
	d.tr, d.count, d.cut, d.at = buildForest([]tracePart{{d.id, r.spans}}), len(r.spans), r.more, r.at
	first = !d.read
	d.read = true
	d.idle.Store(!d.more())
	return first, true
}

func (d *traceData) queue(f func()) { queueOf(d.ctx, d.app.QueueUpdateDraw, f) }

func (d *traceData) queueOnly(f func()) { queueOf(d.ctx, d.app.QueueUpdate, f) }

// flush draws the tree again, at most each drawEvery, when exports gave
// attributes that the tree does not show.
func (d *traceData) flush() {
	tick := time.NewTicker(drawEvery)
	defer tick.Stop()
	for {
		select {
		case <-d.ctx.Done():
			return
		case <-tick.C:
		}
		if d.dirty.Swap(false) {
			d.queue(d.redraw)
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
		}
	}
}

// readOnce reads the lists, and then the parts of Trace until the last or
// until the trace has maxTraceSpans spans.
func (d *traceData) readOnce() traceRead {
	r := traceRead{at: time.Now()}
	if r.snap, r.err = d.c.lists(d.ctx, r.at); r.err != nil {
		return r
	}
	if r.snap.reader == "" {
		r.err = errors.New("no service of the protocol " + readapi.Protocol + " answers at " + d.c.socket)
		return r
	}
	in := readapi.TraceInput{TraceID: d.id}
	for part := 0; ; part++ {
		var out readapi.TraceOutput
		if r.err = d.c.call(d.ctx, "POST", "/"+r.snap.reader+"/Trace", in, &out); r.err != nil {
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

// takeLists takes the tasks of the lists: their paths, ids and labels.
func (d *traceData) takeLists(snap *snapshot) {
	d.taskAt, d.known, d.labels, d.realmAt = map[string]taskInfo{}, map[string]bool{}, map[string]string{}, map[string]string{}
	realmOf := map[string]string{}
	for _, t := range snap.tasks {
		d.known[t.ID] = true
		d.labels[t.ID] = t.Label
		realmOf[t.ID] = t.Realm
	}
	for _, l := range snap.lines(nil) {
		// The path "/" is a realm's or the host's, or the task's own at a
		// task's socket: the view reads no stream of it.
		switch {
		case l.kind == taskLine && l.path != "" && l.path != "/":
			d.taskAt[l.path] = taskInfo{l.name, l.ended(), realmOf[l.name]}
		case l.kind == realmLine && l.path != "":
			d.realmAt[l.path] = strings.TrimPrefix(l.key, "realm ")
		}
	}
}

// detailOf writes the detail of a span: what Trace says of it, and what its
// task's export says when the view has read it.
func (d *traceData) detailOf(s *tspan) string {
	a, hasAttrs := d.attrs[s.key]
	text := a.detail
	if !hasAttrs {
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
		text = lineOf(s.key.path, "", m).detail
	}
	out := &detail{}
	out.write(text)
	out.field("speaker", s.key.speaker)
	out.field("trace by", s.traceBy)
	if len(s.facts) > 0 {
		out.write("facts\n")
		for _, k := range sortedKeys(s.facts) {
			out.value("  "+oneLine(cutBytes(k, maxText))+" = ", s.facts[k], "  ")
		}
	}
	if d.missing[s.key] {
		out.write("the store no longer holds the attributes of this span\n")
	}
	return out.String()
}

// want starts the read of the attributes of the spans of the path, when the
// path is a task's and no read of it started. A path is a task's when the
// lists hold the task or the tree holds the span of its life: a removed task
// is in the tree alone. It never starts one for the
// path of a realm or for "/": that stream holds every task below it.
func (d *traceData) want(path string) {
	if _, ok := d.follows[path]; ok || d.reader == "" {
		return
	}
	if _, ok := d.taskAt[path]; !ok && d.lifeAt(path) == nil {
		return
	}
	ctx, cancel := context.WithCancel(d.ctx)
	e := &followState{cancel: cancel}
	d.follows[path] = e
	go d.runFollow(ctx, path, d.reader, e)
}

// lifeAt returns the span of a task's life at the path, or nil. The path "/"
// and the empty path are no task's.
func (d *traceData) lifeAt(path string) *tspan {
	if d.tr == nil || path == "" || path == "/" {
		return nil
	}
	for _, s := range d.tr.spans {
		if s.key.path == path && s.isLife() {
			return s
		}
	}
	return nil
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

// runFollow follows the traces of the path, as the stream does: a Follow
// that ends starts again after a wait, from the cursor of its last line. At
// most maxFollows run at once.
func (d *traceData) runFollow(ctx context.Context, path, reader string, e *followState) {
	cursor, wait := "", retryFirst
	for {
		select {
		case d.sem <- struct{}{}:
		case <-ctx.Done():
			return
		}
		got, began := false, time.Now()
		// It asks no last: it needs the attributes of every span of the task.
		err := d.c.follow(ctx, reader, path, cursor, 0, func(fl followLine) {
			if fl.Cursor != "" {
				cursor = fl.Cursor
			}
			infos := attrsOf(fl, d.id)
			got = got || len(infos) > 0
			alive := len(fl.Export) == 0 && !fl.Gone
			d.queueOnly(func() { d.followed(path, e, infos, alive) })
		})
		<-d.sem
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

// followed takes what a line of Follow of the path said. A Follow of a task
// that ended ends when each span of the path that the tree holds has its
// attributes, or at the first line that says that the call lives.
func (d *traceData) followed(path string, e *followState, infos map[spanKey]attrInfo, alive bool) {
	if e.done {
		return
	}
	for k, a := range infos {
		if _, ok := d.attrs[k]; ok || len(d.attrs) < maxTraceSpans {
			d.attrs[k] = a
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
			if _, ok := d.attrs[s.key]; s.key.path == path && !ok {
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

// attrInfo is what an export of a task says of one of its spans.
type attrInfo struct {
	// detail is the span's whole detail, as the stream shows it, cut.
	detail string
	// tool is the value of the attribute that names the tool, and cmd what it
	// ran: the first line of its command, or else of its file, bound to its
	// line.
	tool, cmd string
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
}

// taskInfo is a task of the lists.
type taskInfo struct {
	id    string
	ended bool
	// realm is the name of the task's realm in the lists.
	realm string
}
