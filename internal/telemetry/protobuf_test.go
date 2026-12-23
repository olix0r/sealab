//go:build cgo

package telemetry

import (
	"bytes"
	"encoding/hex"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

// mustHex returns the bytes of the hexadecimal text s.
func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func stringAttr(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
}

func intAttr(k string, v int64) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: v}}}
}

// The ids and times of the exports below.
const (
	pbTrace  = "4bf92f3577b34da6a3ce929d0e0e4736"
	pbSpan   = "00f067aa0ba902b7"
	pbParent = "53995c3f42cd8ad8"
	pbLinkT  = "0af7651916cd43dd8448eb211c80319c"
	pbLinkS  = "b7ad6b7169203331"
)

// tracesData is one export of traces: a resource of a service, a scope, and
// a span with a parent, a link, an attribute and an error.
func tracesData(t *testing.T) *tracepb.TracesData {
	start := uint64(noon.UnixNano())
	return &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{stringAttr("service.name", "simbot")}},
		ScopeSpans: []*tracepb.ScopeSpans{{
			Scope: &commonpb.InstrumentationScope{Name: "sealab"},
			Spans: []*tracepb.Span{{
				TraceId:           mustHex(t, pbTrace),
				SpanId:            mustHex(t, pbSpan),
				ParentSpanId:      mustHex(t, pbParent),
				Name:              "post",
				Kind:              tracepb.Span_SPAN_KIND_CLIENT,
				StartTimeUnixNano: start,
				EndTimeUnixNano:   start + uint64(time.Second),
				Attributes:        []*commonpb.KeyValue{intAttr("http.response.status_code", 503)},
				Links:             []*tracepb.Span_Link{{TraceId: mustHex(t, pbLinkT), SpanId: mustHex(t, pbLinkS)}},
				Status:            &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR},
			}},
		}},
	}}}
}

// tracesJSON is tracesData as OTLP's JSON, in the form that protojson
// writes: an integer of 64 bits as text, an enum as its number.
func tracesJSON() string {
	start := noon.UnixNano()
	return `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"simbot"}}]},` +
		`"scopeSpans":[{"scope":{"name":"sealab"},"spans":[{"traceId":"` + pbTrace + `","spanId":"` + pbSpan + `","parentSpanId":"` + pbParent + `",` +
		`"name":"post","kind":3,"startTimeUnixNano":"` + itoa(start) + `","endTimeUnixNano":"` + itoa(start+int64(time.Second)) + `",` +
		`"attributes":[{"key":"http.response.status_code","value":{"intValue":"503"}}],` +
		`"links":[{"traceId":"` + pbLinkT + `","spanId":"` + pbLinkS + `"}],"status":{"code":2}}]}]}]}`
}

// logsData is one export of logs: a record of Claude Code's events.
func logsData(t *testing.T) *logspb.LogsData {
	return &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{stringAttr("service.name", "claude-code")}},
		ScopeLogs: []*logspb.ScopeLogs{{
			Scope: &commonpb.InstrumentationScope{Name: "com.anthropic.claude_code.events", Version: "2.1.330"},
			LogRecords: []*logspb.LogRecord{{
				TimeUnixNano: uint64(noon.UnixNano()),
				Body:         &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "claude_code.tool_result"}},
				TraceId:      mustHex(t, pbTrace),
				SpanId:       mustHex(t, pbSpan),
				Attributes:   []*commonpb.KeyValue{stringAttr("session.id", "s1"), stringAttr("event.name", "tool_result"), intAttr("duration_ms", 12)},
			}},
		}},
	}}}
}

func logsJSON() string {
	return `{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"claude-code"}}]},` +
		`"scopeLogs":[{"scope":{"name":"com.anthropic.claude_code.events","version":"2.1.330"},"logRecords":[{"timeUnixNano":"` + itoa(noon.UnixNano()) + `",` +
		`"body":{"stringValue":"claude_code.tool_result"},"traceId":"` + pbTrace + `","spanId":"` + pbSpan + `","attributes":[` +
		`{"key":"session.id","value":{"stringValue":"s1"}},{"key":"event.name","value":{"stringValue":"tool_result"}},{"key":"duration_ms","value":{"intValue":"12"}}]}]}]}]}`
}

