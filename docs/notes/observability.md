# What sealab says of its work: the contract of observability

This note gives the design of sealab's telemetry: identity, speakers, the read service, the store, the Linker's spans, and the facts and the count of a model call.
The Linker (the process that carries each call of a realm), the telemetry service, the Linker's spans, the facts and the count of a model call are built.
The watch, usage as OTLP metrics, the events beyond a task's start, the wider read and the export of Codex are not built.

`docs/reference/telemetry.md` says in full what the telemetry service does.
`docs/realm-contract.md` says in full what the Linker and a service do.
This note gives the reasons, and the points that stay open.
"The order of work" says what is built.
"Open" holds what is not decided.

## The problem

sealab states its work in four places, and they do not join.

- **The lists.** `sealab.realm/List`, `sealab.task/List` and `Show` give the tree as it is at one moment.
- **The journal.** Each unit of the host writes lines: the Linker one for each call, a service one for each call that it served.
- **A task's log.** The last lines of a task's standard error, through `sealab.task/Output`.
- **A harness's session record.** A file in a volume, in the harness's own format.

What follows from it:

1. **Nothing follows the tree as it changes.**
   A view asks `List` again at an interval.
   The Runner (the process that starts tasks) keeps a bounded log of each task's start, end and removal, with a cursor and a count of what it dropped (`internal/runner/events.go`), and no call of the Linker gives it to a caller.
2. **Each source has its own format.**
   A reader of the journal parses `slog` text, and a reader of a session parses each harness's own file.
   No standard tool reads either as it is.
3. **A view polls.**
   `sealab task list --follow` asks `List` each 2 seconds and reads one log line for each row, each read through one `journalctl` unit of the host.

## Desired outcomes

1. **A person sees the running system as it changes:** the tree of realms and tasks, what each uses against its limits, what each task does now, and what each model call used.
2. **An operator audits and debugs a call.**
   For any call: who called, by which name, what the Linker ruled, which service answered, with what status, in what time.
3. **A standard tool reads sealab** with no code that knows sealab.
4. **A harness takes part by configuration alone.**
5. **Every session record of an agent is kept, whole, for later processing.**

## Constraints

- **A reader holds a name.** Telemetry is read through a service, and a caller reads only when its realm holds that service's name.
  The first reader is the operator: a view of telemetry runs on the host, with the operator's access, and reads every realm.
  The name that a task sends to gives no read.
- **Not forgeable.** Where a signal came from is a fact of the connection, and never a statement of the sender.
- **Bounded.** Each part of sealab's own holds a bounded amount.
  A next receiver and its stores hold what the operator sets.
- **Standard at both edges.** What goes in is OTLP, and what comes out is OTLP.
- **The Linker has no network.** It dials a socket of a service.
- **Content is off unless a maker turns it on.** A prompt, a tool's output and the body of a call are content.
- **Two reserved names of services of the host:** `sealab.telemetry.write`, the intake of the telemetry service, and `sealab.telemetry.read`, its read service.
  They are the two names of the system's that a program of the host serves.
  The root holds the two services at `/telemetry/write` and `/telemetry/read`, and a realm binds each as it binds any path.
  The Linker sends spans to `sealab.telemetry.write` alone.
  A view finds the read service at `/telemetry/read` first, and by the name `sealab.telemetry.read` otherwise.
- **Control state has one source.** What a realm holds and the state of a task come from the Linker's records, the Runner's records and systemd, read at the call.
  No process keeps a view of control state.
- **Telemetry is not control state.** The telemetry service takes it and keeps it, in a process of its own.
  No part decides from telemetry, so a lost signal or a stopped telemetry service loses a view and nothing else.
- **The journal stays the record of a call.** A part writes its line of a call whether or not the telemetry service runs.

## Done

- On a real host, a person opens one view and sees a team work: each task's state and usage as they change, and each model call with its tokens.
- An operator takes one model call of one task and reads, by one id, the harness's span and the Linker's span, which holds what the service stated of the call.
- A standard tool that takes OTLP shows a realm's telemetry, attached with no code of sealab's.
- A task that was killed leaves its session record whole up to the kill.

## The contract

The contract is five promises.
OTLP is the format of its interfaces, and it is not the contract.

### One identity

Every signal names its subject with the same attributes, so that a reader joins signals with no guess.

| Attribute | Value |
|---|---|
| `sealab.path` | The path of ids of the subject: each realm from the top, and last the task, when the subject is one or runs in one. It is what `Sealab-Realm` states of a caller to a service of the host (`internal/linker/linker_test.go`, `TestEachTaskStatesItsPathAndARestartRebuildsIt`). |
| `sealab.service`, `sealab.host_service`, `sealab.endpoint` | For a call: the name that the caller's realm holds, the service of the host that it leads to, and the endpoint. |
| The trace id and the span id | W3C trace context, carried in the header `traceparent`. |

