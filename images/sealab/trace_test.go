package sealab

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const envTrace = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"

// traced runs program in python3 as run does, with env beside the socket. The
// socket records the trace header of each call, in order, and each OTLP export
// that reaches /s/telemetry. With no receiver the realm holds no telemetry. The
// program prints one JSON value.
type traced struct {
	out     map[string]any
	headers [][]string
	exports []map[string]any
	paths   []string
	ctypes  []string
	tps     [][]string
}

func runTraced(t *testing.T, env []string, receiver bool, program string) traced {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is missing")
	}
	var mu sync.Mutex
	var got traced
	l := &linker{handler: func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Context().Value(askKey{}).(*numbered).path != "/s/telemetry" {
			got.headers = append(got.headers, r.Header.Values("Traceparent"))
			io.WriteString(w, "{}")
			return
		}
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("an export is not JSON: %v: %s", err, raw)
		}
		got.exports = append(got.exports, body)
		got.paths = append(got.paths, r.Method+" "+r.URL.Path)
		got.ctypes = append(got.ctypes, r.Header.Get("Content-Type"))
		got.tps = append(got.tps, r.Header.Values("Traceparent"))
		io.WriteString(w, "{}")
	}}
	if !receiver {
		l.refuse = func(path string) (int, string) {
			if path == "/s/telemetry" {
				return 404, `{"code":"not_found","message":"no such name"}`
			}
			return 0, ""
		}
	}
	socket := startLinker(t, l).socket
	here, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	prelude := "import json, os, sealab\n"
	out, err := runPython(py, prelude+program, append([]string{"PYTHONPATH=" + here, "SEALAB_SOCKET=" + socket}, env...), pythonLimit)
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if err := json.Unmarshal(out, &got.out); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	mu.Lock()
	defer mu.Unlock()
	return got
}

// spansOf returns the spans of one export, and fails for an export that has
// not exactly one resource with one scope.
func spansOf(t *testing.T, export map[string]any) []map[string]any {
	t.Helper()
	rs, _ := export["resourceSpans"].([]any)
	if len(rs) != 1 {
		t.Fatalf("the export has %d resources, want 1: %v", len(rs), export)
	}
	ss, _ := rs[0].(map[string]any)["scopeSpans"].([]any)
	if len(ss) != 1 {
		t.Fatalf("the export has %d scopes, want 1: %v", len(ss), export)
	}
	var out []map[string]any
	for _, sp := range ss[0].(map[string]any)["spans"].([]any) {
		out = append(out, sp.(map[string]any))
	}
	return out
}

func parts(t *testing.T, traceparent string) (trace, span string) {
	t.Helper()
	p := strings.Split(traceparent, "-")
	if len(p) != 4 || p[0] != "00" || len(p[1]) != 32 || len(p[2]) != 16 || p[3] != "01" {
		t.Fatalf("%q is no trace context", traceparent)
	}
	return p[1], p[2]
}

// A call carries the trace context of the environment, as the command line's
// does, and a value that is no trace context of version 00 is not sent.
func TestACallCarriesTheTraceContextOfTheEnvironment(t *testing.T) {
	const program = `sealab.call("a", "B", {}); print("{}")`
	got := runTraced(t, []string{"TRACEPARENT=" + envTrace}, true, program)
	if len(got.headers) != 1 || len(got.headers[0]) != 1 || got.headers[0][0] != envTrace {
		t.Errorf("the call has the trace header %q, want %q alone", got.headers, envTrace)
	}
	for _, env := range [][]string{
		nil,
		{"TRACEPARENT="},
		{"TRACEPARENT=00-0AF7651916CD43DD8448EB211C80319C-b7ad6b7169203331-01"},
		{"TRACEPARENT=00-00000000000000000000000000000000-b7ad6b7169203331-01"},
		{"TRACEPARENT=00-0af7651916cd43dd8448eb211c80319c-0000000000000000-01"},
		{"TRACEPARENT=01-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"},
		{"TRACEPARENT=00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01\n"},
	} {
		got := runTraced(t, env, true, program)
		if len(got.headers) != 1 || len(got.headers[0]) != 0 {
			t.Errorf("with %q the call has the trace header %q, want none", env, got.headers)
		}
	}
}

