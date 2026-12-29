package linker

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	sealabservice "tangled.org/olix0r.net/sealab/service"
)

const (
	// spanQueue is how many spans wait for the telemetry service. A call
	// that finds the queue full sends no span.
	spanQueue = 256
	// spanBatch is the most spans of one export.
	spanBatch = 64
	// tracesEndpoint is the endpoint of the telemetry service that takes
	// spans, and logsEndpoint the one that takes log records.
	tracesEndpoint = "Traces"
	logsEndpoint   = "Logs"
)

var (
	// spanTimeout bounds one export.
	spanTimeout = 5 * time.Second
	// spanReport is the least time between two lines that count the spans
	// which the Linker did not send.
	spanReport = time.Minute
)

// callSpan is the Linker's span of one call: what the line of the call
// holds, and the facts that the service states in its trailer.
type callSpan struct {
	// path is the path of the caller, which the export states.
	path string
	// trace has the trace of the call and the id of this span, and parent
	// is the caller's span, or empty.
	trace  sealabservice.TraceParent
	parent string
	// traceBy says who chose the trace: a value of
	// sealabservice.TraceByAttr, or empty for a call of a task whose
	// record names none. The span then has no such attribute.
	traceBy string
	// service is the name that the caller asked for, and target the name
	// of the host that it reached. A call into a server
	// has a target only when the root binds the name.
	service, target, endpoint string
	status                    int
	aborted                   bool
	// left says that the caller left before an answer began: the call has no
	// status, and did not fail.
	left     bool
	began    time.Time
	duration time.Duration
	up, down int64
	// facts are the facts of the service's trailer, in its order. A list
	// that breaks a rule is dropped whole, and factsDropped says so.
	facts        []sealabservice.Fact
	factsDropped bool
	// life is set for the span of a task's life, which is no span of a
	// call: the members of a call above are then unset.
	life *taskLife
	// connect is set for the span of a connection that the Linker gated:
	// its service, target and status are those of the ask.
	connect *connectSpan
	// start is set, with life, for the record of a task's start: a log
	// record of OTLP with the ids of the span of the task's life, and no
	// span. The span is sent once, at the end: OTLP has no span that is
	// still open, and two exports of one span id are two spans to one
	// receiver and the first to another (docs/notes/observability.md, "A span is
	// work that has ended").
	start bool
}

// connectSpan is what the span of a connection states beside the members of a
// call: the id of the connection, the realm path of the server, and the label
// of the caller.
type connectSpan struct{ id, server, label string }

// connectSpanName is the name of the span of a connection.
const connectSpanName = "sealab.connection"

// connections reports whether the span of a connection is sent: each
// connection that the Linker gates has one, when the host has a telemetry
// service.
func (s *spanSender) connections() bool {
	return s != nil && s.host.Lookup(host.TelemetryWriteName) != nil
}

// connectionSpan returns the span of a connection in the form of OTLP.
func connectionSpan(sp callSpan) map[string]any {
	attrs := []any{}
	if sp.service != "" {
		attrs = append(attrs, strAttr("sealab.service", sp.service))
	}
	if sp.target != "" {
		attrs = append(attrs, strAttr("sealab.host_service", sp.target))
	}
	if sp.connect.server != "" {
		attrs = append(attrs, strAttr("sealab.server.path", sp.connect.server))
	}
	attrs = append(attrs, strAttr("sealab.connection.id", sp.connect.id))
	if sp.connect.label != "" {
		attrs = append(attrs, strAttr("sealab.caller_label", sp.connect.label))
	}
	attrs = append(attrs, numAttr("http.response.status_code", int64(sp.status)))
	if sp.traceBy != "" {
		attrs = append(attrs, strAttr(sealabservice.TraceByAttr, sp.traceBy))
	}
	span := map[string]any{
		"traceId": sp.trace.TraceID,
		"spanId":  sp.trace.SpanID,
		"name":    connectSpanName,
		// SPAN_KIND_SERVER.
		"kind":              2,
		"startTimeUnixNano": strconv.FormatInt(sp.began.UnixNano(), 10),
		"endTimeUnixNano":   strconv.FormatInt(sp.began.Add(sp.duration).UnixNano(), 10),
		"attributes":        attrs,
	}
	if sp.parent != "" {
		span["parentSpanId"] = sp.parent
	}
	if sp.status >= http.StatusInternalServerError {
		span["status"] = map[string]any{"code": 2}
	}
	return span
}