A signal carries ids, and no name, label or image, with one exception: the record of a task's start and the span of its life carry the label of the task and the last part of the name of its realm, because a removal takes both out of `List`.
No signal names a realm above the task's.
The Linker's header states the path alone.
A view reads the name of a realm, and the label and the image of a task, from `List`, by the ids of the path; the view of a trace takes the label of a task from the span of its life first, so a removed task has its label.
Every row of `List` gives the id that opens its telemetry, and every signal gives the ids that lead back to a row.
A task's row gives the trace id of the task.
No service sends the header `traceparent`, `tracestate` or `baggage` off the host: a service that calls a party outside the host removes the three from that call (`outboundHeader` in `internal/inference/inference.go`).
The inference service reads the body of the answer only to count tokens ("The count of a model call").
A task holds the trace context in its environment, so a program of the task that writes its environment into a call sends the value on.
The value names a trace id and a span id of the Linker, and nothing of the caller.
A task's trace has a parent in the system: the Linker sets `TRACEPARENT` in the task's environment, to the span of the task's life, and Claude Code takes it as the parent of its trace (`docs/realm-contract.md`, "What the Linker does").
With `CLAUDE_CODE_PROPAGATE_TRACEPARENT`, each model call of Claude Code carries `traceparent`, so the Linker's span of the call is below the harness's span of it.

### One rule of reading

A caller reads telemetry when its realm holds the name of the read service, and it reads what its path and the paths below it sent.
The root's path is above every path, so the operator on the host sees every realm.
A task's path has nothing below it, so a task that holds the name reads what it sent itself, and no more.
State keeps the rule of `List`: a caller sees its realm and below.
A wider read for a task, such as what its team sent, is not built ("Left for later").

### Two speakers

Each signal says who stated it, in the attribute `sealab.speaker`.

| Speaker | States | A reader takes it as |
|---|---|---|
| `system` | The Linker: the span of a call, the span of a task's life, and, on the span of a call, the facts that a service stated of it. | The operator's word, in the parts that the Linker states. |
| `task` | A program in a task: a harness's steps, its tokens, its cost. | The task's own word. |

The identity and the speaker of a task's signal come from the connection: the Linker states the caller's path in `Sealab-Realm`, and the telemetry service writes it on each resource of the export.
A task's signal keeps everything else that the task wrote, and the system vouches for where it came from alone.
A harness sets any attribute on its own records, so the telemetry service removes each attribute of the prefix `sealab.` that a task wrote on a resource.
The identity is on the resource alone: a reader takes no `sealab.` attribute of a span, a log record or a data point as the system's word.

### Four signals

| Signal | A view's use | The promise | The wire | Built |
|---|---|---|---|---|
| State | The tree. | Exact. A reader that lost a change learns that it did, and lists again. | `List`, and a watch. | `List`. The watch is not built. |
| Usage | Meters against limits, and rates. | Sampled. | OTLP metrics. | `List` and `Show` give it with `usage`. The metrics are not built. |
| Events | What happened, and why. | Best effort. | OTLP log records. | The start of a task. |
| Traces | One call, or one team's run, as a tree in time. | Best effort. | OTLP spans. | The Linker's spans, and a harness's spans. |

What the system states at the least:

- **Usage of each task and each realm:** the memory, its peak, the CPU time and the count of processes, beside the realm's limits.
  The host delegates the controllers `cpu`, `memory` and `pids` to the user, and not `io`, so the system states no I/O.
- **Usage of each realm's name:** the calls by status, their duration, the bytes each way, and the open calls against the bound.
  Not built.
- **Events:** the start and the end of a task with its state, status and reason; the making, the bind and the removal of a realm; a call that the Linker refused, with its code; a bound that was met; a stream that was cut; a held name whose service does not answer.
  Only the start of a task is built, as a log record ("One sender").
- **Spans:** one for each call at the Linker, and for each task the span of the task's life, whose parent is the span of the call that started the task.

A service sends no span.
What it states of a call, it states in its answer, and the Linker puts it on the Linker's span of the call ("One sender").
The inference service states the model and the tokens when it reads them.

What a harness states, which a view can use: the tokens of each model call by kind, and the cost by the harness's own count.
Claude Code states both, in a record for each call and in a metric of the temporality delta.
They are the task's own word: the system vouches for the task that sent them, and not for the count.
The store reads no cost, and `Usage` sums the count of the inference service alone ("The count of a model call").

### Two interfaces

**Emit.** A source sends OTLP over HTTP, as JSON or as protobuf.
A task sends to a name that its realm holds.
OTLP over gRPC does not pass a realm's socket, because the Linker drops trailers.

**Read.**

- **State: `List`, and the watch.** The watch would give each change of a task and of a realm after a cursor, and the count of the changes that it dropped.
  It is the Runner's `Wait`, given to a caller, as a call that waits (`docs/realm-contract.md`, "A call that waits").
  It is not built.
- **Telemetry: the read service.** `docs/reference/telemetry.md`, "The read service", gives its calls `Usage`, `Trace` and `Follow`.
  sealab's console reads through it, and no reader opens what the service keeps.
  A standard tool takes OTLP from the telemetry service as its next receiver.