// An outermost span is a child of the span of the environment's trace context:
// the same trace, that span as its parent, and no link. Its calls carry its
// context and not the environment's, a call after it carries the
// environment's again, and at its end one span goes to the receiver as OTLP in
// JSON.
func TestAnOutermostSpanIsAChildOfTheSpanOfTheTask(t *testing.T) {
	got := runTraced(t, []string{"TRACEPARENT=" + envTrace, "OTEL_SERVICE_NAME=bot"}, true, `
with sealab.span("answer a post") as u:
    sealab.call("a", "B", {})
    inside = u.traceparent
sealab.call("a", "B", {})
print(json.dumps({"inside": inside}))
`)
	inside, _ := got.out["inside"].(string)
	trace, span := parts(t, inside)
	if trace != "0af7651916cd43dd8448eb211c80319c" {
		t.Errorf("the span is in the trace %s, want the trace of the environment", trace)
	}
	if len(got.headers) != 2 || len(got.headers[0]) != 1 || got.headers[0][0] != inside {
		t.Errorf("the call in the span has the trace header %q, want %q", got.headers, inside)
	} else if len(got.headers[1]) != 1 || got.headers[1][0] != envTrace {
		t.Errorf("the call after the span has the trace header %q, want %q", got.headers[1], envTrace)
	}
	if len(got.exports) != 1 {
		t.Fatalf("the receiver got %d exports, want 1", len(got.exports))
	}
	if got.paths[0] != "POST /Traces" || got.ctypes[0] != "application/json" {
		t.Errorf("the export is %q with the content type %q, want POST /Traces and application/json", got.paths[0], got.ctypes[0])
	}
	if len(got.tps[0]) != 1 || got.tps[0][0] != inside {
		t.Errorf("the export has the trace header %q, want %q: the span's own context", got.tps[0], inside)
	}
	spans := spansOf(t, got.exports[0])
	if len(spans) != 1 {
		t.Fatalf("the export has %d spans, want 1", len(spans))
	}
	sp := spans[0]
	if sp["traceId"] != trace || sp["spanId"] != span || sp["name"] != "answer a post" {
		t.Errorf("the span is %v of %v named %v, want %s of %s named %q", sp["spanId"], sp["traceId"], sp["name"], span, trace, "answer a post")
	}
	if sp["parentSpanId"] != "b7ad6b7169203331" {
		t.Errorf("the span has the parent %v, want the span of the environment", sp["parentSpanId"])
	}
	if links, has := sp["links"]; has {
		t.Errorf("the span has the links %v, want none", links)
	}
	if kind, _ := sp["kind"].(float64); kind != 1 {
		t.Errorf("the span has the kind %v, want 1", sp["kind"])
	}
	start, _ := sp["startTimeUnixNano"].(string)
	end, _ := sp["endTimeUnixNano"].(string)
	if len(start) != 19 || len(end) != 19 || end < start {
		t.Errorf("the span runs from %q to %q, want two times in nanoseconds as text, the end not before the start", start, end)
	}
	if code := sp["status"]; code != nil {
		t.Errorf("a span that ended well has the status %v, want none", code)
	}
	res := got.exports[0]["resourceSpans"].([]any)[0].(map[string]any)["resource"].(map[string]any)
	if b, _ := json.Marshal(res); !strings.Contains(string(b), `{"key":"service.name","value":{"stringValue":"bot"}}`) {
		t.Errorf("the resource is %s, want the service.name of OTEL_SERVICE_NAME", b)
	}
}

// A span with no trace context in the environment is the root of a trace of
// its own, with no link, and two such spans are two traces.
func TestTwoSpansAreTwoTracesAndASpanWithNoTaskTraceIsARoot(t *testing.T) {
	got := runTraced(t, nil, true, `
with sealab.span("one") as a:
    pass
with sealab.span("two") as b:
    pass
print(json.dumps({"a": a.traceparent, "b": b.traceparent, "current": sealab._current.get() is None}))
`)
	ta, _ := parts(t, got.out["a"].(string))
	tb, _ := parts(t, got.out["b"].(string))
	if ta == tb {
		t.Errorf("two spans share the trace %s, want two traces", ta)
	}
	if got.out["current"] != true {
		t.Errorf("after two units that ended in their order, the context variable holds a unit, want none")
	}
	if len(got.exports) != 2 {
		t.Fatalf("the receiver got %d exports, want 2", len(got.exports))
	}
	for _, e := range got.exports {
		sp := spansOf(t, e)[0]
		if links, has := sp["links"]; has {
			t.Errorf("a span with no trace context in the environment has the links %v, want none", links)
		}
		if p, has := sp["parentSpanId"]; has {
			t.Errorf("a span with no trace context in the environment has the parent %v, want none: it is a root", p)
		}
	}
}

// A span inside a span is a child of the outer one, in its trace, with
// no link, and it is sent before the outer one. A call in it carries its
// context, and a call after it the outer unit's.
func TestAUnitInsideAUnitIsASpanBelowIt(t *testing.T) {
	got := runTraced(t, []string{"TRACEPARENT=" + envTrace}, true, `
with sealab.span("outer") as o:
    with sealab.span("inner") as i:
        sealab.call("a", "B", {})
    sealab.call("a", "B", {})
print(json.dumps({"o": o.traceparent, "i": i.traceparent}))
`)
	to, so := parts(t, got.out["o"].(string))
	ti, si := parts(t, got.out["i"].(string))
	if to != ti || so == si {
		t.Fatalf("the inner unit is %s of %s and the outer %s of %s, want one trace and two spans", si, ti, so, to)
	}
	if len(got.headers) != 2 || got.headers[0][0] != got.out["i"] || got.headers[1][0] != got.out["o"] {
		t.Errorf("the calls have the trace headers %q, want the inner unit's and then the outer's", got.headers)
	}
	if len(got.exports) != 2 {
		t.Fatalf("the receiver got %d exports, want 2", len(got.exports))
	}
	inner, outer := spansOf(t, got.exports[0])[0], spansOf(t, got.exports[1])[0]
	if inner["spanId"] != si || inner["parentSpanId"] != so || inner["traceId"] != to {
		t.Errorf("the first span is %v below %v, want the inner unit %s below %s", inner["spanId"], inner["parentSpanId"], si, so)
	}
	if _, has := inner["links"]; has {
		t.Errorf("the inner unit has the links %v, want none", inner["links"])
	}
	if outer["spanId"] != so || outer["parentSpanId"] != "b7ad6b7169203331" {
		t.Errorf("the second span is %v below %v, want the outer span %s below the span of the environment", outer["spanId"], outer["parentSpanId"], so)
	}
}

