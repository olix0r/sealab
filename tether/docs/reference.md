# sealab-tether: reference

This document describes what the program does, part by part, for anyone who operates it carefully or modifies it.
`README.md` covers the first run.
The RFCs in `rfcs/` describe the problem, the mechanism, and the language.
A task is the container that a supervisor starts behind `sealab-tether up`.
The task's namespace is the network namespace that the container joins.
The tether's namespace is the network namespace of the gate, and the pair is the veth pair that joins the two; see "The two namespaces".
A run is the lifetime of one `sealab-tether up` invocation.

## The commands

sealab-tether enforces every form of the language: `out tcp`, `out tls`, and `out udp` to a name or a place, and `in tcp` and `in udp`.
It answers Domain Name System (DNS) queries.
It reads and compares the full language.

```
sealab-tether check [--allow A]...
sealab-tether within [--set A]... [--of B]...
sealab-tether ranges
sealab-tether up [--allow A]... [--facts FILE] --at PATH
```

- Each option specifies a set of allowances separated by semicolons.
  A trailing semicolon is optional.
  Whitespace, including line breaks, is allowed before and after each allowance.
  An empty string represents the empty set.
  Input outside the two forms prints one line to standard error and exits with status 2.
  That line identifies the allowance and shows valid text when `sealab-tether` knows it.
- `check` prints the normalized text of the set on one line, with `; ` between allowances.
  For each outbound allowance targeting only port 53, `check` also prints a warning to standard error, because no allowance opens port 53, and still exits with status 0.
  That allowance still counts for DNS lookups: `out udp to public:53` permits every lookup, as every allowance to `public` does.
  `up` does not print this warning.
- `within` exits with status 0 when set A is within set B.
  Otherwise, it exits with status 1 and names the first allowance in A that is not within any allowance in B.
- `ranges` prints the ranges that `public` excludes.
- The seat is the mode in which `sealab-tether` runs as the monitor for podman, invoked with arguments other than the commands above; see "What the seat does".
- `up` makes the task's namespace, starts the processes that serve it, and stays until it is stopped.
  It exits with status 2 if it rejects the command or allowance set, and with status 3 if startup fails or a sealab-tether process ends; see "What `up` does".

## What the seat does

podman leaves one monitor process beside each container, and `podman --conmon PATH` selects the program for that role.
`sealab-tether` takes that role, called the seat, so `conmon` does not run.
For a task with no network, `sealab-tether` is the only process beside the container.
For a task with a network, `up` and its four processes run below the seat.

```
podman --conmon /path/to/sealab-tether run --detach --cgroups=split --sdnotify=ignore --log-driver=passthrough --conmon-pidfile FILE …
```

`sealab-tether --version` prints two lines, `conmon version 2.1.13` and `serve: SEALAB_TETHER_SERVE`.
It is believed that podman asks its monitor for its version, rejects any monitor that omits the first line, and reads no further.
`sealab host install` checks for the second line: `conmon` does not print it, and neither does a `sealab-tether` that does not serve connections for attached tasks.
podman starts `sealab-tether --api-version 1 -c ID -r RUNTIME -b BUNDLE -p CONTAINER_PIDFILE --exit-dir DIR --conmon-pidfile FILE …` with two pipes whose file descriptor numbers are in `_OCI_STARTPIPE` and `_OCI_SYNCPIPE`.
`sealab-tether` runs as the seat when its first argument is `--api-version`.
It recognizes which `conmon` 2.1.13 options take a value, including the `--name=VALUE` form.
It uses the options listed above along with `--runtime-arg` and `-s`, and ignores all other arguments.
It exits with status 2 and prints one error line if `--api-version` is not 1, if `--exec-process-spec` is passed (because it does not monitor `podman exec`), or if any of the required options above is missing.
It also exits with status 2 and one line if either pipe variable does not contain the number of an open file descriptor greater than 2, or if both contain the same number.
The same validation applies to `SEALAB_TETHER_SERVE` when set, and its descriptor number must differ from both pipe numbers.

The caller passes the remaining configuration in environment variables, which podman forwards to the tether but not to the task.

| Variable | Value |
|---|---|
| `SEALAB_TETHER_STDOUT`, `SEALAB_TETHER_STDOUT_KEEP` | the standard output file and its bound; see "The files of the seat" |
| `SEALAB_TETHER_STDERR`, `SEALAB_TETHER_STDERR_KEEP` | the standard error file and its bound; see "The files of the seat" |
| `SEALAB_TETHER_NOTIFY` | the unit's notify socket: a path, or an abstract name after `@` |
| `SEALAB_TETHER_ALLOW` | the allowance text accepted by `up --allow` |
| `SEALAB_TETHER_AT` | the network file |
| `SEALAB_TETHER_FACTS`, `SEALAB_TETHER_FACTS_KEEP` | the facts file and its bound, following the same rules as the standard error file |
| `SEALAB_TETHER_SERVE` | the file descriptor number of the task's listening `SOCK_SEQPACKET` socket, inherited by the tether; see "The connection of an attached task" |
| `SEALAB_TETHER_TASK` | the ID of a served task, 1 to 32 characters from `[a-z0-9]` |
| `SEALAB_TETHER_FOR` | what the tether serves, shown in process listings; see "The processes" |

The first three rows are required.
A bound is a whole number of bytes from 4096 to 1073741824.
The network variables, from `SEALAB_TETHER_ALLOW` to `SEALAB_TETHER_FACTS_KEEP`, must be set all together for a task with a network, or omitted altogether.
`SEALAB_TETHER_SERVE` must be set together with `SEALAB_TETHER_TASK`, and only for an attached task.
A task without `SEALAB_TETHER_SERVE` is not attached, so its streams go only to its files.
Each file must exist before startup; the tether does not create any of them.
The standard output and facts files start empty.
The standard error file may already contain bytes, and other writers append to it.

The tether writes its own messages to standard error as lines starting with `sealab: `.
The caller sets the tether's standard error to the task's standard error file, opened for appending.
As a result, messages from the tether and from `up` appear in that file alongside the task's output, and the file's size includes all of them.

Startup sequence:

1. The tether reads one byte from the start pipe.
2. It forks.
   The parent process exits with status 0.
   The child continues in a new session as a child subreaper and blocks its signals.
3. It writes its process ID (PID) to the `--conmon-pidfile` file.
4. It reads the environment variables, opens the files, and removes any `DIR/.ID` file left in the `--exit-dir` directory by an earlier exit.
   If `SEALAB_TETHER_SERVE` is set, it accepts the caller's connection from the delivery on that socket.
5. If the task has a network, the tether starts itself as `up --allow TEXT --facts /dev/stdout --at FILE`, with a pipe for standard output and its own standard error as standard error, and waits for the line `ready`.
   If `up` exits or closes standard output before printing that line, startup fails.
6. It runs `RUNTIME [--systemd-cgroup, with -s] RUNTIME-ARG… create --bundle BUNDLE --pid-file CONTAINER_PIDFILE ID` with its own standard input and two pipes for standard output and standard error.
   An attached task receives a third pipe for standard input instead of the tether's standard input.
7. It reads the task's PID from CONTAINER_PIDFILE.
   It then sends `MAINPID=PID` (with its own PID) and `READY=1` in one datagram to the notify socket, and waits on a barrier, as `sd_notify_barrier` does, until systemd receives that datagram.
