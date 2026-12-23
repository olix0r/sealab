package linker

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// callMaps waits until log holds n lines of a call, and returns each line
// with every attribute that it has.
func callMaps(t *testing.T, log *syncBuffer, n int) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		var lines []map[string]any
		for raw := range strings.SplitSeq(strings.TrimSpace(log.String()), "\n") {
			if raw == "" {
				continue
			}
			var line map[string]any
			if err := json.Unmarshal([]byte(raw), &line); err != nil {
				t.Fatal(err)
			}
			if line["msg"] == "call" {
				lines = append(lines, line)
			}
		}
		if len(lines) >= n || time.Now().After(deadline) {
			if len(lines) != n {
				t.Fatalf("the log holds %d lines of a call, want %d: %v", len(lines), n, lines)
			}
			return lines
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// seeing returns a service that sends the header of each call to seen, reads
// the body, and answers with answer.
func seeing(seen chan<- http.Header, answer string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		seen <- r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, answer)
	})
}

func post(extra, body string) string {
	return "POST /" + readService + "/List HTTP/1.1\r\nHost: sealab\r\n" + extra + "Content-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + body
}

const (
	clientTrace = "4bf92f3577b34da6a3ce929d0e0e4736"
	clientSpan  = "00f067aa0ba902b7"
)

// A service gets one trace context: the client's trace, and the Linker's own
// span of the call as the parent. The line of the call has the same ids, so
// one id joins the line of the Linker and the line of the service.
func TestACallCarriesTheClientsTraceToTheServiceAndItsLineSaysIt(t *testing.T) {
	seen := make(chan http.Header, 1)
	const body, answer = `{"a":"bcdef"}`, `{"runs":[]}`
	socket, log := realmOver(t, seeing(seen, answer))
	got := exchange(t, socket, post("traceparent: 00-"+clientTrace+"-"+clientSpan+"-00\r\ntracestate: vendor=x\r\n", body), 1, "POST")
	if len(got) != 1 || got[0].status != http.StatusOK {
		t.Fatalf("answers %v, want 200", statuses(got))
	}
	h := <-seen
	tp, ok := service.ParseTraceParent(h.Values(service.TraceHeader))
	if !ok {
		t.Fatalf("the service got the trace context %q, want one valid value", h.Values(service.TraceHeader))
	}
	if tp.TraceID != clientTrace || tp.Flags != "00" {
		t.Fatalf("the service got %+v, want the client's trace and flags", tp)
	}
	if tp.SpanID == clientSpan {
		t.Fatal("the service got the client's span as its parent, want the Linker's")
	}
	if v := h.Values(service.TraceStateHeader); len(v) != 1 || v[0] != "vendor=x" {
		t.Fatalf("the service got the trace state %q, want the client's", v)
	}
	line := callMaps(t, log, 1)[0]
	for name, want := range map[string]any{
		"trace_id":       clientTrace,
		"span_id":        tp.SpanID,
		"parent_span_id": clientSpan,
		"bytes_up":       float64(len(body)),
		"bytes_down":     float64(len(answer)),
		"service":        readService,
		"endpoint":       "List",
		"status":         float64(http.StatusOK),
		"host_service":   readService,
	} {
		if line[name] != want {
			t.Errorf("the line has %s %v, want %v: %v", name, line[name], want, line)
		}
	}
	if d, ok := line["duration"].(float64); !ok || d <= 0 {
		t.Errorf("the line has the duration %v, want a time above 0: %v", line["duration"], line)
	}
	// demo/demo.sh reads the status and the service of the host as one
	// run of the line, so nothing stands between the two.
	if run := `"status":200,"host_service":"` + readService + `"`; !strings.Contains(log.String(), run) {
		t.Errorf("the line is %s, want the run %s", log.String(), run)
	}
}

