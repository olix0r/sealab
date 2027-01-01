# Where the time of one small call goes

`bench/` gives one small call on an open connection about 50 us from a process of the host to a plain socket, and about 105 us from a task of another realm through the Linker.
Most of the difference that this note can reproduce is the protocol.
In the figures of this note, the task row speaks HTTP/2, and the host row speaks HTTP/1.1.

The server of the calls rows takes deliveries of connect/v1, and it answers each with `h2c`.
`internal/connectclient` speaks HTTP/1.1 on such a connection, and HTTP/2 when its caller sets `Client.HTTP2`.
The task row of `bench/` does not set it.
The plain socket beside it gets HTTP/1.1 from `http.Transport`.

## The five parts

Each figure is the median of the difference between two ways in the same round, and the brackets give the least and the greatest difference.
A part whose brackets include zero is not distinct from the noise.

| Part | In one process, 10 rounds | Between two tasks, 10 rounds |
|---|---|---|
| 1. The wrapper of a delivered call, `serveDelivered()` | 2.5 us [-3.1, +5.1] | not measured |
| 2. The span of the call | none in the calls rows | none in the calls rows |
| 2. The same for a service of `service.Handler` | 36.9 us [+32.3, +42.7] | 21.6 us [+6.0, +40.3], with almost each span dropped |
| 3. The read-header and idle timeouts of `service.NewServer` | 0.2 us [-3.3, +12.5] | not measured |
| 4. `connectclient` in place of `http.Transport` | 0.0 us [-5.4, +5.8] | 5.8 us [-9.4, +21.8] |
| 5. A client in another container | does not apply | 4.9 us [-36, +37] |
| Not in the list: HTTP/2 in place of HTTP/1.1 | 20.1 us [+19.0, +20.8] | 27.7 us [+18.4, +42.3] |

The row of HTTP/2 compares two ways that both use `http.Transport`, so the protocol alone differs.
It is of a later run of those ways, 10 rounds each, at a load of about 1.
The medians of that run are 44.9 us and 25.1 us in one process, and 71.4 us and 41.1 us between two tasks.
`WriteByteTimeout`, the third timeout of `service.NewServer`, stays in each way through a delivery.

The handler of the calls rows is not of `service.Handler`, so it builds no span and sends none.

The round trips in one process, in us:

| Way | Round trip |
|---|---|
| The way of the task row, with each part | 45.0 |
| without the wrapper | 43.4 |
| without the read-header and idle timeouts | 42.6 |
| without `connectclient` | 45.5 |
| with HTTP/1.1 | 22.8 |
| A plain socket, HTTP/1.1 | 21.7 |
| A service of `service.Handler`, with a span | 86.7 |
| The same, with no span | 49.7 |

The round trips between two tasks, in us:

| Way | Round trip |
|---|---|
| The plain socket, HTTP/1.1 | 48.3 |
| The plain socket, HTTP/2 | 78.7 |
| The Linker, HTTP/2, `connectclient`: the task row | 82.2 |
| The Linker, HTTP/2, `http.Transport` | 79.4 |
| The Linker, HTTP/1.1 | 50.0 |
| The Linker, `service.Handler`, with a span | 110.7 |
| The Linker, `service.Handler`, with no span | 87.2 |

Through the Linker and on the plain socket, the same protocol gives almost the same time.
The difference is 3.6 us [-14, +15] with HTTP/2 and 2.1 us [-17, +20] with HTTP/1.1.

## What this does not show

- A realm starts no process of the host, so no measure here has a scope of the host.
  Part 5 compares two processes in one task with two processes in two tasks, on the plain socket.
- The figures of `bench/` in the first paragraph are of another run, under another load.
  The difference here is about 28 us, and the difference there is about 55 us.
  The rest is not explained.
- The row under `sandbox` is not measured.
- Why HTTP/2 costs more is not measured.
  The belief is that net/http hands each call between more goroutines for HTTP/2, and each hand-over can wake a processor.

## Processor time for each call

The server, between two tasks, with the client's processor time left out:

| Way | Server |
|---|---|
| The Linker, HTTP/1.1 | 44 us |
| The Linker, HTTP/2 | 80 us |
| `service.Handler`, HTTP/2, no span | 86 us |
| `service.Handler`, HTTP/2, with a span | 112 us |

In the last row the server builds each span and drops almost each one, with a line of its log.
The row does not count the post of each span.

The telemetry service takes about 300 us of processor time for one export of one span.
The figure is the export to the service, 364 us, less the same export to a handler that only reads it, 63 us, both in one process.
One export of 100 spans takes 12 ms, at most 120 us for each span.
So a server whose spans all arrive costs the telemetry service at most about 2.7 times what its calls cost the server.

## Spans are dropped

The figures of spans in this note measure a sender that built each span before the answer left and posted one span in each export.
A server now sends the spans that wait in one export of at most 64, and its sender builds them after the answer leaves: `docs/reference/connect.md`, "Records".

The calls rows send no span, so they drop none.
A service of `service.Handler` at the same rate loses almost each span.
In two runs of 10 seconds between two tasks, it dropped 130,234 of 130,626 spans and 110,155 of 110,286.
Each line that the server logged for them was "the span of a call was dropped".