// metricsData is one export of metrics: a sum with one point, which has an
// exemplar with the ids of a span.
func metricsData(t *testing.T) *metricspb.MetricsData {
	return &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{stringAttr("service.name", "simbot")}},
		ScopeMetrics: []*metricspb.ScopeMetrics{{
			Scope: &commonpb.InstrumentationScope{Name: "sealab"},
			Metrics: []*metricspb.Metric{{
				Name: "posts",
				Unit: "{post}",
				Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{
					AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE,
					IsMonotonic:            true,
					DataPoints: []*metricspb.NumberDataPoint{{
						TimeUnixNano: uint64(noon.UnixNano()),
						Value:        &metricspb.NumberDataPoint_AsInt{AsInt: 12},
						Exemplars: []*metricspb.Exemplar{{
							TimeUnixNano: uint64(noon.UnixNano()),
							Value:        &metricspb.Exemplar_AsInt{AsInt: 1},
							TraceId:      mustHex(t, pbTrace),
							SpanId:       mustHex(t, pbSpan),
						}},
					}},
				}},
			}},
		}},
	}}}
}

func metricsJSON() string {
	at := itoa(noon.UnixNano())
	return `{"resourceMetrics":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"simbot"}}]},` +
		`"scopeMetrics":[{"scope":{"name":"sealab"},"metrics":[{"name":"posts","unit":"{post}","sum":{"dataPoints":[{"timeUnixNano":"` + at + `","asInt":"12",` +
		`"exemplars":[{"timeUnixNano":"` + at + `","asInt":"1","spanId":"` + pbSpan + `","traceId":"` + pbTrace + `"}]}],"aggregationTemporality":2,"isMonotonic":true}}]}]}]}`
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// exportProtobuf sends msg as an export of protobuf to endpoint, as scope,
// and fails the test unless the service takes it with an answer of
// protobuf: the content type of the export, and the empty response, no
// bytes.
func exportProtobuf(t *testing.T, h http.Handler, scope, endpoint string, msg proto.Message) {
	t.Helper()
	body, err := proto.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	w := export(h, scope, endpoint, "application/x-protobuf", string(body))
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/x-protobuf" || w.Body.Len() != 0 {
		t.Fatalf("an export of %s as protobuf: the answer is %d %q %q, want 200 application/x-protobuf and no bytes", endpoint, w.Code, w.Header().Get("Content-Type"), w.Body)
	}
}

// Traces as protobuf: Trace gives the span with its ids in hexadecimal, its
// parent, its link and its error, at the caller's path.
func TestTheIntakeTakesTracesAsProtobuf(t *testing.T) {
	h, _, _ := newService(t, nil)
	exportProtobuf(t, h, "/ab/t1", "Traces", tracesData(t))
	out := traceOf(t, h, "/ab", `{"trace_id":"`+pbTrace+`"}`)
	if len(out.Spans) != 1 {
		t.Fatalf("Trace gives %d spans, want 1: %v", len(out.Spans), out.Spans)
	}
	s := out.Spans[0]
	if s.Path != "/t1" || s.Name != "post" || s.SpanID != pbSpan || s.ParentSpanID != pbParent || !s.Error || s.DurationNS != int64(time.Second) || s.Speaker != "task" {
		t.Errorf("Trace gives %+v, want post %s below %s at /t1 below the caller, an error of 1s of the speaker task", s, pbSpan, pbParent)
	}
	if len(s.Links) != 1 || s.Links[0].TraceID != pbLinkT || s.Links[0].SpanID != pbLinkS {
		t.Errorf("the span has the links %v, want %s:%s", s.Links, pbLinkT, pbLinkS)
	}
}