// A call with no trace context, or with one that is not valid, starts a new
// trace. No part of the client's value reaches the service, and its trace
// state does not either.
func TestACallWithNoValidTraceContextStartsANewTrace(t *testing.T) {
	valid := "00-" + clientTrace + "-" + clientSpan + "-01"
	for name, extra := range map[string]string{
		"no context":         "",
		"a trace state only": "tracestate: vendor=x\r\n",
		"another version":    "traceparent: 01-" + clientTrace + "-" + clientSpan + "-01\r\ntracestate: vendor=x\r\n",
		"a trace of zeros":   "traceparent: 00-00000000000000000000000000000000-" + clientSpan + "-01\r\n",
		"two contexts":       "traceparent: " + valid + "\r\ntraceparent: " + valid + "\r\ntracestate: vendor=x\r\n",
		"junk":               "traceparent: junk\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			seen := make(chan http.Header, 1)
			socket, log := realmOver(t, seeing(seen, `{}`))
			got := exchange(t, socket, post(extra, `{}`), 1, "POST")
			if len(got) != 1 || got[0].status != http.StatusOK {
				t.Fatalf("answers %v, want 200", statuses(got))
			}
			h := <-seen
			tp, ok := service.ParseTraceParent(h.Values(service.TraceHeader))
			if !ok {
				t.Fatalf("the service got the trace context %q, want one valid value", h.Values(service.TraceHeader))
			}
			if tp.TraceID == clientTrace || tp.SpanID == clientSpan || tp.Flags != "01" {
				t.Fatalf("the service got %+v, want a new trace", tp)
			}
			if v := h.Values(service.TraceStateHeader); len(v) != 0 {
				t.Fatalf("the service got the trace state %q with a trace that is not the client's", v)
			}
			line := callMaps(t, log, 1)[0]
			if line["trace_id"] != tp.TraceID || line["span_id"] != tp.SpanID {
				t.Fatalf("the line has the trace %v and the span %v, want %s and %s", line["trace_id"], line["span_id"], tp.TraceID, tp.SpanID)
			}
			if p, ok := line["parent_span_id"]; ok {
				t.Fatalf("the line names the parent %v of a trace that the Linker started", p)
			}
		})
	}
}

// A call that the Linker answers itself has a trace and a span too, and the
// bytes of the Linker's own answer.
func TestTheLineOfACallThatTheLinkerAnswersHasATrace(t *testing.T) {
	seen := make(chan http.Header, 1)
	socket, log := realmOver(t, seeing(seen, `{}`))
	raw := "POST /other.Name/List HTTP/1.1\r\nHost: sealab\r\ntraceparent: 00-" + clientTrace + "-" + clientSpan + "-01\r\nContent-Length: 2\r\n\r\n{}"
	got := exchange(t, socket, raw, 1, "POST")
	if len(got) != 1 || got[0].status != http.StatusNotFound {
		t.Fatalf("answers %v, want 404", statuses(got))
	}
	line := callMaps(t, log, 1)[0]
	if line["trace_id"] != clientTrace || line["parent_span_id"] != clientSpan {
		t.Fatalf("the line is %v, want the client's trace and span", line)
	}
	if s, _ := line["span_id"].(string); len(s) != 16 || s == clientSpan {
		t.Fatalf("the line has the span %q, want one of the Linker's own", s)
	}
	if down, _ := line["bytes_down"].(float64); down <= 0 {
		t.Fatalf("the line has bytes_down %v, want the bytes of the refusal", line["bytes_down"])
	}
	if up, ok := line["bytes_up"].(float64); !ok || up != 0 {
		t.Fatalf("the line has bytes_up %v, want 0: the Linker read no byte of the body", line["bytes_up"])
	}
	if _, ok := line["duration"].(float64); !ok {
		t.Fatalf("the line has no duration: %v", line)
	}
}

// The line of a relay that aborts is still written, with the trace and the
// bytes that passed before the abort.
func TestTheLineOfARelayThatAbortsHasItsTraceAndItsBytes(t *testing.T) {
	const part = `{"runs":`
	socket, log := realmOver(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// The service promises a body that it does not send.
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			panic(err)
		}
		buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n" + part)
		buf.Flush()
		conn.Close()
	}))
	exchange(t, socket, post("traceparent: 00-"+clientTrace+"-"+clientSpan+"-01\r\n", `{}`), 1, "POST")
	line := callMaps(t, log, 1)[0]
	if line["aborted"] != true || line["trace_id"] != clientTrace {
		t.Fatalf("the line is %v, want aborted and the client's trace", line)
	}
	if line["bytes_down"] != float64(len(part)) {
		t.Fatalf("the line has bytes_down %v, want %d", line["bytes_down"], len(part))
	}
	if _, ok := line["duration"].(float64); !ok {
		t.Fatalf("the line has no duration: %v", line)
	}
}