// A unit that ends with an exception has the status of an error with the
// class of the exception, the exception goes on, and the context of the
// environment stands again.
func TestAUnitThatFailsSaysSoAndTheExceptionGoesOn(t *testing.T) {
	got := runTraced(t, []string{"TRACEPARENT=" + envTrace}, true, `
try:
    with sealab.span("fails"):
        raise KeyError("k")
except KeyError:
    sealab.call("a", "B", {})
    print(json.dumps({"raised": True}))
`)
	if got.out["raised"] != true {
		t.Fatalf("the exception did not go on: %v", got.out)
	}
	if len(got.headers) != 1 || got.headers[0][0] != envTrace {
		t.Errorf("the call after the unit has the trace header %q, want the environment's", got.headers)
	}
	if len(got.exports) != 1 {
		t.Fatalf("the receiver got %d exports, want 1", len(got.exports))
	}
	sp := spansOf(t, got.exports[0])[0]
	if status, _ := sp["status"].(map[string]any); status["code"] != float64(2) {
		t.Errorf("the span has the status %v, want the code 2", sp["status"])
	}
	if b, _ := json.Marshal(sp["attributes"]); !strings.Contains(string(b), `{"key":"error.type","value":{"stringValue":"KeyError"}}`) {
		t.Errorf("the span has the attributes %s, want error.type with the class KeyError", b)
	}
}

// Telemetry is best effort: with no receiver, a unit ends as it would, its
// calls still carry its context, and the program learns nothing of the loss.
func TestAUnitWithNoReceiverEndsAsItWould(t *testing.T) {
	got := runTraced(t, nil, false, `
with sealab.span("alone") as u:
    sealab.call("a", "B", {})
print(json.dumps({"u": u.traceparent}))
`)
	if len(got.headers) != 1 || len(got.headers[0]) != 1 || got.headers[0][0] != got.out["u"] {
		t.Errorf("the call has the trace header %q, want the unit's %q", got.headers, got.out["u"])
	}
}

// A NAME that is no str is refused when the unit is made, and an error of the
// send never reaches the caller: the body's exception goes on as it was.
func TestAUnitRefusesANameThatIsNoTextAndItsSendRaisesNothing(t *testing.T) {
	got := runTraced(t, nil, true, `
out = {}
for name in (b"x", None, 5):
    try:
        sealab.span(name)
        out[repr(name)] = "made"
    except TypeError:
        out[repr(name)] = "TypeError"
# A send that fails in a way that is no error of the network.
send, sealab._export = sealab._export, lambda *a: 1 / 0
try:
    with sealab.span("body fails"):
        raise KeyError("body")
except KeyError:
    out["body"] = "KeyError"
except BaseException as e:
    out["body"] = type(e).__name__
sealab._export = send
u = sealab.span("renamed")
try:
    with u:
        u.name = b"x"
        raise KeyError("body")
except KeyError:
    out["renamed"] = "KeyError"
except BaseException as e:
    out["renamed"] = type(e).__name__
with sealab.span("ends well"):
    pass
out["after"] = sealab._traceparent()
print(json.dumps(out))
`)
	for _, name := range []string{"b'x'", "None", "5"} {
		if got.out[name] != "TypeError" {
			t.Errorf("unit(%s) gives %v, want a TypeError", name, got.out[name])
		}
	}
	if got.out["renamed"] != "KeyError" {
		t.Errorf("a body that raises KeyError, in a unit whose name became bytes, gives %v, want KeyError", got.out["renamed"])
	}
	if got.out["body"] != "KeyError" {
		t.Errorf("a body that raises KeyError, with a send that fails, gives %v, want KeyError", got.out["body"])
	}
	if got.out["after"] != nil {
		t.Errorf("after the units a call has the trace header %v, want none", got.out["after"])
	}
}

