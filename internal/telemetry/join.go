//go:build cgo

package telemetry

import "tangled.org/olix0r.net/sealab/service"

// join puts the spans of an export of traces, and the records of an export of
// logs, in the trace of the task that sent it, and does nothing for another
// signal. A program such as agy reads no trace context, and each of its spans
// starts a trace; the view of the task's trace would never show them.
//
// A span of another trace X goes to the task's trace: its trace id becomes
// the task's, a span of X with no parent gets the task's span as its parent,
// and a span with a parent keeps it, so a parent and its child stay joined.
// The span gets a link to its place in X, in OTLP's own member links, and
// nothing else of it changes. A log record whose trace is another goes to the
// task's trace with its span id. A span id is unique in its trace alone, so a
// moved span can have the id of a span that the task's trace holds already:
// the service does not check, because the ids are 64 bits.
//
// A span with an id that is no id stays where it is, as no link can name it.
// A span for which stays is true stays too.
func join(resources []any, sig signal, task service.TraceParent, stays func(map[string]any) bool) {
	for _, res := range resources {
		switch sig.Name {
		case "traces":
			for _, scope := range members(res, "scopeSpans") {
				for _, sp := range members(scope, "spans") {
					if !stays(sp) {
						joinSpan(sp, task)
					}
				}
			}
		case "logs":
			for _, scope := range members(res, "scopeLogs") {
				for _, rec := range members(scope, "logRecords") {
					if x, ok := hexID(rec["traceId"], 32); ok && x != task.TraceID {
						rec["traceId"] = task.TraceID
					}
				}
			}
		}
	}
}

func joinSpan(sp map[string]any, task service.TraceParent) {
	x, ok := hexID(sp["traceId"], 32)
	if !ok || x == task.TraceID {
		return
	}
	id, ok := hexID(sp["spanId"], 16)
	if !ok {
		return
	}
	sp["traceId"] = task.TraceID
	if _, has := hexID(sp["parentSpanId"], 16); !has {
		sp["parentSpanId"] = task.SpanID
	}
	links, _ := sp["links"].([]any)
	sp["links"] = append(links, map[string]any{"traceId": x, "spanId": id})
}

// connectionLink returns the first link of a span that marks the span that it
// names as the Linker's span of a connection, and false when no link does.
func connectionLink(sp map[string]any) (spanLink, bool) {
	for _, l := range members(sp, "links") {
		for _, kv := range members(l, "attributes") {
			if kv["key"] != service.ConnectionLinkAttr {
				continue
			}
			trace, okT := hexID(l["traceId"], 32)
			span, okS := hexID(l["spanId"], 16)
			if okT && okS {
				return spanLink{traceID: trace, spanID: span}, true
			}
		}
	}
	return spanLink{}, false
}
