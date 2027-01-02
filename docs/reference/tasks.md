# Tasks

## Realms and tasks

Each realm has a name given by its maker, which you use to act on the realm.
A realm name is unique among the realms directly below a realm or directly below the host.
A realm below another realm is named by a path, such as `daftpunk/helper`.
A realm has services, images, networks, devices, volumes, tethers, an environment, a working directory, and limits, and it has no process of its own.
A task is a program that runs in a realm, inside a container with a read-only root.
A task can write in `/tmp`, `/var/tmp`, `/dev/shm`, and any writable volume of its realm.
It has the realm's services under the same paths, and it has no devices unless they are named when starting the task.
A task that serves a name can also write in `/run/sealab/serve`, and a task that runs as root can also write in `/run` and `/dev`.
By default, a task uses the network of its realm's tethers, and it has no network when the realm has no tethers (`docs/reference/realms.md`, "A realm's tethers").
If a network of the realm is named when starting the task, the task uses that network instead (`docs/reference/realms.md`, "Networks of the host").
When a task has a device other than `/dev/kvm`, its root is not read-only (see `docs/reference/realms.md`, "A realm's devices").
A task of a realm under `sandbox` runs under gVisor's `runsc`, and `task run --sandbox` runs one task in that way in a realm that is not under it (`docs/reference/realms.md`, "A realm under sandbox").

```
bin/sealab realm new team-work --bind /s/messages=/main.anthropic --bind /sys/service --bind /sys/task --memory 4G \
    --image agent --image base
bin/sealab task run --realm team-work agent -- claude 'the task'
bin/sealab task run --detach --realm team-work --label probe base -- \
  sealab service list
bin/sealab task wait --realm team-work probe
bin/sealab realm remove team-work
```

`bin/sealab` is the binary built in "Install" in `docs/reference/install.md`, and `/main.anthropic` leads to the inference service added in "Install a service" in `docs/reference/inference.md`.
"The words of the images" in `install.md` gives the root the words `agent` and `base`.
The examples in "A task's end" use the realm `daftpunk` from "A realm's services" in `docs/reference/realms.md`.

Every task runs in a named realm.
By default, the host allows at most 128 live realms, daemons, and tasks combined, so `realm new` or `task run` can return `unavailable` because of load outside your realm (see `docs/reference/host.md`, "The caps of the Linker").
A realm can also have its own limit, `live_max`, on what lives in it and below it, and a start past that limit returns `unavailable` as well.
On the host, `task run` requires `--realm`.
Inside a realm, a task started without `--realm` runs in the caller's realm: it is directly below the caller, has the caller's services as the caller currently has them, and ends when the caller ends.
A task started with `--realm` belongs to that realm, regardless of who ran it: it has that realm's services, is bound by that realm's limits, and, with `--detach`, does not end when the task that ran it ends.
A task cannot narrow its own services: to give a task fewer services, the maker creates a realm that has fewer.
Each task has its own socket, its own realm path toward a service, and its own end.
Because slices nest, the limits of each realm above bind all of its tasks together.
An agent task finds its model at `/s/NAME`, such as `/s/messages` (see `docs/reference/agents.md`, "The proxy").
A task that has `/sys/task` can run tasks of its own, and a task that has `/sys/realm` can create realms below its own realm.
A task that has `/sys/task` can read itself by its ID with `Show`, while its own `List` omits it.

`sealab task run` runs a task and waits for it to end, while `sealab task run --detach` starts a task and returns (see "A task's end").

A realm that a task creates belongs to the task's realm, not to the task itself.
When a task in `outer` runs `sealab realm new nest`, it creates `outer/nest` below `outer`.
`outer/nest` binds only paths that `outer` has, has no limits of its own unless given, and remains after the task that created it ends.
It goes away when it is removed directly or when `outer` is removed.
The maker of `outer` acts on it as `outer/nest`, and any task in `outer` that has `/sys/realm` acts on it as `nest`.
To those tasks, it counts as a realm they made, regardless of which task created it.
A task in `outer` that does not have `/sys/realm` cannot create, see, or change it.
Two tasks directly in `outer` cannot see each other or each other's tasks; they share only the realms below `outer` and the tasks in those realms.
A task in `outer` cannot reach any service that `outer` does not have, cannot act on `outer` or on a realm beside `outer`, and cannot learn any ID above `outer`.

Each task has an ID that identifies it across the entire host, and it can also have a label set with `--label NAME`.
A label is a handle for the task, unique among all tasks directly below one parent (including ended tasks).
That parent is the realm for a task run with `--realm`, or the calling task for a task run without `--realm`.
A label becomes free again when its task is removed.
`task show`, `wait`, `output`, `stop`, and `remove` each accept an ID or a label.
A label is resolved in the realm named by `--realm`, or, without `--realm`, among the tasks that the caller ran without `--realm`; when you pass an ID, `--realm` acts as a check.
On the host, use `--realm NAME` to look up a task started directly in that realm by its label, and use the ID without `--realm` to read a helper that the task started.

