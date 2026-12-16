# RFC: the transport of a task

This note says how one call carries a task to its caller, and why the call has the form that it has.
The recommendation is built: HTTP/2 at the realm's socket, `sealab.task/Run`, and the log in the journal (`docs/epochs/2026-11-29-guavid.md`, "Decisions").
The points under "Open" are not built.

## The problem

A caller runs a command in a task and uses what the command gives.
The plain case is `tar`: `tar c` of a volume, whose output the caller writes to a file, and `tar x`, whose input is a file of the caller's.

A command is a process, and a process has four channels:

- an **input**, which it reads;
- an **output**, which is its result;
- a **log**, which is its standard error;
- a **status**, which it gives once, at its end.

A caller that consumes a command needs the four as they are.
It needs the bytes of each stream, of any size, as they come.
It needs to know that a stream is whole, and it needs the status to know what the bytes are worth: a `tar` that exits 2 after its last byte gave an archive that the caller must not trust.

A call of sealab is one body and then one answer.
That is one channel each way, one after the other, and no word after a stream.
So a call carries one or two of a task's four channels, and every design on it chooses which channels to leave out.

## What the transport must do

Must:

1. **Whole or known to be cut.** The caller tells a stream that ended from a stream that broke, for each channel.
2. **The status comes with the data,** after the last byte, on the same path. A caller needs no second question to learn that a task failed.
   This holds also for a task that ends before its input does.
3. **The log is apart from the output,** and both come as the task writes them.
4. **Input of any size** comes from the caller, and the task learns that its input has ended while its output still runs. `sort` and `tar x` need that.
5. **No hop holds a stream.** A slow reader holds the task back.
6. **One life.** The task ends when its caller goes, and the caller stops when the task ends.
7. **The Linker governs the call.** It checks the request by its rules before a byte passes, it can end the call, and nothing passes that its rules do not cover.
8. **The `sealab` command reaches it,** on the host and in a task.

Should:

9. **Input and output at once.** A filter needs it, and so does any protocol that a program speaks on its standard streams.
10. **One kind of task.** A task in the background and a task that a caller consumes differ in where the far end of each channel is, and in nothing else.
11. **A quiet task is not taken for a dead call.**
12. **A plain HTTP client, such as `curl`, consumes a stream** with no reader of sealab's own. This is not important now.

Not asked: a terminal, with its size and its signals; a caller that comes back to a task after it went; the true order between output and log.

## Before this design

| Channel | A task in the background | A task in the foreground, before |
|---|---|---|
| Input | None. | None. |
| Output | Kept, the first 1 MiB. Read by a second call. | The answer of the call, with no bound. |
| Log | Kept in the journal today (see "The log of a task"), and the last 1 MiB before. Read by a second call. | Kept. A second call follows it while the first runs. |
| Status | Read by a second call. | A cut says that the task failed. A second call says how. |

That foreground carried one channel and left three to a record.
It failed 2 and 4, it gave the log only to a caller that made a second call by the task's id, and it was a second way to start a task, against 10.
The column of the background shows the task before this design, and the log of such a task is now in the journal ("The log of a task").

## Prior art

| System | The connection | Output and log | Status | End of a stream | Both ways |
|---|---|---|---|---|---|
| Docker attach and exec | An HTTP connection that the daemon takes over. | Frames: an 8-byte header with the stream's type and a length. | A second call, `wait` or the exec's record. | No end frame. A reader takes a broken header for an end. | Yes |
| Docker archive | A plain HTTP answer, a tar. | One stream. | None. | A late error is written into the body after the 200. Read from the source, not tried. | No |
| Kubernetes exec | WebSocket, earlier SPDY. | A channel number in the first byte of each message: 0 to 4, and 255 for a close. | In band: a JSON status on channel 3, with the exit code. | Version 5 adds a close for each stream. A clean close is an end, any other an error. | Yes |
| SSH | Its own protocol. | Two message types on one channel. | In band: the request `exit-status`. | `EOF` ends one direction, `CLOSE` the channel. | Yes |
| gRPC | One HTTP/2 stream for each call. | Messages with a 5-byte prefix. | In the trailers, always sent. | `END_STREAM` on the trailers. A reset is an error. | Yes |
| Nomad exec | WebSocket. | JSON frames, the data in base64. | In band: a frame `exited` with the exit code. | A close frame for each stream. A close before `exited` is an error. | Yes |
| Incus exec | One WebSocket for each stream, and one for control. | A connection each. | The record of the operation. | An empty message. | Yes |
| `systemd-run --pipe` | None: the caller's own descriptors go to the unit. | The caller's own. | Properties of the unit. | The kernel's. | Yes |