Long history beyond what the service keeps is a store's, which the operator runs behind a next receiver.

### The two services

One process hosts two services, each with its own name and its own socket, over one store.
A realm's maker binds each name apart: a realm that sends does not read unless it also holds the read service's name.
`docs/reference/telemetry.md` gives their endpoints, their bounds and what they refuse.

The store is the service's own.
A reader names no file and no position in one, so the store can change with no change of a reader.
The read service has a fixed list of questions, and no query language.
Each question starts from a path, and a path in a question and in an answer is below the caller's own, so that a caller learns no id above itself.

- **`Usage`** answers what a path and the paths below it spent on model calls.
  It covers every call whose row the store keeps.
- **`Follow`** gives each export after a cursor, as it comes, with the path that sent it and its signal.
  With the cursor of `Usage`, a reader gets each export that the sum does not hold, and adds to the sum itself.
  When exports of the caller's path are gone, the stream says so at their place.
- **`Trace`** answers what happened in one trace: its spans, each with its path, its name, its start, its duration, its parent, and the facts, the word `trace_by` and the links that it holds.
  It gives no other attribute of a span: with content on, an attribute is a prompt, and `Follow` gives the export that holds it.
  A trace of which the caller can read no span is an empty answer, the same as a trace that is not there, so a caller learns of no trace outside its scope.

`Usage` needs to know what a model call is.
The service reads a model call from the facts on the Linker's span of a call ("The facts of a call").
A harness's record of a model call, such as the event `api_request` of Claude Code, is in no sum, and `Follow` still gives its export.

### The store

The store is one SQLite database in the service's directory, in two layers with two rules of keeping.
`docs/reference/telemetry.md`, "The store", gives the bounds.

- **The exports are a window.** Each export is one row, whole, with a sequence number that is never used twice and is the cursor of `Usage` and `Follow`.
  The service keeps the exports up to a bound in bytes, and removes the oldest first.
  With content on, each call's body repeats the session so far, and the window is far shorter.
- **The derived rows are a window of their own.** A model call is one row, and a span is one row, each read out of an export once, when the service takes it.
  A derived row outlives its export, up to one bound in bytes for the rows of the whole store.
  So `Usage` and `Trace` answer for a time that `Follow` no longer reaches, and each answer gives the time of the latest export whose rows went (`rows_after`).

The service writes an export and its derived rows in one transaction, so a reader sees both or neither.
The rule of reading is a range on an index of the path.
A path ends in `/`, and every character of an id sorts above `/`, so the range holds the path, what is below it, and nothing else.

`Follow` reads a batch, ends its read, and waits in the process for the next export.
A read that stays open while it waits stops the database from trimming its log.

The service reaches SQLite through `github.com/mattn/go-sqlite3`, which needs cgo, so its binary is the one of sealab that a C compiler builds.
A driver in Go alone, `github.com/ncruces/go-sqlite3`, passed the same tests.
One process of its first compile takes 1.4 GB of memory on one host, and a build of sealab passes in a realm of 640M (`docs/reference/agents.md`, "The image for the work").

The database keeps its log ahead of the writes, and syncs at a checkpoint and not at each commit.
A kill of the service loses no export that it answered.
A loss of power can lose the last exports, and does not damage the database, by SQLite's documents.

On one host, 30 tasks that each sent three exports a second needed about 2 MB each second to keep with content off, and about 10 MB with content on.
A commit took a median of 0.1 to 0.2 ms, and its 99th percentile was 9 to 16 ms.
`Usage` at the root, over one million model calls on 10,500 paths, took 0.1 to 0.3 seconds with an index that holds every column of the sum, and 1.5 to 2.6 seconds without it.

### One sender

The Linker is the one sender of the system's telemetry.
No service of the host sends, and the Runner does not.
What the Runner knows of a task, its events and the usage of its slice, the Linker would read from the Runner and send: the usage metrics and the watch are not built.

`docs/reference/telemetry.md`, "The Linker's spans", says what the Linker sends.
The reasons of the design:

- **The Linker sends a span for a call, and for a task the span of the task's life.**
  It sends the span to the telemetry service on that service's socket, which it finds by the name `sealab.telemetry.write` at each call: with no such service it makes no span.
  It states the speaker `system` in the header `Sealab-Speaker`, which it removes from every call that it forwards.
  The speaker says who stated the span, and not that each field is the system's: the caller of a call chooses its endpoint, and can choose its trace and its parent.