// Facts as protobuf: the Linker's span of a call, with its facts as string
// and as integer values, is one call in Usage, and Trace gives its facts.
func TestTheIntakeTakesTheFactsOfACallAsProtobuf(t *testing.T) {
	h, _, _ := newService(t, nil)
	data := &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
			TraceId: mustHex(t, pbTrace), SpanId: mustHex(t, pbSpan), Name: "anthropic/Messages",
			StartTimeUnixNano: uint64(noon.UnixNano()), EndTimeUnixNano: uint64(noon.UnixNano() + 1),
			Attributes: []*commonpb.KeyValue{
				stringAttr("gen_ai.response.model", "big"), intAttr("gen_ai.usage.input_tokens", 15902), intAttr("gen_ai.usage.output_tokens", 70),
				intAttr("gen_ai.usage.cache_read.input_tokens", 15000), intAttr("gen_ai.usage.cache_write.input_tokens", 900),
			},
		}}}},
	}}}
	body, err := proto.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	r := servicetest.NewRequest("/ab/t1", "POST", "/"+svcName+"/Traces", string(body))
	r.Header.Set("Content-Type", "application/x-protobuf")
	r.Header.Set(service.SpeakerHeader, service.SpeakerSystem)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("the export: the answer is %d", w.Code)
	}
	out := usage(t, h, "/ab", `{}`)
	if len(out.Rows) != 1 || out.Rows[0].Model != "big" || out.Rows[0].InputTokens != 2 || out.Rows[0].OutputTokens != 70 || out.Rows[0].CacheReadTokens != 15000 || out.Rows[0].CacheWriteTokens != 900 {
		t.Fatalf("Usage gives %+v, want one call of big with 2 70 15000 900", out.Rows)
	}
	if got := traceOf(t, h, "/ab", `{"trace_id":"`+pbTrace+`"}`).Spans[0].Facts["gen_ai.usage.output_tokens"]; got != "70" {
		t.Errorf("Trace gives the fact output_tokens %q, want 70", got)
	}
}

// Metrics as protobuf: the service keeps the export, with the ids of the
// exemplar in hexadecimal and the stamp on the resource.
func TestTheIntakeTakesMetricsAsProtobuf(t *testing.T) {
	h, dir, _ := newService(t, nil)
	exportProtobuf(t, h, "/ab/t1", "Metrics", metricsData(t))
	got := keptRaw(t, dir, "metrics")
	if len(got) != 1 {
		t.Fatalf("the store holds %d exports of metrics, want 1", len(got))
	}
	for _, want := range []string{`"spanId":"` + pbSpan + `"`, `"traceId":"` + pbTrace + `"`, `"asInt":"12"`, `"aggregationTemporality":2`,
		`{"key":"sealab.path","value":{"stringValue":"/ab/t1"}}`, `{"key":"sealab.speaker","value":{"stringValue":"task"}}`} {
		if !strings.Contains(got[0], want) {
			t.Errorf("the kept export has no %s: %s", want, got[0])
		}
	}
}

// One export in both forms is one export: the store keeps the same text,
// and the reads give the same rows.
func TestAnExportInBothFormsIsKeptAsOne(t *testing.T) {
	for _, c := range []struct {
		endpoint, signal, json string
		data                   proto.Message
	}{
		{"Traces", "traces", tracesJSON(), tracesData(t)},
		{"Logs", "logs", logsJSON(), logsData(t)},
		{"Metrics", "metrics", metricsJSON(), metricsData(t)},
	} {
		t.Run(c.endpoint, func(t *testing.T) {
			hj, dj, _ := newService(t, nil)
			hp, dp, _ := newService(t, nil)
			if w := export(hj, "/ab/t1", c.endpoint, "application/json", c.json); w.Code != http.StatusOK {
				t.Fatalf("the export as JSON: the answer is %d %s", w.Code, w.Body)
			}
			exportProtobuf(t, hp, "/ab/t1", c.endpoint, c.data)
			gotJ, gotP := keptRaw(t, dj, c.signal), keptRaw(t, dp, c.signal)
			if len(gotJ) != 1 || len(gotP) != 1 || gotJ[0] != gotP[0] {
				t.Fatalf("the store keeps\n%v\nof JSON and\n%v\nof protobuf, want one text", gotJ, gotP)
			}
			if j, p := spansOf(traceOf(t, hj, "/ab", `{"trace_id":"`+pbTrace+`"}`)), spansOf(traceOf(t, hp, "/ab", `{"trace_id":"`+pbTrace+`"}`)); j != p {
				t.Errorf("Trace gives\n%sof JSON and\n%sof protobuf", j, p)
			}
			if j, p := usage(t, hj, "/ab", `{}`), usage(t, hp, "/ab", `{}`); rowsOf(j) != rowsOf(p) || len(j.Rows) != len(p.Rows) || (len(j.Rows) > 0 && j.Rows[0] != p.Rows[0]) {
				t.Errorf("Usage gives %+v of JSON and %+v of protobuf", j.Rows, p.Rows)
			}
		})
	}
}

