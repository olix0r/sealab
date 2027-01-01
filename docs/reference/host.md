# What sealab keeps on a host

This page tells operators what sealab keeps on a host, where sealab stores it, and what bounds apply.
`docs/reference/install.md` explains how to install sealab.
The host also keeps the following, which this page does not describe: the telemetry store in `$XDG_STATE_HOME/sealab/services`, the store of secrets in `$XDG_STATE_HOME/sealab/state/secrets` (`docs/reference/volumes.md`, "A secret that the host stores"), realm volumes and the images in podman, keys in `$XDG_CONFIG_HOME/sealab/secrets`, unit files, and programs.

## The seccomp profile of tasks

Each task runs under a seccomp profile included in the Runner binary, not under the host's default podman profile (`docs/realm-contract.md`, "The socket").
The Runner writes this profile to `seccomp.json` in the kept output directory, where podman reads it.
Each time a task starts, the Runner rewrites `seccomp.json` unless the file already contains that Runner's profile.
If the Runner cannot write `seccomp.json`, the task fails to start, and the Runner's log reports the path and the reason.

## The kept output

The Runner stores each task's standard output in `$XDG_STATE_HOME/sealab/output` (by default `~/.local/state/sealab/output`).
The Runner unit creates this directory with mode 0700 and mounts it at the same path.
When the Runner starts, it checks that the directory is a directory (not a link), belongs to the Runner's user, and has mode 0700.
It also checks that the directory's file system can free a file range with `FALLOC_FL_PUNCH_HOLE` and reports that range as a hole to `SEEK_DATA`.
If any check fails, the Runner does not start, and its log reports the reason.
Tasks do not mount this directory.
The directory must be on a disk.
On a tmpfs, such as `$XDG_RUNTIME_DIR`, file pages count against the writing task's memory limit.
Every task has a memory limit, so a task that prints large output is killed by its own output.
Each task has one standard output file, `<id>`, with mode 0600.
Stopping a task creates an empty file `<id>.stopped` beside `<id>`.
When the Runner cannot write `<id>.stopped`, as on a full disk, the Runner that made the stop still reports the end as `stopped`, and a Runner that starts later reports it as an end by itself.

## podman's service

The Runner asks podman for the lists of volumes, containers and images, and for the inspection of an image, through podman's API.
It inspects the image of a word of the root when the host binds the word, and not at a start of a task (`docs/reference/realms.md`, "The words of the root").
It runs `podman tag` and `podman untag` in units, to keep those images.
At its start, the Runner starts `podman system service --time=0` as the unit `sealab-podman.service`, and waits up to 30 seconds for it to answer before it serves.
When the service does not answer by then, a Runner with `--sealab-image` does not start, because it cannot read the ID of that image, and systemd starts the Runner again; a Runner without the flag serves, and its log says that the service does not answer yet.
The service listens on `podman.sock` in the kept output directory, with mode 0600.
The socket gives all of the account's podman, so only the Runner mounts its directory.
The path of the socket is at most 107 bytes, or the Runner does not start.
The unit ends when the Runner ends, however it ends, because the Runner holds the other end of the unit's standard input.
systemd starts the service again, after 1 second, each time it fails.
While the service does not answer, each start of a task with a volume, each bind of an image word of the root, the list of the host's volumes, and the making and removal of a volume get `unavailable`.
The removal of a realm answers with `done` false: the removal goes on, and the Linker tries it again until the service answers.
A query that gets no answer in one minute counts as no answer.
The Runner does not ask by another way.
The Runner's log names the unit once each time that the service is lost.
`journalctl --user -u sealab-podman.service` shows what podman says.
A unit that an operator stops does not start again: restart the Runner to start it.
Each other command of podman runs in a unit: a task's `podman run` and its stop commands in the task's own unit, and each other command in a transient unit that ends with it.

## A task

