package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestATraceParentIsReadOnlyInItsOneForm(t *testing.T) {
	const trace, span = "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7"
	got, ok := ParseTraceParent([]string{"00-" + trace + "-" + span + "-01"})
	if !ok || got.TraceID != trace || got.SpanID != span || got.Flags != "01" {
		t.Fatalf("the value reads as %+v, %v", got, ok)
	}
	if s := got.String(); s != "00-"+trace+"-"+span+"-01" {
		t.Fatalf("the value writes as %q", s)
	}
	for name, values := range map[string][]string{
		"no value":               nil,
		"two values":             {"00-" + trace + "-" + span + "-01", "00-" + trace + "-" + span + "-01"},
		"an empty value":         {""},
		"another version":        {"01-" + trace + "-" + span + "-01"},
		"the version ff":         {"ff-" + trace + "-" + span + "-01"},
		"a trace id of zeros":    {"00-00000000000000000000000000000000-" + span + "-01"},
		"a span id of zeros":     {"00-" + trace + "-0000000000000000-01"},
		"upper-case hex":         {"00-4BF92F3577B34DA6A3CE929D0E0E4736-" + span + "-01"},
		"a short trace id":       {"00-" + trace[1:] + "-" + span + "-01"},
		"a long span id":         {"00-" + trace + "-" + span + "0-01"},
		"flags of one digit":     {"00-" + trace + "-" + span + "-1"},
		"flags that are no hex":  {"00-" + trace + "-" + span + "-zz"},
		"a part more":            {"00-" + trace + "-" + span + "-01-00"},
		"white space at the end": {"00-" + trace + "-" + span + "-01 "},
		"a line break inside":    {"00-" + trace + "-" + span + "-01\r\nX: y"},
	} {
		if got, ok := ParseTraceParent(values); ok {
			t.Errorf("%s reads as %+v", name, got)
		}
	}
}

func TestNewIdsOfATraceHaveTheirFormAndDiffer(t *testing.T) {
	traceForm := regexp.MustCompile(`^[0-9a-f]{32}$`)
	spanForm := regexp.MustCompile(`^[0-9a-f]{16}$`)
	seen := map[string]bool{}
	for range 64 {
		tr, sp := NewTraceID(), NewSpanID()
		if !traceForm.MatchString(tr) || !spanForm.MatchString(sp) {
			t.Fatalf("the ids are %q and %q", tr, sp)
		}
		if _, ok := ParseTraceParent([]string{TraceParent{TraceID: tr, SpanID: sp, Flags: "01"}.String()}); !ok {
			t.Fatalf("the new ids %q and %q do not read back", tr, sp)
		}
		if seen[tr] || seen[sp] {
			t.Fatalf("an id came twice: %q, %q", tr, sp)
		}
		seen[tr], seen[sp] = true, true
	}
}

func TestTheNextHopKeepsTheCallersTraceAndStartsOneWithoutIt(t *testing.T) {
	const trace, span = "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7"
	next, parent := NextHop([]string{"00-" + trace + "-" + span + "-00"})
	if next.TraceID != trace || parent != span || next.Flags != "00" {
		t.Fatalf("the next hop is %+v below %q, want the caller's trace, span and flags", next, parent)
	}
	if next.SpanID == span {
		t.Fatal("the next hop has the caller's span as its own")
	}
	if _, ok := ParseTraceParent([]string{next.String()}); !ok {
		t.Fatalf("the next hop %q does not read back", next)
	}
	for _, values := range [][]string{nil, {"junk"}, {"00-" + trace + "-" + span + "-01", "00-" + trace + "-" + span + "-01"}} {
		next, parent := NextHop(values)
		if parent != "" || next.TraceID == trace || next.Flags != "01" {
			t.Fatalf("without a context, %q gives %+v below %q", values, next, parent)
		}
		if _, ok := ParseTraceParent([]string{next.String()}); !ok {
			t.Fatalf("the next hop %q does not read back", next)
		}
	}
}

// An endpoint that Typed makes reads the trace context of its call, and reads
// none from a header that is not one valid value.
func TestAnEndpointReadsTheTraceContextOfItsCall(t *testing.T) {
	const trace, span = "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7"
	valid := "00-" + trace + "-" + span + "-01"
	h := Handler(Service{
		Name:        "test.Trace",
		Description: "Says the trace.",
		Endpoints: []Endpoint{{
			Name:        "Say",
			Description: "Returns the trace id and the parent span id of the call.",
			Call: Typed(func(ctx context.Context, _ struct{}) (echoOut, error) {
				tp, ok := TraceOf(ctx)
				if !ok {
					return echoOut{Word: "none"}, nil
				}
				return echoOut{Word: tp.TraceID + " " + tp.SpanID}, nil
			}),
		}},
	})
	for name, c := range map[string]struct {
		values []string
		want   string
	}{
		"a valid value": {[]string{valid}, trace + " " + span},
		"no header":     {nil, "none"},
		"two values":    {[]string{valid, valid}, "none"},
		"a bad value":   {[]string{"00-" + trace + "-" + span}, "none"},
	} {
		r := requestWith("POST", "/test.Trace/Say", "/")
		for _, v := range c.values {
			r.Header.Add(TraceHeader, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"word":"`+c.want+`"}` {
			t.Errorf("%s: answer %d %s, want %s", name, w.Code, w.Body.String(), c.want)
		}
	}
}
