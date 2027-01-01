package telemetry

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// asked sends the span of the Linker for one ask of connect/v1, as
// docs/reference/connect.md, "Records", has it: the span id id of traceA, at
// the path caller, of the answer status, to server. It runs from noon to the
// answer, a millisecond later.
func asked(t *testing.T, h http.Handler, id int, caller, server string, status int) {
	t.Helper()
	askedBy(t, h, id, caller, server, "/svc/model", status)
}

// askedBy is asked for a caller that holds the service by name.
func askedBy(t *testing.T, h http.Handler, id int, caller, server, name string, status int) {
	t.Helper()
	str := func(k, v string) string { return fmt.Sprintf(`{"key":%q,"value":{"stringValue":%q}}`, k, v) }
	attrs := []string{
		str("sealab.service", name),
		str(otlp.ServerPathAttr, server),
		str("sealab.connection.id", "9f1c2e4ab7d04c0e8a53d1f06b2e7c19"),
		str("sealab.caller_label", "bridged"),
		fmt.Sprintf(`{"key":"http.response.status_code","value":{"intValue":"%d"}}`, status),
	}
	span := fmt.Sprintf(`{"traceId":%q,"spanId":%q,"name":%q,"kind":2,"startTimeUnixNano":"%d","endTimeUnixNano":"%d","attributes":[%s]}`,
		traceA, spanID(id), otlp.ConnectionSpanName, noon.UnixNano(), noon.Add(time.Millisecond).UnixNano(), strings.Join(attrs, ","))
	if w := exportAs(h, caller, tracesOf(span), service.SpeakerSystem); w.Code != http.StatusOK {
		t.Fatalf("the Linker's span: %d %s", w.Code, w.Body)
	}
}

// servedSpan is the span of a server for one call, an hour after noon, on the
// connection of the span id connection.
func servedSpan(id, connection int, model string) string {
	s := linkedCall(id, connection, true, noon.Add(time.Hour), model)
	return strings.Replace(s, `"attributes":[{"key":"gen_ai`, `"attributes":[{"key":"user.prompt","value":{"stringValue":"a secret"}},{"key":"http.response.status_code","value":{"intValue":"200"}},{"key":"gen_ai`, 1)
}

// The Linker's span ends with its answer, and the connection lives on. A
// server's span that links it counts for the caller at any later time, in
// either order of the two spans.
func TestACallCountsAfterTheLinkersSpanOfItsConnectionEnded(t *testing.T) {
	for name, linkerFirst := range map[string]bool{"the Linker first": true, "the server first": false} {
		t.Run(name, func(t *testing.T) {
			h, _, _ := newService(t, nil)
			server := func() { sendSpans(t, h, "/svc/s1", servedSpan(2, 1, "counts")) }
			linker := func() { asked(t, h, 1, "/ab/t1", "/svc/s1", 101) }
			if linkerFirst {
				linker()
				server()
			} else {
				server()
				linker()
			}
			if got := usageCalls(t, h); !slices.Equal(got, []string{"/ab/t1 counts 1"}) {
				t.Errorf("Usage gives %q, want one call of /ab/t1", got)
			}
			w := servicetest.Serve(h, "/ab", "POST", "/"+readName+"/Calls", `{"service":"/svc/model"}`)
			var out readapi.CallsOutput
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatalf("Calls answers %d %s", w.Code, w.Body)
			}
			if len(out.Calls) != 1 || out.Calls[0].Path != "/t1" || out.Calls[0].Endpoint != "Messages" || out.Calls[0].Status != 200 {
				t.Errorf("Calls gives %+v, want the call of /t1", out.Calls)
			}
		})
	}
}