// taskLife is what the span of a task's life states of the task: its label,
// its realm's name, and its end as Show gives it.
type taskLife struct {
	label string
	// realm is the last part of the name of the realm that the task is in,
	// or "" for a task in no realm. The names above it stay out: a task
	// reads its own telemetry.
	realm         string
	state, reason string
	exitCode      *int
}

// lifeSpanName is the name of the span of a task's life, and startEvent the
// name of the event of the record of its start. The telemetry service reads
// both, so they are otlp's.
const (
	lifeSpanName = otlp.TaskSpanName
	startEvent   = otlp.TaskStartedEvent
)

// startOf returns the record of the start of the task c, whose record is rec, or a
// record with no trace for a record that holds no span of a life, which
// addLives sends not.
func startOf(c *child, rec record) callSpan {
	sp := lifeOf(c, rec, rec.StartedAt, nil)
	sp.start = sp.life != nil
	return sp
}

// lifeOf returns the span of the life of the task c, whose record is rec, which
// ended at the time at. end is the Runner's report of the end, or the
// Linker's own answer about it. With a nil end the Linker ended the task
// with a stop: the span says stopped, and no exit status, because the stop
// has not landed when the span is made.
//
// The span has the trace that the record names, the record's Span as its
// id, and the span that the record's Trace names as its parent: the
// Linker's span of the Run or Spawn that started the task, or the span that
// a maker named. It has the path of the task, and not that of the caller
// that started it, so a reader of the task's path reads it.
//
// It returns a span with no trace for a record that holds no span of a
// life, and addLives sends none.
func lifeOf(c *child, rec record, at time.Time, end *runner.Task) callSpan {
	tp, ok := sealabservice.ParseTraceParent([]string{rec.Trace})
	if !ok || !validSpanID(rec.Span) {
		return callSpan{}
	}
	life := &taskLife{state: runner.StateStopped}
	if r := c.inRealm(); r != nil {
		life.realm = r.part
	}
	if rec.Label != nil {
		life.label = *rec.Label
	}
	if end != nil {
		life.state, life.reason, life.exitCode = end.State, end.Reason, end.ExitCode
	}
	by := ""
	switch rec.TraceBy {
	case sealabservice.TraceByLinker, sealabservice.TraceByClient, sealabservice.TraceByMaker:
		by = rec.TraceBy
	}
	return callSpan{
		path:    c.path.String(),
		trace:   sealabservice.TraceParent{TraceID: tp.TraceID, SpanID: rec.Span, Flags: tp.Flags},
		parent:  tp.SpanID,
		traceBy: by,
		began:   rec.StartedAt,
		// A clock that went back gives no span that ends before it starts.
		duration: max(at.Sub(rec.StartedAt), 0),
		life:     life,
	}
}

// validSpanID reports whether id has the form of a span id: 16 hexadecimal
// digits in lower case, not all zeros.
func validSpanID(id string) bool {
	_, ok := sealabservice.ParseTraceParent([]string{"00-" + strings.Repeat("1", 32) + "-" + id + "-01"})
	return ok
}

// failed reports whether the task of the span ended in an error: it failed,
// or the Runner lost it. The exit status does not decide: the Runner gives
// failed for a task that exited with another status than 0, and it gives
// the status of the signal, such as 143, for a task that a stop ended,
// which is no error of the task.
func (t *taskLife) failed() bool {
	return t.state == runner.StateFailed || t.reason == reasonLost
}

