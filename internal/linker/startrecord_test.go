package linker

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/service"
)

// startEventName is the name of the event of a task's start. The test
// names it, so that a change of the code's constant fails here.
const startEventName = "sealab.task.started"

// nextLogs waits for the next export of logs.
func (g *traceRig) nextLogs(t *testing.T) sent {
	t.Helper()
	select {
	case s := <-g.logs:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("the telemetry service got no export of logs")
		return sent{}
	}
}

// noLogs checks that no export of logs comes.
func (g *traceRig) noLogs(t *testing.T, what string) {
	t.Helper()
	select {
	case s := <-g.logs:
		t.Errorf("%s: the telemetry service got the records %v of %s, want none", what, s.records, s.path)
	case <-time.After(150 * time.Millisecond):
	}
}

// The Linker states the start of a task as one log record of OTLP at the
// task's path, with the ids of the span of the task's life, and does not
// send that span: a span is sent once, at its end. A reader that holds the
// record and not the span knows that the span started and has no end yet.
func TestATaskStartStatesARecordWithTheIdsOfItsLife(t *testing.T) {
	g := newTraceRigWith(t, "", make(chan sent, 64))
	id, _ := g.spawn(t, "", `{"realm":"dev","image":"img","label":"build"}`)
	trace, parent, span := g.lifeOf(t, id)
	path := g.pathOf(t, id)
	e := g.nextLogs(t)
	if e.path != path || e.speaker != service.SpeakerSystem || e.contentType != "application/json" {
		t.Fatalf("the export of the start is of %q with the speaker %q and the type %q, want %q, %q and JSON", e.path, e.speaker, e.contentType, path, service.SpeakerSystem)
	}
	if len(e.records) != 1 {
		t.Fatalf("the export of the start has %d records, want 1: %v", len(e.records), e.records)
	}
	rec := e.records[0]
	if rec["eventName"] != startEventName || rec["traceId"] != trace || rec["spanId"] != span {
		t.Errorf("the record is %v, want the event %s with the trace %s and the span of the life %s", rec, startEventName, trace, span)
	}
	if _, has := rec["parentSpanId"]; has {
		t.Errorf("the record has a member parentSpanId: %v", rec)
	}
	if attr(rec, "sealab.task.label") != "build" || attr(rec, service.TraceByAttr) != service.TraceByLinker || attr(rec, otlp.ParentSpanAttr) != parent {
		t.Errorf("the record is %v, want the label build, the word %s and the parent %s of the span of the life", rec, service.TraceByLinker, parent)
	}
	if _, sent := g.spans[span]; sent {
		t.Errorf("the span of the life is sent at the start")
	}
	g.noLogs(t, "after the start")

	// The span of the life starts when the record says that it did.
	endRun(g.fr, id, "exited", ptr(0))
	reconciled(t, g.l)
	life := g.wantLife(t, "a task that exited", id, path, trace, parent, span, "exited", "0", "self", service.TraceByLinker, false)
	if rec["timeUnixNano"] != life["startTimeUnixNano"] || rec["observedTimeUnixNano"] != life["startTimeUnixNano"] {
		t.Errorf("the record has the times %v and %v, want the start of the span of the life, %v", rec["timeUnixNano"], rec["observedTimeUnixNano"], life["startTimeUnixNano"])
	}
	if n, err := strconv.ParseInt(rec["timeUnixNano"].(string), 10, 64); err != nil || n <= 0 {
		t.Errorf("the record has the time %v, want nanoseconds as text", rec["timeUnixNano"])
	}
	g.noLogs(t, "after the end")
}

// A task whose start does not succeed has no record of its start, as it has
// no span of its life.
func TestATaskWhoseStartFailsStatesNoStart(t *testing.T) {
	g := newTraceRigWith(t, "", make(chan sent, 64))
	for _, refusal := range []error{
		service.Errorf(service.InvalidArgument, "the image is none"),
		errors.New("the Runner answered nothing"),
	} {
		g.fr.onStart = func(runner.StartInput) error { return refusal }
		if a := mustCall(t, rootCaller(g.l), "POST", taskSvc+"/Spawn", `{"realm":"dev","image":"img"}`); a.status == http.StatusOK {
			t.Fatalf("a Spawn whose start fails with %v answers %d %s", refusal, a.status, a.body)
		}
		g.fr.onStart = nil
		g.noLogs(t, "a start that fails with "+refusal.Error())
	}
}

