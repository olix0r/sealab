# Why one connection carries a task in frames

`docs/realm-contract.md`, "The call that carries a task" and "A stream", says what the connection is.
This note gives the reasons that a change of it must keep.
`open.md`, "The call of a task", holds the open points.

## One life and four channels

A process has an input, an output, a log and a status.
The caller needs the four on one life: the task ends when its caller goes, and the caller stops when the task ends.
The status comes in band, after the last byte.
Without it a caller cannot tell a cut from an end: a `tar` that exits 2 after its last byte gave an archive that the caller must not trust.

The output and the log share one stream of bytes, so a caller that does not read the log holds the output back.

## Frames on a connection that the Linker hands over

The Linker gates the ask, starts the task, and gives the caller's descriptor to the task's `sealab-tether`.
The Linker sees no byte after that, so a restart of the Linker does not end the task.
The Linker's rules cover the ask, and nothing that passes later: the `sealab-tether` holds the task's end of the connection, and the task ends with it.

These shapes are tempting, and each fails:

- A call that the Linker relays.
  A restart of the Linker then ends each task that has a caller, and the Linker copies each byte of it.
- The status in a trailer.
  HTTP has no part for the log.
- One call for each channel.
  The life of the task then hangs on no call.
- The caller's own descriptors for the three streams.
  They serve one kernel alone, and a caller on another host has none.
  One socket in their place crosses a bridge as bytes.
- HTTP after the switch.
  A task can end before its input does, and Go's server closes a connection of HTTP/1.1 500 ms after a handler returns with the body unread (`rstAvoidanceDelay` in `net/http`), so a caller that reads late loses the status.

## HTTP/2 on the realm's socket

A connection to a name that the Linker serves itself takes HTTP/2, which Go's server in the Linker speaks.
That server has had faults that exhaust or crash a server.
The realm's socket is where a task meets the Linker, and a crash of the Linker ends every realm's calls of those names.
So keep the Go version of the Linker current.