What it teaches:

- **Every system that carries a process has channels on one life.** None of them starts the process by a second kind of call for each direction.
- **The status in band is the common answer,** and the systems that lack it show why.
  Docker's format has no end frame, and its reader cannot tell a cut from an end.
  Kubernetes could not say over WebSocket that the input had ended, and its version 5 adds a close for a stream. It also had an issue of output cut with no error.
  Nomad's client refuses an answer that closes before the exit frame.
- **`kubectl cp` is this RFC's plain case,** a `tar` through exec. It needs `tar` in the image, and it has an issue of `unexpected EOF` on large files.
- **The older systems leave HTTP to get both ways.** Docker takes the connection over, and Kubernetes upgrades it.
  HTTP/2 gives both ways inside a call, and gRPC stands on that.
- **Passing descriptors is the one design with no transport.** It works on one kernel only, and no middle part sees the bytes.

## What the tries show

A scratch program stands for the two hops of a task's call, each a server of Go's `net/http` on a unix socket.
The far server plays a task that copies its input to its output.
It runs no part of sealab.

| Form | Connection | Caller | Result |
|---|---|---|---|
| Output as the answer, status in a trailer | HTTP/1.1 | Go, 20 calls of 64 MiB | Whole, with the status. 864 MiB/s. |
| The same | HTTP/2 | Go, 20 calls of 64 MiB | Whole, with the status. 934 MiB/s. |
| Frames: output, log, and a last frame with the status | HTTP/1.1 | Go, 20 calls of 64 MiB and 5 of 200 MiB | Whole, with every log frame and the status. 854 MiB/s. |
| The same | HTTP/2 | Go, 20 calls of 64 MiB and 5 of 200 MiB | The same. 882 MiB/s. |
| Output as the answer, status in a trailer | HTTP/1.1 and HTTP/2 | `curl`, on each 10 calls with the body from a file and 10 from a pipe, of 64 MiB | Whole. `-D` holds the trailer in the 10 calls from a file; the others did not look. |

The task copies its input to its output, and no hop holds 64 MiB, so in every call the answer came while the caller still sent.

- **Body and answer overlap on HTTP/1.1,** through two hops, with Go's client and with `curl`. No upgrade is needed.
- **Frames cost no rate that a run can show on HTTP/1.1,** and about 5% on HTTP/2. Each figure is one run, and a second run of the same forms put frames ahead on HTTP/1.1.
- **HTTP/2 without TLS works on a unix socket,** with Go and with `curl --http2-prior-knowledge`. It is not faster in a way that matters here.
- **One socket answers both versions.** The same server of Go gave `curl --http1.1` and `curl --http2-prior-knowledge` the whole answer and the trailer.
- **An answer that comes before the body's end reaches a caller that reads at once, and not one that reads late.**
  A second program plays a task that reads 4 KiB, writes 64 KiB of frames and its status, and ends, while the caller sends 200 MiB.

  | Connection | The caller reads | Got the status |
  |---|---|---|
  | HTTP/1.1 | at once | 10 of 10 |
  | HTTP/1.1 | 1 s late | 0 of 10 |
  | HTTP/2 | at once, and 1 s late | 10 of 10 each |
  | HTTP/1.1, and the far server reads and drops the input after the status | 1 s late | 10 of 10 |

  Go's server closes an HTTP/1.1 connection 500 ms after a handler returns with the body unread (`net/http`, `rstAvoidanceDelay`).
  The caller's next write then fails, and Go's client closes its side with the answer unread.
  The caller sees a cut, and never a false success, but the status that the task gave is lost.
  The loss is in the last buffer, so it takes the short answers: an error in the log, and the status.
  On HTTP/2 the server sends its whole answer and then tells the caller to stop.