8. It writes `{"data": PID}` (with the task's PID) followed by a newline to the sync pipe.
   podman then starts the task.
9. It confines itself.
   It does not start any program after step 6.

In step 4, waiting for the delivery times out after 10 seconds and fails startup.
In step 5, `up` enforces its own timeout on its processes; see "What `up` does".
The tether does not set any other per-step timeout during startup; the unit's start timeout bounds the entire sequence.
If any step from 3 to 8 fails, startup aborts: the tether writes a single error line to standard error, writes `{"data": -1, "message": TEXT}` to the sync pipe, and exits with status 1.
TEXT is the text of that error line after `sealab: `.
When the runtime fails, TEXT ends with at most the last 4096 bytes that the runtime wrote to its standard error.
It is believed that podman derives its own status from that message.
If the task has a network, a failed start also sends SIGTERM to `up` without waiting for `up` to exit.

The facts file receives every byte of `up`'s standard output, including the `ready` line, and keeps the end of the stream.

While the task runs, the tether forwards SIGTERM to the task once, even if SIGTERM arrived during startup.
If `up` exits before the task does, the tether writes `sealab: the network of this task ended, so the task ends` to standard error and kills itself with SIGKILL.

Shutdown sequence, once the task's first process exits:

1. The tether drains both output pipes of the task within 2 seconds.
   Time spent waiting for a full caller receiver does not count toward this limit; see "The connection of an attached task".
2. If the task has a network, the tether sends SIGTERM to `up` and drains the facts stream within 5 seconds.
3. It frees blocks in the standard error file that exceed its bound, because other writers append to that file.
4. It writes the exit status as decimal text to `DIR/ID` inside `--exit-dir` by a rename that replaces any existing file of that name, and then exits with that status.

The status is N if the task exited with code N, or 128 + S if signal S ended the task.
If a pipe or the facts stream does not end within its timeout, or if a wait fails, the tether treats this as a fault, writes the reason to standard error, and kills itself with SIGKILL.
The tether does not run any podman command on exit.

Because the tether reads bytes chosen by the task, it confines itself in step 9 of startup once podman has the task.
It applies the same confinement as the processes of `up` (see "The processes"), with no TCP ports allowed and two differences.
Its Landlock domain does not scope signals, because the task runs outside that domain.
Its seccomp allow list permits `read`, `write`, `close`, `lseek`, `fallocate` for freeing blocks, `ftruncate`, `poll`, `wait4`, memory and clock system calls, exit calls, and the operations listed below.
On a kernel that does not support this confinement, startup fails before the runtime runs.
The tether retains `CAP_KILL` when it has it, because the task may run as another user in podman's user namespace.
Landlock allows the tether to write, create, and remove files only below the `--exit-dir` directory.
The seccomp allow list also permits `openat` (to create a file) and `renameat2`, both only in that directory.
It permits `kill` for sending SIGTERM to the task and to `up`, and SIGKILL to the tether itself.
For an attached task, it also permits sending SIGKILL to the task.
The caller's connection is already open before confinement and requires no additional permissions.
The tether accepts the delivery, and closes both the delivery and the listening socket, before confining itself.

### The files of the seat

- The standard output file keeps the first bytes of the stream, up to its bound rounded up to a whole filesystem block.
  After that point, it does not store additional bytes, while its file size equals the total number of bytes the tether read.
  As a result, the kept bytes end at the first hole.
- The standard error file keeps the last bytes of the stream, up to its bound.
  Its file size equals the total number of bytes it accepted.
  Once the tether can free 64 KiB or more, it frees earlier whole blocks while preserving the file size (`fallocate` with `FALLOC_FL_PUNCH_HOLE`).
  As a result, the stored data uses at most the bound plus 64 KiB and one filesystem block, and `lseek` with `SEEK_DATA` from offset 0 returns the first byte of data.
- If a write fails, such as on a full disk, the tether drops those bytes, logs the error once to standard error, and continues reading.
  The standard output file then does not store further bytes, and its size remains the count of bytes actually written, so a reader never sees bytes the task did not print.
  The task runs on, and at its end the cut standard output file is a fault: the tether logs `the result is cut: a write of it failed`, writes no status, and kills itself with SIGKILL, so that no reader takes the file for a whole result.
  The standard error file retries writing with subsequent bytes.
- If freeing blocks fails, the tether logs the error once.
  It then stops appending once the file contains twice the bound of data, and retries freeing blocks as the stream continues.

### The connection of an attached task

When `SEALAB_TETHER_SERVE` is set, the tether acts as the server for the task's connection under `sealab.olix0r.net/connect/v1`.
The caller is the client of that connection.
The Runner binds the socket, listens on it, and passes it to the tether; the tether does not bind any socket.

1. The tether accepts a delivery and reads its `CONNECT` message, which passes the caller's connection as its sole file descriptor.
2. If a delivery's message is not `CONNECT`, the tether closes that delivery and accepts the next one.
   If `name` is not `task` or `rest` is not `/Run`, the tether replies with `REFUSE` and `not_found`.
   It keeps the caller's connection until that delivery ends, or for 2 seconds at most, and then accepts the next delivery (`docs/reference/connect.md`, "The server's side").
3. It replies with `ACCEPT` for frames, using the ID from `SEALAB_TETHER_TASK`.
4. It waits for `SWITCHED`.
   If the delivery closes before `SWITCHED` arrives, startup fails and the caller's connection closes without sending any bytes.
5. It closes both the delivery and the listening socket.

Waiting for the delivery and for `SWITCHED` has a combined timeout of 10 seconds.
The tether sends every byte of both output streams over the connection and forwards incoming input to the task.

The caller's connection carries frames in the same format as `/sys/task/Run`: a 1-byte kind, a 4-byte big-endian length, and the payload.

| Kind | From | Payload |
|---|---|---|
| 1 | the tether | bytes of standard output, at most 64 KiB; empty when this stream ends |
| 2 | the tether | bytes of standard error, at most 64 KiB; empty when this stream ends |
| 3 | the tether | the JSON object `{"state":STATE,"exit_code":N}`: STATE is `stopped` if the tether received SIGTERM; otherwise `exited` when N is 0 and `failed` for any other N. After a failed start, `{"state":"failed"}` |
| 0 | the caller | ignored: the tether skips the frame |
| 4 | the tether | `{"code":"internal","message":TEXT}`, indicating a tether fault |
| 5 | the caller | bytes of standard input, at most 1 MiB; empty at the end of input |

Stream behavior:

- The tether writes each chunk of a stream to its file before sending it on the connection.
  The relative order between the two streams is the order in which the tether reads them.
- While the caller's receiver is full, the tether stops reading from both pipes, so the task blocks on writes as it would with a regular pipe.
  The tether does not block in a send call, so it continues to handle signals and detect when the connection closes.
- If a task does not read its standard input, it blocks the tether from reading further incoming frames, without blocking output.
- When the tether receives an empty kind 5 frame, it closes the task's standard input.
  If the task has already closed its standard input, the tether drops incoming input frames.
- If a task closes both output streams and keeps running, the tether sends both empty stream frames immediately and keeps the connection open until the task exits.

Connection termination:

- When the task exits, the tether sends all buffered output, both empty stream frames, and the kind 3 status frame, and then exits.
  It waits indefinitely if the receiver is full.
- A SIGTERM to the tether stops the task: the tether forwards SIGTERM to the task, continues sending output, and reports the state as `stopped`.
  From 2 seconds after the task exits, the tether drops the connection along with any data that the receiver has not taken.
- The connection can end before the task exits: the caller may close the connection or its write side, a send may fail, or an incoming frame may be invalid (a kind other than 0 or 5, or a length above 1 MiB).
  In that case, the tether drops unsent frames and continues writing task output to the two files; this is not a fault.
  The tether sends SIGTERM to the task once, and sends SIGKILL if the task is still running 10 seconds later, because PID 1 in a task ignores SIGTERM unless it installs a handler.
  When sending that SIGTERM, the tether writes `sealab: the call ended; the task is stopped` to standard error, unless the tether also received SIGTERM to stop the task.
  The task's standard input remains open unless an empty kind 5 frame already arrived, because closing it would signal to the task that its input was complete.
- After a failed start, the tether sends whatever bytes the pipes contained.
  If the caller has not received any standard error bytes, the tether sends up to the last 64 KiB of the standard error file.
  Both empty stream frames and the status frame follow.
- During a failed start, each wait for the receiver to accept buffered data times out after 2 seconds, even if the receiver reads some bytes during that time.
  The tether then drops the connection without sending a status frame, and startup fails as usual.
- If a tether fault occurs while the task is running, the tether sends a kind 4 frame and then kills itself.
  If the receiver is still behind after waiting 2 seconds, the tether does not send the kind 4 frame and abruptly closes the connection.
- A failed start or a fault can end the connection at any point in the frame stream.
  Both empty stream frames may arrive before the connection ends; they indicate only that both streams ended, not that the task started or finished successfully.

## What `up` does

`sealab-tether up` makes the task's namespace, binds it to `PATH`, and stays in the foreground while it serves that namespace.
The gate, one of its four processes, makes the tether's namespace and the pair; see "The two namespaces".
No file names the tether's namespace, and it lives as long as the gate.
It does not start a container or a container runtime.
A supervisor starts `sealab-tether up`, passes `PATH` to a container as its network namespace, and stops the container when `sealab-tether up` exits.

- `sealab-tether up` must run as root inside a user namespace whose root maps to an unprivileged user in the parent namespace, such as via `podman unshare sealab-tether up …`.
  Otherwise, it exits with status 2 and prints one explanatory line.
  When invoked by the seat, it runs as a child process inside the user namespace that podman created for itself.
  It checks `/proc/self/uid_map` and refuses to run if UID 0 maps to UID 0 in the parent namespace.
  This blocks both the host's initial user namespace and a namespace created by the host's root with `unshare -Ur`.
- `--allow` specifies a set of allowances, and multiple `--allow` flags combine additively.
  Without any `--allow` flags, `sealab-tether up` does not open any connections or flows.
  `--facts FILE` sets the facts output file; see "The facts".
  If the facts file is a FIFO with no reader, startup fails immediately because `sealab-tether up` does not wait for a reader.
- `sealab-tether up` reads `/etc/resolv.conf` once at startup.
  Later changes to `/etc/resolv.conf` have no effect on the run.
  Startup fails with status 3 if `/etc/resolv.conf` does not list at least one nameserver reachable through a host route, even when the allowance set requires no DNS lookups.
  Scoped addresses, such as `fe80::1%eth0`, do not count.
- `--at PATH` specifies the file of the task's namespace.
  The path must be absolute, and its parent directory must exist.
  The mount at `PATH` exists in `sealab-tether up`'s mount namespace, which is podman's mount namespace under `podman unshare`.
  The host sees an empty file there.
- If `PATH` already exists, `sealab-tether up` replaces it only if it is a network namespace mount or an empty regular file owned by the same user.
  It refuses anything else, including a symbolic link, exits with status 3, and leaves it unchanged.
- Only one running `sealab-tether up` can use a given `PATH` at a time.
  Before modifying `PATH`, `sealab-tether up` locks `PATH.lock` and holds that lock until `PATH` is removed.
  If another process holds the lock, `sealab-tether up` prints one line, exits with status 3, and changes nothing.
  On exit, it removes the lock file while still holding the lock.
  After a `SIGKILL`, the unlocked file remains, and the next `sealab-tether up` reuses it.
  `PATH.lock` must be an empty regular file owned by the user running `sealab-tether up`; anything else is left untouched and rejected with status 3.
  Consequently, `PATH` cannot end in `.lock`; that command is rejected with status 2.
- `sealab-tether up` claims the ports required by the allowance set first, then clears `PATH`, and then starts its four processes.
  If a port is already in use, startup fails before `PATH` is touched, leaving whatever exists at `PATH` intact.
  The four processes must report ready within 10 seconds, or startup fails.
  On startup failure, `sealab-tether up` prints one line to standard error, exits with status 3, and does not leave behind the task's namespace at `PATH`, a lock, claimed ports, or running processes.
  Any final output from a failing process appears before that error line.
- Once all four processes are confined and the task's namespace is bound to `PATH`, `sealab-tether up` sends `READY=1` to the socket named by `NOTIFY_SOCKET` (if set) and then writes `ready` to standard output.
  `NOTIFY_SOCKET` must be an absolute path, or an abstract name after `@`.
  If sending either notification fails, startup fails; `NOTIFY_SOCKET` has 5 seconds to accept the message.
  Writing `ready` waits indefinitely for a reader, even on a pipe with `O_NONBLOCK`, so a late reader still receives the full line.
  `sealab-tether up` serves the task's namespace during that wait, and signals or process exits stop it as usual.
  `sealab-tether up` does not write any other lines to standard output.
- `SIGTERM`, `SIGINT`, `SIGQUIT`, and `SIGHUP` stop `sealab-tether up` with exit status 0, even during startup or when the caller ignores those signals.
  It stops its four processes, releases the claimed ports, and removes `PATH` and its lock file.
  Sending one of those signals to the entire process group behaves the same way: the four processes block those signals, and `sealab-tether up` stops them.
- If one of the four processes exits on its own, `sealab-tether up` stops the others in the same way, prints a line naming the failed process, and exits with status 3.
- On failure, `sealab-tether up` writes the reason to standard error after stopping its processes, releasing its ports, and removing `PATH`.
  It waits at most 1 second to write final output from its processes, and at most 1 second to write the reason.
  A caller that never reads standard error does not keep any process, port, or path alive, and loses those lines.
- `sealab-tether up` does not monitor its parent process.
  Because `podman unshare` does not forward signals, a supervisor must signal the `sealab-tether up` process directly.
- If `sealab-tether up` is killed with `SIGKILL`, the kernel kills its four processes and releases the claimed ports.
  The tether's namespace ends with the gate, and the task's end of the pair ends with it.
  The container then has no network path out.
  The file at `PATH` remains, and a later `sealab-tether up` using the same `PATH` replaces it.

## What the container must be

sealab-tether does not see or validate the container.
The two namespaces isolate only a container that has no way around them, so the supervisor must enforce the following requirements.
The table is in the tether's namespace, which the container is not in, so no capability of the container reaches it.
Each requirement closes a way beside the two namespaces.
`examples/podman/README.md` lists these requirements as podman options and explains each one.

- The task's namespace is the container's only network, and `10.255.255.1` is its nameserver.
- The container has no DNS search domain and does not use the host's hosts file, because both name the host's network.
- The container is not privileged.
  `podman run --privileged` removes the seccomp profile and exposes host devices even when every capability is dropped (tested).
- The container shares the user namespace of `sealab-tether up` and has its own PID and IPC namespaces.
- The container lacks `NET_ADMIN`, `NET_RAW`, and `SYS_ADMIN`, and cannot gain capabilities (`no-new-privileges`).
  A container with `NET_ADMIN` and `NET_RAW` changes its own addresses and routes and writes any source address.
  None of that reaches the table, and the table drops a packet whose source is not the task's address.
  It is believed, and not tried, that a container with `NET_ADMIN` can also make and remove an interface in the tether's namespace; see "The two namespaces".
  The addresses and routes of such an interface come and go with it: when the container removes `eth0`, `task0` goes too, with its addresses and the routes to the task, and the container's own network ends.
  The container does not change the table, and a packet from an interface that it makes meets the same rules.
- The container must not receive any host socket, device, or directory other than what you explicitly grant, because each bypasses the table.
- The container uses a seccomp profile that meets the requirements in "The seccomp profile of a container".
- The container's open file descriptor limit is at most N, where N is one quarter of the hard limit of `sealab-tether up`.
  The kernel counts file descriptors in flight over Unix sockets per user and refuses to pass a socket once that count exceeds the sender's limit.
  Setting the container's limit to N prevents a single task from blocking socket passing between sealab-tether processes.
  Tasks running as the same user add up: if their combined in-flight descriptors exceed sealab-tether's own limit, openings and lookups fail for all of that user's tasks.
  Only assigning a separate UID to each task closes this gap.
- What sealab-tether guarantees: a running task keeps its openings and lookups even while another task of the same user has up to N descriptors in flight.
  Each sealab-tether process passes sockets under sealab-tether's own limit, which is at least four times N.
- What sealab-tether does not guarantee: starting a new container alongside a task that has N descriptors in flight.
  The container runtime passes a descriptor to the new container under that container's open file descriptor limit.
  When each task has limit N, the host user already has N descriptors in flight, and startup fails with `crun: sendmsg: Too many references`.
  This is a property of rootless podman running under a single user, with or without sealab-tether, and sealab-tether does not work around it.
  A task that was already running before the other filled its limit is not affected.
- It is up to the supervisor to add `host.sealab.internal` for the host's stand-in address to the container's hosts file.
- The container must stop when `sealab-tether up` exits, because without `sealab-tether up` it has no network path out.
  The supervisor must then remove the container and never restart it, because a restarted container would join whatever namespace is at `PATH` at that time, which may have different allowances.
  Therefore, do not use `--restart`, `--pod`, or an unmonitored `-d`.

## Examples

`$TASK` contains the podman options set in "A first run" of `README.md`.

A server on your machine that the container reaches as `host.sealab.internal`:

```
$ podman unshare sealab-tether up --allow "out tcp to host:8000" --at $XDG_RUNTIME_DIR/task
ready
```

```
$ python3 -m http.server 8000 --bind 127.0.0.1 &
$ podman run --rm $TASK docker.io/curlimages/curl -sS -o /dev/null -w '%{http_code}\n' http://host.sealab.internal:8000/
200
```

A server in the container that your machine reaches.
The command does not use `-p`, because the allowance exposes the port.

```
$ podman unshare sealab-tether up --allow "in tcp 8080 from host" --at $XDG_RUNTIME_DIR/task
ready
```

```
$ podman run --rm $TASK --entrypoint sh docker.io/curlimages/curl -c \
    "printf 'HTTP/1.0 200 OK\r\n\r\nhello from the container\n' | nc -l -p 8080" &
```

Wait until the container is listening, and then connect to it.
Connecting earlier results in a connection reset.

```
$ curl -sS http://127.0.0.1:8080/
hello from the container
```

`nc` also prints the `curl` request on the container's terminal.

Both examples use the same `PATH`.
Stop the first `sealab-tether up` with Ctrl-C before starting the next one.

## The bounds of a run

- No allowance opens TCP or UDP to port 53.
  The gate answers DNS over UDP.
  DNS over TCP is not implemented.
- A task can have at most 4,096 openings at one time across outbound connections, inbound connections, and UDP flows.
  Each process raises its soft open file descriptor limit to the hard limit.
  A hard limit below 8,512 lowers this bound, and the opener logs a message at startup when that happens.
- Peers can use at most half of that bound across all `in` allowances (2,048 connections and flows).
  The other half is reserved for the task.
  The task can use the entire bound, in which case every new peer is refused.
- At the bound, a new connection or flow from the task replaces the task's longest-idle flow, or is refused if none exists.
  It never replaces a peer's flow.
- While replaced flows end, up to 32 more openings can stand above the bound.
  When all 32 places are taken, the task gets a new place only within its own half: beyond it, a new connection of the task is reset at once.
  A new flow waits up to 200 ms for a place, and is then refused with `full`.
- At the peer bound or the overall bound, a new peer flow replaces the longest-idle peer flow, or is refused if none exists.
  It never replaces a task flow.
  A peer connection replaces nothing; it is reset.
  Each of these refusals of a peer or a flow records a fact with `why` set to `full`.
  A refused outbound TCP connection from the task does not record a fact.
  An idle peer connection has no time limit, so admitted peers can keep other peers out.
- The host user must have enough thread capacity for a run; see "The threads of each process".
- The gate's listener queues up to 4,096 connections waiting for `accept`.
  The gate passes the accepted socket to the opener along with its first record of the connection.
  The opener does not read any bytes from the socket and closes it if the connection is refused.
  The gate keeps its own descriptor for the socket to inspect a ClientHello and send a refusal alert, and closes it when notified by the opener.
- Under `out tls`, the first bytes of a connection must form a complete ClientHello containing at most one server name; otherwise, the connection is refused with `why` set to `no-hello`.
  An invalid server name, such as an address or a name ending with a dot, also triggers a refusal: RFC 6066 forbids these forms, and a server might interpret them as a different name.
  Clients strip trailing dots themselves, as `curl` does.
- A `tls` allowance to a name checks three things: the destination address came from a lookup of that name, the first bytes are a ClientHello, and the plain Server Name Indication (SNI) in that ClientHello matches the name.
  The `encrypted_client_hello` extension (ECH, 0xfe0d) does not change this: the gate reads only the plain server name, so the remote server can act on a name that sealab-tether cannot read.
  A `tls` allowance to a place, such as `out tls to public:443`, does not inspect the server name.
  A `tcp` allowance to a name, such as `out tcp to example.com:443`, checks only the destination address.
- A name-based allowance never guarantees which site answers.
  A server hosting multiple names can still be asked for a different name inside the connection via the HTTP `Host` header, which sealab-tether rules cannot inspect.
  The gate reads only the first ClientHello and ignores any second ClientHello following a HelloRetryRequest.
  `udp` to a name, which QUIC uses, checks only the destination address.

### The threads of each process

The maximum number of threads each process uses at one time, assuming the 4,096-opening bound:

| Process | Maximum threads | Breakdown |
|---|---|---|
| gate | 8,201 | 9 permanent threads: 1 reading opener records, 1 sending queued messages, 1 reading the table log, 2 accepting connections, 2 reading datagrams, 1 handling stray datagrams, and 1 sweeping. Up to 4,096 threads inspecting ClientHellos (at most 10 seconds each). Up to 4,096 threads connecting to the task for peers (at most 10 seconds each) |
| opener | 6,405, plus 1 per claimed socket | 5 permanent threads: 1 reading gate records, 1 reading mover records, 1 sending queued messages, 1 reading resolver answers, and 1 managing flows. Each claimed port has 1 socket per address family. A pool of up to 4,096 threads starting task connections and 256 handling DNS queries. Up to 2,048 threads starting peer connections |
| mover | 12,321 | 1 permanent thread. A pool with 2 threads per connection (8,192). 1 thread per flow (4,096), plus 32 extra for flows ending while replacements start |
| resolver | 1,025 | 1 permanent thread, plus up to 1,024 query threads (at most 2 seconds each) |
| `sealab-tether up` | 14 | 1 thread starting and stopping processes, and 1 handling signals. For each of the four processes: 1 waiting for exit, 1 copying final output, and 1 waiting for the startup report (which exits after startup). 1 additional thread writes `ready` after startup and exits once the caller reads the line |

- A pooled thread waits 2 seconds for another job before exiting.
  As a result, the mover can keep threads from 4,096 recently ended connections alongside threads for 4,096 newly started flows; 4,096 steady openings need at most 8,193 mover threads.
  The opener's thread pool behaves the same way.
- A finished thread still counts against limits briefly until the kernel finishes tearing it down.
- A lower opening bound caused by the file descriptor limit reduces every figure derived from 4,096 or 2,048 accordingly.
- The five maxima sum to 27,966, plus the claimed sockets.
  The host user's limits (`ulimit -u` and the slice's `TasksMax`) apply across all runs combined.
  If a thread cannot be created, the connection is reset, the flow ends, or the DNS query fails, while the run continues.
