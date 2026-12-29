package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
)

// TraceHeader carries the trace context of a call, in the form of W3C Trace
// Context, version 00: 00-TRACE-PARENT-FLAGS. A server of connect/v1 gives
// Handler exactly one valid value on each call: the client's own, or else the
// trace of CONNECT, with the Linker's span of the connection as the parent. A
// service writes the trace id on its
// line of the call, so that one id joins the lines of every part.
//
// A trace id is no authority and no statement of a caller. A client chooses
// it, so no rule may read it: who called is Scope alone.
const TraceHeader = "Traceparent"

// TraceStateHeader carries what a tracing system adds to a trace context. It
// has a meaning only beside a TraceHeader that names the same trace.
const TraceStateHeader = "Tracestate"

// BaggageHeader carries names and values that a tracing system passes along
// a trace, in the form of W3C Baggage. sealab sets none and reads none. A
// service that calls a party outside the host removes it with the trace
// context: its content is whatever a program of a task chose to pass along.
const BaggageHeader = "Baggage"

// TraceEnv is the variable that carries a trace context to a program, in the
// form of TraceHeader's value. The Linker sets it for a task: the trace of
// the call that started the task, and the Linker's span of the task's life
// as the parent. A program that sends telemetry reads it as the parent of
// its own trace, by the convention of OpenTelemetry.
const TraceEnv = "TRACEPARENT"

// sampled is the flags of a trace context that the Linker starts.
const sampled = "01"

// TraceByAttr is the attribute of the Linker's span of a call that says who
// chose the trace that the span is in. Its value is one of three.
//
// The word is of the trace, and it goes down with the trace. The Linker
// chose a trace that it started, for a call with no valid trace context
// from a caller with no trace: the root, or a task whose record holds none.
// A client chose a trace with a call's valid TraceHeader that names another
// trace than that of the caller's task, and a maker with a valid value of
// TraceEnv in a task's own env or in its realm's environment. A task has
// the word of the call that started it, and a call in the trace of its task
// has the task's word. So TraceByLinker stands only where no client and no
// maker above chose the trace. A trace that a client or a maker chose is a
// claim, and can be the trace of another path.
//
// The word says nothing of the parent of a span: the parent of a call that
// brings a valid TraceHeader is the client's claim, whatever the word. So
// tasks that share a trace of the Linker's can each put a span with
// TraceByLinker below a span of another path in that trace, and the span
// does not say that its call brought a header.
const (
	TraceByAttr   = "sealab.trace_by"
	TraceByLinker = "linker"
	TraceByClient = "client"
	TraceByMaker  = "maker"
)

// TraceParent is one value of TraceHeader.
type TraceParent struct {
	// TraceID is 32 lower-case hex digits, not all zero.
	TraceID string
	// SpanID is 16 lower-case hex digits, not all zero: the span that the
	// sender of the header is in.
	SpanID string
	// Flags is 2 lower-case hex digits.
	Flags string
}

type traceKey struct{}

// withTrace returns ctx with t.
func withTrace(ctx context.Context, t TraceParent) context.Context {
	return context.WithValue(ctx, traceKey{}, t)
}

// TraceOf returns the trace context of the call that ctx belongs to, and
// false when the call brought no valid TraceHeader. A server of connect/v1
// gives a call that brought none the trace of CONNECT. Handler sets it for each
// endpoint that Typed makes. A trace id is no authority, so no rule may read
// it: it names a line in a log, and nothing else.
func TraceOf(ctx context.Context) (TraceParent, bool) {
	t, ok := ctx.Value(traceKey{}).(TraceParent)
	return t, ok
}

// ParseTraceParent reads the values of TraceHeader of one request. It takes
// exactly one value of version 00, with nothing before or after it. Any other
// header is no trace context: the caller starts a new trace, and passes no
// part of the value on.
func ParseTraceParent(values []string) (TraceParent, bool) {
	if len(values) != 1 {
		return TraceParent{}, false
	}
	v := values[0]
	// 2 + 1 + 32 + 1 + 16 + 1 + 2.
	if len(v) != 55 || v[:3] != "00-" || v[35] != '-' || v[52] != '-' {
		return TraceParent{}, false
	}
	t := TraceParent{TraceID: v[3:35], SpanID: v[36:52], Flags: v[53:]}
	if !lowerHex(t.TraceID) || !lowerHex(t.SpanID) || !lowerHex(t.Flags) || allZero(t.TraceID) || allZero(t.SpanID) {
		return TraceParent{}, false
	}
	return t, true
}

// String returns the value of TraceHeader for t.
func (t TraceParent) String() string {
	return "00-" + t.TraceID + "-" + t.SpanID + "-" + t.Flags
}

// NextHop returns the trace context that a part sends on with a call that
// arrived with values as its TraceHeader: the trace of the call, and a new
// span of the part's own as the parent. With a context of the caller, the
// trace and the flags are the caller's, and parent is the caller's span.
// Without one, the trace is new and parent is empty.
func NextHop(values []string) (next TraceParent, parent string) {
	span := NewSpanID()
	if in, ok := ParseTraceParent(values); ok {
		return TraceParent{TraceID: in.TraceID, SpanID: span, Flags: in.Flags}, in.SpanID
	}
	return TraceParent{TraceID: NewTraceID(), SpanID: span, Flags: sampled}, ""
}

// NewTraceID returns a new trace id.
func NewTraceID() string { return randomHex(16) }

// NewSpanID returns a new span id.
func NewSpanID() string { return randomHex(8) }

// randomHex returns n random bytes as hex. crypto/rand.Read never fails. An
// id of zeros is no id, and it comes once in 2^64 for a span.
func randomHex(n int) string {
	b := make([]byte, n)
	for {
		rand.Read(b)
		if s := hex.EncodeToString(b); !allZero(s) {
			return s
		}
	}
}

func lowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func allZero(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != '0' {
			return false
		}
	}
	return true
}
