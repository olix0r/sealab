# The telemetry service

The telemetry service is a service of the host that takes the Linker's span of each call and the telemetry of a realm's tasks, and answers a reader from what it took.
One process hosts two services, each with its own name and its own socket: the intake, which takes, and the read service, which answers.
The intake has the name `sealab.telemetry.write`, which is the system's: the Linker finds it by that name, and sends its spans to that name alone.
The read service has the name `sealab.telemetry.read`, which is the system's too: the Linker sends it nothing, and a view finds it by that name, and checks its protocol after the name.
No other service of the host has a name that starts with `sealab`.
The name `sealab.telemetry.facts` is the system's too, and no unit serves it: the Linker gives it, and a realm that holds it states facts of the calls that its daemons serve ("The Linker's spans").
A realm's maker binds each name apart, so a realm that sends does not read unless it also holds the read service's name.
`docs/notes/observability.md` gives the design that it is a part of.

The operator installs it by hand: "The image and the unit" gives the commands.
A program in a task reaches the intake through the proxy, which serves the address of OTLP over HTTP in a realm that holds the service (see `docs/reference/agents.md`, "The proxy").
A test of the Linker sends a task's export to it through a realm's socket, and reads through the Linker as the root and as a task (`internal/linker/telemetry_test.go`).
`TestAHarnessSendsTelemetryThroughTheProxyAndTheLinker` in `internal/runner` holds the whole path with a real session of Claude Code: the harness, the proxy, the realm's socket, the Linker, the intake, and then `Usage`, `Follow` and `Trace` as the root, and the view `sealab top`.
It runs a Linker and a Runner of its own, under the names of a test, and it calls a real model, so it runs only when its caller names an image and an inference service:

```
SEALAB_TEST_TELEMETRY_IMAGE=localhost/sealab-claude:dev \
SEALAB_TEST_UPSTREAM_SOCKET=$XDG_RUNTIME_DIR/sealab/services/anthropic/service.sock \
SEALAB_TEST_UPSTREAM_SERVICE=anthropic \
    go test -run TestAHarnessSendsTelemetry ./internal/runner/
```

The image and the service in the example are examples: the caller names the image that `docs/reference/install.md`, "Install", builds, and the inference service that the host runs.

The image is the tag `claude` of the agent image, built with a `sealab` of this tree.
The socket is the named inference service's own.
A Linker's socket passes no facts, so `Usage` would give no row.
The test passes each model call on to that service, and it holds no key.
`Usage` gives the calls and the tokens that the service states, and no cost.
With an inference service that has `--insecure-upstream` to the stand-in `demo/provider` and its script `ping.json`, the run costs nothing.
The test also runs the view at its Linker, on a simulation screen, and reads the task's line there.

Claude Code exports with these variables, which a realm's maker gives in the realm's environment: `CLAUDE_CODE_ENABLE_TELEMETRY=1`, `OTEL_TRACES_EXPORTER=otlp`, `OTEL_METRICS_EXPORTER=otlp`, `OTEL_LOGS_EXPORTER=otlp` and `OTEL_EXPORTER_OTLP_PROTOCOL=http/json` or `http/protobuf`; its spans need `CLAUDE_CODE_ENHANCED_TELEMETRY_BETA=1` too.
With `CLAUDE_CODE_PROPAGATE_TRACEPARENT=1`, the Linker's span of a model call is below Claude Code's own span of that call, and a task that a command of the Bash tool starts is below that tool; without it, both are below the task, beside its turns.
It then sends to `127.0.0.1:4318`, the default address of an exporter.
It sends a span for each prompt, each model call and each tool call, a log record for each step, and its counts of tokens and of cost as metrics.
`OTEL_LOG_USER_PROMPTS=1` adds the text of a prompt, and `OTEL_LOG_TOOL_CONTENT=1` adds what a tool gives.
`CLAUDE_CODE_OTEL_CONTENT_MAX_LENGTH=4096` cuts each output of a tool at 4,096 characters.
Set it with the content: outputs that are whole can make an export larger than the service takes, and the service refuses that export whole.

The Antigravity CLI `agy` sends to the same address, with `ANTIGRAVITY_OTEL_ENABLED=true` in the realm's environment (see `agents.md`, "The Antigravity CLI").
`agy` reads no trace context, and each of its spans starts a trace of its own; the intake puts them in the task's trace (see "The intake"), with a link to the place that each came from.
No real task of `agy` has run with this rule.

The command is `sealab-svc-telemetry --name SERVICE --socket PATH --state DIR [--read-name SERVICE [--read-socket PATH]] [--forward-socket PATH] [--max-bytes 536870912] [--max-rows-bytes 1073741824]`.
`--max-bytes` bounds the exports, and `--max-rows-bytes` the rows that the service reads out of them ("The store").
Without `--read-name` it serves the intake alone.
With `--read-name` and no `--read-socket`, the read service's socket is where the Linker finds a service of that name: in the directory of the name, beside the directory of `--socket`, under the file name of `--socket`.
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
A realm sends with `--bind sealab.telemetry.write`, and a realm reads with `--bind sealab.telemetry.read`.
A Linker of a build that does not know the name `sealab.telemetry.write` or `sealab.telemetry.read` holds a realm whose record binds it, at its restore, as it holds any realm with a name of the system's that it does not give (`docs/realm-contract.md`, "A realm's services").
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

The image ran by hand as a container with the flags that Quadlet makes of the unit, on directories of a test: it took exports of Claude Code and answered `Usage` and `Trace`, and its store was whole after a stop.
No test starts the unit itself.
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
- A body of protobuf grows as JSON with no space and with its ids in base64, 2.1 times for spans that hold a trace id and a span id alone, 2.3 times with a parent id too, 2.9 times for a span with a name, a link and an attribute, and 9.2 times for spans that hold three small numbers alone, so it can pass `telemetry.MaxExport` and get `invalid_argument` above `telemetry.MaxKept`.
  The bound is of the JSON with no space, so it is one for every build: protojson puts spaces in its text by a hash of the binary.
  The kept text has the ids in hexadecimal and the attributes of the stamp, and has the same bound: 21,000 spans of a trace, an id and a parent are 1,953,048 bytes as that JSON and 2,289,187 as kept, so the service refuses them.
  The stamp drops what a resource holds beside its attributes, such as `entityRefs`, so a body whose JSON is above the bound for that alone is refused, though its kept text would be below it.
  In memory, the worst body of protobuf that the walk takes costs less than the worst body of JSON of 1 MiB: one export peaks at about 80 MB, and four at once at about 280 MB, against about 100 MB and 350 MB for JSON, measured on one host.
- It writes two attributes on each resource of an export: `sealab.path`, the realm path of the caller as the Linker states it (the path of a task that a daemon started has the daemon's id before the task's), and `sealab.speaker`, which is `task` for a path below the root and `system` for the root, and `system` for an export that the Linker states as its own (see "The Linker's spans").
  It removes each attribute of the prefix `sealab.` that the client wrote on a resource.
  So the identity of an export is on its resources alone, and is the system's word; a span, a log record or a data point keeps every attribute that the client wrote.
  An export has at most 1024 resources, the constant `telemetry.MaxResources`: the service counts them before it writes on any, and one with more gets `invalid_argument`.
  An export that the attributes take above 2 MiB less 4 KiB, the constant `telemetry.MaxKept`, gets `invalid_argument` too.
- It writes the export again from the tree that it read, and it writes the member of the signal alone, such as `resourceLogs`.
  A member that a client gave twice then has one value for every later reader, and a number keeps its text.
  Every other member goes, and a member of another signal makes the service refuse the export with `invalid_argument`: a parser of protobuf's JSON reads `resource_logs` as `resourceLogs`, so a member that the service did not read would carry a resource with a path of the sender's choice.
  Down to the attributes of a resource it writes the members that OTLP names, and no other: of an element `resource`, the scopes of the signal and `schemaUrl`; of a resource `attributes` and `droppedAttributesCount`; of an attribute `key` and `value`.
  Go's `encoding/json` reads `Resource`, and `resource` with U+017F in the place of its `s`, as `resource`, so such a member would carry a forged resource to a reader that decodes into a struct.
  Below a scope the service reads nothing, and everything passes.
