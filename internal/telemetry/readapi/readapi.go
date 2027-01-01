// Package readapi holds what a reader and the telemetry service both know of
// the read service: the protocol's name, and the input and the answer of
// Usage and of Trace.
//
// It imports nothing of the service, so a reader builds without the store
// and without cgo, as tangled.org/olix0r.net/sealab/internal/telemetry/otlp lets a sender do.
package readapi

// Protocol is what the read service speaks: sealab's own calls on the
// telemetry that the service holds.
const Protocol = "sealab.olix0r.net/telemetry/v1"

// UsageInput is the input of Usage.
type UsageInput struct {
	Path  string `json:"path,omitempty" jsonschema:"The path to sum: the caller's own path as /, or a path below it, such as /k3v9x2ma for the caller's realm or task of that id. The sums hold the path and every path below it. When absent: /."`
	Since string `json:"since,omitempty" jsonschema:"The first instant of the calls to sum, in RFC 3339, such as 2026-12-14T12:00:00Z. When absent: every call from the first."`
	After string `json:"after,omitempty" jsonschema:"The member more of the answer before, for the next rows of the same question. When absent: from the first row."`
	Until string `json:"until,omitempty" jsonschema:"The first instant after the calls to sum, in RFC 3339. When absent: every call up to the last."`
}

// UsageOutput is the answer of Usage.
type UsageOutput struct {
	Rows      []UsageRow `json:"rows" jsonschema:"One row for each path and model that has a call, in the order of the path and then the model. At most 1000 in one answer."`
	More      string     `json:"more,omitempty" jsonschema:"Present when the sums have more rows than one answer holds: Usage with the same input and this value as after gives the next rows."`
	Cursor    string     `json:"cursor" jsonschema:"Where the service counted up to. Each part of one answer counts up to the cursor of the first part, and gives that cursor. Follow with this cursor gives each export that these sums do not hold."`
	RowsAfter string     `json:"rows_after,omitempty" jsonschema:"Present when the service removed rows under the bound of its rows: the time, in RFC 3339 by the service's clock, of the latest export whose rows went. A call of an export that the service took at or before it can be gone. Absent while no row went."`
}

// UsageRow is the model calls of one path and one model.
type UsageRow struct {
	Path             string `json:"path" jsonschema:"The path that made the calls, below the caller's own path: / is the caller itself."`
	Model            string `json:"model" jsonschema:"The model, as the service of the call names it: the fact gen_ai.response.model, of at most 128 bytes. Empty for a call that states no model."`
	Calls            int64  `json:"calls" jsonschema:"The count of the calls."`
	InputTokens      int64  `json:"input_tokens" jsonschema:"The input tokens that no cache held."`
	OutputTokens     int64  `json:"output_tokens" jsonschema:"The output tokens."`
	CacheReadTokens  int64  `json:"cache_read_tokens" jsonschema:"The input tokens that a cache gave."`
	CacheWriteTokens int64  `json:"cache_write_tokens" jsonschema:"The input tokens that were written to a cache."`
	UncountedCalls   int64  `json:"uncounted_calls" jsonschema:"The calls of this row that state no count of the input or of the output. calls holds them too."`
	First            string `json:"first" jsonschema:"The time of the first call, in RFC 3339."`
	Last             string `json:"last" jsonschema:"The time of the last call, in RFC 3339."`
}

// TraceInput is the input of Trace.
type TraceInput struct {
	TraceID string `json:"trace_id" jsonschema:"The id of the trace: 32 hexadecimal digits, as traceparent and OTLP write it, such as 4bf92f3577b34da6a3ce929d0e0e4736."`
	Path    string `json:"path,omitempty" jsonschema:"The path whose spans to give: the caller's own path as /, or a path below it. The answer holds the spans of the path and of every path below it. When absent: /."`
	Cursor  string `json:"cursor,omitempty" jsonschema:"The cursor of the answer before, for the next spans of the same trace. When absent: from the first span."`
}

// TraceOutput is the answer of Trace.
type TraceOutput struct {
	Spans     []Span `json:"spans" jsonschema:"The spans of the trace that the caller can read, in the order of their starts. At most 1000 in one answer."`
	Cursor    string `json:"cursor,omitempty" jsonschema:"Present when the trace has more spans: Trace with this cursor gives the next."`
	RowsAfter string `json:"rows_after,omitempty" jsonschema:"Present when the service removed rows under the bound of its rows: the time, in RFC 3339 by the service's clock, of the latest export whose rows went. A span of an export that the service took at or before it can be gone, and a span that came twice goes with its first export. Absent while no row went."`
}

