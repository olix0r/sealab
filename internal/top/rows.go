package top

import (
	"cmp"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/rivo/tview"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// The rows of a view as JSON. The rows come from the tree and from the
// functions that write the lines of the screen, so the screen and the rows
// say the same. A row holds what its senders wrote, as text: the encoder
// escapes it.

// Members are what a span says of itself, in a row and in its detail. Each
// member is left out when it is empty, false or 0.
type Members struct {
	TraceID    string `json:"trace_id,omitempty"`
	SpanID     string `json:"span_id,omitempty"`
	Name       string `json:"name,omitempty"`
	Start      string `json:"start,omitempty"`
	DurationNS int64  `json:"duration_ns,omitempty"`
	Open       bool   `json:"open,omitempty"`
	Error      bool   `json:"error,omitempty"`
	Task       string `json:"task,omitempty"`
	Label      string `json:"label,omitempty"`
	Realm      string `json:"realm,omitempty"`
	Tool       string `json:"tool,omitempty"`
	Command    string `json:"command,omitempty"`
	// Connect is the text of the line of the span of a connection.
	Connect string `json:"connect,omitempty"`
}

// Row is a row of the first picture of a view: how deep it stands, what its
// span says of itself, and what the fold of its line hides. The row of
// repeats has the members of the first of them, with the total time of those
// that ended in duration_ns, their count, and the longest time. The row of a
// chain has the members of its first span and the count of its levels.
type Row struct {
	Depth int `json:"depth"`
	Members
	Hidden      int   `json:"hidden,omitempty"`
	HiddenError bool  `json:"hidden_error,omitempty"`
	Count       int   `json:"count,omitempty"`
	LongestNS   int64 `json:"longest_ns,omitempty"`
	Levels      int   `json:"levels,omitempty"`
}

// Rows is the first picture of a view as rows, in the order of the screen.
// Omitted counts the rows of the picture that it leaves out, which are older
// than the rows that it has. Cut says that the view holds a part of its traces
// or of its spans.
type Rows struct {
	Spans   []Row `json:"spans"`
	Omitted int   `json:"omitted,omitempty"`
	Cut     bool  `json:"cut,omitempty"`
}

// defaultRows is how many rows a reading has when its caller names no number:
// an agent pays for each row with its context, and a task that runs for a day
// has thousands.
const defaultRows = 200

// Error is a read that failed, with the code of the service's answer.
type Error struct{ Code, Message string }

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// failed returns the error of a read: the code of the service's answer, and
// else unavailable.
func failed(err error) error {
	var e *callError
	if errors.As(err, &e) {
		return &Error{cmp.Or(e.code, "internal"), e.text}
	}
	return &Error{"unavailable", err.Error()}
}

// rowReader is a view that reads once, with no screen and no wait.
type rowReader struct {
	*traceView
	// followed holds the paths whose exports the reading read.
	followed map[string]bool
	mu       sync.Mutex
	// keep says that a read of exports keeps the spans of the exports.
	keep bool
	// last is how many of the newest rows the reading has.
	last int
}

// newRowReader reads the lists for the view of the trace id.
func newRowReader(ctx context.Context, socket, id string) (*rowReader, *snapshot, error) {
	tv := newTraceView(ctx, tview.NewApplication(), newClient(socket), nil, rex.View{ID: id}, nil)
	snap, err := tv.c.lists(ctx, time.Now())
	if err != nil {
		return nil, nil, failed(err)
	}
	if snap.reader == "" {
		return nil, nil, &Error{"unavailable", snap.noReader("the socket")}
	}
	tv.reader = snap.reader
	return &rowReader{traceView: tv, followed: map[string]bool{}}, snap, nil
}

// ReadRows reads the first picture of the view v once, as rows: a trace
// (with v.Span, the span and the rows below it), a task, a realm or the host.
// It gives the newest last rows, or defaultRows when last is 0, and the rows
// above the first of them.
func ReadRows(ctx context.Context, socket string, v rex.View, last int) (*Rows, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	id := strings.ToLower(v.ID)
	switch v.Kind {
	case rex.Trace:
		return traceRows(ctx, socket, id, strings.ToLower(v.Span), last)
	case rex.Task:
		return taskRows(ctx, socket, id, last)
	case rex.Realm, rex.Host:
		return realmRows(ctx, socket, v, last)
	}
	return nil, &Error{"invalid_argument", "there are no rows of the view " + string(v.Kind)}
}

func traceRows(ctx context.Context, socket, id, seek string, last int) (*Rows, error) {
	rd, _, err := newRowReader(ctx, socket, id)
	if err != nil {
		return nil, err
	}
	rd.last = last
	if err := rd.readTraces(); err != nil {
		return nil, err
	}
	if len(rd.tr.spans) == 0 {
		return nil, &Error{"not_found", "the caller can read no span of the trace " + id}
	}
	if seek == "" {
		rd.lines = rd.tr.lines(nil)
		return rd.rows(rd.cut)
	}
	// The row of the span, and below it the rows that Right on its line gives.
	// A call that started one task has no line: its task has.
	i := slices.IndexFunc(rd.tr.spans, func(s *tspan) bool { return s.key.id == seek })
	if i < 0 {
		return nil, &Error{"not_found", "the trace " + id + " holds no span " + seek}
	}
	s := rd.tr.spans[i].through()
	below := *rd.tr
	below.roots = []*tspan{s}
	rd.lines = below.lines(map[spanKey]bool{s.key: true})
	return rd.rows(rd.cut)
}

func taskRows(ctx context.Context, socket, id string, last int) (*Rows, error) {
	rd, snap, err := newRowReader(ctx, socket, id)
	if err != nil {
		return nil, err
	}
	rd.last = last
	newObjTree(rd.traceView, &taskSubject{id: id})
	// The exports of the task's path name the traces that the lists do not.
	path, _, err := rd.taskPlan(id, snap)
	if err != nil {
		return nil, &Error{"not_found", err.Error()}
	}
	if err := rd.readExports(ctx, path, 0, true, nil); err != nil {
		return nil, err
	}
	if err := rd.readTraces(); err != nil {
		return nil, err
	}
	rd.lines = rd.tr.opening(rd.tr.lines(nil), rd.unfold, nil)
	return rd.rows(rd.cut)
}

func realmRows(ctx context.Context, socket string, v rex.View, last int) (*Rows, error) {
	rd, snap, err := newRowReader(ctx, socket, v.ID)
	if err != nil {
		return nil, err
	}
	rd.last = last
	var subj subject = rootSubject{}
	if v.Kind == rex.Realm {
		subj = &realmSubject{id: v.ID}
	}
	newObjTree(rd.traceView, subj)
	sub := subj.(lined)
	rd.takeLists(snap)
	rd.reader = snap.reader
	line, ok := sub.line(snap)
	if !ok {
		return nil, &Error{"not_found", "the lists do not hold this " + sub.word()}
	}
	if line.path == "" {
		return &Rows{Spans: []Row{}}, nil
	}
	// The traces of the tasks that run, and those that the newest exports
	// name: the newest last, and at most maxTraces of them. A trace that runs
	// stays.
	ids := runningTraces(snap, line.path)
	var named []string
	err = rd.readExports(ctx, line.path, maxExports, false, func(fl followLine) {
		for _, id := range tracesOf(fl) {
			named = append(slices.DeleteFunc(named, func(n string) bool { return n == id }), id)
		}
	})
	if err != nil {
		return nil, err
	}
	cut := false
	for i := len(named) - 1; i >= 0; i-- {
		switch {
		case slices.Contains(ids, named[i]):
		case len(ids) < maxTraces:
			ids = append(ids, named[i])
		default:
			cut = true
		}
	}
	reads, err := rd.readEach(line.path, ids)
	if err != nil {
		return nil, err
	}
	var have []*entry
	for i, r := range reads {
		cut = cut || r.more
		if len(r.spans) > 0 {
			have = append(have, &entry{id: r.id, seq: i + 1, unfolded: len(reads) == 1})
			have[len(have)-1].take(r.spans)
		}
	}
	rd.tr, _ = rd.rs.forest(have)
	rd.lines = rd.tr.lines(nil)
	return rd.rows(cut)
}

// runningTraces returns the traces of the tasks that run at or below path.
func runningTraces(snap *snapshot, path string) []string {
	traces := map[string]string{}
	for _, t := range snap.tasks {
		traces[t.ID] = strings.ToLower(t.TraceID)
	}
	var out []string
	for _, l := range snap.lines(nil) {
		if id := traces[l.name]; l.kind == taskLine && !l.ended() && rex.IsTraceID(id) && at(l.path, path) && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// traceSpans is the spans of one trace that a rowReader read.
type traceSpans struct {
	id    string
	spans []readapi.Span
	// more says that the trace has more spans than the read holds.
	more bool
}

// readEach reads the traces at the path, at most maxReads at once, and
// returns them in the order of ids. A read that fails fails the whole.
func (rd *rowReader) readEach(path string, ids []string) ([]traceSpans, error) {
	out := make([]traceSpans, len(ids))
	errs := make([]error, len(ids))
	sem := make(chan struct{}, maxReads)
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			spans, more, err := rd.readTrace(rd.reader, id, path, maxTraceSpans)
			out[i], errs[i] = traceSpans{id, spans, more}, err
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, failed(err)
		}
	}
	return out, nil
}

// readTraces reads the lists and the trace or the traces of the view, and
// takes them.
func (rd *rowReader) readTraces() error {
	r := rd.readOnce()
	if r.err != nil {
		return failed(r.err)
	}
	rd.take(r)
	return nil
}

// readExports reads the exports of the path once: the call of Follow has
// once, and last when it is above 0. With attrs it keeps the attributes of
// the spans, and each, when it is not nil, sees each line.
func (rd *rowReader) readExports(ctx context.Context, path string, last int, attrs bool, each func(followLine)) error {
	rd.mu.Lock()
	rd.followed[path] = true
	rd.mu.Unlock()
	err := rd.c.follow(ctx, rd.reader, path, "", last, true, func(fl followLine) {
		if attrs {
			infos, traces := attrsOf(fl, rd.accept, rd.keep)
			rd.mu.Lock()
			for k, a := range infos {
				if _, ok := rd.attrs[k]; ok || len(rd.attrs) < maxTraceSpans {
					rd.attrs[k] = a
				}
			}
			rd.mu.Unlock()
			if rd.onTraces != nil {
				rd.onTraces(traces)
			}
		}
		if each != nil {
			each(fl)
		}
	})
	if err != nil && !errors.Is(err, io.EOF) {
		return failed(err)
	}
	return nil
}

// readAttrs reads the exports of each task's path that a line of the picture
// is of and that no read has read, and no more: a line that is the life of a
// task needs none, and the path of a realm or of "/" is no task's.
func (rd *rowReader) readAttrs(ctx context.Context) error {
	var paths []string
	for _, l := range rd.lines {
		p := l.s.key.path
		if !l.s.isLife() && rd.taskPath(p) && !rd.followed[p] && !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}
	return rd.readPaths(ctx, paths)
}

// readPaths reads the exports of the paths, at most maxFollows at once.
func (rd *rowReader) readPaths(ctx context.Context, paths []string) error {
	errs := make([]error, len(paths))
	sem := make(chan struct{}, maxFollows)
	var wg sync.WaitGroup
	for i, p := range paths {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			errs[i] = rd.readExports(ctx, p, 0, true, nil)
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

// newest returns the last n lines, and before them the lines above the first
// of them, so that the depths still make a tree. It counts the lines that it
// leaves out.
func newest(lines []tline, n int) ([]tline, int) {
	first := len(lines) - n
	if first <= 0 {
		return lines, 0
	}
	var above []tline
	for i := lines[first].up; i >= 0; i = lines[i].up {
		above = append(above, lines[i])
	}
	slices.Reverse(above)
	return append(above, lines[first:]...), first - len(above)
}

// rows reads what the newest lines need, and writes them as rows.
func (rd *rowReader) rows(cut bool) (*Rows, error) {
	var omitted int
	rd.lines, omitted = newest(rd.lines, cmp.Or(rd.last, defaultRows))
	// The rows of a realm are its tasks, and need no attributes.
	if rd.kind != realmKind {
		if err := rd.readAttrs(rd.ctx); err != nil {
			return nil, err
		}
	}
	out := &Rows{Spans: make([]Row, 0, len(rd.lines)), Omitted: omitted, Cut: cut}
	for _, l := range rd.lines {
		out.Spans = append(out.Spans, rd.rowOf(l))
	}
	return out, nil
}

// rowOf writes the row of a line.
func (rd *rowReader) rowOf(l tline) Row {
	r := Row{Depth: l.depth, Members: rd.membersOf(l.s), Hidden: l.hidden, HiddenError: l.hiddenErr}
	if g := l.group; g != nil {
		r.Count, r.LongestNS, r.DurationNS, r.Open = len(g.members), int64(g.longest), int64(g.total), g.open
	}
	if len(l.chain) > 1 {
		r.Levels = len(l.chain)
	}
	return r
}

// membersOf writes what a span says of itself.
func (rd *rowReader) membersOf(s *tspan) Members {
	r := Members{TraceID: s.key.trace, SpanID: s.key.id, Name: s.name, Open: s.open, Error: s.err}
	if !s.start.IsZero() {
		r.Start = s.start.UTC().Format(time.RFC3339Nano)
	}
	if !s.open {
		r.DurationNS = int64(s.dur)
	}
	if s.isLife() {
		r.Task = taskID(s)
		// A reader gives these to another command, so they have no cut.
		r.Label = clip(rd.labelOf(s), maxText)
		r.Realm = clip(rd.realmName(s), maxText)
	}
	r.Tool, r.Command = rd.attrs[s.key].toolText()
	if _, _, ok := s.connect(); ok {
		r.Connect = clip(s.title(), maxText)
	}
	return r
}

// SpanOut is the answer of ReadSpan.
type SpanOut struct {
	Span SpanDetail `json:"span"`
}

// SpanDetail is all that one span holds: the members of a row but its depth
// and its counts, and its path, its ids, its attributes, its events and its
// links.
type SpanDetail struct {
	Members
	Path         string `json:"path,omitempty"`
	Speaker      string `json:"speaker,omitempty"`
	ParentSpanID string `json:"parent_span_id,omitempty"`
	Kind         string `json:"kind,omitempty"`
	Status       string `json:"status,omitempty"`
	// StatusMessage is what the sender said of the status, as of an error.
	StatusMessage string            `json:"status_message,omitempty"`
	Attributes    map[string]string `json:"attributes,omitempty"`
	Events        []EventOut        `json:"events,omitempty"`
	Links         []LinkOut         `json:"links,omitempty"`
	// AttributesGone says that the store no longer holds the export of the
	// span, and Cut that a list of the span has more items than the object
	// holds.
	AttributesGone bool `json:"attributes_gone,omitempty"`
	Cut            bool `json:"cut,omitempty"`
}

// EventOut is an event of a span.
type EventOut struct {
	Time       string            `json:"time,omitempty"`
	Name       string            `json:"name,omitempty"`
	Attributes map[string]string `json:"attributes,omitempty"`
}

// LinkOut is a link of a span.
type LinkOut struct {
	TraceID string `json:"trace_id,omitempty"`
	SpanID  string `json:"span_id,omitempty"`
}

// ReadSpan reads the detail of the first span of the id in the trace.
func ReadSpan(ctx context.Context, socket, trace, span string) (*SpanOut, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	trace, span = strings.ToLower(trace), strings.ToLower(span)
	rd, _, err := newRowReader(ctx, socket, trace)
	if err != nil {
		return nil, err
	}
	rd.keep = true
	if err := rd.readTraces(); err != nil {
		return nil, err
	}
	i := slices.IndexFunc(rd.tr.spans, func(s *tspan) bool { return s.key.id == span })
	if i < 0 {
		return nil, &Error{"not_found", "the caller can read no span " + span + " in the trace " + trace}
	}
	s := rd.tr.spans[i]
	if rd.taskPath(s.key.path) {
		if err := rd.readExports(ctx, s.key.path, 0, true, nil); err != nil {
			return nil, err
		}
	}
	a, hasAttrs := rd.attrs[s.key]
	doc := a.doc
	if !hasAttrs {
		doc = rd.docOf(s)
	}
	d := SpanDetail{Members: rd.membersOf(s), Path: s.key.path, Speaker: s.key.speaker}
	d.ParentSpanID = clip(valueText(doc["parentSpanId"]), maxText)
	d.Kind = clip(valueText(doc["kind"]), maxText)
	if st, ok := doc["status"].(map[string]any); ok {
		d.Status = clip(valueText(st["code"]), maxText)
		d.StatusMessage = clip(valueText(st["message"]), maxText)
	}
	d.Attributes, d.Cut = attributesOut(doc["attributes"])
	if events, ok := doc["events"].([]any); ok {
		d.Cut = d.Cut || len(events) > maxItems
		for _, e := range events[:min(len(events), maxItems)] {
			ev, _ := e.(map[string]any)
			out := EventOut{Name: clip(valueText(ev["name"]), maxText)}
			if n, ok := nanos(ev["timeUnixNano"]); ok {
				out.Time = time.Unix(0, n).UTC().Format(time.RFC3339Nano)
			}
			var cut bool
			out.Attributes, cut = attributesOut(ev["attributes"])
			d.Cut = d.Cut || cut
			d.Events = append(d.Events, out)
		}
	}
	if links, ok := doc["links"].([]any); ok {
		d.Cut = d.Cut || len(links) > maxItems
		for _, l := range links[:min(len(links), maxItems)] {
			link, _ := l.(map[string]any)
			d.Links = append(d.Links, LinkOut{clip(valueText(link["traceId"]), maxText), clip(valueText(link["spanId"]), maxText)})
		}
	}
	// A task that runs may still send its export, and a task that ended
	// sends none.
	d.AttributesGone = !hasAttrs && s.key.speaker != speakerServer && rd.taskPath(s.key.path) && rd.taskEnded(s.key.path)
	return &SpanOut{d}, nil
}

// attributesOut writes the attributes of OTLP's JSON as an object of texts,
// the first maxItems of them, and says that it left some out.
func attributesOut(v any) (map[string]string, bool) {
	list, _ := v.([]any)
	var out map[string]string
	for _, a := range list[:min(len(list), maxItems)] {
		m, _ := a.(map[string]any)
		key, _ := m["key"].(string)
		if out == nil {
			out = map[string]string{}
		}
		out[clip(key, maxText)] = clip(anyValue(m["value"]), maxText)
	}
	return out, len(list) > maxItems
}

// clip cuts text to at most max bytes, at the start of a character, and ends
// a text that it cut with "…".
func clip(text string, max int) string {
	if len(text) <= max {
		return text
	}
	n := max - len("…")
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n] + "…"
}