// A refusal gives no connection, so a server that states a call of a refused
// ask counts nothing.
func TestARefusedAskCountsNoCall(t *testing.T) {
	for name, c := range map[string]struct {
		status      int
		linkerFirst bool
	}{
		"503, the Linker first": {503, true},
		"503, the server first": {503, false},
		"200, the Linker first": {200, true},
		"200, the server first": {200, false},
	} {
		t.Run(name, func(t *testing.T) {
			h, _, _ := newService(t, nil)
			if c.linkerFirst {
				asked(t, h, 1, "/ab/t1", "/svc/s1", c.status)
			}
			sendSpans(t, h, "/svc/s1", servedSpan(2, 1, "counts"))
			if !c.linkerFirst {
				asked(t, h, 1, "/ab/t1", "/svc/s1", c.status)
			}
			if got := usageCalls(t, h); got != nil {
				t.Errorf("Usage gives %q, want nothing", got)
			}
			if got := traceOf(t, h, "/ab/t1", `{"trace_id":"`+traceA+`"}`); len(got.Spans) != 1 || got.Spans[0].Facts[otlp.ServerPathAttr] != "" {
				t.Errorf("Trace gives %+v, want the Linker's span alone, with no path of the server", got.Spans)
			}
		})
	}
}

// The server's span is the only record of a call's facts, so Trace gives them
// to each reader of the call: the caller, and a reader of the server's path.
// The Linker's span of the ask has none of them, and names the server's path to
// the root alone.
func TestTraceGivesTheFactsOfAServersSpan(t *testing.T) {
	for name, linkerFirst := range map[string]bool{"the Linker first": true, "the server first": false} {
		t.Run(name, func(t *testing.T) {
			h, _, _ := newService(t, nil)
			if linkerFirst {
				asked(t, h, 1, "/ab/t1", "/svc/s1", 101)
			}
			// The second span has no mark, and the third links no connection
			// of the store: neither is a call.
			sendSpans(t, h, "/svc/s1", servedSpan(2, 1, "counts"), linkedCall(3, 1, false, noon.Add(time.Second), "unmarked"), servedSpan(4, 7, "of-no-connection"))
			if !linkerFirst {
				asked(t, h, 1, "/ab/t1", "/svc/s1", 101)
			}
			for scope, want := range map[string]string{"/ab/t1": speakerServer, "/": speakerTask} {
				got := map[string]readapi.Span{}
				for _, sp := range traceOf(t, h, scope, `{"trace_id":"`+traceA+`"}`).Spans {
					got[sp.SpanID] = sp
				}
				if sp := got[spanID(2)]; sp.Speaker != want || sp.Facts["gen_ai.response.model"] != "counts" || sp.Facts["gen_ai.usage.output_tokens"] != "3" {
					t.Errorf("%s: the call is %+v, want the speaker %s and the facts", scope, sp, want)
				}
				if sp := got[spanID(1)]; sp.Facts["gen_ai.response.model"] != "" || (sp.Facts[otlp.ServerPathAttr] != "") != (scope == "/") {
					t.Errorf("%s: the span of the connection has the facts %v", scope, sp.Facts)
				}
				for _, id := range []string{spanID(3), spanID(4)} {
					if sp := got[id]; len(sp.Facts) != 0 {
						t.Errorf("%s: a span that is no call has the facts %v", scope, sp.Facts)
					}
				}
			}
		})
	}
}

// followed returns the lines of one whole answer of Follow.
func followed(t *testing.T, h http.Handler, scope, body string) []line {
	t.Helper()
	w := servicetest.Serve(h, scope, "POST", "/"+readName+"/Follow", body)
	if w.Code != http.StatusOK {
		t.Fatalf("Follow %s: %d %s", body, w.Code, w.Body)
	}
	var out []line
	for dec := json.NewDecoder(w.Body); dec.More(); {
		var l line
		if err := dec.Decode(&l); err != nil {
			t.Fatal(err)
		}
		out = append(out, l)
	}
	return out
}

