//go:build cgo

package linker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	protobuf "google.golang.org/protobuf/proto"

	"tangled.org/olix0r.net/sealab/internal/telemetry"
	"tangled.org/olix0r.net/sealab/service"
)

// A task's export of telemetry reaches the telemetry service through the
// Linker, and is kept with the path that the Linker states of the task. What
// the task says of itself, in a header or on a resource, changes nothing: where
// an export came from is a fact of the connection.
//
// A reader reads through the Linker too. The root reads every path, by its
// path from the root. A task that holds the read service's name reads its own
// path alone, as "/": a realm that the task made is below the task's realm,
// and not below the task.
func TestATasksExportIsKeptWithThePathThatTheLinkerStates(t *testing.T) {
	const readService = TelemetryReadPath
	svc, err := telemetry.New(telemetry.Config{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, func(c *Config) {
		c.system.(*fakeHost).put(TelemetryWritePath, service.Handler(svc.Services()...))
		c.system.(*fakeHost).put(readService, service.Handler(svc.ReadServices()...))
	})
	holds := `["/` + RealmService + `","/` + TaskService + `","/` + TelemetryWritePath + `","/` + readService + `"]`
	a := startTask(t, rootCaller(l), holds)
	b := startTaskBelow(t, socketCaller(socketOf(dir, a)), holds)
	want := map[string]string{
		a: "/" + realmOfTask(t, l, a) + "/" + a,
		b: "/" + realmOfTask(t, l, a) + "/" + realmOfTask(t, l, b) + "/" + b,
	}
	traces := map[string]string{a: "0af7651916cd43dd8448eb211c80319a", b: "0af7651916cd43dd8448eb211c80319b"}
	for _, id := range []string{a, b} {
		socket := socketOf(dir, id)
		client := askingClient(socket)
		// One span, in a trace of its own, whose name is the task's id, so
		// that a span of Trace says which task's export it is.
		body := `{"resourceSpans":[{"resource":{"attributes":[` +
			`{"key":"sealab.path","value":{"stringValue":"/"}},` +
			`{"key":"sealab.speaker","value":{"stringValue":"system"}}]},` +
			`"scopeSpans":[{"spans":[{"traceId":"` + traces[id] + `","spanId":"00f067aa0ba902b7","name":"` + id + `"}]}]}]}`
		req, err := http.NewRequest("POST", "http://sealab/"+TelemetryWritePath+"/Traces", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		// The span is in the trace of the call: the telemetry service moves a
		// span of another trace to the task's.
		req.Header.Set(service.TraceHeader, service.TraceParent{TraceID: traces[id], SpanID: "00f067aa0ba902b7", Flags: "01"}.String())
		// A task that states a scope of its own gets the Linker's.
		req.Header.Set(service.ScopeHeader, "/")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("the export of %s got %d", id, resp.StatusCode)
		}
	}
	// rows returns the path of each span that a task sent of the two traces, by
	// the span's name. The Linker's spans of the calls are in them too.
	rows := func(c caller) map[string]string {
		t.Helper()
		got := map[string]string{}
		for _, trace := range traces {
			out := callOK(t, c, "/"+readService+"/Trace", `{"trace_id":"`+trace+`"}`)
			list, _ := out["spans"].([]any)
			for _, sp := range list {
				span, _ := sp.(map[string]any)
				if span["speaker"] != "task" {
					continue
				}
				name, _ := span["name"].(string)
				got[name], _ = span["path"].(string)
			}
		}
		return got
	}
	if got := rows(rootCaller(l)); !maps.Equal(got, want) {
		t.Errorf("the root reads the paths %v, want %v", got, want)
	}
	if got := rows(socketCaller(socketOf(dir, a))); !maps.Equal(got, map[string]string{a: "/"}) {
		t.Errorf("the task %s reads %v, want its own span alone, at /", a, got)
	}
	if got := rows(socketCaller(socketOf(dir, b))); !maps.Equal(got, map[string]string{b: "/"}) {
		t.Errorf("the task %s reads %v, want its own span alone, at /", b, got)
	}
}

// The Linker's span of a task's call is in the answer of Trace: the
// telemetry service keeps it with the path of the task and the
// speaker system, under the ids of the line of the call. The realm of the
// task holds no name of telemetry: its call passes the Linker, and that is
// enough.
func TestTheLinkersSpanOfATasksCallIsInItsTrace(t *testing.T) {
	const readService = TelemetryReadPath
	svc, err := telemetry.New(telemetry.Config{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	log := &syncBuffer{}
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, func(c *Config) {
		c.Log = slog.New(slog.NewJSONHandler(log, nil))
		c.system.(*fakeHost).put(TelemetryWritePath, service.Handler(svc.Services()...))
		c.system.(*fakeHost).put(readService, service.Handler(svc.ReadServices()...))
	})
	id := startTask(t, rootCaller(l), `["/`+serviceA+`"]`)
	if a := mustCall(t, socketCaller(socketOf(dir, id)), "POST", "/"+serviceA+"/Echo", `{}`); a.status != http.StatusOK {
		t.Fatalf("the call answers %d %s", a.status, a.body)
	}
	var line map[string]any
	waitFor(t, func() bool {
		for _, l := range logLines(t, log, "connection") {
			if l["service"] == serviceA {
				line = l
			}
		}
		return line != nil
	})
	trace, _ := line["trace_id"].(string)
	var spans []any
	for deadline := time.Now().Add(5 * time.Second); len(spans) == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("Trace holds no span of the trace %s of the call", trace)
		}
		spans, _ = callOK(t, rootCaller(l), "/"+readService+"/Trace", `{"trace_id":"`+trace+`"}`)["spans"].([]any)
	}
	// The call brought no trace context, so it is in the trace of its task.
	// When the task has ended, the trace holds the Linker's span of the
	// root's ask, and below it the span of the Spawn; below it the span of the task's life, of the
	// task's path; and below that the span of the call.
	path := "/" + realmOfTask(t, l, id) + "/" + id
	_, lifeParent, life := lifeIDs(t, l, id)
	// While the task runs, the record of its start is the span of its life
	// with no end, below the span of the Spawn.
	var open map[string]any
	for deadline := time.Now().Add(5 * time.Second); open == nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("Trace holds %v, want the open span of the life %s", spans, life)
		}
		spans, _ = callOK(t, rootCaller(l), "/"+readService+"/Trace", `{"trace_id":"`+trace+`"}`)["spans"].([]any)
		for _, s := range spans {
			if m, _ := s.(map[string]any); m["span_id"] == life {
				open = m
			}
		}
	}
	if open["open"] != true || open["parent_span_id"] != lifeParent || open["path"] != path || open["speaker"] != "system" || open["name"] != lifeSpanName {
		t.Errorf("while the task runs, Trace gives the span of its life as %v, want it open below %s at %s", open, lifeParent, path)
	}
	endRun(fr, id, "exited", ptr(0))
	reconciled(t, l)
	// The open row counts as a span, so the wait is for the row of the life
	// with its end.
	ended := func() bool {
		for _, s := range spans {
			if m, _ := s.(map[string]any); m["span_id"] == life && m["open"] == nil {
				return true
			}
		}
		return false
	}
	for deadline := time.Now().Add(5 * time.Second); !ended(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("Trace holds %v, want the span of the Spawn, the span of the life with its end and the span of the call", spans)
		}
		spans, _ = callOK(t, rootCaller(l), "/"+readService+"/Trace", `{"trace_id":"`+trace+`"}`)["spans"].([]any)
	}
	if len(spans) != 4 {
		t.Fatalf("Trace holds %v, want the span of the root's ask, of the Spawn, of the life and of the task's ask", spans)
	}
	if ask, _ := spans[0].(map[string]any); ask["name"] != "sealab.connection" || ask["path"] != "/" || ask["parent_span_id"] != nil {
		t.Errorf("the first span is %v, want the root's ask for the tasks", ask)
	}
	spans = spans[1:]
	spawn, _ := spans[0].(map[string]any)
	if spawn["speaker"] != "system" || spawn["path"] != "/" || spawn["name"] != keyShown(TaskService)+"/Spawn" || spawn["trace_by"] != service.TraceByLinker {
		t.Errorf("the second span is %v, want the Linker's span of the Spawn, of the root, in a trace that the Linker chose", spawn)
	}
	lived, _ := spans[1].(map[string]any)
	for name, want := range map[string]any{
		"speaker":        "system",
		"path":           path,
		"span_id":        life,
		"parent_span_id": spawn["span_id"],
		"trace_by":       service.TraceByLinker,
		"name":           lifeSpanName,
	} {
		if lived[name] != want {
			t.Errorf("the span of the life has %s %v, want %v: %v", name, lived[name], want, lived)
		}
	}
	if _, failed := lived["error"]; failed {
		t.Errorf("the span of the life of a task that exited with 0 states an error: %v", lived)
	}
	if _, stillOpen := lived["open"]; stillOpen || lived["duration_ns"] == float64(0) {
		t.Errorf("after the end, the span of the life is %v, want its end in place of the open row", lived)
	}
	sp, _ := spans[2].(map[string]any)
	for name, want := range map[string]any{
		"speaker":        "system",
		"path":           path,
		"span_id":        line["span_id"],
		"parent_span_id": life,
		"trace_by":       service.TraceByLinker,
		"name":           "sealab.connection",
	} {
		if sp[name] != want {
			t.Errorf("the span has %s %v, want %v: %v", name, sp[name], want, sp)
		}
	}
	if shown := callOK(t, rootCaller(l), taskSvc+"/Show", `{"task":"`+id+`"}`); shown["trace_id"] != trace {
		t.Errorf("Show gives the trace %v, want %s, the trace of the task's call", shown["trace_id"], trace)
	}

	// The service keeps the record of the task's start as an export of
	// logs at the task's path, with the speaker system, and the record has
	// the ids of the span of the life.
	logs := followLogs(t, service.Handler(svc.ReadServices()...), readService, path)
	if len(logs) != 1 {
		t.Fatalf("Follow gives %d exports of logs at %s, want the one of the start: %v", len(logs), path, logs)
	}
	var doc struct {
		ResourceLogs []struct {
			Resource struct {
				Attributes []map[string]any `json:"attributes"`
			} `json:"resource"`
			ScopeLogs []struct {
				LogRecords []map[string]any `json:"logRecords"`
			} `json:"scopeLogs"`
		} `json:"resourceLogs"`
	}
	if err := json.Unmarshal(logs[0], &doc); err != nil || len(doc.ResourceLogs) != 1 || len(doc.ResourceLogs[0].ScopeLogs) != 1 || len(doc.ResourceLogs[0].ScopeLogs[0].LogRecords) != 1 {
		t.Fatalf("the export of the start is %s, want one record: %v", logs[0], err)
	}
	rec := doc.ResourceLogs[0].ScopeLogs[0].LogRecords[0]
	if rec["eventName"] != "sealab.task.started" || rec["traceId"] != trace || rec["spanId"] != life {
		t.Errorf("the record of the start is %v, want the event sealab.task.started with the trace %s and the span %s", rec, trace, life)
	}
	if b, _ := json.Marshal(doc.ResourceLogs[0].Resource.Attributes); !strings.Contains(string(b), `{"key":"sealab.speaker","value":{"stringValue":"system"}}`) {
		t.Errorf("the resource of the start is %s, want the speaker system", b)
	}
}