// A unit's name has at most 256 bytes, the most that the telemetry service
// keeps, cut at a whole character, also when the cut falls inside one. A
// lone surrogate, which UTF-8 cannot hold, becomes U+FFFD, and an empty name
// stays empty.
func TestTheNameOfAUnitIsCutToWholeCharacters(t *testing.T) {
	got := runTraced(t, nil, true, `
for name in ("é" * 200, "x" + "é" * 200, "a\ud800b", ""):
    with sealab.span(name):
        pass
print("{}")
`)
	want := []string{strings.Repeat("é", 128), "x" + strings.Repeat("é", 127), "a\ufffdb", ""}
	if len(got.exports) != len(want) {
		t.Fatalf("the receiver got %d exports, want %d", len(got.exports), len(want))
	}
	for i, e := range got.exports {
		if name, _ := spansOf(t, e)[0]["name"].(string); name != want[i] {
			t.Errorf("name %d is %q (%d bytes), want %q (%d bytes)", i, name, len(name), want[i], len(want[i]))
		}
	}
}

// The send has one deadline in all, from the connect to the end of the answer:
// a socket or a service that answers one byte at a time, or not at all, holds
// the unit's end for at most _OTLP_TIMEOUT seconds, and one that floods with no
// line end ends the send at once.
func TestTheSendOfAUnitHasOneDeadline(t *testing.T) {
	const head = "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: sealab-connect/1\r\nSealab-Wire: http/1.1\r\n\r\n"
	const answer = "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 2\r\n\r\n{}"
	for _, what := range []string{"drips its ask", "drips", "floods", "is silent", "errs", "drips after a span", "is silent after a span"} {
		// A span that is answered leaves its connection to the next one.
		how, kept := strings.CutSuffix(what, " after a span")
		dir, err := os.MkdirTemp("", "dl")
		if err != nil {
			t.Fatal(err)
		}
		socket := filepath.Join(dir, "sealab.sock")
		ln, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		stop := make(chan struct{})
		drip := func(c net.Conn, text string) {
			for _, b := range []byte(text) {
				select {
				case <-stop:
					return
				case <-time.After(200 * time.Millisecond):
				}
				c.Write([]byte{b})
			}
		}
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				go func(c net.Conn) {
					defer c.Close()
					buf := make([]byte, 1<<16)
					c.Read(buf)
					if how == "drips its ask" {
						drip(c, head)
						return
					}
					io.WriteString(c, head)
					if kept {
						br := bufio.NewReader(c)
						r, err := http.ReadRequest(br)
						if err != nil {
							return
						}
						io.Copy(io.Discard, r.Body)
						io.WriteString(c, answer)
					}
					c.Read(buf)
					switch how {
					case "drips":
						drip(c, answer)
					case "floods":
						// An answer with no line end, without end.
						chunk := []byte(strings.Repeat("x", 4096))
						for {
							if _, err := c.Write(chunk); err != nil {
								return
							}
						}
					case "is silent":
						<-stop
					case "errs":
						io.WriteString(c, "HTTP/1.1 500 Internal Server Error\r\nContent-Length: 0\r\n\r\n")
					}
				}(c)
			}
		}()
		spans := 1
		if kept {
			spans = 2
		}
		got := runTraced(t, nil, false, `
import time
os.environ["SEALAB_SOCKET"] = "`+socket+`"
sealab._OTLP_TIMEOUT = 1
for _ in range(`+strconv.Itoa(spans)+`):
    t = time.monotonic()
    with sealab.span("slow"):
        pass
print(json.dumps({"took": time.monotonic() - t}))
`)
		close(stop)
		ln.Close()
		os.RemoveAll(dir)
		bound := 1.5
		if how == "floods" || how == "errs" {
			bound = 0.5
		}
		if took, _ := got.out["took"].(float64); took > bound || strings.HasPrefix(how, "drip") && took < 0.9 {
			t.Errorf("a socket that %s holds the unit's end %.2f s, want at most %.1f s, with a deadline of 1 s", what, took, bound)
		}
	}
}

// Spans one after another go on one connection to the telemetry service: the
// Linker records each ask in a span of its own.
func TestSpansOneAfterAnotherGoOnOneConnection(t *testing.T) {
	l := startLinker(t, &linker{})
	connected(t, l, `
for name in ("one", "two", "three"):
    with sealab.span(name):
        pass
print("{}")
`)
	asks, calls := l.paths()
	if len(asks) != 1 || asks[0] != "GET /s/telemetry" || len(calls) != 3 {
		t.Errorf("the asks %v and the calls %v, want one ask and three calls", asks, calls)
	}
}