// A caller follows its own path. It gets the span of each of its calls, which
// the server sent from a path of its own, and never that path, nor the calls
// of another caller.
func TestFollowGivesACallerTheSpansOfItsCalls(t *testing.T) {
	h, _, _ := newService(t, nil)
	asked(t, h, 1, "/ab/t1", "/svc/s1", 101)
	asked(t, h, 8, "/cd/t2", "/svc/s1", 101)
	asked(t, h, 9, "/ab/t3", "/svc/s1", 101)
	sendSpans(t, h, "/svc/s1", servedSpan(2, 1, "of-t1"), servedSpan(3, 8, "of-t2"), servedSpan(4, 9, "of-t3"))
	for _, body := range []string{`{"once":true}`, `{"once":true,"last":1}`, `{"once":true,"signals":["traces"]}`} {
		lines := followed(t, h, "/ab", body)
		if len(lines) == 0 {
			t.Fatalf("%s: Follow gives nothing", body)
		}
		// With last 1, the export of the server is the newest of the path.
		if strings.Contains(body, "last") && len(lines) != 1 {
			t.Errorf("%s: Follow gives %d lines, want 1", body, len(lines))
		}
		last := lines[len(lines)-1]
		text := string(last.Export)
		// One line holds the calls of both callers, each in a resource of
		// its own, and has the path of the first.
		if last.Path != "/t1" || last.Signal != "traces" {
			t.Errorf("%s: the last line is %s %s %s, want the calls of /t1 and /t3", body, last.Path, last.Signal, text)
		}
		for _, want := range []string{spanID(2), "of-t1", `"/ab/t1"`, spanID(4), "of-t3", `"/ab/t3"`} {
			if !strings.Contains(text, want) {
				t.Errorf("%s: the last line lacks %s: %s", body, want, text)
			}
		}
		for _, l := range lines {
			for _, hidden := range []string{"svc/s1", "of-t2", "/cd/t2", "a secret"} {
				if strings.Contains(string(l.Export), hidden) {
					t.Errorf("%s: Follow gives %q: %s", body, hidden, l.Export)
				}
			}
		}
	}
	// The server's path reads its export whole.
	if got := followed(t, h, "/svc/s1", `{"once":true}`); len(got) != 1 || !strings.Contains(string(got[0].Export), "a secret") {
		t.Errorf("the server's Follow gives %+v, want its export", got)
	}
	// A reader of metrics gets no span.
	if got := followed(t, h, "/ab", `{"once":true,"signals":["metrics"]}`); len(got) != 0 {
		t.Errorf("Follow of metrics gives %+v", got)
	}
}

// A link counts only for the Linker's span of a connection. A server's span
// that links a span of the speaker system with another name adds no call to
// the one that that span states, whatever server path it names.
func TestALinkToASpanOfNoConnectionAddsNoCall(t *testing.T) {
	h, _, _ := newService(t, nil)
	stated := spanOf(traceA, spanID(1), "", "model/Messages", noon, time.Second, "")
	stated = stated[:len(stated)-1] + `,"attributes":[{"key":"sealab.server.path","value":{"stringValue":"/svc/s1"}},{"key":"gen_ai.response.model","value":{"stringValue":"of-the-system"}}]}`
	if w := exportAs(h, "/ab/t1", tracesOf(stated), service.SpeakerSystem); w.Code != http.StatusOK {
		t.Fatalf("the Linker's span: %d %s", w.Code, w.Body)
	}
	sendSpans(t, h, "/svc/s1", linkedCall(2, 1, true, noon.Add(time.Millisecond), "of-the-server"))
	if got := usageCalls(t, h); !slices.Equal(got, []string{"/ab/t1 of-the-system 1"}) {
		t.Errorf("Usage gives %q, want the call of the system alone", got)
	}
}

// A server's span that comes before the Linker's span goes to the trace of its
// sender's task. Its caller reads it in the trace of the call, in Follow as in
// Trace.
func TestFollowGivesACallInTheTraceOfTheCall(t *testing.T) {
	h, _, _ := newService(t, nil)
	task := "00-" + strings.Repeat("c", 32) + "-" + spanID(9) + "-01"
	if code := exportWith(h, "/svc/s1", "Traces", "application/json", tracesOf(servedSpan(2, 1, "counts")), task, ""); code != http.StatusOK {
		t.Fatalf("the server's export: %d", code)
	}
	asked(t, h, 1, "/ab/t1", "/svc/s1", 101)
	lines := followed(t, h, "/ab/t1", `{"once":true}`)
	var calls string
	for _, l := range lines {
		if strings.Contains(string(l.Export), `"counts"`) {
			calls = string(l.Export)
		}
	}
	if !strings.Contains(calls, `"traceId":"`+traceA+`"`) || strings.Contains(calls, `"traceId":"`+strings.Repeat("c", 32)) {
		t.Errorf("Follow gives %q, want the call in the trace %s", calls, traceA)
	}
}