- Thread stack sizes are 64 KiB for mover threads, 128 KiB for ClientHello inspection, peer-to-task connections, and resolver queries, and 256 KiB for connection startup in the opener.

## The seccomp profile of a container

The two namespaces control only IP traffic.
Sockets of other address families bypass them: under podman's default profile, two containers with no network can exchange bytes over `AF_VSOCK`.

- `examples/podman/seccomp.json` supports x86_64 and aarch64.
  Podman loads only the section matching its host architecture.
  On other architectures, `clone` and `unshare` fail regardless of arguments, because the position of the `clone` flags argument varies by architecture and the rule permitting those two calls applies only to x86_64 and aarch64.
  As a result, programs on other architectures cannot create threads or user namespaces.
- Under this profile, `socket` and `socketpair` succeed only for `AF_UNIX`, `AF_INET`, `AF_INET6`, and `AF_NETLINK`, and fail with `EAFNOSUPPORT` for all other families.
  An `AF_INET` or `AF_INET6` socket must use protocol 0, 1 (ICMP), 6 (TCP), 17 (UDP), or 58 (ICMPv6); any other protocol, such as SCTP or MPTCP, fails with `EPROTONOSUPPORT`.
  With protocol 0, only `SOCK_STREAM` and `SOCK_DGRAM` succeed, and all other socket types fail with `EPROTONOSUPPORT`, because the kernel assigns SCTP to `SOCK_SEQPACKET`.
  One legacy form passes the profile: `AF_INET` with type `SOCK_PACKET` and protocol 1, 6, 17, or 58 requests a packet socket.
  The kernel refuses that call with `EPERM` for any container lacking `NET_RAW`, which the container must drop.
  `unshare` and `clone` with `CLONE_NEWUSER` fail with `EPERM`.
  `keyctl` fails with `EPERM`, because containers running under the same host user share that user's keyring and can exchange bytes through it.
  `add_key` and `request_key` fail with `ENOSYS`.
  `clone3`, `socketcall`, and the three `io_uring` system calls fail with `ENOSYS`.
  Any thread that makes a 32-bit system call is killed.
