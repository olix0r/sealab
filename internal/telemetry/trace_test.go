//go:build cgo

package telemetry

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

// Two trace ids and some span ids of the tests.
const (
	traceA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa1"
	traceB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb2"
)

func spanID(n int) string { return fmt.Sprintf("%016x", n) }

// spanOf returns a span as OTLP in JSON. An empty parent is a span with none.
// status is the member status, such as {"code":2}, or empty for none.
func spanOf(trace, id, parent, name string, start time.Time, d time.Duration, status string) string {
	s := fmt.Sprintf(`{"traceId":%q,"spanId":%q,"name":%q,"kind":1,"startTimeUnixNano":"%d","endTimeUnixNano":"%d","attributes":[{"key":"user.prompt","value":{"stringValue":"a secret"}}]`,
		trace, id, name, start.UnixNano(), start.Add(d).UnixNano())
	if parent != "" {
		s += fmt.Sprintf(`,"parentSpanId":%q`, parent)
	}
	if status != "" {
		s += `,"status":` + status
	}
	return s + "}"
}

func tracesOf(spans ...string) string {
	return `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"claude-code"}}]},` +
		`"scopeSpans":[{"scope":{"name":"com.anthropic.claude_code.tracing"},"spans":[` + strings.Join(spans, ",") + `]}]}]}`
}

// sendSpans sends one export of traces with the spans from scope.
func sendSpans(t *testing.T, h http.Handler, scope string, spans ...string) {
	t.Helper()
	if w := export(h, scope, "Traces", "application/json", tracesOf(spans...)); w.Code != http.StatusOK {
		t.Fatalf("the export from %s: the answer is %d %s", scope, w.Code, w.Body)
	}
}

// traceOf calls Trace as scope and returns the answer.
func traceOf(t *testing.T, h http.Handler, scope, body string) TraceOutput {
	t.Helper()
	w := servicetest.Serve(h, scope, "POST", "/"+readName+"/Trace", body)
	if w.Code != http.StatusOK {
		t.Fatalf("Trace %s as %s: the answer is %d %s", body, scope, w.Code, w.Body)
	}
	var out TraceOutput
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("the answer of Trace is %s: %v", w.Body, err)
	}
	return out
}

// spansOf returns the spans as one text, a span to a line: the path, the
// name, the span's id and its parent's.
func spansOf(out TraceOutput) string {
	var b strings.Builder
	for _, s := range out.Spans {
		fmt.Fprintf(&b, "%s %s %s %s\n", s.Path, s.Name, strings.TrimLeft(s.SpanID, "0"), strings.TrimLeft(s.ParentSpanID, "0"))
	}
	return b.String()
}

// Trace gives the spans of one trace, from each path that sent one, in the
// order of their starts: each with its path, its name, its ids, its start and
// its duration, and whether it failed. It gives nothing else of a span.
func TestTraceGivesTheSpansOfOneTrace(t *testing.T) {
	h, _, _ := newService(t, nil)
	sendSpans(t, h, "/ab/t1",
		spanOf(traceA, spanID(2), spanID(1), "llm_request", noon.Add(2*time.Second), 1500*time.Millisecond, `{"code":0}`),
		spanOf(traceA, spanID(1), "", "interaction", noon, 5*time.Second, ""),
		spanOf(traceB, spanID(7), "", "other", noon, time.Second, ""))
	sendSpans(t, h, "/ab/cd/t2",
		spanOf(traceA, spanID(3), spanID(1), "tool", noon.Add(time.Second), time.Second, `{"code":2}`),
		spanOf(traceA, spanID(4), spanID(1), "tool", noon.Add(4*time.Second), time.Second, `{"code":"STATUS_CODE_ERROR"}`))
	out := traceOf(t, h, "/", `{"trace_id":"`+traceA+`"}`)
	want := "/ab/t1 interaction 1 \n/ab/cd/t2 tool 3 1\n/ab/t1 llm_request 2 1\n/ab/cd/t2 tool 4 1\n"
	if got := spansOf(out); got != want {
		t.Fatalf("the spans are\n%swant\n%s", got, want)
	}
	if out.Cursor != "" {
		t.Errorf("the answer has the cursor %q, and the trace has no more spans", out.Cursor)
	}
	llm := out.Spans[2]
	if llm.Start != "2026-12-14T12:00:02Z" || llm.DurationNS != 1_500_000_000 || llm.Error {
		t.Errorf("the span of the model call is %+v, want the start 12:00:02, 1.5 seconds and no error", llm)
	}
	if !out.Spans[1].Error || !out.Spans[3].Error || out.Spans[0].Error {
		t.Errorf("the errors are %v %v %v, want that the two tools failed and the interaction did not", out.Spans[0].Error, out.Spans[1].Error, out.Spans[3].Error)
	}
	// The answer holds no attribute of a span: with content on, one is a prompt.
	w := servicetest.Serve(h, "/", "POST", "/"+readName+"/Trace", `{"trace_id":"`+traceA+`"}`)
	if strings.Contains(w.Body.String(), "secret") || strings.Contains(w.Body.String(), "attributes") {
		t.Errorf("the answer holds an attribute of a span: %s", w.Body)
	}
	// An id is the same in any case of its letters.
	if got := spansOf(traceOf(t, h, "/", `{"trace_id":"`+strings.ToUpper(traceA)+`"}`)); got != want {
		t.Errorf("with the id in upper case the spans are\n%s", got)
	}
}

