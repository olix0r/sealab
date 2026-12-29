//go:build cgo

package telemetry

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// The task's trace and span, as its Traceparent names them.
const (
	taskTrace = "cccccccccccccccccccccccccccccccc"
	taskSpan  = "00000000000000c1"
)

var taskContext = service.TraceParent{TraceID: taskTrace, SpanID: taskSpan, Flags: "01"}.String()

// exportWith sends one export with the header Traceparent, or none when
// traceparent is empty, and with the speaker that speaker states, or none.
func exportWith(h http.Handler, scope, endpoint, contentType, body, traceparent, speaker string) int {
	r := servicetest.NewRequest(scope, "POST", "/"+svcName+"/"+endpoint, body)
	r.Header.Set("Content-Type", contentType)
	if traceparent != "" {
		r.Header.Set(service.TraceHeader, traceparent)
	}
	if speaker != "" {
		r.Header.Set(service.SpeakerHeader, speaker)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code
}

// keptSpans returns the spans of the kept exports of traces, in order.
func keptSpans(t *testing.T, dir string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range kept(t, dir, "traces") {
		for _, res := range members(line, "resourceSpans") {
			for _, scope := range members(res, "scopeSpans") {
				out = append(out, members(scope, "spans")...)
			}
		}
	}
	return out
}

// keptLogs returns the log records of the kept exports of logs, in order.
func keptLogs(t *testing.T, dir string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range kept(t, dir, "logs") {
		for _, res := range members(line, "resourceLogs") {
			for _, scope := range members(res, "scopeLogs") {
				out = append(out, members(scope, "logRecords")...)
			}
		}
	}
	return out
}

func spanNamed(t *testing.T, spans []map[string]any, name string) map[string]any {
	t.Helper()
	for _, s := range spans {
		if s["name"] == name {
			return s
		}
	}
	t.Fatalf("no span %q in %v", name, spans)
	return nil
}

func linkText(s map[string]any) string {
	b, _ := json.Marshal(s["links"])
	return string(b)
}

// Rule 1.
func TestASpanOfTheTasksTraceStaysAsItIs(t *testing.T) {
	h, dir, _ := newService(t, nil)
	body := tracesOf(
		spanOf(taskTrace, spanID(1), "", "root", noon, time.Second, ""),
		spanOf(taskTrace, spanID(2), spanID(1), "child", noon, time.Second, ""))
	if c := exportWith(h, "/ab/t1", "Traces", "application/json", body, taskContext, ""); c != http.StatusOK {
		t.Fatalf("the answer is %d", c)
	}
	spans := keptSpans(t, dir)
	if p, has := spanNamed(t, spans, "root")["parentSpanId"]; has {
		t.Errorf("a root of the task's trace got the parent %v, want none", p)
	}
	for _, s := range spans {
		if s["traceId"] != taskTrace || s["links"] != nil {
			t.Errorf("the span %v changed, want no change", s)
		}
	}
}

// A span of the module for Python, below the span of the task's life, is in
// the task's trace already: the join leaves it, with its parent and no link.
// The test above has roots alone, and a join that read a parent as a mark of a
// foreign span would pass it.
func TestASpanBelowTheSpanOfTheTaskStaysAsItIs(t *testing.T) {
	h, dir, _ := newService(t, nil)
	body := tracesOf(
		spanOf(taskTrace, spanID(1), taskSpan, "outer", noon, time.Second, ""),
		spanOf(taskTrace, spanID(2), spanID(1), "inner", noon, time.Second, ""))
	if c := exportWith(h, "/ab/t1", "Traces", "application/json", body, taskContext, ""); c != http.StatusOK {
		t.Fatalf("the answer is %d", c)
	}
	spans := keptSpans(t, dir)
	for name, want := range map[string]string{"outer": taskSpan, "inner": spanID(1)} {
		s := spanNamed(t, spans, name)
		if s["traceId"] != taskTrace || s["parentSpanId"] != want || s["links"] != nil {
			t.Errorf("the span %s is %v, want the trace %s, the parent %s and no link", name, s, taskTrace, want)
		}
	}
}

func sendForeign(t *testing.T, h http.Handler) {
	t.Helper()
	body := tracesOf(
		spanOf(traceA, spanID(1), "", "x-root", noon, time.Second, ""),
		spanOf(traceA, spanID(2), spanID(1), "x-child", noon, time.Second, ""),
		spanOf(traceA, spanID(3), spanID(9), "x-orphan", noon, time.Second, ""),
		spanOf(traceB, spanID(4), "", "y-root", noon, time.Second, ""),
		spanOf(taskTrace, spanID(5), spanID(1), "own", noon, time.Second, ""))
	if c := exportWith(h, "/ab/t1", "Traces", "application/json", body, taskContext, ""); c != http.StatusOK {
		t.Fatalf("the answer is %d", c)
	}
}

// Rules 2 and 3.
func TestASpanOfAnotherTraceGoesToTheTasksTrace(t *testing.T) {
	h, dir, _ := newService(t, nil)
	sendForeign(t, h)
	spans := keptSpans(t, dir)
	for _, name := range []string{"x-root", "x-child", "x-orphan", "y-root", "own"} {
		if got := spanNamed(t, spans, name)["traceId"]; got != taskTrace {
			t.Errorf("the span %s is in the trace %v, want %s", name, got, taskTrace)
		}
	}
	for name, want := range map[string]string{"x-root": taskSpan, "y-root": taskSpan, "x-child": spanID(1), "x-orphan": spanID(9), "own": spanID(1)} {
		if got := spanNamed(t, spans, name)["parentSpanId"]; got != want {
			t.Errorf("the span %s has the parent %v, want %s", name, got, want)
		}
	}
}

// Rule 4.
func TestAMovedSpanHasALinkToItsPlaceAndNothingElseChanges(t *testing.T) {
	h, dir, _ := newService(t, nil)
	sendForeign(t, h)
	spans := keptSpans(t, dir)
	for name, want := range map[string]string{
		"x-root":  `[{"spanId":"` + spanID(1) + `","traceId":"` + traceA + `"}]`,
		"x-child": `[{"spanId":"` + spanID(2) + `","traceId":"` + traceA + `"}]`,
		"y-root":  `[{"spanId":"` + spanID(4) + `","traceId":"` + traceB + `"}]`,
		"own":     "null",
	} {
		if got := linkText(spanNamed(t, spans, name)); got != want {
			t.Errorf("the span %s has the links %s, want %s", name, got, want)
		}
	}
	root := spanNamed(t, spans, "x-root")
	if a, _ := json.Marshal(root["attributes"]); strings.Contains(string(a), "sealab") || len(root["attributes"].([]any)) != 1 {
		t.Errorf("the attributes of the moved span are %s, want the sender's alone", a)
	}
}

// A link that the span had stays, and the new one follows it.
func TestAMovedSpanKeepsItsOwnLinks(t *testing.T) {
	h, dir, _ := newService(t, nil)
	s := strings.TrimSuffix(spanOf(traceA, spanID(1), "", "linked", noon, time.Second, ""), "}") +
		`,"links":[{"traceId":"` + traceB + `","spanId":"` + spanID(7) + `"}]}`
	exportWith(h, "/ab/t1", "Traces", "application/json", tracesOf(s), taskContext, "")
	want := `[{"spanId":"` + spanID(7) + `","traceId":"` + traceB + `"},{"spanId":"` + spanID(1) + `","traceId":"` + traceA + `"}]`
	if got := linkText(keptSpans(t, dir)[0]); got != want {
		t.Errorf("the links are %s, want %s", got, want)
	}
}

// Rule 5.
func TestAnExportWithNoContextOrOfTheSystemIsNotMoved(t *testing.T) {
	h, dir, _ := newService(t, nil)
	body := tracesOf(spanOf(traceA, spanID(1), "", "plain", noon, time.Second, ""))
	exportWith(h, "/ab/t1", "Traces", "application/json", body, "", "")
	exportWith(h, "/ab/t1", "Traces", "application/json", body, taskContext, service.SpeakerSystem)
	exportWith(h, "/", "Traces", "application/json", body, taskContext, "")
	exportWith(h, "/ab/t1", "Traces", "application/json", body, "00-bad", "")
	spans := keptSpans(t, dir)
	if len(spans) != 4 {
		t.Fatalf("%d spans are kept, want 4", len(spans))
	}
	for _, s := range spans {
		if s["traceId"] != traceA || s["links"] != nil || s["parentSpanId"] != nil {
			t.Errorf("the span %v changed, want no change", s)
		}
	}
}

func logOf(trace, span, body string) string {
	return `{"timeUnixNano":"1","body":{"stringValue":"` + body + `"},"traceId":"` + trace + `","spanId":"` + span + `"}`
}

func logsOf(records ...string) string {
	return `{"resourceLogs":[{"scopeLogs":[{"logRecords":[` + strings.Join(records, ",") + `]}]}]}`
}

// Rule 6.
func TestALogOfAnotherTraceGoesToTheTasksTraceAndMetricsStay(t *testing.T) {
	h, dir, _ := newService(t, nil)
	exportWith(h, "/ab/t1", "Logs", "application/json", logsOf(logOf(traceA, spanID(1), "x"), logOf(taskTrace, spanID(2), "own"), `{"body":{"stringValue":"none"}}`), taskContext, "")
	logs := keptLogs(t, dir)
	if len(logs) != 3 || logs[0]["traceId"] != taskTrace || logs[0]["spanId"] != spanID(1) || logs[1]["traceId"] != taskTrace || logs[2]["traceId"] != nil {
		t.Errorf("the logs are %v, want the first two in the trace %s with their spans, and the third with none", logs, taskTrace)
	}
	m := `{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{"name":"m","gauge":{"dataPoints":[{"asInt":"1","exemplars":[{"traceId":"` + traceA + `","spanId":"` + spanID(1) + `"}]}]}}]}]}]}`
	exportWith(h, "/ab/t1", "Metrics", "application/json", m, taskContext, "")
	if raw := keptRaw(t, dir, "metrics"); len(raw) != 1 || !strings.Contains(raw[0], traceA) || strings.Contains(raw[0], taskTrace) {
		t.Errorf("the kept metrics are %v, want no change", raw)
	}
}

// Rule 7.
func TestWhatIsPassedOnIsWhatIsKeptAfterTheMove(t *testing.T) {
	socket, got := forwardTo(t, http.StatusOK)
	h, dir, _ := newService(t, func(c *Config) { c.ForwardSocket = socket })
	sendForeign(t, h)
	f := <-got
	raw := keptRaw(t, dir, "traces")
	if len(raw) != 1 || raw[0] != string(f.body) {
		t.Fatalf("the next receiver got %s, and the store holds %s", f.body, raw)
	}
	if strings.Count(raw[0], `"traceId":"`+taskTrace+`"`) != 5 || strings.Contains(raw[0], `"traceId":"`+traceB+`"}`) == false {
		t.Errorf("the export is %s, want 5 spans in the task's trace and the links to the old ones", raw[0])
	}
}

// The reader that the views use finds a moved span by the task's trace, with
// its link to its place.
func TestTraceGivesAMovedSpanByTheTasksTrace(t *testing.T) {
	h, _, _ := newService(t, nil)
	sendForeign(t, h)
	out := traceOf(t, h, "/ab", `{"trace_id":"`+taskTrace+`"}`)
	got := map[string]Span{}
	for _, s := range out.Spans {
		got[s.Name] = s
	}
	root, child := got["x-root"], got["x-child"]
	if len(out.Spans) != 5 || root.ParentSpanID != taskSpan || child.ParentSpanID != spanID(1) {
		t.Fatalf("Trace gives %+v, want 5 spans, the root below %s and the child below %s", out.Spans, taskSpan, spanID(1))
	}
	if len(root.Links) != 1 || root.Links[0].TraceID != traceA || root.Links[0].SpanID != spanID(1) {
		t.Errorf("the moved root has the links %v, want %s:%s", root.Links, traceA, spanID(1))
	}
	if left := traceOf(t, h, "/ab", `{"trace_id":"`+traceA+`"}`); len(left.Spans) != 0 {
		t.Errorf("the old trace still has %v", left.Spans)
	}
}

// Rules 2 to 4 and 6, as protobuf: the kept text is the one of the JSON.
func TestAMoveInProtobufIsTheMoveInJSON(t *testing.T) {
	id := func(s string) []byte { return mustHex(t, s) }
	data := &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{
		{TraceId: id(traceA), SpanId: id(spanID(1)), Name: "x-root"},
		{TraceId: id(traceA), SpanId: id(spanID(2)), ParentSpanId: id(spanID(1)), Name: "x-child"},
		{TraceId: id(taskTrace), SpanId: id(spanID(5)), Name: "own"},
	}}}}}}
	logs := &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{
		{TraceId: id(traceA), SpanId: id(spanID(1)), Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "x"}}},
	}}}}}}
	hp, dirP, _ := newService(t, nil)
	hj, dirJ, _ := newService(t, nil)
	for _, c := range []struct {
		endpoint string
		msg      proto.Message
	}{{"Traces", data}, {"Logs", logs}} {
		b, _ := proto.Marshal(c.msg)
		if code := exportWith(hp, "/ab/t1", c.endpoint, "application/x-protobuf", string(b), taskContext, ""); code != http.StatusOK {
			t.Fatalf("%s as protobuf: %d", c.endpoint, code)
		}
	}
	spans := keptSpans(t, dirP)
	if r := spanNamed(t, spans, "x-root"); r["traceId"] != taskTrace || r["parentSpanId"] != taskSpan || linkText(r) != `[{"spanId":"`+spanID(1)+`","traceId":"`+traceA+`"}]` {
		t.Errorf("the moved root is %v", r)
	}
	if c := spanNamed(t, spans, "x-child"); c["traceId"] != taskTrace || c["parentSpanId"] != spanID(1) {
		t.Errorf("the moved child is %v", c)
	}
	if o := spanNamed(t, spans, "own"); o["traceId"] != taskTrace || o["links"] != nil || o["parentSpanId"] != nil {
		t.Errorf("the span of the task's trace is %v", o)
	}
	if l := keptLogs(t, dirP); len(l) != 1 || l[0]["traceId"] != taskTrace || l[0]["spanId"] != spanID(1) {
		t.Errorf("the log is %v", l)
	}
	// The same spans as JSON give the same kept text.
	body := `{"resourceSpans":[{"scopeSpans":[{"spans":[` +
		`{"traceId":"` + traceA + `","spanId":"` + spanID(1) + `","name":"x-root"},` +
		`{"traceId":"` + traceA + `","spanId":"` + spanID(2) + `","parentSpanId":"` + spanID(1) + `","name":"x-child"},` +
		`{"traceId":"` + taskTrace + `","spanId":"` + spanID(5) + `","name":"own"}]}]}]}`
	exportWith(hj, "/ab/t1", "Traces", "application/json", body, taskContext, "")
	if a, b := keptRaw(t, dirP, "traces"), keptRaw(t, dirJ, "traces"); len(a) != 1 || len(b) != 1 || a[0] != b[0] {
		t.Errorf("the store keeps\n%v\nof protobuf and\n%v\nof JSON, want one text", a, b)
	}
}

