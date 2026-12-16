package top

import (
	"fmt"
	"strings"
	"testing"
)

func stringAttr(k, v string) map[string]any {
	return map[string]any{"key": k, "value": map[string]any{"stringValue": v}}
}

// A value of a span's detail is cut at maxText bytes with a mark, and each
// line of a value after its first starts with "| " below the value.
func TestTheDetailOfASpanCutsAValueAndMarksItsLaterLines(t *testing.T) {
	got := detailOfSpan("/p", map[string]any{
		"name":       "n",
		"attributes": []any{stringAttr("big", strings.Repeat("x", 3*maxText)), stringAttr("multi", "one\ntwo\x07")},
	})
	if want := fmt.Sprintf("(cut: %d bytes)", 3*maxText); !strings.Contains(got, want) {
		t.Errorf("no %q in\n%.300s", want, got)
	}
	if !strings.Contains(got, "multi = one\n") || !strings.Contains(got, "| two?\n") {
		t.Errorf("a later line of a value has no \"| \", or keeps a control character:\n%s", got)
	}
}

// A list of a span's detail keeps maxItems items and says how many it drops.
func TestTheDetailOfASpanKeepsMaxItemsOfAList(t *testing.T) {
	var attrs, events, links []any
	for i := range maxItems + 5 {
		attrs = append(attrs, stringAttr(fmt.Sprintf("k%03d", i), "v"))
		events = append(events, map[string]any{"name": "e"})
		links = append(links, map[string]any{"traceId": "t", "spanId": "s"})
	}
	got := detailOfSpan("/p", map[string]any{"name": "n", "attributes": attrs, "events": events, "links": links})
	for _, want := range []string{"… and 5 more attributes", "… and 5 more events", "… and 5 more links"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in the detail", want)
		}
	}
}

// The whole detail of a span stops at maxDetail bytes with a mark.
func TestTheDetailOfASpanStopsAtMaxDetail(t *testing.T) {
	var attrs []any
	for i := range maxItems {
		attrs = append(attrs, stringAttr(fmt.Sprintf("k%03d", i), strings.Repeat("y", maxText)))
	}
	got := detailOfSpan("/p", map[string]any{"name": "n", "attributes": attrs})
	if len(got) > maxDetail+100 || !strings.HasSuffix(got, "the detail is cut at 32 KiB\n") {
		t.Errorf("the detail has %d bytes and ends %q", len(got), got[max(0, len(got)-60):])
	}
}
