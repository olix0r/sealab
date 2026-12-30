# The protocol sealab.olix0r.net/connect/v1

This page is for the author of a client or a server.
A client asks the Linker for a name, the Linker gates the ask, and the Linker hands the client's connection to the server.
The bytes of each call then pass no Linker.

[The contract](../realm-contract.md) states what an ask, a call and a server mean, and this page states the bytes.

## The parts

| Part | What it does |
|---|---|
| client | Connects to `/run/sealab/sealab.sock` and sends one ask on each connection. |
| Linker | Knows the caller by the socket, resolves the name by the realm's binds, and serves `realm`, `service`, `task`, `version` and `volume` of the realm `sys`. |
| server | Binds a `SOCK_SEQPACKET` socket, and takes one delivery for each client connection. |

A server of a daemon or a task binds `/run/sealab/serve/NAME.sock` with mode 0666.
The telemetry unit serves its two names on one socket of its own, takes the same messages, and reads the name from each `CONNECT`.
A server holds no connection to the Linker, so a restart of the Linker ends no connection that has switched to a server.
A connection to a name that the Linker serves itself ends with the Linker.
A program that is no server of sealab, such as a model's engine, runs behind one that is.

The Linker speaks this protocol alone, and relays no request.
So two hosts that a bridge joins both run a version that speaks it.

## The ask

```
GET PATH HTTP/1.1
Host: sealab
Connection: Upgrade
Upgrade: sealab-connect/1
```

| Part | Rule | Bound |
|---|---|---|
| method | `GET`, with no body | |
| `Host` | Required, as in each request of HTTP/1.1, such as `sealab`. | |
| `PATH` | The name as the realm holds it, then the rest of the name: parts after `/`, none empty, `.` or `..`. It has no query and no `%`. | 1024 bytes |
| `Upgrade` | `sealab-connect/1` | |
| `Connection` | `Upgrade` | |
| `Traceparent` | Optional. One W3C Trace Context value of version 00. Without a valid one, the connection is in the trace of the caller's task, below the span of the task's life, and in a new trace when the caller has none. | 55 bytes |
| `Sealab-Caller-Label` | Optional. Printable ASCII. A bridge sets it. It grants nothing. | 1024 bytes |
| the whole head | The Linker ignores each other header. No header states the caller. | 8 KiB |

The socket takes HTTP/1.1 alone.
A request that is no ask gets a refusal, and so does `GET /`: `/sys/service` says what a realm holds.

The answer to an ask that succeeds is this, with one of the values of `Sealab-Wire`:

```
HTTP/1.1 101 Switching Protocols
Connection: Upgrade
Upgrade: sealab-connect/1
Sealab-Wire: h2c
```