Every task, attached or detached and with or without tethers, runs in one unit, `sealab-realm-...-ID.service`, and has no logger.
The unit's first process is a shell on the unit's line that runs `podman --conmon PATH run --detach`, where PATH is `sealab-tether`.
podman starts `sealab-tether` instead of `conmon` (its monitor) and exits.
`sealab-tether` becomes the unit's main process, and `conmon` does not run.
The unit uses `Type=notify` and `NotifyAccess=all`.
`sealab-tether` reports its PID to systemd before the task can start, so even a task that ends immediately still has a status.
`sealab-tether` reads its options from the unit's `SEALAB_TETHER_*` variables, which do not reach the task.
Because podman does not pass `NOTIFY_SOCKET` to its monitor, the shell sets `SEALAB_TETHER_NOTIFY` to the unit's notify socket path before running podman.
`sealab-tether` writes its PID to `<id>.pid`, which podman reads.
The unit uses the user manager's `PATH`.
`sealab-tether` writes the task's result to `<id>` and the log to `<id>.log`; the Runner creates both files empty beforehand.
`sealab-tether` exits with the task's status after writing the last byte of both streams.
It writes the result up to the bound, rounded up to a block, and only counts bytes beyond that bound.
It keeps the last 16 MiB of the log.
The work of `sealab-tether` counts toward the task's realm limits.
The empty file `<id>.run` indicates that a signal ending the unit's main process is a `sealab-tether` failure, even to a Runner that starts later.
Before starting a task, the Runner asks the host whether `sealab-tether` is a regular file that the Runner can run, and refuses to start the task if it is not.
podman silently falls back to `conmon` for a missing path.
The Runner makes its asks of the host and its queries of podman's service for a start at the same time where one does not need the answer of another, such as the two lists of volumes and the ask for `sealab-tether`.
When two of them fail, the start gets the error of the one that comes first in a fixed order: the volumes and their directories, the certificates, the image, `sealab-tether`, then `runsc`.
The unit's standard error appends to `<id>.log`.
As a result, the log also contains podman's errors when a task cannot start (such as for a missing image), output from `sealab-tether`, and sealab's messages about a volume part and about `/dev/kvm`.
When `sealab-tether` fails or is killed, the task is `failed` with the reason `tether` and has no exit status.
A failed write of the result, as on a full disk, cuts the result: `sealab-tether` then fails at the task's end, and the task's log says `sealab: the result is cut: a write of it failed`.
A task is also `failed` with the reason `tether` when systemd does not hold its unit and its `sealab-tether` left no `<id>.pid` beside the mark `<id>.run`: the task never ran, as when the Runner ends between a start's slice and its unit.
The Runner makes the mark before the slice, and a unit that ended with status 0, which systemd unloads, has left its pid.

A task with tethers has its network in the same unit.
`sealab-tether` starts `sealab-tether up` as a child process to create the task's network in `tethers.d/ID` (inside the kept output directory), and `sealab-tether` writes the tether facts to `<id>.facts`.
The Runner creates both files empty beforehand.
If the network ends while the task is running, the task's log records `sealab: the network of this task ended, so the task ends`, and the task is `failed` with the reason `tether`.
If the network does not start, the task fails to start.

A process list, such as `ps`, shows one short row for each `sealab-tether` process of a task.
The first argument of each process is only `sealab-tether`, and the remainder of the row is its second argument, so a process list that shows the program name, such as `htop`, shows the whole row.
The kernel process name in `/proc/PID/comm` is `sealab-tether`.
The unit's main process shows `sealab-tether TEXT`, and `sealab-tether up` shows `sealab-tether TEXT: network: ` followed by the rules.
The four processes below `sealab-tether up` show `sealab-tether TEXT: gate`, or the same format with `opener`, `resolver`, or `mover` in place of `gate`.
TEXT is the task's realm path followed by the task's label, the daemon's name, or the task ID, up to 128 bytes, with `?` replacing each byte that is not printable ASCII.
When the label or daemon name matches the last name in the realm path, TEXT is only the path, such as `sealab/arb` for daemon `arb` in realm `sealab/arb`.
A row longer than the process's arguments is truncated to fit them, so a long TEXT can truncate the rules.
A task without tethers has only the single row for its main process.

## An attached task

When a caller runs `task run` without `--detach`, the caller keeps one end of a connection to the task, and the task's `sealab-tether` keeps the other end (`docs/realm-contract.md`, "The call that carries a task").
Before starting the task, the Runner creates the socket `task.sock` with mode 0600 in the task's directory.
The unit passes this listening socket to `sealab-tether` using the variables `SEALAB_TETHER_SERVE` and `SEALAB_TETHER_TASK`.
Before the runtime starts, the Linker connects to `task.sock` once and hands over the caller's connection.
`sealab-tether` writes each part of a stream to its file first, then sends it on the connection, and reads the task's standard input from that connection.
Task bytes do not pass through the Runner or the Linker, so restarting either one does not end an attached task.
If the connection ends before the task does, the task receives SIGTERM, and `sealab-tether` keeps writing to the files.
The task's log then records `sealab: the call ended; the task is stopped`, unless a stop for the task reached `sealab-tether` first.
The task ends as `exited` or `failed`, not `stopped`.
If the task is still running 10 seconds after that SIGTERM, `sealab-tether` sends it SIGKILL.