- This profile is podman's default profile for a container with no capabilities, modified as described above.
  Any system call that podman's default permits only with a capability fails with `EPERM` even if the container has that capability; for example, `chroot` fails even though podman grants `CAP_SYS_CHROOT` to every container.
- Any alternative seccomp profile must block what the two namespaces do not control:
  - every `socket` and `socketpair` call for any family outside the four listed above must fail, including family numbers above the highest one named in the profile;
  - `socketcall` must fail, and the profile must disallow 32-bit architectures, where a seccomp filter cannot inspect a socket's address family;
  - `io_uring_setup`, `io_uring_enter`, and `io_uring_register` must fail, because a ring can create sockets without seccomp inspection;
  - `unshare` and `clone` with `CLONE_NEWUSER` must fail, and `clone3` must fail because a seccomp filter cannot inspect its flags.
- A program that tries MPTCP first falls back to TCP on `EPROTONOSUPPORT`, as Go 1.27 does (tested).
- crun caches compiled seccomp filters under `$XDG_RUNTIME_DIR/crun`, and the cache key omits rule errno values (crun 1.21, tested).
  A profile that differs from an earlier one only in an errno fails calls with the earlier errno.
  The set of calls that fail does not change.
- `examples/podman/seccomp.json` is derived from `seccomp.json` in containers/common under the Apache License 2.0.
  `NOTICE` documents its origin and changes, and `LICENSE-APACHE` contains the license text.