For a realm created by the host (and every realm below it), the host is the maker; inside a realm, every task in that realm that has `/sys/realm` is a maker for every realm below that realm.
Only the maker binds in, removes, and runs tasks in a realm, and stops and removes the tasks that were run in it.
For a task run by another task without `--realm`, only the task that ran it can stop or remove it with a direct `Stop` or `Remove` call, though removing a task above it or removing its realm clears it as well.
A caller that has `/sys/task` can read the tasks it ran without `--realm`, the tasks in realms it made, and every task below them.
A calling task can also read itself by ID.
Every other realm and task returns `not_found`, the same error returned for one that does not exist.

- **What the maker sees.**
  `sealab realm list` lists the realms that the caller made, along with the paths each realm has and its counts of running and ended tasks.
  A terminal may truncate the names (see `command-line.md`, "What a command prints"), whereas `sealab realm show NAME` shows what a realm has.
  `sealab realm show NAME` lists the realms below NAME that the caller made (with the same counts) and displays the tasks of NAME that have not ended as a tree.
  Its `tasks` line counts the running and ended tasks of NAME; to include ended tasks, use `sealab task list --realm NAME` or `--json`.
  In that tree, an ended task has a row only when a task that it ran has not ended.
  `sealab realm show NAME` also prints a `usage` line with the memory and processor time of NAME and every task and realm below it since NAME was created.

  `sealab task list` displays tasks as a tree, including tasks started by other tasks, showing each task's realm, elapsed time, and last log line.
  A row's `TIME` shows how long a running task has run, or how long an ended task ran; because the Linker stores the start time in the task's record, this duration outlasts the task's unit.
  What a task is currently doing is shown by the last line of its log: a task has no second way to report status, and no model writes a summary.
  The CLI reads that line using the same call as `task output`, so `/sys/task/List` has no field for it and `--json` prints the service response without a log line.
  `LOG` is truncated to the terminal width, or capped at 200 runes when output is not a terminal.

  `sealab task list --follow` prints that table and then prints a row for each change until no task is running.
  The watch polls every 2 seconds, appending new rows without redrawing earlier ones.
  When a cell in a row is wider than its column, the watch widens the column, reprints the header at the new widths, and then prints the row.
- **Its life.**
  A realm stays until its maker removes it or until the realm above it is removed.
  `sealab realm remove NAME` stops every running task in NAME and in every realm below it, waits for them to end, removes the realms along with every ended task, and (with `--json`) reports how many of each were removed.
  If not every stop has completed, it prints `realm NAME removing`: the removal continues, and the names are already free.
- **The services that a realm lacks.**
  Inside a realm, every verb of `task` and `daemon` requires `/sys/task`, every verb of `volume` requires `/sys/volume`, and `realm new`, `list`, `show NAME`, `bind`, `unbind`, `remove`, `explain`, and `apply` require `/sys/realm`.
  `realm show` without NAME, `service list` without `--realm`, and `realm apply` require `/sys/service`.
  `realm apply FILE` also requires `/sys/task` to create or replace a daemon and `/sys/volume` to create a volume.
  When a command requires a system service that the caller's own realm lacks, the CLI reports the missing service.
  A task that has `/sys/realm` can add to or remove from its own realm only an inward name, using `realm bind` or `realm unbind` without naming a realm (see `docs/realm-contract.md`, "A change of a realm" and "A removal from a realm").
- **A restart.** Restarting the Linker restores each realm and task from its record.
- **A reboot.** A realm comes back after a host reboot, and no task does (see "A reboot").
- **The Runner's view.** A realm is a slice with no unit, whose description marks it as a realm with no task; a task is a unit in a slice of its own.

## A task's end

A task is in one of five states: `starting`, `running`, `exited`, `failed`, or `stopped`.
It is `starting` from the moment `Run` or `Spawn` accepts it, and becomes `running` once its container exists.
It ends as `exited` with exit status 0.
It ends as `failed` with any other status or when it could not start, such as status 3 when a part of a volume is not a directory when opened during startup, or status 4 when `/dev/kvm` is missing or the account cannot open it.
It ends as `stopped` when ended by `sealab task stop` on the task or on a task above it, or when its realm is removed.
"A task's states" in `docs/realm-contract.md` defines the rules.