// Span is one span of a trace.
type Span struct {
	Speaker      string            `json:"speaker" jsonschema:"Who stated the span. task: a program of the path sent it, and each field is that program's word. system: the Linker stated it, of a call that the path made; at the root of the host, a caller of the host's socket can state it too. server: a program of the server of a connection that the path made sent it, and each field is that program's word, but path, which is the path that made the connection. The description of Trace says which fields of such a span the caller of the call chose."`
	Path         string            `json:"path" jsonschema:"The path that sent the span, below the caller's own path: / is the caller itself. For a span of the speaker server: the path that made the connection."`
	SpanID       string            `json:"span_id" jsonschema:"The id of the span, as its sender chose it: 16 hexadecimal digits. Two paths can state one id, so a span is one by its path and its id together."`
	ParentSpanID string            `json:"parent_span_id,omitempty" jsonschema:"The id of the span above this one. Absent for a span that states none. The parent can be a span that the answer does not hold: one of a path that the caller cannot read, one that no sender exported, or one whose row went under the bound of the rows. A sender chooses it, so it can name a span of another path."`
	Name         string            `json:"name" jsonschema:"The name of the span, as its sender gave it, cut to 256 bytes."`
	Start        string            `json:"start" jsonschema:"When the span started, in RFC 3339, by its sender's clock."`
	DurationNS   int64             `json:"duration_ns" jsonschema:"How long the span took, in nanoseconds."`
	Error        bool              `json:"error,omitempty" jsonschema:"True when the span states the status of an error, and for the Linker's span of a connection that was refused. Absent otherwise."`
	TraceBy      string            `json:"trace_by,omitempty" jsonschema:"For a span of the speaker system: who chose the trace that the span is in. The word is of the trace, and a task has the word of the call that started it. linker: the Linker started the trace, and no client and no maker above this call chose it. client: a call chose the trace with a traceparent that names another trace than that of its task, this call or a call above it. maker: a maker chose the trace in the TRACEPARENT of a task's environment, of this task or of a task above it. A trace that a client or a maker chose is a claim, and can be the trace of another path. The word says nothing of the parent: a call that brought a traceparent chose its parent, also with linker, and a span does not say whether its call brought one. So tasks that share a trace can each put a span with linker below a span of another path in that trace. At the root of the host, a caller of the host's socket can state the word on a span of its own. Absent for a span of the speaker task, and for a span that states none of the three."`
	Open         bool              `json:"open,omitempty" jsonschema:"True for a span whose end the store does not hold: the Linker stated the start of a task or of a connection, and the span with its end has not come. duration_ns is then 0. The span with its end takes its place when it comes. When that span never comes, because the Linker stopped or lost it, the span stays open for good: whether a task runs is the answer of List. Absent for a span with its end."`
	Facts        map[string]string `json:"facts,omitempty" jsonschema:"The facts that the service of the call stated: for a span of the speaker system as that span states them, but for the Linker's span of a connection what was asked and reached, which the description of Trace lists, and for a span of a server that counts for the caller of its connection as the server wrote them. Absent for every other span of the speaker task, for the span of a task's life, and for a span with none."`
	Label        string            `json:"label,omitempty" jsonschema:"For the span of a task's life, open or ended, of the speaker system: the label of the task, as the Linker wrote it on the span and on the record of the start, so that a task that was removed has its label. Absent for a task with none, for a value that is no part of a name, for a row that a build before this member wrote, and for every other span."`
	RealmName    string            `json:"realm_name,omitempty" jsonschema:"For the span of a task's life, open or ended, of the speaker system: the last part of the name of the realm that the task is in, such as viewnear for sealab/views/viewnear. The name of no realm above is given. Absent for a task in no realm, for a value that is no part of a name, for a row that a build before this member wrote, and for every other span."`
	Links        []Link            `json:"links,omitempty" jsonschema:"The spans that this span links to: at most 16. First come the sender's links, in the sender's order. Then comes the link that the service adds to a span that it moved into the task's trace, to the trace and the span id that the span had. Absent for a span that names none."`
}

// CallsInput is the input of Calls.
type CallsInput struct {
	Service string `json:"service" jsonschema:"The name by which the callers hold the service, such as model, with no / before it. At the root of the host: the root's name of the service."`
	Path    string `json:"path,omitempty" jsonschema:"The path whose calls to give: the caller's own path as /, or a path below it. The answer holds the calls of the path and of every path below it. When absent: /."`
}

// CallsOutput is the answer of Calls.
type CallsOutput struct {
	Calls     []ServedCall `json:"calls" jsonschema:"The newest calls, the oldest first, at most 1000."`
	RowsAfter string       `json:"rows_after,omitempty" jsonschema:"Present when the service removed rows under the bound of its rows: the time, in RFC 3339 by the service's clock, of the latest export whose rows went. A call of an export that the service took at or before it can be gone."`
}

// ServedCall is one call that a server states of a connection.
type ServedCall struct {
	Path       string `json:"path" jsonschema:"The path that made the connection, below the caller's own path: / is the caller itself."`
	Service    string `json:"service" jsonschema:"The name by which the path holds the service."`
	Endpoint   string `json:"endpoint" jsonschema:"The part of the name of the server's span after its last /, as the server gave it."`
	TraceID    string `json:"trace_id" jsonschema:"The id of the trace of the call: 32 hexadecimal digits."`
	SpanID     string `json:"span_id" jsonschema:"The id of the server's span: 16 hexadecimal digits."`
	Start      string `json:"start" jsonschema:"When the call started, in RFC 3339, by the server's clock."`
	DurationNS int64  `json:"duration_ns" jsonschema:"How long the call took, in nanoseconds."`
	Error      bool   `json:"error,omitempty" jsonschema:"True when the server's span states the status of an error. Absent otherwise."`
	Status     int    `json:"status,omitempty" jsonschema:"The status of the answer, as the server says that it answered. Absent when its span states none."`
	BytesUp    *int64 `json:"bytes_up,omitempty" jsonschema:"The bytes of the body of the call, by the server's word. Absent when its span states none."`
	BytesDown  *int64 `json:"bytes_down,omitempty" jsonschema:"The bytes of the body of the answer, by the server's word. Absent when its span states none."`
}

// Link is one link of a span: the span that it names, which can be of
// another trace.
type Link struct {
	TraceID string `json:"trace_id" jsonschema:"The id of the trace of the span that the link names: 32 hexadecimal digits."`
	SpanID  string `json:"span_id" jsonschema:"The id of the span that the link names: 16 hexadecimal digits."`
}
