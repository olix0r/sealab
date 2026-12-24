# What sealab keeps on a host

This page is for an operator who asks what sealab keeps on a host, where, and with what bounds.
`docs/reference/install.md` says how to install it.

## The paths of the two units

The Runner's and the Linker's units use paths under `$XDG_RUNTIME_DIR/sealab` that are the same inside the container and on the host.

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
Each task has one file, `<id>` for its standard output, with mode 0600.
The Runner opens the file with `O_APPEND` and hands the descriptor to the task's unit, and systemd gives it to each command of the unit as its standard output.
podman's log driver `passthrough` hands it to the container, so the stream reaches its file in the order of its writes.

## The log and the journal

The task's standard error is a pipe, and the Runner starts the task's logger before the task: a second transient unit, `sealab-log-ID.service`, in the top slice.
The Runner runs `journalctl` and the logger runs `cat`, by default `/usr/bin/journalctl` and `/usr/bin/cat`.
`sealab runner --journalctl PATH` and `--cat PATH` name other paths, as `--podman` and `--systemd-cat` do for their programs.
The logger runs `cat` with the pipe as its standard input and the journal as its standard output, with the task's id as its identifier and the priority `info`, and it takes no priority from a line.
It ends by itself when the pipe has no writer left, also when the task's unit failed to start.
An operator reads the log with `journalctl --user -t ID`, with the task's id.
For a task that `StartForeground` started, the Runner hands the unit three pipes: one for its standard input, one in place of `<id>` for its standard output, and one for its standard error.
The unit writes nothing to `<id>`: the Runner appends each part of the standard output to `<id>` itself, before it sends the part to the caller of `StartForeground` in an output frame, so `Output` gives it and the limit binds it as for any task.
The Runner writes each part of the standard error to the logger's pipe itself, before it sends the part in a log frame, so the journal holds the log and `Output` gives it as for any task.
The order between the two streams is lost: a parent that wants the lines of both in place does not get them.
With the runtime crun, podman gives the file to the container's user: the file of a task whose user is not root belongs to a sub-uid of the host user, and any task can change the mode of its own file.
systemd never opens the file by its path, so the owner and the mode of the file do not change how a task ends or stops.
The Runner reads and frees the file as root of podman's user namespace, in its container, where every sub-uid is mapped.
So nothing of a task's standard output reaches the journal.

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
A write to the directory wakes the Runner, which frees within about 1 ms, and it also looks every 50 ms.
While a task prints fast, its file holds at most the limit, 256 KiB of slack, one block, and what the task writes in about 1 ms; a task that printed 50 MiB at about 1 GB/s held at most 2 MiB on the disk.
A Runner that is down loses no byte and stops no task, and the file grows on the disk until it starts again.
A task of `task run` without `--detach` is the exception: a stop of the Runner cuts its call, and the Linker then stops the task.
A task that prints fast on standard output while the Runner is down can fill the disk: this is a known limit of the design.
It keeps nothing of this in memory: after a restart it goes on from the file.

## A follow

A follow of `Output` of standard output reads the file as it grows, and ends when the task's unit has ended and the follow has read it to the limit.
It sends the bytes that the Runner keeps when the follow starts, from the byte that `from` names when the call has one, and each byte after, and no byte at or past the limit.
A follow of standard output past the limit moves no byte until the task ends.
A follow of standard error sends the end of the log, and then reads the journal with `journalctl --follow --synchronize-on-exit=yes` after the newest entry that it sent, and sends each entry as it comes.
When the task has ended, the Runner stops that unit, reads its output to the end, and ends the answer cleanly.
Any other end of the read cuts the answer.
A line that the logger has not yet written when that stop comes is missing from the follow, and not from the journal.
All the followers of one task, of both streams, share one check of the task's end.
The check belongs to the task's id and to the identity of its file `<id>`, so that an id that comes back gets a check of its own while a follower of the removed task holds on.
A follow of standard output holds back nothing: the Runner never frees a byte of it below the limit, and a task never waits for a reader.
A follow promises an exact output for a task that only appends to its output.
A task that truncates its file below a size that a follow knew cuts the follow, as the Runner counts a truncation as a cut elsewhere: a shrink that the follow sees is a cut.
A task that truncates and writes again between two looks of a follow is not seen.
A stop of the Runner cuts each follow at once: a follow checks for the stop between two parts that it sends, and before it ends cleanly, and the stop ends a write that is blocked by a deadline on it, so that a follower that reads nothing does not hold the stop.
A new follow after a start of the Runner serves the kept bytes, from the byte that its `from` names.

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
The realms directory has mode 0700, and the Linker sets that mode when it starts.
This mode alone keeps another host user from a realm.
Each task's directory has mode 0711 and its socket has mode 0666, so that a process that is not root in its container can connect.
Every process in a task therefore holds the task's socket.