An ended task remains with its state, exit status, end reason, and output until removed by `sealab task remove` on the task or on a task above it, removed by `sealab realm remove` on its realm, or dropped by a limit.
As a result, a wait that starts after the task ends still finds it, and you can read its output at any time until then.
A realm keeps at most 64 ended tasks that were run directly in it, and a task keeps at most 64 ended tasks that it ran without `--realm`; when another task ends, each drops the task that ended first.
The host keeps at most 512 ended tasks in total, dropping the task on the host that ended first in the same way.
When the Linker closes a connection before sending headers, `task wait` and `task output` retry for up to 60 seconds.
After `unavailable` (for example, while the Linker rebuilds its realms), `task wait` retries until the task has ended or the `--for` duration has passed.
A plain `task output` retries for about ten seconds after `unavailable`, and it fails with an error if a stream breaks after its first byte.
The end reason is `self` when the task ended by itself (including when the kernel killed it at the memory limit), and `stopped` when stopping it ended it.
The reason is `tether` when the task's `sealab-tether` was killed or failed, when it never ran, or when the task's network ended while the task ran; in that case, the task is `failed` with no exit status (`docs/reference/host.md`, "A task").
In text output, `task show` prints `by itself` for `self`.
The reason is decided once and every later response gives the same reason unless the Runner loses the task, in which case the task becomes `stopped` with the reason `lost` (see "A reboot").

```
bin/sealab realm bind daftpunk --image base
id=$(bin/sealab task run --detach --realm daftpunk base -- sh -c 'echo out; exit 3')
bin/sealab task wait --for 10m "$id"
bin/sealab task output "$id"
bin/sealab task remove "$id"
```

`task run --detach` prints the new ID on standard output and nothing on standard error.
`--json` prints the `Spawn` response instead, and works only with `--detach`.
`task wait` waits until the task has ended, and without `--output` prints one line on standard output: `task ID STATE, exit N`, or `task ID STATE` for a task with no exit status.
`task wait` calls `/sys/task/Wait`, which the Linker keeps open for at most 60 seconds at a time, and repeats the call until the task ends.
The `--for` flag limits the wait: `task wait` repeats the call only until the time has passed, and it accepts an end returned by the last call.
With `--json`, `task wait` prints the last `Wait` response, showing the task in the format of `/sys/task/Show` without `args`, `env`, `workdir`, `serve`, `local`, `tethers`, and `secrets`.
`task wait --output` waits just like `task wait` and, once the task has ended, prints the same output as `task output` with nothing else on standard output, so `x=$(sealab task wait --output TASK)` captures only the result.
It exits with the task's status.
For a task that did not end as `exited`, the end line appears last on standard error.
If the Runner truncated standard output, `task wait --output` reports it just as `task output` does, and exits with status 1 when the task's own status was 0.
`--for` limits only the wait for the task to end, not copying the output afterward: if the time expires first, no output is printed.
If the output cannot be read after the task ends, the command fails with that error.
`--output` cannot be used with `--json`.
`task output` writes the task's standard output to standard output exactly as printed, and writes the end of its standard error (its log) to standard error.
`task output --tether` prints only the facts of the task's tethers, and prints nothing for a task without tethers.
For a text result, `x=$(sealab task output TASK 2>/dev/null)` captures the retained standard output with trailing newlines removed.
By default, the Runner keeps the first 1 MiB of standard output and returns the last lines of standard error that fit in 1 MiB.
The host keeps the last 16 MiB of each log until the task is removed.
If the Runner dropped the end of standard output, the result is cut: after copying (with or without `--follow` or `--json`), `task output` queries `Show` for the byte counts, prints `sealab: task ID: standard output cut, K of N bytes kept` on standard error, and exits with status 1.
By contrast, `task wait` without `--output` and `task show` keep their normal exit status.
`task output --follow` prints the bytes that the Runner keeps.
It copies new standard error bytes as they arrive, copies standard output up to its limit, and then waits for the task to end.
It does not print any standard output bytes that the Runner dropped before the follow began.
If the call is cut, `task output --follow` retries automatically.
If it receives no response or receives `unavailable`, it retries for up to 60 seconds before failing with that error.
Each retry resumes standard output from where it left off and requests standard error without `from`, so the end of the log is sent again.
When a standard error follow is cut and retried without `from`, the command prints `sealab: task REF: the follow of standard error was cut, and the end of the log comes again` before the new output.
Any other error returned by the Linker or the Runner ends the follow.
An interrupt ends the follow without stopping the task.
The exit status of `task output --follow` is the command's own status; use `task wait` to get the task's status.
`task show` calls `/sys/task/Show` and displays the task's label, end reason, and image, the command, working directory, variables, served names, and the names of the secrets that its start gave, its state, its exit status, and how many bytes of standard output the Runner keeps and how many it dropped.
For a task with tethers, `task show` prints the tethers the task started with under `TETHER`.
It prints a `realm` line for a task in a realm other than the caller's.
For a running task, `task show` prints a `usage` line with the task's current resident memory and processor time used when the host provides them; `--json` includes both as `memory_bytes` and `cpu_usec` (`docs/realm-contract.md`), whereas `task list` prints neither.
`task stop` ends a running task along with any tasks it ran without `--realm`, leaving the task recorded as `stopped`.
A task that had already ended keeps its original end.
`task stop` prints `task REF ended`.
If the stops do not complete in time, it prints `task REF stopping`: the stop continues, and `task wait` tells you when the task has ended.
`task remove` clears an ended task along with its output, each task it ran without `--realm`, and everything below those tasks, while refusing any running task or any task whose own stop has not completed (stop it first and wait).
If the task has ended while a task below it is still running, `task remove` records the removal and may fail with `unavailable`, while the removal continues.