## The options

**A. One channel for each call, the rest in a record.** The foreground before this design.

**B. One call for each channel, on a task by its id.** One call starts the task. Then one call gives its input, one reads its output, one reads its log, and one waits for its status.
HTTP stays as it is, and each stream is plain bytes.
The caller joins four calls.
The life of the task hangs on no single call, so new rules say which call's end ends the task, and what becomes of a task whose output nobody reads.

**C. One call, in HTTP's own parts.** The body is the input, the answer is the output, and a trailer is the status.
The output stays plain bytes for `curl`.
HTTP has no part for the log, so the log stays a second call.
RFC 9110 lets any part between drop a trailer, and tells a server not to send in one what the client must receive.

**D. One call, in frames.** The body and the answer are each a run of frames. A frame names its channel and its length.
The answer ends with a frame that holds the status, and an answer without it is cut.
The call is an ordinary `POST` that the Linker has checked.
The answer is not plain bytes: a caller needs the `sealab` command or a small reader of frames.

**E. An upgraded connection with a channel protocol,** as Kubernetes and Docker have.
It gives what D gives. The Linker refuses an upgrade by its first rule, because its rules no longer cover what passes after one.

**F. The caller's own descriptors,** as `systemd-run` has.
The caller passes its ends over the unix socket, and the Runner gives them to the unit.
No part copies a byte, and the Linker sees none.
It serves no caller on another machine, and a descriptor other than a pipe is a risk to the host.

| | A | B | C | D | E | F |
|---|---|---|---|---|---|---|
| 1. Whole or cut | Yes | Yes | Yes | Yes | Yes | Yes |
| 2. Status with the data | No | No | Yes, if no part drops the trailer | Yes | Yes | No |
| 3. Log apart and live | By a second call | Yes | By a second call | Yes | Yes | Yes |
| 4. Input | No | Yes | Yes | Yes | Yes | Yes |
| 5. No hop holds a stream | Yes | Yes | Yes | Yes | Yes | Yes |
| 6. One life | Yes | Needs rules | Yes | Yes | Yes | Needs rules |
| 7. The Linker governs | Yes | Yes | Yes | Yes, with a changed rule | No | In part |
| 8. The `sealab` command | Yes | Yes | Yes | Yes | Yes | Yes |
| 9. Both ways at once | No | Yes | Yes | Yes | Yes | Yes |
| 10. One kind of task | No | Yes | Yes | Yes | Yes | Yes |
| 11. A quiet task | No | No | No | Yes, by an empty frame | Yes | Not known |
| 12. A plain HTTP client | Yes | Yes | Yes | It gets frames | No | No |

Row 7 needs a word.
The contract calls a connection that carries bytes both ways at once a tunnel, and D is one by those words.
What the rule protects is that the Linker checks every request, and that no second request passes unchecked.
D keeps that: one checked `POST`, and frames that are its body and its answer.
E does not: after an upgrade the connection carries what the Linker's rules do not name.
D still changes the words of the rule.

## HTTP/1.1 or HTTP/2

The options say how the channels share a call.
Which version of HTTP carries the call is a second question, and the frames are the same on both.

