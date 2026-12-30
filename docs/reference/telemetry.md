# The telemetry service

The telemetry service is a service of the host that takes the Linker's spans, the servers' spans of their calls and the telemetry of a realm's tasks, and answers a reader from what it took.
One process hosts two services, each with its own name and its own socket: the intake, which takes, and the read service, which answers.
The intake has the name `sealab.telemetry.write` in the host's directory of services, which is the system's: the Linker finds it by that name, and sends its spans to that name alone.
The read service has the name `sealab.telemetry.read` there, which is the system's too: the Linker sends it no span, and a view finds it by the path `/telemetry/read` or else by that name, and checks its protocol (see `command-line.md`).
The Linker reads the description of the read service at its start, or when the service first answers, and logs a warning when it has no endpoint `Calls`: such a telemetry service is older than the Linker, and a call of that endpoint fails.
The root holds the two at the paths `/telemetry/write` and `/telemetry/read`, and a realm binds those paths (`docs/realm-contract.md`, "The system's paths").
No other service of the host has a name that starts with `sealab`.
A server records each call that it serves in a span of its own, with the facts of the call (`docs/reference/connect.md`, "Records").
A realm's maker binds each name apart, so a realm that sends does not read unless it also holds the read service's name.
`docs/notes/observability.md` gives the reasons for its form.
`views.md` says what a person at a terminal sees of what the service holds, in `sealab top` and `sealab view`.

`sealab host install` installs it, and `--no-telemetry` leaves it out.
For an install by hand, "The image and the unit" gives the commands.
An install with Nix has it by default, from the same unit (`docs/reference/install.md`, "Install with Nix").
A program in a task reaches the intake through the proxy, which serves the address of OTLP over HTTP in a realm that holds the service (see `docs/reference/agents.md`, "The proxy").

Claude Code exports with these variables, which a realm's maker gives in the realm's environment: `CLAUDE_CODE_ENABLE_TELEMETRY=1`, `OTEL_TRACES_EXPORTER=otlp`, `OTEL_METRICS_EXPORTER=otlp`, `OTEL_LOGS_EXPORTER=otlp` and `OTEL_EXPORTER_OTLP_PROTOCOL=http/json` or `http/protobuf`; its spans need `CLAUDE_CODE_ENHANCED_TELEMETRY_BETA=1` too.
With `CLAUDE_CODE_PROPAGATE_TRACEPARENT=1`, the server's span of a model call is below Claude Code's own span of that call, and a task that a command of the Bash tool starts is below that tool; without it, both are below the task, beside its turns.
It then sends to `127.0.0.1:4318`, the default address of an exporter.
It sends a span for each prompt, each model call and each tool call, a log record for each step, and its counts of tokens and of cost as metrics.
`OTEL_LOG_USER_PROMPTS=1` adds the text of a prompt, and `OTEL_LOG_TOOL_CONTENT=1` adds what a tool gives.
`CLAUDE_CODE_OTEL_CONTENT_MAX_LENGTH=4096` cuts each output of a tool at 4,096 characters.
Set it with the content: outputs that are whole can make an export larger than the service takes, and the service refuses that export whole.

The Antigravity CLI `agy` sends to the same address, with `ANTIGRAVITY_OTEL_ENABLED=true` in the realm's environment (see `agents.md`, "The Antigravity CLI").
`agy` reads no trace context, and each of its spans starts a trace of its own; the intake puts them in the task's trace (see "The intake"), with a link to the place that each came from.

The command is `sealab-svc-telemetry --name SERVICE --socket PATH --state DIR [--read-name SERVICE] [--forward-socket PATH] [--max-bytes 536870912] [--max-rows-bytes 1073741824]`.
`--max-bytes` bounds the exports, and `--max-rows-bytes` the rows that the service reads out of them ("The store").
Without `--read-name` it serves the intake alone.
With `--read-name`, the read service's socket is where the Linker finds a service of that name: in the directory of the name, beside the directory of `--socket`, under the file name of `--socket`.
The command ends at its start when that directory is absent, and names it.

## The build

The binary is the one binary of sealab that needs cgo: its store is SQLite, through `github.com/mattn/go-sqlite3`.
It reads protobuf through `google.golang.org/protobuf` and the packages of `go.opentelemetry.io/proto/otlp` that hold the messages of the data, and no package below `collector/`, which import gRPC: `go list -deps ./cmd/sealab-svc-telemetry` names no package of gRPC.
`go.mod` requires the three modules, so the module cache of the build context of the image for the work holds them (see `docs/reference/agents.md`, "The image for the work"), and the operator fetches nothing more by hand.
A binary built with `CGO_ENABLED=0` holds none of the three, as `internal/telemetry` holds no file without cgo.
It links whole, as every other binary does, so it runs in an image with no C library:

```
CGO_ENABLED=1 go build -tags 'sqlite_omit_load_extension netgo osusergo' \
    -ldflags '-linkmode external -extldflags -static' \
    -o bin/sealab-svc-telemetry ./cmd/sealab-svc-telemetry
```

The build needs a C compiler and the static C library of the host.
Each file that needs the store has the build line `//go:build cgo`: the package `internal/telemetry`, the command, and the two tests that start the service, one in `internal/linker` and one in `internal/runner`.
So with `CGO_ENABLED=0`, `go build ./...`, `go vet ./...` and `go test ./...` pass and leave those files out, and a build of `./cmd/sealab-svc-telemetry` says that the build constraints exclude all its files.
A host with no C compiler has `CGO_ENABLED=0` by default.
Every other binary builds with `CGO_ENABLED=0`: the proxy names the protocol from `internal/telemetry/otlp`, which holds no store.

## The image and the unit

The image holds the one binary on `scratch`:

```
podman build -t localhost/sealab-svc-telemetry:dev -f images/svc-telemetry/Containerfile bin
```

`sealab host unit` prints the unit, with the read service as the second name and the store as the state:

```
bin/sealab host unit sealab.telemetry.write --also sealab.telemetry.read \
    --image localhost/sealab-svc-telemetry:dev --state -- --read-name sealab.telemetry.read \
    > ~/.config/containers/systemd/sealab-svc-sealab.telemetry.write.container
systemctl --user daemon-reload && systemctl --user start sealab-svc-sealab.telemetry.write
```