// errorType is the value of the convention's error.type for a span that
// failed: one of two words, so that the attribute has few values. lost says
// that the Runner lost the task, and failed that the task failed; the exit
// status is in process.exit.code.
func (t *taskLife) errorType() string {
	if t.reason == reasonLost {
		return reasonLost
	}
	return runner.StateFailed
}

// spanSender sends the Linker's spans, and the records of tasks' starts, to
// the telemetry service of the host, host.TelemetryWriteName, when the host has
// one. A record of a start is in the queue as a span is, and is dropped and
// counted as one; the comments below say span for both.
//
// A call never waits for it. add puts a span in a queue and returns, and one
// goroutine sends what the queue holds. A span that finds the queue full,
// whose export the service does not take, or that waits when the sender
// stops, is dropped and counted: the line of the call in the log stays the
// record of the call. The queue is one for all callers, so a caller that
// fills it makes the spans of the others drop.
//
// The sender calls the service's handler itself, and not through a realm:
// its export is no call of a realm, so it makes no span and no line of a
// call, and the Linker sends on what no caller can state, the speaker.
type spanSender struct {
	host  HostServices
	log   *slog.Logger
	queue chan callSpan
	// dropped counts the spans and the records of starts that were not sent
	// since the last line.
	dropped atomic.Int64
	// said is when the last line of dropped spans was written, and
	// saidFault when the last line of a panic was. The sender's goroutine
	// alone reads and writes them.
	said, saidFault time.Time
	stop            chan struct{}
	done            chan struct{}
}

func newSpanSender(h HostServices, log *slog.Logger) *spanSender {
	s := &spanSender{host: h, log: log, queue: make(chan callSpan, spanQueue), stop: make(chan struct{}), done: make(chan struct{})}
	go s.run()
	return s
}

// NoSpan says that no call of the service at the key target of the root makes
// a span, whoever the caller is: the system's own services but the task
// service, whose Run and Spawn make one, and the intake of the telemetry
// service.
func NoSpan(target string) bool {
	switch target {
	case TelemetryWritePath, RealmPath, ServicePath, VersionPath, VolumePath:
		return true
	}
	return false
}

// wanted reports whether a span of a call to target, at endpoint, is sent.
// root says that the caller is the root: the host's socket. server says that
// the call goes to a server: the span is sent, though target is empty for a
// name that the root does not bind.
//
// Run and Spawn make a span, from every caller: they start a task, and the
// task has that span above its own. A call of an endpoint of a host's
// service makes a span, from the root too. A call of the read service from
// the root makes none: a view that the operator runs polls it, so its reads
// would fill the store that it reads. The target decides, and no name that
// the caller used. A realm's call of the read service makes a span. A call
// of the system's own services makes none, as these are what a view polls
// too. A call of the telemetry service makes none: each export would make a
// span, and that span an export.
func (s *spanSender) wanted(root bool, target string, server bool, endpoint string) bool {
	switch {
	case s == nil, target == "" && !server, endpoint == "", NoSpan(target):
		return false
	case target == TaskPath:
		if endpoint != "Run" && endpoint != "Spawn" {
			return false
		}
	case root && target == TelemetryReadPath:
		return false
	}
	// With no telemetry service on the host, no span is made at all.
	return s.host.Lookup(host.TelemetryWriteName) != nil
}

// addLives queues each span of a task's life, and each record of a task's
// start, when the host has a telemetry service. A span with no trace is
// none. It makes syscalls, so the caller holds no lock.
func (s *spanSender) addLives(lives []callSpan) {
	if s == nil || len(lives) == 0 || s.host.Lookup(host.TelemetryWriteName) == nil {
		return
	}
	for _, sp := range lives {
		if sp.life != nil {
			s.add(sp)
		}
	}
}

// add queues one span, or drops it when the queue is full.
func (s *spanSender) add(sp callSpan) {
	select {
	case s.queue <- sp:
	default:
		s.dropped.Add(1)
	}
}

