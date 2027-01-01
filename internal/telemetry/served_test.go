//go:build cgo

package telemetry

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// readOf returns the answer of an endpoint of the read service as scope.
func readOf(t *testing.T, h http.Handler, scope, endpoint, body string) string {
	t.Helper()
	w := servicetest.Serve(h, scope, "POST", "/"+readName+"/"+endpoint, body)
	if w.Code != http.StatusOK {
		t.Fatalf("%s %s as %s: the answer is %d %s", endpoint, body, scope, w.Code, w.Body)
	}
	return w.Body.String()
}

// traceLines returns "speaker path name" for each span of the trace that scope
// reads.
func traceLines(t *testing.T, h http.Handler, scope, trace string) []string {
	t.Helper()
	var out []string
	for _, sp := range traceOf(t, h, scope, `{"trace_id":"`+trace+`"}`).Spans {
		out = append(out, sp.Speaker+" "+sp.Path+" "+sp.Name)
	}
	return out
}

// callLines returns "path service endpoint trace span" for each call that Calls
// gives scope of the service name.
func callLines(t *testing.T, h http.Handler, scope, name string) []string {
	t.Helper()
	var out struct {
		Calls []struct {
			Path, Service, Endpoint string
			TraceID                 string `json:"trace_id"`
			SpanID                  string `json:"span_id"`
		}
	}
	body := readOf(t, h, scope, "Calls", `{"service":"`+name+`"}`)
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("the answer of Calls is %s: %v", body, err)
	}
	var lines []string
	for _, c := range out.Calls {
		lines = append(lines, strings.Join([]string{c.Path, c.Service, c.Endpoint, c.TraceID, c.SpanID}, " "))
	}
	return lines
}

// A server's span that counts by the rule of Usage, with or without facts, is
// in the caller's Trace and in its Calls: with the caller's path and the speaker
// server, and never with the path of the server. A span that fails the rule is
// in neither, whichever comes first, the span or the Linker's word.
func TestTheCallerReadsAServersSpanThatCounts(t *testing.T) {
	for name, order := range map[string][]string{
		"the record, then the spans": {"record", "spans", "end"},
		"the spans, then the record": {"spans", "record", "end"},
		"the spans, then the end":    {"spans", "end"},
	} {
		t.Run(name, func(t *testing.T) {
			h, _, _ := newService(t, nil)
			// No facts: a call that is no model call counts too.
			bare := strings.Split(linkedCall(2, 1, true, noon.Add(time.Second), ""), `,"attributes":[{"key":"gen_ai`)[0] + "}"
			for _, step := range order {
				switch step {
				case "record":
					connectionBegins(t, h, "/ab/t1", "/svc/s1")
				case "end":
					connectionEnds(t, h, "/ab/t1", "/svc/s1")
				case "spans":
					sendSpans(t, h, "/svc/s1", bare,
						linkedCall(3, 1, true, noon.Add(-time.Second), "before-the-connection"),
						linkedCall(5, 1, false, noon.Add(time.Second), "of-an-unmarked-link"))
					sendSpans(t, h, "/svc/other", linkedCall(6, 1, true, noon.Add(time.Second), "from-another-path"))
				}
			}
			want := []string{"system /t1 sealab.connection", "server /t1 Messages"}
			if got := traceLines(t, h, "/ab", traceA); !slices.Equal(got, want) {
				t.Errorf("Trace gives %q, want %q", got, want)
			}
			calls := []string{fmt.Sprintf("/t1 model Messages %s %s", traceA, spanID(2))}
			if got := callLines(t, h, "/ab", "model"); !slices.Equal(got, calls) {
				t.Errorf("Calls gives %q, want %q", got, calls)
			}
			for _, endpoint := range []string{"Trace", "Calls", "Follow"} {
				body := map[string]string{"Trace": `{"trace_id":"` + traceA + `"}`, "Calls": `{"service":"model"}`, "Follow": `{"once":true}`}[endpoint]
				if got := readOf(t, h, "/ab", endpoint, body); strings.Contains(got, "svc") || strings.Contains(got, "s1") {
					t.Errorf("%s gives the path of the server: %s", endpoint, got)
				}
			}
			// The row of a connection holds its server's path.
			for _, sp := range traceOf(t, h, "/ab", `{"trace_id":"`+traceA+`"}`).Spans {
				if sp.Name == "sealab.connection" && sp.Facts[otlp.ServerPathAttr] != "" {
					t.Errorf("Trace gives the connection the facts %v", sp.Facts)
				}
			}
			if got := callLines(t, h, "/ab", "other"); got != nil {
				t.Errorf("Calls of another name gives %q", got)
			}
			if got := callLines(t, h, "/cd", "model"); got != nil {
				t.Errorf("Calls gives another realm %q", got)
			}
			if got := traceLines(t, h, "/cd", traceA); got != nil {
				t.Errorf("Trace gives another realm %q", got)
			}
		})
	}
}