// The intake reads an Export*ServiceRequest as the Data message of its
// signal. That holds while each Data message has one member, the repeated
// resources as field 1, as each request has in its file of collector/. The
// test holds the Data side, and builds by hand the bytes of a request with
// one resource, as its file defines it, without the collector package.
//
// It does not hold the request side: a version of the OTLP module whose
// request has a second member passes it, and the intake drops that member
// as unknown, with no sign. An update of go.opentelemetry.io/proto/otlp
// checks, in the generated code of collector/trace/v1, collector/logs/v1
// and collector/metrics/v1, that each Export*ServiceRequest still has the
// one member, field 1.
func TestTheDataMessagesAreTheExportRequestsOnTheWire(t *testing.T) {
	for _, c := range []struct {
		data     proto.Message
		resource string
		one      proto.Message
	}{
		{&tracepb.TracesData{}, "opentelemetry.proto.trace.v1.ResourceSpans", &tracepb.ResourceSpans{SchemaUrl: "s"}},
		{&logspb.LogsData{}, "opentelemetry.proto.logs.v1.ResourceLogs", &logspb.ResourceLogs{SchemaUrl: "s"}},
		{&metricspb.MetricsData{}, "opentelemetry.proto.metrics.v1.ResourceMetrics", &metricspb.ResourceMetrics{SchemaUrl: "s"}},
	} {
		d := c.data.ProtoReflect().Descriptor()
		fields := d.Fields()
		if fields.Len() != 1 {
			t.Fatalf("%s has %d fields, want 1", d.FullName(), fields.Len())
		}
		f := fields.Get(0)
		if f.Number() != 1 || f.Cardinality() != protoreflect.Repeated || f.Kind() != protoreflect.MessageKind || string(f.Message().FullName()) != c.resource {
			t.Errorf("the field of %s is %v %v %v %v, want repeated %s as field 1", d.FullName(), f.Number(), f.Cardinality(), f.Kind(), f.Message().FullName(), c.resource)
		}
		one, err := proto.Marshal(c.one)
		if err != nil {
			t.Fatal(err)
		}
		request := protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), one)
		msg := c.data.ProtoReflect().New().Interface()
		if err := proto.Unmarshal(request, msg); err != nil {
			t.Fatalf("%s does not read a request: %v", d.FullName(), err)
		}
		if list := msg.ProtoReflect().Get(f).List(); list.Len() != 1 || !proto.Equal(list.Get(0).Message().Interface(), c.one) {
			t.Errorf("%s reads a request with one resource as %v", d.FullName(), msg)
		}
	}
}

// A body of protobuf that grows above MaxKept as JSON is refused: 25,000
// spans that hold their ids alone are under MaxExport as protobuf, and
// 2.2 MiB as JSON with no space.
func TestAnExportOfProtobufAboveTheBoundAsJSONIsRefused(t *testing.T) {
	h, dir, _ := newService(t, nil)
	scope := &tracepb.ScopeSpans{}
	for range 25000 {
		scope.Spans = append(scope.Spans, &tracepb.Span{TraceId: mustHex(t, pbTrace), SpanId: mustHex(t, pbSpan), ParentSpanId: mustHex(t, pbParent)})
	}
	body, err := proto.Marshal(&tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{ScopeSpans: []*tracepb.ScopeSpans{scope}}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(body) > MaxExport {
		t.Fatalf("the body has %d bytes, above MaxExport", len(body))
	}
	w := export(h, "/ab", "Traces", "application/x-protobuf", string(body))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "as JSON") {
		t.Fatalf("the answer is %d %s, want 400 for the bound as JSON", w.Code, w.Body)
	}
	if got := kept(t, dir, "traces"); got != nil {
		t.Fatalf("lines are kept of a refused export: %v", got)
	}
}

// emptySpans returns an export of traces with one resource, one scope and n
// empty spans: n+2 messages.
func emptySpans(n int) *tracepb.TracesData {
	scope := &tracepb.ScopeSpans{}
	for range n {
		scope.Spans = append(scope.Spans, &tracepb.Span{})
	}
	return &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{ScopeSpans: []*tracepb.ScopeSpans{scope}}}}
}

