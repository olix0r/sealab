# What sealab keeps on a host

This page is for an operator who asks what sealab keeps on a host, where, and with what bounds.
`docs/reference/install.md` says how to install it.

## The seccomp profile of tasks

Each task runs under a seccomp profile that the Runner holds in its binary, and not under podman's default of the host (`docs/realm-contract.md`, "The socket").
The Runner writes it to `seccomp.json` in the directory of the kept output, where podman reads it.
At each start of a task, the Runner writes the file anew unless it holds the profile of that Runner.
When it cannot write it, the start fails, and the Runner's log names the path and says why.

## The kept output

The Runner keeps what each task printed on standard output in `$XDG_STATE_HOME/sealab/output` (by default `~/.local/state/sealab/output`), which its unit makes with mode 0700 and mounts at the same path.
At its start, the Runner checks that the directory is a directory and not a link, that it belongs to the Runner's user and has mode 0700, and that its file system can free a range of a file with `FALLOC_FL_PUNCH_HOLE` and shows the range as a hole to `SEEK_DATA`.
When a check fails, the Runner does not start, and its log says why.
No task mounts it.
The directory must be on a disk.
On a tmpfs, such as `$XDG_RUNTIME_DIR`, the pages of a file count against the memory limit that binds the task that writes them, and every task has one, so a task that prints much is killed by its own output.
Each task has one file for its standard output, `<id>`, with mode 0600.
A stop of the task puts an empty file `<id>.stopped` beside it.

## A task

A task, attached or detached, with tethers or with none, has one unit, `sealab-realm-...-ID.service`, and no logger.
The unit's first process is `podman --conmon PATH run --detach`, where PATH is `sealab-tether`: podman starts it in the place of `conmon`, its monitor, and ends.
`sealab-tether` is the unit's main process, and no `conmon` runs.
The unit has `Type=notify` and `NotifyAccess=all`: `sealab-tether` tells systemd its pid before the task can start, so a task that ends at once has its status too.
It takes its options from the variables of the unit, `SEALAB_TETHER_*`, which do not reach the task.
podman gives its monitor no `NOTIFY_SOCKET`, so a shell on the unit's line, before podman, gives the path of the unit's notify socket in `SEALAB_TETHER_NOTIFY`.
`sealab-tether` leaves its pid in `<id>.pid`, which podman reads.
The unit's `PATH` is that of the user manager.
It writes the result into `<id>` and the log into `<id>.log`, which the Runner makes first, empty.
It ends with the task's status after the last byte of both streams.
It writes the result up to the bound, rounded up to a block, and after that only counts it.
It keeps the last 16 MiB of the log.
Its work counts toward the limits of the task's realm.
The empty file `<id>.run` says that a signal that ends the unit's main process is a failure of `sealab-tether`, also to a Runner that starts later.
Before each start the Runner asks the host whether `sealab-tether` is a regular file that it can run, and refuses the start when it is not: podman takes `conmon`, with no word, for a path that is not there.
The unit's standard error is `<id>.log`, open for appending.
So the log also holds what podman says when it cannot start the task, as for an image that is not there, what `sealab-tether` says, and the lines of sealab about a part of a volume and about `/dev/kvm`.
When `sealab-tether` is killed or fails, the task is `failed` with the reason `tether`, and has no exit status.

A task with tethers has its network in the same unit.
`sealab-tether` starts `sealab-tether up` as its child, which makes the task's network in the file `tethers.d/ID`, in the directory of the kept output, and it writes the facts of the tethers into `<id>.facts`.
The Runner makes both files first, empty.
When the network ends while the task runs, the task's log says `sealab: the network of this task ended, so the task ends`, and the task is `failed` with the reason `tether`.
A network that does not start fails the start of the task.

A process list, such as that of `ps`, shows one short row for each process of a task's `sealab-tether`.
The first argument of each such process is `sealab-tether` alone, and the rest of the row is its second argument, so a list that shows the name of a program, such as that of `htop`, shows the whole row.
The kernel's name of the process, in `/proc/PID/comm`, is `sealab-tether`.
The unit's main process shows `sealab-tether TEXT`, `sealab-tether up` shows `sealab-tether TEXT: network: ` and then the rules, and the four processes below it show `sealab-tether TEXT: gate`, and `opener`, `resolver` and `mover` in place of `gate`.
TEXT is the path of the task's realm, then the task's label, the daemon's name, or the id: at most 128 bytes, with `?` for each byte that is no printable ASCII.
When the label or the daemon's name is the last name of that path, TEXT is the path alone, as `sealab/arb` for a daemon `arb` of the realm `sealab/arb`.
A row that is longer than the arguments of its process is cut to them, so a long TEXT can cut the rules.
A task with no tether has the one row of its main process.