// A caller reads the spans of its own path and below, with each path below
// its own. A trace of which it can read no span is an empty answer, the same
// as a trace that is not there.
func TestACallerReadsTheSpansOfItsOwnPathAndBelowAlone(t *testing.T) {
	h, _, _ := newService(t, nil)
	sendSpans(t, h, "/ab/t1", spanOf(traceA, spanID(1), "", "mine", noon, time.Second, ""))
	sendSpans(t, h, "/ab/cd/t2", spanOf(traceA, spanID(2), spanID(1), "below", noon.Add(time.Second), time.Second, ""))
	sendSpans(t, h, "/abc/t9", spanOf(traceA, spanID(3), spanID(1), "beside", noon.Add(2*time.Second), time.Second, ""))
	sendSpans(t, h, "/zz/t8", spanOf(traceB, spanID(4), "", "far", noon, time.Second, ""))
	for _, c := range []struct{ scope, body, want string }{
		{"/ab", `{"trace_id":"` + traceA + `"}`, "/t1 mine 1 \n/cd/t2 below 2 1\n"},
		{"/ab", `{"trace_id":"` + traceA + `","path":"/cd"}`, "/cd/t2 below 2 1\n"},
		{"/ab/t1", `{"trace_id":"` + traceA + `"}`, "/ mine 1 \n"},
		{"/abc", `{"trace_id":"` + traceA + `"}`, "/t9 beside 3 1\n"},
		{"/ab", `{"trace_id":"` + traceB + `"}`, ""},
		{"/ab", `{"trace_id":"cccccccccccccccccccccccccccccccc"}`, ""},
	} {
		out := traceOf(t, h, c.scope, c.body)
		if got := spansOf(out); got != c.want {
			t.Errorf("Trace %s as %s gives\n%swant\n%s", c.body, c.scope, got, c.want)
		}
		if out.Spans == nil {
			t.Errorf("Trace %s as %s gives no list of spans, want a list, also an empty one", c.body, c.scope)
		}
	}
}

// A span stays when the service no longer keeps its export.
func TestASpanStaysWhenItsExportIsGone(t *testing.T) {
	h, dir, _ := newService(t, func(c *Config) { c.MaxBytes = 2000 })
	for i := range 20 {
		sendSpans(t, h, "/ab/t1", spanOf(traceA, spanID(i+1), "", "step", noon.Add(time.Duration(i)*time.Second), time.Second, ""))
	}
	if got := len(keptRaw(t, dir, "traces")); got == 0 || got >= 20 {
		t.Fatalf("%d exports are kept, want some and fewer than 20", got)
	}
	if got := len(traceOf(t, h, "/", `{"trace_id":"`+traceA+`"}`).Spans); got != 20 {
		t.Fatalf("the trace has %d spans, want 20", got)
	}
}

// A span has an identity: its trace, its id and the path that sent it. An
// export that a client sends twice gives each of its spans once.
func TestASpanThatIsSentTwiceIsOneSpan(t *testing.T) {
	h, _, _ := newService(t, nil)
	for range 2 {
		sendSpans(t, h, "/ab/t1", spanOf(traceA, spanID(1), "", "once", noon, time.Second, ""))
	}
	// Another path that states the same ids has a span of its own.
	sendSpans(t, h, "/ab/t2", spanOf(traceA, spanID(1), "", "another", noon.Add(time.Second), time.Second, ""))
	if got, want := spansOf(traceOf(t, h, "/", `{"trace_id":"`+traceA+`"}`)), "/ab/t1 once 1 \n/ab/t2 another 1 \n"; got != want {
		t.Fatalf("the spans are\n%swant\n%s", got, want)
	}
}

