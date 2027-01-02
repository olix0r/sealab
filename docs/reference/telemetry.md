# The telemetry service

Telemetry is the third unit of the system, alongside the Linker and the Runner.
It collects spans from the Linker, call spans from servers, and telemetry from tasks in a realm, and answers readers from what it collects.
One process serves two names on a single socket: the intake `telemetry/write`, which accepts telemetry, and the read service `telemetry/read`, which serves readers.
The realm `sys` has both names, and the root holds them at `/sys/telemetry/write` and `/sys/telemetry/read` (`docs/realm-contract.md`, "The realm `sys`").
A client sends to the intake at `/s/telemetry`, a job that a bind leads to `/sys/telemetry/write` (`docs/realm-contract.md`, "The names of services").
The Linker does not make that name.
The root holds it after this command on the host:

```
sealab realm bind --bind /s/telemetry=./sys/telemetry/write
```

The root refuses a second run with `already_exists`, and keeps the bind.
The Linker sends its own spans through the socket of `--telemetry`, whether or not the root holds the name.
The Linker reaches the unit at the socket named by `--telemetry` through a `sealab.olix0r.net/connect/v1` delivery, just as it reaches every server, and sends its own spans to `telemetry/write` the same way.
The Linker does not send spans to the read service.
A view finds the read service at `/sys/telemetry/read` and checks its protocol (see `command-line.md`).
A server records each call it serves in its own span, including the call's facts (`docs/reference/connect.md`, "Records").
A server sends that span only when its realm has `/s/telemetry`.
Without that span, `Usage` and `Calls` do not include the call.
A realm's maker binds each name separately, so a realm that sends telemetry cannot read it unless it also has the read service's name.
`docs/notes/observability.md` explains the reasons for this design.
`views.md` describes what you see at a terminal of the service's data, in `sealab top` and `sealab view`.

`sealab host install` installs the telemetry service, and `--no-telemetry` omits it.
To install it manually, see the commands in "The image and the unit".
A Nix installation includes it by default using the same unit (`docs/reference/install.md`, "Install with Nix").
A program in a task reaches the intake through a proxy of the task, which serves the OpenTelemetry Protocol (OTLP) over HTTP address in a realm that has the service: `sealab-proxy`, a front, or `sealab proxy` (see `docs/reference/agents.md`, "The proxy").
The Runner puts no proxy in front of a task, so a task has such an address only while one of these runs.
A front serves a port of its own and names it in `OTEL_EXPORTER_OTLP_ENDPOINT`.
Claude Code removes the `OTEL_` variables from the environment of the commands that it runs, so they have no address: an exporter there runs under `sealab proxy /s/telemetry --`.
`sealab.span` of the module for Python calls `/s/telemetry` itself, and needs no address.

Claude Code exports telemetry when a realm's maker sets these variables in the realm's environment: `CLAUDE_CODE_ENABLE_TELEMETRY=1`, `OTEL_TRACES_EXPORTER=otlp`, `OTEL_METRICS_EXPORTER=otlp`, `OTEL_LOGS_EXPORTER=otlp`, and `OTEL_EXPORTER_OTLP_PROTOCOL=http/json` or `http/protobuf`.
Exporting spans also requires `CLAUDE_CODE_ENHANCED_TELEMETRY_BETA=1`.
With `CLAUDE_CODE_PROPAGATE_TRACEPARENT=1`, the server's span for a model call appears under Claude Code's own span for that call, and a task started by a Bash tool command appears under that tool.
Without it, both appear under the task, alongside its turns.
Claude Code then sends telemetry to the address in `OTEL_EXPORTER_OTLP_ENDPOINT`, which its front sets to its own port (`docs/reference/agents.md`, "The addresses of a front").
With no such variable, it sends to `127.0.0.1:4318`, the default exporter address, which only a `sealab-proxy` or `sealab proxy` serves.
It sends a span for each prompt, model call, and tool call, a log record for each step, and token and cost counts as metrics.
`OTEL_LOG_USER_PROMPTS=1` includes prompt text, and `OTEL_LOG_TOOL_CONTENT=1` includes tool output.
`CLAUDE_CODE_OTEL_CONTENT_MAX_LENGTH=4096` truncates each tool output at 4,096 characters.
Set this variable whenever you enable tool content: untruncated outputs can make an export larger than the service accepts, causing the service to reject the entire export.

The Antigravity CLI `agy` sends telemetry when `ANTIGRAVITY_OTEL_ENABLED=true` is set in the realm's environment, to the address in `ANTIGRAVITY_OTEL_EXPORTER_OTLP_ENDPOINT`, which its front sets to its own port (see `agents.md`, "The Antigravity CLI").
`agy` does not read trace context, and each of its spans starts its own trace.
The intake moves those spans into the task's trace (see "The intake") with a link back to where each span came from.

The command is `sealab-svc-telemetry --socket PATH --state DIR [--forward-socket PATH] [--max-bytes 536870912] [--max-rows-bytes 1073741824]`.
It serves both names on `--socket`, and each connection's `CONNECT` message selects which one.
Each path must be absolute, and the `--state` directory must exist.
`--max-bytes` limits stored exports, and `--max-rows-bytes` limits the rows extracted from them ("The store").

## The build

This is the only sealab binary that requires cgo, because its store uses SQLite through `github.com/mattn/go-sqlite3`.
It reads protobuf through `google.golang.org/protobuf` and the data message packages of `go.opentelemetry.io/proto/otlp`, without any package under `collector/` (which import gRPC).
`go list -deps ./cmd/sealab-svc-telemetry` does not list any gRPC packages.
`go.mod` requires all three modules, so the build context's module cache for the work image already contains them (see `docs/reference/agents.md`, "The image for the work"), and the operator does not need to fetch anything manually.
A binary built with `CGO_ENABLED=0` includes none of the three modules, because `internal/telemetry` does not compile any files without cgo.
Like every other sealab binary, it links statically so it runs in an image with no C library:

```
CGO_ENABLED=1 go build -tags 'sqlite_omit_load_extension netgo osusergo' \
    -ldflags '-linkmode external -extldflags -static' \
    -o bin/sealab-svc-telemetry ./cmd/sealab-svc-telemetry
```

The build requires a C compiler and the host's static C library.
Each file that depends on the store has the `//go:build cgo` build constraint: the `internal/telemetry` package, the command, and tests in `internal/linker`, `internal/runner`, `internal/top`, and `internal/cli`.
With `CGO_ENABLED=0`, `go build ./...`, `go vet ./...`, and `go test ./...` pass while skipping those files, and building `./cmd/sealab-svc-telemetry` reports that build constraints exclude all its files.
On a host with no C compiler, `CGO_ENABLED=0` is the default.
Every other binary builds with `CGO_ENABLED=0`: the proxy gets the protocol name from `internal/telemetry/otlp`, which does not include the store.

## The image and the unit

The image contains only the binary on `scratch`:

