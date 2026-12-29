# sealab-tether: reference

This document states what the program does, part by part, for a person who runs it with care or changes it.
`README.md` gives the first run. The RFCs in `rfcs/` give the problem, the mechanism and the language.
A task is the container that a supervisor starts behind `sealab-tether up`, and the island is its network namespace.
A run is the life of one `sealab-tether up`.

## The commands

It enforces each form of the language: `out tcp`, `out tls` and `out udp`, to a name and to a place, and `in tcp` and `in udp`. It answers DNS.
It reads and compares the whole language.

```
sealab-tether check [--allow A]...
sealab-tether within [--set A]... [--of B]...
sealab-tether ranges
sealab-tether up [--allow A]... [--facts FILE] --at PATH
```

- One option holds a set: allowances with a semicolon between them. One semicolon may end the last. White space, a line end among it, is free before and after each allowance. An empty text is the empty set. A text outside the two forms gives one line on standard error and exit 2. The line names the allowance, and the text that works when `sealab-tether` knows it.
- `check` prints the normal text of the set on one line, with `; ` between the allowances. For each allowance out to port 53 alone it also gives a warning on standard error, and exits 0: no allowance opens that port. Such an allowance still counts for lookups: `out udp to public:53` permits each lookup, as every allowance to `public` does. `up` gives no such warning.
- `within` exits 0 when set A is within set B. It exits 1 when not, and names the first allowance of A that is within none of B.
- `ranges` prints the list of ranges that `public` leaves out.
- The seat is what `sealab-tether` does as the monitor of podman, whose line is not one of the commands above: see "What the seat does".
- `up` makes an island and holds it. It exits 2 for a command or a set that it refuses, and 3 when the start fails or a process of sealab-tether ends: see "What `up` does".

## What the seat does

podman leaves one process beside each container, its monitor, and `podman --conmon PATH` names the program for that place.
`sealab-tether` takes that place, the seat, and no `conmon` runs.
It is the one process beside the container of a task with no network.
With a network, `up` and the four processes of `up` run below it.

```
podman --conmon /path/to/sealab-tether run --detach --cgroups=split --sdnotify=ignore --log-driver=passthrough --conmon-pidfile FILE …
```

`sealab-tether --version` prints three lines, `conmon version 2.1.13`, `caller: SEALAB_TETHER_CALLER` and `handed: SEALAB_TETHER_LINKER`.
It is believed that podman asks its monitor for its version, takes no monitor without the first line, and reads no further.
`sealab host install` asks for the second line: a `conmon` does not print it, and neither does a `sealab-tether` that carries no attached task.
It asks for the third line too: a `sealab-tether` that takes no handed caller does not print it.
podman starts `sealab-tether --api-version 1 -c ID -r RUNTIME -b BUNDLE -p CONTAINER_PIDFILE --exit-dir DIR --conmon-pidfile FILE …`, with two pipes whose numbers are in `_OCI_STARTPIPE` and `_OCI_SYNCPIPE`.
`sealab-tether` takes the seat when its first word is `--api-version`.
It knows which options of `conmon` 2.1.13 take a value, each also as `--name=VALUE`.
It uses the ones above, `--runtime-arg` and `-s`, and passes over each other word.
It exits 2 with one line for an `--api-version` other than 1, for `--exec-process-spec`, since it is no monitor of `podman exec`, and for a line that lacks one of the options above.
It also exits 2 with one line when one of the two variables holds no number of an open descriptor past 2, or when both hold one number.
The same holds for `SEALAB_TETHER_SERVE` when it is set, and its number is that of neither pipe.

The caller says the rest in variables, which podman passes on to the tether and not to the task.

| Variable | What it holds |
|---|---|
| `SEALAB_TETHER_STDOUT`, `SEALAB_TETHER_STDOUT_KEEP` | the file of standard output and its bound: see "The files of the seat" |
| `SEALAB_TETHER_STDERR`, `SEALAB_TETHER_STDERR_KEEP` | the file of standard error and its bound: see "The files of the seat" |
| `SEALAB_TETHER_NOTIFY` | the notify socket of the unit: a path, or an abstract name after `@` |
| `SEALAB_TETHER_ALLOW` | what `up --allow` takes |
| `SEALAB_TETHER_AT` | the file of the network |
| `SEALAB_TETHER_FACTS`, `SEALAB_TETHER_FACTS_KEEP` | the file of the facts and its bound, with the rules of the file of standard error |
| `SEALAB_TETHER_CALLER` | the unix stream socket of the caller of an attached task, or the path of `SEALAB_TETHER_LINKER`: see "The caller of an attached task" |
| `SEALAB_TETHER_LINKER` | the path of the socket where the Linker hands the tether the caller at its start |
| `SEALAB_TETHER_SERVE` | the number of the listening `SOCK_SEQPACKET` socket of the task, which the tether inherits: see "A served connection" |
| `SEALAB_TETHER_TASK` | the id of a served task, 1 to 32 of `[a-z0-9]` |
| `SEALAB_TETHER_FOR` | what the tether serves, for its rows in a process list: see "The processes" |

The first three rows are needed.
A bound is a whole number of bytes from 4096 to 1073741824.
The variables of the network, from `SEALAB_TETHER_ALLOW` to `SEALAB_TETHER_FACTS_KEEP`, come all together, for a task with a network, or not at all.
`SEALAB_TETHER_CALLER` comes for an attached task alone.
`SEALAB_TETHER_LINKER` counts only when its path is that of `SEALAB_TETHER_CALLER`.
`SEALAB_TETHER_SERVE` comes with `SEALAB_TETHER_TASK`, for an attached task, and the tether then ignores `SEALAB_TETHER_CALLER` and `SEALAB_TETHER_LINKER`.
Each file exists before the start: the tether makes none of them.
The files of standard output and of the facts are empty.
The file of standard error may hold bytes, and other writers append to it.

The tether's own words are lines that begin with `sealab: `, on its standard error.
The caller makes that the file of the task's standard error, open for appending.
So the words of the tether and of `up` stand in that file beside the task's bytes, and its size counts them all.

The start:

1. The tether reads one byte from the start pipe.
2. It forks. The first process exits 0. The second stays, in a new session, as a child subreaper, and holds back its signals.
3. It writes its pid into the file of `--conmon-pidfile`.
4. It reads the variables, opens the files, and removes a `DIR/.ID` that an earlier end left in the directory of `--exit-dir`. For an attached task it connects to the socket of the caller.
   When the path of `SEALAB_TETHER_CALLER` is that of `SEALAB_TETHER_LINKER`, the tether takes the caller's connection from the Linker at that path.
   With `SEALAB_TETHER_SERVE`, it takes the client's connection from the delivery on that socket.
