package linker

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// taskSpanName is the name of the span of a task's life.
const taskSpanName = "sealab.task"

// nanos returns the time that a member of a span states.
func nanos(t *testing.T, sp map[string]any, member string) time.Time {
	t.Helper()
	text, _ := sp[member].(string)
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		t.Fatalf("the span %v has the %s %q: %v", sp, member, text, err)
	}
	return time.Unix(0, n)
}

// failedSpan reports whether a span states the status of an error.
func failedSpan(sp map[string]any) bool {
	status, _ := sp["status"].(map[string]any)
	return status["code"] == float64(2)
}

// lifeIDs returns the ids that the record of the task id holds for the span
// of its life: the trace, the span that the life is below, and the span of
// the life.
func lifeIDs(t *testing.T, l *Linker, id string) (trace, parent, span string) {
	t.Helper()
	rec := readRecordMap(t, l, id)
	tp, ok := service.ParseTraceParent([]string{fmt.Sprint(rec["trace"])})
	span, _ = rec["span"].(string)
	if !ok || len(span) != 16 || span == tp.SpanID {
		t.Fatalf("the record of %s is %v, want a trace context, and a span of its life that is another span", id, rec)
	}
	return tp.TraceID, tp.SpanID, span
}

func (g *traceRig) lifeOf(t *testing.T, id string) (trace, parent, span string) {
	t.Helper()
	return lifeIDs(t, g.l, id)
}

// span returns the span of the life of the task id, which the task's calls
// are below.
func (g *traceRig) span(t *testing.T, id string) string {
	t.Helper()
	_, _, span := g.lifeOf(t, id)
	return span
}

// spanBelow returns the span of the life of the task id, and checks that
// the life is below parent.
func (g *traceRig) spanBelow(t *testing.T, id, parent string) string {
	t.Helper()
	_, above, span := g.lifeOf(t, id)
	if above != parent {
		t.Errorf("the life of the task %s is below the span %s, want %s", id, above, parent)
	}
	return span
}

// under returns the trace context that the calls of the task id are below,
// when tp is the trace context of the task: tp, with the span of the life
// of the task in place of its span. It checks that the life is below tp.
func (g *traceRig) under(t *testing.T, id string, tp service.TraceParent) service.TraceParent {
	t.Helper()
	if trace, _, _ := g.lifeOf(t, id); trace != tp.TraceID {
		t.Errorf("the task %s has the trace %s, want %s", id, trace, tp.TraceID)
	}
	tp.SpanID = g.spanBelow(t, id, tp.SpanID)
	return tp
}

// wantLife checks the span of the life of the task id: its path, its ids,
// its name, its end and the word of its trace.
func (g *traceRig) wantLife(t *testing.T, what, id, path, trace, parent, span, state, code, reason, by string, failed bool) map[string]any {
	t.Helper()
	sp := g.spanOf(t, span)
	parentOf, _ := sp.span["parentSpanId"].(string)
	if sp.path != path || sp.span["name"] != taskSpanName || sp.span["traceId"] != trace || parentOf != parent || sp.span["kind"] != float64(1) {
		t.Errorf("%s: the span of the life of %s is %v of %s, want the span %q of %s, of the kind 1, in the trace %s below %s", what, id, sp.span, sp.path, taskSpanName, path, trace, parent)
	}
	// The exit status is the convention's process.exit.code, and a span
	// that states an error has error.type: lost for a task that the Runner
	// lost, and failed for another.
	errType := ""
	if failed {
		errType = "failed"
		if reason == reasonLost {
			errType = "lost"
		}
	}
	if got := [...]string{attr(sp.span, "sealab.task.state"), attr(sp.span, "process.exit.code"), attr(sp.span, "sealab.task.reason"), attr(sp.span, service.TraceByAttr), attr(sp.span, "error.type")}; got != [...]string{state, code, reason, by, errType} || failedSpan(sp.span) != failed {
		t.Errorf("%s: the span of the life of %s states %q, and an error is %v, want %q, and %v", what, id, got, failedSpan(sp.span), [...]string{state, code, reason, by, errType}, failed)
	}
	// The code is an intValue, as the convention's int, and not text.
	if code != "" {
		if v := attrValue(sp.span, "process.exit.code"); len(v) != 1 || v["intValue"] != code {
			t.Errorf("%s: the span of the life of %s has the value %v of process.exit.code, want the intValue %s", what, id, v, code)
		}
	}
	if attr(sp.span, "sealab.task.exit_code") != "" {
		t.Errorf("%s: the span of the life of %s has sealab.task.exit_code, which process.exit.code replaces", what, id)
	}
	return sp.span
}

