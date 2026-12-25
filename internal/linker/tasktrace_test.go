package linker

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/service"
)

// traceRig is a Linker whose log the test reads, with a service of the host
// that gives the headers of each call to seen, and a realm dev that holds
// that service and starts tasks.
type traceRig struct {
	fr   *fakeRunner
	l    *Linker
	dir  string
	log  *syncBuffer
	seen chan http.Header
	// got takes the Linker's exports of spans, when the rig has a
	// telemetry service, and spans holds each span that a test has read
	// from it, by its id, with the path of its export.
	got   chan sent
	spans map[string]readSpan
	// logs takes the Linker's exports of logs, when the rig has a
	// telemetry service.
	logs chan sent
	// more is one more change of the Linker's configuration, or nil.
	more func(*Config)
}

// readSpan is one span of the Linker's, with the path of its export.
type readSpan struct {
	path string
	span map[string]any
}

const seesService = "test.Sees"

func newTraceRig(t *testing.T, realm string) *traceRig {
	t.Helper()
	return newTraceRigWith(t, realm, nil)
}

// newTraceRigWith is newTraceRig with a telemetry service that gives each
// export to got. A test that names one reads it: a full channel holds the
// Linker's sender.
func newTraceRigWith(t *testing.T, realm string, got chan sent) *traceRig {
	t.Helper()
	return newTraceRigMore(t, realm, got, nil)
}

// newTraceRigMore is newTraceRigWith, with more as one more change of the
// Linker's configuration, at each start of the Linker.
func newTraceRigMore(t *testing.T, realm string, got chan sent, more func(*Config)) *traceRig {
	t.Helper()
	g := &traceRig{fr: newFakeRunner(), log: &syncBuffer{}, seen: make(chan http.Header, 16), got: got, spans: map[string]readSpan{}, more: more}
	if got != nil {
		g.logs = make(chan sent, 64)
	}
	g.l, g.dir = newTestLinker(t, g.fr, g.mod)
	if realm == "" {
		realm = `{"name":"dev","bind":["` + RealmService + `","` + TaskService + `","` + seesService + `"]}`
	}
	newNamed(t, rootCaller(g.l), realm)
	return g
}

func (g *traceRig) mod(c *Config) {
	if g.more != nil {
		g.more(c)
	}
	c.Log = slog.New(slog.NewJSONHandler(g.log, nil))
	c.Services.(*fakeHost).put(seesService, seeing(g.seen, `{}`))
	if g.got != nil {
		c.Services.(*fakeHost).put(host.TelemetryWriteName, telemetryStandInLogs(g.got, g.logs, http.StatusOK))
	}
}

// spanOf waits for the Linker's span with the id, and returns it.
func (g *traceRig) spanOf(t *testing.T, id string) readSpan {
	t.Helper()
	for {
		if sp, ok := g.spans[id]; ok {
			return sp
		}
		e := next(t, g.got)
		for _, sp := range e.spans {
			spanID, _ := sp["spanId"].(string)
			g.spans[spanID] = readSpan{path: e.path, span: sp}
		}
	}
}

// lineWhere waits for the last line of a call that is as want says, and
// returns it.
func (g *traceRig) lineWhere(t *testing.T, what string, want func(map[string]any) bool) map[string]any {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if found := g.linesWhere(want); len(found) > 0 {
			return found[len(found)-1]
		}
		if time.Now().After(deadline) {
			t.Fatalf("the log has no line of %s: %s", what, g.log.String())
		}
	}
}

// linesWhere returns each line of a call that is as want says.
func (g *traceRig) linesWhere(want func(map[string]any) bool) (found []map[string]any) {
	for raw := range strings.SplitSeq(strings.TrimSpace(g.log.String()), "\n") {
		var line map[string]any
		if json.Unmarshal([]byte(raw), &line) == nil && line["msg"] == "call" && want(line) {
			found = append(found, line)
		}
	}
	return found
}

// wantBy checks that the line of a call and the Linker's span of it say
// that by chose the trace, and that the span is of path, in trace, below
// parent.
func (g *traceRig) wantBy(t *testing.T, what string, line map[string]any, by, path, trace, parent string) {
	t.Helper()
	if lineBy, _ := line["trace_by"].(string); lineBy != by || line["trace_id"] != trace || (parent != "" && line["parent_span_id"] != parent) {
		t.Errorf("%s: the line is %v, want trace_by %s in the trace %s below %q", what, line, by, trace, parent)
	}
	if _, has := line["parent_span_id"]; parent == "" && has {
		t.Errorf("%s: the line names a parent: %v", what, line)
	}
	id, _ := line["span_id"].(string)
	sp := g.spanOf(t, id)
	parentOf, _ := sp.span["parentSpanId"].(string)
	if attr(sp.span, service.TraceByAttr) != by || sp.path != path || sp.span["traceId"] != trace || parentOf != parent {
		t.Errorf("%s: the span is %v of %s, want %s %s of %s, in the trace %s below %q", what, sp.span, sp.path, service.TraceByAttr, by, path, trace, parent)
	}
}

