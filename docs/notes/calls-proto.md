# A prototype of a task's calls through its tether

This is an experiment on the road of `tether.md`, "The task's calls".
The road is on by default, and `sealab linker --calls=false` turns it off.

The question: for one real call of a model, does `sealab top` show the same calls, tokens and model for a task by the new road as by the relay, and does the call live through a restart of the Linker?

By the tests, a call by the new road gives `Usage` the right count, model and tokens, and the call lives through a restart of the Linker.
Tests of Go make the same call by both roads, and compare the status, the bytes and the facts.
The check `calls` makes 10 calls by each road, and fails when `Usage` gives the two roads different rows.
`tethercalls_test.go` in `internal/linker` runs the real `sealab-tether`, Linker, llama service and telemetry service.
A test plays podman, the Runner is a fake, and a stand-in is the llama.cpp server.
A streamed call outlives a restart of the Linker, and `Usage` gives the caller one call with the model and both counts of tokens.
No run with systemd and podman has taken the measures below.

## What the prototype holds

- The road is on by default, and `sealab linker --calls=false` turns it off.
- A Linker with `--calls=false` connects to no tether.
  At its start it removes each socket file of each task of its records, and the directory of the control sockets.
  Each of those tasks then calls by `sealab.sock`, with no new start.
  A connection that a service holds goes on until it ends, and the Linker keeps no copy of it.
  The server's library ends one that has no call in progress after 30 seconds: `sealab.py` and the package `service` alike.
  It ends one with a call in progress after 15 minutes: `sealab.py` when the function runs that long, and the package `service` when no byte moves for that long.
  The Linker states no end of such a connection, so its span stays open.
  A Linker with calls that starts later gives such a task no socket until the task starts again.
- Each control connection starts with the Linker's word of its version.
  A tether of another version answers with its own and ends the connection, and the Linker leaves that tether.
  The Linker removes that task's socket files, and the tether closes its listening ends and ends at once each connection that waits for a Linker.
  The task then calls each name by `sealab.sock`.
  A connection that an earlier Linker handed goes on.
  This is a bridge for the case alone: an install with a Linker of another version still starts each such task again.
- A task of a tether with no control connection has `sealab.sock` alone, so the first install of the road starts no task again.
- The Linker makes one socket for each name, below `/run/sealab/call`, and hands the tether its listening end.
- A name that comes while the task runs has its socket then.
  A name that goes loses its socket, the tether closes its listening end, and the Linker ends each connection that it gave for the name.
- A name that leads elsewhere keeps its socket, and the Linker cuts each connection that it handed to a service for it.
  A connection that the Linker serves itself stays: the Linker decides each call on it anew.
- The tether connects to the Linker at its start, before the runtime, and takes the ends there, so each socket is in place before the task's first process runs.
- The tether also listens at a control socket, where a Linker that starts later connects once, and connects again when a control connection ends, no more often than once in a second.
- A tether with no Linker at its start tries its connect again for 10 seconds, takes a Linker that connects to its control socket in that time, and then fails the start.
- At each control connection the tether says each name that it holds.
  The Linker then makes each socket that the realm holds and the tether lacks, and tells the tether to drop each that the realm has lost.
- The tether waits in no send, and holds at most one unsent record for each connection of its task.
  A connection of the task that has no connection from the Linker within 10 seconds ends.
- A send of the Linker that does not go within a second ends the control connection.
- The Linker keeps the record of each open connection beside the control sockets, with the cookie and the peer of its socket.
  It ends each record that the tether gives no copy of.
- A name of more than 85 bytes has no socket, because `/run/sealab/call/NAME.sock` would pass the 107 bytes that the address of a unix socket holds.
  A task reaches it by `sealab.sock`.
- The Linker hands a connection to a served name whose server says `first_line` in its own description, and not in one that the Linker of another realm passes on.
  It serves each other connection itself, as it serves `sealab.sock`.
- The tether of an attached task takes the caller's connection from the Linker at its start.
  A caller of `Run` that asks for it, as `sealab task run` does when the description of the task service says `attach`, gets `101`, and speaks frames with the tether.
  Its bytes pass the caller's tether and the task's tether, and no Linker.
  The record of the Linker's span of the call ends at a restart of the Linker.
- For each other caller of `Run` the tether takes one end of a pair, and the Linker relays the other.
- The package `service` and `sealab.py` take a first line and a relayed call on one socket.
- The package `service` sends a span for each call of a first line, with a bound and a retry, and ends a connection that stands still for 15 minutes, and a wait for the next request after 30 seconds.
- Each inference service reads the first line, and writes the trailer for its caller, as for a relayed call.
  A service that states facts says `first_line` only when its realm holds `/telemetry/write` at its start, so that the span of each call has a road.
- The telemetry service counts that span for the caller.
- The proxy of a task takes the socket of its model when the task has it.
- The command `sealab` and `sealab.py` take the socket of a name for each call, when the task has it.
  A description and the list of names stay on `sealab.sock`.

`sealab.sock` stays in each task, so one task has both roads.

## Measures

`nix build -L .#checks.x86_64-linux.calls` takes them on one machine, and needs KVM.
`calls-test.nix` in `nix` holds the test.
Each line of the log that starts with `MEASURE` is a result, and its number is the number here.

