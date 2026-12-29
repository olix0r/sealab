package telemetry

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/hop"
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
	str := func(k, v string) string { return fmt.Sprintf(`{"key":%q,"value":{"stringValue":%q}}`, k, v) }
	attrs := []string{
		str("sealab.service", "/svc/model"),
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
	for name, linkerFirst := range map[string]bool{"the Linker first": true, "the server first": false} {
		t.Run(name, func(t *testing.T) {
			h, _, _ := newService(t, nil)
			if linkerFirst {
				asked(t, h, 1, "/ab/t1", "/svc/s1", 503)
			}
			sendSpans(t, h, "/svc/s1", servedSpan(2, 1, "counts"))
			if !linkerFirst {
				asked(t, h, 1, "/ab/t1", "/svc/s1", 503)
			}
			if got := usageCalls(t, h); got != nil {
				t.Errorf("Usage gives %q, want nothing", got)
			}
			if got := traceOf(t, h, "/ab/t1", `{"trace_id":"`+traceA+`"}`); len(got.Spans) != 1 {
				t.Errorf("Trace gives %+v, want the Linker's span alone", got.Spans)
			}
		})
	}
}

// The server's span is the only record of a call's facts, so Trace gives them
// to each reader of the call: the caller, and a reader of the server's path.
// The Linker's span of the ask has no facts.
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
				if sp := got[spanID(1)]; len(sp.Facts) != 0 {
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

// The relay's call has its facts on the Linker's span, from the trailer. A
// server's span that links that span adds no call: a link counts only for the
// Linker's span of a connection.
func TestARelayedCallCountsOnce(t *testing.T) {
	h, _, _ := newService(t, nil)
	relayed := spanOf(traceA, spanID(1), "", "model/Messages", noon, time.Second, "")
	relayed = relayed[:len(relayed)-1] + `,"attributes":[{"key":"sealab.server.path","value":{"stringValue":"/svc/s1"}},{"key":"gen_ai.response.model","value":{"stringValue":"of-the-trailer"}}]}`
	if w := exportAs(h, "/ab/t1", tracesOf(relayed), service.SpeakerSystem); w.Code != http.StatusOK {
		t.Fatalf("the Linker's span: %d %s", w.Code, w.Body)
	}
	sendSpans(t, h, "/svc/s1", linkedCall(2, 1, true, noon.Add(time.Millisecond), "of-the-server"))
	if got := usageCalls(t, h); !slices.Equal(got, []string{"/ab/t1 of-the-trailer 1"}) {
		t.Errorf("Usage gives %q, want the call of the trailer alone", got)
	}
}

// A connection of connect/v1 says in CONNECT who speaks, and the header
// Sealab-Speaker says nothing on it.
func TestTheSpeakerOfAConnectionIsTheOneOfCONNECT(t *testing.T) {
	for name, c := range map[string]struct {
		system bool
		header string
		want   string
	}{
		"a task that states the header": {false, service.SpeakerSystem, speakerTask},
		"the Linker with no header":     {true, "", speakerSystem},
		"a header that is no speaker":   {false, "other", speakerTask},
	} {
		t.Run(name, func(t *testing.T) {
			h, _, _ := newService(t, nil)
			r := servicetest.NewRequest("/ab/t1", "POST", "/"+svcName+"/Traces", tracesOf(spanOf(traceA, spanID(1), "", "x", noon, time.Second, "")))
			r.Header.Set("Content-Type", "application/json")
			if c.header != "" {
				r.Header.Set(service.SpeakerHeader, c.header)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r.WithContext(hop.WithSpeaker(r.Context(), c.system)))
			if w.Code != http.StatusOK {
				t.Fatalf("the export: %d %s", w.Code, w.Body)
			}
			got := traceOf(t, h, "/ab/t1", `{"trace_id":"`+traceA+`"}`).Spans
			if len(got) != 1 || got[0].Speaker != c.want {
				t.Errorf("Trace gives %+v, want the speaker %s", got, c.want)
			}
		})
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