// spawn starts a task in dev as the root, with the header of a trace
// context when traceparent is not empty, and returns its id and the trace
// context of its environment.
func (g *traceRig) spawn(t *testing.T, traceparent, body string) (string, service.TraceParent) {
	t.Helper()
	var h http.Header
	if traceparent != "" {
		h = http.Header{"Traceparent": {traceparent}}
	}
	env := spawnWith(t, g.l, g.fr, h, body)
	starts := g.fr.started()
	tp, _ := service.ParseTraceParent([]string{env[service.TraceEnv]})
	return starts[len(starts)-1].ID, tp
}

// call makes one call of the service from the task id, with extra as its
// headers, and returns the trace context that the service got, its trace
// state, and the line of the call.
func (g *traceRig) call(t *testing.T, id, endpoint, extra string) (service.TraceParent, []string, map[string]any) {
	t.Helper()
	raw := "POST /" + seesService + "/" + endpoint + " HTTP/1.1\r\nHost: sealab\r\n" + extra + "Content-Length: 2\r\n\r\n{}"
	if got := exchange(t, socketOf(g.dir, id), raw, 1, "POST"); len(got) != 1 || got[0].status != http.StatusOK {
		t.Fatalf("the call answers %v, want 200", statuses(got))
	}
	h := <-g.seen
	tp, ok := service.ParseTraceParent(h.Values(service.TraceHeader))
	if !ok {
		t.Fatalf("the service got the trace context %q, want one valid value", h.Values(service.TraceHeader))
	}
	return tp, h.Values(service.TraceStateHeader), g.line(t, endpoint)
}

// line waits for the line of the call of endpoint, and returns it.
func (g *traceRig) line(t *testing.T, endpoint string) map[string]any {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		for raw := range strings.SplitSeq(strings.TrimSpace(g.log.String()), "\n") {
			var line map[string]any
			if json.Unmarshal([]byte(raw), &line) == nil && line["msg"] == "call" && line["endpoint"] == endpoint {
				return line
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the log has no line of a call of %s: %s", endpoint, g.log.String())
		}
	}
}

// wantIn checks that a call is in the trace of start, below its span: the
// service got the trace, with a span of the Linker's own, and the line says
// the same.
func wantIn(t *testing.T, what string, tp service.TraceParent, line map[string]any, start service.TraceParent) {
	t.Helper()
	if tp.TraceID != start.TraceID || tp.Flags != start.Flags || tp.SpanID == start.SpanID {
		t.Errorf("%s: the service got %+v, want the trace and the flags of %+v with a span of the Linker's own", what, tp, start)
	}
	if line["trace_id"] != start.TraceID || line["span_id"] != tp.SpanID || line["parent_span_id"] != start.SpanID {
		t.Errorf("%s: the line is %v, want the trace %s, the span %s and the parent %s", what, line, start.TraceID, tp.SpanID, start.SpanID)
	}
}

// A call of a task that brings no trace context of its own is in the trace
// of its task, below the span of the task's life, which is below the span
// of the call that started the task. A call that brings a valid context
// keeps it.
func TestACallWithNoTraceContextIsInTheTraceOfItsTask(t *testing.T) {
	g := newTraceRig(t, "")
	id, start := g.spawn(t, "00-"+clientTrace+"-"+clientSpan+"-01", `{"realm":"dev","image":"img"}`)
	if trace, parent, span := g.lifeOf(t, id); start.TraceID != clientTrace || trace != clientTrace || parent != g.line(t, "Spawn")["span_id"] || start.SpanID != span {
		t.Fatalf("the task has %+v, and its record the trace %s below %s with the span %s of its life: want the trace of the call that started it, the life below the span of that call's line, and the task's programs below the life", start, trace, parent, span)
	}
	// A trace state with no trace context speaks of no trace of the call,
	// so it does not pass.
	tp, state, line := g.call(t, id, "One", "tracestate: vendor=x\r\n")
	wantIn(t, "a call with no context", tp, line, start)
	if len(state) != 0 {
		t.Errorf("the service got the trace state %q beside a trace that the client did not name", state)
	}
	again, state, line := g.call(t, id, "Two", "traceparent: junk\r\ntracestate: vendor=x\r\n")
	wantIn(t, "a call with a context that is not valid", again, line, start)
	if again.SpanID == tp.SpanID {
		t.Errorf("two calls have the one span %s", tp.SpanID)
	}
	if len(state) != 0 {
		t.Errorf("the service got the trace state %q beside a context that is not valid", state)
	}
	const other, otherSpan = "33333333333333333333333333333333", "4444444444444444"
	// Two contexts are none, as for a caller with no trace.
	valid := "traceparent: 00-" + other + "-" + otherSpan + "-00\r\n"
	twice, state, line := g.call(t, id, "Twice", valid+valid+"tracestate: vendor=x\r\n")
	wantIn(t, "a call with two contexts", twice, line, start)
	if len(state) != 0 {
		t.Errorf("the service got the trace state %q beside two contexts", state)
	}
	// A context that the client also names in Connection is still the
	// client's own.
	named, _, line := g.call(t, id, "Named", "Connection: traceparent\r\n"+valid)
	wantIn(t, "a call with a context that Connection names", named, line, service.TraceParent{TraceID: other, SpanID: otherSpan, Flags: "00"})
	own, state, line := g.call(t, id, "Three", "traceparent: 00-"+other+"-"+otherSpan+"-00\r\ntracestate: vendor=x\r\n")
	wantIn(t, "a call with a context of its own", own, line, service.TraceParent{TraceID: other, SpanID: otherSpan, Flags: "00"})
	if len(state) != 1 || state[0] != "vendor=x" {
		t.Errorf("the service got the trace state %q beside the client's own trace, want the client's", state)
	}

	// A task that a call with no context started is in the trace that the
	// Linker started for that call.
	id, fresh := g.spawn(t, "", `{"realm":"dev","image":"img"}`)
	if fresh.TraceID == "" || fresh.TraceID == clientTrace {
		t.Fatalf("the second task has %+v, want a new trace", fresh)
	}
	tp, _, line = g.call(t, id, "Four", "")
	wantIn(t, "a call of a task that a call with no context started", tp, line, fresh)

	// The root is no task: each call of it with no context starts a trace.
	seen := map[any]bool{}
	for range 2 {
		do(g.l.Root(), "POST", "/"+seesService+"/Root", `{}`)
		h := <-g.seen
		tp, _ := service.ParseTraceParent(h.Values(service.TraceHeader))
		if tp.TraceID == "" || seen[tp.TraceID] || tp.TraceID == fresh.TraceID || tp.TraceID == clientTrace {
			t.Fatalf("a call of the root has the trace %q, want a new one at each call", tp.TraceID)
		}
		seen[tp.TraceID] = true
	}
	if _, has := g.line(t, "Root")["parent_span_id"]; has {
		t.Errorf("the line of a call of the root names a parent: %v", g.line(t, "Root"))
	}
}