```
podman build -t localhost/sealab-svc-telemetry:dev -f images/svc-telemetry/Containerfile bin
```

The unit is `units/sealab-telemetry.container`:

```
cp units/sealab-telemetry.container ~/.config/containers/systemd/
systemctl --user daemon-reload && systemctl --user start sealab-telemetry
```

The unit has no sealab dependencies, and systemd starts it before the Linker when starting both.
It gives the program no network, a read-only root, and no capabilities.
The socket is `%t/sealab/telemetry/telemetry.sock`, and `units/sealab-linker.container` passes the same path to the Linker with `--telemetry`.
Without that flag, the Linker has no telemetry: the root has no `/telemetry`, and the Linker sends nothing.
If telemetry does not respond, the Linker continues running: it drops its spans and counts them in its log.
The store is `%S/sealab/services/sealab.telemetry.write/telemetry.db`, under `~/.local/state` by default.
The image has no directory for temporary files, so the service configures SQLite to keep temporary sort data in memory.
`--max-bytes` and `--max-rows-bytes` limit the store on disk, and no flag limits the service's memory.
The unit sets `MemoryMax=2G`: above that limit the kernel kills the service, and systemd starts it again.
Nobody has measured how much memory the service needs, and a host with more readers may need a larger value.
A realm sends telemetry with `--bind /s/telemetry=/sys/telemetry/write`, or with `--bind /s/telemetry` when its maker holds that name, and reads it with `--bind /sys/telemetry/read`.
A bind without a leading `/` is refused.
`sealab top` on the host needs no bind because the host's socket has both names.

At startup, the program performs one check: it connects to its socket, and if another process is listening on it, the program exits with a line naming the socket.
A stale socket left behind by an earlier process refuses the connection, and the program takes it over.

The NixOS tests start the unit both as configured by the Nix modules (`nix/nixos-test.nix`) and as installed by `sealab host install` (`nix/profile-test.nix`).
No other test starts the unit itself.
`TestTheImageHoldsTheOneBinary` in `cmd/sealab-svc-telemetry` inspects the built image, and `TestTheLinkersUnitRunsTheLinkerOnTheDirectoriesThatItMounts` in `internal/cli` verifies that the paths in the two units match.

## The intake

- The intake declares the protocol `opentelemetry.io/otlp/v1` (the constant `telemetry.Protocol`) and serves three endpoints: `Traces`, `Metrics`, and `Logs`.
  Each endpoint accepts the POST request body that OTLP over HTTP sends to `/v1/traces`, `/v1/metrics`, and `/v1/logs`.
- The intake accepts OTLP over HTTP as JSON (`application/json`) or protobuf (`application/x-protobuf`), with no content encoding and a body of at most 1 MiB (the constant `telemetry.MaxExport`) in either format.
  Any other body returns `invalid_argument` and is not stored.
  An export with no resources is accepted, but not stored.
  Content types are matched case-insensitively and may include parameters; `application/protobuf` is a different type and is refused.

  Senders must not use compression.
  This assumes SDK exporters send uncompressed payloads by default, which has not been verified against each SDK's documentation.
  The OpenTelemetry Collector's `otlphttp` exporter sends gzip by default (not verified against the Collector's source), so configure `compression: none` when sending from a Collector.

  Successful responses match the request format: `{}` as `application/json`, or an empty body as `application/x-protobuf` (the empty OTLP response message).
  Errors always use sealab's JSON error format rather than OTLP's protobuf `Status` message; exporters read its status.
