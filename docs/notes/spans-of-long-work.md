# Spans of long work

This note gives what OpenTelemetry and the systems built on it do for work that runs long, and what sealab does to be on that path.
Its recommendation is built, except two points of "Decided": 12 and 13.
"Decided" holds the answers that follow from the recommendation.
It tests the design of `docs/notes/observability.md`.

## The recommendation

**A span is a unit of work that has ended. What lives on is a resource. What says that work started is an event.**

sealab has one carrier for each of the three, and uses each carrier for that one fact:

| Fact | Carrier | Who states it |
|---|---|---|
| Whose work it is | The path, on the resource | The telemetry service, from the connection |
| One unit of work | A span, sent once, at its end; a task's span and the spans below it are one trace | The party that knows where the unit ends: the Linker for a task and for a call, a program for a span of its own |
| That work started, and that it runs | A log record at the start, and the state of `List` | The Linker |

Five points follow.

1. **The span of a task's life stays one span, sent once, when the task ends.**
   The Linker sends no span at a task's start, and sends no span id twice.
2. **The Linker states the start of a task as a log record,** which holds the trace id and the span id of the span of the task's life.
   It is the event that `observability.md`, "Four signals" names.
   A reader that holds the record and no span shows a span that started and has no stated end.
   Whether the task runs is the answer of `List`.
   The store can make a row from the record; that row is the store's form, and no export.
3. **A task that does not end is a resource, and each unit of its work is a span of the task's trace.**
   A program that loops states each unit as a span: a child of the span of the `TRACEPARENT` of its environment, `traceparent` on each call of the span, and the span sent by OTLP when the unit ends.
   With no valid `TRACEPARENT` the span is the root of a trace of its own.
   For simbot (a bot that answers on Bluesky, and the second project that sealab hosts) the unit is the answer to one post, and a pass that finds no post states nothing.
   A task that runs for days keeps one trace for its life, and each task of a daemon starts a trace of its own.
   In a realm with no telemetry service the span goes nowhere, and the Linker's spans still share the span's trace.
4. **The interface is the wire alone:** the header `traceparent`, the variable `TRACEPARENT`, and OTLP at `127.0.0.1:4318`.
   The CLI and the module for Python are clients of the wire, and no second interface.
   Each sends the `TRACEPARENT` of its environment as `traceparent` on a call.
   The module gets one helper for a unit of work, the class `span`, which does what point 3 says with the standard library alone.
   A program that holds an OpenTelemetry SDK uses the SDK, and needs neither.
5. **The intake takes OTLP over HTTP as protobuf.**
   Protobuf is the default of an exporter by the specification, and JSON is optional.
   So "a standard SDK with no code of sealab's" holds for a sender in either form.

The Linker gets no rule by time and no mode for a daemon.
A daemon that states no span keeps the form of today: each of its calls is in the task's trace, below a span that has not come.
The one bound of the store limits that trace (Decided 14).

### Three questions

- **Does a long task make spans of its own?**
  Yes, when its units of work are to show as units: one span for each, in the task's trace.
  With none, its calls still show by path.
- **Is that in the module for Python, or in the CLI?**
  In both, and thin: the header from the variable, and one helper in the module.
- **Why not a span at the start and again at the end, always?**
  The start and the end are both stated always, and the span is sent once, for four reasons:
  - OTLP has no open span, so a bridge can send the start form to no receiver.
  - Receivers differ on two exports of one span id: Jaeger keeps both and warns, and Tempo keeps the one it met first.
  - After a lost end, the start form stays as a span with a false end or with none, by the reader, where a log record says only that the task started.
  - OpenTelemetry's own open work is a log record at a span's start and end, made by the instrumentation, and the issue that asked for an export of open spans is closed with no result.

## What the standard and the systems do

`spec` is `open-telemetry/opentelemetry-specification`, and `semconv` is `open-telemetry/semantic-conventions`.