5. With a network, it starts itself as `up --allow TEXT --facts /dev/stdout --at FILE`, with a pipe as standard output and its own standard error as standard error, and waits for the line `ready`. An `up` that ends, or closes its standard output, before that line fails the start.
6. It runs `RUNTIME [--systemd-cgroup, with -s] RUNTIME-ARG… create --bundle BUNDLE --pid-file CONTAINER_PIDFILE ID` with its own standard input, and two pipes as standard output and standard error. An attached task gets a third pipe as standard input, and not that of the tether.
7. It reads the task's pid from CONTAINER_PIDFILE. Then it sends `MAINPID=PID`, with its own pid, and `READY=1` in one datagram to the notify socket, and waits on a barrier, as `sd_notify_barrier` does, until systemd has taken that datagram.
8. It writes `{"data": PID}`, with the task's pid, and a newline to the sync pipe. podman then starts the task.
9. It confines itself. It starts no program after step 6.

The wait for the Linker in step 4, or for its delivery, ends after 10 seconds, and the start then fails.
No other step of the start has a bound of its own: the start timeout of the unit bounds them all.
A step from 3 to 8 that fails ends the start: the tether says why in one line on its standard error, writes `{"data": -1, "message": TEXT}` to the sync pipe, and exits 1.
TEXT is what that line says after `sealab: `.
When the runtime fails, TEXT ends with the last 4096 bytes at most that the runtime wrote on its standard error.
It is believed that podman takes its own status from those words.
With a network, a failed start also sends SIGTERM to `up`, and does not wait for its end.

The file of the facts takes each byte of the standard output of `up`, the line `ready` too, and keeps its end.

While the task runs, a SIGTERM to the tether goes on to the task, once, also when it came during the start.
When `up` ends before the task does, the tether says `sealab: the network of this task ended, so the task ends`, and kills itself with SIGKILL.

The end, when the task's first process has ended:

1. The tether reads both pipes of the task to their ends, within 2 seconds. A wait for a full receiver of a caller does not count: see "The caller of an attached task".
2. With a network, it then sends SIGTERM to `up`, and reads the facts to their end, within 5 seconds.
3. It frees the blocks of the file of standard error that are past its bound, since other writers append to it.
4. It writes the status as decimal text into `DIR/ID` of `--exit-dir`, by a rename that replaces a file of that name, and exits with that status.

The status is N for a task that exited with N, and 128 + S for a task that a signal S ended.
A pipe or the facts that do not end in their bound, or a failed wait, is a fault: the tether says why on its standard error, and kills itself with SIGKILL.
It runs no command of podman at the end.

The tether reads bytes that a task chose, so it confines itself once podman has the task, at step 9 of the start.
It takes the walls of each process of `up` (see "The processes"), with no TCP port, and two differences.
Its Landlock domain does not scope signals, because the task is outside the domain.
Its seccomp list permits `read`, `write`, `close`, `lseek`, the `fallocate` that frees blocks, `ftruncate`, `poll`, `wait4`, the calls of memory and of the clock, and the exit, with what follows.
On a kernel that cannot give this, the start fails before the runtime runs.
The tether keeps `CAP_KILL` when it has it, since the task can run as another user of podman's user namespace.
Landlock lets the tether write, make and remove files below the directory of `--exit-dir`, and nowhere else.
The seccomp list also permits `openat` to make a file, and `renameat2`, both in that directory alone.
It permits `kill` for SIGTERM to the task and to `up`, and for SIGKILL to the tether.
For an attached task it also permits SIGKILL to the task.
The connection to the caller is open before the confinement, and needs no right beside those.
A served connection adds nothing to these walls.
The tether takes the delivery, and closes the delivery and the listening socket, before it confines itself.

### The files of the seat

- The file of standard output keeps the first bytes of the stream, up to its bound rounded up to a whole block of its file system. Then it takes no byte, and its size is the count of the bytes that the tether read. So the kept bytes end at the first hole.
- The file of standard error keeps the last bytes of the stream, up to its bound. Its size is the count of the bytes that it took. The tether frees whole blocks before those, and keeps the size (`fallocate` with `FALLOC_FL_PUNCH_HOLE`), once it can free 64 KiB or more. So its data takes at most the bound, 64 KiB and one block of the file system, and `lseek` with `SEEK_DATA` from 0 gives the first byte of data.
- A write that fails, as on a full disk, drops its bytes. The tether says so once on its standard error with the error, and reads on. The file of standard output then takes no byte, and its size stays the count of the bytes that are written. So a reader finds no byte that the task did not print. The file of standard error tries again with the next bytes.
- When a free of blocks fails, the tether says so once. It then appends nothing once the file holds 2 times the bound of data, and it tries the free again as the stream goes on.

### The caller of an attached task

This part is about `SEALAB_TETHER_CALLER`.
A served connection has the same frames and the same rules for the bytes, and "A served connection" gives the rest.

With `SEALAB_TETHER_CALLER`, the tether sends each byte of both streams to the socket at that path, and gives the task the input that comes back.
A connection that fails is a failed step of the start.

When the path is that of `SEALAB_TETHER_LINKER`, the tether connects to no socket of a caller.
The Linker hands it the connection on the connection of its start, with the bytes that the Linker has read from it, and the tether starts the runtime after it holds it.
While no Linker listens at the path, and after one that goes before the end of the start, the tether tries to connect again, for 10 seconds in all.
A start with no such connection fails.
After the start the tether reads nothing from the Linker and says nothing to it, and the caller's connection goes on when the Linker goes.
The connection from the Linker is a handed connection, and it differs in three points:

- After both empty frames of a task that ran, the tether sends the frame of kind 3.
- A failed start sends each frame that is queued, within 2 seconds, and then tells the Linker what the caller got: bytes of standard error, and each empty frame. The Linker writes the rest of the answer. A frame that does not go in that time tells the Linker nothing.
- A SIGTERM to the tether is a stop, and the status says `stopped`.

The connection of the start is of the type `SOCK_SEQPACKET`, and each of its records starts with one byte of kind.
The version of these records is 1, a whole number of four bytes with the high byte first.