// A reader of both paths sees the server's span once, with its own path and
// speaker. A caller sees it in the trace of the call also when the join of
// traces moved it into the server's trace, as for a span that comes before the
// record of its connection, and the call is one.
func TestAServersSpanThatMovedStaysInTheCallersTrace(t *testing.T) {
	h, _, _ := newService(t, nil)
	other := strings.Repeat("c", 32)
	export := tracesOf(linkedCall(2, 1, true, noon.Add(time.Second), "counts"))
	send := func() {
		t.Helper()
		if code := exportWith(h, "/svc/s1", "Traces", "application/json", export, "00-"+other+"-"+spanID(9)+"-01", ""); code != http.StatusOK {
			t.Fatalf("the server's export: %d", code)
		}
	}
	send()
	connectionBegins(t, h, "/ab/t1", "/svc/s1")
	send()
	want := []string{"system /t1 sealab.connection", "server /t1 Messages"}
	if got := traceLines(t, h, "/ab", traceA); !slices.Equal(got, want) {
		t.Errorf("Trace gives %q, want %q", got, want)
	}
	if got := callLines(t, h, "/ab", "model"); len(got) != 1 || !strings.Contains(got[0], traceA) {
		t.Errorf("Calls gives %q, want one call in the trace of the connection", got)
	}
	all := []string{"system /ab/t1 sealab.connection", "task /svc/s1 Messages"}
	if got := traceLines(t, h, "/", traceA); !slices.Equal(got, all) {
		t.Errorf("Trace at / gives %q, want %q", got, all)
	}
}

// callsOf returns the answer of Calls of the service model to scope, for the
// path of the question.
func callsOf(t *testing.T, h http.Handler, scope, path string) CallsOutput {
	t.Helper()
	body := readOf(t, h, scope, "Calls", `{"service":"model","path":"`+path+`"}`)
	var out CallsOutput
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("the answer of Calls is %s: %v", body, err)
	}
	return out
}

// The path of the question, and not the reader's own path, says how Trace
// gives a server's span that the reader can read by both paths.
func TestTraceGivesAServersSpanByThePathOfTheQuestion(t *testing.T) {
	h, _, _ := newService(t, nil)
	connectionEnds(t, h, "/ab/t1", "/ab/s1")
	sendSpans(t, h, "/ab/s1", linkedCall(2, 1, true, noon.Add(time.Second), "counts"))
	for path, want := range map[string]string{"/": "task /s1", "/t1": "server /t1"} {
		sp := traceOf(t, h, "/ab", `{"trace_id":"`+traceA+`","path":"`+path+`"}`).Spans
		if got := sp[len(sp)-1].Speaker + " " + sp[len(sp)-1].Path; got != want {
			t.Errorf("Trace of the path %s gives %q, want %q", path, got, want)
		}
	}
}

func TestCallsSaysThatACallFailed(t *testing.T) {
	h, _, _ := newService(t, nil)
	connectionEnds(t, h, "/ab/t1", "/svc/s1")
	failed := `{"status":{"code":2},` + linkedCall(2, 1, true, noon.Add(time.Second), "counts")[1:]
	sendSpans(t, h, "/svc/s1", failed, linkedCall(3, 1, true, noon.Add(2*time.Second), "counts"))
	calls := callsOf(t, h, "/ab", "/").Calls
	if len(calls) != 2 || !calls[0].Error || calls[1].Error {
		t.Errorf("Calls gives %+v, want the first call failed and the second not", calls)
	}
}

// Calls gives the newest calls of its bound, the oldest of them first.
func TestCallsGivesTheNewestCalls(t *testing.T) {
	was := callsMost
	callsMost = 2
	t.Cleanup(func() { callsMost = was })
	h, _, _ := newService(t, nil)
	connectionEnds(t, h, "/ab/t1", "/svc/s1")
	for id := 2; id <= 4; id++ {
		sendSpans(t, h, "/svc/s1", linkedCall(id, 1, true, noon.Add(time.Duration(id)*time.Second), "counts"))
	}
	var got []string
	for _, c := range callsOf(t, h, "/ab", "/").Calls {
		got = append(got, c.SpanID)
	}
	if want := []string{spanID(3), spanID(4)}; !slices.Equal(got, want) {
		t.Errorf("Calls gives the spans %q, want %q", got, want)
	}
}

func TestCallsGivesTheCallsOfThePathOfTheQuestion(t *testing.T) {
	h, _, _ := newService(t, nil)
	connectionEnds(t, h, "/ab/t1", "/svc/s1")
	connectionEndsAs(t, h, 7, "/ab/t2", "/svc/s1")
	sendSpans(t, h, "/svc/s1",
		linkedCall(2, 1, true, noon.Add(time.Second), "counts"),
		linkedCall(3, 7, true, noon.Add(time.Second), "counts"))
	calls := callsOf(t, h, "/ab", "/t2").Calls
	if len(calls) != 1 || calls[0].Path != "/t2" {
		t.Errorf("Calls of the path /t2 gives %+v, want the call of /t2 alone", calls)
	}
}

