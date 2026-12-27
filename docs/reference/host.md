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
At its start, the Runner checks that the directory is a directory and not a link, that it belongs to the Runner's user and has mode 0700, and that its file system can free a range of a file with `FALLOC_FL_PUNCH_HOLE`.
When a check fails, the Runner does not start, and its log says why.
No task mounts it.
The directory must be on a disk.
On a tmpfs, such as `$XDG_RUNTIME_DIR`, the pages of a file count against the memory limit that binds the task that writes them, and every task has one, so a task that prints much is killed by its own output.
Each task has one file for its standard output, `<id>`, with mode 0600.
A stop of the task puts an empty file `<id>.stopped` beside it.

## A detached task

A task that starts detached, with tethers or with none, has one unit, `sealab-realm-...-ID.service`, and no logger.
The unit's first process is `podman --conmon PATH run --detach`, where PATH is `sealab-tether`: podman starts it in the place of `conmon`, its monitor, and ends.
`sealab-tether` is the unit's main process, and no `conmon` runs.
The unit has `Type=notify` and `NotifyAccess=all`: `sealab-tether` tells systemd its pid before the task can start, so a task that ends at once has its status too.
It takes its options from the variables of the unit, `SEALAB_TETHER_*`, which do not reach the task.
podman gives its monitor no `NOTIFY_SOCKET`, so a shell on the unit's line, before podman, gives the path of the unit's notify socket in `SEALAB_TETHER_NOTIFY`.
`sealab-tether` leaves its pid in `<id>.pid`, which podman reads.
The unit's `PATH` is that of the user manager, as for the unit of the network of an attached task.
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

A task that an earlier Runner started keeps the units that it has, and is read, stopped and removed as before.
An earlier Runner started a detached task with no tethers as one unit of `sealab-tether run`, with `conmon` beside it.

## An attached task

A task of `task run` without `--detach`, and a task that an earlier Runner started with loggers, have `podman run` as the first process of their unit.
The Runner does not hand the file to an attached task: it reads the task's pipe and appends each part itself.
For a task that an earlier Runner started, the Runner opened the file with `O_APPEND` and handed the descriptor to the task's unit, and systemd gives it to each command of the unit as its standard output.
podman's log driver `passthrough` hands it to the container, so the stream reaches its file in the order of its writes.

The log of such a task is the work of a logger.
The task's standard error is a pipe, and the Runner starts the task's logger before the task: a second transient unit, `sealab-log-ID.service`, in the slice of the task's realm, so its work counts toward the limits of the realm.
The logger runs `sealab-tether log --keep 16777216 FILE` with the pipe as its standard input, where FILE is `<id>.log` in the directory of the kept output.
It appends each byte to the file, with mode 0600, and frees the blocks before the last 16 MiB: the size of the file counts every byte that the task wrote.
It runs while the Runner is down.
A write that fails, as on a full disk, drops its bytes, and the task goes on.
It ends by itself when the pipe has no writer left, also when the task's unit failed to start.
A stop of the slice ends the task first, and gives the logger 2 seconds to write what the pipe holds.
What the logger itself says goes to the journal: `journalctl --user -u sealab-log-ID` shows it.
The journal holds no log of a task and none of its standard output.
sealab keeps no order between the two streams.
Where the task appends to `<id>` itself, the file of a task whose user is not root belongs to a sub-uid of the host user.
The files that `sealab-tether` writes belong to the host user.

## The files and units of a task's tethers

An attached task that has tethers has a second unit, `sealab-tether-ID.service`, in its slice, which runs `sealab-tether`.
A second logger, `sealab-tetherlog-ID.service`, in the same slice, writes the facts of its tethers to `<id>.facts` in the directory of the kept output, as the first writes the log.
A detached task has neither unit.
A process list shows each of the four processes that `sealab-tether up` starts for a task's network as `sealab-tether TEXT:`, where TEXT is the path of the task's realm, then the task's label, the daemon's name, or the id: at most 128 bytes, with `?` for each byte that is no printable ASCII.
`sealab-tether` makes the task's network namespace at `tethers.d/ID`, in the directory of the kept output, with a second file `ID.lock` beside it.
`Output` of `tether` reads `<id>.facts` as it reads the log.
A removal of the task removes the files, and the Runner removes each file of tethers whose task is gone, as it does for the kept output.