// The unit is held in a context variable: a thread that the unit starts
// carries it only when the interpreter's flag thread_inherit_context is
// set, a task of asyncio that the unit makes and asyncio.to_thread do, and
// nothing carries a unit after its end.
func TestAUnitIsOfItsContextAndEndsForEachOfThem(t *testing.T) {
	got := runTraced(t, nil, true, `
import asyncio, sys, threading
out = {"inherit": bool(getattr(sys.flags, "thread_inherit_context", 0))}
with sealab.span("t") as u:
    res = {}
    th = threading.Thread(target=lambda: res.setdefault("h", sealab._traceparent()))
    th.start(); th.join()
    out["thread"] = res["h"]
    out["unit"] = u.traceparent
async def main():
    async def child(gate):
        early = sealab._traceparent()
        await gate.wait()
        return early, sealab._traceparent()
    gate = asyncio.Event()
    with sealab.span("a") as a:
        task = asyncio.create_task(child(gate))
        await asyncio.sleep(0)
        out["to_thread"] = await asyncio.to_thread(sealab._traceparent) == a.traceparent
    gate.set()
    early, late = await task
    out["task_in"] = early == a.traceparent
    out["task_after"] = late
asyncio.run(main())
print(json.dumps(out))
`)
	if inherit := got.out["inherit"] == true; inherit && got.out["thread"] != got.out["unit"] {
		t.Errorf("with thread_inherit_context, a thread that the unit started has the header %v, want the unit's %v", got.out["thread"], got.out["unit"])
	} else if !inherit && got.out["thread"] != nil {
		t.Errorf("a thread that the unit started has the header %v, want none", got.out["thread"])
	}
	if got.out["to_thread"] != true || got.out["task_in"] != true {
		t.Errorf("asyncio.to_thread carries the unit: %v; a task that the unit made carries it: %v; want both", got.out["to_thread"], got.out["task_in"])
	}
	if got.out["task_after"] != nil {
		t.Errorf("a task that the unit made has the header %v after the unit ended, want none", got.out["task_after"])
	}
}

// A unit is entered once; after units that end out of their order, or a
// unit that ends in another context, no call carries an ended unit, and a
// unit entered then is not below it.
func TestAUnitThatIsMisusedLeavesNoCallInAnEndedUnit(t *testing.T) {
	got := runTraced(t, []string{"TRACEPARENT=" + envTrace}, true, `
import threading
out = {}
u = sealab.span("twice")
with u:
    try:
        with u:
            pass
        out["twice"] = "entered"
    except RuntimeError:
        out["twice"] = "RuntimeError"
    out["inside"] = sealab._traceparent() == u.traceparent
out["after twice"] = sealab._traceparent()
a, b = sealab.span("a"), sealab.span("b")
a.__enter__(); b.__enter__()
a.__exit__(None, None, None)
out["b after a"] = sealab._traceparent() == b.traceparent
b.__exit__(None, None, None)
out["after both"] = sealab._traceparent()
def gen():
    with sealab.span("g") as g:
        yield g.traceparent
        yield None
g = gen()
tp = next(g)
out["between"] = sealab._traceparent() == tp
th = threading.Thread(target=g.close)
th.start(); th.join()
out["after close"] = sealab._traceparent()
with sealab.span("next") as n:
    out["next below g"] = n._parent == tp[36:52]
print(json.dumps(out))
`)
	if got.out["twice"] != "RuntimeError" || got.out["inside"] != true {
		t.Errorf("a unit entered twice gives %v, and the calls in it carry it: %v; want a RuntimeError, and true", got.out["twice"], got.out["inside"])
	}
	for _, k := range []string{"after twice", "after both", "after close"} {
		if got.out[k] != envTrace {
			t.Errorf("%s: a call has the header %v, want the environment's", k, got.out[k])
		}
	}
	if got.out["b after a"] != true {
		t.Errorf("after the outer unit ended first, a call does not carry the inner unit")
	}
	if got.out["next below g"] != false {
		t.Errorf("a unit entered after the generator's unit ended elsewhere is below that unit, want a child of the environment's span")
	}
	if got.out["between"] != true {
		t.Errorf("between the yields of a generator in a unit, the caller's call does not carry the unit")
	}
}

// What ends a unit as an error: an Exception, with its class and no word of
// its message, also a class whose __module__ is no text or empty, and one
// whose __qualname__ is no text; error.type is cut to 256 bytes, as a name. GeneratorExit and
// the cancel of a task of asyncio end it with no error. SystemExit and
// KeyboardInterrupt end the process: the unit sends nothing, so that the end
// waits for no receiver.
func TestWhatEndsAUnitAsAnError(t *testing.T) {
	got := runTraced(t, nil, true, `
import asyncio
class Odd(Exception):
    __module__ = None
class Empty(Exception):
    __module__ = ""
class Long(Exception):
    __qualname__ = "L" * 300
class Meta(type):
    def __getattribute__(cls, name):
        if name == "__qualname__":
            return 7
        return super().__getattribute__(name)
class Seven(Exception, metaclass=Meta):
    pass
for exc in (json.JSONDecodeError("a secret message", "doc", 0), Odd("a secret message"), Empty(), Long(), Seven(), GeneratorExit(), asyncio.CancelledError(), SystemExit(0), KeyboardInterrupt()):
    try:
        with sealab.span(type(exc).__name__):
            raise exc
    except BaseException as e:
        assert e is exc, (e, exc)
print("{}")
`)
	want := []struct {
		name, errorType string
	}{{"JSONDecodeError", "json.decoder.JSONDecodeError"}, {"Odd", "Odd"}, {"Empty", "Empty"}, {"Long", strings.Repeat("L", 256)}, {"Seven", "7"}, {"GeneratorExit", ""}, {"CancelledError", ""}}
	if len(got.exports) != len(want) {
		t.Fatalf("the receiver got %d exports, want %d", len(got.exports), len(want))
	}
	for i, e := range got.exports {
		sp := spansOf(t, e)[0]
		b, _ := json.Marshal(sp)
		if strings.Contains(string(b), "secret") {
			t.Errorf("the span %s holds the message of the exception", b)
		}
		_, failed := sp["status"]
		if sp["name"] != want[i].name {
			t.Errorf("export %d is the span %v, want %s", i, sp["name"], want[i].name)
		}
		if want[i].errorType == "" {
			if failed {
				t.Errorf("the span of %v states an error: %s", sp["name"], b)
			}
		} else if !failed || !strings.Contains(string(b), `{"key":"error.type","value":{"stringValue":"`+want[i].errorType+`"}}`) {
			t.Errorf("the span of %v is %s, want an error with the class %s", sp["name"], b, want[i].errorType)
		}
	}
}