// A task that a task starts with no trace context is in the trace of that
// task, so a tree of tasks is one trace.
func TestATaskThatATaskStartsIsInItsTrace(t *testing.T) {
	g := newTraceRig(t, "")
	parent, start := g.spawn(t, "", `{"realm":"dev","image":"img"}`)
	out := callOK(t, socketCaller(socketOf(g.dir, parent)), taskSvc+"/Spawn", `{"image":"img","label":"below"}`)
	child, _ := out["id"].(string)
	below, ok := service.ParseTraceParent([]string{startedEnv(t, g.fr)[service.TraceEnv]})
	if !ok || below.TraceID != start.TraceID {
		t.Fatalf("the task below has %+v, want the trace %s of the task that started it", below, start.TraceID)
	}
	spawn := g.lineWhere(t, "the Spawn of "+child, func(l map[string]any) bool { return l["endpoint"] == "Spawn" && l["realm"] == parent })
	if _, belowParent, belowSpan := g.lifeOf(t, child); spawn["span_id"] != belowParent || below.SpanID != belowSpan || spawn["parent_span_id"] != start.SpanID {
		t.Fatalf("the line of the Spawn is %v, want the span %s that the life of the task below is below, below the span %s; and the task below has %+v, want the span %s of its life", spawn, belowParent, start.SpanID, below, belowSpan)
	}
	tp, _, line := g.call(t, child, "Below", "")
	wantIn(t, "a call of the task below", tp, line, below)
}

