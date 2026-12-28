//go:build cgo

package telemetry

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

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