| | HTTP/1.1 | HTTP/2 |
|---|---|---|
| Body and answer at once | Tolerated, not promised. RFC 9110 tells a client to go on sending when an answer comes early. Go's server holds the answer back unless a handler asks, because a client that sends its whole body before it reads would stall. | Permitted: a server may send a whole answer before the request ends (RFC 9113, 8.1). Each stream has its own two directions, so a client reads as it sends. |
| A cut | The connection closes. | A reset of the one stream, with a code. The connection lives. |
| A task that ends before its input | The answer costs the connection, and a caller that reads late loses the answer with it ("What the tries show"). A service that reads and drops the rest of the input repairs it. | The server sends the whole answer and then tells the client to stop. Nothing is lost. |
| A word after the stream | A trailer, which any part between may drop. | A trailer that is the stream's own end. |
| A window for each stream | None. | One for each stream and one for the connection. A call is still one stream, so the output and the log of one answer share a window. |
| Clients | Every HTTP client. Some read while they send: `curl`, Go's client and Node's `http` do, and Python's `http.client` does not. | A client must know before it connects, because nothing negotiates without TLS. `curl` has a flag for it, and Go has it since 1.24. A client of HTTP/2 reads while it sends. |
| The protocol at the realm's socket | Text, and one request at a time on a connection. | Frames, compressed headers, many streams and windows. Go's server has had faults there that HTTP/1.1 cannot have: the rapid reset of streams (GO-2023-2102), a flood of header frames (CVE-2023-45288), and four more that Go's database lists in 2026. |

HTTP/2 does not settle the channels.
One call gives one stream out, and a task has an output, a log and a status, so the frames stay.
A window for each channel would need a call for each channel on one connection, which is option B with its problem of one life.

Three forms:

1. **HTTP/1.1 alone.** Body and answer overlap for the call of a task, by a rule of sealab's own.
2. **Both versions on the realm's socket.** The call of a task overlaps on both. On HTTP/2 that is the protocol's rule. On HTTP/1.1 it holds for a client that reads while it sends, and the description of the call says so.
3. **HTTP/2 alone.**

Form 3 shuts out every plain client, such as the harness of a model, and gains nothing over form 2.

Form 1 needs a rule of sealab's own for a task that ends before its input: the service reads and drops the input for a bounded time after the status, and the command stops sending when it reads the status.
It changes two rules of the contract for one call, and it rests a call both ways on what the specification tolerates.

Form 2 needs no such rule on HTTP/2.
It takes nothing from a plain client, and the Linker still writes a new HTTP/1.1 request to a service of the host.

HTTP/2 at the realm's socket is reviewed, on the Linker's own code.
That socket is where a task, which is not trusted, meets the Linker, which serves every realm.

- **Nothing passes the Linker's rules on HTTP/2 that does not pass on HTTP/1.1.** Go's server offers no extended `CONNECT`.
- **HTTP/2 at the socket alone repairs the early end:** 10 of 10 answers whole, against 0 of 10 on HTTP/1.1.
- **Two bounds do not hold as they are.** The Linker bounds connections, and one connection carries 250 calls. The stillness counts the bytes of a connection, so a silent call beside a busy one, or beside a PING, is never cut.
  The repairs are a bound on the open calls of a realm and a stillness for each call. Each is of medium size.
- **Two forms break:** the refusal above the bound is written in HTTP/1.1, and `Connection: close` on an early answer ends the whole connection. Each repair is small.
- **A call costs less** on HTTP/2: about 20 KiB and one goroutine, against 32 KiB and two.
- **Go's record:** 13 entries for the HTTP/2 server since 2019, six of them of 2026, against 16 for the HTTP/1.1 server. Each exhausts or crashes a server, or passes a bound; none reads or writes what is not the client's own.
  A crash of the Linker ends every realm's calls, so the Go version of the Linker is then a thing to keep current.

Form 2 has two shapes for the call of a task:

- **2a. The call works on both versions.** A caller on HTTP/1.1 then needs form 1's rule, so sealab carries both the rule and HTTP/2.
- **2b. The call is HTTP/2 alone.** A caller on HTTP/1.1 gets `invalid_argument`. No rule of sealab's own is needed, and the contract's rules for HTTP/1.1 stay as they are.
  The `sealab` command speaks HTTP/2 for this call.

## Recommendation

**D: one call, with the answer in frames, and form 2b: the realm's socket answers both versions, and the call of a task is HTTP/2 alone.**

- It is what the prior art converges on, a set of channels on one life with the status in band, without the step that the prior art took out of HTTP.
  The step is not needed: HTTP/2 gives both ways inside one call that the Linker has checked.