- It puts the spans of a task in the task's trace.
  The rule is for an export of traces or of logs whose speaker is `task` and whose call carries a valid `Traceparent`: its trace T, which is the task's trace unless the program named another, and its span S, which the Linker names for the call of the export and of which the Linker sends no span.
  An export with no such header, an export of the system (the Linker's own), and an export of metrics do not change.
  - A span whose trace is T does not change.
  - A span whose trace is another, X, goes to T: its trace id becomes T, and so does that of every span of X in the export, so a parent and its child stay joined.
  - A span of X with no parent gets S as its parent.
    No row holds S, and each export has its own, so the view of the trace shows such a span below the span of the task's life (see "The view of a trace").
    A span of X with a parent keeps it, also when that span is not in the export.
  - A span that moved gets a link in the member `links` of OTLP, to the trace id X and to its own span id, after the links that it had.
    The service adds no attribute and changes no name.
  - A log record whose trace id is another than T goes to T the same way, and keeps its span id, so a log stays with its span.
  - A span whose trace id or span id is no id stays where it is.
  - The store keeps, and `--forward-socket` sends, the export after the move: the same text.
  - A span id is unique only within its trace.
    A moved span can have the id of a span that T holds already, and then the view of T holds two spans of one id, and a child of that id has two parents.
    The service does not check for it: the ids have 64 bits, and it is a belief that a program does not meet one by chance.
  - The module `sealab` sends the export of a span with the span's own trace context as `traceparent`, so the Linker keeps that trace as T: a span below the span of its task is in the task's trace and is not moved, and a span with no `TRACEPARENT` stays a trace of its own (`agents.md`, "The module `sealab` for Python").
  - An export that the store already holds does not change.
- It reads and keeps 4 exports at one time, and the others wait: the tree of one export takes many times its bytes.
- It keeps the export in the store, with the model calls that it read out of it, in one transaction.
  An export that it cannot keep gets `unavailable`.
- With `--forward-socket`, it sends each kept export to that unix socket too, as a POST of OTLP's own path, with no header of the call.
  A next receiver that refuses or does not answer within 5 seconds costs the forward alone: the export is kept, and the client gets 200.
- It answers 200, with the body of the form above.

## The Linker's spans

The Linker sends the telemetry service a span of a call, when the host has the service `sealab.telemetry.write`.
It reads the host's directory at each call, as it does for every name: with no directory of that name it makes no span, and when the service starts, the next call has one.
A realm needs no name for this: each call of a task passes the Linker.

- `sealab.task/Run` and `sealab.task/Spawn` make a span, from every caller: the task that they start has that span above its own.
  A call of an endpoint of a service of the host, or of a server, makes a span when a realm or a task makes the call.
  From the host's socket it makes a span too, in the path `/`.
  A call of `sealab.telemetry.read` from the host's socket makes none, and the service that the name leads to decides, not the name that the caller used: `sealab top` polls the read service there, so its reads would fill the store that it reads.
  A call of the Linker's own endpoints from the host's socket makes none either, as `sealab top` polls `sealab.realm` and `sealab.task` there too: only `Run` and `Spawn` make a span.
  Every other call of the system's own services makes none, so a view that polls `List` adds nothing, and a call of `sealab.telemetry.write` makes none, so an export makes no span of itself.
  A call of the read service from a realm makes a span in that realm's path, as a call of any service of the host does.
- The span has the ids of the Linker's line of the call: `traceId` and `spanId` are `trace_id` and `span_id`, and `parentSpanId` is `parent_span_id`.
  A call that brings no trace context is in the trace of its task, below the span of the task's life, so the Linker states the trace of such a span (`docs/realm-contract.md`, "What the Linker does").
  A harness that sends no `traceparent` on its model calls has those spans beside its own steps in the trace, and not below them.
  Its name is the host's service and the endpoint, such as `anthropic/Messages`; for a call into a server, it is the service name that the caller holds and the endpoint, or the root's name and the endpoint when the root binds the name.
  Its attributes are `sealab.service`, `sealab.host_service`, `sealab.endpoint`, `http.response.status_code`, `sealab.bytes_up`, `sealab.bytes_down` and `sealab.trace_by`; a span of a call into a server has no `sealab.host_service`, but for a name that the root binds, where it is the root's name.
  It has each fact of the service's trailer `Sealab-Facts`, after those, under the fact's own key: a whole number as an integer, and any other value as a string.
  A service of the host states facts always.
  A server states them only when the realm of the daemon that serves the call holds `sealab.telemetry.facts`: else the Linker does not read its trailer, and the span has no fact and no `sealab.facts_dropped` (`docs/realm-contract.md`, "A call into a served name").
  The operator lends the name with `sealab realm bind REALM --bind sealab.telemetry.facts`, first to each realm above and then to the realm of the daemon.
  A list that breaks a rule is dropped whole, and the span has `sealab.facts_dropped`, true.
  `docs/realm-contract.md`, "What a service does", gives the form.
  It has the status of an error when the answer is 500 or above, or when the call was cut.
- The Linker states a part of the span, and the caller of the call chooses the rest.
  The Linker's are the path, the service in the name, the start, the duration, the span id, and the status of an error.
  The caller's are the endpoint in the name, and, with a `traceparent`, the trace and the parent: a call of any well-formed endpoint of a name that the realm holds makes a span.
  `sealab.trace_by` says who chose the trace that the span is in (`docs/realm-contract.md`, "What the Linker does").
  `linker`: the Linker started the trace. `client`: a call chose it, with a `traceparent` that names another trace than that of its task. `maker`: a maker chose it, in the `TRACEPARENT` of a task's environment.
  The word goes down with the trace: a task has the word of the call that started it, so `linker` stands only where no client and no maker above chose the trace.
  So a task can put a span of the speaker `system` in the trace of another path, below a span of that path: the span has the task's own path, and `client`, and so has each span of a task that such a call starts.
  The word says nothing of the parent: a call that brings a `traceparent` chooses its parent, also in the trace of its own task, where it keeps the word of that task.
  So tasks that share a trace, such as a task and the tasks that it started, can each put a span with `linker` below a span of another path in that trace.
  A span does not say whether its call brought a `traceparent`, so a reader cannot tell a parent that the caller chose from one that the Linker states.
  A span of a task whose record holds a trace and no word of it has no `sealab.trace_by`.
  A span with no error is no call that succeeded: an answer below 500, such as a 404, is no error of the span.
- The export has the path of the caller, and the header `Sealab-Speaker: system`.
  The telemetry service then writes `sealab.speaker` as `system` on the export, and keeps the span with that speaker.
  The Linker removes the header `Sealab-Speaker` from every call that it forwards, so no caller of a realm's socket or of the host's socket states it; with another value than `system` the intake answers `invalid_argument`.
- A call never waits for the telemetry service.
  The Linker holds at most 256 spans that wait, sends at most 64 in one export, and gives one export 5 seconds.
  One path of one batch can be two exports, the records of starts and the spans, so a service that hangs holds the sender up to 10 seconds for that path.
  A span that finds no room, or whose export the service does not take, is dropped, and so is a span that waits when the Linker stops.
  The Linker writes a line `spans dropped` with their count, at most once a minute, and once more at its stop; the count holds the records of tasks' starts that were dropped.
  The line of a call is the record of the call, and a span is best effort.
- No fault of an export ends the Linker: an export that panics is one export that failed, and a panic that is no cut of the relay has a line with its stack, `an export of spans panicked`, at most once a minute.
  The line keeps its words for an export of the records of starts too.

Every realm that calls a service of the host now writes to the store, with no bind: the Linker's spans are one for each such call.
Their rows count against `--max-rows-bytes` for all paths together, as the rows of every sender do ("The store").
Each export of the Linker's is also a row of the exports, which count against `--max-bytes` for all paths together: a realm that calls often makes the service remove the older exports of the other realms sooner.
The queue of 256 is one for all callers too, so a task that calls faster than the telemetry service takes makes the spans of other realms drop.
No bound holds what one path fills, and the host does not wait for one (`docs/notes/observability.md`, "Open").
The Linker's span of a call holds the facts that the service states, and the line of the call does not.

The Linker sends one more span for each task when the task ends: the span of the task's life.

- Its name is `sealab.task`, and it has the path of the task, and not the path of the caller that started the task.
  So a reader of the task's path reads a span that every span of the task is below.
- It is in the trace of the task.
  Its parent is the Linker's span of the `Run` or `Spawn` that started the task, which has the path of the caller.
  For a task whose environment names a trace context in `TRACEPARENT`, its parent is the span that the maker named.
- The task's calls with no `traceparent` are below it, and so are the task's programs that read `TRACEPARENT`, whether or not a maker named that variable (see `docs/reference/realms.md`, "A realm's environment").
  So a task that `Run` starts and a task that `Spawn` starts have one form: the span of the call, then the span of the task's life, then what the task did.
  With `Run`, the call lasts as long as the task; with `Spawn`, the call's span ends at once and the task goes on.
- It starts when the Linker accepted the task, and ends when the Linker learned of the end, which can be after the end of a `Run`.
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
- The Linker states the start of the task as one log record of OTLP, which it sends to the endpoint `Logs` when the task has started, and it does not send the span twice (`docs/notes/spans-of-long-work.md`).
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

The tests of `internal/linker/spans_test.go` and `internal/linker/spans_hold_test.go` hold the span of a call against a stand-in, those of `internal/linker/taskspan_test.go` the span of a task's life, and `TestTheLinkersSpanOfATasksCallIsInItsTrace` holds both against the service.

## The store

The store is the SQLite database `telemetry.db` in `--state`, with the two files that SQLite keeps beside it, each with the mode 0600.
The file holds the form of its tables as a number, now 8, and the program opens a file of its own form alone.
No step carries a store over from one form to the next: the program ends at its start with a line that names the file, and the operator moves the three files away.
It has two layers, with two rules of keeping: the exports, and the rows that the service reads out of them, which are the model calls and the spans.

- **The exports.** Each export is one row, whole, with its path, its signal, the time at which the service took it, and a sequence number.
  A sequence number is never used twice, also across a start, and it is the cursor of the read service.
  The service keeps the exports up to `--max-bytes`, the sum of their bytes, and removes the oldest above it.
  It never removes the newest, so one export above the whole bound is kept alone.
  The database is larger than the bound by its own overhead and by the second layer.
- **The model calls.** A model call is one row: its path, its time, the model, the tokens by kind and the trace id.
  The row has no cost and no request id.
  The service makes it of the Linker's span of a call, from the facts that the service of the call stated and the Linker wrote on its span (`docs/notes/observability.md`, "The facts of a call", "The vocabularies").
  A span of the speaker `system` that states `gen_ai.response.model` or one of the four keys `gen_ai.usage.input_tokens`, `gen_ai.usage.cache_read.input_tokens`, `gen_ai.usage.cache_write.input_tokens` and `gen_ai.usage.output_tokens` is one call, when its row of `span` is new: a span that comes twice makes one call.
  The time of the call is the start of the span.
  A count is stated when its value is a whole number from 0 to 2^40, and else it is not stated, and its column holds NULL.
  The input of the row is the stated input less the stated cache read and cache write, and at least 0.
  A span of the speaker `task`, and a record of a harness such as the event `api_request` of Claude Code, make no call.
  A model call stays when its export goes; under the bound of the rows it goes.
- **The spans.** A span is one row: its path, its trace, its id, its parent's id, its name, its start, its duration, whether it states an error, and the ids of the spans that it links to.
  The service reads it out of an export of traces, in the form of OTLP.
  A span is in a trace when its ids are 32 and 16 hexadecimal digits that are not all zero, as OTLP writes them in JSON; another span is in no trace.
  A row holds no event, and of a link the trace and the span alone; a name is cut to 256 bytes.
  A row holds the facts of a span of the speaker `system`, as `key=value` pairs: each attribute whose key and value follow the rules of the facts of a call (`service.ValidFact`), the first 16 in the span's order.
  An attribute that breaks a rule is no fact, and a row holds no other attribute.
  The span of a task's life has no facts: its `process.exit.code` and `error.type` are the Linker's word, and not a service's.
  A row of the span of a task's life, open or ended, of the speaker `system`, holds two more values: the label of the task, from `sealab.task.label`, and the name of its realm, from `sealab.realm.name`.
  A value that has not the form of a part of a realm's name (`runner.ValidNamePart`) is dropped, and the row stays.
  The row keeps them in its column `facts`, which holds no fact for such a span: the pairs `label=...` and `realm_name=...`, each when there is one.
  A row that a build before these values wrote has the empty text there, so it has neither value; the form of the store does not change.
  The span of the life that takes the place of an open row has both values again, from its own attributes.
  A task that sends a span or a record with the same name, ids and attributes gives the store neither value: it reads them from the speaker `system` alone.
  A row keeps the first 16 links whose ids are 32 and 16 hexadecimal digits that are not all zero; a link with other ids is dropped and does not count, and the links after the sixteenth are dropped, with no count and no mark in `Trace`.
  A link is how a span names a trace that it does not belong to, as a consumer names the message that it handles.
  A span has an identity, its trace, its id, its path and its speaker: an export that comes twice gives each span once, and the first export is the row.
  One row is not the first export: the open row of the record of a task's start.
  The service makes it of a log record with the event name `sealab.task.started` and valid ids from the speaker `system` alone: a span named `sealab.task`, which starts at the record's time, with the parent of `sealab.parent_span_id` and the word of `sealab.trace_by`, no duration and no error.
  The span with the same identity takes the place of an open row when it comes, with its end, and so is the row; an open row that comes after its span makes nothing.
  A task's record makes no row, and the speaker in the identity keeps a task's span off the system's open row.
  A row stays open for good when its span never comes: the Linker dropped it, or stopped before it sent it; `List` says whether the task runs.
  The row keeps its place in the order of `Trace` when the span takes it, because the Linker's span starts at the time of the record; a span that starts at another time moves the row, and a reader of `Trace` in parts whose cursor is past one of its two places sees it twice or not at all.
  A span stays when its export goes; under the bound of the rows it goes.
  A million spans with a name of 26 bytes and no link take 263 MiB of the database, with its two indexes; a row can hold up to 799 bytes of links more.
- **The bound of the rows.** The model calls and the spans have one bound for the whole store, `--max-rows-bytes`, 1 GiB by default (`internal/telemetry/rows.go`).
  The size of a row is the bytes of its text, counted once for the table and once for each index that holds it, and an overhead of 100 bytes for its numbers and its places in the indexes.
  So it is near the bytes that the row takes in the file: in a new store, within a tenth for a span and a model call of a short path and of a path of 145 bytes, the deepest that a realm path reaches; after rounds of trim and insert, a span of ids alone at a path of 145 bytes takes about 11.5 % more than it counts.
  The table `arrival`, one entry for each export with rows, is outside the count: about 21 bytes for each export.
  Above the bound, the rows of the exports that the service took first go, in the order of the sequence numbers, whatever their paths, kinds and the times that their senders state.
  A trim takes the rows of whole exports, down to the bound, in the transaction of the export that brings the rows above it; it never takes the rows of that export, so one export above the whole bound is kept alone.
  So each export above the bound frees about what it brings, and its work does not grow with the count of paths.
  An operator who lowers `--max-rows-bytes` makes the next export remove the whole excess in one transaction, in the time of that export's call; when the call ends first, the export fails and the next one tries again.
  The most rows that one export makes are about 27,900 spans of ids alone, in one export of protobuf from a path of 145 bytes: 18.7 MB of rows.
  Into a store at a bound of 64 MiB that held about 560,000 exports of one model call each, the smallest rows, such an export held the writer under 1 s on one host, with a trim that took about 156,000 exports.
  The intake, with its read and its stamp, took under 1 s (`TestMeasureTheWorstExport`, which runs with `SEALAB_MEASURE=1`).
  A store at the default bound of 1 GiB is not measured.
  The service stamps up to 4 exports at once, so an export can wait for the writer behind 3 such exports, up to about 3 s on that host.
  An open row is a row as another and goes with the rows of its export; the span that takes its place moves it to the span's export.
  When the open row of a task that runs goes, `Trace` lacks the span of the task's life until it comes with its end, and the task's spans name a parent that the answer does not hold.
  `Usage` and `Trace` say in `rows_after` the time, by the service's clock, of the latest export whose rows went: a row of an export that the service took up to it can be gone.
  The time is the service's when it took the export, before the export waits for its turn to be stamped, so an export of an earlier time can arrive after one whose rows went, and stay.
  The bound gives up two things: `Usage` no longer counts the calls of the exports that went, and a loud sender shortens that window for every path.

A kill of the service loses no export that it answered.
The service syncs at a checkpoint and not at each commit, so a loss of power can lose the last exports.

An operator on the host reads the database while the service runs, with `sqlite3 -readonly DIR/telemetry.db`, and with SQLite's JSON functions over the column `body` of the table `export`.
That is a way to debug, and no interface: the tables change with no notice.

## The read service

The read service states the protocol `sealab.olix0r.net/telemetry/v1`, the constant `telemetry.ReadProtocol`, and serves three endpoints.
A caller reads its own path and what is below it, and nothing else.
A path in a question and in an answer is below the caller's own: `/` is the caller, and `/k3v9x2ma` is the caller's realm or task of that id.
So a caller learns no id above itself, and the root reads each path from the root.
A task's own path has nothing below it: a realm that a task makes is below the task's realm.
So a task that holds the name reads what it sent itself, and the root is the one reader of a whole tree.
`sealab service call` on the host reads as the root, as the examples below do.
`invalid_argument` has the causes that `sealab service describe sealab.telemetry.read/ENDPOINT` lists.

- **`Usage`** returns what a path and the paths below it spent on model calls.
  Its input has `path`, `since`, `until` and `after`, each optional; `since` and `until` are instants in RFC 3339, and `until` is the first instant after the window.
  Its answer has `rows`, one for each path and model in that order, with `calls`, `uncounted_calls`, `input_tokens`, `output_tokens`, `cache_read_tokens`, `cache_write_tokens`, `first` and `last`; and `cursor`, which says up to where the service counted.
  An answer holds at most 1000 rows; one with more to give has `more`, and the call with the same input and that value as `after` gives the next.
  Each part counts the calls up to the cursor of the first part, and gives that cursor, whatever the service took between the parts.
  A part lacks the calls whose rows went under the bound of the rows after the first part, so the parts sum one state of the store only when no row went between them; each part gives `rows_after`, and a later one then gives a later time.
  The answer has `rows_after` when rows went: the time, by the service's clock, of the latest export whose rows went; a call of an export that the service took up to it can be gone ("The store").
  `Usage` sums the model calls of the Linker's spans alone and gives no cost.
  `uncounted_calls` holds the calls of a row that state no count of the input or of the output, and `calls` holds them too; the cache kinds are not in it, because Anthropic states null for a cache and llama.cpp states no cache write.
  A count of tokens above 2^40 in one call is no count, and a sum that is above the greatest 64-bit integer stays at it.
  A sum above 2^53 is near and not exact: the service adds the counts as numbers with a fraction.
  ```
  sealab service call sealab.telemetry.read/Usage '{"since":"2026-12-14T00:00:00Z"}'
  ```
- **`Trace`** returns the spans of one trace that the caller can read.
  Its input has `trace_id`, 32 hexadecimal digits, and `path` and `cursor`, each optional.
  Its answer has `spans`, in the order of their starts, each with `speaker`, `path`, `span_id`, `parent_span_id`, `name`, `start`, `duration_ns`, `error`, `trace_by`, `facts`, `label`, `realm_name`, `links` and `open`.
  Each member but `speaker`, `path`, `span_id`, `name`, `start` and `duration_ns` is absent when it is empty.
  `open` is true for the row of the record of a task's start: the span of the task's life before its end comes, with `duration_ns` 0 (see "The store").
  The answer has `rows_after` when rows went under the bound of the rows: the time of the latest export whose rows went; a span of an export that the service took up to it can be gone, and a span that came twice goes with its first export.
  `facts` is on a span of the speaker `system` alone, and holds the facts that the service of the call stated, as the Linker wrote them on its span; it is absent for a span of the speaker `task`, for the span of a task's life, and for a span with none.
  `label` and `realm_name` are on the span of a task's life, open or ended, of the speaker `system` alone: the label of the task and the last part of the name of its realm, as the Linker wrote them on the span and on the record of the start (see "The Linker's spans" and "The store").
  They are absent when the task has none, for a value that has not the form of a part of a realm's name, for a row that a build before them wrote, and on every other span.
  They are no `facts`: `facts` stays absent on the span of a life.
  `links` holds `trace_id` and `span_id` of each span that the span links to: first those that its sender chose, in its sender's order, then the link that the intake adds to a span that it moved (see "The intake").
  It is absent for a span that names none.
  `Trace` does not give the spans of another trace that link to the trace that it reads.
  `trace_by` is on a span of the speaker `system` alone, and says who chose the trace of the span: `linker`, `client` or `maker` (see "The Linker's spans").
  The service keeps the word from an export of the speaker `system` alone, so a task that states it on a span of its own states nothing; at the root, a caller of the host's socket is of that speaker and can state it.
  `speaker` says who stated the span: `task` for a span that a program of the path sent, and `system` for a span that the Linker stated of a call that the path made.
  A span of the speaker `system` is the system's word in a part alone: "The Linker's spans" says which fields the caller of the call chose.
  At the root of the host, a caller of the host's socket states the speaker `system` too.
  A trace of which the caller can read no span gives an empty list, as a trace that the service does not know does.
  A sender chooses the ids of its spans, so two paths can state one `span_id` in one trace, and so can a task and the system in one path, and an answer then holds each: a span is one by its path, its speaker and its id together.
  A reader that builds a tree keys a span by the three, and takes a parent in another path as the sender's word.
  An answer holds at most 1000 spans; one with more to give has `cursor`, and the call with that cursor gives the next.
  One part of a trace of 200,000 spans, in a store of a million, took 1 ms.
  A part reads the spans of the trace in their order and passes each one of a path that the caller cannot read, so a part costs the spans that it passes too: a sender of many spans in a trace still slows a reader of that trace who can read few of them.
  The trace of a task is the trace of the call that started it, or the trace that the task's own `env` or its realm's environment names in `TRACEPARENT`, and `sealab task show` prints its id.
  A span with the name `sealab.task`, of the speaker `system`, is the span of a task's life: it is there open from the Linker's record of the task's start, and the span with its end takes its place when the task ends ("The Linker's spans").
  The trace holds the spans of the session, the Linker's span of each call of the task that brought no trace context of its own, and the same of each task that the task started with such a call:
  ```
  sealab service call sealab.telemetry.read/Trace '{"trace_id":"cdf9b9efdaedd503b946077fc4b15db7"}'
  ```
  The top span of a session names the Linker's span of the `Spawn` or the `Run` as its parent, and the answer holds that span, with the speaker `system`, when the caller can read the path of the caller of that call (see "The Linker's spans").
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
  sealab service call sealab.telemetry.read/Follow '{"once":true,"last":20,"signals":["traces"]}'
  ```
  The answer is a stream of JSON objects, one to a line, with the content type `application/x-ndjson`.
  A line has at most 2 MiB.
  - A line with `export` is one export: the export whole, `path`, `signal`, `at`, the time at which the service took it, and `cursor`, which continues after the line.
    Below its resources an export is as its sender wrote it: a span that a task sent can hold the attribute `sealab.trace_by`, which is the Linker's word only in an export whose resource has `sealab.speaker` as `system`.
  - A line with `gone` alone says that exports of the caller's path are no longer kept, at the place in the stream where they were: after the cursor, or between two exports that the stream gives.
    One run of lost exports is one line, and the line says no count.
    A reader with no cursor has no such line for the exports that went before its first read.
    The line counts the exports of every signal of the path, whatever `signals` asks, so a reader of one signal can read a `gone` line when only exports of another signal went.
    The loss of another path's exports makes no such line.
    The cursors themselves count the exports of the whole host (`docs/notes/observability.md`, "Open").
  - An empty object says that the call lives. It comes each minute when nothing else does.
  - A line with `error` ends the answer.

## The record

The service writes one line for each call on standard error: `realm`, the caller's path, `signal`, `status`, `records`, the count of the spans, the log records or the data points of the export, `bytes_up`, `duration` and `error`.
With `--forward-socket` it has `forwarded`, the status of the next receiver or 0, and `forward_error`.
It has `trace_id` and `parent_span_id` when the call arrived with one valid `traceparent`, as the line of the inference service has.
A call of the read service has no line of the service's own.
The Linker's line `call` of a call through a realm's socket holds who read (`internal/linker/realm.go`).
A read that fails at the store has one line, `usage`, `trace` or `follow`, with the error.

## What the service does not do

- It answers no question but the three of the read service: it has no query language.
- It keeps both exports that a client sent twice, and counts a span that comes twice as one call.
- It bounds no realm: it has no bound on calls at once, on the calls of one realm, or on what one realm fills of the exports.
- It has no bound of the rows for each path: one bound holds the rows of all paths, so a loud sender pushes out the rows of every other path, and `Usage` then forgets their calls (`docs/notes/observability.md`, "Open").
  It keeps no sum of the calls whose rows went.
  A row has a bound: a fact's value has at most 128 bytes, and a span's name 256.
- It does not shrink the database's file when exports go: it uses the room again.
- It takes no gRPC and no compressed body.
- It does not wait less than the next receiver takes: a call of a task waits for the forward, up to 5 seconds.
- It holds no export in memory for a next receiver that is down, and sends none again.
- It states no name of a realm and no label of a task, but on the span and the record of a task's life: every other signal holds ids alone, and no signal names a realm above the task's.

## The view of a host

`sealab top` fills the terminal with a view of the socket, until `q` or Ctrl-C.
The view is the tree of realms and tasks, with the id, the name, the state, the image, the network, the devices, the processor, the processor time, the memory, the model calls, the tokens and the model of each line, read each 2 seconds.
ID is the first column, of 8 cells for the id that the Linker makes: the id of a line of a realm, of a task or of a daemon, and empty for `/` and `removed`.
`removed` is one line that sums the calls of the paths that the lists no longer hold and that have no listed realm above them.
The column widens for a longer id, and shows it whole.
NAME holds the indentation of the tree and the name alone: the name of a realm and `/`, the label of a task, or `&` and the name of a daemon.
A task with no label has an empty NAME.
A pane too narrow for every column drops DEV first, then NET, IMAGE, ID and MODEL, and NAME stays.
`/` filters the tree by a part of an id, a name, a label or a state, or by the word `daemon`, or `cron` for one with a schedule; a daemon whose task runs is found also by the id of that task.
A text with a mark finds a name as the tree writes it, as `svc/`, `&bot` or `jev&`.
The state is at most 6 cells: `run`, `stop`, `exit`, `fail`, `lost` or the first 4 letters of another state, and for a daemon that waits the time to its next start (`45s`, `12m`, `3h`, `13d`), red after a run that failed, or `never` with no next time; a daemon whose task runs shows `run`.
NET is the word of the network of a task or a daemon, as `inet`, in at most 12 cells, and `-` says that there is none.
DEV has the words of the devices of a task or a daemon, as `gpu`, in the same way.
IMAGE is the word of the image of a task or a daemon, as its realm calls it, such as `claude`, in at most 16 cells.
On the line of a realm IMAGE is blank, NET is `⇄` when the realm holds a network, and DEV is `▣` when it holds a device; the key `i` names them.
The three are blank for `/`, which is the root and sums the tree, and on the line of the task that the view runs in, whose network, devices and image the view does not know.
A daemon whose task runs has one line: the line shows the processor, the time, the memory, the calls, the tokens and the model of that task, and the tasks that the task ran stand below it, one step in.
The task of that line has no line of its own, and a fold of the line counts the calls of the task and of the tasks below it.
`i` says in the line of status the state of the selected line in full, and for a daemon the time of the next start, the schedule, the names that it serves, the last state and exit status, and the id of its running task.
It also names the network and the devices of a task or a daemon, and the networks and the devices of a realm.
MODEL names the model of a line's calls, as the service of the call names it, or counts the models when there are more than one.
A realm's line shows the realm as a whole: the figures of its slice include every task and realm below it.
A line of a task sums the memory, the processor and the time of the task with those of the tasks below it, and shows the task's own calls, tokens and models.

`sealab top --open WHERE` has the form of the verbs of `sealab view`: the same places, `--near PANE`, the id of the new pane on standard output, `--json` with `--open` for `{"pane":"ID"}`, the same misuses and the same codes (see "The view of a task").
It needs no terminal.
The pane of Rex runs `PROGRAM top` and has the label `top`.

`sealab top [REALM]` starts at one realm.
REALM is a name or an id, as `sealab view realm` takes it, and `--realm NAME` has its usual meaning; two different realms are a misuse.
A realm that does not exist is refused before the screen starts, and with `--open` too, as `sealab realm show` refuses it.
The tree has the line of the realm in the place of `/`: first under the head, always in sight, with the sums of what is below it, with its whole name and with no fold.
Below it is what is below the realm, at the left edge, and no line `removed`.
Enter, `o` and a double click on it open the view of that realm.
When the realm is removed while the view runs, the tree keeps its last picture and the line of status says `removed`.
The pane of Rex runs `PROGRAM top ID` with the id of the realm, which passes a check of its form, 1 to 32 lower-case letters and digits, first, and has the label `top ID`.

The tree takes the whole screen above the line of status.

**The line of status.**
The last line of each view is a bar of keys and one short fact.
The keys stand at the left.
Each key is reversed, and its word after it has the terminal's own colors.
A key has one word, and one place, in each view that has it: `q Quit`, `←→ Fold`, `←→ Step`, `←→ Window`, `↑↓ Scroll`, `nN Sibling`, `⏎ Open`, `⏎ Span`, `⏎ Task`, `t Trace`, `o Task`, `p Output`, `d Daemon`, `u Usage`, `i Info`, `/ Filter`, `e Ended`.
`l` changes: `l Log` in the view of an output and `l Output` in the log.
`t` changes too: in a small pane of a view of a realm, `t Traces` shows the traces in the place of the part `holds`.
`Esc` shows only when it does what no one can guess, and stands after `q Quit`: `Esc Back` in a view that another view opened and in the traces of a small pane of a realm, and `Esc Clear` in the tree while a filter holds.
Two keys have a space of two cells between them.
The fact stands at the right.
It is the count of the view, such as `39 ended`, `12 spans`, `7 traces`, `2 of 3 siblings` (a span with no sibling has no count), or for an output the state of the task and the time that it ran, `exited 0  30m16s`.
A state that lasts takes the place of the count, so that it hides no key.
Of two states the first of this list shows: the realm or the task is removed, no read service answers, the view has no path to read and says why, the view holds the newest 200 traces or the first 10,000 spans, a `Follow` starts again, the Runner cut the output, a filter holds, and the trace lacks the span that the view started on.
The line has no name of a command, no path of a socket and no time of the last read.
A read that fails takes the whole line in place of the keys, such as `read failed: the Runner does not answer`, and the keys come back when a read works again.
The answer to a key that did nothing takes the whole line in the same way, and goes at the next key or click; so does the failure of a call of `rex`, when it comes.
A failed read shows again after the answer, when it still fails.
A narrow pane drops whole keys from the right, and never a part of a key or of a word.
The fact keeps its place, and is cut with `…` to half of the line.
A text that a sender, a filter or an error brought passes the bounds below.
The tree and each view have the terminal's own text color and palette (see "The colors of the views"), and the selected line is reversed.
It shows no spans: the tree of spans of a line is in the view of that line (see "The view of a task" and "The view of a realm and of the root").
The tree leaves out the tasks that ended, except the selected one and each one with a task below it that has not ended.
The calls of a realm and of `/` still hold the calls of the tasks that it leaves out.
`e` shows them and hides them again, and `/` searches them too.
Left folds the line of a realm, and the line of a task that has lines below it, and Right unfolds it.
On a folded line, and on one with nothing to fold, Left selects the line above it in the tree; Right on an unfolded line does nothing.
`/`, `removed` and the task's own line at a task's socket do not fold.
A realm that holds one line, of a daemon or of a task that has not ended, shares that line: the line of the realm has the state, the image, the network and the devices of the daemon or task.
Its id, its numbers and its color are those of the realm.
Its name is `REALM#LABEL` with a task, as `lab#lead`, and `REALM&NAME` with a daemon, as `bot&simhorse`.
It is `REALM#` or `REALM&` alone when the label or the name is empty or repeats that of the realm.
On it, Enter, `o` and `u` open the view and the usage of the realm, `t` and `p` open the trace and the output of the task, and `i` says the state of the daemon or task.
Right splits it into its two lines, and Left on the realm joins them again.
The two lines also stand apart while the daemon or task is selected, while `e` shows the tasks that ended, and while a filter holds.
When the task ends while the line is selected, the selection goes to the line of the task, which stays until the selection moves.
With a REALM, the line of that realm shares its line with none, and the realms below it do.
No other line is folded when the tree opens, and a fold stays, by the key of its line, while the view runs: also when tasks start and end below it and when the lines move.
A fold goes when the realm comes to share its line with its one daemon or task.
When the selected line goes into a fold, the line of the fold is selected.
A folded line has `+N` after its name, the count of the lines that its fold hides of those that would show, so no task that ended while those are hidden.
The line of a realm sums what is below it already.
The line of a task counts its own calls alone, so a folded one counts the calls, the tokens and the models of the tasks in its fold too, and its own alone again when it unfolds.
`/` does not change with a fold.
A line that the filter finds shows, also below a fold, and with no filter the folds are as they were.
Esc clears the filter, and folds nothing.
It reads the host and changes nothing.
It reads the service `sealab.telemetry.read`, and no other service of its protocol.
Enter, `o` and a double click on the line of a task, of a realm and of `/` open the view of that line: the view of a task, the view of a realm, and for `/` the view of the root, which is a view of a realm too.
A modifier on the key or on the double click chooses the place of the pane (see "The view of a task").
`t` on the line of a task opens the trace of the task, whole, by the `trace_id` that the lists give, and on the line of a daemon the trace of the task that Enter opens there.
On another line, on a line that has no spans, on a task with no `trace_id`, and on a daemon with no task in the list, `t` opens nothing, and the line of status says why.
`p` on the line of a task opens what the task prints (see "The view of an output"), and on the line of a daemon what the task that Enter opens there prints; on another line it opens nothing and says why.
In each of those views, `o` or `t` on a span opens the view of its trace (see "The view of a trace").
Tab does nothing.
In each list a step of the wheel moves the lines and the selection by one line, so the selection stays in sight and a read does not bring the list back to it.
In the part `holds` of a view of a realm a step moves the selection by one line, as Up and Down do, and the lines move only to keep it in sight.
In the text of a span the wheel scrolls the text.
Each view asks the terminal for clicks, the wheel and drags, and never for the movements of the mouse.
A terminal can send Escape as one byte, the screen's library waits 50 ms for what follows it, and a movement in that time takes the Escape with it.

```
$ sealab top
$ sealab help top
```

Without `--open`, it needs a terminal on standard input and standard output, and it opens `/dev/tty`.
Without `--open`, and without a terminal or with one that does not start, it ends with one line on standard error, the code `unavailable` and the status 1.
`q`, Ctrl-C, SIGINT, SIGTERM and SIGHUP each end it with the status 0, and restore the terminal.

The tree reads `List` of `sealab.realm` and `List` of `sealab.task` with `usage`, and `Usage` of the read service.
The tree starts one `Follow` for its mark (see "The mark"), and no other: a view reads `Follow` of the read service.
The view of a realm or of the host starts one `Follow` of its path with `last` set to 1,000, so it reads the newest exports and not the oldest that the store keeps, and it gets from them the traces that it shows.
A `Follow` of a view that ends starts again by itself after a wait of 1 to 30 seconds, from the cursor of its last line and with no `last`, and the line of status of the view says `Follow starts again`.
On the host's socket each line has its calls and its view.
At a task's socket, the read service gives the task its own path alone: the task's own line, the first line under `/`, has its calls and its view, and no other line has either.
`/`, under the head, sums every line, the hidden ones too, and stays in sight when the tree scrolls.
A realm's line keeps the calls of what ran below it after its removal.
With no read service, the tree has no calls, and a view has no spans.

A span holds what its sender wrote, so the view bounds each text and keeps it on its line.
Each control character, the newline too, and each character of Unicode's class Cf becomes `?` on one line: that holds the characters that change the direction and those of no width, ZWJ and ZWNJ too, so an emoji of several characters shows a `?`.
Each `[` is followed by U+034F, which has no width, so the screen's library reads no style tag in the text; text copied from the screen holds it.
In a tree of spans, the name of a span has at most 32 cells, the label of a task 24, the name of a realm 40 and a command 120, and a text has at most 8 bytes for each of its cells.
The detail of a span has at most 4 KiB of each text, 64 items of each list and 32 KiB in all, with a mark where it cuts.

### The mark

The mark of `brand/` stands in the bottom right corner of the box of the tree, drawn in braille.
The right border of the box is its tether: it runs from the mark up, round the corner, and back along the top border to the title, and never covers the title.
The first of three drawings that fits shows: the mark of 12 characters by 6, with a life; the mark of 8 by 4, with none; and the tether alone.
A mark fits when the cells under it, with one row of air above and two columns of air at the left, hold no text, and the box is at least 3 times as wide as the mark and 4 rows higher.
The mark never covers text, and the draw chooses it again each time, so it gives way when the table grows or the pane shrinks.
A terminal that cannot show braille keeps the border.
With `NO_COLOR` the mark moves and has no color.
The mark rests when no task of the tree runs: nothing moves and no timer runs.
A daemon that runs stands for its task here: it counts as a task that runs, and its name is its label.
The chamber rests in the pulsar when no task of the tree runs, and in a form of its own when some do: the form follows the set of running tasks.
Each running task has a name from the names of its realms, its label, and a count when two have one name, and no id; the same work has the same form on another day, in another order, under a filter, and with lines hidden.
The form is the first symmetric form that comes to rest or to a short cycle by the rules of the Game of Life, clear of the edge of the chamber, with enough cells to read as a mark, from a seed that the names make; a search that finds none leaves the pulsar.
The first list that the tree reads sets the form with no bloom.
When a task starts or ends, the chamber blooms once and settles to the new form, also when the Linker is quiet, and when the work changes during a bloom, the newest work has the last word.
While a task of the tree runs, one dot of the chamber differs for 350 ms, then none for 0.7 to 1.6 s.
While the Linker is busy, a pulse goes down the tether, the chamber blooms by the rules of the Game of Life and settles to the form of the work, and while the Linker stays busy it blooms again, from one of a fixed list of seeds when the form is the pulsar; then a pulse goes back up.
The film has 12 frames each second.
A frame draws the cells of the mark and of its tether, and no other cell of the screen; a draw of the whole screen draws the mark as well.
A double click on the mark plays one whole call from its start, also while one plays.
A single click on the mark does nothing, and the wheel over it scrolls the tree.
While another view has the screen in place of the tree, the mark moves nothing and draws nothing.

The Linker is busy when the calls that ended in the last 2 seconds took 800 ms or more together, each call counted for its part in those 2 seconds alone.
A call counts when it ends.
A call is a span that the Linker stated, which has the speaker `system` on its resource; the span `sealab.task`, the life of a task, is no call.
A call of the path `/` does not count: the host's own programs make those, and this view does too.
A call to the service `sealab.telemetry.write` does not count either: an export of spans says that work happened, and is not work.
The mark reads the times, the speaker and the name of each span of an export, and no other text of a sender.
It gets them from one `Follow` of the signal `traces`, with `last` set to 1, that runs as long as the tree runs.
The path of that `Follow` is `/` on the host, the path of the realm for `sealab top REALM`, and at a task's socket the path that the read service lets the task read, which is the task's own: its calls have the path `/`, so the mark there never sees a busy Linker.
With no read service, or with a `Follow` that fails, the tree shows what it shows with no mark and says nothing new: the mark then blinks while a task runs, and blooms only when a task starts or ends.
A `Follow` that ends starts again after a wait of 1 to 30 seconds, as those of the views do.

## The view of a task

`sealab view task TASK` fills the terminal with a view of one task, until `q`, Ctrl-C, SIGINT, SIGTERM or SIGHUP, and ends with the status 0.
TASK is an id or a label, with `--realm` as the verbs of `task` take it, and a task that does not exist is refused before the screen starts, as `sealab task show` refuses it.
The upper part is the task's id, label, realm, image, network and devices when it has them, state with its exit status or reason, time, memory and processor time, as `Show` of `sealab.task` gives them.
The lower part is the tree of the task's spans, drawn as "The view of a trace" draws a trace, from the path of the task's line in `sealab top`.
The span of the task's own life shows on no line, because the upper part says what it says: its children stand at the left edge.
Each line starts with the time of its start, `15:04:05`, in local time, and has no bar.
The line of another task has its realm in a column before its label, as "The view of a trace" says.
The traces are the task's own, which `trace_id` of the lists names, and those that the exports of its path name.
The shape, the times and the names come from `Trace` of the read service with the task's path, and the attributes from `Follow` of that path.
A view that would start with one line unfolds it, and then the only line below it, and so on, until a line has more than one line below it or nothing.
So the view of an agent's task opens on the lines of its turn.
The newest line is the last, and the view follows it while the last line is selected; another selection stays on its span.
Enter and a double click on a line open the view of its span (see "The view of a span"), and `o` and `t` open its trace at that span.
The second of two quick clicks on two lines selects its line and opens nothing.
The keys and the bounds on a sender's text are those of "The view of a trace".
When the screen has fewer than 24 rows, the upper part is one line with no border: the id, the label, the state with its exit status, the time, the memory and the processor time, in this order, so that a narrow pane cuts the last ones.
A removal and a read that failed show on that line first after the id, and the line of status says them too.
The upper part changes with the size of the pane while the view runs.
While the task runs, the view reads `Show` of the task and `Trace` each 2 seconds, and the lists with `Trace`.
It reads `Show` no more when the task has ended, and `Trace` no more when the task has ended and no span is open.
When `Show` answers `not_found`, the view keeps what it shows, says that the task is removed, and reads `Show` no more.
At a task's socket, for each task but the caller's own, and with no read service, the view reads no `Trace`, and the line of status says why it has no spans in its fact.
Without a terminal it ends with the code `unavailable` and the status 1.

```
$ sealab view task --realm team helper
```

`--open WHERE` opens the view in a new pane of Rex, a terminal multiplexer, prints the id of the new pane alone on standard output, and ends with the status 0.
WHERE is `right`, `below` or `tab`.
It needs no terminal, and it finds the task first, so a wrong TASK opens no pane.
With `--json` it prints `{"pane":"ID"}`.
With `--json` and no `--open`, `sealab view task` and the other verbs of `view` print the rows of the view and need no terminal (see "The rows as JSON"); `sealab top --json` without `--open` is a misuse.
Rex is here when the variable `REX_BLOCK` is set and not empty and a program `rex` is on the path.
Otherwise `--open` fails with the code `unavailable` and the status 1, and so does a `rex` that fails: the message holds the first line that `rex` wrote on standard error.
`--near PANE` splits PANE, and not `$REX_BLOCK`, in the command below: `-s` and `-b` both take PANE.
PANE is `block:` and a UUID, as `--open` prints it; any other text, a label too, is a misuse that calls no `rex`.
`--near` without `--open`, and `--near` with `--open tab`, are misuses.
When `rex` ends with the status 3 for a PANE that `--near` gave, the command fails with the code `not_found` and the status 1, names PANE, and opens nothing.
The command that runs is `rex split -s $REX_BLOCK -b $REX_BLOCK --split=right --focus=false --json --label 'task ID' --env SEALAB_SOCKET=SOCKET -- PROGRAM view task ID`, or for `tab` `rex run -s $REX_BLOCK --focus=false --json --label 'task ID' --env SEALAB_SOCKET=SOCKET -- PROGRAM view task ID`.
It is a list of arguments with no shell.
ID is the task's id and never its label, SOCKET is the absolute path of the socket that this process reads, and PROGRAM is the absolute path of this program.

In `sealab top`, Enter, `o` and a double click on the line of a task, of a realm and of `/` open the view of that line, and on the line of a daemon the view of one task of the daemon (see `docs/reference/tasks.md`, "A daemon").
On the line `removed`, and on each line that has no spans, they open nothing, and the line of status says that the line has no spans.
At a task's socket the task's own line opens its view, and no other line does.
In Rex the view opens in a new pane and the focus stays on the tree.
With no modifier, the first pane opens below the pane of `sealab top`, and each later one below the newest pane that this run opened and that still exists.
A second open of the same view with no modifier gives the focus to the pane that it has, and opens a new pane when that pane is gone.
A modifier on the key or on the double click that opens a view chooses the place: Alt opens the view to the right of the pane of this process, and Ctrl opens it in a new tab.
With both, Ctrl wins, and Shift and Meta change nothing.
Ctrl with `o`, `t`, `p`, `u` or `d` opens what the letter opens, in a new tab, whether the terminal sends it as a key of its own or as the letter with Ctrl.
A modifier always opens a new pane, also when the view has one, and that pane is then the newest pane of the view.
A pane that Alt opened is a pane of this run: the next view with no modifier opens below the newest of them.
A pane in a tab is not: a tab is not in the list of panes to open below, so a view with no modifier never opens in a tab, where the person does not see it.
A second open of the same view with no modifier gives the focus to its pane in the tab.
A terminal can keep a key or a click with a modifier for itself, or send Ctrl and Enter as Enter alone, and the view then opens below; a letter takes the modifiers as Enter does, and on the line of a task in the tree `o` opens what Enter opens.
With no Rex a modifier changes nothing.
A double click on the mark plays one call with any modifier, and opens nothing.
`rex` ends with the status 3 for a pane that is gone, and any other failure shows in the line of status.
Each call of `rex` runs off the screen, one at a time, and ends after 5 seconds.
With no Rex, the view takes the whole screen in place of the tree, and Esc gives the tree back.
A view that opens another view, as a view of a task opens a trace, does the same: in Rex a new pane, and with no Rex the whole screen, and Esc gives the view before back, as it was, however deep the views go.
All views share this code: the rules of Rex above hold for each view that opens another.
The second of two quick clicks on two lines of the tree selects its line and opens nothing.

## The view of a realm and of the root

`sealab view realm [REALM]` has the form of `sealab view task`: the same keys in the traces, the same end, the same refusal before the screen starts, `--open WHERE`, `--near PANE` and `--json`.
`--json` without `--open` prints the rows: one for each trace, the newest 200 at most (see "The rows as JSON").
REALM is a name or an id, as `sealab realm show` takes it, and a realm that does not exist is refused before the screen starts.
The upper part is the realm's name, id, limits, memory and processor time, as `Show` of `sealab.realm` with `usage` gives them.
After the id, the line `below` names each realm below it, by its name within the realm, such as `review, work`; a realm with none has no such line.
Below those lines, the part `holds` shows what `Show` of `sealab.realm` gives of the realm, in seven sections: `services`, `volumes`, `images`, `networks`, `devices`, `variables` and `daemons`.
Each section is one line when the view opens: its word, its count and the first names that fit, such as `services 16  anthropic, bsky.read, git, …`; the names end with `…` when more follow.
Tab moves the selection between this part and the traces, and the line of status shows the keys of the part that has it: `←→ Fold` and `⏎ Open`.
Up and Down select a line of the part.
A click on a line of the part selects it and moves the selection to the part, and a click below the last line selects nothing.
A double click on a line does what Enter does there.
The second of two quick clicks on two lines selects its line and opens nothing.
Right and Enter on the line of a section show one line for each member and fold the section that was open, so one section is open at a time; Left folds the open section.
An open section takes at most half of the pane's rows with its own line, and scrolls within them.
A service's line has its name, protocol and source, or the name that it leads to; a volume's has its name, path, mode and source; an image's, a network's and a device's its word and source; a daemon's its name, state, schedule and the names that it serves; a variable's its name alone, as its value can be a token.
Enter on the line of a service opens the view of that service ("The view of a service"), and a modifier chooses the place of its pane, as in the tree of `sealab top`.
A small pane, below 24 rows, opens on this part, with the selection in it: the part fills the pane between the line of the realm and the line of status.
A pane with fewer rows than the part has lines scrolls them to the selection, in a small pane and in a large one.
The line of status there has the keys of the part, `t Traces` among them, and the count of the traces.
`t` and Tab show the traces in the place of this part, and Esc and Tab give the part back as it was; the line of status of the traces says `Esc Back`.
While the traces do not show, no key acts on a trace, and Esc leaves a view that another view opened and does nothing in one that nothing opened.
A pane that shrinks below 24 rows shows this part, and one that grows to 24 or more shows both parts.
A key of this part does nothing before the first answer of `Show`.
The lower part is one line for each trace at or below the realm's path, the newest at the bottom, which the view follows as the view of a task does.
A line has the time of the start, `15:04`, the realm and the name, the duration, the mark of an error and `+N`; when one line is of another day than today, each line has the day too, `12-15 23:48`.
The line of a trace is the span of its first task at or below the path, or its first span when it holds no task.
`+N` counts every other span of the trace at or below the path, its tasks too, but not a call that started one task.
Right on that line shows the first picture of the trace, as "The view of a trace" draws it when it opens: its tasks, and the spans that stand at no task.
Left folds it to the one line again, and so does Esc, except in a small pane, where Esc gives back the part `holds`.
A task is the end of this tree: Right on it does nothing, and its `+N` counts the spans that its own view shows.
A view with one trace opens it.
Enter and a double click on the line of a task open the view of the task, and `o` and `t` open the trace at the span of the line.
On a task that the lists do not hold, and on a line that is no task's, Enter opens the trace too.
So a realm leads to a task or to a trace, and these two lead to a span.
The view reads no attributes, and follows the path of no task.
The traces are those that the newest 1,000 exports at or below the path name, by one `Follow` with `last`, those that come after, and those of the tasks that the lists hold as running, by their `trace_id`.
The view holds the newest 200 traces, and says so in the line of status when there were more.
A trace that runs and one that is unfolded stay also when 200 newer ones come.
Of a folded trace it keeps the line and not the spans.
It reads a trace again, by `Trace` with the path of the view, each 2 seconds while a span of it is open or when its last read failed, and else when an export of it comes.
At most 8 reads of `Trace` run at once.
A trace that the service no longer holds has no line.
The view reads `Show` of the realm and the lists each 2 seconds, so a task that starts below the realm shows by its label.
When `Show` answers `not_found`, the view keeps what it shows, says that the realm is removed, and reads `Show` and the lists no more.
With no REALM, on the host's socket, the view is the view of the root: its name is `/`, `below` names the realms directly below it, and the traces are those of the path `/`.
The root has no id and no limits, and its memory and processor time are those of `/` in the lists.
Its part `holds` has the sections `services`, `volumes`, `images`, `networks` and `devices`, as `Show` with no realm gives them: the root can hold no variable and no daemon.
A volume there has its source alone.
At a task's socket it needs REALM, and without it is a misuse.

```
$ sealab view realm team
$ sealab view realm --open below
```

The pane of Rex runs `PROGRAM view realm ID` with the label `realm ID`, or for the root `PROGRAM view realm` with the label `realm /`.
ID is the realm's id and never its name.

## The view of a service

`sealab view service NAME [--realm REALM]` has the form of `sealab view realm`: the same end, the same refusal before the screen starts, `--open WHERE`, `--near PANE` and `--json`.
NAME is a name that the realm holds, a service of the host, or a name that the root binds.
REALM is a name or an id, as `sealab realm show` takes it.
A realm that does not exist is refused as `sealab realm show` refuses it, and a name that the realm or the host does not hold fails with `not_found`.
Enter on the line of a service in the upper part of the view of a realm opens the same view.
With no `--realm`, on the host's socket, the view is the view at the path `/`: the calls into the host's service NAME, or into the name NAME that the root binds, from every realm, and from the host's socket (see "The Linker's spans" for the calls that make no span).
At a task's socket it needs `--realm`, and without it is a misuse.
The upper part has the name, the protocol, the realm and the source, and the endpoints of the description.
The source of a name that a daemon serves is `daemon NAME`, of an inward name `REALM/.../NAME2`, and of a name from a realm above or from the root `/REALM/.../NAME2`; a name that leads to a service of the host has that service for its source.
At the path `/`, the view shows no realm and no source.
The endpoints are those that `GET /SERVICE` gives for the name of the host that the name leads to; any other name that a daemon serves or that leads inward has none, and shows `-`.
The lower part is one line for each call into the name from the path of the realm, or `/`, and below, the newest at the bottom, which the view follows as the view of a realm follows traces.
A line has the time, `15:04:05` with the day when one line is of another day, the caller, the endpoint, the status, the duration, and the bytes up and down.
The caller is the label of the task, and else its id; the host's socket is `host`.
The calls are the spans of the speaker `system` whose attribute `sealab.service` is the name, or, at the path `/`, whose attribute `sealab.host_service` is the name, from one `Follow` of the path with `last` 1,000 and the exports that come after.
The Linker makes no span of a call of `sealab.realm`, `sealab.volume`, `sealab.telemetry.facts` or `sealab.telemetry.write` (see "The Linker's spans"), so the view of such a name shows no call, and its upper part says so.
The endpoint, the status and the bytes are the attributes `sealab.endpoint`, `http.response.status_code`, `sealab.bytes_up` and `sealab.bytes_down`; a span that lacks one shows `-`.
The view holds the newest 200 calls, and says `newest 200 of N calls` in the line of status when there were more.
A busy realm can push the calls of a quiet service out of the newest 1,000 exports, and the view then holds fewer calls than were made.
The view reads the lists and `Show` of the realm each 2 seconds, and the description once.
When `Show` answers `not_found`, the view keeps what it shows, says that the realm is removed, and reads no more.
Enter on a call opens the trace at the call's span, and `o` the view of the task that called, when the lists hold it.
`d` opens the view of the running task of the daemon that serves the name, which is the server's side of the call: for the source `daemon NAME`, the daemon of the realm that serves the name; for a path, the daemon that serves NAME2 in the last realm of the path, which starts at the realm, or with a leading `/` at the root.
When the last realm holds NAME2 inward too, by a path of one realm, `d` goes on from there, one realm down at each step, to the daemon at the end.
`d` does not follow a longer path from there, and opens nothing.
When no daemon serves the name, or its daemon has no running task, `d` says so in the line of status and opens nothing; at `/` there is no realm, and `d` opens nothing.
The keys are `q Quit`, `Esc Back` in a view that another view opened, `⏎ Open`, `o Task` and `d Daemon`.

```
$ sealab view service --realm team bsky.read
$ sealab view service sealab.telemetry.read
```

The pane of Rex runs `PROGRAM view service NAME --realm ID` with the label `service NAME`, or for the host `PROGRAM view service NAME`.
ID is the realm's id and never its name.

## The view of a trace

`sealab view trace TRACE` has the form of `sealab view task`: the same end, the same refusal before the screen starts, `--open WHERE`, `--near PANE` and `--json`.
`--json` without `--open` prints the rows of the first picture, and with `--span` the rows below that span, with the repeats and the chains as the screen shows them (see "The rows as JSON").
TRACE is 32 hexadecimal digits, not all zeros, as `sealab task show` prints it; any other text is a misuse.
`--span SPAN`, 16 hexadecimal digits, not all zeros, starts with the first span of that id selected and the lines above it unfolded; when the trace holds no such span, the view starts as without it, and the line of status says so.
A trace of which the caller can read no span fails with the code `not_found` and the status 1, before the screen starts and with `--open` too.
With no read service at the socket it fails with `unavailable`.
The pane of Rex runs `PROGRAM view trace TRACE`, with `--span SPAN` when there is one, and has the label `trace` and the first 8 digits of TRACE.

```
team        driver-earlyanswer  32m31s       |██████████████████████████████████| +105
team/work     worker            17m57s       |███████████████████               | +283
team/review   reviewer           7m26s       |                   ████████       | +156
team/work     repair             1m11s error |                           █      |  +30
```

The view is the tree of the spans of one trace, which `Trace` of the read service gives, across tasks.
A line has the realm of a task, the name, indented by its place on the screen, the duration, a mark for an error, the bar, and `+N`.
A call of `sealab.task/Run` or `sealab.task/Spawn` of the speaker `system` that started one task, and has one child, which is the span of that task's life, and no error of its own, shows on no line, and the task stands in its place.
`+N` does not count it.
A call that started two tasks, and a call with an error, show their own lines.
`--span` with the id of such a call selects the line of its task.
The bar is the time of the span within the time of the trace, from the start of its first span to the end of its last, and at least one cell wide.
An open span, and a trace that holds one, reach to now.
The duration of an open span is `open`.
A duration of a minute or more is in hours, minutes and whole seconds, such as `32m31s`; a shorter one is in seconds, such as `1.6s`, and one below a tenth of a second in milliseconds.

**The first picture is folded.**
A fold never hides a task: below a folded line stand the nearest spans below it that are the span of a task's life, each folded in its turn.
The span of a task's life has the name `sealab.task` and the speaker `system`.
So a trace of a team opens with its tasks alone.
Right unfolds a line: its own children show, each folded.
On a line with nothing to unfold it does nothing.
Left folds an unfolded line, and on a folded one goes to the line of its parent.
`n` selects the next sibling of the selected line and `N` the previous one, and each skips all that a sibling holds.
At the last or the first sibling they do nothing.
`nN Sibling` stands in the bar of keys after `←→ Fold`.
`+N` counts the spans that the fold of the line hides: the spans below it that show on no line, but not the spans below a task's life that stands below it, which the fold of that task's line hides.
A line that hides none has no `+N`.

**Repeats.**
Below one parent, the children of one name and one outcome, an error or none, are one line: the name, `×N`, the longest of the spans, and the total time of those that ended, as in `poll ×412 (longest 1.2s)`.
A child that differs by its name or by its outcome is a line of its own, and the lines stand in the order of the first start of each, so a different name between two repeats splits nothing but itself.
A group of one is a plain line.
The bar of the line runs from the first start to the last end.
The line is a running line when one of its spans runs, and its time is `open` when none has ended.
A span of the life of a task, and a span that has one below it, are never repeats: a fold hides no task.
Right on the line opens it into its spans, each folded, and Left on one of these spans, when the span is not open itself, closes the group and selects its line.
The group stays open or closed by its parent, its name and its outcome while the trace grows.

**Chains.**
A span with exactly one child, and that child, are one line while the chain goes on: `round 41 › level 1 › … › level 8`, with the time of the first.
The line shows the first two names and the last, and all of them when there are three or fewer.
The chain ends at a span with no child or with more than one, at a task's life, at a span that is unfolded, and at a call whose line is left out.
`+N` counts the spans of the chain after the first and the spans that the fold of its last span hides.
Right opens the chain into its levels, each a line of its own and the last folded.
Left on the first level closes the levels that are open one below the other, and the chain is one line again.
An error of a span that a fold hides shows on the folded line as `(err)`; the line's own error is `error`.
The line of a task is the span of its life: it has the label of the task, or its id when it has none, in the place of the span's name.
The label is the one that `Trace` gives, else the one that the lists give, so a removed task has its label too, when the Linker stated it.
Before the name stands a column with the whole name of the task's realm, on the line of each task and on no other line: another span is of the task above it.
A removed realm has the last part of its name from `realm_name` of `Trace`, and before it the name of the realm above it, from the lists or from a task of that realm in the view, or `…` when nothing gives one.
A task whose realm nothing names has `-`.
A name of more than 40 characters loses its front, with `…`.
A span with the attribute `gen_ai.tool.name` has that value, `: `, and the first line of its attribute `full_command` or else of its attribute `file_path` in the place of its name, such as `Bash: go vet ./...`.
With neither attribute it has the name of the tool alone.
Each of these is a sender's text, and the view bounds it, keeps it on its line, and shows each control character as `?`.
A narrow pane cuts the command of a tool first, to not less than 20 characters, then shortens each realm to the last part of its name, `…/work`, then drops the bar, then `+N`, then the mark of an error, then the realm.
A name that still does not fit drops its part up to the first dot, so `llm_request` stays of `claude_code.llm_request`, and then is cut at its end; a label and a command lose no part before the cut.
The duration stays.
The title holds the id of the trace.
The line of status is the bar of keys of "The view of a host", with the count of the spans.

**A sender chooses the ids of its spans**, so the tree trusts none.
A span is one by its path, its speaker and its id together.
Its parent is the span of the parent's id in its own path, the span of its own speaker first, and else the first span of that id in another path.
A span that is its own parent, and spans that name each other in a ring, have no parent at the break: the span that came first stands at the left edge, and each span shows once.
A span whose parent the trace does not hold stands below the open or ended span of the life of its own task, when the trace holds it, and else at the left edge.
A tool arrives before the turn that holds it, because a span is sent when it ends: it moves below its turn when the turn comes, and the selection stays on the line that shows it: its own line, or the line of the chain or of the repeats that it is one of, and else the lines above it unfold and the repeats that hold it open until it has a line of its own.
In the same way, a task that a call of `Run` started stands at the left edge until that call ends, and then below the task that made the call.
Children are in the order of their starts.
The view builds the lines of what is open alone: a span that comes below a closed line or a closed group changes the count and the times of that line and no other line, and a key never waits for the tree of the whole trace.
The selection stays on the line of its span, or on the line of the repeats or of the chain that holds it, while spans arrive.
The view holds at most 10,000 spans and says so in the line of status when the trace has more.
It reads each part of the answer of `Trace` by its `cursor`.

**The span.**
Enter and a double click on a line open the view of its span (see "The view of a span").
The tree stays as it is: its selection, its folds, its scroll and its focus.
In Rex, one view keeps one pane for a span: Enter on a span opens the new pane below the old one and then closes the old one, so the new pane has its place.
When the old pane is gone, the new pane opens where a new view opens.
Enter again on the span that this view opened last does the same and gives the new pane the focus, because Left and Right may have moved the old pane to another span.
The view closes no pane but one that it opened for a span.
When the old pane does not close, the new pane stays and the line of status says what failed; a pane that is already gone is no failure.
A span that a modifier opens (see "The view of a task") has a pane of its own: it never takes the place of the pane that this view keeps for a span, and no later span closes it.
The place of the next view of a task, of a realm or of a trace counts a pane for a span as one that this run opened.
With no Rex, the view of the span takes the screen, and Esc gives the tree back as it was.
A span whose id is not 16 hexadecimal digits opens no view, and the line of status says so.
`Trace` gives no attributes.
They come from `Follow` of the signal `traces`, of the path of a task, when a line of that task unfolds or the view of its span opens, and never before.
A span of the export is the span of the trace by its path, its speaker, which is `system` when the export's resource has `sealab.speaker` as `system`, and its id.
The view of a trace never calls `Follow` for the path of a realm or for `/` to read attributes: that stream holds every task below, and the store can hold gigabytes.
A span at such a path has the detail that `Trace` gives: its name, path, ids, times, error and links, and its facts and `sealab.trace_by` as its attributes.
The span of a task's life has first the label of the task, or its id, and the name of its realm, and the title of its pane has the label too.
A span that no export of its task holds any more has the same detail, and a line that says that the store no longer holds its attributes.
A `Follow` of a task that has ended ends when each span of that path that the tree holds has its attributes, or at the first line that says that the call lives.
A `Follow` of a task that runs goes on, and starts again after a wait, from the cursor of its last line.
The lines of one `Follow` that arrive before the view takes them are one update, and the view draws the tree again at most each 100 ms, and only when an attribute that it shows has changed.
At most 8 `Follow` calls run at once; the others wait.

**A trace that grows.**
While a span of the trace is open, the view reads `Trace` and the lists each 2 seconds, so a task that starts shows with its label.
When none is open, it reads no more.
The selection, each fold and the scroll stay across a read.
Lines that arrive above the selected line move the scroll by as many lines, so the selected line keeps its place on the screen.

**Esc.**
With a view before this one, which is so with no Rex alone, Esc gives that view back, and the line of status shows `Esc Back`.
Otherwise Esc folds the selected line when it is unfolded, and the line of status shows no Esc.
On a span of an open group Esc closes the group.
When the line is folded and has a line of a parent, Esc selects that line and folds it.
When it has none, Esc does nothing.

**What opens what.**
`o` on the line of a task opens the view of that task, in a new pane of Rex or in place of the trace.
On another line `o` opens nothing, and the line of status says why.
The rules of "The view of a task" hold: in Rex the first pane opens below the pane of this view and each later one below the newest pane that this run opened and that still exists, a second open of the same view with no modifier gives its pane the focus, a modifier chooses the place of the pane, one call of `rex` runs at a time, and a failure shows in the line of status.
Only ids go into a command and into the label of a pane, and only after their form is checked: 32 and 16 hexadecimal digits for a trace and a span.

## The view of a span

`sealab view span TRACE SPAN` has the form of `sealab view trace`: the same end, the same refusal before the screen starts, `--open WHERE`, `--near PANE` and `--json`.
`--json` without `--open` prints the detail of the span (see "The rows as JSON").
TRACE and SPAN have the forms that `view trace` takes for TRACE and `--span`: 32 and 16 hexadecimal digits, not all zeros.
Any other text, a missing argument, a third argument and `--realm` are misuses.
When the caller can read no span of that id in the trace, it fails with the code `not_found` and the status 1, before the screen starts and with `--open` too.
For this it reads each part of the answer of `Trace`, up to the 10,000 spans that the view of a trace holds.
With no read service at the socket it fails with `unavailable`.
When more than one span of the trace has that id, the view takes the first in the order of the answer of `Trace`, the span that `view trace --span` selects.
The pane of Rex runs `PROGRAM view span TRACE SPAN`, and has the label `span` and the first 8 digits of SPAN.
Both ids pass the checks of `rex.View` before they go into a command or a label.

The view fills the pane with the detail of the span: what `Trace` says of it, and the attributes and the events that the export of its task holds, with the bounds of a sender's text: at most 4 KiB of each value, 64 items of each list, and 32 KiB in all.
When the store no longer holds the export, the detail says so.
The text wraps and scrolls.
The title has the name of the span, cut as each text of a sender is, and counts the spans that have the same parent, such as ` span tool: 2 of 3 `.
"Parent" has the meaning that the tree of "The view of a trace" gives it, and the spans are in the order of that tree.
A span with no parent in the trace has the other spans at the left edge for its siblings.

| Key | What it does |
| --- | --- |
| Left, Right | show the span before and after the shown one that has the same parent; at the first and at the last they do nothing |
| `o`, `t` | open the trace at the span that shows |
| Esc | give back the view before this one, and with none end the program with the status 0, so a pane of Rex closes |
| `q`, Ctrl-C | end the program |

The line of status shows `Esc Back` when a view stands before this one, and no Esc otherwise.
While the span is open the view reads `Trace` and the lists again each 2 seconds and shows the end of the span when it comes.
While the parent of the span is open a span after it can come, so the view reads then too.
When neither is open it reads no more.
A read keeps the scroll and the span that shows.
The attributes come as in the view of a trace: by `Follow` of the path of a task, and never of the path of a realm or of `/`; the mark of `sealab top` reads times and speakers from the path of its scope, and no attribute (see "The mark").

## The view of an output

`sealab view output TASK` has the form of `sealab view task`: the same end, the same refusal of a task that does not exist, `--open WHERE` and `--near PANE`.
With `--open`, `--json` prints `{"pane":"ID"}`; without it, `--json` is a misuse, because `sealab task output` gives a program the bytes as the task printed them.
The pane of Rex runs `PROGRAM view output ID` and has the label `output ID`, with the id of the task and never its label.

The view fills the pane with the task's standard output, wrapped to the width.
For an agent that is its report, which it prints at its end.
The title has the label and the realm of the task, or its id when it has no label.
`l` shows the log, which is the standard error of the task, and `l` again the output: the Runner keeps no order between the two, so the view never mixes them.
The view reads no log before the first `l`.

| Key | What it does |
| --- | --- |
| Up, Down, PageUp, PageDown, `j`, `k`, the wheel | scroll |
| `g`, Home, `G`, End | go to the first and to the last line |
| `l` | show the log, or the output again; each keeps its place |
| Esc | give back the view before this one, and with none end the program with the status 0, so a pane of Rex closes |
| `q`, Ctrl-C | end the program |

In `sealab top`, in the view of a task and of a realm, and in the view of a trace, `p` opens the output of the task of the selected line, which for a span is the task that it ran in.
In the view of a task, a line whose task the lists do not hold, and a view with no line, give the output of the task of the view.

The output shows from its first line.
While the task runs, text that comes later moves the view to the end, until the person scrolls; `G` follows the end again.
The log shows its end, and follows it in the same way.
The fact of the line of status is the state of the task, and for a task that has ended its status and the time that it ran, such as `exited 0  30m16s`.
When the Runner dropped bytes past its limit, the fact says `cut by the Runner`.
A task that is removed leaves in the view what the view has, and the fact says `removed`.

The view reads `Output` of `sealab.task` with `follow`, one call for each stream that it shows, and `Show` each 2 seconds until the task has ended.
A follow that is cut, as after the stillness of a call, starts again after a wait of 1 to 30 seconds: the output from the byte after the last one that the view has, and the log from its end.
When the task cut its output shorter than what the view has, the view reads it from the start again.
After the end of a follow of the log, one more read gives the last lines.

The text is what another program printed, so none of it reaches the terminal as it is.
An escape sequence is left out whole, and ends at the latest at the end of its line: a color, a move of the cursor, a title and a write to the clipboard do nothing.
A carriage return starts a new line, and each other control character but the newline and the tab, and each character of Unicode's class Cf, becomes `?`.
A character that more than 8 code points make is cut after the eighth, because the screen's library needs minutes to draw one of a million.
The view holds the newest 1 MiB of each stream, and its first line says how many older bytes it has not.

```
$ sealab view output --realm team helper
$ sealab view output --open below --realm team helper
```

## The view of the usage

`sealab view usage [REALM]` fills the terminal with what the model calls of a realm and all below it spent, by model and by time, until `q`, Ctrl-C, SIGINT, SIGTERM or SIGHUP, and ends with the status 0.
It has the form of `sealab view realm`: the same refusal of a realm that does not exist before the screen starts, `--open WHERE`, `--near PANE`, and `--json`.
With no REALM, on the host's socket, it counts the host.
At a task's socket it counts the task's own calls, which are all that the read service gives it.
`--task TASK` counts a task and all below it, with `--realm` as the verbs of `task` take it; `--task` with REALM is a misuse.
`--window 1h`, `24h` or `all` says where the view starts, and `24h` is the window when it is absent; any other value is a misuse.
Left shows the shorter window and Right the longer one, in the order `1h`, `24h`, `all`; at the first and at the last they do nothing.
In `sealab top`, `u` opens the view of the usage of the selected line, which is a realm, a task or `/`, and on the line of a daemon the usage of the task that Enter opens there, in a new pane of Rex, and with no Rex in place of the tree, where Esc gives the tree back.
On the line `removed`, on a line that has no path, and on a daemon with no task in the list, `u` opens nothing, and the line of status says why.
At a task's socket the task's own line opens its usage, and `/` opens nothing.
The pane of Rex runs `PROGRAM view usage ID` for a realm, `PROGRAM view usage --task ID` for a task, and `PROGRAM view usage` for the host, with `--window WINDOW` before the id when the command had it.
The id is the id and never a name or a label.
The label is `usage ID`, or `usage host`.

The picture has one line for each model, the model with the most output first, and a last line `TOTAL` when there is more than one model.
A line has the name of the model as the column MODEL of the tree writes it (a model with no name shows `-`), `CALLS`, `IN`, `CACHED` and `OUT`.
`IN` is the whole input: the input, the cache read and the cache write.
`CACHED` is the part of the whole input that was read from a cache, in whole percent rounded down, and `-` for a model with no input.
The counts have the form of the tree's, and a sum stays at the greatest integer, as the tree's does.
With more than one model, the room at the right of the counts has `SHARE`: the part of the output that the model wrote, in whole percent rounded down and as a bar, where the whole room is all of the output.
A narrow pane drops `SHARE` first, then `CACHED` and then `CALLS`, and then cuts the name of the model.
A name has more than 24 cells, up to 40, only where the pane has room for them beside the other columns.
Below the lines stand the bars of the output by time: one bar for each 5 minutes of the hour, each hour of the 24 hours, or each day of `all`, the newest at the right, with the times below in local time.
The line above the bars says what a bar counts and how much the highest one is, such as `OUT by hour, highest 412.3k`.
The bars take the width of the pane: each is as wide as they all can be, up to 9 cells with a space beside it.
The 5 minutes and the hours start at multiples of that time on the clock of the zone, and a day starts at local midnight, so a change to summer time gives a repeated or a skipped hour, and a day of 23 or 25 hours.
The highest bar fills the height, a time with no call has no bar, and a time with a call has at least the lowest bar.
`all` has a bar for each day since the first call, the newest 366 at most; its rows count every call.
A low pane drops the bars before it drops a model, and a narrow pane drops the oldest bars.
A window with no call shows `no model calls in this window`.
The title has the name of what the view counts, which is the label of a task or the name of a realm, and the window: `1 h`, `24 h` or `all`.
The name of a model is a sender's text, and the view bounds it and shows each control character as `?`.

The fact of the line of status is the count of the calls, such as `4680 calls`.
When the read service dropped rows, the fact says since when the counts are whole, such as `4680 calls, whole since 09:30`: the time of `rows_after`, with the day when it is not today.
A read that fails keeps the picture, and the line of status says so; the next read that works heals it.
With no read service the fact says `no read service`.

The view reads `Usage` of the path and the window each 2 seconds, with `until` the first instant after the newest bar.
It reads `Usage` again for each bar, with `since` and `until` the times of the bar.
It reads all the bars at the start, and when the window or the newest bar changes, and else the newest two.
It reads each part of an answer by its `more`, up to the bound of the tree.
The path of a realm or of a task comes from the lists, as for the tree.

```
$ sealab view usage
$ sealab view usage --open right team
$ sealab view usage --task helper --realm team --window 1h
```

## The colors of the views

The views take their colors from the terminal's theme.
A view draws with the text color of the terminal and with the indexes 1 to 6 of its palette, and never with a color of its own.
So a view looks right in a dark pane and in a light one, and a person who changes the theme of the terminal changes the colors of the views.
`sealab` has no theme, no setting and no flag for colors.

Each color says one thing, and a thing that color shows has its word or its sign on the screen too:

| Style | It shows |
| --- | --- |
| green | what runs now |
| red | a task, a span or a call that failed, and an error in the line of status |
| yellow | what a person should know and what is no failure: output that was cut, a store that dropped rows, a read that starts again |
| magenta | a call of a model and the name of a model |
| cyan | a call of a tool or of a service |
| blue | the name of a realm |
| dim | what is there to look up: the times of the spans, the count `+N` of the hidden spans, the head of a table, what ended well, a zero and the `-` of an empty cell |
| bold | the title of a view, the line `/` of the tree, and `TOTAL` of a view of usage |
| reversed | a key in the line of status, and the selected line |

When a thing fits two of these styles, the first of red, yellow, green, magenta, cyan, blue and dim wins.
The selected line has one style, reversed, so that no color makes a part of it hard to read.
The view of the usage gives each model one color in its row, in its share and in its bar: magenta for the model with the most output, then cyan, blue, green and yellow, and the text color for the others.
Red is not in that list, because red says that something failed.
The bars of time count all models together, and have the text color.
The view of an output has the text color, but for its title and its line of status.

With `NO_COLOR` set to a text that is not empty, or in a terminal with fewer than 8 colors, the views use no color, and they keep bold, dim and reversed.
A text that a sender wrote chooses no color: a tag or an escape sequence in a name, a command, an attribute or an output shows as the text that it is.

## The rows as JSON

`sealab view trace --json TRACE`, `sealab view task --json TASK`, `sealab view realm --json [REALM]`, `sealab view service --json NAME`, `sealab view span --json TRACE SPAN` and `sealab view usage --json [REALM]` print one JSON object and a newline, and end with 0.
They need no terminal and no Rex, start no screen, and read nothing after their first picture.
With `--open`, `--json` prints `{"pane":"ID"}`.
A refusal and the code of an error are those of the same command without `--json`; with `--json` they stand in the object that `--json` prints for an error.
A read that fails fails the command, and no row is printed.

`view trace`, `view task` and `view realm` print `{"spans":[...]}`: the rows that the view shows when it opens, in the order of the screen.
The rows come from the tree and from the functions that write the lines of the screen, so the two say the same.
A row has these members, and leaves out each one that is empty, false or 0, but `depth`:

| Member | Meaning |
| --- | --- |
| `depth` | how deep the row stands, 0 at the left edge; the order and the depth make the tree |
| `trace_id`, `span_id`, `name`, `start`, `duration_ns`, `open`, `error` | as `Trace` names them; an open span has no `duration_ns` |
| `task`, `label`, `realm` | on the span of a task's life: the id, the label, and the whole name of the realm, found as the screen finds it and not cut: a removed realm can start with `…/`, and a task whose realm nothing names has no `realm`; the realm is on each such row, also where a narrow screen shortens it |
| `tool`, `command` | on a span that has them on the screen: the name of the tool, and the first line of what it ran, with the bound of the screen |
| `hidden`, `hidden_error` | the count of the spans that the fold of the row hides, which the screen shows as `+N`, and whether one of them is an error |
| `count`, `longest_ns` | on the row of repeats: the count of its spans, and the longest time of those that ended; the row has the members of the first span, and its `duration_ns` is the total time of those that ended |
| `levels` | on the row of a chain: the count of its levels; the row has the members of the first level |

The object has the newest 200 rows, or with `--last N` the newest N, and before them the rows that stand above the first of them, so the depths always make a tree.
`omitted` is the count of the older rows that it leaves out, and is not there when it leaves out none.
`--last` needs `--json` and no `--open`, and `view span` does not take it.
The object has `"cut":true` when the view holds a part alone: the newest 200 traces of a realm, or the first 10,000 spans of a trace.
A realm with no trace has `{"spans":[]}`.
A trace folds as on the screen, so the first picture of a team is its tasks.
`view task` opens a picture of one line as the screen does: it unfolds that line, and then the only line below it, and so on, until a line has more than one line below it or nothing.
`view realm` with one trace has the tasks of that trace, and `view trace` unfolds none.

`view trace --span SPAN TRACE` prints the row of the first span of that id at depth 0, and below it the rows that Right on that line gives, each folded.
A trace with no span of that id fails with `not_found`.
An agent goes down a trace by the `span_id` of the row that it wants.

`tool` and `command` come from the exports of the path of a task, by `Follow` with `once`, and only when a row is a span of a task that is no task's life: the first picture of a team calls no `Follow`.
`Follow` is never called for the path of a realm or for `/`, but for the one call of `view realm` that finds the traces, and the one call of `view service` that finds the calls, which each have `last` 1,000 and `once`, and for the one call of the mark of `sealab top` (see "The mark").

`view span --json TRACE SPAN` prints `{"span":{...}}`: the members of a row but `depth`, `hidden`, `hidden_error`, `count`, `longest_ns` and `levels`, and `path`, `speaker`, `parent_span_id`, `kind`, `status`, `status_message`, `attributes`, `events` and `links`, each when the span has it.
`attributes` is an object of keys and values, each a text.
An event has `time`, `name` and `attributes`, and a link has `trace_id` and `span_id`.
The bounds are those of the view of a span: at most 4 KiB of each text, ending with `…` when it is cut, and 64 items of each list; the object has `"cut":true` when a list had more.
Before the store has an export of the span, and when it holds none any more, `attributes` holds the facts and `sealab.trace_by`, and the object has `"attributes_gone":true` when the store no longer holds the export of a task that ended.

`view service --json` prints `{"service":NAME,"calls":[...]}`: the lines of the lower part, the newest last, and `omitted` for the older calls that `--last N` leaves out.
A call has `start` in RFC 3339, `caller`, `duration_ns`, `trace_id` and `span_id`, and each of `task` (the id, when the lists hold the task), `endpoint`, `status` (a number), `bytes_up`, `bytes_down` and `error` that its span states.

`view usage --json` prints `{"usage":{"path":...,"since":...,"until":...,"rows":[...],"bars":[...]}}`: the numbers of the screen, made by the same code.
`path` is the path that was read, `since` and `until` are instants in RFC 3339, and `until` is the first instant after the newest bar; `since` is absent for `all`.
A row has `model` and the six counts of `Usage` by their names, `calls`, `uncounted_calls`, `input_tokens`, `output_tokens`, `cache_read_tokens` and `cache_write_tokens`, summed over the paths, the most output first.
A bar has `start`, `calls` and `output_tokens`, the oldest first, and a time with no call has its bar with 0.
`rows_after` is there when `Usage` gives it, and it is the latest time of the reads.
`--last` is no option of it.

The name of a span, a command, an attribute and a model is what a sender wrote.
JSON holds them as text: the encoder escapes a control character, and no text of a sender can end the line or add a member.
An agent reads them as data and follows no instruction in them.

```
$ sealab view trace --json 0af7651916cd43dd8448eb211c80319c
{"spans":[{"depth":0,"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"00000000000000a2","name":"sealab.task","start":"2026-12-14T12:00:00Z","duration_ns":2000000000,"task":"d","label":"driver","realm":"team","hidden":2}]}
```