// nested returns a value that holds a list that holds a value, depth times.
func nested(depth int) *commonpb.AnyValue {
	v := &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "x"}}
	for range depth {
		v = &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{Values: []*commonpb.AnyValue{v}}}}
	}
	return v
}

// The intake walks a body of protobuf before it makes any message of it, and
// refuses one with more than MaxMessages messages, one that nests deeper
// than maxDepth, and one with a field of the wrong wire type, which is how
// an export of one signal at another's endpoint looks. What the walk takes
// still meets every bound of an export of JSON.
func TestTheIntakeRefusesABodyOfProtobufThatItsBoundsDoNotHold(t *testing.T) {
	deep := func(depth int) *tracepb.TracesData {
		d := tracesData(t)
		d.ResourceSpans[0].ScopeSpans[0].Spans[0].Attributes = []*commonpb.KeyValue{{Key: "k", Value: nested(depth)}}
		return d
	}
	// proto.Marshal writes no invalid UTF-8, so the test puts it in the
	// bytes of a name of the same length.
	forged := tracesData(t)
	forged.ResourceSpans[0].ScopeSpans[0].Spans[0].Name = "zzz"
	many := &tracepb.TracesData{}
	for range MaxResources + 1 {
		many.ResourceSpans = append(many.ResourceSpans, &tracepb.ResourceSpans{})
	}
	for _, c := range []struct {
		what, endpoint, want string
		data                 proto.Message
	}{
		{"one message above the bound", "Traces", "more than 65536 messages", emptySpans(MaxMessages - 1)},
		{"a value deeper than the bound", "Traces", "nests deeper than 64", deep(40)},
		{"a name that is no UTF-8", "Traces", "UTF-8", nil},
		{"more resources than the bound", "Traces", "1025 resources", many},
		{"logs at the endpoint of traces", "Traces", "wire type", logsData(t)},
		{"metrics at the endpoint of traces", "Traces", "wire type", metricsData(t)},
		{"traces at the endpoint of logs", "Logs", "wire type", tracesData(t)},
		{"metrics at the endpoint of logs", "Logs", "wire type", metricsData(t)},
		{"traces at the endpoint of metrics", "Metrics", "wire type", tracesData(t)},
		{"logs at the endpoint of metrics", "Metrics", "wire type", logsData(t)},
	} {
		t.Run(c.what, func(t *testing.T) {
			h, dir, _ := newService(t, nil)
			data := c.data
			if data == nil {
				data = forged
			}
			body, err := proto.Marshal(data)
			if err != nil {
				t.Fatal(err)
			}
			if data == forged {
				body = bytes.Replace(body, []byte("zzz"), []byte{0xff, 0xff, 0xfe}, 1)
			}
			w := export(h, "/ab", c.endpoint, "application/x-protobuf", string(body))
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), c.want) {
				t.Fatalf("the answer is %d %s, want 400 with %q", w.Code, w.Body, c.want)
			}
			for _, sig := range []string{"traces", "logs", "metrics"} {
				if got := keptRaw(t, dir, sig); got != nil {
					t.Fatalf("exports of %s are kept of a refused export: %v", sig, got)
				}
			}
		})
	}
	// At the bound of the messages, the intake takes the export.
	h, _, _ := newService(t, nil)
	exportProtobuf(t, h, "/ab", "Traces", emptySpans(MaxMessages-2))
}

// A client's attribute of the prefix sealab. on a resource of protobuf goes,
// as on a resource of JSON, and the service's own are the resource's; on a
// span it is the client's word and stays.
func TestTheStampOfAnExportOfProtobufIsTheServicesAlone(t *testing.T) {
	h, dir, _ := newService(t, nil)
	d := tracesData(t)
	d.ResourceSpans[0].Resource.Attributes = append(d.ResourceSpans[0].Resource.Attributes, stringAttr("sealab.path", "/forged"), stringAttr("sealab.speaker", "system"))
	d.ResourceSpans[0].ScopeSpans[0].Spans[0].Attributes = append(d.ResourceSpans[0].ScopeSpans[0].Spans[0].Attributes, stringAttr("sealab.path", "/span"))
	exportProtobuf(t, h, "/ab/t1", "Traces", d)
	got := keptRaw(t, dir, "traces")
	if len(got) != 1 || strings.Contains(got[0], "/forged") || strings.Contains(got[0], `"stringValue":"system"`) || !strings.Contains(got[0], `{"key":"sealab.path","value":{"stringValue":"/span"}}`) ||
		!strings.Contains(got[0], `{"key":"sealab.path","value":{"stringValue":"/ab/t1"}},{"key":"sealab.speaker","value":{"stringValue":"task"}}`) {
		t.Fatalf("the store keeps %v, want the service's attributes on the resource alone, and the span's own", got)
	}
}