// The Linker states a start once: a Linker that restores a task that runs
// states no start of it.
func TestARestoredTaskStatesNoSecondStart(t *testing.T) {
	g := newTraceRigWith(t, "", make(chan sent, 64))
	id, _ := g.spawn(t, "", `{"realm":"dev","image":"img"}`)
	g.nextLogs(t)
	if err := g.l.Close(); err != nil {
		t.Fatal(err)
	}
	g.l = relink(t, g.fr, g.l, g.mod)
	g.call(t, id, "Again", "")
	g.noLogs(t, "a restart")
}

// A task whose environment names a trace states the maker's word in the
// record of its start, as in the span of its life.
func TestTheRecordOfAStartStatesTheWordOfItsTrace(t *testing.T) {
	g := newTraceRigWith(t, "", make(chan sent, 64))
	const maker = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	id, _ := g.spawn(t, "", `{"realm":"dev","image":"img","env":{"TRACEPARENT":"`+maker+`"}}`)
	_, _, span := g.lifeOf(t, id)
	rec := g.nextLogs(t).records[0]
	if rec["traceId"] != "4bf92f3577b34da6a3ce929d0e0e4736" || rec["spanId"] != span || attr(rec, service.TraceByAttr) != service.TraceByMaker {
		t.Errorf("the record is %v, want the maker's trace, the span of the life %s and the word %s", rec, span, service.TraceByMaker)
	}
}

// endAtStart is a log handler that, at the line "task started", ends that
// task through another goroutine: the fake Runner reports the end, and a
// reconcile ends the task under the Linker's lock. It then sleeps, and does
// not wait on that goroutine, so that nothing orders the end before what the
// start does next: the race detector sees a read of the task's state, after
// the line, that takes no lock.
type endAtStart struct {
	slog.Handler
	fr  *fakeRunner
	l   *atomic.Pointer[Linker]
	t   *testing.T
	wg  *sync.WaitGroup
	off *atomic.Bool
}

func (h endAtStart) Handle(ctx context.Context, r slog.Record) error {
	// The line goes first: the goroutine's own lines take the buffer's
	// lock, and a line of the start after them would order the end before
	// the start's next read.
	err := h.Handler.Handle(ctx, r)
	if r.Message == "task started" && !h.off.Load() {
		var id string
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == "realm" {
				id = a.Value.String()
			}
			return true
		})
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			endRun(h.fr, id, "exited", ptr(0))
			if err := h.l.Load().reconcile(context.Background()); err != nil {
				h.t.Error(err)
			}
		}()
		time.Sleep(20 * time.Millisecond)
	}
	return err
}

func (h endAtStart) WithAttrs(as []slog.Attr) slog.Handler {
	h.Handler = h.Handler.WithAttrs(as)
	return h
}

func (h endAtStart) WithGroup(name string) slog.Handler {
	h.Handler = h.Handler.WithGroup(name)
	return h
}