| Kind | From | What follows the kind |
|---|---|---|
| 1 | the Linker | its version, as its first record |
| 3 | the tether | nothing: it is at its start, and asks for the caller |
| 6 | the Linker | at most 8 KiB of what the Linker has read from the caller, with the caller's connection as a descriptor |
| 4 | the Linker | nothing: each descriptor of the start has come |
| 6 | the tether | its version, to a Linker that said another one; the tether then leaves that Linker |
| 7 | the tether | one byte of bits, for a start that failed: 1 for bytes of standard error, 2 for the empty frame of standard output, 4 for that of standard error |

The caller's connection carries frames, as `/sys/task/Run` does: one byte of kind, four bytes of length with the high byte first, and the payload.

| Kind | From | Payload |
|---|---|---|
| 1 | the tether | bytes of standard output, at most 64 KiB; empty when this stream has ended |
| 2 | the tether | bytes of standard error, at most 64 KiB; empty when this stream has ended |
| 3 | the tether, on a handed connection | the JSON object `{"state":STATE,"exit_code":N}`: STATE is `stopped` after a SIGTERM to the tether, and else `exited` for N of 0 and `failed` for another N |
| 0 | the caller | nothing to read: the tether skips the frame |
| 3 | the tether, on a served connection | as on a handed one; after a failed start, `{"state":"failed"}` |
| 4 | the tether, on a served connection | `{"code":"internal","message":TEXT}`, for a fault of the tether |
| 5 | the caller | bytes of standard input, at most 1 MiB; empty at the end of the input |

The bytes:

- The tether writes each part of a stream to its file first, and sends it after. The order between the two streams is the order of its reads.
- While the receiver is full, the tether reads neither pipe, so the task waits in its write, as with a pipe. The tether does not wait in a send: it still takes a signal and sees the end of the connection.
- A task that does not read its input holds back the read of further frames, and no output.
- The tether closes the task's standard input at the empty frame of kind 5. It drops the input of a task that closed its standard input.
- A task that closes both streams and runs on gets both empty frames sent at once, and the connection stays until the task ends.

The end:

- The task's end: the tether sends what it has read and the two empty frames, and ends then. It waits for a full receiver with no bound.
- A SIGTERM to the tether goes on to the task, and the tether goes on sending. From 2 seconds after the task's end it drops the connection, with what the receiver has not taken.
- The connection can end before the task: the caller closes it or writes no more, a send fails, or a frame cannot be read, which is a kind other than 0 and 5 or a length above 1 MiB. The tether then drops the frames that it has not sent, and writes on into the two files. It is no fault. The tether sends SIGTERM to the task, once, and SIGKILL when the task still lives 10 seconds later, since process 1 of a task ignores a SIGTERM that it has no handler for. With that SIGTERM it writes the line `sealab: the call ended; the task is stopped` on its standard error, unless a SIGTERM to the tether asks for the stop too. The task's standard input stays open, unless the empty frame has come: an end of it would tell the task that its input is whole.
- A failed start, and a fault, end the connection at any point of the frames. Both empty frames can come before that end: they say that both streams have ended, and not that the task started or ended well.

### A served connection

With `SEALAB_TETHER_SERVE`, the tether is the server of the task's connection, as `sealab.olix0r.net/connect/v1` says.
The Runner binds the socket, listens on it and passes it: the tether binds nothing.

1. The tether takes a delivery and reads its `CONNECT`, with the client's connection as its one descriptor.
2. It closes a delivery whose message is no `CONNECT`, and takes the next one.
   It answers a `name` other than `task`, or a `rest` other than `/Run`, with `REFUSE` and `not_found`, and takes the next one.
3. It answers with `ACCEPT`, for frames, with the id of `SEALAB_TETHER_TASK`.
4. It waits for `SWITCHED`. A delivery that ends before it fails the start, and the client's connection closes with no byte.
5. It closes the delivery and the listening socket.

The wait for the delivery and for `SWITCHED` is 10 seconds in all.
The tether alone writes on this connection, so it differs from the caller's connection in these points:

- After both empty frames of a task that ran, the tether sends the frame of kind 3.
- A failed start sends what the pipes held. A client that got no byte of standard error then gets the end of the file of standard error, at most 64 KiB. The two empty frames and the status follow.
- During a failed start, each wait for the receiver to take what the tether holds ends after 2 seconds, also when the receiver takes some bytes in that time. The tether then drops the connection, with no status, and the start fails as any other.
- A fault of the tether while the task runs is a frame of kind 4, and then the tether kills itself. A receiver that is still behind after a wait of 2 seconds gets no such frame, and its connection ends as a cut.
- A SIGTERM to the tether is a stop, and the status says `stopped`.

A client that closes the connection, or its write side, leaves: the task gets SIGTERM, and SIGKILL 10 seconds later.

## What `up` does

`sealab-tether up` makes one island, binds it to the file `PATH`, and stays in the foreground for the life of the island.
It starts no container and no container runtime.
A supervisor starts it, gives `PATH` to a container as its network namespace, and ends the container when `sealab-tether up` ends.

- It runs as root of a user namespace whose root is a plain user of the namespace above: `podman unshare sealab-tether up …` puts it there.
  In any other case it exits with 2 and one line that says so.
  The seat starts it as its child, in the user namespace that podman made for itself.
  It reads `/proc/self/uid_map`, and refuses when user 0 is user 0 above.
  That holds for the host's first namespace, and for one that the host's root makes with `unshare -Ur`.
- `--allow` gives a set of allowances, and several add up.
  With none, the island opens nothing.
  `--facts FILE` names the file of the facts: see "The facts".
  A FIFO with no reader is a failed start, and `sealab-tether up` waits for no reader.
- `--at PATH` names the file of the island.
  The path is absolute, and its directory exists.
  The mount at `PATH` stands in the mount namespace of `sealab-tether up`, which is podman's own under `podman unshare`.
  The host shows an empty file there.
- When `PATH` exists, `sealab-tether up` replaces a mount of a network namespace, or an empty regular file of its own user.
  It refuses anything else with exit 3, also a symbolic link, and leaves it as it is.
- One `PATH` has one living `sealab-tether up`.
  It locks the file `PATH.lock` before it touches `PATH`, and holds the lock until `PATH` is gone.
  While another holds the lock, `sealab-tether up` exits with 3 and one line, and changes nothing.
  An end removes the lock file while it holds the lock.
  After a `SIGKILL` the file stays with no lock on it, and the next `sealab-tether up` takes it.
  `PATH.lock` is an empty regular file of the user of `sealab-tether up`: anything else there is refused with exit 3, and stays.
  So `PATH` itself has no name that ends in `.lock`: that is a refused command, with exit 2.