- It meets every "must". Of the "should", it misses the last: `curl` gets frames.
- It gives a stream the channel for an error that it lacks.
  A frame for the task's status says what the task did. A frame for an error says what a service did, in the contract's own shape.
  The two never share a code.
- On HTTP/2 a body and an answer at once, and an answer before the body's end, are the protocol's own. sealab adds no rule for either.
- The two bounds that HTTP/2 asks for are the right bounds in any case: a call is what a realm costs the Linker, and a call is what can be still.

What the frames must hold, whatever their layout:

- the channel of each frame: output, log, status, error;
- an end for each stream, apart from the end of the call;
- a last frame with the task's status, without which the answer is cut;
- an empty frame that only says that the call lives.

The body is plain: the object that starts the task on its first line, and then the task's input.
The end of the body is the end of the input, so HTTP itself tells the task that its input has ended, and the body needs no mark of its own.
A second channel in, if one ever comes, would need frames in the body.

The Linker's call to the Runner stays HTTP/1.1.
With the caller on HTTP/2, a try lost no early answer on that hop on either version, 600 of 600.

One kind of task: the object that starts it is the same for a caller that takes its channels and for one that takes none.
A channel that the caller does not take is kept, as today.
A task whose caller takes none is a task in the background.

What it costs:

- **The plain answer goes.** `curl ... > file` gives frames, and not a tar.
- **One order for all channels.** A caller that does not read the log holds the output back. SSH, Docker, Kubernetes and Nomad accept the same: in SSH the log uses the window of the output.
- **HTTP/2 at the socket is work of its own:** the bound on calls, the stillness for each call, the refusal in frames, and the settings of the server.
- **A caller without HTTP/2 cannot consume a task.** The `sealab` command can.

C is the fallback: it changes less, it keeps the plain answer, and it leaves the log to a second call.
Its status is in a trailer, which `curl ... > file` does not show without `-D`.

## What changes in the Linker's transport

First, HTTP/2 at the realm's socket, with nothing of a task in it. It is built:

- **The server answers HTTP/2 without TLS beside HTTP/1.1,** with fewer streams on a connection than Go's 250.
- **A bound on the open calls of a realm** stands beside the bound on connections, and answers `unavailable`.
- **The stillness is of a call:** it counts the bytes of the call's body and answer.
- **The refusal above a bound is in frames** for a connection that speaks HTTP/2.
- **`Connection: close` is set on HTTP/1.1 alone.**
- **The contract says** that the socket speaks both, that the bounds count calls, and which requests Go's server refuses in the protocol's own form.

Then the call of a task:

- **"A stream" in the contract** says that a stream goes one way at a time. That stays for HTTP/1.1.
  On HTTP/2 the body and the answer of a task's call overlap, as the protocol has it. The rule against an upgrade and against `CONNECT` stays as it is.
- **The frames are a format of the contract,** for the streams of sealab's own services.
  The Linker reads no stream of a service of the host, as today.
- **The Linker's call to the Runner stays HTTP/1.1,** on a connection of its own for each call. Its handler reads the body after the answer has begun, so it does not use the gate of `requestBody`.
- **The Runner gives the unit a pipe for each channel that the caller takes,** and writes the frames.
- **A call to a service of the host stays HTTP/1.1 and one way,** and trailers stay dropped.
- **`RunForeground` goes, and the plain answer with it.** A cut then says only that the call broke, and never that a task failed.

## The call of a task

This section says how the recommendation is built. It is built.

**The endpoint.**

- `sealab.task/Spawn` is an endpoint with schemas, on either version of HTTP, for a task whose caller takes no channel.
- `sealab.task/Run` is the call that carries a task. `sealab task run` calls it.
- The call is HTTP/2 alone. A caller on HTTP/1.1 gets `invalid_argument`, and the message names HTTP/2.
- The caller takes every channel. A caller with no input ends its body after the first line.

**The body.**

- The first line is the object that `Spawn` takes. The bound on that line is the bound on the body of `Spawn`.
- The bytes after the line are the task's standard input, with no bound.
- The end of the body ends the task's input. A body that breaks stops the task.

**The answer.**