`task run` runs a tool: it starts a task in one call, streams each of the task's outputs to its own corresponding stream as the task writes, and exits with the task's exit status, so `sealab task run ... && next` runs `next` after a clean exit.
After the task's status, `task run` calls `Wait` for at most 10 seconds, so that the Linker holds the end when `task run` returns: a `realm bind` or a `realm remove` right after `task run` finds no task that runs.
With `-i` or `--stdin`, `task run` forwards its standard input to the task without providing a terminal.
Without `-i`, it reads nothing from standard input, and the task immediately sees end-of-file (EOF) on its input.
This lets a pasted block, a script in a pipe, and a `while read` loop keep their remaining lines.
If standard input is a file with unread bytes when `-i` is omitted, `task run` reports on standard error that it did not send them and continues.
For a pipe, it prints nothing because an intended pipe looks the same as a script read by a shell.
Using `-i` with `--detach` is a usage error because a detached task receives no input.
The Runner still keeps the task's output up to its limit (1 MiB by default), while `task run` outputs every byte, so truncating the kept copy at the limit does not change the exit status.
When a write of the kept copy fails, as on a full disk, `task run` still outputs every byte, and then fails with `internal` and exit status 1, not with the task's status.
In text mode, standard error contains what the task wrote to standard error and, for a task that did not end as `exited`, the end line as printed by `task wait`, which names the task's ID.
For a text result, `x=$(sealab task run ...)` captures that text with trailing newlines removed.
Without `--detach`, `--json` is a usage error because the task's standard output is the answer.
The task remains recorded after `task run` finishes, just like any other task, and `task output` reads what the Runner kept.
When that `Wait` call fails or gives no end in its 10 seconds, or when the call ends with an error in place of a status, `task run` returns before the Linker holds the end: `task show` may then still report `running`, and `task remove` may refuse the task.
In that case, a script should run `sealab task wait` on the task first.
An interrupt or a closed standard output ends the call, and the task ends with its call.
The bytes of the connection do not pass through the Linker, so restarting the Linker ends neither the connection nor the task (`host.md`, "An attached task").
The same applies through a bridge, except that if the bridge itself ends or restarts, the connection closes and the task receives SIGTERM.
Restarting the Runner does not end any call.

`task run --detach` starts a task that outlives the command, and you can wait for it by ID with `task wait`:

```
id=$(bin/sealab task run --detach --realm daftpunk base -- sleep 30)
bin/sealab task wait --for 10m "$id"
```

Also use `--detach` when the program calling `sealab` has a time limit shorter than the task's.