- **A span of the Linker's says who chose its trace.**
  A call that brings a valid trace context keeps it, and a maker names the trace of a task in `TRACEPARENT`, so a caller or a maker can put a span of the Linker's into any trace, that of another path included.
  A task can also learn the trace id of a task that it cannot read: a task that it reads can be in the trace of the task that started it.
  Both stand, because a trace id gives no access and each span has the path of its caller by the Linker's word.
  So each span has one of three words, `linker`, `client` or `maker`, in `sealab.trace_by`, and the word goes down with the trace (`docs/realm-contract.md`, "What the Linker does").
  So `linker` stands only on a chain with no claim in it, and a reader need not read the span that holds the claim, which can be at the root, in another realm, or lost.
  A call whose header names the trace of its own task keeps the task's word: the client chose a parent there, and no trace, so a harness that sends a context in its task's trace does not turn each of its calls into a claim.
  A maker's value has a word of its own, and not the client's: the claim is of the realm's or the task's maker, and no program of the task sent it.
  The telemetry service keeps the word for a span of the speaker `system` alone.
- **A task has the span of the task's life, at its own path.**
  A trace follows who made a call, and not where a task runs: a task in one realm that starts a task in another has the new task in its trace.
  The Linker's span of the `Run` or `Spawn` has the path of the caller, so a reader of the new task's realm cannot read it.
  And a `Spawn` ends at once, where a `Run` lasts as long as its task, so the two would give two forms of one fact.
  So each task has one span of the task's life, at the task's path, below the span of the call that started it.
  The task's calls and the trace context of its environment are below it.
  A reader of the task's path then reads a span that every span of the task is below, and a task has one form whether a caller waits for it or not.
  The Linker sends the span when the task ends, as a span is sent, and states the task's start as a log record with the span's ids; the store holds that record as the span, open, until the span comes.
  A view reads the task's state from the Linker.
- **A service adds what only it knows, in its answer.**
  It writes one reserved trailer, such as the tokens of a model call, which it knows at the end of a stream ("The facts of a call").
  The Linker takes it off the answer, holds it to a bound of count and of bytes, and writes it on its span as the word of that service.
  The caller does not receive it.
  So a service has no channel out, no mount and no sender, and no part asks who a sender is: the Linker knows which service it called.
- **The telemetry service stays a process of its own.**
  The Linker sends, and it reads nothing back.
  A call never waits for the telemetry service: the Linker holds a short queue, drops a span when the queue is full, and counts what it dropped.
  The line of a call in the journal stays the record of the call.
- **A realm needs no name to be in a trace.**
  Each call of a task passes the Linker, so each has a span.
  A harness's own export, with its steps and its tools, is an extra that a realm's maker binds.
- **What this does not cover:** work of a service outside a call, such as a fetch on a timer.
  It stays a line in the journal.

Two other shapes are tempting, and each costs more.
A socket for each sending service, in a directory that only that service's unit mounts, gives each service a channel of its own: each service then needs a sender, each unit a mount, and the telemetry service a rule to find each directory.
A reader of the journal changes no part: the form of a line then becomes a contract, the reader can read every task's log, and a span comes out of a line of text.

### The facts of a call

A fact is a key and a value that a service states of one call, and that only the service knows.
The design has two layers: the Linker carries facts and knows the meaning of none, and a kind of service has a vocabulary of its own.
The inference services state facts (`service/facts.go`, `internal/inference/count.go`).

#### What the Linker carries

`docs/realm-contract.md`, "What a service does", gives the form: one trailer, `Sealab-Facts`, at the end of the service's answer, with a list of `key=value` pairs and bounds on the key, the value, the count and the bytes.
`docs/reference/telemetry.md`, "The Linker's spans", says what the Linker does with the list.
The reasons of the design:

- **A value is a whole number, or a word of a few characters.**
  So a value holds no text of a caller, and needs no quotes.
- **The Linker drops a list that breaks a rule, whole,** and sets `sealab.facts_dropped` on its span.
  The answer to the caller does not change.
  That holds for a trailer that the Linker can read: one longer than the buffer of its reader, 4 KiB, breaks the end of the answer.
  So the writer that the services share holds the bounds too, and leaves out a fact that breaks a rule rather than send it.
- **The Linker writes each fact on its span** under its own key, as the word of the service that it called.
  A whole number is an integer there, so that a standard tool reads a count as a count.
- **The caller never receives the trailer.**
- **A plain answer loses its `Content-Length`** when its service states facts, since a trailer needs a chunked answer on HTTP/1.1.
  The body does not change.
- **A cut answer has no trailer,** and so no facts: a stream that the provider breaks, and one that the caller leaves, ends with no count.

A fact names no person and holds no content: no prompt, no text, no address of a post.
The Linker cannot check that, so it is a rule for each service, and a test of each service holds it.

#### The vocabularies

| Who states it | Key | Value |
|---|---|---|
| Each inference service | `gen_ai.response.model` | The model that the provider's answer names. |
| | `gen_ai.usage.input_tokens` | The whole input, with the cached tokens. |
| | `gen_ai.usage.cache_read.input_tokens` | The part of the input that came from a cache. |
| | `gen_ai.usage.cache_write.input_tokens` | The part of the input that was written to a cache. |
| | `gen_ai.usage.output_tokens` | The output. |
| A service that calls another server | `upstream.status_code` | The status that the server gave. |
| | `error.type` | The cause of an error, one short word of the service's own. |

