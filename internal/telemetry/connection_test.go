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

	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// A span of a task is one model call of the caller of a connection only when
// it has a marked link to the Linker's span of the connection, that span says
// that the connection led to the path that the export came from, and the span
// starts within the life of the connection. A parent that is the Linker's span
// gives nothing, and no more does a link with no mark.
func TestAServersSpanCountsForTheCallerOfItsConnection(t *testing.T) {
	h, _, _ := newService(t, nil)
	connectionEnds(t, h, "/ab/t1", "/svc/s1")
	parentAlone := spanOf(traceA, spanID(7), spanID(1), "Messages", noon.Add(time.Second), time.Second, "")
	parentAlone = parentAlone[:len(parentAlone)-1] + `,"attributes":[{"key":"gen_ai.response.model","value":{"stringValue":"of-a-parent-alone"}}]}`
	sendSpans(t, h, "/svc/s1",
		linkedCall(2, 1, true, noon.Add(time.Second), "counts"),
		linkedCall(3, 1, true, noon.Add(-time.Second), "before-the-connection"),
		linkedCall(4, 1, true, noon.Add(11*time.Second), "after-the-connection"),
		linkedCall(5, 1, false, noon.Add(time.Second), "of-an-unmarked-link"),
		parentAlone)
	sendSpans(t, h, "/svc/other", linkedCall(6, 1, true, noon.Add(time.Second), "from-another-path"))

	w := servicetest.Serve(h, "/", "POST", "/"+readName+"/Usage", `{}`)
	var out readapi.UsageOutput
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("Usage answers %d %s", w.Code, w.Body)
	}
	if len(out.Rows) != 1 || out.Rows[0].Path != "/ab/t1" || out.Rows[0].Model != "counts" || out.Rows[0].Calls != 1 || out.Rows[0].OutputTokens != 3 {
		t.Errorf("Usage gives %+v, want one call of /ab/t1 with the model counts", out.Rows)
	}
}

// The path to which the Linker handed a connection names ids that can be above
// the caller's realm. The row of the connection's span holds it for the rule of
// a server's span, and no answer to a caller does: not Trace, and not the kept
// export that Follow gives.
func TestNoCallerReadsThePathOfTheServerOfItsConnection(t *testing.T) {
	h, _, _ := newService(t, nil)
	server := `{"key":"` + otlp.ServerPathAttr + `","value":{"stringValue":"/above/daemon/task"}}`
	record := fmt.Sprintf(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"eventName":%q,"traceId":%q,"spanId":%q,"timeUnixNano":"%d","attributes":[%s]}]}]}]}`,
		otlp.ConnectionStartedEvent, traceA, spanID(1), noon.UnixNano(), server)
	r := servicetest.NewRequest("/out/in/t1", "POST", "/"+svcName+"/Logs", record)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set(service.SpeakerHeader, service.SpeakerSystem)
	w := httptest.NewRecorder()
	if h.ServeHTTP(w, r); w.Code != http.StatusOK {
		t.Fatalf("the Linker's record: %d %s", w.Code, w.Body)
	}
	noServer := func(when string) {
		t.Helper()
		got := traceOf(t, h, "/out/in", `{"trace_id":"`+traceA+`"}`)
		if len(got.Spans) != 1 || len(got.Spans[0].Facts) != 0 {
			t.Errorf("%s, Trace gives %+v, want one span with no facts", when, got.Spans)
		}
		kept := servicetest.Serve(h, "/out/in", "POST", "/"+readName+"/Follow", `{"once":true}`).Body.String()
		if strings.Contains(kept, "above") || strings.Contains(kept, otlp.ServerPathAttr) {
			t.Errorf("%s, Follow gives the server's path: %s", when, kept)
		}
	}
	noServer("with the record of the begin")
	span := fmt.Sprintf(`{"traceId":%q,"spanId":%q,"name":%q,"kind":1,"startTimeUnixNano":"%d","endTimeUnixNano":"%d","attributes":[%s]}`,
		traceA, spanID(1), otlp.ConnectionSpanName, noon.UnixNano(), noon.Add(time.Second).UnixNano(), server)
	if w := exportAs(h, "/out/in/t1", tracesOf(span), service.SpeakerSystem); w.Code != http.StatusOK {
		t.Fatalf("the Linker's span: %d %s", w.Code, w.Body)
	}
	noServer("with the span")
}

// The record of a connection's start makes an open row named for the
// connection when the Linker sends it, and none when a task does.
func TestTheRecordOfAConnectionsStartMakesAnOpenRow(t *testing.T) {
	h, _, _ := newService(t, nil)
	send := func(span int, speaker string) {
		t.Helper()
		record := fmt.Sprintf(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"eventName":%q,"traceId":%q,"spanId":%q,"timeUnixNano":"%d"}]}]}]}`,
			otlp.ConnectionStartedEvent, traceA, spanID(span), noon.UnixNano())
		if code := exportWith(h, "/ab/t1", "Logs", "application/json", record, "", speaker); code != http.StatusOK {
			t.Fatalf("the record of the speaker %q: %d", speaker, code)
		}
	}
	send(1, service.SpeakerSystem)
	send(2, "")
	got := traceOf(t, h, "/ab/t1", `{"trace_id":"`+traceA+`"}`)
	if len(got.Spans) != 1 || got.Spans[0].SpanID != spanID(1) || got.Spans[0].Name != otlp.ConnectionSpanName || !got.Spans[0].Open || got.Spans[0].DurationNS != 0 {
		t.Errorf("Trace gives %+v, want the open span of the connection alone", got.Spans)
	}
}