// The trace of a task is the trace context of its environment. A maker that
// names TRACEPARENT, in the realm's environment or in the task's own, chose
// the trace of the task, and a call with no context is in that trace. A
// value that is no trace context names no trace: the task is then in the
// trace of the call that started it.
func TestTheTraceOfATaskIsTheTraceContextOfItsEnvironment(t *testing.T) {
	const own = "00-11111111111111111111111111111111-2222222222222222-01"
	chosen, _ := service.ParseTraceParent([]string{own})
	g := newTraceRig(t, `{"name":"dev","bind":["`+seesService+`"],"env":{"TRACEPARENT":"`+own+`"}}`)
	id, got := g.spawn(t, "00-"+clientTrace+"-"+clientSpan+"-01", `{"realm":"dev","image":"img"}`)
	if want := g.under(t, id, chosen); got != want {
		t.Fatalf("the task has %+v, want the trace of its realm's environment below the span of its life: %+v", got, want)
	}
	tp, _, line := g.call(t, id, "Realm", "")
	wantIn(t, "a call of a task whose realm names the variable", tp, line, got)
	if line["trace_by"] != service.TraceByMaker {
		t.Errorf("a call of a task whose realm names the variable has the word %v, want %s", line["trace_by"], service.TraceByMaker)
	}
	// A program that sends the task's own TRACEPARENT, as the CLI and the
	// module for Python do, is in the same place, with the same word.
	tp, _, line = g.call(t, id, "Sent", "traceparent: "+got.String()+"\r\n")
	wantIn(t, "a call that sends the TRACEPARENT of its task", tp, line, got)
	if line["trace_by"] != service.TraceByMaker {
		t.Errorf("a call that sends the TRACEPARENT of its task has the word %v, want %s", line["trace_by"], service.TraceByMaker)
	}

	const mine = "00-55555555555555555555555555555555-6666666666666666-00"
	id, got = g.spawn(t, "", `{"realm":"dev","image":"img","env":{"TRACEPARENT":"`+mine+`"}}`)
	if want := g.under(t, id, service.TraceParent{TraceID: "55555555555555555555555555555555", SpanID: "6666666666666666", Flags: "00"}); got != want {
		t.Fatalf("the task has %+v, want the trace of its own env below the span of its life: %+v", got, want)
	}
	tp, _, line = g.call(t, id, "Own", "")
	wantIn(t, "a call of a task whose own env names the variable", tp, line, got)
	// Show gives the env as the task's maker gave it.
	shown := callOK(t, rootCaller(g.l), taskSvc+"/Show", `{"task":"`+id+`"}`)
	if env, _ := shown["env"].(map[string]any); env[service.TraceEnv] != mine {
		t.Errorf("Show gives the env %v, want the maker's value %s", shown["env"], mine)
	}

	id, _ = g.spawn(t, "00-"+clientTrace+"-"+clientSpan+"-01", `{"realm":"dev","image":"img","env":{"TRACEPARENT":"junk"}}`)
	if env := startedEnv(t, g.fr); env[service.TraceEnv] != "junk" {
		t.Fatalf("the task has %s %q, want the value that its caller gave", service.TraceEnv, env[service.TraceEnv])
	}
	var spawn map[string]any
	for raw := range strings.SplitSeq(strings.TrimSpace(g.log.String()), "\n") {
		var line map[string]any
		if json.Unmarshal([]byte(raw), &line) == nil && line["endpoint"] == "Spawn" {
			spawn = line
		}
	}
	span, _ := spawn["span_id"].(string)
	tp, _, line = g.call(t, id, "Junk", "")
	wantIn(t, "a call of a task whose env names no trace context", tp, line, g.under(t, id, service.TraceParent{TraceID: clientTrace, SpanID: span, Flags: "01"}))

	// An empty value is a value: the task keeps it, and it names no trace.
	id, _ = g.spawn(t, "", `{"realm":"dev","image":"img","env":{"TRACEPARENT":""}}`)
	if value, named := startedEnv(t, g.fr)[service.TraceEnv]; !named || value != "" {
		t.Fatalf("the task has %s %q, named %v, want the empty value that its caller gave", service.TraceEnv, value, named)
	}
	shown = callOK(t, rootCaller(g.l), taskSvc+"/Show", `{"task":"`+id+`"}`)
	trace, _ := shown["trace_id"].(string)
	if len(trace) != 32 || trace == clientTrace {
		t.Fatalf("Show gives the trace %q of a task whose env names an empty value, want the new trace of its Spawn", trace)
	}
	tp, _, line = g.call(t, id, "Empty", "")
	if tp.TraceID != trace || line["trace_id"] != trace || line["parent_span_id"] == nil {
		t.Errorf("a call of that task has %+v and the line %v, want the trace %s below the span of the Spawn", tp, line, trace)
	}
}

// The trace of a task is in its record, so it holds over a restart of the
// Linker, and List and Show give its id. A task whose record holds no
// trace, as one that an earlier Linker started, has none: each call of it
// with no context starts a trace, and List and Show give no id.
func TestTheTraceOfATaskHoldsOverARestartAndListAndShowGiveIt(t *testing.T) {
	g := newTraceRig(t, "")
	id, start := g.spawn(t, "", `{"realm":"dev","image":"img"}`)
	spawnSpan, _ := g.line(t, "Spawn")["span_id"].(string)
	shows := func(l *Linker, want string) {
		t.Helper()
		shown := callOK(t, rootCaller(l), taskSvc+"/Show", `{"task":"`+id+`"}`)
		if got, _ := shown["trace_id"].(string); got != want {
			t.Errorf("Show gives the trace %q, want %q: %v", got, want, shown)
		}
		tasks, _ := callOK(t, rootCaller(l), taskSvc+"/List", `{}`)["tasks"].([]any)
		if len(tasks) != 1 {
			t.Fatalf("List gives %v, want the one task", tasks)
		}
		listed, _ := tasks[0].(map[string]any)
		if got, _ := listed["trace_id"].(string); got != want {
			t.Errorf("List gives the trace %q, want %q: %v", got, want, listed)
		}
	}
	shows(g.l, start.TraceID)
	if err := g.l.Close(); err != nil {
		t.Fatal(err)
	}
	l2 := relink(t, g.fr, g.l, g.mod)
	shows(l2, start.TraceID)
	tp, _, line := g.call(t, id, "After", "")
	wantIn(t, "a call after a restart", tp, line, start)

	// The record of a task that an earlier Linker started holds no trace,
	// and a record can hold a value that is no trace context. Either task
	// is restored, and has no trace.
	last := l2
	for _, value := range []any{"junk", nil} {
		if err := last.Close(); err != nil {
			t.Fatal(err)
		}
		path := last.recordPath(id)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var rec map[string]any
		if err := json.Unmarshal(data, &rec); err != nil {
			t.Fatal(err)
		}
		if value == nil {
			delete(rec, "trace")
		} else {
			// The record holds the trace context of the call that
			// started the task, whole, and the span of the life.
			want := service.TraceParent{TraceID: start.TraceID, SpanID: spawnSpan, Flags: start.Flags}
			if rec["trace"] != want.String() || rec["span"] != start.SpanID {
				t.Fatalf("the record holds the trace %v and the span %v, want %s, and the span %s that the task's programs are below", rec["trace"], rec["span"], want, start.SpanID)
			}
			rec["trace"] = value
		}
		if data, err = json.Marshal(rec); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		last = relink(t, g.fr, last, g.mod)
		shows(last, "")
		endpoint := fmt.Sprintf("Record%v", value != nil)
		tp, _, line = g.call(t, id, endpoint, "")
		if _, has := line["parent_span_id"]; has || tp.TraceID == start.TraceID || line["trace_id"] != tp.TraceID {
			t.Errorf("a call of a task whose record holds the trace %v has %+v and the line %v, want a new trace with no parent", value, tp, line)
		}
	}
}