## An attached task

A task of `task run` without `--detach` has the unit of any task, with one variable more, `SEALAB_TETHER_CALLER`.
With a Linker that runs with `--calls=false`, it holds the path of a unix socket, with mode 0600, that the Linker makes for the task in `$XDG_RUNTIME_DIR/sealab/linker/callers`, which no task mounts.
The Linker makes the socket before it asks the Runner for the start, takes one connection, and removes the socket.
`sealab-tether` connects to it before the task can start, and a connection that fails fails the start.
It writes each part of a stream to its file first, and then sends it to the Linker, and it takes the task's standard input from there.
No byte of the task passes through the Runner, so a restart of the Runner ends no attached task.
When the connection ends before the task, as at a restart of the Linker, the task gets SIGTERM, and `sealab-tether` writes on into the files.
The task's log then says `sealab: the call ended; the task is stopped`, unless a stop of the task reached `sealab-tether` first.
A task that still runs 10 seconds after that SIGTERM gets SIGKILL from its `sealab-tether`.

With a Linker that runs with `--calls`, as by default, the Linker makes no such socket.
`SEALAB_TETHER_CALLER` holds the path at which the tether connects to the Linker at its start, and the Linker hands the tether a connection there, before the task can start.
For a `task run` that asks for its connection, as the command of this version does, it is the connection of the call itself.
The bytes of the task then pass no Linker, and a restart of the Linker ends no such task, also when the next Linker runs with `--calls=false`.
The bytes pass the task's `sealab-tether`, and also the caller's when the caller is a task that calls on the socket of the name.
A caller that leaves gives the task SIGTERM, and the task ends as `exited` or `failed`, not `stopped`.
The Linker's span of that call ends with the task, or earlier at a stop of the Linker, which the task outlives.
For each other caller it is one end of a pair, and the Linker relays the other end as it relays the socket above, so a restart of the Linker ends the task.

## A task that an earlier Runner started

The Runner makes, reads and follows one form of a task, that of "A task".
It reads no log, no result and no state of a task of another form by a rule of its own, so what it answers about one that still runs can be incomplete.
A unit of another form that still runs below a realm is stopped and removed with its slice, as every unit below a slice is.

## The files of a task's tethers

`sealab-tether` makes the task's network namespace at `tethers.d/ID`, in the directory of the kept output, with a second file `ID.lock` beside it.
`Output` of `tether` reads `<id>.facts` as it reads the log.
A removal of the task removes the files, and the Runner removes each file of tethers whose task is gone, as it does for the kept output.

## The bounds of a result and of a log

The size of `<id>` is the count of every byte that the task printed on standard output.
One limit binds the file and the answer of the log, 1 MiB by default and at most 1 GiB: `sealab runner --output-limit BYTES` changes the figure.
`<id>` is the task's result, and keeps its first bytes, and the bytes after them are dropped and counted, so that a result is whole or known to be cut.
`sealab-tether` writes no byte past the bound that it got, at least 4096 bytes, and the Runner counts and sends its own limit of the file.
The log is the file `<id>.log`, and `Output` of `stderr` gives its end: its last bytes, at most the limit, from the first line that begins among them.
With a `lines` above 0, it gives at most that many last lines, so that `task list` reads the last 64 lines of each log, enough to pass over blank ones, and not the whole end; a `lines` of 0 sets no bound on lines.
The Runner reads the file itself, from the first byte that `lseek` with `SEEK_DATA` gives.
The host keeps the last 16 MiB of each log until the task is removed.
A Runner with a larger limit than the one that bounded a file keeps no byte of a hole: the kept prefix of `<id>` ends at its first hole.
Each task has a `sealab-tether` that holds its bound, whether the Runner runs or not.

## The end of a file