| `Sealab-Wire` | The connection carries |
|---|---|
| `h2c` | HTTP. The server takes HTTP/2 by prior knowledge, and HTTP/1.1. |
| `http/1.1` | HTTP/1.1 alone. |
| `frames` | [Frames](#a-tasks-connection). Only `/sys/task/Run` gives it, also through [a bridge](#a-bridge). |

Every server of HTTP takes HTTP/1.1.
A client speaks HTTP/2 only when the header says `h2c`.
The server states the value, not the description, because the value then costs no second call and is true of the instance that holds the connection.

A client keeps each byte that it reads after the head of the `101`: the server sent it.
A client can send bytes before it reads the `101`.
The server gets them, also those that the Linker read, but the Linker that serves `/sys/task/Run` keeps the [start object](#a-tasks-connection).

## Refusals

A refusal is an HTTP answer before the switch, with `Content-Type: application/json`, `Content-Length` and `Connection: close`.
The body is `{"code":CODE,"message":TEXT}`, with a `message` of at most 4 KiB.
The Linker closes the connection after it.

Go's server refuses some requests before the Linker reads them, in `text/plain`.
A request with no `Host`, and a malformed one, get 400, and a head above 64 KiB gets 431 ([the contract](../realm-contract.md#what-the-linker-does), "What the Linker does").

| Status | `code` | When |
|---|---|---|
| 400 | `invalid_argument` | The request is no ask, or a part of it breaks its rule or its bound. |
| 404 | `not_found` | The realm holds no such name, the path is a set, or the server has no such name. |
| 409 | `already_exists` | The server says so, such as `/sys/task/Run` for a label that is taken. |
| 500 | `internal` | The Linker failed, or the server answered with a message that breaks this page. |
| 503 | `unavailable` | The name leads to nothing now, the server does not answer, or a bound is full. |

A server's refusal reaches the client with the server's `code` and `message`.
The Linker holds at most 256 connections of one socket by default: those that have not switched, and those to a name that it serves itself until they end.

## The server's side

The Linker connects to the server's socket once for each client connection.
This connection is the delivery.
Each packet of it is one message, and the first byte of a message is its type.
A string is two bytes of length, the high byte first, and then that many bytes.

| Type | Message | From | What follows the type |
|---|---|---|---|
| 1 | `CONNECT` | Linker | The record below, with one descriptor. |
| 2 | `ACCEPT` | server | One byte: 1 for `h2c`, 2 for `http/1.1`, 3 for `frames`. Then a string `task`: empty, or the id of the task that the connection runs, 1 to 32 of `[a-z0-9]`. |
| 3 | `REFUSE` | server | A string `code` of the table above, at most 32 bytes, and a string `message`, at most 4096 bytes. |
| 4 | `SWITCHED` | Linker | Nothing. The `101` is on the wire. |

`CONNECT` has this layout, with no padding and no byte after the last field.
The form is fixed, so that a server needs no parser and checks each bound before it uses a field.
A new field needs a new version of the protocol.

| Offset | Field | Form | Bound |
|---|---|---|---|
| 0 | type | the byte 1 | 1 byte |
| 1 | `id` | An id of the connection that the Linker gives. | 16 bytes, fixed |
| 17 | `trace` | A `traceparent` value in ASCII: the trace of the connection, and the Linker's span of it. | 55 bytes, fixed |
| 72 | `speaker` | One byte, 1 when the Linker sends its own export and `caller` is the path that the export is about, and else 0. The Linker alone sets it. | 1 byte, 0 or 1 |
| 73 | `caller` | string: the realm path of the caller, `/` or one or more `/ID`, an `ID` of 1 to 32 of `[a-z0-9]`. It starts below the lowest realm that holds both caller and server. | 1 to 1024 bytes |
| then | `name` | string: the name as the server serves it. | 1 to 107 bytes |
| then | `rest` | string: empty, or the parts of the bind's right side below the server and then the parts of `PATH` after the name that the realm holds, with their first `/`. | 0 to 1024 bytes. An ask whose `rest` is above its bound gets `invalid_argument`. |
| then | `label` | string: `Sealab-Caller-Label`, or empty. | 0 to 1024 bytes |
| then | `early` | string: the bytes that the Linker read after the head. | 0 to 8192 bytes |

A `CONNECT` has at most 11454 bytes.
After it sends `CONNECT`, the Linker reads nothing from the client's connection, except after a refusal.
After a refusal, it reads and drops what the client sends, for at most 2 seconds.
Its descriptor comes as `SCM_RIGHTS`: one connected unix stream socket, which is the client's connection.
The descriptor can be in non-blocking mode.
A server closes a delivery whose `CONNECT` is cut, breaks a bound, or does not carry exactly one descriptor.
A server that gets a type that it does not know closes that delivery and logs it.

A server does this for each delivery, and takes many deliveries at once:

1. It reads `CONNECT`.
2. It sends `ACCEPT` or `REFUSE`. It refuses with `not_found` a `rest` that it does not serve, and with `unavailable` a connection above its own bound.
3. After `ACCEPT`, it waits for `SWITCHED`. It writes nothing to the client's connection before that. It can read from it.
4. After `SWITCHED`, it closes the delivery and serves the connection. The bytes of `early` come first in the client's stream.

A delivery that ends with no `SWITCHED` is void: the server closes the client's connection.

`REVOKE` comes later, and is not built.
It has the strings `caller` and `name`, with the bounds above, comes on a delivery of its own, and tells the server to close each connection whose `CONNECT` had both.
It has no type number yet.
Until then, a removed bind refuses new asks, and a connection that switched lives until an end closes it.

## The answer from the far end

The client gets the `101` after the server takes the delivery.
The Linker connects to the server, sends `CONNECT`, and waits for `ACCEPT` or `REFUSE` for at most 30 seconds from the start of the connect.
The bound does not hold for a `/sys/task/Run` that the Linker serves: a start takes as long as it takes.
The Linker then writes the `101`, with the header `Task-Id` when `task` is not empty, sends `SWITCHED`, and closes its copy of the connection.
A delivery that ends with no answer, or a wait above the bound, gives `unavailable`.
A client that stops the ask closes its connection.

## Calls on an HTTP connection

The ask named the service, so the path of a request names the endpoint alone, such as `POST /Messages`.
`GET /` gives the description that the server gives for `name` and `rest`.
The server libraries of sealab give the description of the whole service, whatever `rest` is.
They also take `POST /` on a `rest` that names an endpoint as a call of that endpoint.
For example, after an ask of `/svc/messages/Messages`, `GET /` describes `messages`, and `POST /` calls `Messages`.
A call is `POST /ENDPOINT` with its body, and can have a rest below the endpoint.
An error has the body of a refusal.
A client reuses the connection for each call to the service.
A server can close an idle connection, and the client then asks again on a new one.
A server of package `service` closes a connection on which no call runs for 2 minutes, and one of `sealab.serve` after 30 seconds.
The Linker closes a connection to a name that it serves itself when nothing moves on it for 15 minutes.
The server takes the caller from `CONNECT` alone, never from a header.

## Names below /sys

The Linker serves `/sys/task`, `/sys/realm`, `/sys/volume`, `/sys/version` and `/sys/service` through the same ask.
A realm reaches only those that it holds.
Each answers `h2c`.

`/sys/service` has two endpoints.
They replace `GET /` on the socket.

| Endpoint | Input | Answer |
|---|---|---|
| `List` | `{}` | `realm`: `name`, `task`, `memory_max`, `processes_max`, `cpu_max`, `live_max`, `owned`. Then `services`, `images`, `networks`, `devices`, `tethers` and `volumes`, and `cut`. |
| `Describe` | `{"service":PATH}`, a path of at most 1024 bytes. From the host alone, also `"realm":ID`: PATH is then a path of that realm. | The description of the service: `service`, `description`, `endpoints`, and `protocol` and `server` when it has them. For a set, `{"entries":[...]}`. |

The members have the meaning and the bounds of [the contract](../realm-contract.md#requests), "Requests".
`services` has at most 256 entries, and `cut` says that more are there.
The Linker gets a description from a server by a delivery, with the asking caller, and `GET /` on it.

## A task's connection

`sealab task run` asks for `/sys/task/Run`.
Right after the head, without a wait, the client sends the start object as one line of JSON that a newline ends, at most 1 MiB.
The description of `/sys/task` states its members.
The Linker that serves `/sys/task/Run` reads the start object and its newline, and `early` holds only the bytes that it read after that newline.
The `101` has `Sealab-Wire: frames` and the header `Task-Id`.
This ask is the only way to run a task with its streams, and `Run` is no call on a connection to `/sys/task`.
A start that fails before the switch is a refusal.

A frame of `sealab.olix0r.net/frames/v1` is one byte of kind, four bytes of length with the high byte first, and the payload, of at most 1 MiB.

| Kind | Name | From | Payload |
|---|---|---|---|
| 0 | alive | | Not sent on a task's connection. A reader skips it. |
| 1 | output | tether | Bytes of standard output, at most 64 KiB. Empty when the stream ends. |
| 2 | log | tether | Bytes of standard error, at most 64 KiB. Empty when the stream ends. |
| 3 | status | tether | `{"state":STATE,"exit_code":N}`: `exited`, `failed` or `stopped`. No `exit_code` when the command never ran. It is the last frame. |
| 4 | error | tether | `{"code","message"}`. It is the last frame. |
| 5 | input | client | Bytes of standard input, at most 1 MiB. Empty at the end of the input. |

A client that has no input sends the empty frame of kind 5.
A connection that ends with no status and no error is a cut: the client reads the end with `/sys/task/Show` by the `Task-Id`.
A client that closes the connection, or its write side, leaves: the tether sends the task SIGTERM, and SIGKILL 10 seconds later.
A reader closes the connection on a kind that it does not know.

The tether is the server of this connection, and it takes the delivery as any server does.
The Runner binds `task.sock`, a `SOCK_SEQPACKET` socket in the task's directory, before it starts the tether, and the tether gets the listening socket at its start: the tether binds nothing.
The Linker connects to that socket and sends `CONNECT`, with the `name` `task` and the `rest` `/Run`, and the tether answers with the task's id in `ACCEPT`.
So the Linker delivers to every server in one direction, also to a task's tether.
It accepts before it starts the runtime, so it writes every frame, also for a start that fails after the switch.

## A bridge

A bridge on the lending host N gets, from the bridge on the borrowing host A, over their own link: the rest of the name, the caller on A, the trace, and the bytes.
The link between the two bridges is no part of this protocol.

The bridge on A is a server:

1. It gets `CONNECT`, with its `name` and the `rest`.
2. It sends `rest`, `caller`, `trace`, `early` and each later byte of the client to the bridge on N, as they come.
3. It sends `ACCEPT` with the far `Sealab-Wire` and `Task-Id`, or `REFUSE` with the far `code` and `message`.
4. After `SWITCHED`, it copies bytes both ways.

The bridge on N is a client of its own Linker:

```
GET REST HTTP/1.1
Host: sealab
Connection: Upgrade
Upgrade: sealab-connect/1
Traceparent: TRACE-FROM-A
Sealab-Caller-Label: CALLER-ON-A
```

The Linker of N gates the ask by the binds of the bridge's realm on N, and by nothing from A.
Its `CONNECT` holds the bridge as `caller`, and the caller on A as `label` only.
No server decides a right by `label`.

For a `rest` that is empty or names a set on N, the bridge on N accepts with `http/1.1` and answers `GET /` with that set, which it reads from its `/sys/service`.
The bridge on A copies the answer.
For an empty `rest`, the bridge on N builds the set from `List`: one entry for each first part of the paths in `services`, with `set` when the path goes on below that part.
For another `rest` that its Linker refuses with `not_found`, it calls `Describe` with that `rest`: an answer with `entries` is the set, and with any other answer the refusal stands.
So a realm on N without `/sys/service` gives no set, and the client gets `not_found`.

## Records

The Linker records each connection that it gates, in a span `sealab.connection` of kind `SERVER` at the caller's path.
The span runs from the ask to the answer, not to the end of the connection.

| Attribute of the Linker's span | Value |
|---|---|
| `sealab.service` | The path by which the caller's realm holds the service, with no `/` first and without the rest, such as `svc/messages`. |
| `sealab.host_service` | The path by which the root holds what the ask reached, such as `sys/task` or `bot`, when the root holds it. |
| `sealab.server.path` | The path of the task that serves, or of the realm of a server that is no task. |
| `sealab.connection.id` | `id`, in 32 hex digits. |
| `sealab.caller_label` | The label, when the ask has one. |
| `http.response.status_code` | 101, or the status of the refusal. |
| `sealab.trace_by` | Who chose the trace: `linker`, `client` or `maker`. |

A server records each call in a span of its own, and this is the only record of a call's facts, such as its tokens.
A server whose realm does not hold `/telemetry/write` does not send a span, and the views do not count the tokens of its calls.
The Linker reads no answer, and no trailer carries facts.
The server sends its span to the `/telemetry/write` that its own realm holds, at `Traces`, in OTLP.
The telemetry service takes the speaker from `CONNECT` alone, and never from the header `Sealab-Speaker`.

| Member of the server's span | Value |
|---|---|
| name, kind | The endpoint, `SERVER`. |
| resource `service.name`, scope | `name`, `sealab.service`. |
| trace and parent | From the request's `traceparent`, else from `trace` of `CONNECT`. |
| link | The trace and span of `trace`, with the attribute `sealab.connection` true. |
| attributes | The facts, `http.response.status_code` when an answer began, `http.request.body.size` and `http.response.body.size`. |
| status | 2 for a status of 500 or more and for a cut answer. |

The telemetry service counts a call for the caller of the linked connection, also after the Linker's span has ended, while it holds the record of the connection.
It holds the records of 65,536 connections, and the one with no call for the longest goes first ([telemetry.md](telemetry.md), "The store").
The Linker and the tether of a server do not record the life or the bytes of a connection that the Linker handed to the server.
Across a bridge, the server on N records the call and its tokens.
Host A records the connection to the bridge: its Linker records the caller and the start.

## An example

A task of the realm `desk` calls `/svc/messages`, which leads to a server that serves `messages`.
The client sends:

```
GET /svc/messages HTTP/1.1
Host: sealab
Connection: Upgrade
Upgrade: sealab-connect/1
Traceparent: 00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01
```

The Linker connects to `messages.sock` and sends `CONNECT`, with the client's connection as a descriptor.
The bytes are in hex, and text in quotes is its ASCII bytes:

```
01
9f1c2e4ab7d04c0e8a53d1f06b2e7c19
"00-4bf92f3577b34da6a3ce929d0e0e4736-b7ad6b7169203331-01"
00
00 12 "/k3v9x2ma/p07dq4ze"
00 08 "messages"
00 00
00 00
00 00
```

The server sends `ACCEPT` for `h2c` with no task, the bytes `02 01 00 00`.
The Linker writes to the client, sends `SWITCHED`, the byte `04`, and closes its copy:

```
HTTP/1.1 101 Switching Protocols
Connection: Upgrade
Upgrade: sealab-connect/1
Sealab-Wire: h2c
```

The client sends the HTTP/2 preface and `POST /Messages`, and the server answers on the same connection.

## Open

- How the record of a borrowed call gets from the lending host back to the borrowing host.
- Which part bounds the connections of one calling realm into one server, now that the Linker sees no connection end.