## The records of the Linker

The Linker keeps one record for each realm and each task in `$XDG_STATE_HOME/sealab/state` (by default `~/.local/state/sealab/state`), which its unit makes with mode 0700 and mounts at the same path, and which no task mounts.
The directory must be on a disk: a realm comes back from its record after a reboot (see `docs/reference/tasks.md`, "A reboot").
A record holds the parent, the realm's name or the task's label, the names and what each is bound to, the limits, and a realm's attributes, its image words and their sources, and a realm's volumes, the names of the volumes that it owns, its environment and working directory; a new task record holds the full image name and the word its caller gave, and a record from an earlier Linker can lack the word; a task's record also holds whether it holds the names of what it runs in, and the time of its end.
The Linker syncs each record to the disk, the file and then the directory, before the call that wrote it answers, and syncs the directory after the removal of a record.
A record is written once its rename is in place, because the next Linker reads that record: a sync of the directory that fails after the rename fails no call, and the journal says that a crash of the host can bring back the record before it.
When it starts, it rebuilds its realms and tasks from these records, so a restart of the Linker ends no realm and no task, except that a task of `task run` without `--detach` ends with its call, and that the Linker stops the task of a daemon whose own directory holds a directory `serve` (`docs/realm-contract.md`, "The socket").
It serves each task as soon as it rebuilds it, and until the rebuild is whole, every call of `sealab.realm`, `sealab.task` and `sealab.volume` answers `unavailable`, "sealab is restarting".
During a rebuild, `task wait` retries Wait, a plain `task output` retries an Output request that answers `unavailable` for about ten seconds, and a follow asks again after a cut.
After it copies both streams, `task output` calls `Show` to learn whether the Runner cut the result, and asks again after `unavailable` in the same way; any other error of that call is the command's error.
`task run` does not send its call again: after a restart of the Linker, it ends with `unavailable`.

## The caps of the Linker

The Linker caps the live realms and tasks and the starts in flight: `sealab linker --max-realms` (default 128) and `--max-starts` (default 8).
`--max-realms` is at most 511, because the Runner lists at most 1023 tasks in one answer, and the host holds 512 ended tasks; a Linker with a greater cap does not start.
`--max-starts` has no such bound.
A `New`, a `Run` or a `Spawn` past a cap gets `unavailable`, and the message names the cap and its value.
Each realm counts, and so does each task that is starting or running.
A task that ended and stays does not count: the host holds at most 512 ended tasks, and a realm or a task at most 64 of its own (see `docs/reference/tasks.md`, "A task's end").
The removal of a task, also of one that ended, counts until the Runner confirms it.

The Linker also bounds the open connections to each realm socket: `--max-connections` (default 256).
The bound is the same for every realm, the root's included, and each realm's connections count apart.
A connection above the bound gets `unavailable` and is closed, and another realm's socket still answers.
The Linker writes one line "connections refused" each time a socket reaches its bound.
The Linker also bounds the open calls of a socket, on all its connections, at 256, and one HTTP/2 connection carries at most 100 calls at once.
A call above the bound gets `unavailable`.
The Linker writes one line "calls refused" each time a socket reaches that bound.
The unit passes none of the three flags, so the defaults hold.

## The Runner's socket

The Linker states the caller's realm path in the header `Sealab-Realm` of each request that it forwards, and the root realm's path is `/`.
A service refuses a request without exactly one such header, so a direct call to the Runner's socket must give one.
No realm reaches the Runner's services, the host's socket included: only the operator, on the Runner's own socket:

```
curl -s --unix-socket $XDG_RUNTIME_DIR/sealab/runner/runner.sock -H 'Sealab-Realm: /' -d '{}' http://sealab/sealab.runner.Read/List
```

Whatever can reach a service's socket can state any realm path.