// linkedCall returns a server's span of a call of model that starts at start,
// with a link to the span connection of traceA, which the link marks as a
// connection when marked is true.
func linkedCall(id, connection int, marked bool, start time.Time, model string) string {
	mark := ""
	if marked {
		mark = `,"attributes":[{"key":"` + service.ConnectionLinkAttr + `","value":{"boolValue":true}}]`
	}
	s := spanOf(traceA, spanID(id), "", "Messages", start, time.Second, "")
	return s[:len(s)-1] + `,"links":[{"traceId":"` + traceA + `","spanId":"` + spanID(connection) + `"` + mark + `}],` +
		`"attributes":[{"key":"gen_ai.response.model","value":{"stringValue":"` + model + `"}},{"key":"gen_ai.usage.output_tokens","value":{"stringValue":"3"}}]}`
}

// servedName is the attribute of the Linker's statements of a connection that
// holds the name by which the caller holds the service.
const servedName = `{"key":"sealab.service","value":{"stringValue":"model"}}`

// The Linker's two statements of the connection span 1, which starts at noon:
// the record of its begin, and its span after 10 seconds. Each names server as
// the path to which the Linker handed the connection.
func connectionBegins(t *testing.T, h http.Handler, caller, server string) {
	t.Helper()
	connectionBeginsWith(t, h, caller, server, servedName)
}