// A server's span keeps its trace only by a link that marks the Linker's span
// of a connection, when the rule for Usage holds for it: the connection led to
// the path of the export, and the span starts at or after that span. A span with any
// other link goes to its task's trace.
func TestASpanWithALinkToItsConnectionKeepsItsTrace(t *testing.T) {
	h, dir, _ := newService(t, nil)
	connectionEnds(t, h, "/ab/t1", "/svc/s1")
	in := noon.Add(time.Second)
	body := tracesOf(
		linkedCall(2, 1, true, in, "of-its-connection"),
		linkedCall(3, 1, false, in, "of-an-unmarked-link"),
		linkedCall(4, 7, true, in, "of-no-connection"),
		linkedCall(5, 1, true, noon.Add(time.Minute), "after-the-connections-span"))
	if code := exportWith(h, "/svc/s1", "Traces", "application/json", body, taskContext, ""); code != http.StatusOK {
		t.Fatalf("the export: %d", code)
	}
	other := tracesOf(linkedCall(6, 1, true, in, "from-another-path"))
	if code := exportWith(h, "/svc/other", "Traces", "application/json", other, taskContext, ""); code != http.StatusOK {
		t.Fatalf("the export: %d", code)
	}
	want := map[string]string{spanID(2): traceA, spanID(3): taskTrace, spanID(4): taskTrace, spanID(5): traceA, spanID(6): taskTrace}
	got := map[string]string{}
	for _, s := range keptSpans(t, dir) {
		if id := s["spanId"].(string); want[id] != "" {
			got[id] = s["traceId"].(string)
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("the spans are in the traces %v, want %v", got, want)
	}
}