// The outermost unit has the flags of the environment's trace context, and
// 01 with none. The resource's service.name falls back to unknown_service:
// and the name of the interpreter. The module reads TRACEPARENT at each call.
func TestAUnitKeepsTheFlagsOfTheEnvironmentAndNamesItsService(t *testing.T) {
	notSampled := "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-00"
	got := runTraced(t, []string{"TRACEPARENT=" + notSampled}, true, `
import os
out = {}
with sealab.span("f") as u:
    out["flags"] = u.traceparent[-2:]
os.environ["TRACEPARENT"] = "`+envTrace+`"
out["changed"] = sealab._traceparent()
del os.environ["TRACEPARENT"]
with sealab.span("g") as u:
    out["none"] = u.traceparent[-2:]
print(json.dumps(out))
`)
	if got.out["flags"] != "00" || got.out["none"] != "01" || got.out["changed"] != envTrace {
		t.Errorf("the flags are %v with the environment's 00 and %v with none, and a changed variable gives %v; want 00, 01 and %s", got.out["flags"], got.out["none"], got.out["changed"], envTrace)
	}
	res := got.exports[0]["resourceSpans"].([]any)[0].(map[string]any)["resource"].(map[string]any)
	if b, _ := json.Marshal(res); !strings.Contains(string(b), `{"key":"service.name","value":{"stringValue":"unknown_service:python`) {
		t.Errorf("the resource is %s, want the service.name unknown_service: and the interpreter", b)
	}
}

// An ended unit holds no chain of ended units: with units that overlap in
// one context, the chain from the current unit to the outermost stays short,
// however many units end. A daemon makes units without end.
func TestOverlappingUnitsLeaveNoChainOfEndedUnits(t *testing.T) {
	got := runTraced(t, nil, true, `
import asyncio
def depth():
    c, n = sealab._current.get(), 0
    while c is not None:
        n += 1
        c = c._outer
    return n
out = {}
sealab._export = lambda *a: None
def units(n):
    for i in range(n):
        with sealab.span("p"):
            yield i
most = 0
for x, y in zip(units(2000), units(2000)):
    most = max(most, depth())
out["zip"] = most
prev, most = None, 0
for i in range(2000):
    u = sealab.span("h")
    u.__enter__()
    if prev:
        prev.__exit__(None, None, None)
    prev = u
    most = max(most, depth())
prev.__exit__(None, None, None)
out["hand over"] = most
async def chain(n):
    done, most = asyncio.Event(), [0]
    async def handle(i):
        with sealab.span("post"):
            most[0] = max(most[0], depth())
            if i < n:
                asyncio.create_task(handle(i + 1))
            else:
                done.set()
            await asyncio.sleep(0)
    asyncio.create_task(handle(0))
    await done.wait()
    return most[0]
out["asyncio"] = asyncio.run(chain(500))
print(json.dumps(out))
`)
	for _, k := range []string{"zip", "hand over", "asyncio"} {
		if n, _ := got.out[k].(float64); n < 1 || n > 3 {
			t.Errorf("%s: the chain from the current unit reaches %v units, want 1 to 3", k, got.out[k])
		}
	}
}

// attrsOf returns the attributes of a span as an object from key to value,
// and fails for a key that the span states twice.
func attrsOf(t *testing.T, sp map[string]any) map[string]any {
	t.Helper()
	out := map[string]any{}
	list, _ := sp["attributes"].([]any)
	for _, a := range list {
		kv := a.(map[string]any)
		key := kv["key"].(string)
		if _, dup := out[key]; dup {
			t.Errorf("the span states %q twice: %v", key, sp["attributes"])
		}
		out[key] = kv["value"]
	}
	return out
}

