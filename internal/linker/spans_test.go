package linker

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/service"
)

// The telemetry service has a name of today, and a program of the host
// serves it. A realm binds it as it binds a service of the Linker's own, and
// as it binds any name: under its own name, under another, and beside
// another name that starts with sealab.
func TestARealmBindsTheTelemetryServiceAsAnyName(t *testing.T) {
	for name, c := range map[string]struct {
		bound boundNames
		ok    bool
	}{
		"its own name":           {boundNames{host.TelemetryWriteName: host.TelemetryWriteName}, true},
		"another name for it":    {boundNames{"telemetry": host.TelemetryWriteName}, true},
		"its name for another":   {boundNames{host.TelemetryWriteName: serviceA}, true},
		"a name below it":        {boundNames{host.TelemetryWriteName + ".x": host.TelemetryWriteName + ".x"}, true},
		"its name in upper case": {boundNames{"Sealab.telemetry": "Sealab.telemetry"}, true},
	} {
		if err := c.bound.check(); (err == nil) != c.ok {
			t.Errorf("%s: the check of a bind gives %v", name, err)
		}
	}
	// The Linker sends its own spans to the service too, so the channel
	// has room for them.
	seen := make(chan http.Header, 16)
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, func(c *Config) {
		c.Services.(*fakeHost).put(host.TelemetryWriteName, seeing(seen, `{}`))
	})
	// The host's socket lists it with the other services.
	names := readRoot(t, mustCall(t, rootCaller(l), "GET", "/", "")).names()
	if !slices.Contains(names, telWrite) {
		t.Fatalf("the host's socket lists %v, want %s among them", names, telWrite)
	}
	// A task of a realm that holds the name reaches the service, which
	// learns the task's path.
	id := startTask(t, rootCaller(l), `["/`+host.TelemetryWriteName+`"]`)
	a := mustCall(t, socketCaller(socketOf(dir, id)), "POST", "/"+host.TelemetryWriteName+"/Traces", `{}`)
	if a.status != http.StatusOK {
		t.Fatalf("the call of %s answers %d %s", host.TelemetryWriteName, a.status, a.body)
	}
	var fromTask http.Header
	for fromTask == nil {
		// An export of the Linker's own has the speaker, and the task's
		// call has none.
		if h := <-seen; h.Get(service.SpeakerHeader) == "" {
			fromTask = h
		}
	}
	if got, want := fromTask.Get(service.ScopeHeader), "/"+realmOfTask(t, l, id)+"/"+id; got != want {
		t.Fatalf("the service learns the path %q, want %q", got, want)
	}
	// A realm that does not hold it does not reach it.
	other := startTask(t, rootCaller(l), `["/`+serviceA+`"]`)
	if a := mustCall(t, socketCaller(socketOf(dir, other)), "POST", "/"+host.TelemetryWriteName+"/Traces", `{}`); a.status != http.StatusNotFound {
		t.Fatalf("a realm without the name gets %d %s, want not_found", a.status, a.body)
	}
}

// sent is one export that the stand-in for the telemetry service took.
type sent struct {
	path, speaker, contentType string
	spans                      []map[string]any
	// records are the log records of an export of logs.
	records []map[string]any
}

// names returns the name of each span of the export.
func (s sent) names() []string {
	var out []string
	for _, sp := range s.spans {
		name, _ := sp["name"].(string)
		out = append(out, name)
	}
	return out
}

// attr returns the value of an attribute of a span, as its text.
func attr(sp map[string]any, key string) string {
	list, _ := sp["attributes"].([]any)
	for _, a := range list {
		kv, _ := a.(map[string]any)
		if kv["key"] == key {
			value, _ := kv["value"].(map[string]any)
			for _, v := range value {
				text, _ := v.(string)
				return text
			}
		}
	}
	return ""
}

// telemetryStandIn is a telemetry service of the host that gives each
// export of spans to got, and answers with status. It waits for room in got
// as long as the context of the export lasts.
func telemetryStandIn(got chan<- sent, status int) http.Handler {
	return telemetryStandInLogs(got, nil, status)
}