// A task has a span of its life, which the Linker sends when the task ends.
// The span is of the task's own path, below the Linker's span of the Spawn
// that started the task, and the task's calls and the trace context of its
// environment are below it. So a reader of the task's path reads a span
// that every span of the task is below, and a task that Spawn starts has
// the same form as one that Run starts.
func TestATaskHasASpanOfItsLifeBelowTheSpanOfItsStart(t *testing.T) {
	g := newTraceRigWith(t, "", make(chan sent, 64))
	before := time.Now()
	id, env := g.spawn(t, "", `{"realm":"dev","image":"img","label":"build"}`)
	start := g.lineWhere(t, "the Spawn", func(l map[string]any) bool { return l["endpoint"] == "Spawn" })
	trace, parent, span := g.lifeOf(t, id)
	if trace != start["trace_id"] || parent != start["span_id"] {
		t.Fatalf("the record names the trace %s and the span %s, want those of the Spawn's line %v", trace, parent, start)
	}
	// The task's programs read the span of the life as their parent.
	if env.TraceID != trace || env.SpanID != span {
		t.Fatalf("the task's environment names the trace context %s, want the trace %s and the span of the life %s", env, trace, span)
	}
	// A call of the task is below the span of the life.
	_, _, line := g.call(t, id, "Plain", "")
	g.wantBy(t, "a call of the task", line, service.TraceByLinker, g.pathOf(t, id), trace, span)
	path := g.pathOf(t, id)
	if _, sent := g.spans[span]; sent {
		t.Fatalf("the span of the life of a task that runs is sent: %v", g.spans[span])
	}

	endRun(g.fr, id, "exited", ptr(0))
	reconciled(t, g.l)
	sp := g.wantLife(t, "a task that exited", id, path, trace, parent, span, "exited", "0", "self", service.TraceByLinker, false)
	from, to := nanos(t, sp, "startTimeUnixNano"), nanos(t, sp, "endTimeUnixNano")
	if from.Before(before) || to.Before(from) || to.After(time.Now()) {
		t.Errorf("the span of the life is from %v to %v, want the start of the task, after %v, and its end", from, to, before)
	}
	if attr(sp, "sealab.task.label") != "build" {
		t.Errorf("the span of the life is %v, want the label build", sp)
	}
	// The record's start is the start of the span.
	if rec := readRecordMap(t, g.l, id); fmt.Sprint(rec["started_at"]) != from.UTC().Format(time.RFC3339Nano) {
		t.Errorf("the span starts at %v, and the record at %v", from.UTC().Format(time.RFC3339Nano), rec["started_at"])
	}
}