The unit gives the program no network, a read-only root and no capability.
The store is `%S/sealab/services/sealab.telemetry.write/telemetry.db`, by default below `~/.local/state`.
The image has no directory for a temporary file: the service tells SQLite to keep in memory what a sort needs.
A realm sends with `--bind /telemetry/write`, and a realm reads with `--bind /telemetry/read`.
A bind of `/sealab.telemetry.write` or of `/sealab.telemetry.read` is read as a bind of its path, and one with no `/` first is refused.
`sealab top` on the host needs no bind: the host's socket holds every service.

The second name is the operator's to keep apart.
A unit's file and its container make its first name the name of one unit, and nothing does that for a second name.
So the operator gives `--also` a name that no other unit has, as its first name or as its second, and gives the program the same name with `--read-name`.
`--also` takes `sealab.telemetry.write` and `sealab.telemetry.read` as it takes any service name, so this rule is the one thing that keeps a second unit off the name of the intake and of the read service.
- The program has one check, at its start: it connects to each of its two sockets, and when a program holds one it ends with a line that names the socket.
  A socket that a program left behind refuses the connection, and the program takes it.
- The check does not keep two programs apart on one name. A program that serves with `service.ServeUnix` removes a socket that is in its place when it starts, and removes what is at its socket's path when it stops.
  So a unit that starts later under the second name takes the socket, and a later stop or restart of either program removes the socket of the other.
- `--also X` with no `--read-name X` makes a directory `X` that no program serves, and the Linker lists `X` as a service that does not answer.
  `--read-name Y` with no `--also Y` ends the program at each start, with a line that names the directory that is absent.
- To remove the service, stop the unit, remove its file, and remove the directory of each of the two names.

The test of NixOS starts the unit, as the modules of Nix place it (`nix/nixos-test.nix`); no other test starts the unit itself.
`TestTheImageHoldsTheOneBinary` in `cmd/sealab-svc-telemetry` reads the built image, and `TestAUnitOfAProgramThatServesASecondName` and `TestQuadletReadsTheSecondName` in `internal/host` hold the unit.

## The intake

- It states the protocol `opentelemetry.io/otlp/v1`, the constant `telemetry.Protocol`, and serves three endpoints: `Traces`, `Metrics` and `Logs`.
  Each takes the body of the POST that OTLP over HTTP sends to `/v1/traces`, `/v1/metrics` and `/v1/logs`.
- It takes OTLP over HTTP as JSON and as protobuf, by the content type: `application/json` or `application/x-protobuf`, no content encoding, and at most 1 MiB of body, the constant `telemetry.MaxExport`, in either form.
  Any other body gets `invalid_argument`, and is not kept.
  An export with no resource is taken, and is not kept.
  The content type is read in any case of its letters and with any parameter; `application/protobuf` is another type, and is refused.
  A sender sets no compression: that an exporter of an SDK sends none by default is a belief, not checked against each SDK's documents; the exporter `otlphttp` of OpenTelemetry's Collector sends gzip by default, and nobody has checked that against the Collector's source, so a Collector that sends to the intake sets `compression: none`.
  The answer to an export has its form: `{}` as `application/json`, or no bytes as `application/x-protobuf`, which is the empty response message of OTLP.
  An error is sealab's JSON error in either form, and not the `Status` message of protobuf that OTLP names; an exporter reads its status.
- It reads a body of protobuf as the message `TracesData`, `LogsData` or `MetricsData`, which on the wire is the `Export*ServiceRequest` of its signal, and writes it as OTLP's JSON: the members in lowerCamelCase, an enum as its number, an integer of 64 bits as text, and an id in hexadecimal.
  From there the two forms are one: the same stamp, the same bounds, and the same text in the store, so a reader cannot tell which form a client sent.
  A member that the bindings do not know is dropped.
  Protobuf names no signal in its bytes, so the service reads a body as the signal of its endpoint, and an export of another signal is refused only when its bytes do not read.
  The service walks a body of protobuf before it makes a message of it, and refuses with `invalid_argument` a body with more than 65,536 messages, the constant `telemetry.MaxMessages`, a body that nests messages deeper than 64, and a body with a field of a wire type that the field's kind never has.
  Each message of the body counts one: a resource, a scope, a span, its status, an event and a link, a log record, a metric and its sum, gauge or histogram, a data point, its buckets and exemplars, an attribute, a value, and a list or a map of values; a member of one message that comes more than once counts each time.
  An SDK's batch processors send at most 512 records in an export by default, and a span with 30 attributes is about 62 messages.
  The wire types keep most exports of one signal out of another's endpoint: a log record read as a span has the number of its time where a span has the bytes of its trace id.
  An export of another signal whose fields happen to fit is read as the signal of the endpoint, as protobuf names no signal in its bytes.
- A body of protobuf grows as JSON, so a body below 1 MiB can pass `telemetry.MaxKept`, and then gets `invalid_argument`.
- It writes two attributes on each resource of an export: `sealab.path`, the realm path of the caller as the Linker states it (the path of a task that a daemon started has the daemon's id before the task's), and `sealab.speaker`, which is `task` for a path below the root and `system` for the root, and `system` for an export that the Linker states as its own (see "The Linker's spans").
  The `speaker` byte of `CONNECT` alone states that the Linker speaks (`docs/reference/connect.md`), and a header `Sealab-Speaker` that a client writes says nothing.
  It removes each attribute of the prefix `sealab.` that the client wrote on a resource.
  So the identity of an export is on its resources alone, and is the system's word; a span, a log record or a data point keeps every attribute that the client wrote.
  An export has at most 1024 resources, the constant `telemetry.MaxResources`: the service counts them before it writes on any, and one with more gets `invalid_argument`.
  An export that the attributes take above 2 MiB less 4 KiB, the constant `telemetry.MaxKept`, gets `invalid_argument` too.
- It writes the export again from the tree that it read, and it writes the member of the signal alone, such as `resourceLogs`.
  A member that a client gave twice then has one value for every later reader, and a number keeps its text.
  Every other member goes, and a member of another signal makes the service refuse the export with `invalid_argument`: a parser of protobuf's JSON reads `resource_logs` as `resourceLogs`, so a member that the service did not read would carry a resource with a path of the sender's choice.
  Down to the attributes of a resource it writes the members that OTLP names, and no other: of an element `resource`, the scopes of the signal and `schemaUrl`; of a resource `attributes` and `droppedAttributesCount`; of an attribute `key` and `value`.
  Below a scope the service reads nothing, and everything passes, with one exception.
  From an export of the speaker `system` it removes the attribute `sealab.server.path` of each span and log record, after it reads them.
  The attribute is the path of the server of a connection, which can name ids above the caller's realm.
  The row of the connection's span and the record of the connection keep the path, the name by which the caller holds the service and, from the attribute `sealab.host_service`, the host's name of it, and `Trace` gives none of them.
  The span of a connection holds `sealab.host_service` as the Linker's span of a call of `Spawn` does.