// A task can end while its start is not done: the watch ends it under the
// Linker's lock as soon as it is in the Linker's tasks. The test ends the
// task at the line "task started", which runWith writes after launch, and
// holds that what the start does after that line reads nothing that the end
// writes, and that the record and the span of the life both come. A read
// of the task's record in runWith after that line, to make the record of
// the start, races with the end, and the race detector fails the test.
//
// No test holds the window inside launch, between its unlock and the queue
// of the record, where an end can put the span of the life before the
// record: no line or hook falls in it.
func TestATaskThatEndsAsItStartsHasItsStartAndItsLife(t *testing.T) {
	var wg sync.WaitGroup
	var off atomic.Bool
	var lp atomic.Pointer[Linker]
	g := &traceRig{fr: newFakeRunner(), log: &syncBuffer{}, seen: make(chan http.Header, 16), got: make(chan sent, 64), spans: map[string]readSpan{}, logs: make(chan sent, 64)}
	var l *Linker
	h := &endAtStart{fr: g.fr, l: &lp, t: t, wg: &wg, off: &off}
	g.more = func(c *Config) {
		h.Handler = slog.NewJSONHandler(g.log, nil)
	}
	l, g.dir = newTestLinker(t, g.fr, func(c *Config) {
		g.mod(c)
		h.Handler = slog.NewJSONHandler(g.log, nil)
		c.Log = slog.New(h)
	})
	lp.Store(l)
	g.l = l
	off.Store(true)
	newNamed(t, rootCaller(l), `{"name":"dev","bind":["/`+RealmService+`","/`+TaskService+`","/`+seesService+`"]}`)
	off.Store(false)
	for range 5 {
		id, _ := g.spawn(t, "", `{"realm":"dev","image":"img"}`)
		wg.Wait()
		trace, parent, span := g.lifeOf(t, id)
		rec := g.nextLogs(t).records[0]
		if rec["spanId"] != span {
			t.Errorf("the record of the start of %s is %v, want the span %s", id, rec, span)
		}
		g.wantLife(t, "a task that ended as it started", id, g.pathOf(t, id), trace, parent, span, "exited", "0", "self", service.TraceByLinker, false)
	}
	off.Store(true)
}

// A task that Run starts has the record of its start as one that Spawn
// starts, at its own path; and a task whose trace a client chose with its
// header says client in the record, as in the span of its life.
func TestTheRecordOfAStartOfRunAndOfAClientsTrace(t *testing.T) {
	g := newTraceRigWith(t, "", make(chan sent, 64))
	const client = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	id, _ := g.spawn(t, client, `{"realm":"dev","image":"img"}`)
	_, _, span := g.lifeOf(t, id)
	e := g.nextLogs(t)
	if rec := e.records[0]; rec["traceId"] != "4bf92f3577b34da6a3ce929d0e0e4736" || rec["spanId"] != span || attr(rec, service.TraceByAttr) != service.TraceByClient {
		t.Errorf("the record of a start in a client's trace is %v, want that trace, the span %s and the word %s", rec, span, service.TraceByClient)
	}
	resp := runCall(t, socketOf(g.dir, id), strings.NewReader(runBody))
	ran := resp.Header.Get(TaskHeader)
	if resp.StatusCode != http.StatusOK || ran == "" {
		t.Fatalf("Run answers %d, headers %v", resp.StatusCode, resp.Header)
	}
	w := g.fr.pipe(t, ran)
	ranTrace, _, ranSpan := g.lifeOf(t, ran)
	e = g.nextLogs(t)
	if rec := e.records[0]; e.path != g.pathOf(t, ran) || rec["traceId"] != ranTrace || rec["spanId"] != ranSpan || rec["eventName"] != startEventName {
		t.Errorf("the record of the start of a Run is %v of %s, want the trace %s and the span %s at %s", rec, e.path, ranTrace, ranSpan, g.pathOf(t, ran))
	}
	endRun(g.fr, ran, "exited", ptr(0))
	endFrames(t, g.fr, ran, w)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
}

// A New of a realm makes no record of a start, and so does not look up the
// telemetry service: the lookup costs a call of the host's directory.
func TestANewOfARealmLooksUpNoTelemetryService(t *testing.T) {
	g := newTraceRigWith(t, "", make(chan sent, 64))
	fh := g.l.host.(*fakeHost)
	before := fh.telemetryLookups()
	newNamed(t, rootCaller(g.l), `{"name":"more","bind":["/`+RealmService+`"]}`)
	if n := fh.telemetryLookups() - before; n != 0 {
		t.Errorf("a New of a realm looked up the telemetry service %d times, want none", n)
	}
	g.noLogs(t, "a New of a realm")
}