- A call that cannot start the task answers the error that `Spawn` gives, as JSON, with its status.
- A call that starts the task answers 200 at once, with the header `Task-Id`, and then frames.
- A frame is 5 bytes and a payload: one byte for the kind, and four bytes for the length of the payload, the high byte first. A payload holds at most 1 MiB.

| Kind | The payload |
|---|---|
| 0, alive | None. It says that the call lives. |
| 1, output | Bytes of the task's standard output. |
| 2, log | Bytes of the task's standard error. |
| 3, status | The task as `Wait` gives it, as JSON: its id, its state and its status. |
| 4, error | An error of a service in the contract's form, as JSON. |

- A frame of output or of log with no payload ends that stream.
- The last frame of a whole answer is the status or an error. An answer that ends without one is cut.
- A task that fails is a status, and never a cut or an error. A cut says only that the call broke.
- The output and the log are also kept, each as for any task: the first part of the output in the Runner's file, and the log in the journal.

**The life of the call.**

- The task ends with its call: when the caller goes, the Linker stops the task.
- When the task ends before its input, the answer ends with the status, and HTTP/2 stops the caller's send.
- The Runner writes an alive frame when it wrote no frame for one minute.
  So the stillness does not end a quiet task whose caller holds the call. A caller that goes closes its connection, and that ends the call.
- All channels of the answer have one order. A caller that does not read the log holds the output back.

**The parts.**

- The Runner gives the unit a pipe for its input, its output and its log, and writes the frames.
- The Linker's handler sends the body on while it copies the answer. It checks the realm's rules once, at the start, as for `Spawn`.
- The `sealab` command speaks HTTP/2 for this call. It copies its standard input to the body, the output to its standard output and the log to its standard error, and it exits with the task's status.
  It ends its call by the close of the answer, and not by a cancel alone.

## One kind of task

This section says the model of a task. It is built.

A task is one kind, and it differs in one thing: whether it ends with its call.

- **A task ends with its call, unless its caller asks otherwise.** It is the shell's model: a command runs attached, and a caller detaches it by request.
  `sealab task run` attaches, by `sealab.task/Run`. `sealab task run --detach` starts a task that outlives its call, by `sealab.task/Spawn`.
- **A detached task is the case with a reason.** Its caller cannot hold a call for the task's time, as an agent that runs an agent for an hour cannot, or the task must outlive a restart of the Linker.
  Such a caller detaches, and then waits by the task's id with `sealab task wait`.
- **A caller that holds the call gets the output and the log as the task writes them,** and the status at the end.
- **What a task writes is also kept,** whether a caller holds the call or not, so that a reader can come later by the task's id.
  The Runner keeps the first part of the standard output in its file, to one bound for every task, and the log goes to the journal ("The log of a task").
  An attached caller gets every byte, whatever the bound.
- **A detached task has no input.**
- **The command has no `--wait` and no `--foreground`.** A task that is attached is what `--wait` stood for, with no bound, with input, and live.

**What the build showed on the host.**

- 200 MiB through an attached `cat` takes as long with the kept file as without it: 0.4 to 0.5 seconds either way.
- A restart of the Linker ends an attached call with `unavailable`, after the Linker's 10 seconds of grace.
  The Runner then stops the task, because the call that started it ended before the task did.
  One case is left: when the Linker and the Runner stop together, the task can outlive both.
- An attached task that exits 0 prints its id nowhere. A caller that wants it gives the task a label.

## The log of a task

This section says where a task's standard error goes. It is built.

**What is so after it.**

- **Standard output is the task's result,** and nothing of it changes: sealab keeps its first bytes in a file, within the bound, and the file stays until the task or its realm is removed (`docs/realm-contract.md`, "What a caller reads after a task's end").
- **Standard error is the task's log, and it goes to the journal of systemd.** This holds for every task, attached or detached.
- **An operator reads a task's log with the host's own tool:** `journalctl --user -t ID`, with the task's id.
- **A caller reads it with `sealab.task/Output`,** with `stream` set to `stderr`: the last lines that fit in the Runner's bound, and with `follow` each line after them until the task ends.
- **A caller that holds the call of an attached task gets the log in frames,** as today, as the task writes it.