// The span of a life states how the task ended, as Show does: the state,
// the exit status when the Runner gave one, and the reason. A task that
// failed or that the Runner lost has a span with an error.
func TestTheSpanOfALifeStatesHowTheTaskEnded(t *testing.T) {
	g := newTraceRigWith(t, "", make(chan sent, 256))
	start := func() (id, path, trace, parent, span string) {
		t.Helper()
		id, _ = g.spawn(t, "", `{"realm":"dev","image":"img"}`)
		trace, parent, span = g.lifeOf(t, id)
		return id, g.pathOf(t, id), trace, parent, span
	}
	const by = service.TraceByLinker

	id, path, trace, parent, span := start()
	endRun(g.fr, id, "failed", ptr(3))
	reconciled(t, g.l)
	g.wantLife(t, "a task that failed", id, path, trace, parent, span, "failed", "3", "self", by, true)

	// A task that failed with no exit status states the error with no code.
	id, path, trace, parent, span = start()
	endRun(g.fr, id, "failed", nil)
	reconciled(t, g.l)
	g.wantLife(t, "a task that failed with no exit status", id, path, trace, parent, span, "failed", "", "self", by, true)

	// The Runner gives the exit status of a task that it stopped. A stop
	// is no error of the task, whatever the status.
	id, path, trace, parent, span = start()
	endRun(g.fr, id, "stopped", ptr(143))
	reconciled(t, g.l)
	g.wantLife(t, "a task that the Runner says was stopped, with 143", id, path, trace, parent, span, "stopped", "143", "self", by, false)

	// A Stop ends the task and each task that it started. The Linker
	// states the end that it made: no exit status is known yet.
	id, path, trace, parent, span = start()
	below, spawn := g.spawnFrom(t, id, "")
	belowPath := g.pathOf(t, below)
	belowTrace, belowParent, belowSpan := g.lifeOf(t, below)
	if belowTrace != trace || belowParent != spawn["span_id"] || spawn["parent_span_id"] != span {
		t.Fatalf("the task below has the trace %s below %s, and its Spawn is %v, want the trace %s, below the Spawn, which is below %s", belowTrace, belowParent, spawn, trace, span)
	}
	callOK(t, rootCaller(g.l), taskSvc+"/Stop", `{"task":"`+id+`"}`)
	g.wantLife(t, "a task that a Stop ended", id, path, trace, parent, span, "stopped", "", "", by, false)
	g.wantLife(t, "a task below a task that a Stop ended", below, belowPath, trace, belowParent, belowSpan, "stopped", "", "", by, false)

	// The Runner no longer holds the task.
	id, path, trace, parent, span = start()
	g.fr.forget(id)
	reconciled(t, g.l)
	g.wantLife(t, "a task that the Runner lost", id, path, trace, parent, span, "stopped", "", reasonLost, by, true)

	// A removal of the realm removes a task that runs.
	newNamed(t, rootCaller(g.l), `{"name":"gone","bind":["/`+seesService+`"]}`)
	id, _ = g.spawn(t, "", `{"realm":"gone","image":"img"}`)
	trace, parent, span = g.lifeOf(t, id)
	path = g.pathOf(t, id)
	callOK(t, rootCaller(g.l), realmSvc+"/Remove", `{"realm":"gone"}`)
	g.wantLife(t, "a task that a removal of its realm took", id, path, trace, parent, span, "removed", "", "", by, false)

	// A task that ended has one span: a Remove of it sends none.
	id, path, trace, parent, span = start()
	endRun(g.fr, id, "exited", ptr(0))
	reconciled(t, g.l)
	g.wantLife(t, "a task that exited", id, path, trace, parent, span, "exited", "0", "self", by, false)
	delete(g.spans, span)
	callOK(t, rootCaller(g.l), taskSvc+"/Remove", `{"task":"`+id+`"}`)
	last, _ := g.spawn(t, "", `{"realm":"dev","image":"img"}`)
	_, _, lastSpan := g.lifeOf(t, last)
	endRun(g.fr, last, "exited", ptr(0))
	reconciled(t, g.l)
	// The sender keeps the order of its queue, so a span of the Remove
	// would come before the span of the task that ended after it.
	g.spanOf(t, lastSpan)
	if again, came := g.spans[span]; came {
		t.Errorf("the span of the life of a task that ended came again at its Remove: %v", again.span)
	}
}