- It claims the ports of the set, then makes `PATH` free, and then starts its four processes.
  A port in use ends the start before that, and what stands at `PATH` stays.
  A start that fails exits with 3 and a line on standard error, and leaves no island at `PATH`, no lock, no claimed port and no process.
  The last words of a process that fails stand before that line.
- When each process is confined and the island is bound, it sends `READY=1` to the socket that `NOTIFY_SOCKET` names, when that is set, and then writes the line `ready` to standard output.
  `NOTIFY_SOCKET` is an absolute path, or an abstract name after `@`.
  A message or a line that does not pass is a failed start: the socket of `NOTIFY_SOCKET` has 5 seconds to take the message.
  The line waits for its reader with no limit, also in a pipe with `O_NONBLOCK`, and a reader that comes late gets the whole line.
  The island stands meanwhile, and a signal or the end of a process ends it as at any other moment.
  Standard output gets no other line.
- `SIGTERM`, `SIGINT`, `SIGQUIT` and `SIGHUP` end it with status 0, during the start too, and also when its caller ignores the signal.
  It ends its processes, frees the ports and removes `PATH` and its lock.
  A signal to its whole process group does the same: its four processes hold these signals back, and `sealab-tether up` ends them.
- When one of its processes ends by itself, it ends the others in the same way, and exits with 3 and a line that names the process.
- It writes the reason of a failed end after its processes, its ports and `PATH` are gone.
  It waits one second at most for the last words of its processes to pass, and one second for the reason.
  So a caller that never reads standard error keeps nothing, and loses the lines.
- It watches no parent.
  `podman unshare` passes no signal on, so a supervisor signals the process `sealab-tether up` itself.
- After a `SIGKILL` of `sealab-tether up`, the kernel kills the four processes, and the claimed ports are free.
  The container has no way out then.
  The file `PATH` stays, and a later `sealab-tether up` with the same `PATH` replaces it.

## What the container must be

sealab-tether sees no container and checks none.
The island is a wall only for a container that cannot change it, so the supervisor holds what follows.
`examples/podman/README.md` gives it as options of podman, each with its reason.

- The island is its one network, and `10.255.255.1` is its nameserver.
- It has no search domain and no hosts file of the host: they name the host's network.
- It is not privileged. `podman run --privileged` takes the seccomp profile away and gives the devices of the host, also when each capability is dropped (tried).
- It is in the user namespace of `sealab-tether up`, and has a process namespace and an IPC namespace of its own.
- It lacks `NET_ADMIN`, `NET_RAW` and `SYS_ADMIN`, and gains no capability (`no-new-privileges`).
- It gets no socket, device or directory of the host but those that you mean to give: each passes beside the island.
- It has a seccomp profile that does what "The seccomp profile of a container" says.
- Its limit of open descriptors is N at most, where N is a quarter of the hard limit of `sealab-tether up`.
  The kernel counts the descriptors that wait in unix sockets for each user, and refuses a pass of a socket above the sender's limit.
  With N, one task alone stops no pass between the processes of sealab-tether.
  Tasks of one user add up: when the descriptors that they hold in flight pass sealab-tether's own limit, no opening and no lookup of that user's tasks passes.
  Only a uid for each task closes that.
- What sealab-tether holds: a task that runs keeps its openings and lookups while another task of the same user holds descriptors in flight up to N.
  Each process of sealab-tether passes its sockets under sealab-tether's own limit, which is at least four times N.
- What sealab-tether does not hold: the start of a container beside such a task.
  The runtime passes a descriptor to the new container under that container's limit of open descriptors.
  When each task has the limit N, the host's user already holds N in flight, and the start fails: `crun: sendmsg: Too many references`.
  This is a property of rootless podman with one user, with or without sealab-tether, and sealab-tether does not repair it.
  A task that runs before the other fills is not touched.
- The name `host.sealab.internal` for the stand-in address of the host is the supervisor's to give, in the container's hosts file.
- It ends when `sealab-tether up` ends: without `sealab-tether up` it has no way out.
  It is then removed, and never starts again: a container that starts again joins the island that then stands at `PATH`, which can have other allowances.
  So it has no `--restart`, no `--pod` and no `-d` that nobody watches.

## Examples

`$ISLAND` holds the options of podman, as `README.md`, "A first run", sets it.

A server on your machine, which the container reaches by the name `host.sealab.internal`:

```
$ podman unshare sealab-tether up --allow "out tcp to host:8000" --at $XDG_RUNTIME_DIR/island
ready
```

```
$ python3 -m http.server 8000 --bind 127.0.0.1 &
$ podman run --rm $ISLAND docker.io/curlimages/curl -sS -o /dev/null -w '%{http_code}\n' http://host.sealab.internal:8000/
200
```

A server in the container, which your machine reaches. The command has no `-p`: the allowance is the port.

```
$ podman unshare sealab-tether up --allow "in tcp 8080 from host" --at $XDG_RUNTIME_DIR/island
ready
```

```
$ podman run --rm $ISLAND --entrypoint sh docker.io/curlimages/curl -c \
    "printf 'HTTP/1.0 200 OK\r\n\r\nhello from the container\n' | nc -l -p 8080" &
$ curl -sS http://127.0.0.1:8080/
hello from the container
```

`nc` also prints the request of `curl` on the terminal of the container.

## The bounds of an island