**What the log loses, against a file.**

- **It is lines, and not bytes as written.** A blank line and a `\r` at a line's end do not come back.
- **It can lose lines under load.** The journal has one rate limit for all tasks of the host's user, about 35,000 lines in 30 s on one host. A task that floods takes the share of the others, and nothing says so to a caller.
- **It outlives the task and its realm.** The host rotates the journal, and only root removes entries. After a task's removal `Output` answers `not_found`, and the operator can still read the entries.
- **It has no bound for one task.**

**What goes.**

- The file that the Runner keeps of standard error, with its rule of the last bytes.
- The counts `stderr_kept` and `stderr_dropped`.
- The member `from` and the header `Output-Dropped` for `stderr`. They stay for `stdout`.

**How.**

- The task's standard error is a pipe. A second unit of systemd, the task's logger, runs `cat` from the pipe into the journal, with the task's id as its identifier and the priority `info`. It takes no priority from a line.
- The logger starts before the task and ends when the pipe ends. It runs apart from the realm's slice, so that a stop of the realm does not end it before the task's last lines.
- For an attached task the Runner stands between: it reads the task's pipe, writes the frame, and writes the same bytes to the logger's pipe.
- The Runner reads the journal by `journalctl` as a unit on the host, with a pipe of the Runner's as its output. It matches the logger's unit exactly, by the field that journald sets. It stops the unit when the task has ended.


**What the build showed on the host.**

- A restart of the Runner while a detached task runs loses no line of the log and no byte of the result.
- A logger that is killed ends its task: the task's next write to its log gets SIGPIPE.
- A cut follow of the log, asked again, gives the end of the log again. A cursor of the journal as the place to resume is the repair, and it is not built.
- A task whose start is refused after its logger has started was not tried.

## Open

- **A caller that detaches in the middle of a call,** as `disown` does.
- **Whether a caller chooses its channels.** The call takes all of them. A member of the object that starts the task can name them later.
- **A second channel in** would need frames in the body.

## Not verified

- The tries used Go 1.27 and curl 8.18 on one host.
- Docker's late error in an archive is read from its source, and was not tried.
- The faults of Go's HTTP/2 and their repairs are from summaries of Go's vulnerability database, and the reports were not read. The four of 2026 are GO-2026-6603, 6611, 6612 and 6617.
- The early end over both hops was tried with the Linker's own server and scratch handlers, and not with a unit or a real task.
- A follow of the log beside a call in the foreground is read from the contract, and was not run.
- Node's `http` and Python's `http.client` were tried once each.

## Sources

Source files at each project's main branch.

- Docker: the Engine API's `swagger.yaml` and `api/pkg/stdcopy/stdcopy.go` in `moby/moby`.
- Kubernetes: `remotecommand/constants.go` in `apimachinery`; `websocket.go` and `v4.go` in `client-go/tools/remotecommand`; KEP-4006; issues 60140, 89899 and 124571; `kubectl/pkg/cmd/cp/cp.go`.
- SSH: RFC 4254, sections 5.2, 5.3, 6.6 and 6.10. Section 5.2: extended data "consumes the same window as ordinary data".
- gRPC: `doc/PROTOCOL-HTTP2.md` in `grpc/grpc`. HTTP/2: RFC 9113, sections 5.2 and 8.1.
- Nomad: the API documentation of allocations, and `api/allocations_exec.go`.
- Incus: `doc/rest-api.yaml`, `cmd/incusd/instance_exec.go` and `shared/ws/rwc.go`.
- systemd: the manual of `systemd-run`, and `src/run/run.c`.
- HTTP: RFC 9110, sections 6.5, 7.5 and 10.1.1; RFC 9112, sections 7.1.2 and 9.5.
- Go: the release notes of 1.21 (`EnableFullDuplex`) and of 1.24 (`Protocols`, HTTP/2 without TLS); the vulnerability database, GO-2023-2102 and CVE-2023-45288.