// A maker that names a trace context in a task's environment chose the
// parent of the span of the task's life. The task's programs read the
// maker's value, and the Linker's spans of the task's calls are below the
// span of the life.
func TestTheSpanOfALifeIsBelowTheSpanThatAMakerNames(t *testing.T) {
	g := newTraceRigWith(t, "", make(chan sent, 64))
	const own = "00-11111111111111111111111111111111-2222222222222222-01"
	id, env := g.spawn(t, "", `{"realm":"dev","image":"img","env":{"TRACEPARENT":"`+own+`"}}`)
	trace, parent, span := g.lifeOf(t, id)
	if trace != "11111111111111111111111111111111" || parent != "2222222222222222" {
		t.Fatalf("the record names the trace %s and the span %s, want the maker's", trace, parent)
	}
	if env.TraceID != trace || env.SpanID != span || env.Flags != "01" {
		t.Fatalf("the task's environment names %s, want the maker's trace and flags below the span %s of the life", env, span)
	}
	_, _, line := g.call(t, id, "Made", "")
	g.wantBy(t, "a call of the task", line, service.TraceByMaker, g.pathOf(t, id), trace, span)
	path := g.pathOf(t, id)
	endRun(g.fr, id, "exited", ptr(0))
	reconciled(t, g.l)
	g.wantLife(t, "a task whose env names a trace", id, path, trace, parent, span, "exited", "0", "self", service.TraceByMaker, false)
}

// The record holds the span of a life, so a task's calls are below it after
// a restart of the Linker, and a task that ended while no Linker ran has
// its span when the next one starts.
func TestTheSpanOfALifeHoldsOverARestart(t *testing.T) {
	g := newTraceRigWith(t, "", make(chan sent, 64))
	id, _ := g.spawn(t, "", `{"realm":"dev","image":"img"}`)
	trace, parent, span := g.lifeOf(t, id)
	path := g.pathOf(t, id)
	if err := g.l.Close(); err != nil {
		t.Fatal(err)
	}
	g.l = relink(t, g.fr, g.l, g.mod)
	_, _, line := g.call(t, id, "Again", "")
	g.wantBy(t, "a call after a restart", line, service.TraceByLinker, path, trace, span)
	if err := g.l.Close(); err != nil {
		t.Fatal(err)
	}
	endRun(g.fr, id, "exited", ptr(0))
	g.l = relink(t, g.fr, g.l, g.mod)
	g.wantLife(t, "a task that ended while no Linker ran", id, path, trace, parent, span, "exited", "0", "self", service.TraceByLinker, false)
	// The next Linker finds the end in the record, and sends no span.
	if err := g.l.Close(); err != nil {
		t.Fatal(err)
	}
	g.l = relink(t, g.fr, g.l, g.mod)
	other, _ := g.spawn(t, "", `{"realm":"dev","image":"img"}`)
	endRun(g.fr, other, "exited", ptr(0))
	reconciled(t, g.l)
	_, _, otherSpan := g.lifeOf(t, other)
	delete(g.spans, span)
	g.spanOf(t, otherSpan)
	if _, again := g.spans[span]; again {
		t.Errorf("the span of a life came again at the next start")
	}
}

// A task whose record holds no span of its life has none: its calls are
// below the span that its record names, and its end sends no span.
func TestATaskWithNoSpanOfItsLifeInItsRecordHasNone(t *testing.T) {
	g := newTraceRigWith(t, "", make(chan sent, 64))
	id, _ := g.spawn(t, "", `{"realm":"dev","image":"img"}`)
	trace, parent, _ := g.lifeOf(t, id)
	path := g.pathOf(t, id)
	g.rewriteRecord(t, id, func(rec map[string]any) { delete(rec, "span") })
	_, _, line := g.call(t, id, "NoLife", "")
	g.wantBy(t, "a call of a task with no span of its life", line, service.TraceByLinker, path, trace, parent)
	// A value that is no span id is no span.
	for i, damaged := range []string{"XYZ", "ABCDEF0123456789", "0000000000000000"} {
		g.rewriteRecord(t, id, func(rec map[string]any) { rec["span"] = damaged })
		_, _, line = g.call(t, id, fmt.Sprint("Damaged", i), "")
		g.wantBy(t, "a call of a task whose record holds the span "+damaged, line, service.TraceByLinker, path, trace, parent)
	}
	// The record holds 16 digits that are no span id when the task ends.
	endRun(g.fr, id, "exited", ptr(0))
	reconciled(t, g.l)
	other, _ := g.spawn(t, "", `{"realm":"dev","image":"img"}`)
	endRun(g.fr, other, "exited", ptr(0))
	reconciled(t, g.l)
	_, _, otherSpan := g.lifeOf(t, other)
	g.spanOf(t, otherSpan)
	for id, sp := range g.spans {
		if sp.path == path && sp.span["name"] == taskSpanName {
			t.Errorf("a task with no span of its life in its record has the span %s: %v", id, sp.span)
		}
	}
}