One export to the `/s/telemetry` of the host that measured took about 60 ms, and about 140 ms in two of five runs.
The sender posts one span at a time, so it sends at most about 16 spans a second.
The same telemetry service in one process takes 0.3 ms, so the export waits on the host.
The cause is not known.
A queue of 256 spans holds less than 40 ms of calls at this rate.

A call whose span is lost is not in the facts that the telemetry service counts for its caller.

## HTTP/1.1 from `connectclient`

HTTP/1.1 removes the bulk of the difference.
In two tasks, `http.Transport` with HTTP/1.1 takes 50 us, against 82 us for `connectclient` with HTTP/2, and the server's processor time is 44 us against 80 us.
`connectclient` with HTTP/1.1 is not measured between two tasks.

The costs:

- A connection of HTTP/1.1 carries one call, so each call beside another needs one more connection.
  A call that must ask first takes about 340 us, and a call on an open connection about 60 us.
- Each connection holds a descriptor and one of the 1024 places of the served name.
  A stream holds its place for as long as it lasts.
- A client that ends one call closes its connection, and the next call asks again.
- The pool keeps at most 32 idle connections of one service.

The kind `tinker` of `sealab proxy` runs up to 400 calls at once on one name, so it asks for HTTP/2.

## Proposals

### Spans in batches

This is for a service of `service.Handler`, and it does not change the calls rows.
The sender takes each span that waits, up to a bound, and posts them as one export.
The telemetry service then takes at most 120 us for each span in place of 300 us.

At 60 ms for an export, 10,000 calls a second need batches of about 600 spans and a queue that holds as many.
An export has a bound of 1 MiB, `telemetry.MaxExport`, which is more than 1,000 such spans.
A batch of 600 is not measured.

The costs:

- A span arrives later.
- An export that fails loses its whole batch.
- The queue holds more memory.

To build the span after the answer leaves would take about 6 us from the round trip, the time of `BenchmarkCallSpanBuild`.
It saves no processor time and no span.

## The method

The host had an AMD Ryzen 7 7700, and it ran other work: its load was between 4 and 20.
Each process was on 4 processors with `taskset -c 0-3`, and each round ran each way once.
Each way makes serial calls on one connection, with a body of `{}` each way.

The benchmarks in one process are in `service/callcost_test.go`.
They stand in for the Linker and, for a span, for the telemetry service.
10 rounds of 10,000 calls:

```sh
go test -run '^$' -bench 'CallCost|CallSpan$' -benchtime 10000x ./service/
go test -run '^$' -bench CallSpanBuild ./service/
go test -run '^$' -bench CallSpanIntake -benchtime 500x ./internal/telemetry/
```

The telemetry service kept its files in memory, with `TMPDIR=/tmp`, in 8 rounds.
The ask for each call, `linker-ask-each-call`, has 6 rounds.

The figures of the way of the task row are of `connectclient` with `Client.HTTP2`.
`http1` of `BenchmarkCallCost` and `linker-http1-connectclient` of `BenchmarkCallCostTasks` are the same way without it.

The benchmark between two tasks is in `bench/callcost_test.go`.
The server is `TestCallCostServer` in a task of one realm, and the client is `BenchmarkCallCostTasks` in a task of a sibling realm.
Both realms have one volume, which holds the test binary and the plain socket.
In the realm above both:

```sh
CGO_ENABLED=0 go test -c -o DIR/bench.test ./bench      # DIR is in a volume of the realm
sealab realm new cc --volume VOLUME/DIR:cc --image dev --bind /s/telemetry=/sys/telemetry/write --cpus 4 --memory 6G
sealab realm new cc/srv --volume cc:cc --image dev --bind /s/telemetry --cpus 4 --memory 2G
sealab task run --detach --realm cc/srv --serve bench --serve rec --serve quiet \
  --env CALL_COST_DIR=/vol/cc --env CALL_COST_SERVE=1 dev -- \
  taskset -c 0-3 /vol/cc/bench.test -test.run '^TestCallCostServer$' -test.timeout 0
sealab realm bind cc --bind /bench=./srv/bench --bind /rec=./srv/rec --bind /quiet=./srv/quiet
sealab realm new cc/cli --volume cc:cc --image dev --bind /bench --bind /rec --bind /quiet --cpus 4 --memory 2G
sealab task run --realm cc/cli --env CALL_COST_DIR=/vol/cc dev -- \
  taskset -c 0-3 /vol/cc/bench.test -test.run '^$' -test.bench CallCostTasks -test.benchtime 3000x
```

The server drops spans and logs them in the `handler-span` way, and it posts the rest to the telemetry service of the host.

For part 5, one task runs the server and then the client, with `CALL_COST_DIR=/tmp` and `-test.bench CallCostTasks/socket`.
It runs in turn with the same benchmark in `cc/cli`.

The time of an export on the host is `BenchmarkCallCostExport` of `bench/callcost_test.go`, with `CALL_COST_DIR` set to any value, in a realm that holds `/s/telemetry`.
