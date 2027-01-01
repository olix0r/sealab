# The protocol sealab.olix0r.net/connect/v1

This page is for client and server authors.
A client asks the Linker for a name, the Linker gates the ask, and the Linker hands the client's connection to the server.
After that, the bytes of each call do not pass through any Linker.

[The contract](../realm-contract.md) defines what an ask, a call, and a server mean.
This page specifies the bytes on the wire.

## The parts

| Part | What it does |
|---|---|
| client | Connects to `/run/sealab/sealab.sock` and sends one ask per connection. |
| Linker | Identifies the caller by the socket, resolves the name using the realm's binds, and serves `realm`, `service`, `task`, `version`, and `volume` from the realm `sys`. |
| server | Binds a `SOCK_SEQPACKET` socket and accepts one delivery for each client connection. |

A daemon or task server binds `/run/sealab/serve/NAME.sock` with mode 0666.
The telemetry unit serves its two names on its own single socket, uses the same delivery messages, and reads the name from each `CONNECT`.
A server does not keep an open connection to the Linker, so restarting the Linker does not close any connection that has already switched to a server.
A connection to a name that the Linker serves itself closes when the Linker stops.
A program that is not a sealab server, such as a model engine, runs behind a sealab server.

The Linker speaks only this protocol and does not relay requests.
Both hosts joined by a bridge therefore run a version that speaks this protocol.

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
| `Host` | Required, as in every HTTP/1.1 request, such as `sealab`. | |
| `PATH` | The name as the realm holds it, followed by any rest: parts after `/`, none empty, `.`, or `..`. Cannot contain a query or `%`. | 1024 bytes |
| `Upgrade` | `sealab-connect/1` | |
| `Connection` | `Upgrade` | |
| `Traceparent` | Optional. One W3C Trace Context version 00 value. Without a valid value, the connection joins the caller task's trace below the span of the task's life, or starts a new trace when the caller has none. | 55 bytes |
| `Sealab-Caller-Label` | Optional. Printable ASCII. A bridge sets it. It grants nothing. | 1024 bytes |
| the whole head | The Linker ignores all other headers. No header identifies the caller. | 8 KiB |

The socket accepts only HTTP/1.1.
The Linker refuses any request that is not an ask, as well as `GET /`: `/sys/service` reports what a realm has.

A successful ask returns the following response, with one of the `Sealab-Wire` values below:

```
HTTP/1.1 101 Switching Protocols
Connection: Upgrade
Upgrade: sealab-connect/1
Sealab-Wire: h2c
```