`task wait` and `task run` return the task's exit status reduced to 0 through 255 as a shell does.
A task killed by the kernel, such as at the memory limit, exits with status 137.
Stopping a task sends SIGTERM and then SIGKILL 10 seconds later, so a stopped task most often exits with 143, with its own status if it handles SIGTERM, or with 137 if SIGKILL ended it.
podman's init passes the signal on to the program, so a program with no handler ends at once.
An image that names a `STOPSIGNAL` gets that signal in place of SIGTERM (`docs/reference/images.md`, "What runs").
A task whose program is not found or cannot start exits with status 1, or with 127 or 126 where the entry point of its image is `sealab-proxy` or `sealab proxy` (`docs/reference/images.md`, "What runs").
A task with no exit status (such as one stopped before it ran) returns 1, as does a task removed during the wait.
An interrupt ends `task wait` with status 130 without stopping the task, whereas an interrupt ends `task run` with status 130 and ends the task with its call.
When an interrupt ends a wait or a follow, the message names the task.
You can run `task wait` again to resume waiting (which then returns the task's status), or `task output --follow` again to resume following.
An interrupt while `task run --detach` is starting allows the start to answer for up to 30 seconds so the command can still name the task.
When standard output closes, `task run` exits with 141 on its next write and ends the task with the call.
A closed standard output also returns 141.
When `--for` expires before the task ends, `task wait` exits with status 1 and `deadline_exceeded`, without stopping the task.
Because a task's own exit status can also be 1, 2, 130, or 141, a script that must distinguish them should read the task state from the JSON output of `task wait` or `task show`.
`task run` accepts `--json` only with `--detach`, and `task wait` does not accept `--json` with `--output`.
`task run` and `task wait --output` print the end line on standard error for any task that did not end as `exited`.
If that line includes `exit N`, `N` is the task's own status; a line without `exit N` indicates a task with no status, and the command exits with 1.

A task inside a realm that has `/sys/task` runs a task as a tool in the same way, without `--realm`:

```
bin/sealab task run --realm daftpunk base -- \
  sh -c 'sealab task run base -- sh -c "echo hello; exit 5"'
```

The outer task writes the inner task's hello to standard output and its end line to standard error, and exits with status 5.

## A task that serves a name

Passing `--serve NAME` to `task run` makes a task a server while it runs, and you can pass `--serve NAME` more than once.

```
bin/sealab realm new team --image base
bin/sealab task run --detach --realm team --serve inbox base -- python3 -m app.inbox
bin/sealab realm remove team
```

- `NAME` follows the same format as `NAME` in `daemon new`: a label or the earlier form (see "A daemon").
- Only the maker of the realm can use `--serve`, and only with `--realm`.
  A task that another task runs without naming a realm cannot serve a name, so a task cannot take a name that tasks beside it call.
- The realm binds `/NAME` to `./NAME` from the time the task starts until the task ends or a request to stop it is accepted, and the realm can lend that name to realms below it.
- With `--local`, the realm does not get a bind for a `--serve` name; a call reaches it through a bind to the local path `./NAME`.
  A name that the realm still has with nothing serving it is a bind to `./NAME`, and reaches the task.
- The task binds `/run/sealab/serve/NAME.sock`, just as a daemon's task does (see "A daemon").
  Calls made before the task binds the socket return `unavailable`.
- Starting the task is refused with `already_exists` if `NAME` is already taken, as with `daemon new`; with `--local`, a name is taken only if a daemon or another task of the realm serves it.
- When the task ends or a request to stop it is accepted, the name is removed unless a realm directly below has it, in which case the name stays as a name that nothing serves.
- `realm show` lists the name's source as `task ID`, and `task show` lists the names on the `serve` line, writing each local name as `./NAME`.
  `task list` has no column for them because the table is already wide and `realm show` shows which task serves each name.
- A daemon differs from a serving task in one way: the Linker restarts it, so it keeps its names between tasks.

## A daemon

A task starts once, runs once, and ends once; nothing restarts it.
A daemon is a standing order to run a task: it starts a task, and when that task ends, it starts the next one.
Use a daemon to keep a program running across its own end, Linker restarts, and reboots.

The host can give a daemon or a task a secret with `--secret NAME[=SOURCE]` (`docs/reference/volumes.md`, "A secret that the host stores").

```
bin/sealab realm new team --image base
bin/sealab daemon new live --realm team base -- python3 -m app.live
bin/sealab daemon list --realm team
bin/sealab daemon show live --realm team
bin/sealab daemon stop live --realm team
bin/sealab daemon start live --realm team
bin/sealab daemon remove live --realm team
bin/sealab daemon new refresh --realm team --cron '0 3 1 * *' base -- python3 -m app.refresh
bin/sealab daemon stop refresh --realm team
bin/sealab daemon start refresh --realm team --now
bin/sealab daemon new inbox --realm team --serve inbox --serve admin base -- python3 -m app.inbox
```

- A daemon belongs to a named realm and has what that realm has: its services, volumes, images, networks, devices, environment, working directory, and limits.
  It does not have services or limits of its own.
  On `daemon new`, `--network WORD` assigns that network to each task of the daemon, and each `--device WORD` assigns a device; without `--network`, each task uses the tethers that the realm has when the task starts.
  The `--env` and `--workdir` flags on `daemon new` work like those on `task run` and override the realm's settings.
  A daemon's name is unique among the daemons of its realm and has the same format as a realm's name.
  No command modifies an existing daemon; to change a daemon's command, remove it and create it again.
- Each run is an ordinary task with its own ID, trace, output, and end.
  Every `task` command works on it by ID, and `task show` names its daemon.
  Any task that it runs without naming a realm ends when it ends.
- The daemon starts the next task after the previous one ends, regardless of how it ended: exit status 0, failure, `task stop`, an external stop outside sealab, and `lost` are all treated the same.
  The Linker never starts a task while the Runner may still have a task of the daemon running, including a task that is starting, a task below another task of the daemon, a task whose stop has not completed, or a task whose removal has not completed.
  One case is not covered: if the Linker crashes while removing a task that is still running, the next Linker continues the removal and can start the next task before the removal completes.
- Between runs, the daemon waits 1 to 60 seconds, waiting longer after each short run (`docs/realm-contract.md`, "A daemon").
- `--cron EXPR` sets a cron-style schedule for a daemon, and the 1-to-60-second wait does not apply to it.
  Every time is in UTC regardless of the host's time zone: `EXPR` is read in UTC, and `next_at` and all other times shown by the daemon are in UTC.
  `EXPR` has five fields in order: minute (0 to 59), hour (0 to 23), day of the month (1 to 31), month (1 to 12), and day of the week (0 to 6, where 0 is Sunday; 7 is refused).
  A field accepts numbers, `*`, lists separated by `,`, ranges with `-`, and steps with `/` after `*` or a range.
  Month names, day names, `@` forms, and a sixth field are not accepted.
  When neither day field begins with `*`, a time matches if either day field matches; when a day field begins with `*` (such as `*/2`), it restricts the day together with the other day field so both must match.
  An expression that matches no day (such as `0 0 31 4 *`), or any other invalid expression, is refused with `invalid_argument` and an error message that names the field.
  For example, `0 3 1 * *` means 03:00 UTC on the first of each month.

  `daemon new` does not start a task immediately: the first task starts at the first matching time after the daemon is created, and the daemon starts a task at each matching minute.
  If a scheduled time arrives while a task is running, the daemon does not start a second task; when the running task ends, it starts one task immediately, no matter how many scheduled times passed during the run.
  When a task ends (including with a failure), no scheduled time shifts and no 1-to-60-second wait follows.
  If starting a task fails (for example, because its image is gone), no task runs and no scheduled time is served: the daemon retries after the 1-to-60-second wait until a start succeeds.

  Running `daemon start` on a stopped daemon ends the stop without starting a task: the daemon waits for the next matching time, and the command prints that time.
  Running `daemon start --now` on a stopped daemon starts a task immediately and then waits for the next matching time.
  Running `daemon start` on a daemon that is not stopped changes nothing, even with `--now`.
  Unlike a daemon without `--cron`, a daemon with `--cron` does not automatically start a task immediately after a reboot.
  After a Linker restart or a reboot, a daemon that is not stopped starts one task immediately if it missed a scheduled time, and waits for its next time if it missed none.
  A stopped daemon does not miss any times: times that passed while it was stopped do not trigger a new task.
- `--serve NAME` makes the daemon a server and can be specified more than once.
  The daemon's realm binds `/NAME` to `./NAME` and can lend it to realms below it.
  For each name, each task of the daemon binds a Unix socket at `/run/sealab/serve/NAME.sock` with mode 0666.
  The `/run/sealab/serve` directory belongs to the task: the Linker creates it empty before starting the task and removes it when the task ends, while a task that outlives a sealab restart keeps its socket.

  A `NAME` is a label of at most 63 bytes (such as `apple-press`): it begins with a lowercase letter, continues with lowercase letters, digits, or `-`, and ends with a letter or a digit.
  The earlier form, a service name of at most 84 bytes, is still accepted (`docs/realm-contract.md`, "Names").
  Each `NAME` can appear only once.
  `daemon new` refuses a name that the realm already has with `already_exists`; with `--local`, it refuses only a name that another daemon or a task of the realm serves (`docs/realm-contract.md`, "A daemon").
  Both the CLI and the Linker refuse combining `--serve` with `--cron`.

  `daemon show` lists the served names under `serve`, `daemon list` lists them in the `SERVE` column (which a terminal may truncate; see `command-line.md`, "What a command prints"), and `sealab top` displays them when you press `i`.
  `daemon remove` keeps any name that a realm directly below the daemon's realm has as an unserved name whose calls return `unavailable`, while every other name is removed with the daemon.
  A later `daemon new` or `task run --serve` with the same name serves it again.
- `--local` is used with `--serve` to keep the names local so the realm does not receive binds for them.
  A name that the realm still has with nothing serving it is a bind to `./NAME` and reaches the daemon.
  A call reaches a local name through a bind to `./NAME`; in the realm above, `sealab realm bind --bind /PATH=./REALM/NAME` binds it.
  `daemon show` and `daemon list` write each local name as `./NAME`.
- A daemon's state is `starting`, `running`, `waiting` (with the time of its next start), or `stopped`.
  A daemon that is not stopped is `starting` while its task is `starting`, and the names it serves may not answer then.
  While the daemon waits, `next_at` is its next matching time, the time of the next retry after a failed start, or the current time when a time was missed or a start is due now.
  A daemon with `--cron` includes its expression in the `cron` JSON field, and `daemon show`, `daemon list`, and `sealab top` display it.

  `daemon show` and `daemon list` also show the start count, how the last run ended, and the task while it is starting, running, or waiting for its stop to complete (even when the daemon state is `stopped`).
  In `image`, they show the full image name that the next start will use, resolved from the word in the realm's current images, so a `realm bind` that points the word to another image changes it.
  If the realm no longer has that word, `image` is empty and the next start fails.
  `daemon show` also reports the memory and processor time of the daemon across all its runs: to the Runner, a daemon is a realm with no limits of its own, and the figures come from its slice.
- `daemon stop` keeps the daemon stopped until you run `daemon start`.
  It records the stop first, ends any running task, and stops a waiting daemon.
  If a task is still running below a stopped daemon (for example, after a crash between recording the stop and stopping the task), the Linker stops it and retries until the stop completes.
  `daemon start` ends the stop: an unscheduled daemon starts a task immediately without waiting, while a daemon with `--cron` waits for its next scheduled time unless you pass `--now`.
  Stopping a stopped daemon or starting a daemon that is not stopped changes nothing and is not an error.
- `daemon remove` stops the daemon's task and removes the daemon along with its ended tasks, and `realm remove` removes the realm's daemons as well.
  Any `realm bind` change that is refused while a task runs is also refused while the task of a daemon in that realm or in a realm below it is starting or running, and the error message names the daemon.
  A waiting daemon has no task and does not block such changes; its next task starts with the realm as it is then.
  `realm unbind` has its own rules (see `docs/reference/realms.md`, "One thing taken away").
- A realm keeps at most 64 ended tasks per daemon, separate from the ended tasks of every other daemon and of the realm itself.
- `realm show`, the `task list` tree, and `sealab top` each display every daemon as a row with its state and its tasks underneath it; a daemon always has its row, while `realm show` omits only ended tasks and `top` hides only ended tasks.
  In `top`, a daemon whose task is starting or running appears as one row showing that task's usage, with any tasks that task ran listed underneath it.
  In `top`, a daemon name starts with `&`, pressing `i` shows its schedule, the `NET` column marks its network or tethers, and the `DEV` and `IMAGE` columns show its device and image words.

  In `top`, a daemon's state cell shows `star` while its task is starting and `run` while its task is running, with that task's usage on the row.
  It shows `stop` while stopped, the time until its next start while waiting (`45s`, `12m`, `3h`, `13d`), and `never` when it has no next time.
  A daemon waiting after a failed run uses the failure color, and its waiting time is red.
  Pressing `i` displays in the status line the full state, the next start time, the schedule, the last state and exit status, and the ID of any starting or running task.
  On a daemon's row, pressing Enter opens its live task, or the task that started last.
- Only the maker of the daemon's realm can act on a daemon, just as for a task run in a named realm; every other caller receives `not_found`.
  Daemon endpoints belong to `/sys/task`, with no separate service or bind name of their own.

A daemon is not a service.
A service is an API that a realm can call by a name it has, whereas a daemon is a task that the Linker restarts; no realm calls the daemon itself.
A daemon with `--serve` serves names, and calling one of those names reaches the socket of the daemon's task.

A daemon does not handle a program that hangs: a task that runs while doing nothing is still a running task, and the daemon does not start another task while it runs.
It does not send a message to a person when its tasks fail.
A person or an agent supervising a realm reads `daemon list`, `daemon show`, and `task output` for the last task, and acts on them.

## A reboot

A realm's record on disk is the source of truth, and the Runner's slice for the realm follows it.
A realm ends only through `sealab realm remove`, or when the realm above it is removed.
A daemon persists with its realm, whereas a task does not.

- **When the Linker starts,** it recreates in the Runner each recorded realm that the Runner does not list, from the top down, with its ID, name, and limits, and then restores its names.
  The Linker logs "realm made again" for each recreated realm.
  After a reboot, every realm returns with its names, images, volumes, owned volumes, environment, and working directory, and with no tasks.
- **A daemon** is recreated in the Runner below its realm just as a realm is, and it keeps its stopped state.
  When the Linker starts and finds no running task for a daemon that is not stopped (after a reboot, or when its task ended while the Linker was stopped), the daemon starts one task immediately without waiting.
  A scheduled daemon starts one task immediately only when it missed a time ("A daemon").
  If a task of the daemon is still running, the Linker keeps it and does not start another.
- **A task that the Runner no longer has** ends and stays: its record shows that it ended, and nothing starts it again.
  `task show` reports state `stopped` and reason `lost`; `task list` shows `stopped` with status `-`.
  `task wait` prints `task ID stopped` and exits with status 1, and `task output` returns no bytes with or without `--follow`, because its unit and output are gone.
  `sealab task remove` clears it, like any ended task.
  This applies also to a task that ended before the reboot.
- **A Runner or systemd error** does not retire any realm.
  A realm whose creation failed is restored from its record, and a `Spawn` in it recreates it.
  When the Runner returns `invalid_argument`, it means the realm cannot exist: when the Linker starts, the realm is held (see below), and while the Linker is running, the realm is retired.
- **A realm whose slice stops while the Linker is running,** such as with `systemctl --user stop sealab-realm.slice`, is recreated by the next `Spawn` in it (which then starts its task) and by the next check of the Runner's list.
  A realm whose slice remained loaded and inactive because a failed task's unit kept it loaded accepts new starts again, and systemd restarts its slice with the limits it had.
- **A removal interrupted by a restart or reboot** is finished by the next Linker from the removal intent in the record.
  The Linker does not recreate the realm, and deletes its records when the Runner's `Remove` call completes, which also removes the volumes those realms own even when systemd no longer has them.
- **A `New` call interrupted by a crash** before the Linker rewrote the record without the removal intent did not create a realm.
  A new realm's record contains that intent until the Runner creates the realm, so the next Linker start removes the record and whatever the Runner created for it.
  A crash after that write and before the response leaves the realm behind without its maker receiving its ID; `sealab realm list` shows it by name.
- **Linker startup removes only what a record marks for removal.**
  The Linker marks each of the following as held, along with everything below it according to the records: a record that does not parse, a record whose parent realm has no record, a realm whose names no longer pass the checks of `New`, a realm that the Runner says cannot exist, and a realm or task whose record and the Runner disagree on its parent.
  The Linker does not serve any of these, neither stops nor removes any of them, keeps their records, and logs `held` with the reason; the next start holds them again, and the operator decides how to proceed.

  Any realm or task that the Runner has and no record names is removed when the Linker starts without holding any record.
  When a Linker start finds no record at all, of a realm or of the root, it removes none of them, because its state directory can be different from the state directory of the previous Linker, as after a change of `--state`.
  It logs "the state directory holds no record, and the Runner holds realms or tasks: the start removes none of them", with the directory and the paths of IDs of the first ten that it found, and the Linker serves the root.
  Stop the Linker, put the records back or name their directory with `--state`, and start the Linker.
  A start that finds one record removes what no record names, and a `realm bind` of the root writes the root's record: so an operator who means the removal binds a word of the root and restarts the Linker.
  When a Linker start holds a record, it does not remove anything that no record names, and logs "a record is held, so the start removes nothing that no record names".
  This protects against a case where records between a held realm and a realm above it are missing, because removing the realm above in the Runner would also remove the volumes owned by the held realm.
  That log line lists in `strays` each realm and task that the start would have removed, by its path of IDs (top-most first, at most 10), and counts the remaining ones in `rest`; it does not name any volume.
  No new realm or task receives the ID of a realm that a record names above it and that has no record.

  While the Linker holds a realm, it refuses to remove from the realm above it or from the root any volume, word, or tether that the held realm uses.
  It also refuses to remove a bind that the held realm uses from the realm above it.
  A held daemon or an unended held task keeps each image, network, and device word that it names protected from removal from every realm above it and from the root.
  An unended held task keeps each tether it started with protected in the same way until a `realm bind` gives that path different text.
  Because the Linker cannot read what an unparseable record uses, it does not block removals for that realm: before you remove a volume or a word, check the journal for `held` with the reason `its record does not parse`.
  A held realm whose record contains the intent to remove protects nothing either, because the operator asked for its removal.

  To retire a held realm, daemon, or task, stop the Linker, remove its `ID.json` record and the records of everything below it from the state directory, and start the Linker again.
  When the Linker then starts without holding anything, and finds a record of another realm or of the root, it removes in the Runner every realm that no record names and the volumes those realms own.
  A held realm whose slice is gone (such as after a reboot) leaves behind each volume it owns, named `sealab-rvol-ID-NAME` with each `.` in NAME replaced by `-`, which you can remove with `podman volume rm`.
- **The record of a task with tethers** stores in `tethers` each path that the task started with along with its text, and `Show` on `/sys/task` returns it.
- **The root's record,** `root-realm.json`, stores the names that the root binds (see `docs/reference/services.md`, "A name that the root binds"), its image, network, and device words, what the Runner read of each word's image, and its tethers (see `docs/reference/realms.md`, "The words of the root" and "A realm's tethers").
  If `root-realm.json` does not parse or fails the checks, it is held: the root binds no names and has no words or tethers.
  Every realm that uses a word or tether from the root is held along with everything below it, while every other realm restores.
  A `realm bind` or a `realm unbind` of the root starts from a held record that parses, and repairs it when no entry that fails a check remains: give a word or a tether a source that passes the checks with `realm bind`, or remove an entry that no realm uses with `realm unbind --network WORD`, or with `realm bind --exact` and what the root is to hold.
  `realm unbind` refuses a malformed key, such as a word with an upper-case letter: only `realm bind --exact` removes such an entry.
  The root then has its names, words, and tethers again, with no restart.
  A change that leaves such an entry is refused, and the record remains.
  A record that does not parse takes no change, and `realm bind` on the root returns `internal`: stop the Linker, remove or fix the file, and start the Linker again.
  A realm that uses a word or tether from the root restores only when the Linker starts with the root having that word or tether.
- **An I/O error at startup,** such as an unreadable record or a realm directory that cannot be recreated, fails the start without removing anything, and systemd restarts the Linker.
- **A state directory sync that fails** after writing a record does not fail any call.
  The Linker logs "a record is written and the state directory did not sync; a crash of the host can bring back the record before it" with the realm's ID and continues, and when the sync fails after the removal of a record, it logs "a realm record cannot be removed".
  If the host loses power before a later sync of the directory, the next start can find the previous record and act on what it says; this is a known limitation.
  As a result, a realm from a `New` call that already answered can be removed along with the volumes it owns, and a `Bind` that already answered can be undone so the realm reverts to its record before the `Bind`.
  A realm whose `Remove` began can return without a volume that the Runner already removed so a `Spawn` needing that volume returns `unavailable`, and a task that ended can end again as `lost` with a later end time.
  A loss of power before the next successful directory sync can also undo that `Bind`.
  Every record lives in the same state directory, so the next directory sync that succeeds ends this limitation.

`demo/ectoslavia.sh` demonstrates a simulated reboot, and the top of the file states what it needs.
It stops every realm on the host, so it refuses to start if any realm other than its own exists.
