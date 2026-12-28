# Why one call carries a task in frames

`docs/realm-contract.md`, "The call that carries a task" and "A stream", says what the call is.
This note gives the reasons that a change of it must keep.
`open.md`, "The call of a task", holds the open points.

## One life and four channels

A process has an input, an output, a log and a status.
The caller needs the four on one life: the task ends when its caller goes, and the caller stops when the task ends.
The status comes in band, after the last byte.
Without it a caller cannot tell a cut from an end: a `tar` that exits 2 after its last byte gave an archive that the caller must not trust.

The output and the log share the window of one stream, so a caller that does not read the log holds the output back.

## Frames over one POST

These shapes are tempting, and each fails for a call that a Linker relays:

- An upgraded connection, as Docker and Kubernetes have.
  The Linker's rules do not cover what passes after an upgrade.
- The status in a trailer.
  Any part between may drop a trailer, and HTTP has no part for the log.
- One call for each channel.
  The life of the task then hangs on no call.
- The caller's own descriptors.
  They serve one kernel alone, and the Linker sees no byte.

One POST that the Linker has checked, with frames as its answer, keeps the Linker's rules over the whole call.
A call that asks for its connection is the exception: the Linker checks the request, answers `101`, and passes the caller's descriptor to the task's `sealab-tether`.
The Linker's rules cover the request of such a call and not the bytes after it, so a restart of the Linker does not end the task.
A Linker forwards no such request to a server, because a descriptor serves one kernel alone.

## HTTP/2 for a `Run` that the Linker relays

A call that asks for its connection is on HTTP/1.1, and the reason below does not hold for it: after the `101`, Go's server no longer has the connection.
A task can end before its input does.
On HTTP/1.1, Go's server closes the connection 500 ms after a handler returns with the body unread (`rstAvoidanceDelay` in `net/http`).
A caller that reads late then loses the status: in a try, 10 of 10 calls lost it on HTTP/1.1, and none on HTTP/2.
On HTTP/2 the server sends the whole answer and then stops the caller.
Every other call takes HTTP/1.1 too, for plain clients.

Go's HTTP/2 server has had faults that exhaust or crash a server.
The realm's socket is where a task meets the Linker, and a crash of the Linker ends every realm's calls.
So keep the Go version of the Linker current.