// telemetryStandInLogs is telemetryStandIn, and it gives each export of logs
// to logs, when logs is not nil and has room: a test that reads no logs
// holds no sender.
func telemetryStandInLogs(got, logs chan<- sent, status int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var doc struct {
			ResourceSpans []struct {
				ScopeSpans []struct {
					Spans []map[string]any `json:"spans"`
				} `json:"scopeSpans"`
			} `json:"resourceSpans"`
			ResourceLogs []struct {
				ScopeLogs []struct {
					LogRecords []map[string]any `json:"logRecords"`
				} `json:"scopeLogs"`
			} `json:"resourceLogs"`
		}
		json.NewDecoder(r.Body).Decode(&doc)
		s := sent{path: r.Header.Get(service.ScopeHeader), speaker: strings.Join(r.Header.Values(service.SpeakerHeader), ","), contentType: r.Header.Get("Content-Type")}
		for _, res := range doc.ResourceSpans {
			for _, scope := range res.ScopeSpans {
				s.spans = append(s.spans, scope.Spans...)
			}
		}
		for _, res := range doc.ResourceLogs {
			for _, scope := range res.ScopeLogs {
				s.records = append(s.records, scope.LogRecords...)
			}
		}
		switch r.URL.Path {
		case "/" + host.TelemetryWriteName + "/Traces":
			// A relay ends with its request, and Close of the Linker counts on
			// that. A bare send holds Close forever in a test that makes more
			// exports than got holds and reads none.
			select {
			case got <- s:
			case <-r.Context().Done():
				return
			}
		case "/" + host.TelemetryWriteName + "/Logs":
			if logs != nil {
				select {
				case logs <- s:
				default:
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		io.WriteString(w, "{}")
	})
}

// next waits for the next export.
func next(t *testing.T, got <-chan sent) sent {
	t.Helper()
	select {
	case s := <-got:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("the telemetry service got no export")
		return sent{}
	}
}

// none checks that no export comes.
func none(t *testing.T, got <-chan sent) {
	t.Helper()
	select {
	case s := <-got:
		t.Fatalf("the telemetry service got the spans %v of %s, want none", s.names(), s.path)
	case <-time.After(150 * time.Millisecond):
	}
}

// The Linker sends a span of a call to the telemetry service of the host. The
// span has the ids of the line of the call, the path of the caller is the
// path of the export, and the Linker states that the system speaks.
func TestTheLinkerSendsASpanOfACall(t *testing.T) {
	got := make(chan sent, 16)
	log := &syncBuffer{}
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, func(c *Config) {
		c.Log = slog.New(slog.NewJSONHandler(log, nil))
		c.Services.(*fakeHost).put(host.TelemetryWriteName, telemetryStandIn(got, http.StatusOK))
	})
	// The task is started through the host's socket: New makes no span,
	// and Spawn makes one, in the path of the root.
	id := startTask(t, rootCaller(l), `["/`+serviceA+`"]`)
	run := next(t, got)
	if run.path != "/" || run.speaker != service.SpeakerSystem || !slices.Equal(run.names(), []string{keyShown(TaskService) + "/Spawn"}) {
		t.Fatalf("the start of a task gives the spans %v of %q as %q, want the one of Spawn, of /, as the system", run.names(), run.path, run.speaker)
	}
	// A call of the task has the task's path.
	if a := mustCall(t, socketCaller(socketOf(dir, id)), "POST", "/"+serviceA+"/Echo", `{"a":1}`); a.status != http.StatusOK {
		t.Fatalf("the call answers %d %s", a.status, a.body)
	}
	call := next(t, got)
	if want := "/" + realmOfTask(t, l, id) + "/" + id; call.path != want || call.speaker != service.SpeakerSystem || call.contentType != "application/json" {
		t.Fatalf("the export is of %q as %q in %q, want %q as the system in JSON", call.path, call.speaker, call.contentType, want)
	}
	if len(call.spans) != 1 {
		t.Fatalf("the export has the spans %v, want one", call.names())
	}
	sp := call.spans[0]
	var line map[string]any
	for _, l := range callMaps(t, log, 3) {
		if l["endpoint"] == "Echo" {
			line = l
		}
	}
	for name, want := range map[string]any{
		"traceId": line["trace_id"],
		"spanId":  line["span_id"],
		"name":    serviceA + "/Echo",
	} {
		if sp[name] != want {
			t.Errorf("the span has %s %v, want %v: %v", name, sp[name], want, sp)
		}
	}
	// A call with no trace context is in the trace of its task, below the
	// span of the task's life, which is below the span of the Spawn.
	if _, parent, life := lifeIDs(t, l, id); sp["traceId"] != run.spans[0]["traceId"] || sp["parentSpanId"] != life || parent != run.spans[0]["spanId"] {
		t.Errorf("the span of a call with no trace context is %v, and the life of its task is %s below %s: want the trace of the Spawn, the call below the life, and the life below the Spawn %v", sp, life, parent, run.spans[0])
	}
	if _, has := sp["status"]; has {
		t.Errorf("the span of a call that the service answered has a status: %v", sp)
	}
	for key, want := range map[string]string{"sealab.service": serviceA, "sealab.host_service": serviceA, "sealab.endpoint": "Echo", "http.response.status_code": "200",
		"sealab.bytes_up":   fmt.Sprint(line["bytes_up"]),
		"sealab.bytes_down": fmt.Sprint(line["bytes_down"]),
	} {
		if got := attr(sp, key); got != want {
			t.Errorf("the span has %s %q, want %q", key, got, want)
		}
	}
	start, _ := sp["startTimeUnixNano"].(string)
	end, _ := sp["endTimeUnixNano"].(string)
	if len(start) != 19 || len(end) != 19 || end < start {
		t.Errorf("the span is from %q to %q, want two instants in nanoseconds", start, end)
	}
	// A call with a trace context is below the caller's span.
	exchange(t, socketOf(dir, id), "POST /"+serviceA+"/Echo HTTP/1.1\r\nHost: sealab\r\ntraceparent: 00-"+clientTrace+"-"+clientSpan+"-01\r\nContent-Length: 2\r\n\r\n{}", 1, "POST")
	if sp := next(t, got).spans[0]; sp["traceId"] != clientTrace || sp["parentSpanId"] != clientSpan {
		t.Errorf("the span of a call below a span is %v, want the caller's trace and span above it", sp)
	}
}