The names of the task's files, its logs and `<id>.pid` among them, go when the task is removed; a follower that has the file open keeps its blocks until its follow ends.
After its start, the Runner removes each file whose task is gone, once it has a listing of the tasks that no reload of systemd overlapped: during a reload, a task that runs is missing from a listing for a while.
A file that the removal cannot remove is tried again at each later removal and at the next start of the Runner, and until it is gone, `Start` refuses its id.
A task's stop commands (`podman rm`) run under `systemd-cat`, so that their warning and the container's name go to the journal, as `sealab-stop`, and not into the task's output.
`sealab runner --systemd-cat PATH` names it, and the default is `/usr/bin/systemd-cat`.

## The directories and the sockets of realms

The Runner gives each task its directory, `$XDG_RUNTIME_DIR/sealab/realms/<id>`, and podman reads that path on the host.
The Runner's unit mounts the realms directory read-only, so that the Runner can check that a realm directory is a directory and not a link.
It mounts the cgroup tree of your user manager read-only too, at `/run/cgroup`, where the Runner reads the memory and the processor time of a task and of a realm.
Without the mount, no task and no realm shows a memory or a processor time.
The realms directory has mode 0700, and the Linker sets that mode when it starts.
This mode alone keeps another host user from a realm.
Each task's directory has mode 0711 and its socket has mode 0666, so that a process that is not root in its container can connect.
Every process in a task therefore holds the task's socket.

## The records of the Linker

The Linker keeps one record for each realm and each task in `$XDG_STATE_HOME/sealab/state` (by default `~/.local/state/sealab/state`), which its unit makes with mode 0700 and mounts at the same path, and which no task mounts.
The directory must be on a disk: a realm comes back from its record after a reboot (see `docs/reference/tasks.md`, "A reboot").
A record holds what a restore needs: what the maker gave for a realm, a daemon or a task, the volumes that a realm owns, and how a task ended.
The Linker syncs each record to the disk, the file and then the directory, before the call that wrote it answers, and syncs the directory after the removal of a record.
A record is written once its rename is in place, because the next Linker reads that record: a sync of the directory that fails after the rename fails no call, and the journal says that a crash of the host can bring back the record before it.
When it starts, it rebuilds its realms and tasks from these records, so a restart of the Linker ends no realm and no task, except that a task of `task run` without `--detach` whose bytes pass the Linker ends with its call: it gets SIGTERM ("An attached task").
It serves each task as soon as it rebuilds it, and until the rebuild is whole, every call of `/sys/realm`, `/sys/task`, `/sys/version` and `/sys/volume` answers `unavailable`, "sealab is restarting".
`docs/reference/tasks.md`, "A task's end", says which commands ask again.

`sealab linker --check` says whether the Linker of that binary can start with the records of this host, so that an operator asks a new binary before the restart.
It reads the state directory and the directory of the host's services, at the places of `units/sealab-linker.container` or at those that `--state` and `--services` name.
It runs the code of the start that reads (`Check` in `internal/linker/check.go`): it writes nothing, makes no directory, opens no socket, and asks neither the Linker that runs nor the Runner.
The Linker that runs writes meanwhile, so a refusal counts when three reads, half a second apart, give it.
At a refusal the command prints the line of the Linker, with the way out, and its status is 1.
When the check cannot run, as with no right to read, it says so, and its status is 0.
A record that the start holds is no refusal, because the Linker starts.
The check does not see what a start meets after its reads: a Runner that does not list its tasks, a directory that cannot be made or changed, and a socket that cannot be bound.
No refusal of a record needs the Runner: the start asks the Runner before it checks the realms, and a realm that fails a check is held.

## The sockets of a task's calls

A task's `sealab-tether` holds a socket at `/run/sealab/call/NAME.sock` for each name of its realm, and the Linker makes them (`docs/realm-contract.md`, "The socket").
The command `sealab`, `sealab.py` and the proxy call on the socket of a name when the task has it, and else on `sealab.sock`.
A name of more than 85 bytes has no socket.
At a connection of the task, the Linker hands the tether one open connection.
When the name leads to a daemon or a task whose description says `first_line`, the connection goes to it, after the Linker wrote the first line, and the Linker reads no byte of it.
Else the Linker serves the connection itself, as it serves `sealab.sock`: a service of the host, a service of the system, a set, a server with no `first_line`, a server that is the socket of another realm, and a name that leads to nothing.
A connection that the Linker serves itself has, for each socket of a name, its own bound of open connections and of open calls ("The caps of the Linker").
A connection that goes to a server goes on through a restart of the Linker, and the next Linker takes a copy of it from the tether.
A connection of the task that gets no connection from the Linker within 10 seconds ends, such as one that the task opens while no Linker runs.
The tether connects to the Linker at its start, before the task runs, and a start fails when no Linker takes it within 10 seconds.
The Linker and the tethers speak over sockets below `$XDG_RUNTIME_DIR/sealab/linker/calls`, which no task mounts, and the Linker keeps there the record of each open connection to a server.
A Linker removes the sockets of the names of a task whose tether speaks another version than the Linker's, and the task calls by `sealab.sock`.
A detached task whose `sealab-tether` serves no calls has `sealab.sock` alone, and the Linker says nothing of it.
A `task run` without `--detach` fails with such a tether, because the tether cannot take the caller's connection from the Linker.