The road `main` is the relay of this build: a call on `sealab.sock` of a Linker with calls.
It is not a build of `main`.
The road `branch` is the call on the socket of the name.

| | Measure | `main` | `branch` |
|---|---|---|---|
| 1 | Calls, input and output tokens, and model in `Usage`, for 10 calls | not measured | not measured |
| 1 | Delay from the end of a call to its row, median and worst | not measured | not measured |
| 2 | Spans of one call: which, who stated each, and the trace | not measured | not measured |
| 2 | `sealab view service model`: the calls that it shows | not measured | not measured |
| 3 | A stream of 25 s under a restart of the Linker: whole or cut | not measured | not measured |
| 4 | From connect to the first byte, 100 calls, median and worst | not measured | not measured |
| 5 | Processor time of the Linker, the tether and the service for 1 GB | not measured | not measured |
| 6 | Memory and threads of the seat with 0, 10 and 100 names | not measured | not measured |
| 7 | A stream of 25 s by `sealab service call` in a task, under a restart of the Linker: whole or cut | none | not measured |

Measure 2 should show this.
By the relay, the Linker states a span of the call, with the facts from the trailer.
By the tether, the Linker states a span of the connection, and the service states a span of the call.
For a call that reaches an endpoint, `view service` shows the call by either road, and no connection; by the tether, the status and the bytes are the server's word.

Measure 1 counts the rows of one task with one road at a time.
A call with no row 10 s after its end is lost: the measure counts it as lost, and its wait is no delay.
Measure 7 takes the road `branch` alone, because the command takes the socket of a name.
Measures 4 and 5 alternate the two roads and state the number of processors.
The 1 GB of measure 5 is a flood: the model sends as fast as the task reads.
Each row of measure 6 on `main` has a Linker with `--calls=false`.

## What the confinement of the seat gains

A seat with no sockets of calls gains nothing.
A seat with them gains these calls in its seccomp filter, in `seat_calls` of `confine.rs`:

| Call | Bound by the filter |
|---|---|
| `accept4`, `shutdown` | none |
| `recvmsg` | none |
| `sendmsg` | the flags `MSG_NOSIGNAL` and `MSG_DONTWAIT` |
| `recvfrom` | a null address |
| `sendto` | a null address |

The seat gains no `socket`, no `bind` and no `connect`, and Landlock gains no right.
The seat binds its control socket and connects to the Linker before the confinement.

## The rule for `Usage`

A span of a task is one model call of the path C when all of these hold:

1. A link of it with the attribute `sealab.connection` names the Linker's span of a connection in C. Its parent gives nothing.
2. That span names the path S to which the Linker handed the connection.
3. The export of the span came from S.
4. The span starts within the life of the connection.

The rule holds whichever comes first, the Linker's record or the span: see "The model calls" in `../reference/telemetry.md`, "The store".

The span keeps the speaker `task` and its own path.
Only the row of the call is of C.

The Linker says who called and who served.
The server says how much and how often.
A server can state any number of calls and any amount, for a caller that holds a connection to it, while the connection is open.
By the relay, the Linker counts the calls, and the server states the amount.

A task that serves a name and calls it counts for itself.
By the relay, such a task can do so too.

## What the design did not have

1. **The join of traces moves the server's span.**
   The Linker adds `traceparent` to each call that it relays, so the telemetry service joins a task's spans into the task's trace.
   An export of the server would then leave the caller's trace.
   A link to the span of the connection marks the span, and the join leaves it when the rule for `Usage` holds for that link as the export comes.
2. **The parent is not always the record.**
   A client that sends its own `traceparent` is the parent of the server's span.
   The link names the connection, whatever the parent.
3. **The record can come after the server's span.**
   The Linker queues the record of the begin, and hands the connection over without a wait.
   The telemetry service keeps the span's call until the record comes.
4. **A restarted Linker ends a span that it did not begin by two words.**
   It keeps the record of each open connection, and the tether says when it has given each copy.
5. **The key of the server's path cannot start with `sealab.`.**
   The telemetry service refuses such a fact of a span, so the rule reads `server.path`.
6. **The design states two roads for a bind with a part below the server.**
   The table of what the Linker hands over gives such a bind to the relay.
   The table of attacks puts the part in the first line.
   The prototype hands the connection over, with the part in the line.
7. **A server's spans are under the server's path.**
   The telemetry service gives a caller those that count, at the caller's path: see "The read service" in `../reference/telemetry.md`.
8. **The tether waits at systemd's barrier.**
   A stand-in for systemd must close the descriptor that the tether sends.

## Shortcuts that the real piece must not take

- Each name of a task has its own bound of connections that the Linker serves itself, so a task's bound grows with its names.
- The Linker keeps a server's word `first_line` for as long as it runs.
- A full queue of spans, or a stop of the Linker, drops the record of a begin that waits there, and the server's spans of that connection then count for no caller.
- Only a served name moves.
  A service of the host stays on the relay.
- The proxy looks for the socket at each call.

Not built: a set, the inward name of a caller's own realm, HTTP/2 to a moved service, and a tether and a Linker of two versions.