// connectionBeginsWith is connectionBegins with the attributes of the names.
func connectionBeginsWith(t *testing.T, h http.Handler, caller, server, names string) {
	t.Helper()
	record := fmt.Sprintf(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"eventName":%q,"traceId":%q,"spanId":%q,"timeUnixNano":"%d","attributes":[{"key":%q,"value":{"stringValue":%q}},`+names+`]}]}]}]}`,
		otlp.ConnectionStartedEvent, traceA, spanID(1), noon.UnixNano(), otlp.ServerPathAttr, server)
	if code := exportWith(h, caller, "Logs", "application/json", record, "", service.SpeakerSystem); code != http.StatusOK {
		t.Fatalf("the record of the begin: %d", code)
	}
}

func connectionEnds(t *testing.T, h http.Handler, caller, server string) {
	t.Helper()
	connectionEndsAs(t, h, 1, caller, server)
}

// connectionEndsAs is connectionEnds for the connection span id.
func connectionEndsAs(t *testing.T, h http.Handler, id int, caller, server string) {
	t.Helper()
	span := fmt.Sprintf(`{"traceId":%q,"spanId":%q,"name":%q,"kind":1,"startTimeUnixNano":"%d","endTimeUnixNano":"%d","attributes":[{"key":%q,"value":{"stringValue":%q}},`+servedName+`]}`,
		traceA, spanID(id), otlp.ConnectionSpanName, noon.UnixNano(), noon.Add(10*time.Second).UnixNano(), otlp.ServerPathAttr, server)
	if w := exportAs(h, caller, tracesOf(span), service.SpeakerSystem); w.Code != http.StatusOK {
		t.Fatalf("the span of the connection: %d %s", w.Code, w.Body)
	}
}

// usageCalls returns "path model calls" for each row of Usage.
func usageCalls(t *testing.T, h http.Handler) []string {
	t.Helper()
	var out []string
	for _, r := range usage(t, h, "/", `{}`).Rows {
		out = append(out, fmt.Sprintf("%s %s %d", r.Path, r.Model, r.Calls))
	}
	return out
}

// A server's span can come before the Linker's record of its connection. It
// counts once when the record comes, by the same rule, and by either statement
// of the connection. A span that fails the rule never counts.
func TestAServersSpanThatComesBeforeItsConnectionCounts(t *testing.T) {
	for name, state := range map[string][]func(*testing.T, http.Handler, string, string){
		"the record of the begin, then the span": {connectionBegins, connectionEnds},
		"the span alone":                         {connectionEnds},
	} {
		t.Run(name, func(t *testing.T) {
			h, _, _ := newService(t, nil)
			sendSpans(t, h, "/svc/s1",
				linkedCall(2, 1, true, noon.Add(time.Second), "counts"),
				linkedCall(3, 1, true, noon.Add(-time.Second), "before-the-connection"),
				linkedCall(4, 7, true, noon.Add(time.Second), "of-no-connection"),
				linkedCall(5, 1, false, noon.Add(time.Second), "of-an-unmarked-link"))
			sendSpans(t, h, "/svc/other", linkedCall(6, 1, true, noon.Add(time.Second), "from-another-path"))
			if got := usageCalls(t, h); got != nil {
				t.Errorf("before the Linker's word, Usage gives %q, want nothing", got)
			}
			for _, f := range state {
				f(t, h, "/ab/t1", "/svc/s1")
				if got := usageCalls(t, h); !slices.Equal(got, []string{"/ab/t1 counts 1"}) {
					t.Errorf("Usage gives %q, want one call of /ab/t1 with the model counts", got)
				}
			}
		})
	}
}

// A program of the host's directory sends by the host's socket, in the path
// "/". The Linker's record of a connection to a service there names "/".
func TestAServiceAtTheHostsSocketIsNamedByTheRootPath(t *testing.T) {
	h, _, _ := newService(t, nil)
	sendSpans(t, h, "/",
		linkedCall(2, 1, true, noon.Add(time.Second), "before-the-record"),
		linkedCall(3, 1, true, noon.Add(-time.Second), "before-the-connection"))
	connectionBegins(t, h, "/ab/t1", "/")
	sendSpans(t, h, "/", linkedCall(4, 1, true, noon.Add(time.Second), "counts"))
	want := []string{"/ab/t1 before-the-record 1", "/ab/t1 counts 1"}
	if got := usageCalls(t, h); !slices.Equal(got, want) {
		t.Errorf("Usage gives %q, want %q", got, want)
	}
}

// A sender that tries again delivers a span more than once, and the row of a
// model call is one for each speaker, path that sent it, trace id and span id. The join
// of traces moves a span that comes before the record of its connection, and
// leaves the same span where it is after it, so the key is of the trace as
// sent.
func TestASpanThatComesAgainAfterItsConnectionIsOneCall(t *testing.T) {
	h, _, _ := newService(t, nil)
	task := "00-" + strings.Repeat("c", 32) + "-" + spanID(9) + "-01"
	export := tracesOf(linkedCall(2, 1, true, noon.Add(time.Second), "counts"))
	send := func() {
		t.Helper()
		if code := exportWith(h, "/svc/s1", "Traces", "application/json", export, task, ""); code != http.StatusOK {
			t.Fatalf("the server's export: %d", code)
		}
	}
	send()
	send()
	connectionBegins(t, h, "/ab/t1", "/svc/s1")
	send()
	send()
	if got := usageCalls(t, h); !slices.Equal(got, []string{"/ab/t1 counts 1"}) {
		t.Errorf("Usage gives %q, want one call of /ab/t1", got)
	}
}

// Each of the path that sent them, the trace id and the span id holds two
// spans apart. A sender chooses its ids, so two servers can
// state the same ones.
func TestSpansThatShareAPartOfTheKeyAreTwoCalls(t *testing.T) {
	h, _, _ := newService(t, nil)
	connectionEnds(t, h, "/ab/t1", "/svc/s1")
	connectionEndsAs(t, h, 8, "/cd/t2", "/svc/s2")
	call := linkedCall(2, 1, true, noon.Add(time.Second), "counts")
	// The same ids, in a trace of its own: a span's trace id comes first.
	otherTrace := strings.Replace(call, traceA, strings.Repeat("d", 32), 1)
	sendSpans(t, h, "/svc/s1", call, otherTrace, linkedCall(3, 1, true, noon.Add(time.Second), "counts"))
	if got := usageCalls(t, h); !slices.Equal(got, []string{"/ab/t1 counts 3"}) {
		t.Errorf("Usage gives %q, want three calls of /ab/t1", got)
	}
	// The same ids again, from another server, on its own connection.
	sendSpans(t, h, "/svc/s2", linkedCall(2, 8, true, noon.Add(time.Second), "counts"))
	if got := usageCalls(t, h); !slices.Equal(got, []string{"/ab/t1 counts 3", "/cd/t2 counts 1"}) {
		t.Errorf("Usage gives %q, want the call of the second server too", got)
	}
}

// The speaker is a part of the key of a counted call. A task knows the ids of
// a span of the Linker's at its own path, and a span that it sends with them
// takes nothing from the Linker's call, whether it counts for another path or
// for nobody.
func TestATasksSpanWithTheIdsOfTheLinkersSpanLeavesTheLinkersCall(t *testing.T) {
	// The Linker's span of a relayed call that the path /svc/s1 made.
	own := linkedCall(2, 7, false, noon.Add(time.Second), "of-the-linker")
	linker := func(t *testing.T, h http.Handler) {
		t.Helper()
		if w := exportAs(h, "/svc/s1", tracesOf(own), service.SpeakerSystem); w.Code != http.StatusOK {
			t.Fatalf("the Linker's span: %d %s", w.Code, w.Body)
		}
	}
	task := func(marked bool) func(*testing.T, http.Handler) {
		return func(t *testing.T, h http.Handler) {
			t.Helper()
			sendSpans(t, h, "/svc/s1", linkedCall(2, 1, marked, noon.Add(time.Second), "of-the-task"))
		}
	}
	for name, c := range map[string]struct {
		marked bool
		want   []string
	}{
		"a span that counts for nobody":     {false, []string{"/svc/s1 of-the-linker 1"}},
		"a span that counts for its caller": {true, []string{"/ab/t1 of-the-task 1", "/svc/s1 of-the-linker 1"}},
	} {
		for order, sends := range map[string][]func(*testing.T, http.Handler){
			"the task first":   {task(c.marked), linker},
			"the Linker first": {linker, task(c.marked)},
		} {
			t.Run(name+", "+order, func(t *testing.T) {
				h, _, _ := newService(t, nil)
				connectionEnds(t, h, "/ab/t1", "/svc/s1")
				for _, send := range sends {
					send(t, h)
				}
				if got := usageCalls(t, h); !slices.Equal(got, c.want) {
					t.Errorf("Usage gives %q, want %q", got, c.want)
				}
			})
		}
	}
}
