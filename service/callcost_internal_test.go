package service

import (
	"testing"
	"time"
)

// BenchmarkCallSpanBuild is the building of the export of one span, which the
// sender of a server does after the answer of the call leaves:
// docs/notes/call-cost.md.
func BenchmarkCallSpanBuild(b *testing.B) {
	trace := TraceParent{TraceID: NewTraceID(), SpanID: NewSpanID()}
	began := time.Now()
	sp := callSpan{spannedCall: spannedCall{service: "bench", connection: trace}, endpoint: "Echo", trace: trace,
		began: began, ended: began, answered: answered{status: 200, up: 2, down: 2}}
	for b.Loop() {
		exportOf([]callSpan{sp})
	}
}