## The two namespaces

Both namespaces belong to the user namespace of `sealab-tether up`, which is podman's.

- The task's namespace is the file at `PATH`.
  It holds `lo` and one end of the pair, `eth0`.
  `eth0` has the addresses `10.255.255.2/32` and `fd00:7261::2/128`, and the link-local address of IPv6 that the kernel gives.
  The namespace has a route to `10.255.255.1` and to `fd00:7261::1`, and a default route via those for each family that the host routes.
  `sealab-tether` adds no table and no rule to it.
  In it, `net.ipv4.ip_unprivileged_port_start` is 0, so a task with no capability binds a claimed port below 1024, and `net.ipv4.ping_group_range` is `0 0`.
- The tether's namespace holds the gate, its sockets, the table, `lo`, and the other end of the pair, `task0`.
  `task0` has the addresses that stand for the host, `10.255.255.1/32` and `fd00:7261::1/128`.
  The namespace has a route to the task's two addresses and no default route.
  It does not forward: `ip_forward` is 0, and so is the forwarding of IPv6.
  `net.ipv4.conf.all.src_valid_mark` and that of `task0` are 0, and the gate reads that the kernel holds 0.
  With 1, the kernel drops as a martian each packet that `tproxy` marks; IPv6 has no such check.
- The gate makes the pair in the tether's namespace and moves `eth0` to the task's namespace.
  The task is not in the tether's namespace, so no capability of the task reaches the table.
  After its start, the gate holds no descriptor of the task's namespace, and its seccomp filter refuses `setns`.

The table, `table inet tether`, is in the tether's namespace and has three chains.
`refuse` and `pre` act on the packets that arrive on each interface but `lo`.
The pair is the one such interface that `sealab-tether` makes.
The chains name no interface: it is believed, and not tried, that a container with `NET_ADMIN` can put an interface of its own into the tether's namespace through rtnetlink, by the number that the kernel gives the pair's far namespace, and a packet from that interface meets the same rules.

- `refuse` (hook `prerouting`, priority -160) lets the neighbour messages of IPv6 pass.
  It drops and counts, with no fact, a packet whose source is not the task's address, and an ICMP error.
  It lets a TCP or UDP packet from a claimed port pass to `pre`.
  It resets a TCP connection to a port that no `out` allowance names, answers a UDP datagram to such a port other than 53 with an ICMP error, and drops each protocol but TCP and UDP.
  It logs each of these three refusals for the facts.
- `pre` (hook `prerouting`, priority mangle) hands each TCP connection and UDP datagram that is left to the gate's transparent sockets by `tproxy`, with mark 1.
  A rule and a route of table 100 deliver a marked packet locally.
  The task's answer to a peer finds the gate's socket of that peer in the same way.
- `last` (hook `forward`) drops and counts each packet that would pass through the namespace.

The kernel must permit `reject` in the hook `prerouting`, as Linux 5.9 and later do.

## UDP

- A flow consists of the datagrams exchanged between one task port and one external address and port.
  The opener decides whether to allow a flow on its first datagram, using the same rules as for a connection: `out udp` to a name, `public`, `host`, or a prefix.
- All flows originating from the same task port leave from a single host port.
  That host port is released when its last flow ends.
- A flow ends 30 seconds after its last datagram, or 300 seconds after its last datagram once both sides have sent.
- The table lets a datagram to a UDP port pass only if an `out udp` allowance names the port, the port is 53, or the datagram leaves from a claimed port.
  It refuses each other datagram with an ICMP error, administratively prohibited.
  The send of a refused datagram succeeds.
  On the network stack of the host's kernel, a socket with a fixed peer reads the error at a later call: "no route to host" over IPv4, and "permission denied" over IPv6.
  On gVisor's own network stack, no socket reads the error.
  A socket with no fixed peer reads no error.
  The kernel bounds the rate of ICMP errors, so of a burst of refused datagrams the first get the error.
  UDP to port 443 requires its own `out udp` allowance; `out tls` does not permit UDP.
