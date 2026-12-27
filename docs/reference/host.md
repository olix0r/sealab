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
The Runner opens the file with `O_APPEND` and hands the descriptor to the task's unit, and systemd gives it to each command of the unit as its standard output.
podman's log driver `passthrough` hands it to the container, so the stream reaches its file in the order of its writes.

## The log and the journal

The task's standard error is a pipe, and the Runner starts the task's logger before the task: a second transient unit, `sealab-log-ID.service`, in the top slice.
The Runner runs `journalctl` and the logger runs `cat`, by default `/usr/bin/journalctl` and `/usr/bin/cat`.
`sealab runner --journalctl PATH` and `--cat PATH` name other paths, as `--podman` and `--systemd-cat` do for their programs.
The logger runs `cat` with the pipe as its standard input and the journal as its standard output, with the task's id as its identifier and the priority `info`, and it takes no priority from a line.
It ends by itself when the pipe has no writer left, also when the task's unit failed to start.
An operator reads the log with `journalctl --user -t ID`, with the task's id.
sealab keeps no order between the two streams.
Nothing of a task's standard output reaches the journal.
The file of a task whose user is not root belongs to a sub-uid of the host user.

## The files and units of a task's tethers

A task that has tethers has a second unit, `sealab-tether-ID.service`, in its slice, which runs `sealab-tether`.
A process list shows each of the four processes that `sealab-tether up` starts for that network as `sealab-tether TEXT:`, where TEXT is the path of the task's realm, then the task's label, the daemon's name, or the id: at most 128 bytes, with `?` for each byte that is no printable ASCII.
`sealab-tether` makes the task's network namespace at `tethers.d/ID`, in the directory of the kept output, with a second file `ID.lock` beside it.
A second logger, `sealab-tetherlog-ID.service`, copies the facts of the tethers to the journal, with the identifier `tether-ID`.
`Output` of `tether` reads them as it reads the log.
A removal of the task removes the two files, and the Runner removes each file of tethers whose task is gone, as it does for the kept output.

## The bounds of a result and of a log

The size of `<id>` is the count of every byte that the task printed on standard output.
One limit binds the file and the answer of the log, 1 MiB by default: `sealab runner --output-limit BYTES` changes the figure.
`<id>` is the task's result, and keeps its first bytes: the Runner frees whole blocks beyond the kept prefix with `FALLOC_FL_PUNCH_HOLE` and counts the bytes as dropped, so that a result is whole or known to be cut.
The log is the task's standard error in the journal, and `Output` of `stderr` gives its end: the last lines that fit in the limit.
With a `lines` above 0, it gives at most that many last lines, so that `task list` reads one line of each log and not the whole end; a `lines` of 0 sets no bound on lines.
The Runner reads them with `journalctl --user --output=json --all --quiet --reverse`, which it runs as a unit on the host, with the match `_SYSTEMD_USER_UNIT=` and the logger's unit name.
The match is exact: `journalctl -u` also matches a field that any process of the user can set.
A log is lines: a blank line and a `\r` at a line's end do not come back, and a line above the journal's bound comes in parts that the Runner joins.
The journal can drop lines when the tasks of the host print fast: its rate limit is one for all tasks of the host's user, and nothing tells a caller.
The journal outlives the task: after the task's removal `Output` answers `not_found`, and the operator can still read the entries.
A Runner with a larger limit than the one that freed a file keeps no byte of a hole: the kept prefix of `<id>` ends at its first hole.
While a task prints fast, its file can pass the limit by a small part for a moment.
A Runner that is down loses no byte and stops no task, and the file grows on the disk until it starts again.
A task of `task run` without `--detach` is the exception: a stop of the Runner cuts its call, and the Linker then stops the task.
A task that prints fast on standard output while the Runner is down can fill the disk: this is a known limit of the design.

## The end of a file

The name of the file goes when the task is removed; a follower that has the file open keeps its blocks until its follow ends.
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