- The intake decodes a protobuf body as `TracesData`, `LogsData`, or `MetricsData` (on the wire, each signal's `Export*ServiceRequest`) and converts it to OTLP JSON: lowerCamelCase field names, numeric enums, 64-bit integers as text, and hexadecimal IDs.
  From that point on, JSON and protobuf exports are handled identically, with the same stamping, the same limits, and the same stored text, so readers cannot tell which format the client sent.
  Fields unknown to the protobuf bindings are dropped.

  Before constructing a message, the service scans a protobuf body and rejects it with `invalid_argument` if it contains more than 65,536 messages (the constant `telemetry.MaxMessages`), nests messages deeper than 64 levels, or contains a field whose wire type is invalid for its kind.
  Every message in the body counts toward that limit: a resource, a scope, a span, its status, an event, a link, a log record, a metric and its sum, gauge, or histogram, a data point, its buckets and exemplars, an attribute, a value, and a list or map of values; repeated fields count each occurrence.
  By default, SDK batch processors send at most 512 records per export, and a span with 30 attributes is about 62 messages.

  Because protobuf bytes do not identify the signal, the service decodes each body as the signal for its endpoint and rejects an export of another signal only if decoding fails.
  Wire types catch most mismatched exports: a log record decoded as a span puts its numeric timestamp where a span expects trace ID bytes.
  If an export of another signal happens to fit the wire types, the service reads it as the endpoint's signal.
- Converting protobuf to JSON increases its size, so a protobuf body under 1 MiB can exceed `telemetry.MaxKept` and fail with `invalid_argument`.
- The intake sets two attributes on each resource in an export: `sealab.path`, which is the caller's realm path as reported by the Linker (for a task started by a daemon, the path puts the daemon's ID before the task's), and `sealab.speaker`, which is `task` for a path below the root, `system` for the root, and `system` for exports the Linker sends as its own (see "The Linker's spans").
  Only the `speaker` byte of `CONNECT` establishes that the Linker is speaking (`docs/reference/connect.md`); any `Sealab-Speaker` header sent by a client is ignored.
  The service strips all client-supplied attributes with the prefix `sealab.` from every resource.
  As a result, export identity lives only on resources and is always the system's word; spans, log records, and data points keep every client-supplied attribute.
  An export can contain at most 1024 resources (the constant `telemetry.MaxResources`): the service counts them before modifying any, and rejects larger exports with `invalid_argument`.
  If adding these attributes causes an export to exceed 2 MiB minus 4 KiB (the constant `telemetry.MaxKept`), the service also rejects it with `invalid_argument`.
- The intake re-serializes the export from the parsed tree, writing only the field for the endpoint's signal, such as `resourceLogs`.
  Duplicate fields sent by a client are collapsed to a single value for all later readers, and numbers preserve their original text.
  All other top-level fields are dropped, and any field belonging to another signal causes the service to reject the export with `invalid_argument`: a protobuf JSON parser treats `resource_logs` as `resourceLogs`, so an unparsed field could carry a resource with a sender-chosen path.
  Down to the resource attributes, the service writes only the OTLP-defined fields: for each element, `resource`, the signal's scopes, and `schemaUrl`; for a resource, `attributes` and `droppedAttributesCount`; and for an attribute, `key` and `value`.
  Everything below a scope passes through unchanged, except for protobuf fields unknown to the bindings and two modifications.

  First, for exports from the speaker `system`, the service removes the `sealab.server.path` attribute from every span and log record after reading it.
  That attribute contains the connection server's path, which can expose IDs above the caller's realm.
  The connection span row and the connection record keep that path, the name under which the caller has the service, and the root's name from `sealab.host_service`.
  `Trace` returns the two names, and returns the path only to a reader whose own path holds it ("The read service").
  A connection span includes `sealab.host_service`, just as the Linker's span for a `Spawn` call does.

  Second, the intake moves a task's spans and log records into the task's trace, as described next.
- The intake moves a task's spans and log records into the task's trace.
  This rule applies to trace and log exports whose speaker is `task` and whose call carries a valid `Traceparent` specifying trace T (the task's trace, unless the program specified another) and span S.
  A call without a `Traceparent` inherits the one from its connection: T is the trace of the ask, and S is the Linker's span for the ask.
  Exports without that header, exports from the system (the Linker's own), and metric exports are not modified.
  - A span already in trace T is not modified.
  - A span with a link carrying the `sealab.connection` attribute is not modified if the server-span rule matches that link when the export arrives (see "The model calls" in "The store").
    With any other link, including one whose connection record arrives later, the span is treated as having no such link.
  - A span in a different trace X is moved to T: its trace ID becomes T, along with every other span from X in the export, so parents and children stay connected.
  - A span from X with no parent gets S as its parent.
    If no row exists for S, the trace view shows that span under the span of the task's life (see `views.md`, "The view of a trace").
    A span from X that already has a parent keeps it, even if that parent span is not in the export.
  - Each moved span gets an entry appended to its OTLP `links` field pointing to trace ID X and its own span ID, after any existing links.
    The service does not add attributes or change names.
  - A log record whose trace ID differs from T is moved to T the same way and keeps its span ID, so logs stay attached to their spans.
  - A span with an invalid trace ID or span ID is left unchanged.
  - Both the store and `--forward-socket` receive the same post-move export text.
  - Because span IDs are unique only within a trace, a moved span can collide with an existing span ID in T.
    In that case, the view of T shows two spans with the same ID, and any child of that ID has two parents.
    The service does not check for collisions: IDs are 64 bits, and accidental collisions are assumed not to occur.
  - Exports already in the store are not modified.
- The intake parses and stores at most 4 exports concurrently, and other calls wait, because the parsed tree of an export uses many times its serialized byte size.
- The intake writes the export and its extracted model calls to the store in a single transaction.
  If storing the export fails, the service returns `unavailable`.
- When `--forward-socket` is set, the intake also forwards each stored export to that Unix socket as a POST to the corresponding OTLP path, without the original call's headers.
  If the downstream receiver refuses the export or does not respond within 5 seconds, only forwarding fails: the export remains stored, and the client receives 200.
- The intake responds with 200 and a body matching the request format described above.

## The Linker's spans

When started with `--telemetry`, the Linker sends its spans to the telemetry service.
It begins sending at startup and does not require telemetry to respond: if telemetry does not respond, the Linker drops and counts the span, and resumes sending when telemetry responds again.
A realm does not need a telemetry name for this, because every ask from a task passes through the Linker.
The Linker creates a span for each connection ask, a span for each `/sys/task/Spawn` call, and spans for tasks' lives.
It does not create spans for calls on a connection; the server records each call, its facts, and its tokens (`docs/reference/connect.md`, "Records").

- Every `/sys/task/Run` ask and every `/sys/task/Spawn` call from any caller produces a span, which sits above the started task's span.
  Other calls to the system's own services do not produce call spans of their own, though the connection ask carrying the call still produces one (see the next bullet).
  As a result, a view polling `List` over one connection does not add a span per poll, while each run of `sealab task list` adds a span for each connection it opens.
- The Linker sends a `sealab.connection` span for every `sealab-connect/1` ask from any caller and for any name, including asks refused by the Linker's rules.
  For a `Run` ask, this is the only span; the Linker does not emit a second one.
  The span runs from the ask to the response.
  It includes the attributes `url.path`, `error.message`, `sealab.service`, `sealab.host_service`, `sealab.server.path`, `sealab.connection.id`, `sealab.caller_label`, `http.response.status_code`, and `sealab.trace_by`, each when it has a value.
- A call's span uses the IDs from the Linker's log line for that call: `traceId` and `spanId` match `trace_id` and `span_id`, and `parentSpanId` matches `parent_span_id`.
  A call without trace context joins its task's trace under the span of the task's life, or, on a connection switched by an ask, joins the ask's trace under the ask's span (`docs/realm-contract.md`, "What the Linker does").
  If a harness does not send `traceparent` on its model calls, the servers' spans for those calls appear alongside the harness's steps in the trace rather than under them.
  The name of a Linker call span is the service and endpoint.
  Its attributes are `sealab.service`, `sealab.host_service`, `sealab.endpoint`, `http.response.status_code`, `sealab.bytes_up`, `sealab.bytes_down`, and `sealab.trace_by`.
  The span has an error status if the response status is 500 or higher, or if the call was interrupted.
  If the caller disconnected before a response began, the span is not marked as an error: it has no `http.response.status_code` and no status, and sets the `error` attribute to `the client went away`.
- In a call or ask span, the Linker sets some fields and the caller chooses the rest.
  The Linker sets the path, start time, duration, span ID, and error status.
  The caller chooses the requested service and endpoint, and, by sending a `traceparent`, the trace and parent span.

  `sealab.trace_by` identifies who chose the span's trace:
  `linker` means the Linker started the trace.
  `client` means a call chose it with a `traceparent` naming a trace other than its task's trace.
  `maker` means a maker chose it through `TRACEPARENT` in a task's environment.
  This value propagates down with the trace: a task inherits the value from the ask or call that started it, so `linker` appears only when neither a client nor a maker above chose the trace.
  A task whose own environment specifies a trace gets `maker`, and a call from the root without `traceparent` gets `linker`.
  Therefore, a task can place a `system` span in another path's trace under a span of that path: that span carries the task's own path and `client`, as do all spans of any task started by that call.
  The value says nothing about the parent span: a call carrying `traceparent` chooses its parent even within its own task's trace, where it keeps the task's value.
  Consequently, tasks sharing a trace (such as a task and tasks it started) can each place a span with `linker` under a span from another path in that trace.
  Because a span does not record whether its call carried a `traceparent`, readers cannot distinguish a caller-chosen parent from a Linker-assigned parent.
  A span for a task whose record has a trace but no recorded `sealab.trace_by` value omits `sealab.trace_by`.

  A span without an error status does not mean the call succeeded: response codes below 500, such as 404, do not mark the span as an error.
  For a refused ask, `Trace` sets `error` all the same ("The read service").
- The Linker's export carries the caller's path, and `CONNECT` identifies the Linker as the speaker.
  The telemetry service then sets `sealab.speaker` to `system` on the export and stores the span with that speaker.
  Callers cannot set this attribute themselves: the service takes the speaker only from `CONNECT`.
- Asks and calls never wait for the telemetry service.
  The Linker queues at most 256 pending spans, sends at most 64 per export, and gives each export a 5-second timeout.
  One path in a batch can produce two exports (start records and spans), so a hung telemetry service can block the sender for up to 10 seconds for that path.
  The Linker drops any span that does not fit in the queue, fails to export, or is still queued when the Linker stops.
  It logs a `spans dropped` line with the count at most once per minute and once more when stopping; that count includes dropped task start records.
  The call's log line is the authoritative record, and spans are best effort.
  If a connection's `sealab.connection` span is lost, `Usage` and `Calls` do not include calls made over that connection.
- Export failures never crash the Linker: if an export panics, the Linker treats it as a failed export and logs `an export of spans panicked` with a stack trace at most once per minute.
  That same log message is used if exporting start records panics.

Every realm that asks for a connection writes to the store even without a telemetry bind, because the Linker sends one span per ask.
Those exports and rows count against the shared limits across all paths ("The store").
The 256-span queue is also shared across all callers, so a task making asks faster than the telemetry service can accept them causes spans from other realms to drop.
There is no per-path limit on exports, rows, or queue usage (`docs/notes/open.md`, "Telemetry").

When a task ends, the Linker sends one additional span: the span of the task's life.

- Its name is `sealab.task`, and it carries the task's path rather than the path of the caller that started the task.
  This ensures a reader of the task's path sees a span above every span the task produces.
- It belongs to the task's trace.
  Its parent is the Linker's span for the `Run` or `Spawn` that started the task, which carries the caller's path.
  If the task's environment specifies a trace context in `TRACEPARENT`, its parent is the span the maker specified.
- The task's calls without `traceparent` appear under this span (except calls on a connection whose ask carried a `Traceparent`), as do programs in the task that read `TRACEPARENT`, whether or not a maker set that variable (see `docs/reference/realms.md`, "A realm's environment").
  Tasks started by `Run` and `Spawn` therefore share one structure: the call span, then the span of the task's life, then the work the task performed.
  The `Run` ask span ends once the task has started, and the `Spawn` call span ends when it responds; in both cases, the task continues running afterward.
- The span starts when the Linker accepts the task and ends when the Linker learns the task ended, which can be after a `Run` connection closes.
  If a task ended while no Linker was running, the next Linker emits its span on startup using that startup time as the end time.
- Its attributes are `sealab.task.state`, `process.exit.code` (when the Runner reports an exit status), `sealab.task.reason` (when present), `sealab.task.label` (when the task has a label), `sealab.realm.name` (when the task is in a realm), `sealab.trace_by`, and `error.type` (when the span reports an error).
  `sealab.realm.name` is the last part of the task's realm name, such as `viewnear` for `sealab/views/viewnear`; a task started by another task without naming a realm runs in that parent task's realm.
  The Linker sets this attribute on both the start record and the end span for every end state, because removing the task or its realm removes them from `List`.
  No signal includes the name of any realm above the task's realm: a task can read its own telemetry without learning anything about realms above it.

  `process.exit.code` and `error.type` are names from OpenTelemetry's conventions; `error.type` is `lost` if the Runner lost the task, and `failed` otherwise.
  The state, exit status, and reason match `Show`: states are `exited`, `failed`, `stopped`, or `removed`, and the reason is `lost` when the Runner no longer has the task.
  A task ended by `Stop`, or ended along with the task that started it, has state `stopped` and no exit status because the span is created before the stop completes.
  Calling `Remove` on a task that has already ended reports the end state from the Runner, even if the Linker had not yet learned of it.
  A task still running when its realm or parent task is removed gets state `removed`.
  Because removing a realm or parent task does not query the Runner about each task, a task that ended just before removal (before the Linker learned of it) also gets `removed`.
- The span reports an error when the task failed or the Runner lost it.
  The exit status alone does not determine error status: the Runner reports `failed` for a nonzero exit status, whereas a stopped task can report its signal's exit status, such as 143, without an error.
  Therefore, this span does not follow OpenTelemetry's convention for command-line programs, which sets `error.type` for every nonzero exit status.
- Because a span arrives only when it ends, the store keeps the task's start record in place of the span of the task's life while the task is running: `Trace` returns it as an open span with no duration, giving child spans a parent.
  This span shares the Linker's span queue: if the queue is full or the service rejects the export, the span is lost, and child spans still reference its ID as their parent.
  The same happens at an external receiver that never receives the Linker's exports, such as one a task exports to directly: the task's spans reference the span of its life (which that receiver never sees) rather than the maker's `TRACEPARENT` span, though the trace ID still connects them to the maker's trace.
- The Linker reports a task's start as a single OTLP log record sent to `Logs` when the task starts, rather than sending the span twice (`docs/notes/observability.md`, "A span is work that has ended").
  The log record uses the task's path, the same resource and scope as the Linker's spans, the event name `sealab.task.started`, the span's start time, and the trace ID and span ID of the span of the task's life.
  Its attributes include `sealab.task.label` (when the task has a label), `sealab.realm.name` (when the task is in a realm), `sealab.trace_by`, and `sealab.parent_span_id` (carrying the parent of the span of the task's life, because a log record has no parent span field).

  A reader that sees the start record without an end span knows the task started and has no recorded end: the task may still be running, or the end span may have been lost.
  Check `List` to determine whether the task is still running.
  `Follow` delivers the log record, and the store creates an open span row from it that `Trace` returns (see "The store").

  The Linker emits a start record for every task whose record has a valid trace and span ID for its life whenever `--telemetry` is set when the task starts; a held task or a task whose end span was not sent can have a start record with no end span.
  A task started while telemetry did not respond has no start record, and a Linker restoring a task does not emit a start record for it.
  A task can emit a log record with the same event name and IDs at its own path; the resource's `sealab.speaker` attribute (`task` or `system`) distinguishes the two.
  Start records pass through the same queue as spans and are dropped under the same conditions.
  If a task ends immediately as it starts, its end span can be sent before its start record, because the Linker creates the record when registering the task and sends it after releasing its lock.
- These tasks do not get a span of their life:
  - A task that failed to start because the Runner refused it, an ancestor disappeared during startup, or the Linker stopped during startup.
    The Linker's `Run` or `Spawn` span reports the failure.
    In the second and third cases, the Runner did start the task and the Linker served its socket for that time: a program in the task read a `TRACEPARENT` naming the span of the task's life, and a call from the task has a span under it.
    Those spans reference a parent that has no row.
  - A task whose record does not have a valid span ID.
    Its calls appear under the span of the call that started it.
  - A task that the Linker holds: the Linker no longer serves it and does not learn when it ends.
    The Linker holds a task when its record and the Runner disagree on its parent, or at startup when its record does not parse, cannot be restored, or names a parent with no record.
    Any task running below a held task or realm is removed, and its span reports `removed`.
  - A task whose end or removal the Linker recorded before stopping, before it could send the span.
    The record of the end, or of the intent to remove, is the only marker that the span was sent.
- Two cases produce an inaccurate or duplicate span:
  - If the Linker stops after writing a task's initial record and before the Runner starts the task, only the record remains.
    The next Linker cannot distinguish that task from one the Runner lost, so it emits an error span with state `stopped` and reason `lost` for a task that never ran.
  - If writing the end record fails, the Linker still sends the span, and the next Linker (finding no end in the record) sends it again with its own time as the end.
    The telemetry service keeps only the first span row, but stores both exports.

## The store

The store is the SQLite database `telemetry.db` in `--state`, along with SQLite's two companion files, each with mode 0600.
The database stores its schema version as a number (currently 8), and the service opens only a database matching its own version.
There is no migration between versions: the service exits at startup with a line naming the file, and the operator moves the three files aside.
If a database of this version lacks the connection-records table, the service creates it on open and populates it from the newest connection spans in the database.
The store has two layers with separate retention rules: the exports, and the rows extracted from them (model calls, pending calls, spans, and server spans).
Connection records are separate from both layers and have their own retention rule.

- **The exports.** Each export is stored whole as one row with its path, its signal, the time the service received it, and a sequence number.
  Sequence numbers are never reused, even across restarts, and serve as the read service's cursor.
  The service keeps exports up to `--max-bytes` (the sum of their byte sizes) and removes the oldest exports above that limit.
  It never removes the newest export, so a single export exceeding the entire limit is kept by itself.
  The database file is larger than `--max-bytes` because of its own overhead and the second layer.
- **The model calls.** Each model call is one row containing its path, timestamp, model, token counts by kind, and trace ID.
  The row has no cost and no request ID.
  The service creates a row from a server's span that links to a connection span, or from a `system` span, using the facts on the span (`docs/reference/inference.md`, "The count of tokens").

  A connection span is a `sealab.connection` span from the speaker `system` for a connection that a caller asks for.
  It is the Linker's record of a `sealab.olix0r.net/connect/v1` ask, with the attributes `url.path`, `error.message`, `sealab.service`, `sealab.host_service`, `sealab.server.path`, `sealab.connection.id`, `sealab.caller_label`, and `http.response.status_code`.
  The Linker sends it after answering the ask, including when it refuses the ask.
  The span ends at that response, while the connection continues.
  The Linker does not emit `sealab.connection.started` log records.
  A store may still contain ones written by the v0.1.0-rc.4 Linker, whose spans ended with the connection, and every connection rule in this document applies to them too.

  A `system` span counts as a model call if it sets `gen_ai.response.model` or any of the four keys `gen_ai.usage.input_tokens`, `gen_ai.usage.cache_read.input_tokens`, `gen_ai.usage.cache_write.input_tokens`, and `gen_ai.usage.output_tokens`.
  The only exception is a span from the host's socket with a link carrying the `sealab.connection` attribute, which follows the server-span rule below instead.
  Model calls are deduplicated per span by speaker, sending path, trace ID as sent, and span ID.
  Therefore, a task span reusing a Linker span's IDs does not affect the Linker's call.
  A duplicate span with the same key does not add a second row or change any totals, so a retrying sender is counted once.
  The store keeps each call's key in the `counted` table, and those keys are evicted with the call row under the row limit.
  The call's time is the span's start time.
  A token count is recorded when it is an integer from 0 to 2^40; otherwise it is treated as unset and stored as NULL.
  The row's input count is the reported input minus reported cache read and cache write, clamped to at least 0.

  A `task` span with one of those keys counts as a model call for path C when all of the following conditions are met: it has a link with the `sealab.connection` attribute naming the Linker's connection span in C, the store has that connection's record, the record names the path that sent the export and states no status but 101, and the span starts at or after the Linker's span started.
  The Linker span's end time imposes no upper bound, because that span ends at the ask response while the connection continues.
  The service inspects only the first link carrying that attribute.
  The span's parent does not qualify: a span whose parent is the Linker's connection span, without that link, is not counted.
  The Linker's connection span establishes who called and who served, while the server reports how much and how often: a server can report any number of calls and any amounts for a caller whose connection it accepted, at any later time, because the store does not track when connections end.
  A task that serves a name and calls it counts for itself.

  A server's span can arrive before the Linker's connection record.
  If the store does not yet have a record for the linked span, the service keeps the call pending and counts it under the same rule once the record arrives.
  Each pending call is a row whose size counts toward the row limit.
  A call whose connection record was evicted under the connection-record limit counts for no path.
  The same server-span rule applies to a span from the host's socket at path `/` with a `sealab.connection` link: its speaker is `system`, and it counts for the connection's caller or for no path.
  Because a connection record names the serving task and no server has path `/`, that span counts for no path.
  All other `task` spans, as well as harness records such as Claude Code's `api_request` event, do not produce model calls.
  Model call rows survive after their export is evicted, until they are evicted under the row limit.
- **The spans.** Each span is one row containing its path, trace ID, span ID, parent span ID, name, start time, duration, error flag, and linked span IDs.
  The service extracts spans from OTLP trace exports.
  A span belongs to a trace only when its trace ID and span ID are non-zero 32-digit and 16-digit hexadecimal strings, as OTLP writes them in JSON; otherwise it does not belong to a trace.
  Span rows do not store events, and for each link they store only the trace ID and span ID; names are truncated to 256 bytes.

  A row stores facts for `system` spans and for server spans with a marked link as `key=value` pairs: the first 16 attributes (in span order) whose key and value follow the call-fact rules (`service.ValidFact`).
  Attributes that break a rule are not facts, and a row stores at most one fact per key.
  In addition to those, a `system` `sealab.connection` span stores one value each for the server's path (at most 256 bytes), the caller's name, the root's name, the status, the asked path (at most 1024 bytes), and the reason of a refusal (at most 512 bytes).
  The column writes each `%`, `,` and `=` of the last two as three bytes, and the row's size counts the bytes as written.
  Among other attributes, a `system` span row keeps the `sealab.trace_by` value.
  The span of a task's life has no facts: its `process.exit.code` and `error.type` come from the Linker, not from a service.
  For a `system` span of a task's life (open or ended), the row stores two additional values: the task's label from `sealab.task.label` and its realm's name from `sealab.realm.name`.
  Any value that does not match a realm name part (`runner.ValidNamePart`) is dropped while the row is kept.
  The row stores them in its `facts` column (which otherwise contains no facts for that span) as `label=...` and `realm_name=...` pairs, each when present.
  When the ended span replaces an open row, it refreshes both values from its own attributes.
  If a task sends a span or record with the same name, IDs, and attributes, the store ignores both values because it reads them only from the speaker `system`.

  A row keeps the first 16 links with valid non-zero 32-digit and 16-digit hexadecimal IDs; links with invalid IDs are dropped without counting toward the limit, and links after the sixteenth are dropped with no count and no mark in `Trace`.
  A link lets a span reference a trace it does not belong to, much as a consumer references a message it handles.

  A span's identity is its trace ID, span ID, path, and speaker: if an export arrives twice, each span is stored once from the first export.
  If a server span was moved to a task's trace on first arrival and arrives again after the Linker's connection record, the second copy stays in its own trace, resulting in one `span` row in each trace and one model call row.
  The one exception to first-export precedence is an open row created from a task or connection start record.
  The service creates an open row only from a `system` log record with event name `sealab.task.started` or `sealab.connection.started` and valid IDs: it produces a span named `sealab.task` or `sealab.connection` starting at the record's timestamp, with parent `sealab.parent_span_id`, the `sealab.trace_by` value, no duration, and no error.
  When the matching ended span arrives, it replaces the open row with its end data; an open row arriving after its span is ignored.
  A task's log record never creates a row, and including the speaker in the span identity prevents a task's span from overwriting the system's open row.
  An open row stays open permanently if its ended span never arrives (because the Linker dropped it or stopped before sending it); for a task, `List` tells you whether it is still running.
  Replacing an open row preserves its position in `Trace` order because the Linker's span starts at the record's timestamp; if a span has a different start time, it moves in the order, and a reader paginating `Trace` in parts whose cursor sits between the two positions may see the span twice or miss it.

  Span rows survive after their export is evicted, until they are evicted under the row limit.
  One million spans with 26-byte names and no links use 263 MiB of the database including its two indexes; links can add up to 799 bytes per row.
- **The spans of servers.** The `served` table stores each server span that counts for its connection's caller under the rule in "The model calls", whether or not the span includes model call facts.
  Each row stores the caller, the name under which the caller has the service, the root's name for it, and the trace ID as originally sent (so the span stays in the call's trace even if the intake moved it).
  It also stores response details using OpenTelemetry attribute names: `http.response.status_code` (100 to 599), `http.request.body.size`, and `http.response.body.size` (each a byte count).
  Other values are omitted.
  `Usage` does not read any of those fields.
  A span that arrives before the Linker's connection record waits in the table without a caller until the record assigns one or removes the row.
  Once attributed to a caller, a span stays with that caller even after its connection record is evicted.
  Rows are keyed uniquely by speaker, sending path, trace ID as sent, and span ID.
  `Trace`, `Calls`, and `Follow` read this table, and its rows are evicted along with the other rows of their export.
- **The records of connections.** The `connection` table stores the Linker's record of each connection: its span IDs, caller path, start time, and the server's path and names.
  The server-span rule reads this table, while the connection span itself is also stored in `span` like any other span for `Trace` and `Follow`.
  Only the speaker `system` writes to this table, and refused asks write nothing because they do not create a connection.
  `--max-rows-bytes` does not count this table.
  A record holds the server's path and the two names, and none of the other values of the span.
  It stores at most 65,536 records (the constant `maxConnections` in `internal/telemetry/store.go`).
  A maximum-size record uses about 1270 bytes on disk, so the table and its two indexes use at most about 80 MiB.
  A record counts as used when the service inserts it and again whenever the service accepts a server span attributed to that connection.
  When the table exceeds the limit, the least recently used (LRU) record is evicted first (ordered by the sequence number of the last export that used it), within the transaction of the export adding a new record.
  A call whose connection record was evicted counts for no path even if the connection is still open: it waits like a call with no record until its row is evicted.
- **The bound of the rows.** Model calls, pending calls, spans, and server spans share one store-wide limit, `--max-rows-bytes`, which defaults to 1 GiB (`internal/telemetry/rows.go`).
  A row's counted size is the byte length of its text (counted once for the table and once for each index that includes it) plus a fixed overhead for its numeric fields and index entries: 30 bytes for a `counted` row and 100 bytes for any other row.
  This tracks actual file usage closely: in a new store, it is within 10% for spans and model calls on both short paths and 145-byte paths (the maximum depth of a realm path); after repeated trims and inserts, an ID-only span at a 145-byte path uses about 11.5% more disk space than its counted size.
  The `arrival` table (one entry per export that produced rows, about 21 bytes per export) is not included in this count.

  When rows exceed the limit, the service evicts rows from the oldest exports first by sequence number, regardless of path, row kind, or sender-reported timestamp.
  Eviction removes whole exports' rows down to the limit within the transaction of the export that exceeded it, and never removes the triggering export's own rows (so a single export exceeding the entire limit is kept by itself).
  Each export above the limit therefore frees roughly as much space as it adds, and eviction work does not grow with the number of paths.
  If the operator lowers `--max-rows-bytes`, the next export removes the entire excess in one transaction during that export's call; if the call ends first, that export fails and the next export tries again.
  `TestMeasureTheWorstExport` measures the worst-case export when run with `SEALAB_MEASURE=1`.

  An open row counts like any other row and is evicted with its export's rows; when the ended span replaces it, the row moves to the ended span's export.
  If a running task's open row is evicted, `Trace` lacks the span of the task's life until the task ends, and the task's spans reference a parent absent from the response.
  `Usage`, `Trace`, and `Calls` report in `rows_after` the arrival time (by the service's clock) of the latest export whose rows were evicted, indicating that rows from exports received up to that time may be gone.
  That timestamp is recorded when the service accepts the export, before it waits to be stamped, so an export with an earlier timestamp can be stored after an evicted export and survive.
  This shared limit has two trade-offs: `Usage` loses calls from evicted exports, and a noisy sender shortens retention for every path.
  Row eviction never removes connection records, so calls on a connection continue to be counted even after the connection's span row is evicted.

Killing the service does not lose any export it has already answered.
Because the service syncs at checkpoints rather than on every commit, a power loss can lose the most recent exports.

On the host, you can inspect the database while the service is running using `sqlite3 -readonly DIR/telemetry.db` and SQLite's JSON functions on the `body` column of the `export` table.
This is a way to debug, not an interface: the tables can change without notice.

## The read service

The read service declares the protocol `sealab.olix0r.net/telemetry/v1` (the constant `telemetry.ReadProtocol`) and serves four endpoints.
A caller can read only its own path and paths below it.
Every path in requests and responses is relative to the caller's path: `/` is the caller itself, and `/k3v9x2ma` is the caller's realm or task with that ID.
Callers therefore do not learn any IDs above themselves, while the root reads every path from the root.
A task's own path has nothing below it, because any realm a task creates sits below the task's realm.
A task that has the read service's name can read only what it sent itself, and only the root can read a whole tree.
Running `sealab service call` on the host reads as the root, as the examples below do.
For the causes of `invalid_argument`, run `sealab service describe /sys/telemetry/read/ENDPOINT`.

- **`Usage`** returns model-call totals for a path and all paths below it.
  Its input accepts optional `path`, `since`, `until`, and `after` fields; `since` and `until` are RFC 3339 timestamps, and `until` is exclusive (the first instant after the window).
  Its response contains `rows` (one per path and model, in that order, with `calls`, `uncounted_calls`, `input_tokens`, `output_tokens`, `cache_read_tokens`, `cache_write_tokens`, `first`, and `last`) and `cursor` (marking how far the service counted).
  Each response contains at most 1000 rows; if more rows exist, the response includes `more`, and calling again with the same input and that value as `after` returns the next part.

  Every part counts calls up to the first part's cursor and returns that same cursor, regardless of what the service received between parts.
  A later part omits calls whose rows were evicted under the row limit after the first part, so multiple parts sum a single store state only when no rows were evicted between them; each part returns `rows_after`, which advances if eviction occurred.
  `rows_after` is present whenever rows were evicted: it gives the arrival time (by the service's clock) of the latest export whose rows were evicted, so calls from exports received up to that time may be gone ("The store").

  `Usage` sums the model call rows described in "The store" and does not report cost.
  `uncounted_calls` counts calls in a row that do not report an input or output token count, and `calls` includes them as well; cache kinds are excluded from `uncounted_calls` because Anthropic reports null for cache fields and llama.cpp does not report cache writes.
  A token count above 2^40 in one call is ignored, and a total exceeding the maximum 64-bit integer stays at that maximum.
  Totals above 2^53 are approximate rather than exact because the service sums counts as floating-point numbers.
  ```
  sealab service call /sys/telemetry/read/Usage '{"since":"2026-12-14T00:00:00Z"}'
  ```
- **`Trace`** returns the spans of one trace that the caller can read.
  Its input requires `trace_id` (32 hexadecimal digits) and accepts optional `path` and `cursor` fields.
  Its response contains `spans` ordered by start time, each with `speaker`, `path`, `span_id`, `parent_span_id`, `name`, `start`, `duration_ns`, `error`, `trace_by`, `facts`, `label`, `realm_name`, `links`, and `open`.
  All fields except `speaker`, `path`, `span_id`, `name`, `start`, and `duration_ns` are omitted when empty.
  `open` is true for an open row created from a task or connection start record, before the ended span arrives, with `duration_ns` set to 0 (see "The store").
  `rows_after` is present whenever rows were evicted under the row limit, giving the arrival time of the latest export whose rows were evicted; spans from exports received up to that time may be gone, and a span that arrived twice is evicted with its first export.

  For a `system` `sealab.connection` span, `facts` holds these, each when the store has it:
  `url.path`, the path that the client asked for;
  `sealab.service`, the name by which the caller has the service;
  `sealab.host_service`, the root's name of it;
  `http.response.status_code`;
  `error.message`, the reason of a refusal;
  and `sealab.server.path`, the server's path.
  `Trace` returns `sealab.server.path` only when it is at or below the reader's own path, and relative to that path; the `path` of the request does not change this.
  `error` is true for a refused ask, also with a status below 500.
  A span of an older Linker has no `url.path` and no `error.message`.
  A row that an older service stored has no status 101.
  `facts` contains the facts reported by the call's service: on a `system` span as that span reports them, and on a server span attributed to its connection's caller as the server wrote them; it is omitted on all other `task` spans, on the span of a task's life, and on any span with no facts.
  A span named `sealab.connection` from another speaker than `system` has no `facts`.
  `label` and `realm_name` appear only on a `system` span of a task's life (see "The store").
  `links` lists the `trace_id` and `span_id` of each linked span, first those chosen by the sender in sender order, then the link added by the intake if the span was moved (see "The intake").
  It is omitted when the span has no links.
  `Trace` does not return spans from another trace that link to the trace being read.

  `trace_by` appears only on `system` spans and indicates who chose the trace: `linker`, `client`, or `maker` (see "The Linker's spans").
  Because the service keeps this value only from `system` exports, a task setting it on its own span has no effect; at the root, a caller on the host's socket has speaker `system` and can set it.
  `speaker` identifies who reported the span: `task` for a span sent by a program at that path, and `system` for a span reported by the Linker for an ask, a call, or a task's life.
  Only part of a `system` span is the system's word: "The Linker's spans" explains which fields the caller chooses.
  At the root of the host, a caller on the host's socket also reports with speaker `system`.

  The response also includes each server span attributed to a connection from a path the caller can read (see "The store").
  If the requested `path` includes the server's path, the response returns the span with speaker `task` at the server's path.
  Otherwise, it returns the span with speaker `server` and the path that made the connection, and that span does not name the server's path; the connection's own span gives it in `sealab.server.path` when the caller can read that path.
  A trace with no spans the caller can read returns an empty list, the same as an unknown trace.

  Because senders choose their own span IDs, two paths (or a task and the system at one path) can emit the same `span_id` in one trace, and the response returns each of them: a span is identified by its path, speaker, and `span_id` together.
  A reader building a tree should key spans by all three fields and treat a parent in another path as the sender's word.
  Each response contains at most 1000 spans; if more spans exist, it includes `cursor` to fetch the next part.
  Reading one part of a 200,000-span trace in a one-million-span store took 1 ms.
  Each part scans the trace's spans in order and skips any from paths the caller cannot read, so skipped spans still incur scan cost: a sender writing many spans into a trace slows down a reader who can read few of them.

  A task's trace is the trace of the call that started it, or the trace named in `TRACEPARENT` from the task's own `env` or its realm's environment; `sealab task show` prints its ID.
  A `system` span named `sealab.task` is the span of a task's life: it appears as an open span from the Linker's start record and is replaced by the ended span when the task ends ("The Linker's spans").
  The trace contains the session's spans, the Linker's spans for asks and calls from the task that carried no trace context of their own, the servers' spans for those calls, and the corresponding spans for each task started by those calls:
  ```
  sealab service call /sys/telemetry/read/Trace '{"trace_id":"cdf9b9efdaedd503b946077fc4b15db7"}'
  ```
  The top span of a session names the Linker's `Spawn` or `Run` span as its parent, and the response includes that span (with speaker `system`) when the caller can read the starting caller's path (see "The Linker's spans").
- **`Calls`** returns the newest calls reported by connection servers for a service that a path and the paths below it have.
  Its input requires `service` (the name under which the callers have the service) and accepts an optional `path`.
  Omit the leading `/` in `service`: use `svc/anthropic` for the root's `/svc/anthropic`, and `s/messages` for a realm that has it at `/s/messages`.
  When a caller at the root requests path `/`, `service` is matched against the root's service name (as in `sealab.host_service`), returning every caller's calls regardless of the name each caller uses; for any other caller or path, it matches the name under which the callers have the service.
  Its response contains `calls` (oldest first, at most 1000) and `rows_after` (as in `Trace`).
  Each call has `path` (the path that made the connection), `service`, `endpoint`, `trace_id`, `span_id`, `start`, `duration_ns`, `error` (omitted when false), and `status`, `bytes_up`, and `bytes_down` (each omitted when absent from the server's span).
  `endpoint` is the part of the server span's name after its last `/`.
  `status`, `bytes_up`, and `bytes_down` are the server's word: its reported response status and the request and response body sizes in bytes.
  Because the Linker's connection span ends at the ask response while the connection continues, the response includes every call starting at or after the connection span's start time ("The store").
  A call arriving after its connection record was evicted is not included.
  ```
  sealab service call /sys/telemetry/read/Calls '{"service":"svc/anthropic"}'
  ```
- **`Follow`** streams exports after a cursor as they arrive until the caller ends the call, or, with `once`, until it has returned what the service had when the call began.
  Its request body is a JSON object with optional fields `path`, `signals` (a list of `traces`, `metrics`, and `logs`), `cursor`, `last`, and `once`.

  `last` is an integer from 1 to 10,000.
  With `last` set to N, the stream starts at the Nth newest matching export (at or below `path` and matching `signals`) present when the call starts, returns those N exports in cursor order, and then streams new exports as without `last`.
  If fewer than N matching exports exist, it starts with the oldest.
  The service locates the start from export sequence numbers without reading any exports.
  Like a reader with no cursor, a reader using `last` does not receive a `gone` line for exports removed before its first read.
  Any other value of `last`, or combining `last` with `cursor`, returns `invalid_argument`.
  With neither `cursor` nor `last`, the stream starts with the oldest export kept by the service.
  Passing the cursor from `Usage` returns every export not yet included in those totals.

  `once` is a boolean that defaults to false.
  When `once` is true, the response returns every matching export the service had when the call began, in cursor order, and then ends cleanly: the reader sees the end of the stream with no error.
  If no matching exports exist, the response ends cleanly with no exports.
  If the service stops mid-stream, the connection breaks instead of ending cleanly.
  An export arriving while the response is underway may or may not be included, and never keeps the stream going: a path receiving exports faster than the reader consumes them still ends.
  `once` works with `path`, `signals`, `last`, and `cursor`; calling again with the last line's cursor returns what arrived since.
  `gone` lines and slow readers overtaken by old-export eviction behave the same as without `once`.
  A `once` call does not wait for new exports and never sends empty objects.
  ```
  sealab service call /sys/telemetry/read/Follow '{"once":true,"last":20,"signals":["traces"]}'
  ```

  A path's exports include exports sent by that path and paths below it, as well as exports from a server at another path that contain a call on one of their connections.
  For a server export from another path, the `export` field contains a synthesized payload built from the stored rows: only the spans attributed to those callers, with one resource per caller and service name setting `sealab.path` to the caller, `sealab.speaker` to `server`, and `service.name` to the name under which the caller has the server.
  Each span includes what `Trace` returns for it, its facts, and its response status and byte counts.
  The line's `path` field is the first caller's path.
  If the synthesized payload would exceed the line size limit, it includes only the first spans that fit without reporting a count of the others; `Trace` returns all of them.
  A span that waits for the record of its connection is in no such form: a reader whose cursor passed its export before that span came does not get it, and `Usage`, `Trace` and `Calls` do.
  A synthesized server line never gets its own `gone` line when the server's export is evicted.

  The response is a stream of newline-delimited JSON objects with content type `application/x-ndjson`.
  Each line is at most 2 MiB.
  - A line with `export` carries one export: `export` (the whole export, or the synthesized form above for a server at another path), `path`, `signal`, `at` (the time the service received it), and `cursor` (which continues after the line).
    Below its resources, an export sent by a queried path appears as its sender wrote it, except for the intake's changes (see "The intake").
    The intake removes `sealab.server.path` from `system` exports, moves spans and log records into the task's trace, and drops unknown protobuf fields.
    A span sent by a task can include `sealab.trace_by`, which is the Linker's word only in an export whose resource has `sealab.speaker` set to `system`.
  - A line with only `gone` indicates that exports for the caller's path are no longer kept, at the point in the stream where they belonged (after the cursor or between two delivered exports).
    Each contiguous gap of evicted exports produces one `gone` line with no count.
    A reader with no cursor does not receive a `gone` line for exports evicted before its first read.
    `gone` tracks evictions across all signals for the path regardless of `signals`, so a reader filtering for one signal can receive a `gone` line when only exports of another signal were evicted.
    Evicting another path's exports does not produce a `gone` line.
    Cursors themselves count exports across the whole host (`docs/notes/open.md`, "Telemetry").
  - An empty object indicates the call is still alive.
    It arrives once per minute when nothing else does.
  - A line with `error` ends the response.

## The record

The service writes one log line to standard error for each call containing `realm` (the caller's path), `signal`, `status`, `records` (the count of spans, log records, or data points in the export), `bytes_up`, `duration`, and `error`.
When `--forward-socket` is set, the line also includes `forwarded` (the downstream receiver's status, or 0) and `forward_error`.
It includes `trace_id` and `parent_span_id` when the call arrived with one valid `traceparent`, just as the inference service's log line does.
Read service calls do not produce their own log lines.
The Linker's `connection` log line for an ask records who requested the read service (`docs/realm-contract.md`, "What the Linker does").
A read that fails at the store logs one line (`usage`, `trace`, `calls`, or `follow`) with the error.

## What the service does not do

- It answers queries only through the four read service endpoints and has no query language.
- It stores both copies if a client sends the same export twice, while counting a duplicate span as one call.
- It limits concurrent intake calls per path and across all paths, rejecting excess calls with `unavailable`, but places no per-realm limit on stored exports.
  It allows at most 8 concurrent intake exports per path, 64 across all paths, and 8 more for the speaker `system`, waiting at most 30 seconds for each export body.
  It also limits concurrent read service calls to 32 per path and 128 across all paths, rejecting excess calls with `unavailable`; a `Follow` call counts toward this limit until it ends.
  The root has 64 reserved slots of its own for read calls, and its connections have separate slots from all other callers.
  The service waits at most 30 seconds to read a request body or write a response, and closes a `Follow` call if a write waits 1 minute for the reader or if the client does not read any bytes from its HTTP/2 connection for 30 seconds.
  Service descriptions, intake responses, and rejections from either service also have a 30-second write timeout.
- It has no per-path row limit: one shared limit covers all paths, so a noisy sender evicts other paths' rows and causes `Usage` to forget their calls (`docs/notes/open.md`, "Telemetry").
  It does not keep totals for calls whose rows were evicted.
  Individual row fields are bounded: a fact value is at most 128 bytes, and a span name is at most 256 bytes.
- It has no per-path limit on connection records: one shared limit covers all paths.
  A path that asks for 65,536 connections evicts every other path's connection records, so subsequent calls on those connections count for no path until their callers ask again.
- It does not shrink the database file when exports are evicted; it reuses the freed space.
- It does not accept gRPC or compressed request bodies.
- It waits for forwarding to complete before responding: a task's intake call waits up to 5 seconds for the downstream receiver.
- It does not buffer exports in memory when a downstream receiver is down, and never retries failed forwards.
- It does not record realm names or task labels anywhere except on the span and start record of a task's life.
  The Linker's connection and call spans also record service names.
  A connection span also records the ask's `Sealab-Caller-Label` when present.
  No signal names any realm above the task's realm.