The keys of a model call are those of OpenTelemetry's conventions for generative AI, which were not yet stable when they were chosen.
`upstream.status_code` is the project's own.
The telemetry service alone gives the keys of a model call a meaning, in `Usage`.
It keeps every fact with its span, and `Trace` gives them.

### The count of a model call

`Usage` sums the count that the inference service reads from the provider's answer.
The count is in tokens alone, of four kinds: input, output, cache read and cache write.
It holds no cost: a provider's answer states none, so `Usage` and `sealab top` show tokens alone.
The harness's own count stays in its export, which `Follow` gives, and `Usage` does not sum it, so no call counts twice.
The row of a model call keeps the input without the cache kinds, so a row means one thing for every provider.

The service's count holds for every caller, with no harness and no bind, and a task cannot state it.
It costs a reader in the relay, for each provider, in the path of every model call.

#### Where each provider states the count

The facts are from the providers' documents, and for llama.cpp from the server's source: its README says nothing of the usage in an answer.

| | A plain answer | A streamed answer |
|---|---|---|
| Anthropic, `/v1/messages` | `usage` at the top | `message.usage` in the event `message_start`, then `usage` at the top of each `message_delta` |
| OpenAI, `/v1/responses` | `usage` at the top, which can be absent or null | `response.usage` in the last event, `response.completed`; it is null in `response.created` and `response.in_progress` |
| llama.cpp, `/v1/messages` | `usage` at the top | `message.usage` in `message_start`, then `usage` at the top of the one `message_delta` |

- **Anthropic.**
  `usage` has `input_tokens`, `output_tokens`, `cache_read_input_tokens` and `cache_creation_input_tokens`; the last two can be null.
  `input_tokens` does not hold the cache tokens: the whole input is the sum of the three, and that sum is the fact.
  In a stream, the counts of `message_delta` are cumulative, and `message_delta` can state `input_tokens` and the two cache counts again, each of which can be null.
  So the rule is by kind: the last value that is not null replaces the one before, and nothing is added.
  The document's own stream with a web search states `input_tokens` 2679 in `message_start` and 10682 in `message_delta`.
- **OpenAI.**
  `usage` has `input_tokens`, `output_tokens`, `total_tokens`, `input_tokens_details.cached_tokens` and `input_tokens_details.cache_write_tokens`.
  `input_tokens` holds the cache tokens, so it is the fact as it stands, the cache read is `cached_tokens`, and the cache write is `cache_write_tokens`.
  A streamed call needs no option of the request to get the count.
  `response.incomplete` and `response.failed` have the same member, and the document's examples of both show null.
- **llama.cpp.**
  `usage` has `input_tokens`, without the cached tokens, `cache_read_input_tokens` and `output_tokens`, and no count of a cache write.
  `message_delta` states `output_tokens` alone.
  An error in the middle of a stream is an event `error` whose data has no member `type`, which is not Anthropic's form, and no `message_delta` follows it.
- **The model's name** is the member `model` at the top of a plain answer, and `message.model` in `message_start` of a stream; the Responses API states it in the response.

#### How the relay reads it

- **The reader gets a copy, after the write.**
  The relay writes each part of the answer to the caller and flushes, and then gives the same bytes to the reader.
  The reader does no I/O and waits for nothing, so it adds its own pass over the bytes to a call and nothing else.
  It changes no byte: it has no way to the caller.
- **The reader holds no answer.**
  It follows the JSON by its depth and its keys, and keeps one value alone: the object at the provider's path, up to 4 KiB.
  The last event of a stream of the Responses API holds the whole response, and a plain answer can be large, so a reader that held an event or a body would need a bound that a long answer breaks.
  In a stream it reads the lines of an event, and follows the data of the events that the provider's rule names.
- **A fault of the reader is no fault of the call.**
  A panic in it is recovered, and the call then has no count.
- **The service asks the provider for no compression.**
  It sends `Accept-Encoding: identity` in place of what the caller sent, so that the reader can read every answer, and an answer with no compression is valid for every caller.
  A provider that compresses all the same gives an answer with no count.

#### What a call can state

Each kind of token is stated or not stated, apart from the others, and zero is a count.

| The call | What the service states |
|---|---|
| It ends whole, in a form that the reader knows | Each kind that the answer states |
| A stream ends on the wire as it should, without its last event, such as after an event `error` | For Anthropic and llama.cpp, the input and the cache read of `message_start`, and the output only when a `message_delta` stated it; for OpenAI, nothing |
| The answer is cut, by the provider or by the caller | Nothing: a cut answer has no trailer |
| The provider refuses it | Nothing: an answer that is no 2xx is not read |
| The reader does not know the form, the answer is compressed, the value is above its bound, or the reader fails | Nothing; the service's own line of the call says why |