// spawnWith starts a task in the realm dev through the root, with the
// header lines of extra, and returns the environment that the Runner got.
func spawnWith(t *testing.T, l *Linker, fr *fakeRunner, extra http.Header, body string) map[string]string {
	t.Helper()
	r := httptest.NewRequest("POST", "http://sealab"+taskSvc+"/Spawn", strings.NewReader(body))
	for name, values := range extra {
		r.Header[name] = values
	}
	w := httptest.NewRecorder()
	l.Root().ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("Spawn %s: answer %d %s", body, w.Code, w.Body)
	}
	return startedEnv(t, fr)
}

// A task has the trace context of the call that started it, in the variable
// TRACEPARENT: the trace of the call, and the Linker's span of the call as
// the parent. The line of the call has the same span, so a trace that a
// program of the task sends is below a line of the journal.
func TestATaskHasTheTraceContextOfTheCallThatStartedIt(t *testing.T) {
	fr := newFakeRunner()
	log := &syncBuffer{}
	l, _ := newTestLinker(t, fr, func(c *Config) { c.Log = slog.New(slog.NewJSONHandler(log, nil)) })
	newNamed(t, rootCaller(l), `{"name":"dev","bind":["sealab.task"],"env":{"MODE":"realm"}}`)
	spanOfSpawn := func() string {
		t.Helper()
		span := ""
		for raw := range strings.SplitSeq(strings.TrimSpace(log.String()), "\n") {
			var line map[string]any
			if json.Unmarshal([]byte(raw), &line) == nil && line["msg"] == "call" && line["endpoint"] == "Spawn" {
				span, _ = line["span_id"].(string)
			}
		}
		return span
	}

	env := spawnWith(t, l, fr, http.Header{"Traceparent": {"00-" + clientTrace + "-" + clientSpan + "-01"}}, `{"realm":"dev","image":"img"}`)
	tp, ok := service.ParseTraceParent([]string{env[service.TraceEnv]})
	if !ok {
		t.Fatalf("the task has %s %q, want one valid trace context: %v", service.TraceEnv, env[service.TraceEnv], env)
	}
	if tp.TraceID != clientTrace || tp.Flags != "01" {
		t.Errorf("the task has %+v, want the client's trace and flags", tp)
	}
	if tp.SpanID == clientSpan {
		t.Error("the task has the client's span as its parent, want the Linker's")
	}
	lastLife := func() (parent, span string) {
		t.Helper()
		starts := fr.started()
		_, parent, span = lifeIDs(t, l, starts[len(starts)-1].ID)
		return parent, span
	}
	// The task's programs are below the span of the task's life, which is
	// below the Linker's span of the call.
	if parent, life := lastLife(); spanOfSpawn() != parent || tp.SpanID != life {
		t.Errorf("the line of the call has the span %q, the life of the task is %q below %q, and the task has the parent %q", spanOfSpawn(), life, parent, tp.SpanID)
	}
	if env["MODE"] != "realm" {
		t.Errorf("the task has the environment %v, want the realm's too", env)
	}

	// A call with no trace context starts a trace, and the task is in it.
	env = spawnWith(t, l, fr, nil, `{"realm":"dev","image":"img"}`)
	fresh, ok := service.ParseTraceParent([]string{env[service.TraceEnv]})
	if !ok || fresh.TraceID == clientTrace {
		t.Fatalf("the task has %s %q, want a new trace", service.TraceEnv, env[service.TraceEnv])
	}
	if parent, life := lastLife(); spanOfSpawn() != parent || fresh.SpanID != life {
		t.Errorf("the line of the call has the span %q, the life of the task is %q below %q, and the task has the parent %q", spanOfSpawn(), life, parent, fresh.SpanID)
	}

	// A maker that names the variable chooses the trace and its flags, and
	// the task's programs are below the span of the task's life in it.
	const own = "00-11111111111111111111111111111111-2222222222222222-01"
	env = spawnWith(t, l, fr, nil, `{"realm":"dev","image":"img","env":{"TRACEPARENT":"`+own+`"}}`)
	if _, life := lastLife(); env[service.TraceEnv] != "00-11111111111111111111111111111111-"+life+"-01" {
		t.Errorf("the task has %s %q, want the trace of its own env below the span %s of its life", service.TraceEnv, env[service.TraceEnv], life)
	}
}