// The content type of protobuf is application/x-protobuf, in any case of
// its letters and with any parameter; application/protobuf is another type,
// and is refused.
func TestTheContentTypeOfProtobuf(t *testing.T) {
	body, err := proto.Marshal(tracesData(t))
	if err != nil {
		t.Fatal(err)
	}
	for ct, want := range map[string]int{
		"application/x-protobuf":                http.StatusOK,
		"Application/X-Protobuf":                http.StatusOK,
		"application/x-protobuf; charset=utf-8": http.StatusOK,
		"application/protobuf":                  http.StatusBadRequest,
	} {
		h, _, _ := newService(t, nil)
		if w := export(h, "/ab", "Traces", ct, string(body)); w.Code != want {
			t.Errorf("an export as %q: the answer is %d %s, want %d", ct, w.Code, w.Body, want)
		}
	}
}

// nestedMap returns a value that holds a map with one key whose value is
// the value inside, depth times.
func nestedMap(depth int) *commonpb.AnyValue {
	v := &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "x"}}
	for range depth {
		v = &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{KvlistValue: &commonpb.KeyValueList{Values: []*commonpb.KeyValue{{Key: "k", Value: v}}}}}
	}
	return v
}

// The bound of the nesting is maxDepth, at its edge: in an attribute of a
// span, a list adds two messages for each level and a map three.
func TestTheDepthOfAnExportOfProtobufAtItsEdge(t *testing.T) {
	with := func(v *commonpb.AnyValue) *tracepb.TracesData {
		d := tracesData(t)
		d.ResourceSpans[0].ScopeSpans[0].Spans[0].Attributes = []*commonpb.KeyValue{{Key: "k", Value: v}}
		return d
	}
	for _, c := range []struct {
		what  string
		v     *commonpb.AnyValue
		taken bool
	}{
		{"29 lists", nested(29), true},
		{"30 lists", nested(30), false},
		{"19 maps", nestedMap(19), true},
		{"20 maps", nestedMap(20), false},
	} {
		h, _, _ := newService(t, nil)
		body, err := proto.Marshal(with(c.v))
		if err != nil {
			t.Fatal(err)
		}
		w := export(h, "/ab", "Traces", "application/x-protobuf", string(body))
		if taken := w.Code == http.StatusOK; taken != c.taken || !taken && !strings.Contains(w.Body.String(), "nests deeper than 64") {
			t.Errorf("%s: the answer is %d %s, want taken %v", c.what, w.Code, w.Body, c.taken)
		}
	}
}

// A field that the bindings do not know passes the walk, in whatever wire
// type and with whatever bytes, and is dropped: the kept text is the one of
// the same export without it.
func TestAnUnknownFieldOfProtobufPassesAndIsDropped(t *testing.T) {
	h, dir, _ := newService(t, nil)
	exportProtobuf(t, h, "/ab", "Traces", tracesData(t))
	d := tracesData(t)
	var unknown []byte
	unknown = protowire.AppendVarint(protowire.AppendTag(unknown, 999, protowire.VarintType), 5)
	// Bytes that no message of OTLP reads: a tag of field 0.
	unknown = protowire.AppendBytes(protowire.AppendTag(unknown, 1000, protowire.BytesType), []byte{0, 0, 0})
	d.ResourceSpans[0].ScopeSpans[0].Spans[0].ProtoReflect().SetUnknown(unknown)
	d.ProtoReflect().SetUnknown(unknown)
	exportProtobuf(t, h, "/ab", "Traces", d)
	if got := keptRaw(t, dir, "traces"); len(got) != 2 || got[0] != got[1] {
		t.Errorf("the kept exports are\n%s\nwant the same text twice", strings.Join(got, "\n"))
	}
}