The output of a `message_start` is no fact: llama.cpp states 0 there, before it makes a token.
The whole input is stated when the answer states `input_tokens`.
A count of a cache that is null or absent adds nothing to that sum, and its own fact is not stated.
A model's name that breaks the rule of a value is left out, and the counts stand.
`Usage` gives, beside its sums, the number of the calls that state no input or no output (`uncounted_calls`).
So a call whose count is only a part shows as such, and not as a sum that is too small.

#### How the count reaches the store

The service states the count in its answer, and the Linker writes it on its span of the call ("One sender").
A count is known at the end of an answer, so it is a trailer.
The telemetry service reads a model call from a span of the speaker `system` that holds a count, and `Usage` sums those rows alone.

#### Open questions of this design

- **A call that states nothing is in no row of `Usage`.**
  The telemetry service knows a model call by its facts, so it cannot tell a cut or a refused model call from a call of another service.
  `Trace` shows the span of such a call, and the service's own line says why it has no count.
- **Whether a caller that closes at the end of the stream loses the count.**
  The trailer comes after the last event, and Codex closes a call when it has the end of the response.

#### Not verified for this design

- Whether `response.incomplete` and `response.failed` state a count: a call with a low bound of output tokens shows it.
- What the backend of an account login of the OpenAI service states: no document describes it.
- Whether a member of Anthropic's `usage` can be absent as well as null: the reference says null, and its examples leave members out.
- Whether llama.cpp sends `message_start` for an answer with no token.
- llama.cpp at any other commit: the form is the source's, and the README makes no claim of it.

## The pipeline

The telemetry has one path, in five stages.
Each stage has one owner and one stated loss.

```
 a harness in a task ──► the proxy's OTLP ───► the realm's socket ──► the Linker ──┐
                                                                                   ▼
 the Linker, with what a service stated in its answer ──────────► the telemetry service ──► a next receiver ──► stores
                                                                                   │
                                                                                   ▼
                                                            the read service ──► a console on the host
```

| Stage | Runs as | Does | Loses |
|---|---|---|---|
| 1. A source | A program in a task; the Linker. | Writes OTLP as JSON or as protobuf. | A task's source holds its records in memory until it sends them. A kill before that loses them, and so can an export that nothing answers. |
| 2. The proxy | `sealab-proxy` in the task's container, which runs the harness. | Serves `127.0.0.1:4318` in a realm that holds a telemetry service, and maps `/v1/traces`, `/v1/metrics` and `/v1/logs` to the endpoints `Traces`, `Metrics` and `Logs` of the realm's name. | Nothing: it answers the source with the service's status. |
| 3. The Linker | As for every call. | Checks that the realm holds the name, and states the caller's path. | Nothing. |
| 4. The telemetry service | A service of the host, with no network (`docs/reference/telemetry.md`). | Takes each export, states the caller's path on it, keeps it in its store with the model calls that it holds, and passes it on. | An export above 1 MiB, or one that is no OTLP as JSON or as protobuf: refused. The oldest exports above the bound in bytes. An export that the next receiver refuses: kept, and not passed on. |
| 5. A next receiver | The operator's choice: a standard collector on a unix socket, with the stores behind it. | Keeps the long history, and answers a standard tool. | By its own rules. |

What is of sealab's own, and what is standard:

- **Of sealab's own:** the proxy's address of OTLP and the telemetry service.
  The telemetry service is a relay with four verbs: take, stamp, keep, pass on.
  It holds the one rule that no standard has, the stamp of where a signal came from, as code that a test holds.
- **Standard:** the format at every hop, and every receiver, store and tool behind the service.

The telemetry service is no collector.
It reads an export only to stamp it and to count it, it decides nothing from it, and it has no rule that an operator writes.
What a collector does beyond the four verbs, such as a batch, a retry, a filter or a store, is the next receiver's.

The proxy serves the address beside its kinds, and not as one of them (`internal/proxy`, `otlpHandler`).
A kind is a provider that a program needs: it has one path, a name that a variable chooses, and a start that fails without it.
Telemetry has three paths, and no program fails without it.
The address is the default of an exporter of OTLP over HTTP, so a harness needs no variable for it.

The telemetry service has no network.
It reaches a next receiver on a unix socket of the host, so a route out of the host is the next receiver's alone, and the operator gives it or does not.

A standard collector's documents name what it needs to be a next receiver, or to read the journal beside it:

- Its HTTP server takes OTLP as JSON, and has a setting `transport` whose known values include `unix`.
- The journald receiver reads the lines of named units as log records, and needs `journalctl`.
- The file exporter writes OTLP as JSON, one batch to a line.

## Telemetry and the session record

A harness's telemetry does not take the place of its session record in a volume.
The two are two lanes of one pipeline, with two promises.

| | The telemetry lane | The record lane |
|---|---|---|
| Holds | Spans, events, metrics. With content on: the prompt, each tool's input and output, the body of each model call. | The session as the harness keeps it: each message, each tool result, and what a resume needs. |
| Promise | Best effort, and live. | Whole, and at rest. |
| Written | To memory, and sent at an interval or at the session's end. | To the disk, as the session runs. |
| After a kill of the task | What was not sent is lost. | Whole up to the kill. |
| Format | OTLP, the same for every harness that exports it. | The harness's own. |
| Read by | The operator, on the host. | A task that holds the volume. |
| Size, with content | The body of each call repeats the conversation: it grows with the square of the session's length. | It grows with the session's length. |