## A task under sandbox

A task under `sandbox` runs under `runsc`, the runtime of gVisor (`docs/realm-contract.md`, "A realm under `sandbox`").
The Runner takes the option `--sealab-runsc PATH`, the absolute path of `runsc` on the host, as it takes `--sealab-tether`.
`sealab host install` writes the option into the Runner's unit when the `PATH` holds `runsc`.
`Version` of the Runner says `sandbox`, which is true when the Runner has a path.
A Runner with no path refuses each start under `sandbox` with `unavailable`, and no start under `sandbox` runs with another runtime.
The unit of such a task is the unit of "A task", with these differences:

- The unit's line runs podman in `podman unshare /bin/sh`, with `--runtime PATH` and the flags of `runsc`.
  `ignore-cgroups`: `runsc` makes no cgroup, and its processes stay in the unit of the task, where the limits of the realm bind them and a stop or a kill of the unit ends them.
  `host-uds=open`: the task connects to its socket, which a process of the host holds.
  `host-uds=all` in its place for a task that serves a name, so that the host connects to the socket that the task binds, and for an attached task.
  `network=none`: a task with neither a tether nor a network word has gVisor's own network stack with a loopback interface, `lo`, alone.
  A task with a tether or with a network word has no network flag of `runsc`, and its stack takes the interfaces of the task's namespace.
- The image `sealab` comes to `/run/sealab-bin` by a bind, read-only.
  podman gives an image mount to the runtime as a mount of the type `overlay`, and `runsc` does not make it.
  So the unit's shell mounts the image with `podman image mount` and gives the run a bind of that mount.
  The image is the one that the Runner found at its start, so a task that starts after an install of a new sealab has the files of the new image.
- A part of a volume comes by a bind too.
  `runsc` cannot bind the descriptor that the script of parts gives podman.
  So the unit's shell binds each descriptor to a directory below `sandbox.d/ID`, beside the seccomp profile in the output directory, and gives podman that directory.
  No task writes `sandbox.d`.
- The unit unmounts the image and the parts in `ExecStopPost`, after the processes of the task end.
  The shell unmounts the image only when it cannot write the mark of that mount.
  It unmounts nothing else, because systemd can kill it at any point.
  A stop signals the unit's main process, which is `podman unshare` and not the shell.
  systemd then kills the shell, so a stop between the mount of the image and the mark of that mount leaves the image mounted.
  A `SIGKILL` between the two leaves it mounted too.
  So does one between the removal of the mark and the unmount.
  When the Runner starts, it removes the directory in `sandbox.d` of each task that has no unit.
- Before the start, the Runner asks the host whether `runsc` is a regular file that the Runner can run, as it asks for `sealab-tether`.
  When it is not, the Runner logs the path, and the task fails at its start with status 5 and one line in its log that names the path.
  A task for which podman does not mount the image `sealab` fails at its start with status 5 too, and its log holds what podman said and then one line of sealab that says so.
  A start that cannot mark its mount of the image `sealab` fails as a task with status 5 too, and one line in its log says so.
  A task with a part of a volume that the shell cannot bind fails at its start with status 5 too, and one line in its log names `/vol/NAME`.
- A start under `sandbox` that names a device is refused.

## A task that an earlier Runner started

The Runner creates, reads, and follows only one form of task, described in "A task".
The Runner does not use separate rules to read the log, result, or state of a task in another form.
As a result, what the Runner reports about a task in another form that is still running can be incomplete.
Any unit in another form that is still running below a realm is stopped and removed with its slice, like every other unit below a slice.

## The files of a task's tethers

`sealab-tether` creates the task's network namespace at `tethers.d/ID` in the kept output directory, with a second file `ID.lock` beside it.
`Output` for `tether` reads `<id>.facts` in the same way it reads the log.
Removing the task deletes these files.
The Runner also removes any tether file whose task is gone, just as it does for kept output.

## The bounds of a result and of a log