### `--calls=false`

`sealab linker --calls=false` turns the calls through the tether off.
The flag goes at the end of the line `Exec=linker` of `~/.config/containers/systemd/sealab-linker.container`: then run `systemctl --user daemon-reload` and `systemctl --user restart sealab-linker`.
`sealab host install` has no flag for it, and refuses a unit file that changed since it wrote it: take the flag out before you run it, and put it in again after.
The module of Nix has no option for it: put a copy of the unit file in place of its link, and change the copy.
On NixOS, each run of `sealab-apply.service`, also at a boot, puts the link back, and the next restart of the Linker turns the calls on again.
With home-manager, remove the copy before the next switch.

With `--calls=false`, the Linker connects to no tether, and a task that starts then gets no socket of a name.
At its start it removes the sockets of the names of each task of its records, so each running task calls by `sealab.sock` with no new start.
A connection that a server holds goes on until it ends, also after an unbind of its name, because this Linker keeps no copy of it.
The server's library ends one with no call in progress after 30 seconds, and one with a call that stands still after 15 minutes: `sealab.py` and the package `service` alike.
The Linker states no end of such a connection, so its span stays open.
A task that ran while calls were off has no socket of a name until it starts again, also after a Linker with calls starts.

## The caps of the Linker

The Linker caps the live realms and tasks and the starts in flight: `sealab linker --max-realms` (default 128) and `--max-starts` (default 8).
`--max-realms` is at most 511, because the Runner lists at most 1023 tasks in one answer, and the host holds 512 ended tasks; a Linker with a greater cap does not start.
`--max-starts` has no such bound.
A `New`, a `Run` or a `Spawn` past a cap gets `unavailable`, and the message names the cap and its value.
A realm can also have a bound of its own on the live realms and tasks below it, `realm new --live N` or `realm bind --live N` (see `docs/reference/realms.md`, "Names, labels, limits and depth").
Each realm and each daemon counts, and so does each task that is starting or running.
So a daemon whose task runs counts as two.
A task that ended and stays does not count: the host holds at most 512 ended tasks, and a realm or a task at most 64 of its own (see `docs/reference/tasks.md`, "A task's end").
The removal of a task, also of one that ended, counts until the Runner confirms it.

The Linker also bounds the open connections to each realm socket: `--max-connections` (default 256).
The bound is the same for every realm, the root's included, and each realm's connections count apart.
A connection above the bound gets `unavailable` and is closed, and another realm's socket still answers.
The Linker writes one line "connections refused" each time a socket reaches its bound.
The Linker also bounds the open calls of a socket, on all its connections, at 256, and one HTTP/2 connection carries at most 100 calls at once.
A call above the bound gets `unavailable`.
The Linker writes one line "calls refused" each time a socket reaches that bound.
The Linker also bounds the rate of the calls of the tasks of one realm together: 10,000 calls at once, and 1,000 a second after that.
A call above that waits until its turn (`docs/realm-contract.md`, "The caps").
A call on a connection that the Linker handed to a server is not under this bound.
The unit passes none of the three flags, so the defaults hold.

## The Runner's socket

The Linker states the caller's realm path in the header `Sealab-Realm` of each request that it forwards, and the root realm's path is `/`.
A service refuses a request without exactly one such header, so a direct call to the Runner's socket must give one.
No realm reaches the Runner's services, the host's socket included: only the operator, on the Runner's own socket:

```
curl -s --unix-socket $XDG_RUNTIME_DIR/sealab/runner/runner.sock -H 'Sealab-Realm: /' -d '{}' http://sealab/sealab.runner.Read/List
```

Whatever can reach a service's socket can state any realm path.