- TCP and UDP to port 53 open under no allowance. The gate answers DNS over UDP. DNS over TCP is not built.
- A task has at most 4,096 openings at one time: connections out, connections in, and UDP flows. Each process raises its soft limit of open descriptors to the hard limit. A hard limit below 8,512 lowers the bound, and the opener says so at its start.
- Peers hold at most half of that bound, over all `in` allowances: 2,048 connections and flows. The other half is for the task alone. The task may hold the whole bound, and each new peer is then refused.
- At the bound, a new connection or flow of the task replaces the flow of the task that rests longest, and is refused when there is none. It never replaces a flow of a peer.
- At the bound of peers, or at the whole bound, a new flow of a peer replaces the flow of a peer that rests longest, and is refused when there is none. It never replaces a flow of the task. A connection of a peer replaces nothing: it is reset. Each refusal is a fact with the `why` `full`. An idle connection of a peer has no limit of time, so admitted peers can keep other peers out.
- The host's user needs room for the threads of an island: see "The threads of each process".
- The gate's listener holds 4,096 connections that wait for the gate's `accept`. The accepted socket passes to the opener with the gate's first record of the connection. The opener reads no byte of it, and closes it with a refusal. The gate keeps its own descriptor of the socket for the look at a ClientHello and for the alert of a refusal, and closes it at the opener's word.
- Under `out tls`, the first bytes of a connection are a whole ClientHello with one server name or none, or the connection is refused with the `why` `no-hello`. A server name that is no name refuses it too, such as an address, or a name with a final dot: RFC 6066 permits none, and a server can take it for another name. A client removes the dot itself, as `curl` does.
- A `tls` allowance to a name refuses a ClientHello with the extension `encrypted_client_hello` (0xfe0d), also when its server name matches, with the `why` `encrypted-hello`. The extension can hold a second ClientHello with a name of its own, which sealab-tether cannot read. A browser sends it with random bytes when it does not use it, and nobody can tell the two apart: such a browser needs an allowance that does not look at the name. An allowance to a place, such as `out tls to public:443`, does not look at the name or at the extension. A `tcp` allowance to a name, such as `out tcp to example.com:443`, checks the address alone.
- An allowance by name can never promise which site answers. A server that answers for several names can still be asked for another one inside the connection, by the HTTP header `Host`. The gate reads the first ClientHello alone, and not the one that follows a HelloRetryRequest. `udp` to a name, which QUIC uses, checks the address alone.

### The threads of each process

The most threads that each process has at one time, with the bound of 4,096 openings:

| Process | Most threads | What they are |
|---|---|---|
| gate | 8,201 | 9 that stay: one reads the opener's records, one sends what waits, one reads the table's log, two accept and two read datagrams, one takes strayed datagrams, and one sweeps. One for each look at a ClientHello, for 10 seconds at most: 4,096. One for each connection to the task for a peer, for 10 seconds at most: 4,096 |
| opener | 6,405, and one for each claimed socket | 5 that stay: one reads the gate's records and one the mover's, one sends what waits, one reads the resolver's answers, and one holds the flows. A claimed port has a socket for each family. A pool: one for each connection of the task while it starts, 4,096, and one for each question, 256. One for each connection of a peer while it starts: 2,048 |
| mover | 12,321 | 1 that stays. A pool with two for each connection: 8,192. One for each flow: 4,096, and 32 more for flows that end while others take their places |
| resolver | 1,025 | 1 that stays, and one for each question, for 2 seconds at most: 1,024 |
| `sealab-tether up` | 14 | 1 that starts the processes and ends them, and 1 that takes the signals. For each of the four processes, one that waits for its end, one that copies its last words, and one that waits for its report, which ends with the start. One more says `ready` after the start, and ends when the caller has the line |

- A thread of a pool stays 2 seconds for the next job, and then ends. So the mover holds the threads of 4,096 connections that ended beside those of as many flows that begin: 4,096 openings that last need 8,193 threads of the mover at most. The opener's pool stays in the same way.
- A thread that has done its work counts until the kernel has ended it, which is a moment more.
- A bound of openings that is lower, by the limit of descriptors, lowers each number that comes from 4,096 or 2,048.
- The five numbers add up to 27,966, beside the claimed sockets. The limits of the host's user hold for the sum of all islands: `ulimit -u`, and `TasksMax` of the slice. Without a thread for it, a connection is reset, a flow ends, and a question fails. The island lives on.
- The stack of a thread of the mover has 64 KiB, that of a look, of a connection to the task and of a question of the resolver 128 KiB, and that of a start in the opener 256 KiB.

## The seccomp profile of a container

The island holds IP traffic alone. A socket of another family passes beside it: two containers with no network exchange bytes over `AF_VSOCK` under podman's default profile.

- `examples/podman/seccomp.json` serves x86_64 and aarch64. Podman takes the architecture of its host alone from it. On another machine `clone` and `unshare` fail, with each of their arguments: the place of the flags of `clone` differs between machines, and the rule that permits the two calls holds on x86_64 and aarch64 alone. So a program there makes no thread, and no call makes a user namespace.
- Under the profile, `socket` and `socketpair` succeed for `AF_UNIX`, `AF_INET`, `AF_INET6` and `AF_NETLINK`, and fail with `EAFNOSUPPORT` for each other family. A socket of `AF_INET` or `AF_INET6` has protocol 0, 1 (ICMP), 6 (TCP), 17 (UDP) or 58 (ICMPv6): each other protocol, such as SCTP or MPTCP, fails with `EPROTONOSUPPORT`. With protocol 0, the types `SOCK_STREAM` and `SOCK_DGRAM` alone succeed, and each other type fails with `EPROTONOSUPPORT`: the kernel gives SCTP to `SOCK_SEQPACKET`. One old form passes the profile: the type `SOCK_PACKET` with protocol 1, 6, 17 or 58 of `AF_INET` asks for a packet socket. The kernel refuses it with `EPERM` to a container without `NET_RAW`, which the container must lack. `unshare` and `clone` with `CLONE_NEWUSER` fail with `EPERM`. `keyctl` fails with `EPERM`: the containers of one user of the host share that user's keyring, and exchange bytes through it. `add_key` and `request_key` fail with `ENOSYS`. `clone3`, `socketcall` and the three calls of `io_uring` fail with `ENOSYS`. A thread that makes a 32-bit call ends.
- The profile is podman's default for a container with no capability, with those changes. A call that the default permits under a capability fails with `EPERM`, also when the container has the capability: `chroot` fails, though podman gives `CAP_SYS_CHROOT` to each container.
- Another profile must hold what the island does not:
  - each `socket` and each `socketpair` of another family than the four fails, also a family above the highest that the profile names;
  - `socketcall` fails, and the profile permits no 32-bit architecture, where a filter cannot read the family of a socket;
  - `io_uring_setup`, `io_uring_enter` and `io_uring_register` fail: a ring makes a socket with no check of seccomp;
  - `unshare` and `clone` with `CLONE_NEWUSER` fail, and `clone3` fails, since a filter cannot read its flags.
- A program that asks for MPTCP first falls back to TCP under `EPROTONOSUPPORT`: Go 1.27 does (tried).
- crun keeps each filter that it compiles, below `$XDG_RUNTIME_DIR/crun`, and the key of that cache leaves out the errno of a rule (crun 1.21, tried). A profile that differs from an earlier one in an errno alone fails its calls with the earlier errno. The calls that fail are the same.
- `examples/podman/seccomp.json` is derived from `seccomp.json` of containers/common, which has the Apache License 2.0. `NOTICE` states the origin and the changes, and `LICENSE-APACHE` holds the license.