// On a host with no telemetry service the Linker sends no span of a life.
// The record holds the span all the same, and the task's calls name it as
// their parent in the log.
func TestTheSpanOfALifeIsInTheRecordWithNoTelemetryService(t *testing.T) {
	g := newTraceRig(t, "")
	id, env := g.spawn(t, "", `{"realm":"dev","image":"img"}`)
	_, _, span := g.lifeOf(t, id)
	if _, _, line := g.call(t, id, "Plain", ""); line["parent_span_id"] != span || env.SpanID != span {
		t.Fatalf("the line of a call is %v and the environment names %s, want both below the span of the life %s", line, env, span)
	}
	endRun(g.fr, id, "exited", ptr(0))
	reconciled(t, g.l)
}

// A task that Run starts has a span of its life below the Linker's span of
// the Run, as with Spawn, and the life starts within the Run. The end of a
// life is the time at which the Linker learned of it, which can be after
// the end of the Run: here it is.
func TestTheSpanOfALifeOfATaskThatRunStartsIsBelowTheRun(t *testing.T) {
	g := newTraceRigWith(t, "", make(chan sent, 64))
	id, _ := g.spawn(t, "", `{"realm":"dev","image":"img"}`)
	trace, _, span := g.lifeOf(t, id)
	resp := runCall(t, socketOf(g.dir, id), strings.NewReader(runBody))
	ran := resp.Header.Get(TaskHeader)
	if resp.StatusCode != http.StatusOK || ran == "" {
		t.Fatalf("Run answers %d, headers %v", resp.StatusCode, resp.Header)
	}
	w := g.fr.pipe(t, ran)
	ranPath := g.pathOf(t, ran)
	ranTrace, ranParent, ranSpan := g.lifeOf(t, ran)
	endRun(g.fr, ran, "exited", ptr(0))
	endFrames(t, g.fr, ran, w)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	reconciled(t, g.l)
	run := g.lineWhere(t, "the Run", func(l map[string]any) bool { return l["endpoint"] == "Run" })
	if ranTrace != trace || run["trace_id"] != trace || run["parent_span_id"] != span || ranParent != run["span_id"] {
		t.Fatalf("the Run's line is %v and the task's record names the trace %s below %s, want the trace %s, the Run below %s, and the task below the Run", run, ranTrace, ranParent, trace, span)
	}
	life := g.wantLife(t, "a task that Run started", ran, ranPath, trace, ranParent, ranSpan, "exited", "0", "self", service.TraceByLinker, false)
	call := g.spanOf(t, ranParent).span
	if from := nanos(t, life, "startTimeUnixNano"); from.Before(nanos(t, call, "startTimeUnixNano")) || from.After(nanos(t, call, "endTimeUnixNano")) {
		t.Errorf("the span of the life %v does not start within the span of the Run %v", life, call)
	}
}