- After connecting a flow's host socket, the opener applies the same check used for TCP connections: a flow that terminates on the host itself does not send any datagrams.
  This applies when both ends share an address or when the kernel reports that the host owns the remote address.
  The flow's `open` fact remains, its `close` fact includes the `error` `the connection ends at the host`, and the gate drops datagrams for that endpoint pair for 5 seconds.
  Peer flows follow the same rule, while flows permitted by a `host` allowance are exempt.
- Every 2 seconds, the opener rechecks the route to the remote endpoint of each active flow.
  If a flow's remote endpoint has become a host address, the flow ends with an `error` in its `close` fact, unless a `host` allowance permits it.
  Between checks, an active flow does not detect that the host has acquired its remote address.
  For up to 2 seconds and until the flow closes, its datagrams then reach the host on the flow's port.
  No task can trigger this; the host must acquire the exact address the flow is communicating with.
- A datagram can be at most 65,535 bytes.
  The gate does not buffer datagrams for a refused flow and asks the opener again after 5 seconds.
- The gate tracks the endpoint pair of each flow handed to the opener, up to 4,096 pairs, and does not start new flows above that limit.
  The opener notifies the gate when a flow ends.
  Under a flood, the opener's queue fills and drops new flows; the opener reports each dropped flow to the gate so the task's next datagram tries again.
  The gate also removes each tracked pair 30 seconds after creation during a sweep every 5 seconds, so a lost notification occupies a slot for at most 35 seconds.
  A flow that lives longer continues without the gate.
- A flow's socket in the tether's namespace accepts datagrams only from its single peer: the gate connects the socket and attaches a kernel filter that passes only that peer's source address and port.
  Before the connect call finishes, the kernel may queue a datagram from another source on the new socket.
  The gate drains up to 1,024 queued datagrams from the new socket: datagrams from another source start their own flows, and datagrams from the same peer follow the flow's first datagram.
- A flow's host-side socket likewise accepts datagrams only from its single remote endpoint.
  The opener attaches the same kind of filter before binding and connecting the socket.
  Between binding and connecting, the kernel may deliver a datagram from another source, which the filter drops.
  That datagram is lost.
  On a host port used for the task's own flows, that datagram comes from an unrelated sender and would be dropped anyway, though its `refuse` fact is lost with it.
  On a claimed port, it may be the first datagram of a new peer, which must retransmit.
- No secondary layer restricts UDP, because Landlock does not filter UDP.
  A compromised opener can send UDP datagrams anywhere.

## Ingress

- `sealab-tether up` binds every port from an `in` allowance on `0.0.0.0` and `[::]` (for TCP or UDP) before starting anything else.
  If a port is already in use, startup fails with exit status 3 and a line naming that port, preventing a second `sealab-tether up` from claiming the port.
- The opener accepts each incoming peer and checks its address against the allowance set.
  Unmatched peers are reset immediately.
  For an admitted peer, the gate connects to the task on the same port using the peer's own source address and port, so the task sees who is connecting.
- A peer on the host appears to the task as `10.255.255.1` or `fd00:7261::1`.
  Only `from host` admits host peers; a prefix containing a host address does not admit peers on the host.
- For UDP, `from host` admits a datagram only if it arrived on the loopback interface, which is true for every datagram the host sends to itself, even when addressed to an external host address.
  Another machine could spoof a host address as its source.
  The kernel drops those spoofed datagrams at the claimed port without recording a fact.
  The filter enforcing this stores the addresses assigned to the host at the start of the run, up to 256 per address family.
  A host peer using an address that the host acquired later is refused with `why` set to `late-address`; it can reach the task via `127.0.0.1` or `::1`.
  An address that the host has lost since startup does not admit any external peer.
- Two UDP peers on the host using the same source port, such as `127.0.0.1:6000` and `127.0.0.2:6000`, would appear identical to the task.
  The opener refuses the second peer while the first peer's flow is active.
- The task must listen on `0.0.0.0`, or on `[::]` for IPv6 peers.
  If the task is not listening, the peer is reset.
- Under `in udp`, each peer is tracked as a flow and subject to flow limits.
  Replies leave the host from the claimed port.
  A datagram sent by the task itself from the claimed port to a peer permitted by `out udp` also leaves from the claimed port.
- The claimed UDP socket and its flow sockets share the port using `SO_REUSEPORT`, which the opener sets after binding.
  Another program running as the same host user can also bind that port if it sets `SO_REUSEPORT`.
  A second `sealab-tether up` does not set `SO_REUSEPORT` before binding and therefore fails.

## The facts

- With `--facts FILE`, `sealab-tether` writes facts to that file, one JSON line per fact.
  Without it, `sealab-tether` does not write any facts.
- A reader inspecting the file while `sealab-tether` writes may see a partial line.
  A line is complete once its trailing newline is present.
- `open`, `close`, and `refuse` facts include `dir` (`out` or `in`) and `proto` (`tcp`, `tls`, or `udp`).
  An `open` fact names the allowance that permitted it.
  A `close` fact counts the bytes sent in each direction.
- A packet refused by the table produces a `refuse` fact with `"by":"table"`: `{"t":…,"ev":"refuse","dir":"out","proto":"tcp","addr":"1.1.1.1","port":22,"why":"no-allowance","by":"table"}`.
  Its `proto` is `tcp`, `udp`, or `other`.
  An `other` fact has no `port` field; it covers pings, other protocols, or packets whose port lies past the first 64 bytes.
  The table produces no fact for an ICMP error, nor for a packet whose source is not the task's address, such as a message of the task's kernel from a link-local address.
  The table cannot tell any other packet of the task's kernel from a packet of a process.
- The task's namespace grants a ping socket to processes in group 0, matching podman's default in a container's own network.
  The echo request leaves the task and the table drops it, so no answer comes, and a fact records it.
- For each of its three refusals (TCP, UDP, and other protocols), the table logs a burst of 200 packets, followed by 100 per second.
  It still rejects packets beyond that limit, without logging or counting them.
  When no program listens on a claimed UDP port, the task's kernel answers a peer's datagram with an ICMP error.
  The table drops that error before the rules that log, so it has no fact, and a peer cannot use up the table's rate with it.
  What the table logs is also subject to the task's refusal rate limit below.
- Every `refuse` fact includes a `why` field.
  A decision by the opener uses one of these values:

  | `why` | Meaning | What to change |
  |---|---|---|
  | `no-allowance` | no allowance permits this protocol, port, and destination; `refuse-name` uses this `why` too | add an allowance; for `tcp` or `udp` to a name, the task must resolve the name first and dial an address from the answer |
  | `not-public` | the address is not public, so `public` does not cover it | allow its prefix |
  | `host-address` | the address belongs to or represents the host, and no allowance permits it | to reach the host's loopback, allow `host` on that port and dial `host.sealab.internal`; no allowance reaches other host addresses |
  | `never-address` | a loopback, unspecified, multicast, or broadcast address | nothing: no allowance can reach it |
  | `no-hello` | only a `tls` allowance can permit this connection, and the gate did not receive an acceptable ClientHello | send TLS with at most one valid server name, or use a `tcp` allowance |
  | `no-name` | the ClientHello contains no server name, and the `tls` allowance targets a name | send the server name, or allow a place |
  | `no-address` | the server name matches, but the name has no usable address in the family the task dialed (a public address not owned by the host) | for a private address, allow its prefix |
  | `name-mismatch` | no `tls` allowance covers the server name; the client receives a TLS alert | allow that name |
  | `dns-port` | port 53 | nothing: no allowance opens port 53; resolve names through the container's resolver |

  Other `why` values outside opener decisions are: `full` (bound reached), `peer-address` (a peer whose address `sealab-tether` cannot show to the task, or a UDP peer with source port 0 to which no reply can be sent), `no-socket` (no socket available for the flow or peer), `no-flow` (a datagram on a task flow port from an unrelated sender), `peer-taken` (a UDP peer on the host using the same source port as another host peer with an active flow), and `late-address` (a UDP peer on the host using an address acquired by the host after startup).