## The bounds of a result and of a log

The size of `<id>` is the count of every byte that the task printed on standard output.
One limit binds the file and the answer of the log, 1 MiB by default and at most 1 GiB: `sealab runner --output-limit BYTES` changes the figure.
`<id>` is the task's result, and keeps its first bytes, and the bytes after them are dropped and counted, so that a result is whole or known to be cut.
For a detached task, `sealab-tether` writes no byte past the bound that it got, at least 4096 bytes, and the Runner counts and sends its own limit of the file.
For each other task, the Runner frees whole blocks beyond the kept prefix with `FALLOC_FL_PUNCH_HOLE`.
The log is the file `<id>.log`, and `Output` of `stderr` gives its end: its last bytes, at most the limit, from the first line that begins among them.
With a `lines` above 0, it gives at most that many last lines, so that `task list` reads the last 64 lines of each log, enough to pass over blank ones, and not the whole end; a `lines` of 0 sets no bound on lines.
The Runner reads the file itself, from the first byte that `lseek` with `SEEK_DATA` gives.
The host keeps the last 16 MiB of each log until the task is removed.
A Runner with a larger limit than the one that freed a file keeps no byte of a hole: the kept prefix of `<id>` ends at its first hole.
While a task that appends to its file prints fast, the file can pass the limit for a moment, by about 40 MB when the task prints 1.4 GB a second.
A Runner that is down loses no byte and stops no task, and such a file grows on the disk until it starts again.
A task of `task run` without `--detach` is the exception: a stop of the Runner cuts its call, and the Linker then stops the task.
Such a task that prints fast on standard output while the Runner is down can fill the disk: this is a known limit of the design.
A detached task cannot, because `sealab-tether` holds its bound.

## The end of a file

The names of the task's files, its logs and `<id>.pid` among them, go when the task is removed; a follower that has the file open keeps its blocks until its follow ends.
After its start, the Runner removes each file whose task is gone, once it has a listing of the tasks that no reload of systemd overlapped: during a reload, a task that runs is missing from a listing for a while.
A file that the removal cannot remove is tried again at each pass, and until it is gone, `Start` refuses its id.
A task's stop commands (`podman rm`) run under `systemd-cat`, so that their warning and the container's name go to the journal, as `sealab-stop`, and not into the task's output.
`sealab runner --systemd-cat PATH` names it, and the default is `/usr/bin/systemd-cat`.

## The directories and the sockets of realms

The Runner gives each task its directory, `$XDG_RUNTIME_DIR/sealab/realms/<id>`, and podman reads that path on the host.
The Runner's unit mounts the realms directory read-only, so that the Runner can check that a realm directory is a directory and not a link.
It mounts the cgroup tree of your user manager read-only too, at `/run/cgroup`, where the Runner reads the memory of a task and of a realm.
Without the mount, no task and no realm shows a memory.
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
When it starts, it rebuilds its realms and tasks from these records, so a restart of the Linker ends no realm and no task, except that a task of `task run` without `--detach` ends with its call.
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
The unit passes none of the three flags, so the defaults hold.

## The Runner's socket

The Linker states the caller's realm path in the header `Sealab-Realm` of each request that it forwards, and the root realm's path is `/`.
A service refuses a request without exactly one such header, so a direct call to the Runner's socket must give one.
No realm reaches the Runner's services, the host's socket included: only the operator, on the Runner's own socket:

```
curl -s --unix-socket $XDG_RUNTIME_DIR/sealab/runner/runner.sock -H 'Sealab-Realm: /' -d '{}' http://sealab/sealab.runner.Read/List
```

Whatever can reach a service's socket can state any realm path.
