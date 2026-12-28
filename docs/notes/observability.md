# Why the telemetry has its form

`docs/reference/telemetry.md` says what sealab records and who reads it.
This note gives the reasons that a change of it must keep.
`open.md`, "Telemetry", holds the open points.

## Telemetry decides nothing

Telemetry is best effort: a queue that is full drops a span, and a kill of a task loses what its program did not send.
So no part of sealab makes a decision from it.
The state of a task is the answer of `List`, and the line of a relayed call in the journal is the record of the call.

Telemetry does not replace the session record that a harness writes in a volume.
The record is whole up to a kill, and the harness's exporter holds its records in memory.
No setting of a later stage brings back what a killed task did not send.
Each record that Claude Code exports carries `session.id`, which is the name of the session's file, so a reader goes from a span to the whole record.

## One sender

The Linker is the one sender of the system's telemetry.
No service of the host sends, and the Runner does not.
The Linker relays each call or hands over its connection, so it states each caller with no code and no bind of the caller. A server states the calls of a handed connection itself, through `/telemetry/write` of its realm.
A service states what only it knows, such as the tokens of a model call, in the trailer of its answer to a relayed call.
So on the relay a service needs no channel out, no mount and no sender, and no part asks who a sender is: the Linker knows which service it called.
Work of a service outside a call makes no span.

Two other shapes are tempting, and each costs more:

- A socket for each service that sends.
  Each service then needs a sender, each unit a mount, and the telemetry service a rule to find each directory.
- A reader of the journal.
  The form of a line then becomes a contract, and the reader can read every task's log.

## The count of a model call

The inference service counts the tokens, and not the harness.
Its count holds for every caller, with no harness and no bind, and a task cannot state it.
`Usage` does not add the harness's own count, so no call counts twice.

## A span is work that has ended

A span is a unit of work that has ended.
What lives on is a resource, and its state is in `List`.
What says that work started is an event: the Linker states the start of a task as a log record.

Do not send a span at the start and again at the end:

- OTLP has no open span, so no standard receiver knows the first form.
- Receivers differ on two spans of one id: Jaeger keeps both, and Tempo keeps the first.
- When the end is lost, a span with a false end stays. A log record says only that the work started.
- A proposal for OpenTelemetry's conventions states open work as events, and none states it as an open span.

## The span of a task's life

A task has a span of its life, at the task's own path.
The span of the `Run` or `Spawn` that started the task has the path of the caller, so a reader of the task's realm cannot read it.
A `Spawn` also ends at once, and a `Run` lasts as long as its task, so the two would give one fact two forms.
The Linker states the span, so it is the system's word and a task needs no code.

## The trace of a call

A call with no trace context is in the trace of its task.
A proxy of a mesh starts a new trace there, because it does not know which request made the call.
The Linker knows the task from the socket.
The cost is a task that runs for days: it has one trace for its life.

A program that loops states each unit of its work as a span, a child of the span in `TRACEPARENT`, and not as a trace of its own with a link.
The interface is the wire alone: the header `traceparent`, the variable `TRACEPARENT`, and OTLP at `127.0.0.1:4318`.
The command line and the module for Python are clients of the wire, so a program with an OpenTelemetry SDK needs neither.

A caller can put a span of the Linker's into any trace.
This stands, because a trace id gives no access and each span has the path of its caller by the Linker's word.
`sealab.trace_by` says who chose the trace, and it goes down with the trace, because the span that holds the claim can be in another realm or lost.