The size of `<id>` is the total count of bytes that the task printed on standard output.
One limit applies to both `<id>` and the log response: 1 MiB by default, and at most 1 GiB.
You can change this limit with `sealab runner --output-limit BYTES`.
`<id>` stores the task's result: it keeps the first bytes, and later bytes are dropped and counted, so a result is either complete or known to be truncated.
`sealab-tether` receives that limit (or 4096 bytes if the limit is smaller) as its bound and rounds it up to a block (see "A task").
The Runner counts and sends up to its own limit from the file.
The log is stored in `<id>.log`, and `Output` for `stderr` returns the end of that file: the last bytes up to the limit, starting from the first line that begins within those bytes.
When `lines` is greater than 0, `Output` returns at most that many trailing lines, which lets `task list` read the last 64 lines of each log (enough to skip blank lines) instead of the entire tail.
A `lines` value of 0 does not bound the number of lines.
The Runner reads the log file directly, starting from the first byte returned by `lseek` with `SEEK_DATA`.
The host keeps the last 16 MiB of each log until the task is removed.
A Runner with a larger limit than the one that bounded a file does not keep any bytes from a hole: the kept prefix of `<id>` ends at its first hole.
Each task has a `sealab-tether` that enforces its bound, whether or not the Runner is running.

## The end of a file

When a task is removed, its filenames (including its logs and `<id>.pid`) are unlinked; a follower that still has a file open keeps its blocks until the follow ends.
After starting, the Runner removes each file whose task is gone once it obtains a task listing that did not overlap a systemd reload.
During a systemd reload, a running task is temporarily missing from the listing.
If a file cannot be removed, the Runner retries deleting it during each later removal and the next time the Runner starts; until the file is gone, `Start` refuses its ID.
The unit of a task removes its container with `podman rm` in `ExecStopPost`, which systemd runs after every end of the unit, also of a unit that never became active.
A stop of a running task also removes it in `ExecStop`, so that the task gets `SIGTERM` and then time to end.
`ExecStop` runs no `podman` when the task's main process has exited, so a task that ends by itself has one `podman rm`.
A task's stop commands (`podman rm`) run under `systemd-cat`, so any warning and the container name go to the journal as `sealab-stop` instead of into the task's output.
Use `sealab runner --systemd-cat PATH` to set the path to `systemd-cat` (default: `/usr/bin/systemd-cat`).

## The directories and the sockets of realms

The Runner gives each task the directory `$XDG_RUNTIME_DIR/sealab/realms/<id>`, and podman reads that path on the host.
The Runner unit mounts the realms directory read-write.
The Runner checks that each realm directory is a directory (not a link), and binds `task.sock` there for attached tasks.
The Runner unit mounts your user manager's control group (cgroup) tree read-only at `/run/cgroup`, where the Runner reads the memory and processor time of each task and realm.
Without this mount, tasks and realms do not report memory or processor time.
The Linker sets mode 0700 on the realms directory when it starts.
Only this directory mode keeps other host users out of a realm.
Each task's directory has mode 0711 and its socket has mode 0666, so non-root processes inside the container can connect.
Therefore, every process in a task holds the task's socket.

## The records of the Linker

The Linker keeps one record for each realm and task in `$XDG_STATE_HOME/sealab/state` (by default `~/.local/state/sealab/state`).
The Linker unit creates this directory with mode 0700 and mounts it at the same path; tasks do not mount it.
The `sys` realm, which the Linker creates, has no record.
The state directory must be on a disk, because realms come back from their records after a reboot (see `docs/reference/tasks.md`, "A reboot").
Each record contains what restoration needs: what the maker gave for a realm, daemon, or task, the volumes a realm owns, and how a task ended.
Before the call that wrote a record returns, the Linker syncs the record file and then the state directory to disk.
The Linker also syncs the directory after removing a record.
A record counts as written once its rename completes, because the next Linker reads that file.
If syncing the directory fails after the rename, the call does not fail, and the journal records that a host crash can bring back the previous record.
When the Linker starts, it rebuilds its realms and tasks from these records, so restarting the Linker does not end any realm or task.
The Linker serves each task as soon as it rebuilds that task.
Until the rebuild completes, every call to `/sys/realm`, `/sys/service`, `/sys/task`, `/sys/version`, and `/sys/volume` returns `unavailable` with the message "sealab is restarting".
`docs/reference/tasks.md`, "A task's end", explains which commands retry.