// close stops the sender. The spans and the records of starts that wait are
// lost, and the last line counts them. One that add queues after that count
// is lost with no count: nothing reads the queue again.
func (s *spanSender) close() {
	close(s.stop)
	<-s.done
}

// report writes the line that counts the dropped spans and records of
// starts, when there are any. The line keeps its message, "spans dropped",
// which a reader of the journal may match. It writes at most one line in
// spanReport, and always when last is set.
func (s *spanSender) report(last bool) {
	n := s.dropped.Load()
	if n == 0 || !last && time.Since(s.said) < spanReport {
		return
	}
	s.dropped.Add(-n)
	s.said = time.Now()
	s.log.LogAttrs(context.Background(), slog.LevelWarn, "spans dropped", slog.Int64("count", n), slog.String("service", host.TelemetryWriteName))
}

func (s *spanSender) run() {
	defer close(s.done)
	// At the stop, the spans of the queue are lost with the Linker.
	defer func() {
		for {
			select {
			case <-s.queue:
				s.dropped.Add(1)
				continue
			default:
			}
			break
		}
		s.report(true)
	}()
	for {
		// A stop comes before a span that waits: an export after the stop
		// would end at once.
		select {
		case <-s.stop:
			return
		default:
		}
		var batch []callSpan
		select {
		case <-s.stop:
			return
		case sp := <-s.queue:
			batch = append(batch, sp)
		}
	more:
		for len(batch) < spanBatch {
			select {
			case sp := <-s.queue:
				batch = append(batch, sp)
			default:
				break more
			}
		}
		// An export states one path, so the spans of each path go apart,
		// in the order in which they came.
		var paths []string
		byPath := map[string][]callSpan{}
		for _, sp := range batch {
			if _, seen := byPath[sp.path]; !seen {
				paths = append(paths, sp.path)
			}
			byPath[sp.path] = append(byPath[sp.path], sp)
		}
		for _, path := range paths {
			var spans, starts []callSpan
			for _, sp := range byPath[path] {
				if sp.start {
					starts = append(starts, sp)
				} else {
					spans = append(spans, sp)
				}
			}
			// The record of a start goes before a span of the same
			// batch: the span of a life that ended at once comes after
			// its start.
			if len(starts) > 0 && !s.send(path, logsEndpoint, recordsOf(starts)) {
				s.dropped.Add(int64(len(starts)))
			}
			if len(spans) > 0 && !s.send(path, tracesEndpoint, exportOf(spans)) {
				s.dropped.Add(int64(len(spans)))
			}
		}
		s.report(false)
	}
}