- **The record lane keeps every session.**
  A realm's maker sets the harness's directory into a volume (`docs/reference/agents.md`, "Claude Code").
  Nothing between the harness and the disk can drop a line.
- **The telemetry lane finds a session.**
  Every exported record of Claude Code carries `session.id`, which is the name of the session's file.
  A processing step goes from a span or a cost to the whole record by that id.
- **The loss of the telemetry lane is at its source.**
  The harness's exporter holds records in memory, and no stage after it can bring back what a killed task did not send.
  So no setting of the pipeline makes the telemetry lane whole.

A third record is possible, and it is the system's own word: the inference service sees the whole body of every model call of every harness.
It keeps none (`docs/reference/telemetry.md`, "What the service does not do").
"Open" asks whether it should.

## The order of work

Each step is of use alone, and each later step stands on the ones before.

1. **The join, in the journal.** Built.
   The Linker takes or makes a trace context for each call, passes `traceparent` on, and writes the trace id, the span id, the duration and the bytes on its line of the call.
   Each service writes the trace id on its line, as do the Linker and the inference service (`service/trace.go`; `traceOf` in `internal/linker/realm.go`).
   The inference service removes the trace context from its call to the provider (`outboundHeader` in `internal/inference/inference.go`).
   An operator joins the lines of one call by one id.
   A task's environment holds its trace context, a call of the task with no context of its own is in that trace, and `Show` and `List` give its id (`tracedEnv` and `taskTrace` in `internal/linker/env.go`).
2. **The usage, and the watch.**
   The usage is built: the Runner reads the usage of a slice from systemd (`Systemd.Usage` in `internal/runner/usage.go`), and `List` and `Show` give it with `usage`.
   The watch is not built: the Linker does not give the Runner's events to a caller.
3. **The telemetry service and the proxy's address of OTLP.** Built.
   A harness takes part by variables, and its exports are kept with the path of its task (`internal/telemetry`; `otlpHandler` in `internal/proxy`).
   A session of Claude Code has sent through them, on a Linker and a Runner of a test (`TestAHarnessSendsTelemetryThroughTheProxyAndTheLinker` in `internal/runner`).
   The service has an image and a unit, and the operator installs it by hand (`docs/reference/telemetry.md`, "The image and the unit").
4. **A console,** on the host. Built.
   `sealab top` shows the tree of the realms and the tasks, with the processor, the memory and the model calls of each, from the Linker's lists and `Usage`, and the view of a line shows its spans from `Trace`, with their attributes from `Follow` (`internal/top`; `docs/reference/views.md`, "The view of a host").
5. **The Linker's spans** ("One sender"). Built.
   The Linker sends a span for a call, the service states its facts in its answer, and the inference service counts the tokens ("The count of a model call").
6. **Long work** (`spans-of-long-work.md`). Built.
   The CLI and the module for Python send the `TRACEPARENT` of their environment, the module has `span`, a span of the task's trace, the store keeps the links of a span, and the Linker states a task's start as a log record.
   The span of a task's life has the names of the standard for its exit status and its error.
   The intake takes protobuf.
   A task whose maker names a trace context in `TRACEPARENT` is below the span of its life, in the maker's trace.
   The store makes an open row of the record of a task's start, which the span of the life replaces, so a view of a task that runs has the span of the task.

## Left for later

- **A wider read for a task.**
  An agent above reads what its team used.
  A realm that a task makes is below the realm that the task is in, and not below the task's own path, so the rule of the path gives a task its own telemetry alone.
  The Linker knows which realms a task made, and the service does not.
  With a wider read come two points: with content on, a task above reads the prompts of the tasks below it; and a count or a gap in an answer can speak of a realm outside the scope.

## Open

- **Whether a realm binds `sealab.telemetry.write`.**
  A realm that holds it sends a harness's own export, which gives the steps of a session and the tokens by the harness's count.
  The Linker's spans need no bind.
  Now that the inference service counts the tokens, the harness's export is of use for the steps alone.
- **Which calls make a span.**
  On one host, the Linker wrote about 2,500 lines of a call in an hour, and 1,800 of them were reads of `sealab.realm/List`.
  A span for each is a row for each, and an export of telemetry is itself a call.
  So a call of the system's other endpoints and of `sealab.telemetry.write` makes none, and a call of `sealab.telemetry.read` from the root makes none (`docs/reference/telemetry.md`, "The Linker's spans").
  A view in a realm still adds a span at each poll of `Usage`: a service that says in its answer that its call makes no span would end that, and would let the root's calls of the read service have spans.