// Wait and the status frame of Run give the trace of the task, as Show and
// List do, and the end of a task keeps the trace in its record.
func TestWaitAndTheStatusFrameOfRunGiveTheTraceOfTheTask(t *testing.T) {
	g := newTraceRig(t, "")
	id, start := g.spawn(t, "", `{"realm":"dev","image":"img"}`)
	if got := callOK(t, rootCaller(g.l), taskSvc+"/Wait", `{"task":"`+id+`"}`); got["trace_id"] != start.TraceID {
		t.Errorf("Wait gives the trace %v, want %s", got["trace_id"], start.TraceID)
	}
	// The task runs a task in the foreground, with no trace context: the
	// task below is in the trace of its caller.
	resp := runCall(t, socketOf(g.dir, id), strings.NewReader(runBody))
	child := resp.Header.Get(TaskHeader)
	if resp.StatusCode != http.StatusOK || child == "" {
		t.Fatalf("answer %d, headers %v", resp.StatusCode, resp.Header)
	}
	w := g.fr.pipe(t, child)
	endRun(g.fr, child, "exited", ptr(0))
	endFrames(t, w)
	var status map[string]any
	for status == nil {
		kind, payload, err := service.ReadFrame(resp.Body)
		if err != nil {
			t.Fatalf("the answer of Run ends with %v before a status frame", err)
		}
		if kind == service.FrameStatus {
			if err := json.Unmarshal(payload, &status); err != nil {
				t.Fatal(err)
			}
		}
	}
	io.Copy(io.Discard, resp.Body)
	if status["trace_id"] != start.TraceID {
		t.Errorf("the status frame of Run gives the trace %v, want %s, the trace of the task that ran it", status["trace_id"], start.TraceID)
	}
	// The end of the task below wrote its record again.
	if shown := callOK(t, socketCaller(socketOf(g.dir, id)), taskSvc+"/Show", `{"task":"`+child+`"}`); shown["trace_id"] != start.TraceID || shown["state"] != "exited" {
		t.Errorf("Show of the task that ended gives %v, want it exited, with the trace %s", shown, start.TraceID)
	}
}

// pathOf returns the path of the task id.
func (g *traceRig) pathOf(t *testing.T, id string) string {
	t.Helper()
	g.l.mu.Lock()
	defer g.l.mu.Unlock()
	c := g.l.realms[id]
	if c == nil {
		t.Fatalf("no task %s", id)
	}
	return c.path.String()
}

// spawnFrom starts a task as the task id, with no realm named and with
// extra as the headers of the call, and returns the new task's id and the
// line of the Spawn.
func (g *traceRig) spawnFrom(t *testing.T, id, extra string) (string, map[string]any) {
	t.Helper()
	const body = `{"image":"img"}`
	raw := "POST " + taskSvc + "/Spawn HTTP/1.1\r\nHost: sealab\r\n" + extra + "Content-Length: " + fmt.Sprint(len(body)) + "\r\n\r\n" + body
	spawns := func(l map[string]any) bool { return l["endpoint"] == "Spawn" && l["realm"] == id }
	before := len(g.linesWhere(spawns))
	got := exchange(t, socketOf(g.dir, id), raw, 1, "POST")
	if len(got) != 1 || got[0].status != http.StatusOK {
		t.Fatalf("the Spawn answers %v, want 200", statuses(got))
	}
	var out struct{ ID string }
	if err := json.Unmarshal([]byte(got[0].body), &out); err != nil || out.ID == "" {
		t.Fatalf("the Spawn answers %q: %v", got[0].body, err)
	}
	// The line of a call can come after its answer, and an earlier Spawn of
	// id has a line too: wait for one line more than the log held.
	waitFor(t, func() bool { return len(g.linesWhere(spawns)) > before })
	return out.ID, g.linesWhere(spawns)[before]
}

// rewriteRecord stops the Linker, changes the record of the task id, and
// starts the Linker again.
func (g *traceRig) rewriteRecord(t *testing.T, id string, change func(rec map[string]any)) {
	t.Helper()
	if err := g.l.Close(); err != nil {
		t.Fatal(err)
	}
	path := g.l.recordPath(id)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rec map[string]any
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	change(rec)
	if data, err = json.Marshal(rec); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	g.l = relink(t, g.fr, g.l, g.mod)
}