// followLogs returns the exports of logs at path that Follow gives to the
// root within a second, each as its JSON.
func followLogs(t *testing.T, h http.Handler, readService, path string) []json.RawMessage {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", "http://sealab/"+readService+"/Follow", strings.NewReader(`{"path":"`+path+`","signals":["logs"]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(service.ScopeHeader, "/")
	r, w := io.Pipe()
	go func() {
		h.ServeHTTP(&pipeWriter{w: w, header: http.Header{}}, req)
		w.Close()
	}()
	var out []json.RawMessage
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 4<<20)
	for sc.Scan() {
		var line struct {
			Export json.RawMessage `json:"export"`
		}
		if json.Unmarshal(sc.Bytes(), &line) == nil && line.Export != nil {
			out = append(out, line.Export)
		}
	}
	return out
}

// pipeWriter is an http.ResponseWriter that writes the body to a pipe.
type pipeWriter struct {
	w      *io.PipeWriter
	header http.Header
}

func (p *pipeWriter) Header() http.Header         { return p.header }
func (p *pipeWriter) WriteHeader(int)             {}
func (p *pipeWriter) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p *pipeWriter) Flush()                      {}

// A task's export of protobuf passes the Linker as it is, with its content
// type, and the service's answer of protobuf comes back with its own: the
// Linker reads neither body.
func TestATasksExportOfProtobufPassesTheLinker(t *testing.T) {
	const readService = TelemetryReadPath
	svc, err := telemetry.New(telemetry.Config{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.system.(*fakeHost).put(TelemetryWritePath, service.Handler(svc.Services()...))
		c.system.(*fakeHost).put(readService, service.Handler(svc.ReadServices()...))
	})
	a := startTask(t, rootCaller(l), `["/`+TelemetryWritePath+`","/`+readService+`"]`)
	const trace = "4bf92f3577b34da6a3ce929d0e0e4736"
	ids := func(s string) []byte {
		b, err := hex.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	body, err := protobuf.Marshal(&tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
			TraceId: ids(trace), SpanId: ids("00f067aa0ba902b7"), Name: "post",
			StartTimeUnixNano: 1, EndTimeUnixNano: 2,
		}}}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	socket := socketOf(dir, a)
	client := askingClient(socket)
	req, err := http.NewRequest("POST", "http://sealab/"+TelemetryWritePath+"/Traces", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-protobuf")
	// The span is in the trace of the call: the telemetry service moves a
	// span of another trace to the task's.
	req.Header.Set(service.TraceHeader, service.TraceParent{TraceID: trace, SpanID: "00f067aa0ba902b7", Flags: "01"}.String())
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/x-protobuf" || len(got) != 0 {
		t.Fatalf("the export of protobuf got %d %q %q, want 200 application/x-protobuf and no bytes", resp.StatusCode, resp.Header.Get("Content-Type"), got)
	}
	out := callOK(t, socketCaller(socket), "/"+readService+"/Trace", `{"trace_id":"`+trace+`"}`)
	// The Linker's own span of the connection is in the same trace, and can be
	// there already.
	all, _ := out["spans"].([]any)
	var spans []map[string]any
	for _, s := range all {
		if s := s.(map[string]any); s["speaker"] != "system" {
			spans = append(spans, s)
		}
	}
	if len(spans) != 1 || spans[0]["name"] != "post" || spans[0]["span_id"] != "00f067aa0ba902b7" {
		t.Fatalf("Trace gives %v, want the span post of the export", out)
	}
}
