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

// withLinks returns span with the member links, each link to trace and id
// with an attribute that the store must not keep.
func withLinks(span string, links ...[2]string) string {
	var ls []string
	for _, l := range links {
		ls = append(ls, fmt.Sprintf(`{"traceId":%q,"spanId":%q,"attributes":[{"key":"user.prompt","value":{"stringValue":"a secret"}}]}`, l[0], l[1]))
	}
	return strings.TrimSuffix(span, "}") + `,"links":[` + strings.Join(ls, ",") + `]}`
}

// Trace gives the links of a span: the trace and the span of each, and
// nothing else of a link. A link's ids are read as a span's are: in either
// case, and given in lower case. A link whose ids are not of the right length
// or are all zero is not kept, and a span keeps at most maxSpanLinks.
func TestTraceGivesTheLinksOfASpan(t *testing.T) {
	h, _, _ := newService(t, nil)
	traceB := strings.Repeat("b", 32)
	var many [][2]string
	for i := range maxSpanLinks + 3 {
		many = append(many, [2]string{traceB, spanID(100 + i)})
	}
	sendSpans(t, h, "/ab/t1",
		withLinks(spanOf(traceA, spanID(1), "", "a unit", noon, time.Second, ""), [2]string{traceB, spanID(7)}),
		withLinks(spanOf(traceA, spanID(2), "", "bad links", noon.Add(time.Second), time.Second, ""),
			[2]string{"x" + traceB[1:], spanID(7)},
			[2]string{traceB, "0000000000000000"},
			[2]string{traceB[:31], spanID(7)},
			[2]string{strings.ToUpper(traceB), spanID(8)}),
		withLinks(spanOf(traceA, spanID(3), "", "many links", noon.Add(2*time.Second), time.Second, ""), many...),
		spanOf(traceA, spanID(4), "", "no links", noon.Add(3*time.Second), time.Second, ""),
	)
	w := servicetest.Serve(h, "/", "POST", "/"+readName+"/Trace", `{"trace_id":"`+traceA+`"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("Trace: %d %s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), "a secret") {
		t.Errorf("Trace gives an attribute: %s", w.Body)
	}
	var out struct {
		Spans []struct {
			Name  string            `json:"name"`
			Links []json.RawMessage `json:"links"`
		} `json:"spans"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Spans) != 4 {
		t.Fatalf("Trace gives %d spans, want 4: %s", len(out.Spans), w.Body)
	}
	link := func(trace, span string) string { return fmt.Sprintf(`{"trace_id":%q,"span_id":%q}`, trace, span) }
	joined := func(ls []json.RawMessage) string {
		var s []string
		for _, l := range ls {
			s = append(s, string(l))
		}
		return strings.Join(s, ",")
	}
	if got, want := joined(out.Spans[0].Links), link(traceB, spanID(7)); got != want {
		t.Errorf("the span with one link gives %s, want %s", got, want)
	}
	if got, want := joined(out.Spans[1].Links), link(traceB, spanID(8)); got != want {
		t.Errorf("the span with three bad links and one in upper case gives %s, want %s", got, want)
	}
	if got := len(out.Spans[2].Links); got != maxSpanLinks {
		t.Errorf("the span with %d links gives %d, want %d", len(many), got, maxSpanLinks)
	} else if first, last := string(out.Spans[2].Links[0]), string(out.Spans[2].Links[maxSpanLinks-1]); first != link(traceB, spanID(100)) || last != link(traceB, spanID(100+maxSpanLinks-1)) {
		t.Errorf("the span keeps %s to %s, want the first %d links in their order", first, last, maxSpanLinks)
	}
	if out.Spans[3].Links != nil {
		t.Errorf("the span with no links gives %s, want no member links", joined(out.Spans[3].Links))
	}
	if strings.Count(w.Body.String(), `"links"`) != 3 {
		t.Errorf("the answer has %d members links, want 3: a span with no links has none", strings.Count(w.Body.String(), `"links"`))
	}
}

// A link that is not kept does not count toward maxSpanLinks, and the first
// export of a span keeps its links: a second export of the span with other
// links changes none.
func TestBadLinksDoNotCountAndTheFirstExportKeepsTheLinks(t *testing.T) {
	h, _, _ := newService(t, nil)
	traceB := strings.Repeat("b", 32)
	links := [][2]string{{traceB, "0000000000000000"}, {"x" + traceB[1:], spanID(1)}, {traceB, spanID(1)[:15]}}
	for i := range maxSpanLinks {
		links = append(links, [2]string{traceB, spanID(200 + i)})
	}
	sendSpans(t, h, "/ab/t1", withLinks(spanOf(traceA, spanID(1), "", "bad first", noon, time.Second, ""), links...))
	sendSpans(t, h, "/ab/t1", withLinks(spanOf(traceA, spanID(2), "", "twice", noon.Add(time.Second), time.Second, ""), [2]string{traceB, spanID(7)}))
	sendSpans(t, h, "/ab/t1", withLinks(spanOf(traceA, spanID(2), "", "twice", noon.Add(time.Second), time.Second, ""), [2]string{traceB, spanID(8)}))
	out := traceOf(t, h, "/", `{"trace_id":"`+traceA+`"}`)
	if len(out.Spans) != 2 {
		t.Fatalf("Trace gives %d spans, want 2: %v", len(out.Spans), out.Spans)
	}
	if got := out.Spans[0].Links; len(got) != maxSpanLinks || got[0].SpanID != spanID(200) || got[maxSpanLinks-1].SpanID != spanID(200+maxSpanLinks-1) {
		t.Errorf("a span with 3 bad links and %d good ones keeps %v, want the %d good ones", maxSpanLinks, got, maxSpanLinks)
	}
	if got := out.Spans[1].Links; len(got) != 1 || got[0].SpanID != spanID(7) {
		t.Errorf("a span sent twice with other links keeps %v, want the link of the first export", got)
	}
}