- **What a removal of a realm states of a task that ended just before.**
  The span says `removed` for each task that the Linker had not seen end.
  A question to the Runner for each such task, at the removal, would state the true end, and costs a call for each task.
- **The trace of a task that runs for days.**
  A call with no trace context of its own is in the trace of its task, so a task that never ends, such as a bot, has one trace for all of its calls, and the trace has no end.
  The bound of the rows limits what such a trace keeps: its first spans go first, as the store takes new rows of every path.
  The Linker has no rule that starts a new trace inside a task, by time or by a word of the task: a program that loops states each unit of its work as a span of the task's trace (`spans-of-long-work.md`, "The recommendation").
- **Whether a span says that its parent is a claim.**
  A call that brings a header in the trace of its own task has the word of that trace, and its parent is the client's choice.
  The span does not say that its call brought a header, so a reader cannot tell such a parent from the Linker's statement.
  Within its own trace a task can so put a span below any span of that trace.
  A second member of the span can say it.
- **What a cursor says of other realms.**
  A cursor of `Usage` and of `Follow` is a sequence number of every export of the host.
  A caller that reads its own path learns from two cursors how many exports the whole host took between them.
  A cursor for each path would say nothing of another path, and `gone` would need a rule for each path too.
- **What `rows_after` says of other realms.**
  `rows_after` is one time for the store: the time of the latest export whose rows went, of whatever path.
  A task that sends small exports of its own steps the trim, and reads from `rows_after` the times, and so the order, of the exports of every path of the host.
  Should a reader below the root get a time of its own paths alone, or none?
- **What one sender makes the service keep.**
  The exports have one window for the host, and the rows one bound for the whole store, so one realm can fill each.
  With the Linker's spans, a realm fills them with no bind: each call of a host's service is a span and an export, and the Linker's queue of spans is one for all callers.
  A loud sender then pushes the exports of other paths out of `Follow`, which says what went, and their rows out of `Usage` and `Trace`, which give the time of the latest export whose rows went.
  A bound for each path, of exports and of rows, would let no sender take what another needs.
- **A memory limit of the service's unit.**
  The unit has none.
  Does the unit need a memory limit before an install?
- **An export that a client sends twice.**
  The service keeps both, and `Usage` counts a span that comes twice as one call.
  An exporter sends again when it gets no answer, so the case is real.
- **Whether a call of a task waits for the next receiver.**
  It does, up to 5 seconds.
  A queue in memory ends the wait, and is one more thing that can lose.
- **Whether a signal other than a task's life carries names.**
  The service runs on the host, and can read a realm's name and a task's label from `List`.
  The record of a task's start and the span of its life carry the label and the realm's name, because a removal takes both out of `List`.
  Every other signal carries the path of ids alone, and no signal names a realm above the task's: a task reads its own telemetry.
- **Who reads content.**
  With content on, the store holds a task's prompts and its tools' output, and a caller of `Follow` reads those in its scope.
  A next receiver with a network can carry content off the host.
- **Whether the inference service keeps the bodies of calls.**
  It would be whole, the same for every harness, and stated by the system.
  It holds every prompt of every realm in one place.
- **Which attributes a metric carries.**
  A task's id on each metric makes a series for each task, with no bound in a store.
  A metric can carry the realm alone, and events and spans the task.
- **Where the watch is:** an endpoint of `sealab.task`, or of a service of its own.
- **The wall in a volume of records.**
  Each task of a realm reads every other task's session record there.
- **Whether sealab's parts use the OpenTelemetry SDK for Go.**
  It adds many modules to the Linker's binary.
  Spans and log records as JSON need none.

## Not verified

- A standard collector as the next receiver. "The pipeline" gives what its documents say, and nobody ran one.
  The page of the OTLP receiver does not name `transport`, which is a setting of the HTTP server that it uses.
- What a kill of a task loses of an export.
- What a harness loses when nothing answers its export.
- One trace from a model call's span to the inference service's line.
  The first half is shown: the spans of a session are in the trace of the call that started its task (`TestAHarnessSendsTelemetryThroughTheProxyAndTheLinker` in `internal/runner`).
  The second half is shown alone.
- Whether Claude Code or the Codex CLI writes the value of `TRACEPARENT` into the body of a model call or into a header other than `traceparent`.
  In 10 calls of Claude Code through the whole-path test, the stand-in provider got no header with a value in the form of a trace context.
  It keeps no body, so the body is not shown.
- The Codex CLI's export.
- The unit of the service under systemd.
  The image ran as a container with a read-only root, by hand, with the flags that Quadlet makes of the unit (`docs/reference/telemetry.md`, "The image and the unit").
  No host started the unit, so its restarts and its directories below `%t` and `%S` are not shown.
- A build of the service in a realm, against the realm's bound on memory.
- A reader that reads slower than the service removes: a follow that falls behind gets `gone` in the middle of its stream, and no test holds it there.
- The store for longer than a minute of load, and on arm64.
- What a loss of power does to the store.
- The cost of reading the usage of each slice of a host at an interval.