// The form that Follow makes of a server's export: a resource of the caller, and
// each span with what the rows hold of it, a whole number as an integer.
func TestFollowMakesTheFormOfAServersExport(t *testing.T) {
	h, _, _ := newService(t, nil)
	asked(t, h, 1, "/ab/t1", "/svc/s1", 101)
	start, end := noon.Add(time.Hour), noon.Add(time.Hour+time.Second)
	sendSpans(t, h, "/svc/s1", fmt.Sprintf(`{"traceId":%q,"spanId":%q,"parentSpanId":%q,"name":"Messages","kind":1,"startTimeUnixNano":"%d","endTimeUnixNano":"%d",`+
		`"status":{"code":2,"message":"a secret"},"links":[{"traceId":%q,"spanId":%q,"attributes":[{"key":%q,"value":{"boolValue":true}}]}],"attributes":[`+
		`{"key":"gen_ai.response.model","value":{"stringValue":"counts"}},`+
		`{"key":"gen_ai.usage.input_tokens","value":{"intValue":"5"}},`+
		`{"key":"gen_ai.usage.output_tokens","value":{"stringValue":"3"}},`+
		`{"key":"http.response.status_code","value":{"intValue":"529"}},`+
		`{"key":"http.request.body.size","value":{"intValue":"11"}},`+
		`{"key":"http.response.body.size","value":{"intValue":"13"}}]}`,
		traceA, spanID(2), spanID(5), start.UnixNano(), end.UnixNano(), traceA, spanID(1), service.ConnectionLinkAttr))
	lines := followed(t, h, "/ab", `{"once":true}`)
	if len(lines) != 2 {
		t.Fatalf("Follow gives %+v, want the Linker's span and the call", lines)
	}
	want := fmt.Sprintf(`{"resourceSpans":[{"resource":{"attributes":[`+
		`{"key":"service.name","value":{"stringValue":"/svc/model"}},`+
		`{"key":"sealab.path","value":{"stringValue":"/ab/t1"}},`+
		`{"key":"sealab.speaker","value":{"stringValue":"server"}}]},`+
		`"scopeSpans":[{"scope":{"name":"sealab.service"},"spans":[{"traceId":%q,"spanId":%q,"parentSpanId":%q,"name":"Messages","kind":2,"startTimeUnixNano":"%d","endTimeUnixNano":"%d",`+
		`"status":{"code":2},"links":[{"traceId":%q,"spanId":%q}],"attributes":[`+
		`{"key":"gen_ai.response.model","value":{"stringValue":"counts"}},`+
		`{"key":"gen_ai.usage.input_tokens","value":{"intValue":"5"}},`+
		`{"key":"gen_ai.usage.output_tokens","value":{"intValue":"3"}},`+
		`{"key":"http.response.status_code","value":{"intValue":"529"}},`+
		`{"key":"http.request.body.size","value":{"intValue":"11"}},`+
		`{"key":"http.response.body.size","value":{"intValue":"13"}}]}]}]}]}`,
		traceA, spanID(2), spanID(5), start.UnixNano(), end.UnixNano(), traceA, spanID(1))
	var got, wanted any
	if err := json.Unmarshal(lines[1].Export, &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(want), &wanted); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, wanted) {
		t.Errorf("Follow gives\n%s\nwant\n%s", lines[1].Export, want)
	}
}