// A long trace comes in parts: an answer with more to give has a cursor, and
// the call with that cursor gives the next part. Each span comes once.
func TestTraceGivesALongTraceInParts(t *testing.T) {
	old := traceAtOnce
	traceAtOnce = 2
	t.Cleanup(func() { traceAtOnce = old })
	h, _, _ := newService(t, nil)
	// Three of the five spans start at one instant.
	starts := []time.Duration{0, time.Second, time.Second, time.Second, 2 * time.Second}
	for i, d := range starts {
		sendSpans(t, h, "/ab/t1", spanOf(traceA, spanID(i+1), "", fmt.Sprintf("s%d", i+1), noon.Add(d), time.Second, ""))
	}
	var names []string
	cursor, calls := "", 0
	for {
		body := `{"trace_id":"` + traceA + `"`
		if cursor != "" {
			body += `,"cursor":"` + cursor + `"`
		}
		out := traceOf(t, h, "/", body+"}")
		calls++
		if len(out.Spans) > 2 {
			t.Fatalf("an answer has %d spans, above the 2 of one part", len(out.Spans))
		}
		for _, s := range out.Spans {
			names = append(names, s.Name)
		}
		if cursor = out.Cursor; cursor == "" {
			break
		}
		if calls > 5 {
			t.Fatalf("the trace does not end: %v", names)
		}
	}
	if got := strings.Join(names, " "); got != "s1 s2 s3 s4 s5" || calls != 3 {
		t.Fatalf("the parts give %q in %d calls, want s1 s2 s3 s4 s5 in 3", got, calls)
	}
}