| | Finding | Source |
|---|---|---|
| 1 | An exported span has an end: `end_time_unix_nano` "is semantically required". No value means "open". | [`trace.proto`](https://github.com/open-telemetry/opentelemetry-proto/blob/main/opentelemetry/proto/trace/v1/trace.proto) |
| 1 | An SDK exports after the end: "`OnEnd` is called after a span is ended"; both standard processors pass "finished spans". | [spec, `trace/sdk.md`](https://github.com/open-telemetry/opentelemetry-specification/blob/main/specification/trace/sdk.md) |
| 1 | The export of open spans has no standard: spec issue [373](https://github.com/open-telemetry/opentelemetry-specification/issues/373) closed as not planned on 2026-09-03; collector-contrib issue [43707](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/43707) the same. | the issues |
| 1 | The open work is events of a span's life: semconv issue [2133](https://github.com/open-telemetry/semantic-conventions/issues/2133), "Emit lifecycle events from instrumentation, not the SDK"; its trial for CI/CD, PR [4382](https://github.com/open-telemetry/semantic-conventions/pull/4382), has `started`, `progress`, `ended`. Both open, and no OTEP. | the issues |
| 1 | An OTLP log record holds `trace_id`, `span_id` and `event_name`. | [`logs.proto`](https://github.com/open-telemetry/opentelemetry-proto/blob/main/opentelemetry/proto/logs/v1/logs.proto) |
| 1 | Jaeger shows a span whose parent is absent as a root, with a warning. It keeps two spans of one id unless they are the same in every byte. | Jaeger's `clockskew.go`, `hash.go`, `spaniduniquifier.go` |
| 1 | Tempo counts a trace with no root, shows `<root span not yet received>`, and keeps the first span of each id and kind. | Tempo's docs; [`combine.go`](https://github.com/grafana/tempo/blob/main/pkg/model/trace/combine.go) |
| 1 | Engines with long runs send ended spans alone: Temporal's Python makes "completed spans with no duration, because an open span cannot survive replay"; Argo says a span open over a restart "will be incomplete". | [Temporal](https://docs.temporal.io/develop/python/platform/observability), [Argo](https://github.com/argoproj/argo-workflows/blob/main/docs/tracing.md) |
| 2 | A process that lives on is a resource: "the observed entity for which telemetry is produced". `service.name` and `service.instance.id` are Stable. | spec `resource/README.md`; semconv `resource/service.md` |
| 2 | A link joins a long operation to what started it: "The new linked Trace may also represent a long running asynchronous data processing operation that was initiated by one of many fast incoming requests." | [spec, `overview.md`](https://github.com/open-telemetry/opentelemetry-specification/blob/main/specification/overview.md), "Links between spans" |
| 2 | A consumer links, and does not continue: "These conventions use spans links as the default mechanism to correlate producers and consumer(s)". Status Development. | [semconv, `messaging-spans.md`](https://github.com/open-telemetry/semantic-conventions/blob/main/docs/messaging/messaging-spans.md) |
| 2 | One trace of days is the fault that vendors name. Tempo: "create a new span for every predetermined interval", and span links keep a trace small; it refuses a trace over `max_bytes_per_trace`, 5 MB by default. Honeycomb names the "giga-trace", and says "each consumer create its own root span, its own trace. Then link that back". | [Tempo](https://github.com/grafana/tempo/blob/main/docs/sources/tempo/shared/best-practices-traces.md); [Honeycomb](https://www.honeycomb.io/blog/tracing-is-for-async-too) |
| 3 | A child can end after its parent: "`End` MUST NOT have any effects on child spans. Those may still be running and can be ended later." | [spec, `trace/api.md`](https://github.com/open-telemetry/opentelemetry-specification/blob/main/specification/trace/api.md) |
| 3 | One trace for one run, with the jobs below it, is the norm: Argo, Jenkins, Airflow, Tekton, Temporal, the collector's GitHub receiver. Links are rare. | each system's docs or source |
| 3 | The CI/CD conventions, Release Candidate: a run is a span of kind `SERVER`, and a task of the run a span of kind `INTERNAL`. | [semconv, `cicd-spans.md`](https://github.com/open-telemetry/semantic-conventions/blob/main/docs/cicd/cicd-spans.md) |
| 3 | The conventions for agents, Development: an agent that hands work to an agent is a child span `execute_tool`; a poll of a task at a later time is "separate traces", joined by a task id. | `open-telemetry/semantic-conventions-genai`, `execute-tool.md`, `a2a.md` |
| 4 | The environment is a Stable carrier: `traceparent` reads as `TRACEPARENT`, and "Child-process startup is the point where context is extracted from environment variables". | [spec, `context/env-carriers.md`](https://github.com/open-telemetry/opentelemetry-specification/blob/main/specification/context/env-carriers.md) |
| 4 | No SDK and no zero-code agent reads it without code of the program (Python, JS, Go, Java, .NET). Who reads it, and as parent or as link, is open: spec issue [5398](https://github.com/open-telemetry/opentelemetry-specification/issues/5398). | the SDKs' sources; the issue |
| 4 | Tools read it as the parent: otel-cli, BuildKit, the Maven extension, pytest-otel. Jenkins writes it for each step. | each tool's README or source |
| 4 | An exporter's default is `http://localhost:4318` and protobuf: "The default protocol SHOULD be `http/protobuf`"; "They also MAY support `http/json`". | [spec, `protocol/exporter.md`](https://github.com/open-telemetry/opentelemetry-specification/blob/main/specification/protocol/exporter.md) |
| 4 | The SDKs differ: JS and Go default to `http/protobuf`, the SDKs of Python, Java and .NET to gRPC; Go's HTTP default is `https`; Java and .NET have no JSON. | the SDKs' sources |
| 5 | A proxy makes its own spans, and the program must carry the headers; with none, Istio "has no implicit way of correlating the outbound requests to the inbound request". | Envoy's `tracing.rst`; Istio's FAQ |
| 5 | A reader tells a proxy's span from a program's by `service.name`, by the scope's name (`envoy`) or by a tag. No attribute says who chose a trace, or that a parent is a claim. | Envoy's and Linkerd's docs; the semconv registry |
| 5 | A boundary of trust starts a new trace: W3C "Restart trace" at "a front gate into secure networks", and the specification adds a link. Baggage does not cross it. | [W3C Trace Context](https://www.w3.org/TR/trace-context/); spec `overview.md` |
| 5 | A collector states where telemetry came from by the connection, and not by the payload (`client.Info`, `k8sattributes`). | the collector's source and READMEs |
| 6 | A program that ends has a convention, Development: a span named by the executable, kind `INTERNAL`, with `process.exit.code`, an error when it "is not 0", and `error.type`. It is "for short-lived programs", "not daemon". | [semconv, `cli-spans.md`](https://github.com/open-telemetry/semantic-conventions/blob/main/docs/cli/cli-spans.md) |
| 6 | `process.exit.code` is Release Candidate and `error.type` is Stable. No convention names a batch job, or a task that ran and ended with a status. | the semconv registry |

## Where sealab is on the path

- A task is in the trace of the call that started it, for `Run` and for `Spawn`, and it can end after that call.
- The span of a task's life is of the kind `INTERNAL` and is sent at the end.
- A task finds its trace context in `TRACEPARENT`.
- The telemetry service states the path from the connection.
- A call to a provider carries no trace context and no baggage.

## Where sealab departs, and why

- **A call with no header is in its task's trace.**
  A proxy of a mesh starts a new trace there, because it does not know which request made the call.
  The Linker knows the task from the socket, so a task of bounded work has its calls below it with no code.
  The cost is the task that runs for days: it has one trace for its life, whether it states spans or not.
- **`sealab.speaker` and `sealab.trace_by`.**
  The standard has no word for who states a span, or for who chose its trace.
  An attribute under a name of one's own is the standard's way to add one.
- **The Linker makes the span of a task's life, and the program does not.**
  The span is then the system's word, and a task needs no code.

## What a bridge to a standard receiver changes

A bridge sends what the store holds to a collector, and `--forward-socket` is its first form.

- Each span goes as it is: it has an end, and its id goes once.
- The record of a task's start goes as it is: a log record with a trace id and a span id is standard.
- Each resource needs `service.name`: the Linker's has `sealab-linker`, and a task's export with none gets one from the bridge.
- `sealab.speaker`, `sealab.trace_by` and the path go as attributes, and a standard viewer shows them as it shows any attribute.
- A span below a task's span that has not ended shows as a root, or as a trace with no root, until the task ends.
- The trace of a task that runs for days can pass a receiver's bound, whether the task states spans or not, and the receiver then refuses it; the bridge drops such a trace, or the work runs as the tasks of a daemon, each with a trace of its own.
- The intake takes no compressed body, so a Collector that sends to it, as an agent in a task, sets `compression: none`: its exporter `otlphttp` sends gzip by default, which is to be checked against the Collector's source.

## Decided

1. The Linker states a task's start as a log record, and never as a second export of the span.
2. A unit of a task's work is a span in the task's trace, a child of the task's span, and not a trace of its own with a link.
3. The CLI and the module for Python send the `TRACEPARENT` of their environment on each call.
   On the host, a `TRACEPARENT` that a shell holds then puts the operator's calls in that trace, with the word `client`.
4. The module for Python has one helper for a unit of work, `span`, with no dependency; `unit` is its earlier name.
5. The intake takes protobuf, through the Go modules `google.golang.org/protobuf` and `go.opentelemetry.io/proto/otlp`, and not through a decoder by hand.
   It imports no package of the OTLP module that imports gRPC.
6. A call with no header stays in its task's trace however old the task is, and the store's one bound limits that trace (14).
7. The span of a task's life has `process.exit.code` and `error.type` in place of `sealab.task.exit_code`, and its name stays `task`.
8. The store keeps the links of a span.
9. When a maker names `TRACEPARENT` for a task, the Linker gives the task a `TRACEPARENT` with the maker's trace and the id of the span of the task's life.
   So the work of a task is below the span of its life in each case, and the trace stays the maker's, with the word `maker`.
   The task's `TRACEPARENT` is not the maker's value as the maker wrote it; a value that is no trace context passes as it is.
10. The names stay: `sealab.task.started` for the record of a task's start, and `task` for the span of its life.
    The names `open`, of the member of `Trace` and the store's column, and `sealab.parent_span_id`, of the record's attribute that holds the parent of the span of the life, are not ruled (see "Open").
11. The store makes a row of the record of a task's start: a span with no end, which the span of the task's life replaces when it arrives.
    So a view of a task that runs has the row of the task's own span.
12. Proposed, not built: `Trace` gives the spans that link to the trace it reads, through an index on the linked trace.
    It is built when a view needs it.
13. Proposed, not built: a bridge gives a task's export that names no `service.name` the task's label, and the task's id for a task with no label.
14. The store has one bound in bytes on its rows of model calls and of spans, for the whole store, beside the bound of its exports.
    Above it, the rows of the exports that arrived first go, in the store's order of arrival and never by a time that a sender states.
    An open row is a row as another, and goes in its turn.
    `Usage` and `Trace` give the time of the latest export whose rows went, so a reader knows what an answer covers.
    The bound gives up two things: `Usage` forgets the calls of the exports whose rows went, and a loud sender shortens that window for every path.

## Open

- The names `open`, for a span of `Trace` with no end, and `sealab.parent_span_id`, for the attribute of the record of a task's start that holds the parent of the span of its life.
  A log record of OTLP has no member for a parent, so the name is the system's own.

- The names `rows_after`, of the member of `Usage` and `Trace` that gives the time of the latest export whose rows went, and `--max-rows-bytes`, of the flag of the bound.
- Whether the store gets a bound of the rows for each path, or keeps sums of the calls whose rows go.
  Today it has one bound for the whole store.

## Not verified

- The time that the worst export holds the writer of a store at the bound of the rows of 1 GiB, the default: the measure ran at 64 MiB (`docs/reference/telemetry.md`, "The store").
- The state of each issue and pull request: they were read through GitHub's API, and the count of each was not read.
- Which of two spans of one id Tempo keeps when they arrive in two blocks.
- That `localhost` reaches `127.0.0.1:4318` in a task for an SDK other than the one of Claude Code.
- A standard SDK in a task, from its start to a row in the store: not run.
- That no convention marks who chose a trace: a search does not prove an absence.
- What Temporal's Go SDK does for a run of days, when Airflow exports, and the state of W3C Trace Context Level 2.