// The form of a server's export is longer than the export for a span that
// states little, and a line of Follow has a bound. The form holds the spans
// that fit.
func TestAFormOfAServersExportStaysWithinTheBoundOfALine(t *testing.T) {
	h, _, _ := newService(t, nil)
	asked(t, h, 1, "/ab/t1", "/svc/s1", 101)
	const sent = 8000
	scope := &tracepb.ScopeSpans{}
	for i := range sent {
		scope.Spans = append(scope.Spans, &tracepb.Span{TraceId: mustHex(t, traceA), SpanId: mustHex(t, spanID(i+2)), Links: []*tracepb.Span_Link{{
			TraceId: mustHex(t, traceA), SpanId: mustHex(t, spanID(1)),
			Attributes: []*commonpb.KeyValue{{Key: service.ConnectionLinkAttr, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: true}}}},
		}}})
	}
	body, err := proto.Marshal(&tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{ScopeSpans: []*tracepb.ScopeSpans{scope}}}})
	if err != nil {
		t.Fatal(err)
	}
	if w := export(h, "/svc/s1", "Traces", "application/x-protobuf", string(body)); w.Code != http.StatusOK {
		t.Fatalf("the server's export: %d %s", w.Code, w.Body)
	}
	w := servicetest.Serve(h, "/ab", "POST", "/"+readName+"/Follow", `{"once":true,"last":1}`)
	text := strings.TrimSuffix(w.Body.String(), "\n")
	var l line
	if err := json.Unmarshal([]byte(text), &l); err != nil {
		t.Fatalf("Follow gives no one line: %d, %v", w.Code, err)
	}
	if len(text) >= 2<<20 || len(l.Export) > MaxKept {
		t.Errorf("the line has %d bytes and its export %d, want at most 2 MiB and MaxKept", len(text), len(l.Export))
	}
	// As many spans as fit, and not all of them.
	if got := strings.Count(string(l.Export), `"kind":2`); got == 0 || got >= sent || len(l.Export) < MaxKept-1024 {
		t.Errorf("the form holds %d spans of %d in %d bytes, want the first that fit", got, sent, len(l.Export))
	}
}

// Follow has one resource for each caller and each name, also when the spans
// of one name are not next to each other in the server's export.
func TestFollowHasOneResourceForEachCallerAndName(t *testing.T) {
	h, _, _ := newService(t, nil)
	askedBy(t, h, 1, "/ab/t1", "/svc/s1", "/a", 101)
	askedBy(t, h, 8, "/ab/t1", "/svc/s1", "/b", 101)
	sendSpans(t, h, "/svc/s1", servedSpan(2, 1, "counts"), servedSpan(3, 8, "counts"), servedSpan(4, 1, "counts"))
	lines := followed(t, h, "/ab", `{"once":true,"last":1}`)
	if len(lines) != 1 {
		t.Fatalf("Follow gives %d lines, want 1", len(lines))
	}
	var export struct {
		ResourceSpans []struct {
			Resource struct {
				Attributes []struct {
					Value struct{ StringValue string }
				}
			}
			ScopeSpans []struct{ Spans []struct{ SpanID string } }
		}
	}
	if err := json.Unmarshal(lines[0].Export, &export); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range export.ResourceSpans {
		g := r.Resource.Attributes[0].Value.StringValue
		for _, sp := range r.ScopeSpans[0].Spans {
			g += " " + sp.SpanID
		}
		got = append(got, g)
	}
	want := []string{"/a " + spanID(2) + " " + spanID(4), "/b " + spanID(3)}
	if !slices.Equal(got, want) {
		t.Errorf("Follow gives the resources %q, want %q", got, want)
	}
}

// A server's span can come before the record of its connection. A caller that
// follows gets nothing at that time, and it gets the span when the record is
// there: no read that found nothing moves its cursor past the server's export.
func TestAQuietFollowGetsACallWhoseRecordComesLater(t *testing.T) {
	f := newFixture(t, nil)
	fl := follow(t, f.h, "/ab/t1", `{}`)
	sendSpans(t, f.h, "/svc/s1", linkedCall(2, 1, true, noon.Add(time.Second), "counts"))
	fl.none()
	connectionEndsAs(t, f.h, 1, "/ab/t1", "/svc/s1")
	first := fl.next()
	if first["cursor"] != "1" {
		t.Fatalf("the first line is %v, want the export of the server, with the cursor 1", first)
	}
}
