# What sealab keeps on a host

This page is for an operator who asks what sealab keeps on a host, where, and with what bounds.
`docs/reference/install.md` says how to install it.
The host also keeps these, which this page does not describe:
the telemetry store in `$XDG_STATE_HOME/sealab/services`, the volumes of realms and the images in podman, the keys in `$XDG_CONFIG_HOME/sealab/secrets`, the unit files and the programs.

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
When the Runner cannot write that file, as on a full disk, the Runner that made the stop gives the end as `stopped` all the same, and a Runner that starts later gives it as an end by itself.

## A task

A task, attached or detached, with tethers or with none, has one unit, `sealab-realm-...-ID.service`, and no logger.
The unit's first process is a shell on the unit's line, which runs `podman --conmon PATH run --detach`, where PATH is `sealab-tether`: podman starts it in the place of `conmon`, its monitor, and ends.
`sealab-tether` is the unit's main process, and no `conmon` runs.
The unit has `Type=notify` and `NotifyAccess=all`: `sealab-tether` tells systemd its pid before the task can start, so a task that ends at once has its status too.
It takes its options from the variables of the unit, `SEALAB_TETHER_*`, which do not reach the task.
podman gives its monitor no `NOTIFY_SOCKET`, so that shell, before podman, gives the path of the unit's notify socket in `SEALAB_TETHER_NOTIFY`.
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
A write of the result that fails, as on a full disk, cuts the result: `sealab-tether` then fails at the task's end, and the task's log says `sealab: the result is cut: a write of it failed`.
So is a task whose unit systemd does not hold and whose `sealab-tether` left no `<id>.pid` beside the mark `<id>.run`: it never ran, as when the Runner ends between the slice and the unit of a start.
The Runner makes the mark before the slice, and a unit that ended with status 0, which systemd unloads, has left its pid.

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

The caller of `task run` without `--detach` holds one connection to the task, and the task's `sealab-tether` holds its other end (`docs/realm-contract.md`, "The call that carries a task").
The Runner makes the socket `task.sock`, with mode 0600, in the task's directory before it starts the task, and the unit hands the listening socket to `sealab-tether`, with the variables `SEALAB_TETHER_SERVE` and `SEALAB_TETHER_TASK`.
The Linker connects to that socket once and hands over the caller's connection, before the runtime starts.
The tether writes each part of a stream to its file first, and then sends it on that connection, and it takes the task's standard input from there.
No byte of the task passes the Runner or the Linker, so a restart of either ends no attached task.
When the connection ends before the task, the task gets SIGTERM, and `sealab-tether` writes on into the files.
The task's log then says `sealab: the call ended; the task is stopped`, unless a stop of the task reached `sealab-tether` first.
The task ends as `exited` or `failed`, and not as `stopped`.
A task that still runs 10 seconds after that SIGTERM gets SIGKILL from its `sealab-tether`.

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
`sealab-tether` gets that limit, or 4096 bytes when the limit is smaller, as its bound, which it rounds up to a block (see "A task"), and the Runner counts and sends its own limit of the file.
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
The Runner's unit mounts the realms directory read-write: the Runner checks that a realm directory is a directory and not a link, and it binds the socket `task.sock` of an attached task there.
It mounts the cgroup tree of your user manager read-only, at `/run/cgroup`, where the Runner reads the memory and the processor time of a task and of a realm.
Without the mount, no task and no realm shows a memory or a processor time.
The realms directory has mode 0700, and the Linker sets that mode when it starts.
This mode alone keeps another host user from a realm.
Each task's directory has mode 0711 and its socket has mode 0666, so that a process that is not root in its container can connect.
Every process in a task therefore holds the task's socket.

## The records of the Linker