// A trace follows who made a call, and not where a task runs. A task that
// starts a task in another realm has that task in its trace: the Linker's
// span of the Spawn has the path of the caller, and the span of the new
// task's life has the path of the new task, in the other realm, below the
// span of the Spawn.
func TestATaskThatStartsATaskInAnotherRealmHasItInItsTrace(t *testing.T) {
	g := newTraceRigWith(t, "", make(chan sent, 64))
	id, _ := g.spawn(t, "", `{"realm":"dev","image":"img"}`)
	trace, _, span := g.lifeOf(t, id)
	from := socketCaller(socketOf(g.dir, id))
	callOK(t, from, realmSvc+"/New", `{"name":"other","bind":["/`+seesService+`"],"images":{"img":"img"}}`)
	out := callOK(t, from, taskSvc+"/Spawn", `{"realm":"other","image":"img"}`)
	far, _ := out["id"].(string)
	spawn := g.lineWhere(t, "the Spawn into the other realm", func(l map[string]any) bool { return l["endpoint"] == "Spawn" && l["realm"] == id })
	path, farPath := g.pathOf(t, id), g.pathOf(t, far)
	if strings.HasPrefix(farPath, path+"/") {
		t.Fatalf("the new task is at %s, below its caller %s: want a task of another realm", farPath, path)
	}
	g.wantBy(t, "the Spawn into another realm", spawn, service.TraceByLinker, path, trace, span)
	farTrace, farParent, farSpan := g.lifeOf(t, far)
	if farTrace != trace || farParent != spawn["span_id"] {
		t.Fatalf("the task of the other realm has the trace %s below %s, want the trace %s of its caller, below the Spawn %v", farTrace, farParent, trace, spawn["span_id"])
	}
	_, _, line := g.call(t, far, "Far", "")
	g.wantBy(t, "a call of the task of the other realm", line, service.TraceByLinker, farPath, trace, farSpan)
	endRun(g.fr, far, "exited", ptr(0))
	reconciled(t, g.l)
	g.wantLife(t, "the task of the other realm", far, farPath, trace, farParent, farSpan, "exited", "0", "self", service.TraceByLinker, false)
}

// noOtherLife checks that the telemetry service got no span of a life but
// those of keep. It first starts and ends one more task and waits for the
// span of its life: the sender keeps the order of its queue, so each span
// that the Linker queued before has come by then.
func (g *traceRig) noOtherLife(t *testing.T, what string, keep ...string) {
	t.Helper()
	last, _ := g.spawn(t, "", `{"realm":"dev","image":"img"}`)
	lastSpan := g.span(t, last)
	endRun(g.fr, last, "exited", ptr(0))
	reconciled(t, g.l)
	g.spanOf(t, lastSpan)
	for id, sp := range g.spans {
		if sp.span["name"] == taskSpanName && id != lastSpan && !slices.Contains(keep, id) {
			t.Errorf("%s: the telemetry service got the span of a life %v of %s", what, sp.span, sp.path)
		}
	}
}

// A task whose start does not succeed has no span of its life: the Linker
// never served it. The Linker's span of the Run or Spawn states the failure.
func TestATaskWhoseStartFailsHasNoSpanOfItsLife(t *testing.T) {
	g := newTraceRigWith(t, "", make(chan sent, 64))
	for _, refusal := range []error{
		// The Runner refuses the start, and made nothing.
		service.Errorf(service.InvalidArgument, "the image is none"),
		// The Runner may have made the task, so the Linker removes it.
		errors.New("the Runner answered nothing"),
	} {
		g.fr.onStart = func(runner.StartInput) error { return refusal }
		if a := mustCall(t, rootCaller(g.l), "POST", taskSvc+"/Spawn", `{"realm":"dev","image":"img"}`); a.status == http.StatusOK {
			t.Fatalf("a Spawn whose start fails with %v answers %d %s", refusal, a.status, a.body)
		}
		g.fr.onStart = nil
		g.noOtherLife(t, fmt.Sprintf("a start that fails with %v", refusal))
		clear(g.spans)
	}
}

// A Remove of a task that ended can come before the Linker learned of the
// end: Wait reads the Runner, and the watch's event comes later. The span
// of the life then states the end that the Runner gives, and not the
// removal.
func TestARemoveBeforeTheLinkerLearnedOfTheEndStatesTheEnd(t *testing.T) {
	g := newTraceRigWith(t, "", make(chan sent, 64))
	id, _ := g.spawn(t, "", `{"realm":"dev","image":"img"}`)
	trace, parent, span := g.lifeOf(t, id)
	path := g.pathOf(t, id)
	endRun(g.fr, id, "failed", ptr(3))
	callOK(t, rootCaller(g.l), taskSvc+"/Remove", `{"task":"`+id+`"}`)
	g.wantLife(t, "a task that failed and was removed at once", id, path, trace, parent, span, "failed", "3", "self", service.TraceByLinker, true)

	// The Runner holds nothing of the task.
	id, _ = g.spawn(t, "", `{"realm":"dev","image":"img"}`)
	trace, parent, span2 := g.lifeOf(t, id)
	path = g.pathOf(t, id)
	g.fr.forget(id)
	callOK(t, rootCaller(g.l), taskSvc+"/Remove", `{"task":"`+id+`"}`)
	g.wantLife(t, "a task that the Runner lost and that was removed at once", id, path, trace, parent, span2, "stopped", "", reasonLost, service.TraceByLinker, true)
	g.noOtherLife(t, "a Remove before the Linker learned of the end", span, span2)
}