| `Sealab-Wire` | The connection carries |
|---|---|
| `h2c` | HTTP. The server accepts both HTTP/2 with prior knowledge and HTTP/1.1. |
| `http/1.1` | HTTP/1.1 only. |
| `frames` | [Frames](#a-tasks-connection). Only `/sys/task/Run` returns this value, including through [a bridge](#a-bridge). |

Every HTTP server accepts HTTP/1.1.
On `h2c`, the client chooses HTTP/1.1 or HTTP/2.
On `http/1.1`, it speaks HTTP/1.1.
sealab's Go client speaks HTTP/1.1, unless its caller asks for HTTP/2.
`sealab proxy` asks for HTTP/2 for its calls of `tinker`.
The server provides this value rather than the service description, which avoids a second call and ensures the value matches the instance handling the connection.

A client keeps any bytes it reads after the `101` response head, because the server sent them.
A client can send bytes before reading the `101`.
The server receives those bytes, including any bytes the Linker already read, except that the Linker serving `/sys/task/Run` consumes the [start object](#a-tasks-connection).

## Refusals

A refusal is an HTTP response sent before the switch, with `Content-Type: application/json`, `Content-Length`, and `Connection: close`.
The body is `{"code":CODE,"message":TEXT}`, with a `message` of at most 4 KiB.
The Linker then closes the connection.

Go's HTTP server refuses some requests in `text/plain` before the Linker reads them.
A malformed request or a request missing `Host` receives 400, and a head larger than 64 KiB receives 431 ([the contract](../realm-contract.md#what-the-linker-does), "What the Linker does").

| Status | `code` | When |
|---|---|---|
| 400 | `invalid_argument` | The request is not an ask, or a part of it breaks its rule or bound. |
| 403 | `permission_denied` | A task asks for `/sys/task/Run` in a locked realm, or gives the run a secret. |
| 404 | `not_found` | The realm does not have that name, the path is a set, or the server does not serve that name. |
| 409 | `already_exists` | The server reports a conflict, such as `/sys/task/Run` when a label is already taken. |
| 500 | `internal` | The Linker failed, or the server responded with a message that violates this specification. |
| 503 | `unavailable` | The name currently leads to nothing, the server does not respond, or a bound is full. |

When a server refuses a connection, the client receives the server's `code` and `message`.
By default, the Linker allows at most 256 open connections per socket, counting connections that have not switched and connections to names that the Linker serves itself until they close.

## The server's side

The Linker connects to the server's socket once for each client connection.
This connection is the delivery.
Each packet on the delivery carries one message, and the first byte of each message is its type.
A string is encoded as a 2-byte big-endian length followed by that many bytes.

| Type | Message | From | What follows the type |
|---|---|---|---|
| 1 | `CONNECT` | Linker | The record below, accompanied by one file descriptor. |
| 2 | `ACCEPT` | server | One byte: 1 for `h2c`, 2 for `http/1.1`, or 3 for `frames`. Then a `task` string: empty, or the id of the task this connection runs (1 to 32 characters matching `[a-z0-9]`). |
| 3 | `REFUSE` | server | A `code` string from the refusal table above (at most 32 bytes), and a `message` string (at most 4096 bytes). |
| 4 | `SWITCHED` | Linker | Nothing. Indicates that the `101` response is on the wire. |

`CONNECT` uses the following layout, with no padding and no trailing bytes after the last field.
Because the layout is fixed, a server does not need a parser and checks each bound before using a field.
Adding a new field requires a new protocol version.

| Offset | Field | Form | Bound |
|---|---|---|---|
| 0 | type | the byte 1 | 1 byte |
| 1 | `id` | A connection id assigned by the Linker. | 16 bytes, fixed |
| 17 | `trace` | An ASCII `traceparent` value carrying the connection's trace and the Linker's span for it. | 55 bytes, fixed |
| 72 | `speaker` | One byte: 1 when the Linker sends its own export and `caller` is the path that the export describes, or 0 otherwise. Only the Linker sets this field. | 1 byte, 0 or 1 |
| 73 | `caller` | string: the caller's realm path, either `/` or one or more `/ID` entries where each `ID` is 1 to 32 characters of `[a-z0-9]`. It starts below the lowest realm containing both the caller and the server. | 1 to 1024 bytes |
| then | `name` | string: the name as the server serves it. | 1 to 107 bytes |
| then | `rest` | string: empty, or the parts of the bind's right side below the server followed by the parts of `PATH` after the name that the realm holds, including the leading `/`. | 0 to 1024 bytes. An ask whose `rest` exceeds this bound receives `invalid_argument`. |
| then | `label` | string: `Sealab-Caller-Label`, or empty. | 0 to 1024 bytes |
| then | `early` | string: the bytes that the Linker read after the head. | 0 to 8192 bytes |

A `CONNECT` message is at most 11454 bytes.
After sending `CONNECT`, the Linker does not read from the client's connection except after a refusal.
After a refusal, the Linker reads and discards any bytes the client sends for at most 2 seconds.
The message carries the client's connection as a single connected Unix stream socket file descriptor via `SCM_RIGHTS`.
The file descriptor can be in non-blocking mode.
A server closes a delivery if `CONNECT` is truncated, violates a bound, or does not carry exactly one file descriptor.
If a server receives an unknown message type, it closes that delivery and logs the event.

A server handles multiple deliveries concurrently and performs the following steps for each delivery:

1. The server reads `CONNECT`.
2. The server sends `ACCEPT` or `REFUSE`.
   It refuses a `rest` it does not serve with `not_found`, and refuses a connection above its own bound with `unavailable`.
   After `REFUSE`, the server keeps the client's descriptor until the delivery ends, or for 2 seconds, and then closes it.
   The Linker writes the refusal on its own descriptor of the connection, and under gVisor, as in [a realm under `sandbox`](../realm-contract.md#a-realm-under-sandbox), a close by the server shuts the connection down for the Linker too.
   A refused connection that the server still keeps holds no place of the server's bound.
3. After sending `ACCEPT`, the server waits for `SWITCHED`.
   It does not write to the client's connection before receiving that message, though it can read from the connection.
4. After receiving `SWITCHED`, the server closes the delivery and serves the connection.
   The bytes of `early` come first in the client's stream.

If a delivery ends without `SWITCHED`, it is void, and the server closes the client's connection.
Each side closes a delivery as soon as it has sent its last message.
On Linux, a non-blocking read of a `SOCK_SEQPACKET` socket can then return end of file before it returns that message, so read once more after an end of file.

`REVOKE` comes later and is not yet implemented.
It carries the `caller` and `name` strings with the bounds above on its own delivery, telling the server to close every connection whose `CONNECT` had both values.
It does not have a type number yet.
Until then, removing a bind causes the Linker to refuse new asks, while connections that have already switched remain open until either side closes them.

## The answer from the far end

The client receives the `101` response after the server accepts the delivery.
The Linker connects to the server, sends `CONNECT`, and waits at most 30 seconds from when it starts connecting for `ACCEPT` or `REFUSE`.
This bound does not apply when the Linker serves `/sys/task/Run`, because starting a task takes as long as needed.
The Linker then writes the `101` response (including the `Task-Id` header when `task` is not empty), sends `SWITCHED`, and closes its copy of the client's connection.
If a delivery closes without an answer or exceeds the 30-second bound, the Linker returns `unavailable`.
A client cancels an ask by closing its connection.

## Calls on an HTTP connection

Because the ask already named the service, each request path names only the endpoint, such as `POST /Messages`.
`GET /` returns the server's description for `name` and `rest`.
The sealab server libraries describe the whole service regardless of `rest`.
Those libraries also treat `POST /` as a call to the endpoint when `rest` names an endpoint.
For example, after an ask for `/svc/messages/Messages`, `GET /` describes `messages` and `POST /` calls `Messages`.
A call uses `POST /ENDPOINT` with its body and can include a rest below the endpoint.
An error response uses the same body format as a refusal.
A client reuses a connection for later calls to the service.
A connection of HTTP/1.1 carries one call at a time, so each call in flight has a connection of its own.
A server can close an idle connection, and the client then sends a new ask on a new connection.
A server using package `service` closes a connection after 2 minutes with no running call, and a server using `sealab.serve` closes a connection after 30 seconds with no running call.
The Linker closes a connection to a name that it serves itself after 15 minutes of inactivity.
The server reads the caller only from `CONNECT`, never from a header.

## Names below /sys

The Linker serves `/sys/task`, `/sys/realm`, `/sys/volume`, `/sys/version`, and `/sys/service` through the same ask protocol.
A realm can reach only the names it has.
Each responds with `h2c`.

`/sys/service` has two endpoints.
They replace `GET /` on the socket.

| Endpoint | Input | Answer |
|---|---|---|
| `List` | `{}` | `realm` (`name`, `task`, `memory_max`, `processes_max`, `cpu_max`, `live_max`, `owned`, and `sandbox`), along with `services`, `images`, `networks`, `devices`, `tethers`, `volumes`, and `cut`. |
| `Describe` | `{"service":PATH}`, a path of at most 1024 bytes. From the host only, you can also pass `"realm":ID`, in which case PATH is a path in that realm. | The service description: `service`, `description`, `endpoints`, plus `protocol` and `server` when present. For a set, `{"entries":[...]}`. |

These members have the meanings and bounds defined in [the contract](../realm-contract.md#requests), "Requests".
`services` contains at most 256 entries, and `cut` indicates whether more entries exist.
To fetch a description from a server, the Linker opens a delivery with the asking caller and sends `GET /` over it.

## A task's connection

`sealab task run` asks for `/sys/task/Run`.
Immediately after the head, without waiting for a response, the client sends the start object as one newline-terminated line of JSON, at most 1 MiB.
The `/sys/task` description defines the start object's members.
The Linker serving `/sys/task/Run` reads the start object and its trailing newline, so `early` contains only the bytes read after that newline.
The `101` response includes `Sealab-Wire: frames` and the `Task-Id` header.
This ask is the only way to run a task with its streams; you cannot call `Run` on a connection to `/sys/task`.
If starting the task fails before the switch, the Linker returns a refusal.

Each `sealab.olix0r.net/frames/v1` frame consists of a 1-byte kind, a 4-byte big-endian length, and a payload of at most 1 MiB.

| Kind | Name | From | Payload |
|---|---|---|---|
| 0 | alive | | Not sent on a task's connection. Readers skip it. |
| 1 | output | tether | Standard output bytes, at most 64 KiB. Empty when the stream ends. |
| 2 | log | tether | Standard error bytes, at most 64 KiB. Empty when the stream ends. |
| 3 | status | tether | `{"state":STATE,"exit_code":N}`: `exited`, `failed`, or `stopped`. Omits `exit_code` when the command never ran. Always the last frame. |
| 4 | error | tether | `{"code","message"}`. Always the last frame. |
| 5 | input | client | Standard input bytes, at most 1 MiB. Empty at the end of input. |

A client with no input sends an empty frame of kind 5.
If the connection ends with no status or error frame, the stream was cut off, and the client checks the outcome with `/sys/task/Show` using the `Task-Id`.
If a client closes the connection or its write side, the tether treats the client as gone and sends the task SIGTERM, followed by SIGKILL 10 seconds later.
A reader closes the connection if it receives an unknown frame kind.

The tether acts as the server for this connection and handles the delivery like any other server.
Before starting the tether, the Runner binds `task.sock` (a `SOCK_SEQPACKET` socket in the task's directory) and passes the listening socket to the tether on startup; the tether does not bind a socket itself.
The Linker connects to that socket and sends `CONNECT` with `name` set to `task` and `rest` set to `/Run`, and the tether responds with the task's id in `ACCEPT`.
The Linker therefore delivers connections in one direction to every server, including a task's tether.
The tether accepts the delivery before starting the runtime, so it writes every frame, even when starting the task fails after the switch.

## A bridge

Over their own link, the bridge on the lending host N receives the rest of the name, the caller on A, the trace, and the bytes from the bridge on the borrowing host A.
The link between the two bridges is not part of this protocol.

The bridge on A acts as a server:

1. It receives `CONNECT` with its `name` and `rest`.
2. It forwards `rest`, `caller`, `trace`, `early`, and each subsequent byte from the client to the bridge on N as they arrive.
3. It sends `ACCEPT` with the remote `Sealab-Wire` and `Task-Id`, or `REFUSE` with the remote `code` and `message`.
4. After `SWITCHED`, it copies bytes in both directions.

The bridge on N acts as a client of its own Linker:

```
GET REST HTTP/1.1
Host: sealab
Connection: Upgrade
Upgrade: sealab-connect/1
Traceparent: TRACE-FROM-A
Sealab-Caller-Label: CALLER-ON-A
```

Host N's Linker gates the ask using only the binds of the bridge's realm on N, and nothing from A.
Its `CONNECT` sets `caller` to the bridge and puts the caller on A only in `label`.
Servers never decide access based on `label`.

When `rest` is empty or names a set on N, the bridge on N accepts with `http/1.1` and responds to `GET /` with that set, which it reads from its `/sys/service`.
The bridge on A copies the response.
When `rest` is empty, the bridge on N builds the set from `List`: one entry for each first part of the paths in `services`, marked with `set` when the path continues below that part.
For a non-empty `rest` that host N's Linker refuses with `not_found`, the bridge on N calls `Describe` with that `rest`: a response containing `entries` is the set, and with any other response the refusal stands.
A realm on N without `/sys/service` therefore does not return a set, and the client receives `not_found`.

## Records

The Linker records each connection it gates in a span named `sealab.connection` of kind `SERVER` at the caller's path.
This span runs from the ask to the response, not to the end of the connection.

| Attribute of the Linker's span | Value |
|---|---|
| `url.path` | The path of the ask as the client wrote it, of at most 1024 bytes. A query is cut after its `?`, and the scheme, the login and the host of an absolute URL are left out. |
| `error.message` | The `message` of a refusal, as the caller gets it, of at most 512 bytes. For a start object of `/sys/task/Run` that is refused with `invalid_argument`, it is `the start object is refused`, with no text of the object; another refusal of a start can quote the object's image, realm, label, network or device word. When the server refuses, it is the server's own text, and the Linker does not check it for names above the caller's realm. |
| `sealab.service` | The path by which the caller's realm holds the service, without the leading `/` or the rest, such as `svc/messages`. |
| `sealab.host_service` | The path by which the root holds the ask's target, such as `sys/task` or `bot`, when the root holds it. |
| `sealab.server.path` | The path of the serving task, or the realm path for a server that is not a task. |
| `sealab.connection.id` | `id`, in 32 hexadecimal digits. |
| `sealab.caller_label` | The label, when the ask has one. |
| `http.response.status_code` | 101, or the HTTP status code of the refusal. |
| `sealab.trace_by` | Who chose the trace: `linker`, `client`, or `maker`. |

`url.path` is the client's text, and `error.message` is the Linker's text or the server's.
The Linker writes "?" for each character that commands a terminal, and then cuts the text at a whole character.
`Trace` of the telemetry service gives a reader these facts (`docs/reference/telemetry.md`, "The read service").

A server records each call in its own span, which is the only record of a call's facts, such as its tokens.
If a server's realm does not have `/telemetry/write`, the server does not send spans, and the views do not count tokens from its calls.
After an ask for `/telemetry/write` is answered `not_found`, a server of package `service` drops its spans with no ask for 10 minutes, and then asks again, so the views do not count the calls that it serves between a later bind and that next ask.
The Linker does not read responses, and trailers do not carry facts.
The server sends its span in OTLP to `/telemetry/write` in its own realm, at `Traces`.
A call does not wait for the export.
The server sends the spans that wait in one export, with at most 64 spans in each, and it does not wait to fill an export.
At most 256 spans wait.
The server drops a span that finds 256 spans waiting.
It writes one line with the count of the dropped spans, at most one each minute and one at its stop, but none in the 10 minutes after an ask for `/telemetry/write` is answered `not_found`.
The telemetry service reads the speaker only from `CONNECT`, never from the `Sealab-Speaker` header.

| Member of the server's span | Value |
|---|---|
| name, kind | The endpoint name, `SERVER`. |
| resource `service.name`, scope | `name`, `sealab.service`. |
| trace and parent | From the request's `traceparent`, or from `trace` in `CONNECT` if absent. |
| link | The trace and span from `trace`, with the attribute `sealab.connection` set to true. |
| attributes | The facts, `http.response.status_code` when a response began, `http.request.body.size`, and `http.response.body.size`. |
| status | 2 for a status of 500 or higher, or for a truncated response. |

The telemetry service counts a call for the caller of the linked connection even after the Linker's span has ended, as long as it keeps the connection record.
It keeps records for 65,536 connections and evicts the one with no call for the longest time first ([telemetry.md](telemetry.md), "The store").
Neither the Linker nor a server's tether records the lifetime or bytes of a connection that the Linker handed to the server.
Across a bridge, the server on N records the call and its tokens.
Host A records the connection to the bridge: its Linker records the caller and the start of the connection.

## An example

A task in the realm `desk` calls `/svc/messages`, which resolves to a server serving `messages`.
The client sends:

```
GET /svc/messages HTTP/1.1
Host: sealab
Connection: Upgrade
Upgrade: sealab-connect/1
Traceparent: 00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01
```

The Linker connects to `messages.sock` and sends `CONNECT` with the client's connection as a file descriptor.
In the following message, unquoted bytes are in hexadecimal and quoted text represents ASCII bytes:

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

The server replies with `ACCEPT` for `h2c` and no task (bytes `02 01 00 00`).
The Linker writes the following response to the client, sends `SWITCHED` (byte `04`), and closes its copy of the client's connection:

```
HTTP/1.1 101 Switching Protocols
Connection: Upgrade
Upgrade: sealab-connect/1
Sealab-Wire: h2c
```

The client then sends `POST /Messages` in HTTP/1.1, or the HTTP/2 preface and then the call, and the server responds on the same connection.

## Open

- How a borrowed call's record gets from the lending host back to the borrowing host.
- Which part limits the number of connections from one calling realm to one server, now that the Linker does not see when a connection ends.