// send gives the endpoint of the telemetry service one export of one path,
// and reports whether the service took it.
func (s *spanSender) send(path, endpoint string, export map[string]any) (took bool) {
	h := s.host.Lookup(host.TelemetryWriteName)
	if h == nil {
		return false
	}
	body, err := json.Marshal(export)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), spanTimeout)
	defer cancel()
	// The stop of the Linker ends an export that waits.
	go func() {
		select {
		case <-s.stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://sealab/"+host.TelemetryWriteName+"/"+endpoint, bytes.NewReader(body))
	if err != nil {
		return false
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set(sealabservice.ScopeHeader, path)
	r.Header.Set(sealabservice.SpeakerHeader, sealabservice.SpeakerSystem)
	w := &discard{header: http.Header{}}
	// The handler runs in the sender's goroutine, where a panic that goes
	// on ends the Linker, and the Linker does not end because of telemetry.
	// So every panic is one export that failed. A relay that fails after
	// the status panics with http.ErrAbortHandler, which says no more than
	// that. Any other value is a fault, and it has a line with its stack,
	// at most one in spanReport.
	defer func() {
		p := recover()
		if p == nil {
			return
		}
		took = false
		if p != http.ErrAbortHandler && time.Since(s.saidFault) >= spanReport {
			s.saidFault = time.Now()
			s.log.LogAttrs(context.Background(), slog.LevelError, "an export of spans panicked", slog.String("panic", fmt.Sprint(p)), slog.String("stack", string(debug.Stack())), slog.String("service", host.TelemetryWriteName))
		}
	}()
	h.ServeHTTP(w, r)
	return w.status == http.StatusOK
}

// discard is the writer of an answer of which the sender reads the status
// alone.
type discard struct {
	header http.Header
	status int
}

func (d *discard) Header() http.Header { return d.header }

func (d *discard) WriteHeader(status int) {
	if d.status == 0 {
		d.status = status
	}
}

func (d *discard) Write(p []byte) (int, error) {
	d.WriteHeader(http.StatusOK)
	return len(p), nil
}

// strAttr and numAttr are one attribute of OTLP in JSON.
func strAttr(key, value string) map[string]any {
	return map[string]any{"key": key, "value": map[string]any{"stringValue": value}}
}

func numAttr(key string, value int64) map[string]any {
	return map[string]any{"key": key, "value": map[string]any{"intValue": strconv.FormatInt(value, 10)}}
}

// exportOf returns the spans as one export of OTLP in JSON, with one
// resource.
func exportOf(spans []callSpan) map[string]any {
	list := make([]any, 0, len(spans))
	for _, sp := range spans {
		if sp.life != nil {
			list = append(list, lifeSpan(sp))
			continue
		}
		if sp.connect != nil {
			list = append(list, connectionSpan(sp))
			continue
		}
		attrs := []any{strAttr("sealab.service", sp.service)}
		if sp.target != "" {
			attrs = append(attrs, strAttr("sealab.host_service", sp.target))
		}
		attrs = append(attrs, strAttr("sealab.endpoint", sp.endpoint))
		if !sp.left {
			attrs = append(attrs, numAttr("http.response.status_code", int64(sp.status)))
		}
		attrs = append(attrs,
			numAttr("sealab.bytes_up", sp.up),
			numAttr("sealab.bytes_down", sp.down),
		)
		if sp.traceBy != "" {
			attrs = append(attrs, strAttr(sealabservice.TraceByAttr, sp.traceBy))
		}
		if sp.left {
			attrs = append(attrs, strAttr("error", clientWentAway))
		}
		for _, f := range sp.facts {
			if n, ok := wholeNumber(f.Value); ok {
				attrs = append(attrs, numAttr(f.Key, n))
			} else {
				attrs = append(attrs, strAttr(f.Key, f.Value))
			}
		}
		if sp.factsDropped {
			attrs = append(attrs, map[string]any{"key": "sealab.facts_dropped", "value": map[string]any{"boolValue": true}})
		}
		span := map[string]any{
			"traceId": sp.trace.TraceID,
			"spanId":  sp.trace.SpanID,
			"name":    sp.name(),
			// The Linker serves the call of the task: SPAN_KIND_SERVER.
			"kind":              2,
			"startTimeUnixNano": strconv.FormatInt(sp.began.UnixNano(), 10),
			"endTimeUnixNano":   strconv.FormatInt(sp.began.Add(sp.duration).UnixNano(), 10),
			"attributes":        attrs,
		}
		if sp.parent != "" {
			span["parentSpanId"] = sp.parent
		}
		// An answer of a service that failed and a call that was cut are
		// errors of the call. A refusal of the caller's own fault is none, and
		// neither is a call that the caller left before an answer began.
		if !sp.left && (sp.aborted || sp.status >= http.StatusInternalServerError) {
			span["status"] = map[string]any{"code": 2}
		}
		list = append(list, span)
	}
	return map[string]any{"resourceSpans": []any{map[string]any{
		"resource":   map[string]any{"attributes": []any{strAttr("service.name", "sealab-linker")}},
		"scopeSpans": []any{map[string]any{"scope": map[string]any{"name": "sealab.linker"}, "spans": list}},
	}}}
}

// wholeNumber reads v as a whole number of an int64: digits only, and no
// leading zero unless v is "0". Any other value is a word.
func wholeNumber(v string) (int64, bool) {
	if v == "" || v[0] == '0' && len(v) > 1 {
		return 0, false
	}
	for i := range len(v) {
		if v[i] < '0' || v[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(v, 10, 64)
	return n, err == nil
}

// recordsOf returns the records of tasks' starts as one export of OTLP logs
// in JSON, with the resource and the scope of exportOf. A record is an event
// of the time of the start, with the ids of the span of the task's life, the
// task's label, its realm's name and the word of its trace.
func recordsOf(starts []callSpan) map[string]any {
	list := make([]any, 0, len(starts))
	for _, sp := range starts {
		attrs := sp.taskAttrs(nil)
		// A log record has no parent: the attribute holds it, so that the
		// store's open row of the span of the life has its place in the
		// trace.
		if sp.parent != "" {
			attrs = append(attrs, strAttr(otlp.ParentSpanAttr, sp.parent))
		}
		at := strconv.FormatInt(sp.began.UnixNano(), 10)
		rec := map[string]any{
			"timeUnixNano":         at,
			"observedTimeUnixNano": at,
			"eventName":            startEvent,
			"severityNumber":       9,
			"severityText":         "INFO",
			"traceId":              sp.trace.TraceID,
			"spanId":               sp.trace.SpanID,
		}
		if len(attrs) > 0 {
			rec["attributes"] = attrs
		}
		list = append(list, rec)
	}
	return map[string]any{"resourceLogs": []any{map[string]any{
		"resource":  map[string]any{"attributes": []any{strAttr("service.name", "sealab-linker")}},
		"scopeLogs": []any{map[string]any{"scope": map[string]any{"name": "sealab.linker"}, "logRecords": list}},
	}}}
}

// taskAttrs returns attrs with the task's label, its realm's name and the word
// of its trace, each when sp has it.
func (sp callSpan) taskAttrs(attrs []any) []any {
	if sp.life.label != "" {
		attrs = append(attrs, strAttr(otlp.TaskLabelAttr, sp.life.label))
	}
	if sp.life.realm != "" {
		attrs = append(attrs, strAttr(otlp.RealmNameAttr, sp.life.realm))
	}
	if sp.traceBy != "" {
		attrs = append(attrs, strAttr(sealabservice.TraceByAttr, sp.traceBy))
	}
	return attrs
}

// lifeSpan returns the span of a task's life in the form of OTLP.
func lifeSpan(sp callSpan) map[string]any {
	attrs := []any{strAttr("sealab.task.state", sp.life.state)}
	if sp.life.exitCode != nil {
		attrs = append(attrs, numAttr("process.exit.code", int64(*sp.life.exitCode)))
	}
	if sp.life.reason != "" {
		attrs = append(attrs, strAttr("sealab.task.reason", sp.life.reason))
	}
	attrs = sp.taskAttrs(attrs)
	span := map[string]any{
		"traceId":      sp.trace.TraceID,
		"spanId":       sp.trace.SpanID,
		"parentSpanId": sp.parent,
		"name":         lifeSpanName,
		// The task is no call: SPAN_KIND_INTERNAL.
		"kind":              1,
		"startTimeUnixNano": strconv.FormatInt(sp.began.UnixNano(), 10),
		"endTimeUnixNano":   strconv.FormatInt(sp.began.Add(sp.duration).UnixNano(), 10),
		"attributes":        attrs,
	}
	if sp.life.failed() {
		span["status"] = map[string]any{"code": 2}
		attrs = append(attrs, strAttr("error.type", sp.life.errorType()))
		span["attributes"] = attrs
	}
	return span
}

// name is the name of the span of a call: the name of the host that it reached,
// or the name that the caller asked for when it reached none, and the endpoint.
func (sp callSpan) name() string { return cmp.Or(sp.target, sp.service) + "/" + sp.endpoint }