- Every fact has an `ev` field: `open`, `close`, `refuse`, `resolve` (an A or AAAA lookup for a name permitted by the allowance set), `refuse-name` (a refused lookup), or `left-out` (a count of lookup or UDP flow facts omitted by rate limiting).
- Refusals (`refuse` and `refuse-name`) are rate-limited per direction, and lookups (`resolve`) have their own rate limit: each allows a burst of 50, then 10 per second.
  A `refuse` with `dir` `in` belongs to peers, whereas a `refuse` with `dir` `out` and every `refuse-name` belong to the task.
  A peer refused by the allowance set does not consume the task's refusal rate limit.
  An admitted UDP peer can indirectly do so: if the task replies to a peer after its flow has expired, the reply starts a new outbound flow whose refusal has `dir` `out`.
  A fact `"ev":"refuse","dir":"in","why":"left-out","count":N` counts the rate-limited refusals for that `dir`, and `"ev":"left-out","of":"resolve","count":N` counts the rate-limited lookups.
  A task triggers a refusal or lookup with a single packet, and a peer triggers a refusal with a single packet.
  Neither count fact includes `proto`, and the lookup count fact has no `dir`.
- These events produce neither a fact nor a count: a lookup of another record type for a permitted name, a lookup exceeding the limit of 256 pending queries, an outbound TCP connection exceeding the opening bound, a new UDP flow exceeding the gate's 4,096 tracked flows, and a new UDP flow dropped by the opener's full queue.
  A later datagram for a dropped flow can still start it.
- Rate-limited counts stay buffered in the opener until the next fact is written or the opener exits.
  Buffered counts are lost if the opener is killed or if writing to the facts file fails.
  Lookups and refusals still in progress when the task exits may not be included in any count.
- UDP flow `open` and `close` facts have a separate rate limit for each `dir`: a burst of 100, then 20 per second, for both `in` and `out`.
  Starting a flow costs only one datagram, which an external peer can send from any source address.
  Peers do not consume the task's own flow rate limit.
  A fact `"ev":"left-out","dir":"in","proto":"udp","count":N` counts the rate-limited opens and closes for that `dir`, so an `open` may appear without its `close`, and a `close` without its `open`.
  TCP connection `open` and `close` facts are not rate-limited, because each requires a real connection.
- Once above the rate limit, facts count the task's flows without naming them.
  Under a broad allowance such as `out udp to public:1-65535`, a task can exhaust the rate limit with cheap flows so that no fact names the destination of its next flow.
  An allowance that names specific destinations keeps the record complete, because every counted flow goes to one of the named destinations.
- `sealab-tether` does not bound the size of the facts file; the supervisor owns the file.

## The processes

`sealab-tether up` starts four processes by re-executing its own binary.

| Process | Role | Access after confinement |
|---|---|---|
| gate | receives traffic redirected by the kernel of the tether's namespace; reads ClientHellos, DNS queries, and headers of packets refused by the table | `CAP_NET_ADMIN` in the tether's namespace; only sockets of that namespace; the table log socket |
| opener | authorizes and connects each opening; accepts peers on claimed ports; writes facts | outbound TCP only to ports in the allowance set, with no TCP bind; claimed sockets; does not keep sockets for active openings |
| mover | copies bytes for each connection and datagrams for each flow | socket pairs passed by the opener; cannot create sockets or specify addresses |
| resolver | queries the host's nameservers | for each query, one socket to a nameserver created by the opener |

Each process confines itself after initialization and before reading any input:

- no new privileges, non-dumpable, and no capabilities except those of the gate;
- Landlock (ABI 6 or later): blocks opening files, blocks sending signals or connecting to abstract Unix sockets outside the process, and restricts outbound TCP connections to the permitted ports only.
  The gate is the exception for TCP because Landlock does not govern its network, the tether's namespace;
- a seccomp allow list.
  Any unlisted system call kills the process, except `clone3`, which returns `ENOSYS` in processes that spawn threads so glibc falls back to `clone`.
  The kernel logs seccomp kills with the system call number; look for `type=SECCOMP` in the audit log or `audit:` in `dmesg`.

Each process starts with an empty environment, except the gate, which receives `PATH` to locate `ip` and `nft`.
In a process listing, each tether process replaces its command-line arguments with a single short label.
The first argument ends at the first space, and the remainder forms the second argument.
Because the first argument contains no `/`, tools that show only what follows the last `/`, such as `htop`, display the entire row.
Each process's kernel name in `/proc/PID/comm` is `sealab-tether`.
A supervisor can set `SEALAB_TETHER_FOR` on the seat or on `up` to label what the run serves.
With `sealab/arb driver` and one rule, the process rows appear as:

```
sealab-tether sealab/arb driver
sealab-tether sealab/arb driver: network: out tls to index.crates.io:443
sealab-tether sealab/arb driver: gate
sealab-tether sealab/arb driver: opener
sealab-tether sealab/arb driver: resolver
sealab-tether sealab/arb driver: mover
```

The first row is the seat (the monitor process started by podman), and the second is `up`, which is the only process that displays the rules.
Without that text, the seat's row is `sealab-tether`, and each other row is `sealab-tether: PART`, such as `sealab-tether: gate`.
Values that are not printable ASCII of at most 128 bytes are ignored.
A row longer than the process's original argument buffer is truncated to fit.
These labels are for display; `/proc/PID/exe` still points to the binary.
Each process has `/dev/null` for standard input and standard output, and a pipe to `sealab-tether` for standard error.
`sealab-tether` forwards each line from that pipe to its own standard error, prefixed with `sealab-tether NAME: ` and with each byte outside printable ASCII escaped as `\xNN`.
It copies at most 512 bytes per line and 100 lines per process, and reports how many it left out.
None of the processes inherit file descriptors from the caller except the opener, which keeps the `--facts` file and the claimed sockets.

File descriptors held by each process after confinement, by kind:

| Process | Kinds | Purpose |
|---|---|---|
| gate | `null`, `pipe`, `unix`, `netlink`, `tcp`, `udp` | record socket to the opener; table log socket; two TCP listeners and two UDP sockets in the tether's namespace; accepted connection sockets until the opener responds; flow and peer sockets until handed off |
| opener | `null`, `pipe`, `unix`, `netlink`, `file`, `tcp`, `udp` | record sockets to the gate, mover, and resolver; netlink route socket; `--facts` file; claimed sockets; one UDP socket per task flow port; opening sockets until passed to the mover |
| mover | `null`, `pipe`, `unix`, `tcp`, `udp` | record socket to the opener; the two sockets of each active connection and flow |
| resolver | `null`, `pipe`, `unix`, `udp` | record socket to the opener; one query socket until its answer arrives |