// A unit with no set sends no attributes when it ends well, and error.type
// alone when it fails. The ids and the times are the only things left out of
// the comparison.
func TestAUnitWithNoSetSendsNoAttributeOfItsOwn(t *testing.T) {
	got := runTraced(t, []string{"TRACEPARENT=" + envTrace, "OTEL_SERVICE_NAME=svc"}, true, `
with sealab.span("well"):
    pass
try:
    with sealab.span("fails"):
        raise KeyError("k")
except KeyError:
    pass
print("{}")
`)
	want := []string{
		`{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"svc"}}]},"scopeSpans":[{"scope":{"name":"sealab"},"spans":[{"kind":1,"name":"well","parentSpanId":"b7ad6b7169203331"}]}]}]}`,
		`{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"svc"}}]},"scopeSpans":[{"scope":{"name":"sealab"},"spans":[{"attributes":[{"key":"error.type","value":{"stringValue":"KeyError"}}],"kind":1,"name":"fails","parentSpanId":"b7ad6b7169203331","status":{"code":2}}]}]}]}`,
	}
	if len(got.exports) != len(want) {
		t.Fatalf("the receiver got %d exports, want %d", len(got.exports), len(want))
	}
	for i, e := range got.exports {
		sp := spansOf(t, e)[0]
		for _, k := range []string{"traceId", "spanId", "startTimeUnixNano", "endTimeUnixNano"} {
			delete(sp, k)
		}
		if b, _ := json.Marshal(e); string(b) != want[i] {
			t.Errorf("export %d is\n%s\nwant\n%s", i, b, want[i])
		}
	}
}

// set states an attribute in the type of its value: a bool is no int, an int
// is a text of digits, and a second set of a key replaces the value.
func TestAUnitSendsWhatItSetAsAttributes(t *testing.T) {
	got := runTraced(t, nil, true, `
with sealab.span("facts") as u:
    u.set("s", "text")
    u.set("b", True)
    u.set("f", False)
    u.set("i", 1200)
    u.set("neg", -(1 << 63))
    u.set("big", (1 << 63) - 1)
    u.set("d", 1.5)
    u.set("z", 0)
    u.set("again", 1)
    u.set("again", "two")
print("{}")
`)
	if len(got.exports) != 1 {
		t.Fatalf("the receiver got %d exports, want 1", len(got.exports))
	}
	have := attrsOf(t, spansOf(t, got.exports[0])[0])
	want := map[string]string{
		"s":     `{"stringValue":"text"}`,
		"b":     `{"boolValue":true}`,
		"f":     `{"boolValue":false}`,
		"i":     `{"intValue":"1200"}`,
		"neg":   `{"intValue":"-9223372036854775808"}`,
		"big":   `{"intValue":"9223372036854775807"}`,
		"d":     `{"doubleValue":1.5}`,
		"z":     `{"intValue":"0"}`,
		"again": `{"stringValue":"two"}`,
	}
	if len(have) != len(want) {
		t.Errorf("the span has the attributes %v, want %d of them", have, len(want))
	}
	for k, w := range want {
		if b, _ := json.Marshal(have[k]); string(b) != w {
			t.Errorf("attribute %q is %s, want %s", k, b, w)
		}
	}
}

// A wrong type is a fault of the program and raises TypeError at the call; a
// key that is empty is the same fault of a str, and raises it too. Nothing
// else of set raises, and a refused call leaves no attribute.
func TestSetRefusesAWrongTypeAtTheCall(t *testing.T) {
	got := runTraced(t, nil, true, `
out = {}
with sealab.span("refuses") as u:
    for label, key, value in (("key bytes", b"k", 1), ("key None", None, 1), ("key int", 5, 1), ("empty key", "", 1),
                              ("value None", "k", None), ("value bytes", "k", b"x"), ("value list", "k", [1]),
                              ("value complex", "k", 1j), ("value dict", "k", {})):
        try:
            u.set(key, value)
            out[label] = "set"
        except TypeError:
            out[label] = "TypeError"
        except BaseException as e:
            out[label] = type(e).__name__
print(json.dumps(out))
`)
	for label, v := range got.out {
		if v != "TypeError" {
			t.Errorf("%s gives %v, want TypeError", label, v)
		}
	}
	if len(got.out) != 9 {
		t.Errorf("the program tried %d calls, want 9", len(got.out))
	}
	if have := attrsOf(t, spansOf(t, got.exports[0])[0]); len(have) != 0 {
		t.Errorf("the span has the attributes %v after refused calls, want none", have)
	}
}