## UDP

- A flow is the datagrams between one port of the task and one address and port outside. The opener decides a flow at its first datagram, as it decides a connection: `out udp` to a name, to `public`, to `host` or to a prefix.
- All flows of one port of the task leave from one port of the host. The port is free again when its last flow ends.
- A flow ends 30 seconds after its last datagram, or 300 seconds when both sides have sent.
- The island lets a UDP port pass when an `out udp` allowance names it, and rejects each other port at once. UDP to port 443 needs an `out udp` allowance of its own: `out tls` gives none.
- The opener connects the host's socket of a flow, and then holds it to the rule of a TCP connection: a flow that ends at the host itself at its opening sends no datagram. Its two ends have one address, or the kernel says that the host holds the far end. Its `open` stands, its `close` has the `error` `the connection ends at the host`, and the gate drops the pair's datagrams for 5 seconds. The flow of a peer has the same rule. A flow that a `host` allowance gives has none.
- The opener asks for the route to the far end of each living flow again, every 2 seconds. A flow whose far end became an address of the host ends, with an `error` in its `close`. A flow that a `host` allowance gives stays.
  Between two looks, a flow that lives does not know that the host took the address of its far end. For 2 seconds, and until the flow has ended, its datagrams then reach the host at the port of the flow. No task can bring this about: the host must take the very address that the flow talks to.
- A datagram has at most 65,535 bytes. The gate keeps no datagram of a refused flow, and asks the opener again after 5 seconds.
- The gate keeps the two ends of each flow that it hands to the opener, 4,096 at most, and starts no flow above that. The opener says when a flow is over. A flood fills the opener's queue, and the opener then loses new flows: it tells the gate each one that it lost, and the task's next datagram asks again. The gate also forgets each pair of ends 30 seconds after its start, at a sweep every 5 seconds, so a word that is lost costs a place for 35 seconds at most. A flow that lives longer moves on without the gate.
- The island's socket of a flow takes the datagrams of its one peer: the gate connects it, and attaches a filter of the kernel that passes the peer's source address and port alone. Before the connect ends, the kernel may give the socket a datagram of another source. The gate reads out what the new socket holds, at most 1,024 datagrams: one of another source starts a flow of its own, and one of the peer follows the first datagram of the flow.
- The host's socket of a flow takes the datagrams of its one far end too. The opener attaches the same kind of filter before it binds the socket, and then connects it. Between the bind and the connect, the kernel may give the socket a datagram of another source, and the filter drops it. Such a datagram is lost. On a port of the task's own flows it is a stranger's, which the opener drops in each case, and its `refuse` fact is lost with it. On a claimed port it can be the first datagram of a new peer, which must send again.
- No wall behind holds UDP: Landlock says nothing of it. A captured opener sends a datagram anywhere.

## Ingress

- `sealab-tether up` binds each port of an `in` allowance before it starts anything else: on `0.0.0.0` and on `[::]`, for TCP or for UDP. A port in use ends the start with exit 3 and a line that names the port. So no second island claims the port.
- The opener accepts each peer and checks its address against the set. It resets a stranger at once. For an admitted peer, the gate connects to the task at the same port, from the peer's own address and port: the task sees who calls.
- A peer on the host shows as `10.255.255.1` or `fd00:7261::1`. Only `from host` admits it: a prefix that holds an address of the host admits no peer of the host.
- For UDP, `from host` admits a datagram only when it arrived by the loopback interface, as each datagram of the host to itself does, also to an outside address of the host. Another machine can write an address of the host as its source. The kernel drops such a datagram at the claimed port, and no fact says so. The filter behind this holds the addresses that the host has at the start of the run, 256 of each family at most. A peer on the host with an address that the host got later is refused, with the `why` `late-address`: it reaches the task at `127.0.0.1` or `::1`. An address that the host has lost since the start admits no peer from outside.
- Two UDP peers on the host with one source port, such as `127.0.0.1:6000` and `127.0.0.2:6000`, would show as one. The opener refuses the second while the flow of the first lives.
- The task listens on `0.0.0.0`, or on `[::]` for peers with an IPv6 address. A task that does not listen resets the peer.
- For `in udp`, each peer is a flow, with the limits of a flow. Answers leave the host from the claimed port. A datagram of the task's own from the claimed port, to a peer that `out udp` permits, leaves from the claimed port too.
- The claimed UDP socket and the sockets of its flows share the port by `SO_REUSEPORT`, which the opener sets after the bind. A program of the same user of the host that sets the option can bind the port too. A second `sealab-tether up` does not set it, and fails.

## The facts