// A realm's environment that names the variable chooses the trace of its
// tasks, as a task's own does: the maker of the realm chose it. Each task's
// programs are below the span of that task's life.
func TestATaskIsBelowItsLifeInTheTraceOfItsRealmsEnvironment(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	const own = "00-33333333333333333333333333333333-4444444444444444-00"
	newNamed(t, rootCaller(l), `{"name":"dev","bind":["sealab.task"],"env":{"TRACEPARENT":"`+own+`"}}`)
	env := spawnWith(t, l, fr, http.Header{"Traceparent": {"00-" + clientTrace + "-" + clientSpan + "-01"}}, `{"realm":"dev","image":"img"}`)
	starts := fr.started()
	_, parent, life := lifeIDs(t, l, starts[len(starts)-1].ID)
	if env[service.TraceEnv] != "00-33333333333333333333333333333333-"+life+"-00" || parent != "4444444444444444" {
		t.Fatalf("the task has %s %q and its life is below %s, want the trace of its realm's environment below the span %s of its life, which is below the maker's span", service.TraceEnv, env[service.TraceEnv], parent, life)
	}
}

// A task of Run has the trace context of its call, as a task of Spawn has.
func TestATaskOfRunHasTheTraceContextOfTheCall(t *testing.T) {
	fr, _, socket := runRig(t)
	r, err := http.NewRequest("POST", "http://sealab"+taskSvc+"/Run", strings.NewReader(runBody))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set(service.TraceHeader, "00-"+clientTrace+"-"+clientSpan+"-01")
	resp, err := clientH2(socket).Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	id := resp.Header.Get(TaskHeader)
	if resp.StatusCode != http.StatusOK || id == "" {
		t.Fatalf("answer %d, headers %v", resp.StatusCode, resp.Header)
	}
	defer endFrames(t, fr.pipe(t, id))
	env := startedEnv(t, fr)
	tp, ok := service.ParseTraceParent([]string{env[service.TraceEnv]})
	if !ok {
		t.Fatalf("the task has %s %q, want one valid trace context: %v", service.TraceEnv, env[service.TraceEnv], env)
	}
	if tp.TraceID != clientTrace || tp.Flags != "01" {
		t.Errorf("the task has %+v, want the client's trace and flags", tp)
	}
	if tp.SpanID == clientSpan {
		t.Error("the task has the client's span as its parent, want the Linker's")
	}
}

// A client that names traceparent in Connection asks each hop to remove the
// header. The Linker reads the trace before it removes the header, so the
// call stays in the client's trace, at the service and in the line.
func TestATraceContextThatConnectionNamesStillNamesTheTrace(t *testing.T) {
	seen := make(chan http.Header, 1)
	socket, log := realmOver(t, seeing(seen, `{}`))
	got := exchange(t, socket, post("Connection: traceparent\r\ntraceparent: 00-"+clientTrace+"-"+clientSpan+"-01\r\n", `{}`), 1, "POST")
	if len(got) != 1 || got[0].status != http.StatusOK {
		t.Fatalf("answers %v, want 200", statuses(got))
	}
	h := <-seen
	tp, ok := service.ParseTraceParent(h.Values(service.TraceHeader))
	if !ok || tp.TraceID != clientTrace || tp.SpanID == clientSpan {
		t.Fatalf("the service got the trace context %q, want the client's trace below the Linker's span", h.Values(service.TraceHeader))
	}
	line := callMaps(t, log, 1)[0]
	if line["trace_id"] != clientTrace || line["parent_span_id"] != clientSpan || line["span_id"] != tp.SpanID {
		t.Fatalf("the line is %v, want the client's trace and span, and the span that the service got", line)
	}
}

// bytes_up is the bytes of the body that the Linker read, and no length that
// the client stated: a service that answers before the body ends leaves the
// rest unread.
func TestTheLineOfAnAnswerBeforeTheBodysEndHasTheBytesThatWereRead(t *testing.T) {
	const part = "0123456789"
	socket, log := realmOver(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadFull(r.Body, make([]byte, len(part))); err != nil {
			panic(err)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{}`)
	}))
	raw := "POST /" + readService + "/List HTTP/1.1\r\nHost: sealab\r\nContent-Length: 100\r\n\r\n" + part
	got := exchange(t, socket, raw, 1, "POST")
	if len(got) != 1 || got[0].status != http.StatusOK {
		t.Fatalf("answers %v, want 200", statuses(got))
	}
	line := callMaps(t, log, 1)[0]
	if line["bytes_up"] != float64(len(part)) {
		t.Fatalf("the line has bytes_up %v, want %d: %v", line["bytes_up"], len(part), line)
	}
}