// A read of the system's own services makes no span, and a call of the
// telemetry service makes none. A call that names no endpoint, and one that
// the realm does not hold, make none. A call of a held name whose service
// fails makes a span that says so.
func TestWhichCallsMakeASpan(t *testing.T) {
	got := make(chan sent, 16)
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.Services.(*fakeHost).put(host.TelemetryWriteName, telemetryStandIn(got, http.StatusOK))
		c.Services.(*fakeHost).put("test.Fails", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeError(w, http.StatusBadGateway, "unavailable", "the provider is down")
		}))
	})
	task := socketCaller(socketOf(dir, startTask(t, rootCaller(l), `["/`+RealmService+`","/`+TaskService+`","/`+VolumeService+`","/`+serviceA+`","/test.Fails","/`+host.TelemetryWriteName+`"]`)))
	next(t, got)
	for _, call := range [][2]string{
		{"POST", "/" + RealmService + "/List"},
		{"POST", "/" + TaskService + "/List"},
		{"POST", "/" + VolumeService + "/List"},
		{"GET", "/"},
		{"GET", "/" + serviceA},
		{"POST", "/test.Absent/Echo"},
		{"POST", "/" + host.TelemetryWriteName + "/Logs"},
	} {
		// The refusal of a name that the realm does not hold is the one
		// answer here that is not 200.
		if a := mustCall(t, task, call[0], call[1], `{}`); (a.status != http.StatusOK) != (call[1] == "/test.Absent/Echo") {
			t.Fatalf("%s %s answers %d %s", call[0], call[1], a.status, a.body)
		}
	}
	none(t, got)
	mustCall(t, task, "POST", "/test.Fails/Call", `{}`)
	failed := next(t, got)
	if !slices.Equal(failed.names(), []string{"test.Fails/Call"}) {
		t.Fatalf("the spans are %v, want the one of the call that failed", failed.names())
	}
	status, _ := failed.spans[0]["status"].(map[string]any)
	if status["code"] != float64(2) || attr(failed.spans[0], "http.response.status_code") != "502" {
		t.Errorf("the span of a call that failed is %v, want the status of an error and 502", failed.spans[0])
	}
}

// With no telemetry service on the host the Linker makes no span. When the
// service comes, the next call has one: the Linker reads the host at each
// call.
func TestWithNoTelemetryServiceNoSpanIsMade(t *testing.T) {
	got := make(chan sent, 16)
	var table *fakeHost
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) { table = c.Services.(*fakeHost) })
	task := socketCaller(socketOf(dir, startTask(t, rootCaller(l), `["/`+serviceA+`"]`)))
	for range 3 {
		mustCall(t, task, "POST", "/"+serviceA+"/Echo", `{}`)
	}
	if n := len(l.spans.queue); n != 0 || l.spans.dropped.Load() != 0 {
		t.Fatalf("with no telemetry service, %d spans wait and %d are dropped, want none made", n, l.spans.dropped.Load())
	}
	table.put(host.TelemetryWriteName, telemetryStandIn(got, http.StatusOK))
	mustCall(t, task, "POST", "/"+serviceA+"/Echo", `{}`)
	if s := next(t, got); !slices.Equal(s.names(), []string{serviceA + "/Echo"}) {
		t.Fatalf("the spans are %v, want the one of the call", s.names())
	}
}