- It puts the spans of a task in the task's trace.
  The rule is for an export of traces or of logs whose speaker is `task` and whose call has a valid `Traceparent`: its trace T, which is the task's trace unless the program named another, and its span S.
  A call that brings no `Traceparent` has that of its connection: T is the trace of the ask, and S is the Linker's span of the ask.
  An export with no such header, an export of the system (the Linker's own), and an export of metrics do not change.
  - A span whose trace is T does not change.
  - A span with a link that has the attribute `sealab.connection` does not change, when the rule of a server's span holds for that link as the export comes (see "The model calls", in "The store").
    With any other link, also one whose record comes later, the span is as a span with no such link.
  - A span whose trace is another, X, goes to T: its trace id becomes T, and so does that of every span of X in the export, so a parent and its child stay joined.
  - A span of X with no parent gets S as its parent.
    When S is a span that no row holds, the view of the trace shows such a span below the span of the task's life (see `views.md`, "The view of a trace").
    A span of X with a parent keeps it, also when that span is not in the export.
  - A span that moved gets a link in the member `links` of OTLP, to the trace id X and to its own span id, after the links that it had.
    The service adds no attribute and changes no name.
  - A log record whose trace id is another than T goes to T the same way, and keeps its span id, so a log stays with its span.
  - A span whose trace id or span id is no id stays where it is.
  - The store keeps, and `--forward-socket` sends, the export after the move: the same text.
  - A span id is unique only within its trace.
    A moved span can have the id of a span that T holds already, and then the view of T holds two spans of one id, and a child of that id has two parents.
    The service does not check for it: the ids have 64 bits, and it is a belief that a program does not meet one by chance.
  - An export that the store already holds does not change.
- It reads and keeps 4 exports at one time, and the others wait: the tree of one export takes many times its bytes.
- It keeps the export in the store, with the model calls that it read out of it, in one transaction.
  An export that it cannot keep gets `unavailable`.
- With `--forward-socket`, it sends each kept export to that unix socket too, as a POST of OTLP's own path, with no header of the call.
  A next receiver that refuses or does not answer within 5 seconds costs the forward alone: the export is kept, and the client gets 200.
- It answers 200, with the body of the form above.

## The Linker's spans

The Linker sends the telemetry service its spans, when the host has the service `/telemetry/write`.
It reads the host's directory at each ask, as it does for every name: with no directory of that name it makes no span, and when the service starts, the next ask has one.
A realm needs no name for this: each ask of a task passes the Linker.
It makes a span for each ask of a connection, a span for each call of `/sys/task/Spawn`, and the spans of tasks' lives.
It makes no span of a call on a connection: the server records each call, its facts and its tokens (`docs/reference/connect.md`, "Records").

- An ask of `/sys/task/Run` and a call of `/sys/task/Spawn` make a span, from every caller: the task that they start has that span above its own.
  Every other call of the system's own services makes none, so a view that polls `List` adds nothing.
- The Linker also sends a span `sealab.connection` for each ask of `sealab-connect/1`, from every caller and for every name, also for an ask that it refuses by its rules.
  The span runs from the ask to the answer.
  It has the attributes `sealab.service`, `sealab.host_service`, `sealab.server.path`, `sealab.connection.id`, `sealab.caller_label`, `http.response.status_code` and `sealab.trace_by`, each when it has a value.
- The span of a call has the ids of the Linker's line of the call: `traceId` and `spanId` are `trace_id` and `span_id`, and `parentSpanId` is `parent_span_id`.
  A call that brings no trace context is in the trace of its task, below the span of the task's life, or, on a connection that an ask switched, in the trace of the ask, below the span of the ask (`docs/realm-contract.md`, "What the Linker does").
  A harness that sends no `traceparent` on its model calls has the servers' spans of those calls beside its own steps in the trace, and not below them.
  The name of the Linker's span of a call is the service and the endpoint.
  Its attributes are `sealab.service`, `sealab.host_service`, `sealab.endpoint`, `http.response.status_code`, `sealab.bytes_up`, `sealab.bytes_down` and `sealab.trace_by`.
  The span has the status of an error when the answer is 500 or above, or when the call was cut.
  A call whose caller left before an answer began is no error: its span has no `http.response.status_code` and no status, and it has the attribute `error`, `the client went away`.
- The Linker states a part of the span of a call or of an ask, and the caller chooses the rest.
  The Linker's are the path, the start, the duration, the span id, and the status of an error.
  The caller's are the service and the endpoint that it asks for, and, with a `traceparent`, the trace and the parent.
  `sealab.trace_by` says who chose the trace that the span is in.
  `linker`: the Linker started the trace. `client`: a call chose it, with a `traceparent` that names another trace than that of its task. `maker`: a maker chose it, in the `TRACEPARENT` of a task's environment.
  The word goes down with the trace: a task has the word of the ask or the call that started it, so `linker` stands only where no client and no maker above chose the trace.
  A task whose own environment names a trace has `maker`, and a call from the root with no `traceparent` has `linker`.
  So a task can put a span of the speaker `system` in the trace of another path, below a span of that path: the span has the task's own path, and `client`, and so has each span of a task that such a call starts.
  The word says nothing of the parent: a call that brings a `traceparent` chooses its parent, also in the trace of its own task, where it keeps the word of that task.
  So tasks that share a trace, such as a task and the tasks that it started, can each put a span with `linker` below a span of another path in that trace.
  A span does not say whether its call brought a `traceparent`, so a reader cannot tell a parent that the caller chose from one that the Linker states.
  A span of a task whose record holds a trace and no word of it has no `sealab.trace_by`.
  A span with no error is no call that succeeded: an answer below 500, such as a 404, is no error of the span.
- The export has the path of the caller, and `CONNECT` states that the Linker speaks.
  The telemetry service then writes `sealab.speaker` as `system` on the export, and keeps the span with that speaker.
  No caller states it: the service takes the speaker from `CONNECT` alone.
- No ask and no call waits for the telemetry service.
  The Linker holds at most 256 spans that wait, sends at most 64 in one export, and gives one export 5 seconds.
  One path of one batch can be two exports, the records of starts and the spans, so a service that hangs holds the sender up to 10 seconds for that path.
  A span that finds no room, or whose export the service does not take, is dropped, and so is a span that waits when the Linker stops.
  The Linker writes a line `spans dropped` with their count, at most once a minute, and once more at its stop; the count holds the records of tasks' starts that were dropped.
  The line of a call is the record of the call, and a span is best effort.
- No fault of an export ends the Linker: an export that panics is one export that failed, and has a line with its stack, `an export of spans panicked`, at most once a minute.
  The line keeps its words for an export of the records of starts too.

Each realm that asks for a connection writes to the store, with no bind: the Linker sends one span for each ask.
Their exports and rows count under the bounds of all paths together ("The store").
The queue of 256 is one for all callers too, so a task that asks faster than the telemetry service takes makes the spans of other realms drop.
No bound limits what one path fills of the exports, of the rows or of the queue (`docs/notes/open.md`, "Telemetry").

The Linker sends one more span for each task when the task ends: the span of the task's life.

- Its name is `sealab.task`, and it has the path of the task, and not the path of the caller that started the task.
  So a reader of the task's path reads a span that every span of the task is below.
- It is in the trace of the task.
  Its parent is the Linker's span of the `Run` or `Spawn` that started the task, which has the path of the caller.
  For a task whose environment names a trace context in `TRACEPARENT`, its parent is the span that the maker named.
- The task's calls with no `traceparent` are below it, but for those on a connection whose ask brought a `Traceparent`, and so are the task's programs that read `TRACEPARENT`, whether or not a maker named that variable (see `docs/reference/realms.md`, "A realm's environment").
  So a task that `Run` starts and a task that `Spawn` starts have one form: the span of the call, then the span of the task's life, then what the task did.
  The span of an ask of `Run` ends when the task has started, and that of a call of `Spawn` ends at its answer, and the task goes on after both.
- It starts when the Linker accepted the task, and ends when the Linker learned of the end, which can be after the end of the connection of a `Run`.
  A task that ended while no Linker ran has its span when the next Linker starts, with that time as its end.
- Its attributes are `sealab.task.state`, `process.exit.code` when the Runner gave an exit status, `sealab.task.reason` when there is one, `sealab.task.label` for a task with a label, `sealab.realm.name` for a task in a realm, `sealab.trace_by`, and `error.type` for a span that states an error.
  `sealab.realm.name` is the last part of the name of the realm that the task is in, such as `viewnear` for `sealab/views/viewnear`: a task that a task ran with no realm named is in that task's realm.
  The attribute is on the span of every end, and on the record of the start, because a removal takes the task and its realm out of `List`.
  No signal has the name of a realm above the task's realm: a task reads its own telemetry, and learns nothing there of what is above its realm.
  `process.exit.code` and `error.type` are the names of OpenTelemetry's conventions; `error.type` is `lost` for a task that the Runner lost, and `failed` for another.
  The state, the exit status and the reason are those of `Show`: `exited`, `failed`, `stopped` or `removed`, and the reason `lost` for a task that the Runner no longer holds.
  A task that a `Stop` ended, or that ended with the task that started it, has `stopped` and no exit status: the span is made before the stop lands.
  A `Remove` of a task that ended states the end that the Runner gives, also when the Linker had not yet learned of it.
  A task that ran when a removal of its realm, or of the task above it, took it has `removed`.
  Such a removal does not ask the Runner about each task: a task that ended just before, of whose end the Linker had not learned, has `removed` too.
- It states an error for a task that failed or that the Runner lost.
  The exit status does not decide: the Runner gives `failed` for a task that exited with another status than 0, and a task that a stop ended can have the status of its signal, such as 143, with no error.
  So the span is no span of OpenTelemetry's convention for a command line program, where `error.type` stands for every exit status but 0.
- A span arrives when it ends, so while the task runs the store holds the record of its start in place of the span of its life: `Trace` gives it as an open span with no duration, and the spans below it have their parent.
  It is one span of the queue of every span of the Linker's: when the queue is full or the service does not take the export, it is lost, and the spans below it keep its id as their parent.
  The same holds at a receiver that never gets the Linker's exports, such as a receiver that a task sends its own spans to: the task's spans are below the span of its life, which that receiver never holds, and not below the maker's span of `TRACEPARENT`; the trace id still joins them to the maker's trace.
- The Linker states the start of the task as one log record of OTLP, which it sends to the endpoint `Logs` when the task has started, and it does not send the span twice (`docs/notes/observability.md`, "A span is work that has ended").
  The record is at the task's path, with the resource and the scope of the Linker's spans, the event name `sealab.task.started`, the time of the span's start, the trace and the id of the span of the task's life, and the attributes `sealab.task.label` for a task with a label, `sealab.realm.name` for a task in a realm, `sealab.trace_by`, and `sealab.parent_span_id` with the parent of the span of the life, which a log record has no member for.
  So a reader that holds the record and no span knows that the span started and has no stated end: the task can run, or the span was lost; whether the task runs is the answer of `List`.
  `Follow` gives the record, and the store makes a row of it, an open span, which `Trace` gives (see "The store").
  The Linker sends the record for each task whose record holds a valid trace and span of its life, when the host has a telemetry service at the start; a held task and a task whose span was not sent can have a record and no span.
  A task that started while the host had no telemetry service has no record, and a Linker that restores a task states no start of it.
  A task can send a log record with the same event name and ids at its own path: `sealab.speaker` on the resource, `task` or `system`, tells the two apart.
  The record goes through the queue of the spans, and is lost as a span is.
  A task that ends as it starts can have the span of its life sent before the record of its start: the Linker makes the record when the task enters its tasks, and sends it after it frees its lock.
- These tasks have no such span:
  - A task whose start did not succeed: the Runner refused it, or what is above it went, or the Linker stopped, during the start. The Linker's span of the `Run` or `Spawn` states the failure.
    In the second and third case the Runner did start the task, and the Linker served its socket for that time: a program of the task read a `TRACEPARENT` that names the span of the task's life, and a call of the task has a span below it. Those spans name a parent that no row has.
  - A task whose record holds no valid id of the span. Its calls are below the span of the call that started it.
  - A task that the Linker holds: the Linker serves it no more and does not learn of its end.
    The Linker holds a task whose record and the Runner differ on its parent, and at a start a task whose record does not parse, cannot be restored, or names a parent that has no record.
    A task that runs below a held task or realm is removed, and its span says `removed`.
  - A task whose end or removal the Linker recorded and then did not send, because the Linker stopped between the two. The record of the end, or of the intent to remove, is the one mark that the span was sent.
- Two cases give a span that says more than is true or comes twice:
  - A Linker that stops after it wrote the first record of a task and before the Runner started the task leaves a record alone. The next Linker cannot tell that task from one that the Runner lost, so it states a span with `stopped`, the reason `lost` and an error for a task that never ran.
  - When the record of an end cannot be written, the Linker sends the span, and the next Linker, which finds no end in the record, sends it again with its own time as the end. The telemetry service keeps one row of a span, the first, and both exports.

## The store

The store is the SQLite database `telemetry.db` in `--state`, with the two files that SQLite keeps beside it, each with the mode 0600.
The file holds the form of its tables as a number, now 8, and the program opens a file of its own form alone.
No step carries a store over from one form to the next: the program ends at its start with a line that names the file, and the operator moves the three files away.
A file of this form with no table of the records of connections gets one at its open, with the records of the newest spans of connections that it holds.
It has two layers, with two rules of keeping: the exports, and the rows that the service reads out of them, which are the model calls, the calls that wait and the spans.
The records of connections are apart from both, with a rule of their own.

- **The exports.** Each export is one row, whole, with its path, its signal, the time at which the service took it, and a sequence number.
  A sequence number is never used twice, also across a start, and it is the cursor of the read service.
  The service keeps the exports up to `--max-bytes`, the sum of their bytes, and removes the oldest above it.
  It never removes the newest, so one export above the whole bound is kept alone.
  The database is larger than the bound by its own overhead and by the second layer.
- **The model calls.** A model call is one row: its path, its time, the model, the tokens by kind and the trace id.
  The row has no cost and no request id.
  The service makes it of a server's span that links the span of a connection, or of a span of the speaker `system`, from the facts that the span states (`docs/reference/inference.md`, "The count of tokens").
  The span of a connection is a span `sealab.connection` of the speaker `system`, for a connection that a caller asks for.
  It is the Linker's record of an ask of the protocol `sealab.olix0r.net/connect/v1`, with the attributes `sealab.service`, `sealab.host_service`, `sealab.server.path`, `sealab.connection.id`, `sealab.caller_label` and `http.response.status_code`.
  The Linker sends it when it has answered the ask, also when it refused the ask.
  The span ends at that answer, and the connection lives on.
  The Linker writes no log record `sealab.connection.started`.
  A store can hold those that the Linker of v0.1.0-rc.4 wrote, whose spans end with the connection, and each rule of this document for a connection is for them too.
  A span of the speaker `system` that states `gen_ai.response.model` or one of the four keys `gen_ai.usage.input_tokens`, `gen_ai.usage.cache_read.input_tokens`, `gen_ai.usage.cache_write.input_tokens` and `gen_ai.usage.output_tokens` is one call.
  The one exception is a span from the host's socket with a link that has the attribute `sealab.connection`: the rule of a server's span below covers it.
  The row of a model call is one for each span, by its speaker, the path that sent it, its trace id as sent and its span id.
  So a task's span with the ids of a span of the Linker's takes nothing from the Linker's call.
  A span with the same key that comes again makes no second row and changes no sum, so a sender that tries again counts once.
  The store keeps the key of each call in the table `counted`, and they go with the row of the call under the bound of the rows.
  The time of the call is the start of the span.
  A count is stated when its value is a whole number from 0 to 2^40, and else it is not stated, and its column holds NULL.
  The input of the row is the stated input less the stated cache read and cache write, and at least 0.
  A span of the speaker `task` that states one of these keys is one call of the path C when a link of it with the attribute `sealab.connection` names the Linker's span of a connection in C, the store holds the record of that connection, the record names the path that sent the export and states no status but 101, and the span starts at or after the start of the Linker's span.
  The end of the Linker's span bounds nothing: it ends at the answer to the ask, and the connection lives on.
  The service reads the first link of a span with that attribute.
  The parent of the span says nothing: a parent that is the Linker's span of the connection, with no such link, gives nothing.
  The Linker's span of the connection says who called and who served, and the server says how much and how often: it can state any number of calls and any amount, for a caller that it took a connection of, at any later time: the store knows no end of a connection.
  A task that serves a name and calls it counts for itself.
  Such a span can come before the Linker's record of its connection.
  When the store holds no record of the span that the link names, the service keeps the call, and counts it when the record comes, by the same rule.
  A call that waits is a row, with a size in the bound of the rows.
  A call whose connection record went under the bound of the records counts for nobody.
  The same rule holds for a span from the host's socket, in the path `/`, with a link that has the attribute: its speaker is `system`, and it is a call of the caller of the connection or of no path.
  A service of the host there is named by the path `/` in the record, so a program of the host's socket has the trust that it has already: it states any amount and any number of calls, for a caller that such a service took a connection of.
  Any other span of the speaker `task`, and a record of a harness such as the event `api_request` of Claude Code, make no call.
  A model call stays when its export goes; under the bound of the rows it goes.
- **The spans.** A span is one row: its path, its trace, its id, its parent's id, its name, its start, its duration, whether it states an error, and the ids of the spans that it links to.
  The service reads it out of an export of traces, in the form of OTLP.
  A span is in a trace when its ids are 32 and 16 hexadecimal digits that are not all zero, as OTLP writes them in JSON; another span is in no trace.
  A row holds no event, and of a link the trace and the span alone; a name is cut to 256 bytes.
  A row holds the facts of a span of the speaker `system`, and of a span of a server with a marked link, as `key=value` pairs: each attribute whose key and value follow the rules of the facts of a call (`service.ValidFact`), the first 16 in the span's order.
  An attribute that breaks a rule is no fact, and a row holds one fact of each key.
  A span `sealab.connection` of the speaker `system` holds beside them one value for each of its server's path, the caller's name, the host's name and a refusal, the path of at most 256 bytes.
  Of the other attributes, a row of the speaker `system` holds the word of `sealab.trace_by`.
  The span of a task's life has no facts: its `process.exit.code` and `error.type` are the Linker's word, and not a service's.
  A row of the span of a task's life, open or ended, of the speaker `system`, holds two more values: the label of the task, from `sealab.task.label`, and the name of its realm, from `sealab.realm.name`.
  A value that has not the form of a part of a realm's name (`runner.ValidNamePart`) is dropped, and the row stays.
  The row keeps them in its column `facts`, which holds no fact for such a span: the pairs `label=...` and `realm_name=...`, each when there is one.
  The span of the life that takes the place of an open row has both values again, from its own attributes.
  A task that sends a span or a record with the same name, ids and attributes gives the store neither value: it reads them from the speaker `system` alone.
  A row keeps the first 16 links whose ids are 32 and 16 hexadecimal digits that are not all zero; a link with other ids is dropped and does not count, and the links after the sixteenth are dropped, with no count and no mark in `Trace`.
  A link is how a span names a trace that it does not belong to, as a consumer names the message that it handles.
  A span has an identity, its trace, its id, its path and its speaker: an export that comes twice gives each span once, and the first export is the row.
  A span of a server that the service moved to the task's trace, and that comes again after the Linker's record of its connection, stays in its own trace then: it has a row of `span` in each of the two traces, and one row of a model call.
  One row is not the first export: the open row of the record of the start of a task or of a connection.
  The service makes it of a log record with the event name `sealab.task.started` or `sealab.connection.started` and valid ids from the speaker `system` alone: a span named `sealab.task` or `sealab.connection`, which starts at the record's time, with the parent of `sealab.parent_span_id` and the word of `sealab.trace_by`, no duration and no error.
  The span with the same identity takes the place of an open row when it comes, with its end, and so is the row; an open row that comes after its span makes nothing.
  A task's record makes no row, and the speaker in the identity keeps a task's span off the system's open row.
  A row stays open for good when its span never comes: the Linker dropped it, or stopped before it sent it; for a task, `List` says whether it runs.
  The row keeps its place in the order of `Trace` when the span takes it, because the Linker's span starts at the time of the record; a span that starts at another time moves the row, and a reader of `Trace` in parts whose cursor is past one of its two places sees it twice or not at all.
  A span stays when its export goes; under the bound of the rows it goes.
  A million spans with a name of 26 bytes and no link take 263 MiB of the database, with its two indexes; a row can hold up to 799 bytes of links more.
- **The spans of servers.** The table `served` holds each span of a server that counts for the caller of its connection, by the rule of "The model calls", with or without the facts of a model call.
  A row holds the caller, the name by which the caller holds the service, the host's name of it, and the trace as the sender gave it, so the span is in the trace of the call also when the intake moved it.
  It holds too what the span states of its answer, under the names of OpenTelemetry: `http.response.status_code`, from 100 to 599, and `http.request.body.size` and `http.response.body.size`, each a count of bytes.
  Another value is not stated.
  `Usage` reads none of them.
  A span that comes before the Linker's record of its connection waits in the table with no caller, and the record gives it one or removes it.
  A span that counts for a caller stays with that caller when the record of its connection goes.
  A span is one row by its speaker, the path that sent it, its trace id as sent and its span id.
  `Trace`, `Calls` and `Follow` read the table, and it goes with the rows of its export.
- **The records of connections.** The table `connection` holds the Linker's record of each connection: the ids of its span, the caller's path, the start, and the server's path and names.
  The rule of a server's span reads it, and the span itself is a row of `span` as every span is, for `Trace` and `Follow`.
  The speaker `system` alone writes it, and a refused ask writes nothing: it gives no connection.
  `--max-rows-bytes` does not count it.
  It holds at most 65,536 records, the constant `maxConnections` (`internal/telemetry/store.go`).
  A record of the greatest bounds takes about 1270 bytes of the file, so the table and its two indexes take at most about 80 MiB.
  A record is used when the service takes it, and again when it takes a server's span that counts on its connection.
  Above the count, the record unused the longest goes first, in the order of the sequence numbers of the exports that used it, in the transaction of the export that brings a new record.
  A call whose record went counts for nobody, though its connection can live on: it waits as a call with no record does, until its row goes.
- **The bound of the rows.** The model calls, the calls that wait, the spans and the spans of servers have one bound for the whole store, `--max-rows-bytes`, 1 GiB by default (`internal/telemetry/rows.go`).
  The size of a row is the bytes of its text, counted once for the table and once for each index that holds it, and an overhead for its numbers and its places in the indexes: 30 bytes for a row of `counted`, and 100 bytes for each other row.
  So it is near the bytes that the row takes in the file: in a new store, within a tenth for a span and a model call of a short path and of a path of 145 bytes, the deepest that a realm path reaches; after rounds of trim and insert, a span of ids alone at a path of 145 bytes takes about 11.5 % more than it counts.
  The table `arrival`, one entry for each export with rows, is outside the count: about 21 bytes for each export.
  Above the bound, the rows of the exports that the service took first go, in the order of the sequence numbers, whatever their paths, kinds and the times that their senders state.
  A trim takes the rows of whole exports, down to the bound, in the transaction of the export that brings the rows above it; it never takes the rows of that export, so one export above the whole bound is kept alone.
  So each export above the bound frees about what it brings, and its work does not grow with the count of paths.
  An operator who lowers `--max-rows-bytes` makes the next export remove the whole excess in one transaction, in the time of that export's call; when the call ends first, the export fails and the next one tries again.
  `TestMeasureTheWorstExport` measures the worst export, with `SEALAB_MEASURE=1`.
  An open row is a row as another and goes with the rows of its export; the span that takes its place moves it to the span's export.
  When the open row of a task that runs goes, `Trace` lacks the span of the task's life until it comes with its end, and the task's spans name a parent that the answer does not hold.
  `Usage`, `Trace` and `Calls` say in `rows_after` the time, by the service's clock, of the latest export whose rows went: a row of an export that the service took up to it can be gone.
  The time is the service's when it took the export, before the export waits for its turn to be stamped, so an export of an earlier time can arrive after one whose rows went, and stay.
  The bound gives up two things: `Usage` drops the calls of the exports that went, and a loud sender shortens that window for every path.
  It takes no record of a connection, so a call on a connection counts after the row of the connection's span went.

A kill of the service loses no export that it answered.
The service syncs at a checkpoint and not at each commit, so a loss of power can lose the last exports.

An operator on the host reads the database while the service runs, with `sqlite3 -readonly DIR/telemetry.db`, and with SQLite's JSON functions over the column `body` of the table `export`.
That is a way to debug, and no interface: the tables change with no notice.

## The read service

The read service states the protocol `sealab.olix0r.net/telemetry/v1`, the constant `telemetry.ReadProtocol`, and serves four endpoints.
A caller reads its own path and what is below it, and nothing else.
A path in a question and in an answer is below the caller's own: `/` is the caller, and `/k3v9x2ma` is the caller's realm or task of that id.
So a caller learns no id above itself, and the root reads each path from the root.
A task's own path has nothing below it: a realm that a task makes is below the task's realm.
So a task that holds the name reads what it sent itself, and the root is the one reader of a whole tree.
`sealab service call` on the host reads as the root, as the examples below do.
`invalid_argument` has the causes that `sealab service describe /telemetry/read/ENDPOINT` lists.

- **`Usage`** returns what a path and the paths below it spent on model calls.
  Its input has `path`, `since`, `until` and `after`, each optional; `since` and `until` are instants in RFC 3339, and `until` is the first instant after the window.
  Its answer has `rows`, one for each path and model in that order, with `calls`, `uncounted_calls`, `input_tokens`, `output_tokens`, `cache_read_tokens`, `cache_write_tokens`, `first` and `last`; and `cursor`, which says up to where the service counted.
  An answer holds at most 1000 rows; one with more to give has `more`, and the call with the same input and that value as `after` gives the next.
  Each part counts the calls up to the cursor of the first part, and gives that cursor, whatever the service took between the parts.
  A part lacks the calls whose rows went under the bound of the rows after the first part, so the parts sum one state of the store only when no row went between them; each part gives `rows_after`, and a later one then gives a later time.
  The answer has `rows_after` when rows went: the time, by the service's clock, of the latest export whose rows went; a call of an export that the service took up to it can be gone ("The store").
  `Usage` sums the model calls of the rows of "The store" and gives no cost.
  `uncounted_calls` holds the calls of a row that state no count of the input or of the output, and `calls` holds them too; the cache kinds are not in it, because Anthropic states null for a cache and llama.cpp states no cache write.
  A count of tokens above 2^40 in one call is no count, and a sum that is above the greatest 64-bit integer stays at it.
  A sum above 2^53 is near and not exact: the service adds the counts as numbers with a fraction.
  ```
  sealab service call /telemetry/read/Usage '{"since":"2026-12-14T00:00:00Z"}'
  ```
- **`Trace`** returns the spans of one trace that the caller can read.
  Its input has `trace_id`, 32 hexadecimal digits, and `path` and `cursor`, each optional.
  Its answer has `spans`, in the order of their starts, each with `speaker`, `path`, `span_id`, `parent_span_id`, `name`, `start`, `duration_ns`, `error`, `trace_by`, `facts`, `label`, `realm_name`, `links` and `open`.
  Each member but `speaker`, `path`, `span_id`, `name`, `start` and `duration_ns` is absent when it is empty.
  `open` is true for the row of the record of the start of a task or of a connection: the span before its end comes, with `duration_ns` 0 (see "The store").
  The answer has `rows_after` when rows went under the bound of the rows: the time of the latest export whose rows went; a span of an export that the service took up to it can be gone, and a span that came twice goes with its first export.
  A span with the name `sealab.connection` has no `facts`.
  `facts` holds the facts that the service of the call stated: on a span of the speaker `system`, as that span states them, and on the span of a server that counts for the caller of its connection, as the server wrote them; it is absent for every other span of the speaker `task`, for the span of a task's life, and for a span with none.
  `label` and `realm_name` are on the span of a task's life, of the speaker `system` alone (see "The store").
  `links` holds `trace_id` and `span_id` of each span that the span links to: first those that its sender chose, in its sender's order, then the link that the intake adds to a span that it moved (see "The intake").
  It is absent for a span that names none.
  `Trace` does not give the spans of another trace that link to the trace that it reads.
  `trace_by` is on a span of the speaker `system` alone, and says who chose the trace of the span: `linker`, `client` or `maker` (see "The Linker's spans").
  The service keeps the word from an export of the speaker `system` alone, so a task that states it on a span of its own states nothing; at the root, a caller of the host's socket is of that speaker and can state it.
  `speaker` says who stated the span: `task` for a span that a program of the path sent, and `system` for a span that the Linker stated of an ask or a call that the path made, or of a task's life.
  A span of the speaker `system` is the system's word in a part alone: "The Linker's spans" says which fields the caller of the call chose.
  At the root of the host, a caller of the host's socket states the speaker `system` too.
  The answer holds also each span of a server that counts for a connection of a path that the caller can read (see "The store").
  An answer whose path in the question holds the server's path gives it as a span of the speaker `task` at the server's path.
  Any other answer gives it with the speaker `server`, the path that made the connection, and never gives the server's path, also when the caller can read that path.
  A trace of which the caller can read no span gives an empty list, as a trace that the service does not know does.
  A sender chooses the ids of its spans, so two paths can state one `span_id` in one trace, and so can a task and the system in one path, and an answer then holds each: a span is one by its path, its speaker and its id together.
  A reader that builds a tree keys a span by the three, and takes a parent in another path as the sender's word.
  An answer holds at most 1000 spans; one with more to give has `cursor`, and the call with that cursor gives the next.
  One part of a trace of 200,000 spans, in a store of a million, took 1 ms.
  A part reads the spans of the trace in their order and passes each one of a path that the caller cannot read, so a part costs the spans that it passes too: a sender of many spans in a trace still slows a reader of that trace who can read few of them.
  The trace of a task is the trace of the call that started it, or the trace that the task's own `env` or its realm's environment names in `TRACEPARENT`, and `sealab task show` prints its id.
  A span with the name `sealab.task`, of the speaker `system`, is the span of a task's life: it is there open from the Linker's record of the task's start, and the span with its end takes its place when the task ends ("The Linker's spans").
  The trace holds the spans of the session, the Linker's spans of the asks and calls of the task that brought no trace context of their own, the servers' spans of those calls, and the same of each task that the task started with such a call:
  ```
  sealab service call /telemetry/read/Trace '{"trace_id":"cdf9b9efdaedd503b946077fc4b15db7"}'
  ```
  The top span of a session names the Linker's span of the `Spawn` or the `Run` as its parent, and the answer holds that span, with the speaker `system`, when the caller can read the path of the caller of that call (see "The Linker's spans").
- **`Calls`** returns the newest calls that the servers of connections state of a service that a path and the paths below it hold.
  Its input has `service`, the name by which the callers hold the service, and `path`, which is optional.
  For a caller at the root of the host that asks for the path `/`, `service` is the host's name of the service, as `sealab.host_service` has it, so the answer holds each caller's calls of it, whatever name the caller holds it by; for any other caller or path, it is the name by which the callers hold it.
  Its answer has `calls`, the oldest first and at most 1000, and `rows_after` as `Trace` has it.
  A call has `path`, the path that made the connection, `service`, `endpoint`, `trace_id`, `span_id`, `start`, `duration_ns`, `error`, which is absent when false, and `status`, `bytes_up` and `bytes_down`, each absent when the server's span states none.
  `endpoint` is the part of the name of the server's span after its last `/`.
  `status`, `bytes_up` and `bytes_down` are the server's word: the status that it says it answered, and the bytes of the body of the call and of the answer.
  The Linker's span of a connection ends at the answer to the ask and the connection lives on, so the answer holds each call that starts at or after the start of that span ("The store").
  A call that comes after the record of its connection went is not in the answer.
  ```
  sealab service call /telemetry/read/Calls '{"service":"model"}'
  ```
- **`Follow`** gives each export after a cursor, as it comes, until the caller ends the call, or, with `once`, until it has given what the service held when the call began.
  Its body is a JSON object with `path`, `signals`, a list of `traces`, `metrics` and `logs`, `cursor`, `last` and `once`, each optional.
  `last` is a whole number from 1 to 10,000.
  With `last` N, the answer starts with the Nth newest export, at and below `path` and of the `signals`, that the service holds when the call starts.
  It gives those N in the order of their cursors, and then each export that comes, as without `last`.
  With fewer than N such exports it starts with the oldest.
  The service finds the start from the sequence numbers of the exports, and reads no export to do so.
  A reader with `last` has no line `gone` for what went before its first read, as a reader with no cursor.
  Any other value of `last`, and `last` with `cursor`, are `invalid_argument`.
  With neither `cursor` nor `last` it starts with the oldest export that the service keeps.
  With the cursor of `Usage`, a reader gets each export that the sums do not hold.
  `once` is a boolean, false when absent.
  With `once` true, the answer gives each export that the service held when the call began and that the other members select, in the order of their cursors, and then ends as a whole answer: a reader sees the end of the stream and no error.
  With no such export the answer is whole and holds no export.
  An answer that a stop of the service cuts has no such end: its connection breaks.
  An export that comes while the answer is under way can be in it or not, and it never makes the answer go on: a path to which exports come faster than the reader reads still ends.
  `once` goes with `path`, `signals`, `last` and `cursor`; a second call with the cursor of the last line gives what came since.
  A line `gone` and the reader that the removal of old exports passes act as without `once`.
  The call starts no wait for new exports, and it sends no empty object.
  ```
  sealab service call /telemetry/read/Follow '{"once":true,"last":20,"signals":["traces"]}'
  ```
  The exports of a path are those that the path and the paths below it sent, and those of a server at another path that hold a call on a connection of one of them.
  For such an export of a server, the line has in `export` a form that the service makes of the rows: the spans that count for those callers and no other, with a resource for each caller and each name by which it holds the server, which has `sealab.path` as the caller, `sealab.speaker` as `server` and that name as `service.name`.
  Each span has what `Trace` gives of it, its facts, and the status and the bytes of its answer.
  The line's `path` is that of the first caller.
  A form that would make the line longer than its bound holds only the first of those spans that fit, and says no count of the others; `Trace` gives them.
  A span that waits for the record of its connection is in no such form: a reader whose cursor passed its export before that span came does not get it, and `Usage`, `Trace` and `Calls` do.
  Such a line has no `gone` of its own when the server's export goes.
  The answer is a stream of JSON objects, one to a line, with the content type `application/x-ndjson`.
  A line has at most 2 MiB.
  - A line with `export` is one export: `export`, which is the export whole, or for an export of a server at another path the form above, `path`, `signal`, `at`, the time at which the service took it, and `cursor`, which continues after the line.
    Below its resources an export that a path of the question sent is as its sender wrote it, but for the attribute `sealab.server.path` of an export of the speaker `system` (see "The intake").
    A span that a task sent can hold the attribute `sealab.trace_by`, which is the Linker's word only in an export whose resource has `sealab.speaker` as `system`.
  - A line with `gone` alone says that exports of the caller's path are no longer kept, at the place in the stream where they were: after the cursor, or between two exports that the stream gives.
    One run of lost exports is one line, and the line says no count.
    A reader with no cursor has no such line for the exports that went before its first read.
    The line counts the exports of every signal of the path, whatever `signals` asks, so a reader of one signal can read a `gone` line when only exports of another signal went.
    The loss of another path's exports makes no such line.
    The cursors themselves count the exports of the whole host (`docs/notes/open.md`, "Telemetry").
  - An empty object says that the call lives. It comes each minute when nothing else does.
  - A line with `error` ends the answer.

## The record

The service writes one line for each call on standard error: `realm`, the caller's path, `signal`, `status`, `records`, the count of the spans, the log records or the data points of the export, `bytes_up`, `duration` and `error`.
With `--forward-socket` it has `forwarded`, the status of the next receiver or 0, and `forward_error`.
It has `trace_id` and `parent_span_id` when the call arrived with one valid `traceparent`, as the line of the inference service has.
A call of the read service has no line of the service's own.
The Linker's line `connection` of an ask holds who asked for the read service (`docs/realm-contract.md`, "What the Linker does").
A read that fails at the store has one line, `usage`, `trace`, `calls` or `follow`, with the error.

## What the service does not do

- It answers no question but the four of the read service: it has no query language.
- It keeps both exports that a client sent twice, and counts a span that comes twice as one call.
- It bounds the calls at once of the intake, for each path and for all paths together, and refuses one above a bound with `unavailable`; it has no bound on what one realm fills of the exports.
  It holds at most 8 exports of one path, 64 of all paths and 8 more of the speaker `system`, and it waits at most 30 seconds for the body of one.
  It bounds the calls at once of the read service too, 32 of one path and 128 of all paths, and refuses one above a bound with `unavailable`; a call of `Follow` counts until it ends.
  The root keeps 64 places of its own for these calls, and its connections have places apart from those of every other caller.
  It waits at most 30 seconds for the body of a read and for the write of an answer, and a call of `Follow` ends when one of its writes waits 1 minute for its reader, or when its client takes no byte of its HTTP/2 connection for 30 seconds.
  A description, and each answer of the intake and each refusal of either service, have 30 seconds to reach their caller too.
- It has no bound of the rows for each path: one bound holds the rows of all paths, so a loud sender pushes out the rows of every other path, and `Usage` then forgets their calls (`docs/notes/open.md`, "Telemetry").
  It keeps no sum of the calls whose rows went.
  A row has a bound: a fact's value has at most 128 bytes, and a span's name 256.
- It has no bound of the records of connections for each path: one bound holds those of all paths.
  A path that asks for 65,536 connections pushes out the records of every other path, and a call on one of those connections then counts for nobody, until its caller asks again.
- It does not shrink the database's file when exports go: it uses the room again.
- It takes no gRPC and no compressed body.
- It does not wait less than the next receiver takes: a call of a task waits for the forward, up to 5 seconds.
- It holds no export in memory for a next receiver that is down, and sends none again.
- It states no name of a realm and no label of a task, but on the span and the record of a task's life: every other signal holds ids alone, and no signal names a realm above the task's.