// The line of a call and the Linker's span of it say who chose the trace
// that the call is in: the Linker, which started it; a client, with a trace
// context of its own; or a maker, with the TRACEPARENT of a task's
// environment. The word is of the trace, so it goes down with the trace: a
// task that a call starts has the word of that call, and the Linker's word
// stands only on a chain with no claim in it.
func TestTheLineAndTheSpanOfACallSayWhoChoseItsTrace(t *testing.T) {
	g := newTraceRigWith(t, "", make(chan sent, 64))
	pathOf := func(id string) string {
		t.Helper()
		return g.pathOf(t, id)
	}
	spawnLine := func(caller string) map[string]any {
		t.Helper()
		return g.lineWhere(t, "a Spawn of "+caller, func(l map[string]any) bool { return l["endpoint"] == "Spawn" && l["realm"] == caller })
	}
	call := func(id, endpoint, extra string) map[string]any {
		t.Helper()
		_, _, line := g.call(t, id, endpoint, extra)
		return line
	}
	spawnFrom := func(id, extra string) (string, map[string]any) {
		t.Helper()
		return g.spawnFrom(t, id, extra)
	}
	const span = "7777777777777777"

	// The Linker starts the trace of a Spawn with no context. The task is
	// in that trace, and so is a task that it starts with no context: the
	// chain has no claim in it.
	t1, a := g.spawn(t, "", `{"realm":"dev","image":"img"}`)
	g.wantBy(t, "a Spawn of the root with no context", spawnLine(RootRealm), service.TraceByLinker, "/", a.TraceID, "")
	g.wantBy(t, "a call with no context", call(t1, "Plain", ""), service.TraceByLinker, pathOf(t1), a.TraceID, a.SpanID)
	kid, kidSpawn := spawnFrom(t1, "")
	g.wantBy(t, "a Spawn with no context by a task of a trace of the Linker's", kidSpawn, service.TraceByLinker, pathOf(t1), a.TraceID, a.SpanID)
	g.wantBy(t, "a call of the task that it started", call(kid, "Kid", ""), service.TraceByLinker, pathOf(kid), a.TraceID, g.spanBelow(t, kid, fmt.Sprint(kidSpawn["span_id"])))
	// A context that names the trace of the caller's own task chooses a
	// parent and no trace, so the word of the task's trace stands.
	g.wantBy(t, "a call with a context in its task's own trace", call(t1, "Own", "traceparent: 00-"+a.TraceID+"-"+span+"-01\r\n"), service.TraceByLinker, pathOf(t1), a.TraceID, span)
	// The line of a call that the Linker refuses has the word too.
	exchange(t, socketOf(g.dir, t1), "POST /test.Absent/Refused HTTP/1.1\r\nHost: sealab\r\nContent-Length: 2\r\n\r\n{}", 1, "POST")
	if refused := g.line(t, "Refused"); refused["status"] != float64(http.StatusNotFound) || refused["trace_by"] != service.TraceByLinker || refused["trace_id"] != a.TraceID {
		t.Errorf("the line of a refused call is %v, want 404 with trace_by %s in the trace %s", refused, service.TraceByLinker, a.TraceID)
	}

	// A client names the trace of a Spawn with a context, and the task
	// that the Spawn starts is in a trace that a client chose.
	t2, b := g.spawn(t, "00-"+clientTrace+"-"+clientSpan+"-01", `{"realm":"dev","image":"img"}`)
	g.wantBy(t, "a Spawn of the root with a context", spawnLine(RootRealm), service.TraceByClient, "/", clientTrace, clientSpan)
	g.wantBy(t, "a call of a task that a client's Spawn started", call(t2, "Second", ""), service.TraceByClient, pathOf(t2), clientTrace, b.SpanID)
	// A task that learns the trace of another task, and sends it, has a
	// span in that trace which says that a client chose it, with the
	// task's own path. A task that it starts with that context is in the
	// trace of the other task, and each of its calls says the same: the
	// Spawn that holds the claim can be a span that a reader cannot read.
	g.wantBy(t, "a call that names the trace of another task", call(t1, "Claims", "traceparent: "+b.String()+"\r\n"), service.TraceByClient, pathOf(t1), clientTrace, b.SpanID)
	t3, claimed := spawnFrom(t1, "traceparent: "+b.String()+"\r\n")
	g.wantBy(t, "a Spawn that names the trace of another task", claimed, service.TraceByClient, pathOf(t1), clientTrace, b.SpanID)
	g.wantBy(t, "a call of the task that such a Spawn started", call(t3, "Third", ""), service.TraceByClient, pathOf(t3), clientTrace, g.spanBelow(t, t3, fmt.Sprint(claimed["span_id"])))
	// The word of the task stands, and no word of the Linker's takes its
	// place: a context in the trace that a client chose for the task does
	// not make the trace the Linker's.
	g.wantBy(t, "a call of that task with a context in its own trace", call(t3, "ThirdOwn", "traceparent: 00-"+clientTrace+"-"+span+"-01\r\n"), service.TraceByClient, pathOf(t3), clientTrace, span)

	// A maker names the trace of a task in the task's own env. The Spawn
	// itself is in a trace that the Linker started.
	const own = "00-11111111111111111111111111111111-2222222222222222-01"
	x, _ := service.ParseTraceParent([]string{own})
	m, _ := g.spawn(t, "", `{"realm":"dev","image":"img","env":{"TRACEPARENT":"`+own+`"}}`)
	made := spawnLine(RootRealm)
	if made["trace_id"] == x.TraceID || made["trace_id"] == a.TraceID {
		t.Errorf("the Spawn of a task whose env names a trace is in the trace %v, want a new one", made["trace_id"])
	}
	g.wantBy(t, "the Spawn of a task whose env names a trace", made, service.TraceByLinker, "/", fmt.Sprint(made["trace_id"]), "")
	g.wantBy(t, "a call of a task whose env names a trace", call(m, "Made", ""), service.TraceByMaker, pathOf(m), x.TraceID, g.spanBelow(t, m, x.SpanID))
	g.wantBy(t, "a call of that task with a context in its own trace", call(m, "MadeOwn", "traceparent: 00-"+x.TraceID+"-"+span+"-01\r\n"), service.TraceByMaker, pathOf(m), x.TraceID, span)
	// A task that such a task starts with no context is in the maker's
	// trace too, below the Spawn.
	below, spawn := spawnFrom(m, "")
	g.wantBy(t, "a Spawn by a task whose env names a trace", spawn, service.TraceByMaker, pathOf(m), x.TraceID, g.span(t, m))
	g.wantBy(t, "a call of the task that it started", call(below, "Below", ""), service.TraceByMaker, pathOf(below), x.TraceID, g.spanBelow(t, below, fmt.Sprint(spawn["span_id"])))

	// A realm's maker names the trace of each task of the realm.
	newNamed(t, rootCaller(g.l), `{"name":"made","bind":["`+seesService+`"],"env":{"TRACEPARENT":"`+own+`"}}`)
	r, _ := g.spawn(t, "", `{"realm":"made","image":"img"}`)
	g.wantBy(t, "a call of a task whose realm names a trace", call(r, "Realm", ""), service.TraceByMaker, pathOf(r), x.TraceID, g.spanBelow(t, r, x.SpanID))

	// A value that is no trace context names no trace, so the task has
	// the trace of its Spawn, which the Linker started.
	j, _ := g.spawn(t, "", `{"realm":"dev","image":"img","env":{"TRACEPARENT":"junk"}}`)
	started := spawnLine(RootRealm)
	g.wantBy(t, "a call of a task whose env names no trace context", call(j, "Junk", ""), service.TraceByLinker, pathOf(j), fmt.Sprint(started["trace_id"]), g.spanBelow(t, j, fmt.Sprint(started["span_id"])))

	// The record holds the word of the trace of each task.
	if err := g.l.Close(); err != nil {
		t.Fatal(err)
	}
	g.l = relink(t, g.fr, g.l, g.mod)
	g.wantBy(t, "after a restart, a call of a task of the Linker's trace", call(t1, "PlainAgain", ""), service.TraceByLinker, pathOf(t1), a.TraceID, a.SpanID)
	g.wantBy(t, "after a restart, a call of a task of a client's trace", call(t3, "ThirdAgain", ""), service.TraceByClient, pathOf(t3), clientTrace, g.spanBelow(t, t3, fmt.Sprint(claimed["span_id"])))
	g.wantBy(t, "after a restart, a call of a task of a maker's trace", call(m, "MadeAgain", ""), service.TraceByMaker, pathOf(m), x.TraceID, g.spanBelow(t, m, x.SpanID))
	g.wantBy(t, "after a restart, a call of the task that it started", call(below, "BelowAgain", ""), service.TraceByMaker, pathOf(below), x.TraceID, g.spanBelow(t, below, fmt.Sprint(spawn["span_id"])))

	// A record that holds a trace and no word of it gives no word: the
	// Linker does not know who chose that trace.
	g.rewriteRecord(t, t1, func(rec map[string]any) {
		if rec["trace_by"] != service.TraceByLinker {
			t.Fatalf("the record of a task of the Linker's trace holds trace_by %v, want %s", rec["trace_by"], service.TraceByLinker)
		}
		delete(rec, "trace_by")
	})
	g.wantBy(t, "a call of a task whose record holds no word of its trace", call(t1, "NoWord", ""), "", pathOf(t1), a.TraceID, a.SpanID)
}