// A text is cut as a name is, at a whole character: a key to 256 bytes and a
// value to 4 KiB. An int outside 64 bits and a float that is not finite go
// out as their text, and no value raises.
func TestSetCutsATextAndSendsTheValuesOfNoTypeAsText(t *testing.T) {
	got := runTraced(t, nil, true, `
with sealab.span("bounds") as u:
    u.set("é" * 200, "v")
    u.set("v", "x" + "é" * 3000)
    u.set("lone", "a\ud800b")
    u.set("high", 1 << 63)
    u.set("low", -(1 << 63) - 1)
    u.set("huge", 1 << 100000)
    u.set("nan", float("nan"))
    u.set("inf", float("inf"))
    u.set("ninf", float("-inf"))
print("{}")
`)
	have := attrsOf(t, spansOf(t, got.exports[0])[0])
	str := func(k string) string {
		s, _ := have[k].(map[string]any)["stringValue"].(string)
		return s
	}
	if _, ok := have[strings.Repeat("é", 128)]; !ok || len(have) != 9 {
		t.Errorf("the span has the attributes %v, want the key cut to 128 characters", have)
	}
	if v := str("v"); v != "x"+strings.Repeat("é", 2047) {
		t.Errorf("the value has %d bytes, want 4095 of whole characters", len(v))
	}
	if str("lone") != "a�b" {
		t.Errorf("a lone surrogate gives %q, want U+FFFD", str("lone"))
	}
	for k, w := range map[string]string{"high": "9223372036854775808", "low": "-9223372036854775809", "nan": "nan", "inf": "inf", "ninf": "-inf"} {
		if str(k) != w {
			t.Errorf("attribute %q is %v, want the stringValue %q", k, have[k], w)
		}
	}
	if len(str("huge")) == 0 || len(str("huge")) > 4096 {
		t.Errorf("an int of 100000 bits gives a text of %d bytes, want 1 to 4096", len(str("huge")))
	}
}

// A unit takes 64 keys and drops those above; a key that it holds is still
// replaced when it is full.
func TestAUnitTakesAtMost64Keys(t *testing.T) {
	got := runTraced(t, nil, true, `
with sealab.span("many") as u:
    for i in range(100):
        u.set("k%d" % i, i)
    u.set("k0", "again")
print("{}")
`)
	have := attrsOf(t, spansOf(t, got.exports[0])[0])
	if len(have) != 64 {
		t.Fatalf("the span has %d attributes, want 64", len(have))
	}
	if _, ok := have["k63"]; !ok {
		t.Errorf("the span lacks k63, the 64th key")
	}
	if _, ok := have["k64"]; ok {
		t.Errorf("the span has k64, the 65th key")
	}
	if b, _ := json.Marshal(have["k0"]); string(b) != `{"stringValue":"again"}` {
		t.Errorf("k0 is %s, want the replaced value", b)
	}
}

// set works from the entry to the end: before and after, it raises
// RuntimeError, and what it raises there leaves no attribute.
func TestSetWorksOnlyBetweenTheEntryAndTheEnd(t *testing.T) {
	got := runTraced(t, nil, true, `
out = {}
def tries(label, u):
    try:
        u.set("late", 1)
        out[label] = "set"
    except RuntimeError:
        out[label] = "RuntimeError"
    except BaseException as e:
        out[label] = type(e).__name__
u = sealab.span("window")
tries("before", u)
with u:
    u.set("in", 1)
tries("after", u)
try:
    with sealab.span("fails") as w:
        raise KeyError("k")
except KeyError:
    pass
tries("after failure", w)
print(json.dumps(out))
`)
	for _, label := range []string{"before", "after", "after failure"} {
		if got.out[label] != "RuntimeError" {
			t.Errorf("set %s gives %v, want RuntimeError", label, got.out[label])
		}
	}
	if len(got.exports) != 2 {
		t.Fatalf("the receiver got %d exports, want 2", len(got.exports))
	}
	if have := attrsOf(t, spansOf(t, got.exports[0])[0]); len(have) != 1 || have["in"] == nil {
		t.Errorf("the span has the attributes %v, want in alone", have)
	}
}

// With an exception, error.type is the module's and wins over the program's;
// with none, the program's value stays. A key that starts with sealab. is
// sent as it is.
func TestErrorTypeOfAnExceptionWinsOverASet(t *testing.T) {
	got := runTraced(t, nil, true, `
with sealab.span("well") as u:
    u.set("error.type", "mine")
    u.set("sealab.label", "x")
try:
    with sealab.span("fails") as u:
        u.set("error.type", "mine")
        u.set("kept", 1)
        raise KeyError("k")
except KeyError:
    pass
print("{}")
`)
	if len(got.exports) != 2 {
		t.Fatalf("the receiver got %d exports, want 2", len(got.exports))
	}
	well := attrsOf(t, spansOf(t, got.exports[0])[0])
	if b, _ := json.Marshal(well["error.type"]); string(b) != `{"stringValue":"mine"}` {
		t.Errorf("with no exception error.type is %s, want the program's", b)
	}
	if b, _ := json.Marshal(well["sealab.label"]); string(b) != `{"stringValue":"x"}` {
		t.Errorf("sealab.label is %s, want it sent as it is", b)
	}
	failed := attrsOf(t, spansOf(t, got.exports[1])[0])
	if b, _ := json.Marshal(failed["error.type"]); string(b) != `{"stringValue":"KeyError"}` {
		t.Errorf("with an exception error.type is %s, want KeyError", b)
	}
	if failed["kept"] == nil {
		t.Errorf("the span lost the other attributes: %v", failed)
	}
}