// A Linker that starts states the end of each task that ended while no
// Linker ran: a task that the Runner no longer holds is lost, and a task
// whose starter ended is stopped with it.
func TestTheNextLinkerStatesTheEndsThatNoLinkerSaw(t *testing.T) {
	g := newTraceRigWith(t, "", make(chan sent, 64))
	lost, _ := g.spawn(t, "", `{"realm":"dev","image":"img"}`)
	lostTrace, lostParent, lostSpan := g.lifeOf(t, lost)
	lostPath := g.pathOf(t, lost)
	above, _ := g.spawn(t, "", `{"realm":"dev","image":"img"}`)
	aboveTrace, aboveParent, aboveSpan := g.lifeOf(t, above)
	abovePath := g.pathOf(t, above)
	below, _ := g.spawnFrom(t, above, "")
	_, belowParent, belowSpan := g.lifeOf(t, below)
	belowPath := g.pathOf(t, below)
	if err := g.l.Close(); err != nil {
		t.Fatal(err)
	}
	g.fr.forget(lost)
	endRun(g.fr, above, "exited", ptr(0))
	g.l = relink(t, g.fr, g.l, g.mod)
	const by = service.TraceByLinker
	g.wantLife(t, "a task that the Runner lost while no Linker ran", lost, lostPath, lostTrace, lostParent, lostSpan, "stopped", "", reasonLost, by, true)
	g.wantLife(t, "a task that exited while no Linker ran", above, abovePath, aboveTrace, aboveParent, aboveSpan, "exited", "0", "self", by, false)
	g.wantLife(t, "a task whose starter ended while no Linker ran", below, belowPath, aboveTrace, belowParent, belowSpan, "stopped", "", "", by, false)
}

// When the record of an end cannot be written, the span of the life is
// sent all the same, and the next Linker, which finds no end in the record,
// sends it again. The telemetry service keeps one row of a span.
func TestTheSpanOfALifeComesAgainWhenTheRecordOfTheEndWasNotWritten(t *testing.T) {
	store := &refusing{ops: []string{"write"}}
	g := newTraceRigMore(t, "", make(chan sent, 64), store.config)
	id, _ := g.spawn(t, "", `{"realm":"dev","image":"img"}`)
	trace, parent, span := g.lifeOf(t, id)
	path := g.pathOf(t, id)
	store.on.Store(true)
	endRun(g.fr, id, "exited", ptr(0))
	reconciled(t, g.l)
	store.on.Store(false)
	g.wantLife(t, "a task whose end was not written", id, path, trace, parent, span, "exited", "0", "self", service.TraceByLinker, false)
	delete(g.spans, span)
	if err := g.l.Close(); err != nil {
		t.Fatal(err)
	}
	g.l = relink(t, g.fr, g.l, g.mod)
	g.wantLife(t, "the same task at the next start", id, path, trace, parent, span, "exited", "0", "self", service.TraceByLinker, false)
}

// A task whose realm goes during its start is started in the Runner and
// then removed, and its Run or Spawn fails. It has no span of its life: the
// Linker never put it among its tasks.
func TestATaskWhoseRealmGoesDuringItsStartHasNoSpanOfItsLife(t *testing.T) {
	g := newTraceRigWith(t, "", make(chan sent, 64))
	newNamed(t, rootCaller(g.l), `{"name":"brief","bind":["/`+seesService+`"]}`)
	var went atomic.Bool
	g.fr.onStart = func(runner.StartInput) error {
		if !went.Swap(true) {
			callOK(t, rootCaller(g.l), realmSvc+"/Remove", `{"realm":"brief"}`)
		}
		return nil
	}
	if a := mustCall(t, rootCaller(g.l), "POST", taskSvc+"/Spawn", `{"realm":"brief","image":"img"}`); a.status == http.StatusOK {
		t.Fatalf("a Spawn whose realm went during the start answers %d %s", a.status, a.body)
	}
	if !strings.Contains(g.log.String(), "its parent went during its start") {
		t.Fatalf("the Linker did not remove the task for a parent that went during its start: %s", g.log.String())
	}
	g.noOtherLife(t, "a start during which the realm went")
}

