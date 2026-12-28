# A prototype of a task's calls through its tether

This is an experiment on the road of `tether.md`, "The task's calls".
It is not for `main`.

The question: for one real call of a model, does `sealab top` show the same calls, tokens and model for a task by the new road as by the relay, and does the call live through a restart of the Linker?

By the tests, a call by the new road gives `Usage` the right count, model and tokens, and the call lives through a restart of the Linker.
No test of Go makes the same call by the relay.
The check `calls` makes 10 calls by each road, and fails when `Usage` gives the two roads different rows.
`tethercalls_test.go` in `internal/linker` runs the real `sealab-tether`, Linker, llama service and telemetry service.
A test plays podman, the Runner is a fake, and a stand-in is the llama.cpp server.
A streamed call outlives a restart of the Linker, and `Usage` gives the caller one call with the model and both counts of tokens.
No run with systemd and podman has taken the measures below.

## What the prototype holds

- `sealab linker --calls` turns the road on.
- The tether listens at a control socket and holds one socket for each name, below `/run/sealab/call`.
- A name of more than 102 bytes has no socket, because the path of a unix socket holds at most 107 bytes.
- The Linker hands a connection to a served name whose server says `first_line` in its description.
  It serves each other connection itself, as it serves `sealab.sock`.
- The package `service` takes a first line and a relayed call on one socket.
  It sends a span for each call of a first line, with a bound and a retry, and ends a connection that stands still for 15 minutes.
- The llama service reads the first line, and writes the trailer for its caller, as for a relayed call.
- The telemetry service counts that span for the caller.
- The proxy of a task takes the socket of its model when the task has it.

`sealab.sock` stays in each task, so one task has both roads.

## Measures

`nix build -L .#checks.x86_64-linux.calls` takes them on one machine, and needs KVM.
`calls-test.nix` in `nix` holds the test.
Each line of the log that starts with `MEASURE` is a result, and its number is the number here.

The road `main` is the relay of this build: a call on `sealab.sock` of a Linker with `--calls`.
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

Measure 2 should show this.
By the relay, the Linker states a span of the call, with the facts from the trailer.
By the tether, the Linker states a span of the connection, and the service states a span of the call.
`view service` counts the spans of the speaker `system`, so it should show a connection and no call for the new road.

Measure 1 counts the rows of one task with one road at a time.
Measures 4 and 5 alternate the two roads and state the number of processors.
The 1 GB of measure 5 is a flood: the model sends as fast as the task reads.
Each row of measure 6 on `main` has a Linker without `--calls`.

## What the confinement of the seat gains

A seat with no sockets of calls gains nothing.
A seat with them gains these calls in its seccomp filter, in `seat_calls` of `confine.rs`:

| Call | Bound by the filter |
|---|---|
| `socket` | the family `AF_UNIX` and the type `SOCK_STREAM` |
| `bind`, `listen`, `accept4`, `fchmod`, `shutdown` | none |
| `mkdirat` | below the directory of the sockets, by its descriptor |
| `recvmsg` | none |
| `sendmsg` | the flags `MSG_NOSIGNAL` and `MSG_DONTWAIT` |
| `recvfrom` | a null address |
| `sendto` | a null address |

Landlock gains the rights to make a directory and to make a socket, below the directory of the sockets.
The seat gains no `connect`, so it opens no connection.

The seat also needs these before and after the confinement:

- It binds the control socket before the confinement.
- It changes its directory to that of the sockets, because a path of a unix socket holds at most 107 bytes.
- It sets its umask to 0, after the runtime has the task, so that each socket has the mode 0666.
  Before that moment the runtime and the task would inherit the umask.

One belief that no test holds: Landlock bounds a socket with a path, and not an abstract one.
A seat that a task has broken could then take an abstract name in its network namespace.

## The rule for `Usage`

A span of a task is one model call of the path C when all of these hold:

1. Its parent, or a span that it links to, is the Linker's span of a connection in C.
2. That span names the path S to which the Linker handed the connection.
3. The export of the span came from S.
4. The span starts within the life of the connection.

The rule holds whichever comes first, the Linker's record or the span: see "The model calls" in `../reference/telemetry.md`, "The store".
A span that comes first counts only by a link with the attribute `sealab.connection`, and not by its parent.

The span keeps the speaker `task` and its own path.
Only the row of the call is of C.
It needs no attribute for facts.

The Linker says who called and who served.
The server says how much and how often.
A server can state any number of calls and any amount, for a caller that holds a connection to it, while the connection is open.
By the relay, the Linker counts the calls, and the server states the amount.

A task that serves a name and calls it counts for itself.
By the relay, a server whose realm holds the attribute `sealab.telemetry/facts` can do so too.

A restart of the Linker widens this.
The next Linker does not state the end of a connection that it did not open.
The span of that connection stays open, and the server can then count calls for the caller after the connection ended.

## What the design did not have

1. **The join of traces moves the server's span.**
   The Linker adds `traceparent` to each call that it relays, so the telemetry service joins a task's spans into the task's trace.
   An export of the server would then leave the caller's trace.
   A link to the span of the connection marks the span, and the join leaves it when the rule for `Usage` holds for that link as the export comes.
2. **The parent is not always the record.**
   A client that sends its own `traceparent` is the parent of the server's span.
   The same link names the connection then.
3. **The record can come after the server's span.**
   The telemetry service then keeps the span's call until the record comes.
   The Linker still sends the record of the begin before it hands the connection over, and waits for the send.
   This costs each new connection one export.
4. **A restarted Linker cannot end a span that it did not begin.**
   It needs the record of each open connection, or the tether's word.
5. **The key of the server's path cannot start with `sealab.`.**
   The telemetry service refuses such a fact of a span, so the rule reads `server.path`.
6. **The design states two roads for a bind with a part below the server.**
   The table of what the Linker hands over gives such a bind to the relay.
   The table of attacks puts the part in the first line.
   The prototype hands the connection over, with the part in the line.
7. **A server's spans are under the server's path.**
   A caller that reads `Trace` at its own path does not see them.
8. **The umask of the seat.**
   See "What the confinement of the seat gains".
9. **The tether waits at systemd's barrier.**
   A stand-in for systemd must close the descriptor that the tether sends.

## Shortcuts that the real piece must not take

- The Linker gives the names once, when it connects.
  A change of a bind adds and removes no socket.
- The Linker cuts a handed connection at the end of its task, and not at a change of a bind.
- Each name of a task has its own bound of connections that the Linker serves itself, so a task's bound grows with its names.
- With `--calls`, the Linker tries the control socket of each task, also of one that has no tether, every 100 ms.
- The Linker keeps a server's word `first_line` for as long as it runs.
- The span of a server that is a task goes to the server's trace when it comes before the record of its connection.
  The call still counts for the caller, and `Trace` does not show the span in the caller's trace.
- The record of a begin costs one export in the path of each connection.
- Only a served name moves.
  A service of the host stays on the relay.
- The proxy looks for the socket at each call.

Not built: a set, the inward name of a caller's own realm, an attached task and `/sys/task/Run`, HTTP/2 to a moved service, `sealab.py`, a tether and a Linker of two versions, and the other engines that state the trailer.