func TestCallsSaysWhenTheRowsThatWentArrived(t *testing.T) {
	f := newFixture(t, nil)
	connectionEnds(t, f.h, "/ab/t1", "/svc/s1")
	sendSpans(t, f.h, "/svc/s1", linkedCall(2, 1, true, noon.Add(time.Second), "counts"))
	if got := callsOf(t, f.h, "/ab", "/").RowsAfter; got != "" {
		t.Fatalf("with no row gone, Calls says %q", got)
	}
	var at int64
	if err := f.s.store.r.QueryRow("SELECT max(at) FROM arrival").Scan(&at); err != nil {
		t.Fatal(err)
	}
	f.s.store.maxRows = 1
	sendSpans(t, f.h, "/ab/t2", spansAt(10, 1, noon)...)
	if got := callsOf(t, f.h, "/ab", "/").RowsAfter; got != instant(at) {
		t.Errorf("Calls says %q, want the time of the last export that went, %s", got, instant(at))
	}
}

// Calls gives the status and the bytes that a server's span states, and none
// for a span that states none or states no count, whichever comes first, the
// span or the Linker's word. Usage counts none of them.
func TestCallsGivesTheStatusAndTheBytesThatTheServerStates(t *testing.T) {
	stated := func(id int, attrs string) string {
		s := linkedCall(id, 1, true, noon.Add(time.Duration(id)*time.Millisecond), "")
		return s[:strings.Index(s, `,"attributes":[{"key":"gen_ai`)] + `,"attributes":[` + attrs + `]}`
	}
	num := func(key, value string) string { return `{"key":"` + key + `","value":{"intValue":"` + value + `"}}` }
	for name, order := range map[string][]string{
		"the record, then the spans": {"record", "spans"},
		"the spans, then the record": {"spans", "record"},
	} {
		t.Run(name, func(t *testing.T) {
			h, _, _ := newService(t, nil)
			for _, step := range order {
				switch step {
				case "record":
					connectionBegins(t, h, "/ab/t1", "/svc/s1")
				case "spans":
					sendSpans(t, h, "/svc/s1",
						stated(2, num("http.response.status_code", "200")+","+num("http.request.body.size", "0")+","+num("http.response.body.size", "35")),
						stated(3, ""),
						stated(4, num("http.response.status_code", "99")+","+num("http.request.body.size", "-1")+`,{"key":"http.response.body.size","value":{"stringValue":"many"}}`))
				}
			}
			got := readOf(t, h, "/ab", "Calls", `{"service":"model"}`)
			var out struct{ Calls []map[string]any }
			if err := json.Unmarshal([]byte(got), &out); err != nil || len(out.Calls) != 3 {
				t.Fatalf("Calls gives %s: %v", got, err)
			}
			for i, want := range []string{"200 0 35", "<nil> <nil> <nil>", "<nil> <nil> <nil>"} {
				c := out.Calls[i]
				if got := fmt.Sprint(c["status"], c["bytes_up"], c["bytes_down"]); got != want {
					t.Errorf("call %d states %s, want %s", i, got, want)
				}
			}
			if got := readOf(t, h, "/ab", "Usage", `{}`); strings.Contains(got, `"calls":`) {
				t.Errorf("Usage counts them: %s", got)
			}
		})
	}
}

// At the root, the path of the host, Calls finds a call by the name of the host
// that the Linker states of its connection, so it holds each caller's calls of
// a service whatever name the caller holds it by. Below the root it finds a
// call by the caller's name.
func TestCallsAtTheRootFindsACallByTheNameOfTheHost(t *testing.T) {
	const hostName = `{"key":"sealab.host_service","value":{"stringValue":"main.model"}}`
	for name, order := range map[string][]string{
		"the record, then the span": {"record", "span"},
		"the span, then the record": {"span", "record"},
	} {
		t.Run(name, func(t *testing.T) {
			h, _, _ := newService(t, nil)
			for _, step := range order {
				switch step {
				case "record":
					connectionBeginsWith(t, h, "/ab/t1", "/svc/s1", servedName+","+hostName)
				case "span":
					sendSpans(t, h, "/svc/s1", linkedCall(2, 1, true, noon.Add(time.Second), "big"))
				}
			}
			for _, c := range []struct {
				scope, name string
				want        int
			}{{"/", "main.model", 1}, {"/", "model", 0}, {"/ab", "model", 1}, {"/ab", "main.model", 0}} {
				if got := callLines(t, h, c.scope, c.name); len(got) != c.want {
					t.Errorf("Calls as %s of %s gives %q, want %d", c.scope, c.name, got, c.want)
				}
			}
			for _, sp := range traceOf(t, h, "/", `{"trace_id":"`+traceA+`"}`).Spans {
				want := map[string]string{"sealab.service": "model", "sealab.host_service": "main.model", otlp.ServerPathAttr: "/svc/s1"}
				if sp.Name == "sealab.connection" && !maps.Equal(sp.Facts, want) {
					t.Errorf("Trace gives the root's connection the facts %v, want %v", sp.Facts, want)
				}
			}
		})
	}
}