// More rows of the rule of who chose a trace: a context in the caller's own
// trace on a Spawn, a context that is none, a chain of two tasks below a
// client's choice, a task that Run starts, and a record whose word or whose
// trace is gone.
func TestTheWordOfATraceInMoreRowsOfItsRule(t *testing.T) {
	g := newTraceRigWith(t, "", make(chan sent, 64))
	call := func(id, endpoint, extra string) map[string]any {
		t.Helper()
		_, _, line := g.call(t, id, endpoint, extra)
		return line
	}
	const span = "7777777777777777"
	t1, a := g.spawn(t, "", `{"realm":"dev","image":"img"}`)
	own := "traceparent: 00-" + a.TraceID + "-" + span + "-01\r\n"

	// A Spawn whose context names the trace of its caller's task chose a
	// parent and no trace, so the task that it starts keeps the word.
	kept, keptSpawn := g.spawnFrom(t, t1, own)
	g.wantBy(t, "a Spawn with a context in its task's own trace", keptSpawn, service.TraceByLinker, g.pathOf(t, t1), a.TraceID, span)
	g.wantBy(t, "a call of the task that it started", call(kept, "Kept", ""), service.TraceByLinker, g.pathOf(t, kept), a.TraceID, g.spanBelow(t, kept, fmt.Sprint(keptSpawn["span_id"])))

	// The name of the header is one in any letter form. A value in upper
	// case is no trace context, so the call is as a call with none.
	g.wantBy(t, "a call with the header's name in upper case", call(t1, "UpperName", "TRACEPARENT: 00-"+clientTrace+"-"+clientSpan+"-01\r\n"), service.TraceByClient, g.pathOf(t, t1), clientTrace, clientSpan)
	g.wantBy(t, "a call with a value in upper case", call(t1, "UpperValue", "traceparent: 00-"+strings.ToUpper(clientTrace)+"-"+strings.ToUpper(clientSpan)+"-01\r\n"), service.TraceByLinker, g.pathOf(t, t1), a.TraceID, a.SpanID)

	// A client's choice holds two tasks down.
	t2, _ := g.spawn(t, "00-"+clientTrace+"-"+clientSpan+"-01", `{"realm":"dev","image":"img"}`)
	one, oneSpawn := g.spawnFrom(t, t2, "")
	two, twoSpawn := g.spawnFrom(t, one, "")
	g.wantBy(t, "a Spawn one task below a client's choice", twoSpawn, service.TraceByClient, g.pathOf(t, one), clientTrace, g.spanBelow(t, one, fmt.Sprint(oneSpawn["span_id"])))
	g.wantBy(t, "a call two tasks below a client's choice", call(two, "Two", ""), service.TraceByClient, g.pathOf(t, two), clientTrace, g.spanBelow(t, two, fmt.Sprint(twoSpawn["span_id"])))

	// A task that Run starts has the word of the Run, as with Spawn.
	resp := runCall(t, socketOf(g.dir, t2), strings.NewReader(runBody))
	ran := resp.Header.Get(TaskHeader)
	if resp.StatusCode != http.StatusOK || ran == "" {
		t.Fatalf("Run answers %d, headers %v", resp.StatusCode, resp.Header)
	}
	w := g.fr.pipe(t, ran)
	_, ranParent, ranSpan := g.lifeOf(t, ran)
	ranLine := call(ran, "Ran", "")
	endRun(g.fr, ran, "exited", ptr(0))
	endFrames(t, w)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	runLine := g.lineWhere(t, "the Run of "+ran, func(l map[string]any) bool { return l["endpoint"] == "Run" && l["realm"] == t2 })
	if runLine["trace_by"] != service.TraceByClient || runLine["trace_id"] != clientTrace {
		t.Errorf("the line of a Run by a task of a client's trace is %v, want trace_by %s in the trace %s", runLine, service.TraceByClient, clientTrace)
	}
	if ranLine["trace_by"] != service.TraceByClient || ranLine["trace_id"] != clientTrace || ranLine["parent_span_id"] != ranSpan || ranParent != runLine["span_id"] {
		t.Errorf("the line of a call of the task that the Run started is %v, and the life of the task is below %s: want trace_by %s in the trace %s below the life %s, which is below the Run %v", ranLine, ranParent, service.TraceByClient, clientTrace, ranSpan, runLine["span_id"])
	}

	// A record whose word is none of the three gives no word, as a
	// record with no word does. A task that such a task starts has none
	// either, with a context in the own trace and with none. A context
	// that names another trace is a client's choice all the same.
	g.rewriteRecord(t, t1, func(rec map[string]any) { rec["trace_by"] = "Linker" })
	g.wantBy(t, "a call of a task whose record holds a word that is none", call(t1, "Damaged", ""), "", g.pathOf(t, t1), a.TraceID, a.SpanID)
	g.wantBy(t, "its call with a context in its own trace", call(t1, "DamagedOwn", own), "", g.pathOf(t, t1), a.TraceID, span)
	g.wantBy(t, "its call with a context of another trace", call(t1, "DamagedOther", "traceparent: 00-"+clientTrace+"-"+clientSpan+"-01\r\n"), service.TraceByClient, g.pathOf(t, t1), clientTrace, clientSpan)
	for i, extra := range []string{"", own} {
		below, spawn := g.spawnFrom(t, t1, extra)
		g.wantBy(t, "a call of a task that a task with no word started", call(below, fmt.Sprint("NoWordBelow", i), ""), "", g.pathOf(t, below), a.TraceID, g.spanBelow(t, below, fmt.Sprint(spawn["span_id"])))
	}

	// A task whose record holds no trace starts a trace at each call
	// with no context, which the Linker chose, and a context of its call
	// is a client's choice.
	g.rewriteRecord(t, t1, func(rec map[string]any) { delete(rec, "trace"); delete(rec, "trace_by") })
	first := call(t1, "NoTrace", "")
	if _, has := first["parent_span_id"]; has || first["trace_by"] != service.TraceByLinker || first["trace_id"] == a.TraceID {
		t.Errorf("the line of a call of a task with no trace is %v, want trace_by %s in a new trace, with no parent", first, service.TraceByLinker)
	}
	g.wantBy(t, "a call with a context, of a task with no trace", call(t1, "NoTraceOwn", own), service.TraceByClient, g.pathOf(t, t1), a.TraceID, span)
}