The Linker keeps one record for each realm and each task in `$XDG_STATE_HOME/sealab/state` (by default `~/.local/state/sealab/state`), which its unit makes with mode 0700 and mounts at the same path, and which no task mounts.
The realm `sys`, which the Linker makes, has no record.
The directory must be on a disk: a realm comes back from its record after a reboot (see `docs/reference/tasks.md`, "A reboot").
A record holds what a restore needs: what the maker gave for a realm, a daemon or a task, the volumes that a realm owns, and how a task ended.
The Linker syncs each record to the disk, the file and then the directory, before the call that wrote it answers, and syncs the directory after the removal of a record.
A record is written once its rename is in place, because the next Linker reads that record: a sync of the directory that fails after the rename fails no call, and the journal says that a crash of the host can bring back the record before it.
When it starts, it rebuilds its realms and tasks from these records, so a restart of the Linker ends no realm and no task.
It serves each task as soon as it rebuilds it, and until the rebuild is whole, every call of `/sys/realm`, `/sys/service`, `/sys/task`, `/sys/version` and `/sys/volume` answers `unavailable`, "sealab is restarting".
`docs/reference/tasks.md`, "A task's end", says which commands ask again.

`sealab linker --check` says whether the Linker of that binary can start with the records of this host, so that an operator asks a new binary before the restart.
It reads the state directory, at the place of `units/sealab-linker.container` or at the one that `--state` names.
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
The realm `sys` and what it holds do not count.
A task that ended and stays does not count: the host holds at most 512 ended tasks, and a realm or a task at most 64 of its own (see `docs/reference/tasks.md`, "A task's end").
The removal of a task, also of one that ended, counts until the Runner confirms it.

The Linker also bounds the open connections to each realm socket: `--max-connections` (default 256).
The bound is the same for every realm, the root's included, and each realm's connections count apart.
A connection above the bound gets `unavailable` and is closed, and another realm's socket still answers.
The Linker writes one line "connections refused" each time a socket reaches its bound.
A connection that the Linker handed to a server leaves this count.
The Linker also bounds the asks with no answer yet and the open calls of names that it serves itself, on all connections of a socket, at 256 together.
One above the bound gets `unavailable`.
The Linker writes one line "calls refused" each time a socket reaches that bound.
The Linker also bounds the rate of the asks and of the calls of names that it serves itself, of the tasks of one realm together: 10,000 at once, and 1,000 a second after that.
One above that waits until its turn (`docs/realm-contract.md`, "The caps").
The unit passes none of the three flags, so the defaults hold.
To change a flag of the Linker or of the Runner on a host without the module of Nix, change the line `Exec` of `sealab-linker.container` or `sealab-runner.container` in `~/.config/containers/systemd`.
Then run `systemctl --user daemon-reload`, and `systemctl --user restart sealab-linker` or `systemctl --user restart sealab-runner`.
The module of Nix writes these files itself, and has no option for `--output-limit`, `--max-realms`, `--max-starts` or `--max-connections`.
`sealab host install` and `sealab host uninstall` refuse a unit file that changed after `sealab host install` wrote it.

## The Runner's socket

The Linker calls the Runner on a socket of HTTP that no realm holds, and states the caller's realm path in the header `Sealab-Realm`, where the root's path is `/`.
The Runner refuses a request without exactly one such header, so a direct call must give one.
No realm reaches the Runner's services, the host's socket included: only the operator, on the Runner's own socket:

```
curl -s --unix-socket $XDG_RUNTIME_DIR/sealab/runner/runner.sock -H 'Sealab-Realm: /' -d '{}' http://sealab/sealab.runner.Read/List
```

Whatever can reach the Runner's socket, or the socket of the telemetry unit, can state any realm path.

The Runner and the Linker each serve one socket for the whole host, and each connects to its socket before it starts.
When a program takes the connection, its queue is full, the socket is of another type, or the connect times out, the start fails with "another program serves the socket", before it reads a record, asks the host or changes a file: a second Linker or Runner, as one that an operator starts by hand, takes no socket of the first.
After any other error, as for a path that is too long, the start fails at the same point, and the message holds that error; only a refusal and "no such file" let the start go on.
A socket file that no program serves is replaced.