- With `--facts FILE`, the facts go to the file, one line of JSON each. Without it, `sealab-tether` writes no fact.
- A program that reads the file while `sealab-tether` writes can meet the first part of a line. A line is whole when its line end is there.
- An `open`, a `close` and a `refuse` have `dir` (`out`, `in`) and `proto` (`tcp`, `tls`, `udp`). An `open` names the allowance that permits it. A `close` counts the bytes each way.
- A packet that the island's table refuses gives a `refuse` with `"by":"table"`: `{"t":…,"ev":"refuse","dir":"out","proto":"tcp","addr":"1.1.1.1","port":22,"why":"no-allowance","by":"table"}`. Its `proto` is `tcp`, `udp` or `other`. A fact with `other` has no `port`: a ping, another protocol, or a packet whose port stands behind its first 64 bytes. A packet of the kernel's own gives no fact.
- The island gives a ping socket to a process of group 0, as podman's default does in a container's own network. The table refuses the echo request, so a ping fails with "operation not permitted" and leaves a fact.
- The table logs 200 refused packets at once, and 100 more in each second. It rejects each packet over that, and counts none. For protocols other than TCP and UDP, a peer can use that number up: the kernel answers a datagram to a claimed port where no program listens, and the table takes the answer as such a packet. The task's rate of refusals below holds for what the table logs.
- A `refuse` has a `why`. Beside those of a decision: `full` (the bound), `peer-address` (a peer whose address the island cannot take, or a UDP peer with source port 0, to which no answer can go), `no-socket` (no socket for the flow or for the peer), `no-flow` (a datagram at a port of the task's flows from a stranger), `peer-taken` (a UDP peer on the host with the source port of another whose flow lives), `late-address` (a UDP peer on the host with an address that the host got after the start of the run).
- A fact has `ev`: `open`, `close`, `refuse`, `resolve` (a lookup of type A or AAAA for a name that the set permits), `refuse-name` (a lookup that it refused) or `left-out` (a count of the facts of lookups or of UDP flows that a rate left out).
- Refusals (`refuse` and `refuse-name`) have a rate for each direction, and lookups (`resolve`) have a rate of their own: each is 50 at once, then 10 each second. A `refuse` with `dir` `in` is a peer's. A `refuse` with `dir` `out` and each `refuse-name` are the task's. A peer that the set refuses takes nothing from the rate of the task's own refusals. A UDP peer that the set admits can: when the task answers a peer whose flow has ended, the answer is a new flow of the task, and its refusal has `dir` `out`. A fact `"ev":"refuse","dir":"in","why":"left-out","count":N` counts the refusals of that `dir` that the rate left out, and a fact `"ev":"left-out","of":"resolve","count":N` counts the lookups. A task makes a refusal or a lookup with one packet, and a peer makes a refusal with one packet. Neither count has a `proto`, and the count of lookups has no `dir`.
- Three answers leave no fact and no count: a lookup of another type for a name that the set permits, a lookup above the bound of 256 that wait, and an outbound TCP connection above the bound of connections.
- A count waits in the opener until the next fact, or until its end. A count is lost when the opener is killed or when the file takes no write. Lookups and refusals that are under way when the task ends can be in no count.
- The `open` and the `close` of a UDP flow have a rate of their own for each `dir`: 100 at once, then 20 each second, for `in` and for `out`. A flow costs one datagram, and an outside peer sends that under any source. Peers take nothing from the rate of the task's own flows. A fact `"ev":"left-out","dir":"in","proto":"udp","count":N` counts the opens and closes of that `dir` that the rate left out, so an `open` may stand without its `close`, and a `close` without its `open`. The `open` and the `close` of a TCP connection have no rate: each costs a real connection.
- Above the rate, the facts count the flows of a task and do not name them. Under a wide allowance, such as `out udp to public:1-65535`, a task empties the rate with cheap flows, and no fact then names the destination of its next flow. An allowance that names its destinations keeps the record whole: each flow that the facts count goes to one of the destinations that the set names.
- `sealab-tether` sets no bound on the size of the file: the supervisor owns the file.

## The processes

`sealab-tether up` starts four processes, each as this binary again.

| Process | Does | Holds after its confinement |
|---|---|---|
| gate | takes what the island's kernel hands over; reads a ClientHello, DNS questions, and the headers of each packet that the table refused | `CAP_NET_ADMIN` in the island; sockets of the island alone; the socket of the table's log |
| opener | decides each opening and connects it; accepts the peers of a claimed port; writes the facts | TCP to the ports of the set, and no TCP bind; the claimed sockets; no socket of an opening that moves |
| mover | copies the bytes of each connection and the datagrams of each flow | the pairs of sockets that the opener passes; it makes no socket and names no address |
| resolver | asks the host's nameservers | for each question, one socket to a nameserver, which the opener made |

Each process confines itself after its setup and before it reads its first input:

- no new privileges, no dump, and no capability but the gate's;
- Landlock, ABI 6 or later: no file opens, no signal and no abstract unix socket leaves the process, and TCP connects to the stated ports alone;
- a seccomp allow list. Each other call kills the process, and the kernel logs the kill: look for `type=SECCOMP` in the audit log, or for `audit:` in `dmesg`, with the number of the call.

Each process starts with an empty environment. The gate alone gets `PATH`, for `ip` and `nft`.
A process list shows one short row for each process of the tether, in the place of its arguments.
The first argument of the process ends at the first space of the row, and the rest of the row is the second argument.
So the first argument holds no `/`, and a tool that shows what follows its last `/`, such as `htop`, shows the whole row.
The kernel's name of each of these processes, in `/proc/PID/comm`, is `sealab-tether`.
A supervisor says in the variable `SEALAB_TETHER_FOR`, of the seat or of `up`, what the island serves.
With the text `sealab/arb driver` and one rule, the rows are these:

```
sealab-tether sealab/arb driver
sealab-tether sealab/arb driver: network: out tls to index.crates.io:443
sealab-tether sealab/arb driver: gate
sealab-tether sealab/arb driver: opener
sealab-tether sealab/arb driver: resolver
sealab-tether sealab/arb driver: mover
```

The first is that of the seat, the process that podman starts as its monitor, and the second is that of `up`, which alone shows the rules.
With no text, the seat's row is `sealab-tether`, and each other row is `sealab-tether: PART`, such as `sealab-tether: gate`.
A text that is not printable ASCII of at most 128 bytes is left out.
A row that is longer than the arguments of its process is cut to them.
A row is for a reader, and `/proc/PID/exe` still names the binary.
Standard input and standard output of each process are `/dev/null`, and standard error is a pipe to `sealab-tether`.
`sealab-tether` copies each line of that pipe to its own standard error, with `sealab-tether NAME: ` before it and each byte outside printable ASCII as `\xNN`. It copies at most 512 bytes of a line and 100 lines of a process, and writes how many it left out.
No process holds a descriptor of the caller but the file of `--facts` and the claimed sockets, which the opener holds.

The descriptors that a process holds after its confinement, by kind:

| Process | Kinds | What they are |
|---|---|---|
| gate | `null`, `pipe`, `unix`, `netlink`, `tcp`, `udp` | the socket of records to the opener; the socket of the table's log; the island's two TCP listeners and two UDP sockets; the accepted socket of a connection, until the opener's word; the socket of a flow or of a peer, until it passes |
| opener | `null`, `pipe`, `unix`, `netlink`, `file`, `tcp`, `udp` | the sockets of records to the gate, the mover and the resolver; the netlink socket of routes; the file of `--facts`; the claimed sockets; one UDP socket for each port of the task's flows; the sockets of an opening, until they pass to the mover |
| mover | `null`, `pipe`, `unix`, `tcp`, `udp` | the socket of records to the opener; the two sockets of each connection and of each flow |
| resolver | `null`, `pipe`, `unix`, `udp` | the socket of records to the opener; the socket of a question, until its answer |

`null` is `/dev/null`: descriptors 0 and 1, and the opener's place for facts without `--facts`. `pipe` is descriptor 2 alone. `tests/host/slice3.sh` lists each descriptor of each process, and fails on a kind that this table does not name.

The filter of a process permits `socket` for TCP and UDP of IPv4 and IPv6 alone, in the gate and the opener; the mover and the resolver make no socket.
It permits `setsockopt` for these options alone:

| Process | Options |
|---|---|
| gate | `SO_REUSEADDR`, `IP_TRANSPARENT`, `IPV6_TRANSPARENT`, `SO_ATTACH_FILTER`, `SO_RCVTIMEO`, `SO_SNDTIMEO`, `TCP_NODELAY`, `SO_LINGER` |
| opener | `SO_REUSEPORT`, `IPV6_V6ONLY`, `SO_ATTACH_FILTER`, `SO_SNDTIMEO`, `SO_RCVTIMEO`, `SO_OOBINLINE`, `TCP_NODELAY`, `TCP_USER_TIMEOUT`, `SO_LINGER` |
| mover | `SO_LINGER` |
| resolver | `SO_RCVTIMEO` |

It permits a send with the flags that the process uses, and with no other: `MSG_NOSIGNAL`, with `MSG_DONTWAIT` in the opener and the mover, and no flag in the gate's `sendto`. So no send connects a socket with `MSG_FASTOPEN`.
The gate's filter has one `fcntl`: a second descriptor of an accepted socket, which passes to the opener.

The gate reads the log of the island's table from a socket of `NETLINK_NETFILTER`, which it opens before its confinement. Its seccomp list permits no socket of netlink after that.
A captured gate can write to the held socket. It holds `CAP_NET_ADMIN` in the island, so it can change the island's table: it can end the refusals, the hand-over, and the last chain's drop, and it reaches the kernel's code for netfilter over netlink.
The island has no interface to the outside, so no packet leaves by that. A captured gate could already drop or answer each packet of the task.

A step that fails ends the process and the run, with the step and the kernel's error.
A kernel with no Landlock, or with an ABI below 6, runs no task.

The feature `misbehave` builds a binary whose processes attempt, on purpose, what a captured process would: see `src/misbehave.rs`.
No release build has the feature.

The opener asks the host's kernel for its route to each address, with the protocol and the port of the opening, over one netlink socket that it holds from its start. It asks for routes alone. The kernel also lists the host's links, addresses, neighbours and rules on such a socket, and a captured opener reads them.

A task reaches the host's loopback under `out tcp to host:PORT` or `out udp to host:PORT`. It dials `host.sealab.internal`, `10.255.255.1` or `[fd00:7261::1]`.

The host must hold `ip` and `nft`.

## Tests

- `cargo test` runs everything that needs no island. It starts the opener, the mover, the resolver and the seat as confined processes, and runs the gate's code under the gate's filter. It needs a kernel with seccomp and Landlock ABI 6.
  The tests of the seat play podman, systemd and the runtime, and put a script in the place of `up` by the variable `SEALAB_TETHER_TEST_UP`, which is for them alone.
  A release build does not read that variable, and `cargo test --release` leaves out the tests that need it.
- `cargo test --features misbehave` adds the attempts of a captured opener, mover and resolver.
- `cargo test --release --test confined the_cost -- --ignored --nocapture` measures 2,000 short connections through the confined opener and mover.
- The scripts below `tests/host/` run on a host with podman.
  `tests/host/run.sh` starts each of their containers: it starts `sealab-tether up`, waits for `ready`, runs podman with what the container must be, and ends both.
  It is for these scripts and the walk alone, and checks no option of its caller.
- `tests/host/up.sh TETHER IMAGE` holds `sealab-tether up` itself: a `PATH` that it refuses; the end at each of the four signals, at a signal to its process group, and at the kill of each of its processes, with no `PATH`, no claimed port and no process left; the same with a standard error that nobody reads; a signal while standard output is a full pipe, and a reader of that pipe that comes late; a signal at 20 moments of a start; a port in use, and a second `sealab-tether up` at the `PATH` of a living one, whose container still fetches; `READY=1` at both kinds of socket; the first connection of a container that starts after `ready`; and a `SIGKILL` under a container that lives on, which then has no way out.
- `tests/host/slice1.sh TETHER IMAGE` holds steps 1, 2 and 3 of "Done" in RFC 0001.
- `tests/host/slice3.sh TETHER TETHER_MISBEHAVE IMAGE` runs `slice1.sh`, and holds step 8: the mover, the confinement and the descriptors of each process, and the build that misbehaves. `TETHER_MISBEHAVE` is a binary of `cargo build --release --features misbehave`, from a target directory of its own.
- `tests/host/slice26.sh TETHER IMAGE` runs alone, and holds step 7 and the profile: one fact for a refused TCP port, a refused UDP port and a ping; the rate of the facts under 1,000 refused connections; and, in a task, the socket families, `unshare(CLONE_NEWUSER)`, `io_uring_setup` and a fetch.
- `tests/host/slice45.sh TETHER IMAGE [TETHER_MISBEHAVE]` runs `slice1.sh`, or `slice3.sh` with the third argument, and holds steps 4 and 5: UDP out, the claim of a port, peers from the host, and 500 flows beside 200 inbound connections. It also makes 2,000 connections one after the other, starts a task that then fetches a page and resolves a name beside one that holds descriptors in flight up to its limit, and notes whether a third container starts beside the full one.
- `tests/host/slice7.sh TETHER IMAGE` runs alone, and holds what the others leave out: a stranger that floods a claimed UDP port while flows start; `keyctl`, and the protocols and the types of a socket; the size of the facts of 3,000 flows; the fact of a flow of the task after 300 flows of peers; the bound of peers; the host at its own outside addresses, and two host peers with one source port.
- `tests/vm/two-machines.nix` boots two machines of NixOS and holds what `from` admits when the peer is another machine: a prefix, `public` and `host`, over TCP and UDP, IPv4 and IPv6; a datagram that names the host's own address as its source; and 300 connections at once. `nix build ..#checks.x86_64-linux.sealab-tether-two-machines` in `tether/` runs it, and needs KVM and about two minutes. No container stands in it: the task runs in the island by `nsenter`.

## The walk

`demo/walk.sh TETHER IMAGE [STEP...]` walks lines 1 to 8 of "Done" in RFC 0001 on a host with rootless podman.
IMAGE holds `sh`, `curl` and `python3`.
The script shows each command before it runs it, and says after it whether the outcome is the one that the line states.
Step 8 needs `TETHER_MISBEHAVE`, a build with the feature `misbehave`.
