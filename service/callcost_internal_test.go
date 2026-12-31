package service

import (
	"testing"
	"time"
)

// BenchmarkCallSpanBuild is the building of the export of one span, which a
// server does before the answer of the call leaves: docs/notes/call-cost.md.
func BenchmarkCallSpanBuild(b *testing.B) {
	trace := TraceParent{TraceID: NewTraceID(), SpanID: NewSpanID()}
	c := spannedCall{service: "bench", connection: trace}
	began := time.Now()
	for b.Loop() {
		callSpan(c, "Echo", trace, began, false, &Facts{}, answered{status: 200, up: 2, down: 2})
	}
}