`sealab linker --check` reports whether that binary's Linker can start with this host's records, letting you test a new binary before restarting.
It reads the state directory configured in `units/sealab-linker.container`, or the directory named by `--state`.
It runs the startup read path (`Check` in `internal/linker/check.go`): it writes nothing and does not create directories, open sockets, or contact the running Linker or the Runner.
Because the running Linker writes concurrently, a refusal counts only when three reads, half a second apart, return it.
On a refusal, the command prints the Linker's line, with the way out, and exits with status 1.
If the check cannot run (for example, without read permission), it reports that and exits with status 0.
A record that is held on startup is not a refusal, because the Linker still starts.
The check does not detect problems that startup encounters after reading records: a Runner that does not list its tasks, a directory that cannot be created or modified, or a socket that cannot be bound.
Refusing a record never requires the Runner: startup queries the Runner before checking the realms, and any realm that fails a check is held.

## The caps of the Linker

The Linker caps both live realms and tasks (`sealab linker --max-realms`, default 128) and starts in flight (`--max-starts`, default 8).
`--max-realms` can be at most 511, because the Runner lists at most 1023 tasks in one response and the host keeps up to 512 ended tasks.
A Linker configured with a higher `--max-realms` cap does not start.
`--max-starts` has no upper bound.
A `New`, `Run`, or `Spawn` request that exceeds a cap returns `unavailable`, with a message naming the cap and its value.
A realm can also have its own bound on the live realms and tasks below it using `realm new --live N` or `realm bind --live N` (see `docs/reference/realms.md`, "Names, labels, limits and depth").
Each realm, each daemon, and each starting or running task counts.
Therefore, a daemon with a running task counts as two.
The `sys` realm and what it contains do not count.
A task that ended and remains does not count.
Instead, the host keeps at most 512 ended tasks, and each realm or task keeps at most 64 ended tasks of its own (see `docs/reference/tasks.md`, "A task's end").
Removing a task, including one that ended, counts until the Runner confirms the removal.

The Linker also bounds open connections to each realm socket with `--max-connections` (default 256).
The Linker applies the same bound to every realm, including the root, and counts each realm's connections separately.
A connection over the bound receives `unavailable` and is closed, while other realm sockets continue to answer.
The Linker logs one "connections refused" line each time a socket reaches its bound.
A connection that the Linker handed to a server leaves this count.
Across all connections on a socket, the Linker bounds unanswered asks and open calls to names that the Linker serves itself to 256 combined.
An ask or call above that bound receives `unavailable`.
The Linker logs one "calls refused" line each time a socket reaches that bound.
The Linker also rate-limits asks and calls to names that the Linker serves itself across all tasks in a realm combined: 10,000 at once, and 1,000 per second after that.
An ask or call above that rate waits for its turn (`docs/realm-contract.md`, "The caps").
The Linker unit does not pass any of these three flags, so the defaults apply.
To change a Linker or Runner flag on a host without the Nix module, edit the `Exec` line in `sealab-linker.container` or `sealab-runner.container` under `~/.config/containers/systemd`.
Then run `systemctl --user daemon-reload`, followed by `systemctl --user restart sealab-linker` or `systemctl --user restart sealab-runner`.
The Nix module writes these files itself and has no option for `--output-limit`, `--max-realms`, `--max-starts`, or `--max-connections`.
`sealab host install` and `sealab host uninstall` refuse any unit file that changed after `sealab host install` wrote it.

## The Runner's socket

The Linker calls the Runner over an HTTP socket that no realm has, stating the caller's realm path in the `Sealab-Realm` header (`/` for the root).
The Runner refuses any request without exactly one `Sealab-Realm` header, so a direct call must include it.
Realms cannot reach the Runner's services, not even through the host's socket; only the operator can reach them, on the Runner's own socket:

```
curl -s --unix-socket $XDG_RUNTIME_DIR/sealab/runner/runner.sock -H 'Sealab-Realm: /' -d '{}' http://sealab/sealab.runner.Read/List
```

Anything that can reach the Runner's socket or the telemetry unit's socket can state any realm path.

The Runner and the Linker each serve one socket for the whole host, and each connects to its socket before it starts.
When a program takes the connection, its queue is full, the socket is of another type, or the connect times out, the start fails with "another program serves the socket", before it reads a record, asks the host or changes a file: a second Linker or Runner, as one that an operator starts by hand, takes no socket of the first.
After any other error, as for a path that is too long, the start fails at the same point, and the message holds that error; only a refusal and "no such file" let the start go on.
A socket file that no program serves is replaced.