// Trace refuses what is no id of a trace and what is no cursor of its own.
func TestTraceRefusesWhatIsNoTraceID(t *testing.T) {
	h, _, _ := newService(t, nil)
	for _, body := range []string{
		`{}`,
		`{"trace_id":""}`,
		`{"trace_id":"abc"}`,
		`{"trace_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`,
		`{"trace_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`,
		`{"trace_id":"gggggggggggggggggggggggggggggggg"}`,
		`{"trace_id":"00000000000000000000000000000000"}`,
		`{"trace_id":"` + traceA + `","cursor":"x"}`,
		`{"trace_id":"` + traceA + `","cursor":"12"}`,
		`{"trace_id":"` + traceA + `","cursor":"1.-2"}`,
		`{"trace_id":"` + traceA + `","path":"../x"}`,
	} {
		w := servicetest.Serve(h, "/", "POST", "/"+readName+"/Trace", body)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"invalid_argument"`) {
			t.Errorf("Trace %s: the answer is %d %s, want invalid_argument", body, w.Code, w.Body)
		}
	}
}

// A span whose ids are not those of OTLP as JSON, 32 and 16 hexadecimal
// digits and not all zero, is no span of a trace. The service keeps its
// export, and the other spans of the export.
func TestASpanWithNoIDOfATraceIsInNoTrace(t *testing.T) {
	h, dir, _ := newService(t, nil)
	sendSpans(t, h, "/ab/t1",
		spanOf(traceA, spanID(1), "", "good", noon, time.Second, ""),
		spanOf(traceA, "", "", "no span id", noon, time.Second, ""),
		spanOf(traceA, "0000000000000000", "", "a zero span id", noon, time.Second, ""),
		spanOf(traceA, "qqqqqqqqqqqqqqqq", "", "no hex", noon, time.Second, ""),
		spanOf("qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq", spanID(5), "", "base64", noon, time.Second, ""),
		spanOf(strings.ToUpper(traceA), strings.ToUpper(spanID(0xab)), "", "upper", noon.Add(time.Second), time.Second, ""),
		`{"traceId":"`+traceA+`","spanId":"`+spanID(9)+`","name":"no times"}`,
		`{"traceId":"`+traceA+`","spanId":"`+spanID(10)+`","name":"`+strings.Repeat("n", 600)+`","startTimeUnixNano":"`+fmt.Sprint(noon.Add(3*time.Second).UnixNano())+`","endTimeUnixNano":"1"}`)
	if got := len(keptRaw(t, dir, "traces")); got != 1 {
		t.Fatalf("%d exports are kept, want the one", got)
	}
	out := traceOf(t, h, "/", `{"trace_id":"`+traceA+`"}`)
	if len(out.Spans) != 4 {
		t.Fatalf("the spans are\n%swant 4: the span with no times, good, upper and the long name", spansOf(out))
	}
	// A span that states no start has the time at which the service took it,
	// and no duration.
	if s := out.Spans[0]; s.Name != "good" && s.Name != "no times" {
		t.Errorf("the first span is %+v", s)
	}
	for _, s := range out.Spans {
		switch {
		case s.Name == "upper" && s.SpanID != spanID(0xab):
			t.Errorf("the span in upper case has the id %q, want it in lower case", s.SpanID)
		case s.Name == "no times" && s.DurationNS != 0:
			t.Errorf("the span with no times has the duration %d", s.DurationNS)
		case len(s.Name) > 256:
			t.Errorf("a name has %d bytes, above 256", len(s.Name))
		case s.DurationNS < 0:
			t.Errorf("the span %s has a duration below 0", s.Name)
		}
	}
}

// A span that states no start has the instant at which the service took its
// export, and one whose parent's id is no id of a span has no parent.
func TestASpanWithNoStartAndNoParentOfATraceHasNeither(t *testing.T) {
	h, _, _ := newService(t, nil)
	began := time.Now()
	sendSpans(t, h, "/ab/t1",
		`{"traceId":"`+traceA+`","spanId":"`+spanID(1)+`","name":"no times","parentSpanId":"qqqq"}`,
		`{"traceId":"`+traceA+`","spanId":"`+spanID(2)+`","name":"a zero parent","parentSpanId":"0000000000000000"}`,
		`{"traceId":"`+traceA+`","spanId":"`+spanID(3)+`","name":"a parent","parentSpanId":"`+strings.ToUpper(spanID(0xab))+`"}`)
	ended := time.Now()
	out := traceOf(t, h, "/", `{"trace_id":"`+traceA+`"}`)
	if len(out.Spans) != 3 {
		t.Fatalf("the spans are\n%swant 3", spansOf(out))
	}
	for _, s := range out.Spans {
		start, err := time.Parse(time.RFC3339Nano, s.Start)
		if err != nil || start.Before(began.Add(-time.Second)) || start.After(ended.Add(time.Second)) {
			t.Errorf("the span %q has the start %q, want the instant of its export, between %v and %v", s.Name, s.Start, began, ended)
		}
		want := ""
		if s.Name == "a parent" {
			want = spanID(0xab)
		}
		if s.ParentSpanID != want {
			t.Errorf("the span %q has the parent %q, want %q", s.Name, s.ParentSpanID, want)
		}
	}
}

// A text that is cut keeps whole characters, and has at most its bound.
func TestACutKeepsWholeCharacters(t *testing.T) {
	for _, c := range []struct {
		text string
		most int
		want string
	}{
		{"abc", 3, "abc"},
		{"abcd", 3, "abc"},
		{"aé", 2, "a"},
		{"aé", 3, "aé"},
		{"日本語", 4, "日"},
		{"日本語", 2, ""},
	} {
		if got := cut(c.text, c.most); got != c.want {
			t.Errorf("cut(%q, %d) = %q, want %q", c.text, c.most, got, c.want)
		}
	}
	h, _, _ := newService(t, nil)
	sendSpans(t, h, "/ab/t1", spanOf(traceA, spanID(1), "", strings.Repeat("é", 200), noon, time.Second, ""))
	if out := traceOf(t, h, "/", `{"trace_id":"`+traceA+`"}`); len(out.Spans) != 1 || out.Spans[0].Name != strings.Repeat("é", 128) {
		t.Fatalf("the name of the span is %q, want 128 whole characters in 256 bytes", out.Spans[0].Name)
	}
}

// planOf returns the plan of a query on a store that holds rows, after
// ANALYZE: the planner then has the counts that a store in use gives it.
func planOf(t *testing.T, f *fixture, query string, args ...any) string {
	t.Helper()
	for i := range 40 {
		var spans []string
		for j := range 50 {
			spans = append(spans, spanOf(traceA, spanID(1+i*50+j), "", "s", noon.Add(time.Duration(j)*time.Millisecond), time.Second, ""))
		}
		path := fmt.Sprintf("/ab/t%d", i%8)
		sendSpans(t, f.h, path, spans...)
		send(t, f.h, path, call{fmt.Sprintf("m%d", i), noon, 1, 1, 1, 1})
	}
	if _, err := f.s.store.w.Exec("ANALYZE"); err != nil {
		t.Fatal(err)
	}
	rows, err := f.s.store.r.Query("EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	return strings.Join(plan, "; ")
}

// One part of a trace reads the spans of that part, in their order, from an
// index: a read and a sort of the whole trace for each part would make the
// cost of a long trace grow with the square of its spans. The plan is that
// of a store with 2000 spans in one trace, of 8 paths.
func TestAPartOfATraceIsReadFromAnIndexInItsOrder(t *testing.T) {
	f := newFixture(t, nil)
	plan := planOf(t, f, traceQuery, traceA, "/ab/t3/", "/ab/t30", 0, 0, 10)
	if !strings.Contains(plan, "span_order") || strings.Contains(plan, "TEMP B-TREE") {
		t.Fatalf("the plan of a part of a trace is %q, want the index span_order and no sort", plan)
	}
}

// Usage reads its sums from an index that holds every column that it reads,
// the sequence number of the cursor too, and reads no row of the table.
func TestUsageReadsItsSumsFromAnIndexAlone(t *testing.T) {
	f := newFixture(t, nil)
	plan := planOf(t, f, usageQuery, "/ab/", "/ab0", 0, noon.Add(time.Hour).UnixNano(), 1000, "", "", 10)
	if !strings.Contains(plan, "COVERING INDEX model_call_sum") || strings.Contains(plan, "TEMP B-TREE") {
		t.Fatalf("the plan of Usage is %q, want the covering index model_call_sum and no sort", plan)
	}
}