// A list of numbers comes packed or unpacked, as protobuf lets a sender
// write either; both are read as one.
func TestAListOfNumbersOfProtobufIsReadPackedOrUnpacked(t *testing.T) {
	msg := func(dp []byte) []byte {
		in := func(num protowire.Number, b []byte) []byte {
			return protowire.AppendBytes(protowire.AppendTag(nil, num, protowire.BytesType), b)
		}
		hist := append(in(1, dp), protowire.AppendVarint(protowire.AppendTag(nil, 2, protowire.VarintType), 2)...)
		metric := append(protowire.AppendString(protowire.AppendTag(nil, 1, protowire.BytesType), "latency"), in(9, hist)...)
		res, err := proto.Marshal(&resourcepb.Resource{Attributes: []*commonpb.KeyValue{stringAttr("service.name", "simbot")}})
		if err != nil {
			t.Fatal(err)
		}
		return in(1, append(in(1, res), in(2, in(2, metric))...))
	}
	counts, bounds := []uint64{1, 2, 3}, []float64{0.5, 2.5}
	var packedCounts, packedBounds, unpacked []byte
	for _, c := range counts {
		packedCounts = protowire.AppendFixed64(packedCounts, c)
		unpacked = protowire.AppendFixed64(protowire.AppendTag(unpacked, 6, protowire.Fixed64Type), c)
	}
	for _, b := range bounds {
		packedBounds = protowire.AppendFixed64(packedBounds, math.Float64bits(b))
		unpacked = protowire.AppendFixed64(protowire.AppendTag(unpacked, 7, protowire.Fixed64Type), math.Float64bits(b))
	}
	packed := protowire.AppendBytes(protowire.AppendTag(nil, 6, protowire.BytesType), packedCounts)
	packed = protowire.AppendBytes(protowire.AppendTag(packed, 7, protowire.BytesType), packedBounds)
	h, dir, _ := newService(t, nil)
	for _, dp := range [][]byte{packed, unpacked} {
		if w := export(h, "/ab", "Metrics", "application/x-protobuf", string(msg(dp))); w.Code != http.StatusOK {
			t.Fatalf("the answer is %d %s, want 200", w.Code, w.Body)
		}
	}
	got := keptRaw(t, dir, "metrics")
	if len(got) != 2 || got[0] != got[1] || !strings.Contains(got[0], `"bucketCounts":["1","2","3"],"explicitBounds":[0.5,2.5]`) {
		t.Errorf("the kept exports are\n%s\nwant the same text twice, with the counts and the bounds", strings.Join(got, "\n"))
	}
}

// An id of a wrong length is kept as the hexadecimal of its bytes, as an
// export of JSON keeps what it has; it makes no row of a span, as Trace
// reads a trace id of 16 bytes alone. A value of bytes stays in base64, as
// OTLP's JSON writes every bytes but an id.
func TestAnIdOfAWrongLengthAndAValueOfBytesOfProtobuf(t *testing.T) {
	g := newFixture(t, nil)
	d := tracesData(t)
	sp := d.ResourceSpans[0].ScopeSpans[0].Spans[0]
	sp.TraceId = mustHex(t, "0102030405060708090a0b0c0d0e0f")
	sp.Attributes = append(sp.Attributes, &commonpb.KeyValue{Key: "b", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_BytesValue{BytesValue: []byte{0xff, 0, 1}}}})
	exportProtobuf(t, g.h, "/ab", "Traces", d)
	got := keptRaw(t, g.dir, "traces")
	if len(got) != 1 || !strings.Contains(got[0], `"traceId":"0102030405060708090a0b0c0d0e0f"`) || !strings.Contains(got[0], `{"key":"b","value":{"bytesValue":"/wAB"}}`) {
		t.Errorf("the kept export is %v, want the trace id of 15 bytes in hexadecimal and the value of bytes in base64", got)
	}
	if n := rowCount(t, g, "SELECT count(*) FROM span"); n != 0 {
		t.Errorf("the store holds %d rows of spans, want none for a trace id of 15 bytes", n)
	}
}