`null` refers to `/dev/null` (descriptors 0 and 1, plus the opener's facts target when `--facts` is omitted).
`pipe` refers only to descriptor 2.
`tests/host/slice3.sh` inspects every descriptor of each process and fails if it finds a kind not listed in this table.

The seccomp filters permit `socket` only for IPv4 and IPv6 TCP and UDP in the gate and opener; the mover and resolver cannot create sockets.
They permit `setsockopt` only for these options:

| Process | Options |
|---|---|
| gate | `SO_REUSEADDR`, `IP_TRANSPARENT`, `IPV6_TRANSPARENT`, `SO_ATTACH_FILTER`, `SO_RCVTIMEO`, `SO_SNDTIMEO`, `TCP_NODELAY`, `SO_LINGER` |
| opener | `SO_REUSEPORT`, `IPV6_V6ONLY`, `SO_ATTACH_FILTER`, `SO_SNDTIMEO`, `SO_RCVTIMEO`, `SO_OOBINLINE`, `TCP_NODELAY`, `TCP_USER_TIMEOUT`, `SO_LINGER` |
| mover | `SO_LINGER` |
| resolver | `SO_RCVTIMEO` |

Send calls are allowed only with the flags each process uses: `MSG_NOSIGNAL`, plus `MSG_DONTWAIT` in the opener and mover, and no flags in the gate's `sendto`.
This prevents any send call from connecting a socket via `MSG_FASTOPEN`.
The gate's filter allows one `fcntl` operation: duplicating an accepted socket descriptor to pass to the opener.

The gate reads the log of the table from a `NETLINK_NETFILTER` socket opened before confinement.
Its seccomp allow list does not allow creating netlink sockets afterward.
A compromised gate can still write to that existing socket.
Because it retains `CAP_NET_ADMIN` in the tether's namespace, it can modify the table to disable refusals, redirection, and the final chain's drop rule, and it can exercise the kernel's netfilter netlink code.
However, the tether's namespace has no interface but `lo` and its end of the pair, so no packet can leave it that way except to the task.
A connection or datagram of the gate to an address outside the two namespaces fails, because the tether's namespace has a route to the task and no other.
A compromised gate could already drop or answer any packet from the task.

If any confinement step fails, the process and the entire run exit, reporting the failed step and the kernel error.
A kernel without Landlock or with a Landlock ABI below 6 cannot run tasks.

The `misbehave` feature builds a binary whose processes intentionally attempt actions that a compromised process would try; see `src/misbehave.rs`.
Release builds never enable this feature.

The opener queries the host kernel for the route to each address, giving the opening's protocol and port, over a single netlink socket opened at startup.
Although it queries only routes, the kernel also exposes host links, addresses, neighbors, and routing rules over that socket type, so a compromised opener can read them.

A task reaches the host's loopback under `out tcp to host:PORT` or `out udp to host:PORT`.
It dials `host.sealab.internal`, `10.255.255.1`, or `[fd00:7261::1]`.

The host must have `ip` and `nft` installed.

## Tests

- `cargo test` runs all tests that do not require the two namespaces.
  It starts the opener, mover, resolver, and seat as confined processes, and runs the gate's code under the gate's filter.
  It requires a kernel with seccomp and Landlock ABI 6.
  The seat tests simulate podman, systemd, and the container runtime, substituting a script for `up` via `SEALAB_TETHER_TEST_UP`, which exists solely for those tests.
  Release builds ignore that variable, and `cargo test --release` skips the tests that depend on it.
  Some tests of `tests/cli.rs` require root of a user namespace, and are `ignored` with that reason.
  `podman unshare cargo test --release --test cli -- --ignored` runs them; those that also require no capability skip there.
  One test of the opener requires an IPv4 route, and is `ignored` with that reason.
  `cargo test --release a_flow_ends_when_its_far_end -- --ignored` runs it.
- `cargo test --features misbehave` adds tests simulating a compromised opener, mover, and resolver.
- `cargo test --release --test confined the_cost -- --ignored --nocapture` benchmarks 2,000 short connections through the confined opener and mover.
- The scripts under `tests/host/` run on a host with podman.
  `tests/host/run.sh` launches each container for them: it starts `sealab-tether up`, waits for `ready`, runs podman with the required container options, and stops both.
  It is intended only for these scripts and the walk, and does not validate caller options.
- `tests/host/first.sh TETHER IMAGE` runs each kind of flow once with the real gate: by name, to the host, from peers on the host, and the refusals of the table.
- `tests/host/namespaces.sh TETHER IMAGE` tests what each namespace holds.
  It also tests that a task with `NET_ADMIN` and `NET_RAW` over its own namespace gets no datagram from a forged source through, and that the table does not change.
- `tests/host/cost.sh TETHER IMAGE` measures one stream of 1 GiB and 2,000 short connections, and prints two lines that start with `cost:`.
  Run it with each of two binaries to compare them.
- `tests/host/up.sh TETHER IMAGE` tests `sealab-tether up` itself: rejected `PATH` values; clean shutdown on all four signals, process-group signals, and killing each process without leaving `PATH`, claimed ports, or processes behind; the same cases with an unread standard error; signals while standard output is a full pipe and with a late pipe reader; signals at 20 points during startup; a port already in use, and a second `sealab-tether up` targeting the `PATH` of a running one whose container continues fetching; `READY=1` on both socket types; the first connection of a container that starts after `ready`; and `SIGKILL` beneath a still-running container, leaving it with no network path out.
- `tests/host/slice1.sh TETHER IMAGE` tests steps 1, 2, and 3 of "Done" in RFC 0001.
- `tests/host/slice3.sh TETHER TETHER_MISBEHAVE IMAGE` runs `slice1.sh` and tests step 8: the mover, confinement and file descriptors of each process, and the misbehaving build.
  `TETHER_MISBEHAVE` is a binary built with `cargo build --release --features misbehave` from its own target directory.
- `tests/host/slice26.sh TETHER IMAGE` runs standalone and tests step 7 and the seccomp profile: one fact each for a refused TCP port, a refused UDP port, and a ping; fact rate limiting across 1,000 refused connections; and, inside a task, socket families, `unshare(CLONE_NEWUSER)`, `io_uring_setup`, and a fetch.
- `tests/host/slice45.sh TETHER IMAGE [TETHER_MISBEHAVE]` runs `slice1.sh` (or `slice3.sh` when the third argument is given) and tests steps 4 and 5: outbound UDP, port claiming, host peers, and 500 flows alongside 200 inbound connections.
  It also runs 2,000 sequential connections, starts a task that fetches a page and resolves a name alongside another task holding descriptors in flight up to its limit, and notes whether a third container starts alongside the full one.
- `tests/host/slice7.sh TETHER IMAGE` runs standalone and covers what the other scripts leave out: an unrelated sender flooding a claimed UDP port while flows start; `keyctl`, socket protocols, and socket types; fact output size across 3,000 flows; a task flow fact after 300 peer flows; the peer bound; the host using its own external addresses; and two host peers sharing one source port.
- `tests/vm/two-machines.nix` boots two NixOS virtual machines and tests what `from` admits when the peer is another machine: a prefix, `public`, and `host` over TCP and UDP for IPv4 and IPv6; a datagram spoofing the host's own address as its source; and 300 concurrent connections.
  Run it from `tether/` with `nix build ..#checks.x86_64-linux.sealab-tether-two-machines`; it requires KVM and takes about two minutes.
  It does not use containers; the task runs inside the task's namespace via `nsenter`.
- `tests/vm/host-scripts.nix` boots a NixOS virtual machine with rootless podman, which runs the scripts under `tests/host/` and the walk; a second machine stands for the far hosts.
  It also runs the tests that are `ignored` because they need root of a user namespace or an IPv4 route.
  Run it from `tether/` with `nix build ..#checks.x86_64-linux.sealab-tether-host`; it requires KVM.
- The flake's `sealab-tether-debug` check runs `cargo test` of a debug build: `nix build ..#checks.x86_64-linux.sealab-tether-debug`.

## The walk

`demo/walk.sh TETHER IMAGE [STEP...]` walks through lines 1 to 8 of "Done" in RFC 0001 on a host with rootless podman.
IMAGE must contain `sh`, `curl`, and `python3`.
The script prints each command before running it and reports afterward whether the outcome matches what that line specifies.
Step 8 requires `TETHER_MISBEHAVE`, a build compiled with the `misbehave` feature.