// No caller states the speaker: the Linker removes the header from a call
// that it forwards, from a realm's socket and from the host's.
func TestACallerCannotStateTheSpeaker(t *testing.T) {
	seen := make(chan http.Header, 2)
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.Services.(*fakeHost).put("test.Sees", seeing(seen, `{}`))
	})
	id := startTask(t, rootCaller(l), `["/test.Sees"]`)
	socket := socketOf(dir, id)
	raw := "POST /test.Sees/Call HTTP/1.1\r\nHost: sealab\r\nSealab-Speaker: system\r\nsealab-speaker: system\r\nContent-Length: 2\r\n\r\n{}"
	if got := exchange(t, socket, raw, 1, "POST"); len(got) != 1 || got[0].status != http.StatusOK {
		t.Fatalf("answers %v, want 200", statuses(got))
	}
	r := httptest.NewRequest("POST", "http://sealab/test.Sees/Call", strings.NewReader(`{}`))
	r.Header.Set(service.SpeakerHeader, service.SpeakerSystem)
	l.Root().ServeHTTP(httptest.NewRecorder(), r)
	for range 2 {
		if h := <-seen; len(h.Values(service.SpeakerHeader)) != 0 {
			t.Fatalf("the service got the speaker %q from a caller, want none", h.Values(service.SpeakerHeader))
		}
	}
}

// A telemetry service that does not answer holds no call: the one export
// that the Linker has given it waits, the queue fills, and each further call
// still returns at once and drops its span. A stop of the Linker ends the
// export that waits.
func TestATelemetryServiceThatDoesNotAnswerHoldsNoCall(t *testing.T) {
	old := spanTimeout
	spanTimeout = time.Minute
	t.Cleanup(func() { spanTimeout = old })
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.Services.(*fakeHost).put(host.TelemetryWriteName, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}))
	})
	// The span of the Spawn is the export that waits.
	task := socketCaller(socketOf(dir, startTask(t, rootCaller(l), `["/`+serviceA+`"]`)))
	done := make(chan int, 1)
	go func() {
		for range spanQueue + 100 {
			if a, err := task("POST", "/"+serviceA+"/Echo", `{}`); err != nil || a.status != http.StatusOK {
				done <- a.status
				return
			}
		}
		done <- http.StatusOK
	}()
	select {
	case code := <-done:
		if code != http.StatusOK {
			t.Fatalf("a call answers %d", code)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the calls wait for a telemetry service that does not answer")
	}
	// One export holds at most spanBatch spans and the queue spanQueue, so
	// the rest are dropped.
	if n := l.spans.dropped.Load(); n < 100-spanBatch {
		t.Fatalf("%d spans are dropped, want at least %d", n, 100-spanBatch)
	}
	stopped := make(chan struct{})
	go func() {
		l.Close()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("the Linker does not stop while an export waits")
	}
}

// A telemetry service that refuses an export loses the spans of it, and the
// Linker counts them.
func TestAnExportThatIsRefusedIsCounted(t *testing.T) {
	old := spanReport
	spanReport = 0
	t.Cleanup(func() { spanReport = old })
	log := &syncBuffer{}
	got := make(chan sent, 16)
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.Log = slog.New(slog.NewJSONHandler(log, nil))
		c.Services.(*fakeHost).put(host.TelemetryWriteName, telemetryStandIn(got, http.StatusServiceUnavailable))
	})
	// The start of a task is two exports, the span of the Spawn and the
	// record of the task's start, and each is counted.
	task := socketCaller(socketOf(dir, startTask(t, rootCaller(l), `["/`+serviceA+`"]`)))
	next(t, got)
	wantDropped(t, log, 2)
	mustCall(t, task, "POST", "/"+serviceA+"/Echo", `{}`)
	next(t, got)
	wantDropped(t, log, 3)
}

// The Linker's export goes through the relay that every call of a service
// of the host goes through, to the socket of the telemetry service.
func TestTheLinkersExportGoesThroughTheSocketOfTheService(t *testing.T) {
	got := make(chan sent, 16)
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.Services.(*fakeHost).put(host.TelemetryWriteName, Upstream(serveUnix(t, telemetryStandIn(got, http.StatusOK))))
	})
	id := startTask(t, rootCaller(l), `["/`+serviceA+`"]`)
	next(t, got)
	task, path := socketCaller(socketOf(dir, id)), "/"+realmOfTask(t, l, id)+"/"+id
	for i := range 3 {
		mustCall(t, task, "POST", "/"+serviceA+"/Echo", `{}`)
		if s := next(t, got); s.path != path || s.speaker != service.SpeakerSystem || !slices.Equal(s.names(), []string{serviceA + "/Echo"}) {
			t.Fatalf("export %d has the spans %v of %q as %q, want the one of the call, of %q, as the system", i, s.names(), s.path, s.speaker, path)
		}
	}
	if n := l.spans.dropped.Load(); n != 0 {
		t.Fatalf("%d spans are dropped, want none", n)
	}
}