// A removal of a realm does not ask the Runner about each task. A task that
// ended just before, of whose end the Linker has not learned, has a span
// that says removed, with no exit status and no error.
func TestARemovalOfARealmStatesRemovedForATaskThatEndedUnseen(t *testing.T) {
	g := newTraceRigWith(t, "", make(chan sent, 64))
	newNamed(t, rootCaller(g.l), `{"name":"gone","bind":["/`+seesService+`"]}`)
	id, _ := g.spawn(t, "", `{"realm":"gone","image":"img"}`)
	trace, parent, span := g.lifeOf(t, id)
	path := g.pathOf(t, id)
	endRun(g.fr, id, "failed", ptr(3))
	callOK(t, rootCaller(g.l), realmSvc+"/Remove", `{"realm":"gone"}`)
	g.wantLife(t, "a task that failed unseen before a removal of its realm", id, path, trace, parent, span, "removed", "", "", service.TraceByLinker, false)
	g.noOtherLife(t, "a removal of a realm", span)
}

// A task that the Linker holds, because its record and the Runner differ
// on its parent, has no span of its life: the Linker serves it no more and
// does not learn of its end. A task that runs below it is removed, and its
// span says so.
func TestAHeldTaskHasNoSpanOfItsLifeAndATaskBelowItIsRemoved(t *testing.T) {
	g := newTraceRigWith(t, "", make(chan sent, 64))
	id, _ := g.spawn(t, "", `{"realm":"dev","image":"img"}`)
	below, _ := g.spawnFrom(t, id, "")
	trace, parent, span := g.lifeOf(t, below)
	path := g.pathOf(t, below)
	setParent(g.fr, id, "zzzzzzzz")
	reconciled(t, g.l)
	g.wantLife(t, "a task below a task that the Linker holds", below, path, trace, parent, span, "removed", "", "", service.TraceByLinker, false)
	g.noOtherLife(t, "a hold of a task", span)
}

// attrValue returns the value object of the attribute key of sp, or nil.
func attrValue(sp map[string]any, key string) map[string]any {
	list, _ := sp["attributes"].([]any)
	for _, a := range list {
		kv, _ := a.(map[string]any)
		if kv["key"] == key {
			value, _ := kv["value"].(map[string]any)
			return value
		}
	}
	return nil
}

// The span of the life of a task that a removal of its realm ends is from the
// start of the task to the removal, by the Linker's clock.
func TestTheSpanOfALifeThatARemovalEndsEndsByTheLinkersClock(t *testing.T) {
	clk := newFakeClock()
	g := newTraceRigMore(t, "", make(chan sent, 256), func(c *Config) { c.clock = clk })
	id, _ := g.spawn(t, "", `{"realm":"dev","image":"img"}`)
	trace, parent, span := g.lifeOf(t, id)
	path := g.pathOf(t, id)
	from := clk.Now()
	clk.advance(time.Hour)
	callOK(t, rootCaller(g.l), realmSvc+"/Remove", `{"realm":"dev"}`)
	sp := g.wantLife(t, "a task that a removal ended", id, path, trace, parent, span, "removed", "", "", service.TraceByLinker, false)
	if got, to := nanos(t, sp, "startTimeUnixNano"), nanos(t, sp, "endTimeUnixNano"); !got.Equal(from) || !to.Equal(from.Add(time.Hour)) {
		t.Errorf("the span of the life is from %v to %v, want from %v to %v", got, to, from, from.Add(time.Hour))
	}
}
