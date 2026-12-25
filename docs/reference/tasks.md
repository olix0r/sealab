# Tasks

## Realms and tasks

A realm has a name, which its maker gives, and which is how a person acts on it.
A name is unique among the realms directly below one realm, or directly below the host, and a realm below another is a path: `daftpunk/helper`.
A realm holds names, images, networks, devices, volumes, attributes, an environment, a working directory and limits, and has no process of its own.
A task is a program that runs in a realm, in a container with a read-only root, no network unless its start names one of the realm's (see `docs/reference/realms.md`, "A realm's networks"), no device unless its start names it, and `/tmp` and the realm's volumes to write in, and it holds the realm's names under the same names.
The root of a task with a device is not read-only (see `docs/reference/realms.md`, "A realm's devices").

```
bin/sealab realm new team-work --bind anthropic=main.anthropic --bind /sys/task --memory 4G \
    --image agent --image base
bin/sealab task run --realm team-work agent -- claude 'the task'
bin/sealab task run --detach --realm team-work --label probe base -- \
  sh -c 'curl -s --unix-socket /run/sealab/sealab.sock http://sealab/'
bin/sealab task wait --realm team-work probe
bin/sealab realm remove team-work
```

`bin/sealab` is the binary that `docs/reference/install.md`, "Install", builds, and `main.anthropic` is the inference service that `docs/reference/services.md`, "The host's services", adds.
"The words of the images" of `install.md` gives the root the words `agent` and `base`.
The examples of "A task's end" use the realm `daftpunk` of `docs/reference/realms.md`, "A realm's services".

Every task runs in a realm that is named.
On the host, `task run` needs `--realm`.
Inside a realm, a task with no `--realm` runs in the realm that the caller is in: it is directly below the caller, holds the caller's names as the caller holds them now, and ends when the caller ends.
A task with `--realm` belongs to that realm, whoever ran it: it holds that realm's names, the limits of that realm bind it, and, with `--detach`, it does not end when the task that ran it ends.
A task cannot narrow its names: a maker that wants a task to hold less makes a realm that holds less.
Each task has its own socket, its own realm path toward a service, and its own end, and the limits of each realm above bind all of its tasks together, because slices nest.
A task that is an agent finds `anthropic` in its realm, and the proxy is the same in any realm.
A task that holds `/sys/task` runs a task of its own, and one that holds `/sys/realm` makes realms below the realm that it is in.
A task that holds `/sys/task` can read itself by its id with `Show`, and its own `List` omits it.

`sealab task run` runs a task in one HTTP/2 call, and `sealab task run --detach` starts a task with `Spawn` and returns.
The command sends its standard input to the task's standard input, and it gives the task's standard output as its own standard output and the task's standard error as its own standard error, as the task writes them.
The Runner keeps the output as for any task, within its limit, and the command gives the caller every byte, whatever the limit.
The log is also kept, as for any task.
The task is a task as any other: `List` and `Show` give it, and the bounds on ended tasks count it.
The task ends with its call, and the command exits with the task's status.
A task that fails ends the answer in a status frame, and the command prints the task's end line on standard error.
A caller whose own call has a limit shorter than the task's time runs the task with `--detach`, and waits for it by id with `task wait`.

A realm that a task makes belongs to the realm that the task is in, and not to the task.
A task in `outer` that runs `sealab realm new nest` makes `outer/nest`: it is below `outer`, it binds only names that `outer` holds, it has no limit of its own unless one is given, and it stays when the task that made it ends.
It goes when it is removed, or when `outer` is removed.
The maker of `outer` acts on it as `outer/nest`, and each task of `outer` that holds `/sys/realm` acts on it as `nest`: to those tasks, it is one of the realms that they made, whichever of them made it.
A task of `outer` that does not hold `/sys/realm` cannot make, see or change it.
Two tasks directly in `outer` still see neither each other nor each other's tasks; what they share is the realms below `outer` and the tasks in those.
A task of `outer` reaches no name that `outer` does not hold, acts neither on `outer` nor on a realm beside it, and learns no id above `outer`.

A task has an id, which names it on the whole host, and may have a label, `--label NAME`.
A label is a handle for the task: it is unique among the tasks directly below one parent, ended ones included, which is the realm for a task run with `--realm` and the calling task for a task run without it, and is free again when its task is removed.
`task show`, `wait`, `output`, `stop` and `remove` each take an id or a label; a label is read in the realm of `--realm`, or, without it, among the tasks that the caller ran without `--realm`, and with an id, `--realm` is a check.
On the host, use `--realm NAME` to look up a task started directly in that realm by its label, and use the ID without `--realm` to read a helper that the task started.
A realm's name cannot be the id of its parent realm, of a realm below its parent, or of a task in one of those lower realms.
A task's label cannot be the id of its parent or of any realm or task below that parent.
No new id is a name or a label, and a lookup reads a name or a label before an id.

The maker of a realm is the host for a realm that the host made, and each realm below it; inside a realm, it is each task of that realm that holds `/sys/realm`, for every realm below that realm.
Only the maker binds, removes and runs in a realm, and stops and removes the tasks that were run in it.
A task that a task ran without `--realm` is stopped and removed by a direct `Stop` and `Remove` only by the task that ran it; the removal of a task above it, or of its realm, clears it too.
A caller that holds `/sys/task` can read the tasks it ran without `--realm`, the tasks in realms it made, and every task below them.
A calling task can also read itself by id.
Every other realm and task gets `not_found`, the same answer as for one that does not exist.

- **What the maker sees.**
  `sealab realm list` lists the realms that the caller made, with the names that each holds and the number of its tasks that run and that ended.
  A terminal can cut the names (see `command-line.md`, "What a command prints"), and `sealab realm show NAME` gives what a realm holds.
  `sealab realm show NAME` lists the realms below NAME that the caller made, with the same counts, and the tasks of NAME that have not ended, as a tree.
  Its line `tasks` counts the tasks of NAME that run and that ended, and `sealab task list --realm NAME` and `--json` give the ended ones too.
  An ended task has a row only when a task that it ran has not ended.
  `sealab realm show NAME` also prints the line `usage`: the memory and the processor time of NAME with every task and realm below it, from the time that NAME was made.
  `sealab task list` shows the tasks as a tree, each with the realm that it is in, also a task that a task ran, with its time and the last line of its log.
  `sealab task list --follow` prints that table, then a row for each change, until no task runs.
  When a cell of a row is wider than its column, the watch widens the column, prints the header again at the new widths, and then prints the row.
  What a task does now is the last line of its log: a task gets no second way to speak of itself, and no model writes a summary.
  The command line reads that line with the call that `task output` makes, so `/sys/task/List` has no member for it, and `--json` prints what the service answers, with no line.
  The watch lists again each 2 seconds, and appends and redraws nothing.
  A row's `TIME` is how long a running task has run, or how long an ended task ran; the Linker keeps the start in the task's record, so the time outlasts the task's unit.
  `LOG` is cut to the width of a terminal, and off a terminal it keeps up to 200 runes.
- **Its life.**
  A realm stays until its maker removes it, or until the realm that it is below goes.
  `sealab realm remove NAME` stops every task that runs in it and in every realm below it, waits for them, removes the realms with every ended task, and with `--json` gives how many of each.
  When not every stop has landed, it prints `realm NAME removing`: the removal goes on, and the names are free already.
- **The services that a realm lacks.** Inside a realm, every verb of `task` and of `daemon` needs `/sys/task`, every verb of `volume` needs `/sys/volume`, and `realm new`, `list`, `show NAME`, `bind`, `remove` and `apply` need `/sys/realm`.
  `realm apply FILE` needs `/sys/task` too to make or replace a daemon, and `/sys/volume` to make a volume.
  When a command needs a system service that the caller's own realm lacks, the CLI reports the missing service.
  A task that holds `/sys/realm` adds to its own realm, and takes from it, only an inward name, with `realm bind` and no realm named (see `docs/realm-contract.md`, "A change of a realm").
- **A restart.** A restart of the Linker restores each realm and task from its record.
- **A reboot.** A realm comes back after a reboot of the host, and no task does: see "A reboot".
- **The Runner's view.** A realm is a slice with no unit, whose description marks it as a realm with no task; a task is a unit in a slice of its own.

## A task's end

A task is `starting`, `running`, `exited`, `failed` or `stopped`.
It is `starting` from the moment that `Run` or `Spawn` accepts it, and `running` once its container exists.
It ends as `exited` with status 0, as `failed` with another status or when it could not start, such as status 3 for a part of a volume that is no directory when the start opens it, or as `stopped` when a stop ended it: `sealab task stop` of the task or of a task above it, or the removal of its realm.
`docs/realm-contract.md`, "A task's states", is the rule.

A task that ended stays, with its state, its exit status, the reason of its end and what it printed, until `sealab task remove` of it or of a task above it, until `sealab realm remove` of its realm, or until a bound drops it.
So a wait that begins after the end still finds it, and its output can be read at any time until then.
A realm holds at most 64 ended tasks that were run directly in it, and a task holds at most 64 ended tasks that it ran without `--realm`; each drops the one that ended first when one more ends.
The host holds at most 512 ended tasks in all, and drops the one of the host that ended first in the same way.
When the Linker closes a connection before its headers, the command asks again for up to 60 seconds, on `Output` and on `Wait`.
If the final Show fails, `task output` returns the error from that call.
A plain `task output` returns an error if a stream's connection breaks after it has copied bytes from that stream.
`task run` prints each stream of the task to its own and exits with the task's status, and a cut of the kept result changes no status.
`task wait` exits with the task's status; with `--output`, a cut of standard output makes the status 1 where the task's own is 0.
`task output` prints what the task printed and exits with its own status, which is 1 when the Runner cut standard output.
A follow asks again after a cut.
The reason of an end is `self` when the task ended by itself, also when the kernel killed it at the memory limit, and `stopped` when a stop ended it.
In text, `task show` prints `by itself` for `self`.
It is decided once, and every later answer gives the same, until the Runner loses the task: then the task is `stopped`, for the reason `lost` (see "A reboot").

```
bin/sealab realm bind daftpunk --image base
id=$(bin/sealab task run --detach --realm daftpunk base -- sh -c 'echo out; exit 3')
bin/sealab task wait --for 10m "$id"
bin/sealab task output "$id"
bin/sealab task remove "$id"
```

`task run --detach` prints the new id on standard output, and nothing on standard error.
`--json` prints the answer of `Spawn` instead, and goes with `--detach` alone.
`task wait` waits until the task has ended, and without `--output` prints one line on standard output: `task ID STATE, exit N`, or `task ID STATE` for a task with no exit status.
`task show` calls `/sys/task/Show` and gives the label and the reason for the end.
`task wait` calls `/sys/task/Wait`, which the Linker holds for at most 60 seconds at a time, and calls again until the end; `--for` bounds the wait: the command asks again only until the time has passed, and takes an end that the last call returns.
`--json` prints the last answer of `Wait`, the task in the form of `/sys/task/Show` without `args`, `env`, `workdir`, `serve` and `local`.
`task output` prints what the task printed, its standard output to standard output exactly as the task printed it, and the end of its standard error to standard error, as lines from the journal.
For a text result, `x=$(sealab task output TASK 2>/dev/null)` captures the retained standard output with trailing newlines removed.
The Runner keeps 1 MiB of standard output by default, the first bytes, and gives the last lines of standard error that fit in 1 MiB.
A follow of standard error that is cut is asked again with no `from`, and the command prints the line `sealab: task REF: the follow of standard error was cut, and the end of the log comes again` before the new answer.
When it dropped the end of standard output, the result is cut: after its copy, with or without `--follow` or `--json`, `task output` asks `Show` for the counts, says on standard error `sealab: task ID: standard output cut, K of N bytes kept`, and exits 1; `task wait` without `--output` and `task show` exit as before.
`task wait --output` waits as `task wait` does, and when the task has ended prints what `task output` prints, and nothing else on standard output, so `x=$(sealab task wait --output TASK)` is the result alone.
It exits with the task's status.
For a task that did not end as `exited`, the line of the end comes last on standard error.
When the Runner cut standard output, it says so as `task output` does, and the status is 1 where the task's own is 0.
`--for` bounds the wait for the end, and not the copy after it: when the time passes first, nothing is printed of the output.
When the output cannot be read after the end, the command ends with that error.
`--output` goes without `--json`.
`task output --follow` prints the bytes that the Runner keeps.
A follow copies new lines of standard error as they arrive and copies standard output up to its limit, then waits for the task to end.
It prints no byte of standard output that the Runner dropped before it began.
When the call is cut, it asks again by itself; when it gets no answer or gets `unavailable`, it asks again for up to 60 seconds, and then ends with the error: for standard output from where it was, and for standard error with no `from`, so the end of the log comes again.
Any other error that the Linker or the Runner answers ends it.
An interrupt ends the follow and not the task.
Its exit status is the command's, and `task wait` gives the task's.
`task show` gives the task's image, the command, the working directory, the variables and the served names that its start gave, its state, its exit status, why it ended, and how many bytes of standard output the Runner keeps and how many it dropped.
It prints the line `realm` for a task in another realm than the caller's.
For a running task it prints the line `usage`, with the resident memory of the task now and the processor time that it has used, when the host gives them; `--json` gives both as `memory_bytes` and `cpu_usec` (`docs/realm-contract.md`), and `task list` prints neither.
`task show` asks for them with `usage`, and the Runner then asks systemd for the cgroup and the processor time of each running task, with every call sent before it waits for a reply, and reads the memory from `memory.stat` of that cgroup.
The unit of the Runner mounts the cgroup tree of the user manager for that, read-only, at `/run/cgroup`; without the mount no task and no realm has a memory.
On one host the reads of 100 running units took about 5 ms, beside 1 ms for the listing of their units; the time grows with the count of units (`TestMeasureTheUsageOfAHundredUnits`, which runs with `SEALAB_MEASURE=1`).
`task stop` ends a task that runs, and the tasks that it ran without `--realm`; the task stays, as `stopped`.
A task that had ended keeps its own end.
`task stop` prints `task REF ended`.
When the ends do not land in time, it prints `task REF stopping`: the stop goes on, and `task wait` tells when the task has ended.
`task remove` clears a task that has ended, with what it printed, each task that it ran without `--realm`, and what is below those, and refuses one that runs, also one whose own stop has not landed: stop it first, and wait.
When the task has ended and a task below it still runs, `task remove` records the removal and can fail with `unavailable`, and the removal goes on.

`task run` runs a tool: it starts a task in one HTTP/2 call, sends its standard input to the task, copies each stream of the task to its own stream as the task writes it, and exits with the task's exit status, so `sealab task run ... && next` runs `next` after a clean exit.
The Runner keeps the output as for any task, within its limit, 1 MiB by default, and the command gives every byte, so a cut of the kept result changes no status.
In text mode, standard error holds what the task wrote on its standard error, and, for a task that did not end as `exited`, the line of the end, as `task wait` prints it, which names the task's id.
For a text result, `x=$(sealab task run ...)` captures that text with trailing newlines removed.
Without `--detach`, `--json` is a usage error: the task's standard output is the answer.
The task stays after the command, as any task does, and `task output` reads what the Runner kept.
An interrupt and a closed standard output end the call, and the task ends with its call.
A restart of the Linker ends the call with `unavailable`, and the Runner stops the task.

`task run --detach` starts a task that outlives the command, and `task wait` by id waits for it:

```
id=$(bin/sealab task run --detach --realm daftpunk base -- sleep 30)
bin/sealab task wait --for 10m "$id"
```

`task wait` returns the task's exit status as a shell reduces it to 0 through 255.
`task run` returns that status.
A task that the kernel killed, as at the memory limit, exits 137.
A stop sends SIGTERM, and SIGKILL 10 seconds later, so a stopped task most often exits 143, or with its own status when it handles SIGTERM, and with 137 when SIGKILL ended it.
A task with no status, such as one that a stop ended before it ran, gives 1, and so does a task that is removed during the wait.
An interrupt ends the wait with 130 and does not stop the task.
An interrupt ends `task run` with 130, and the task ends with its call.
When an interrupt ends a wait or a follow, the message names the task.
`task wait` of the task waits again, and `task output --follow` of the task follows again.
`task wait` then gives the task's status.
An interrupt during the start of `task run --detach` lets the start answer for up to 30 seconds, so that the command can name the task.
When its standard output closes, `task run` ends with 141 at its next write, and the task ends with the call.
`--for` ends the wait with 1 and `deadline_exceeded` when its time has passed and the task has not ended, and does not stop the task either.
A closed standard output gives 141.
A task's own status can also be 1, 2, 130 or 141; a script that must tell them apart reads `--json`.

A task inside a realm that holds `/sys/task` runs a task as a tool in the same way, with no `--realm`:

```
bin/sealab task run --realm daftpunk base -- \
  sh -c 'sealab task run base -- sh -c "echo hello; exit 5"'
```

The outer task writes the inner task's hello on standard output and the line of its end on standard error, and exits with status 5.

The Runner's own events are the Linker's alone: `sealab.runner.Read/Wait` holds a call until a task in the caller's scope changes, and the Linker holds it in the root's scope to learn each end.
No realm holds the Runner's services, and `GET /` of no socket lists them.

## A task that serves a name

`--serve NAME` of `task run` makes a task a server while it runs, and may be given more than once.

```
bin/sealab task run --detach --realm team --serve inbox base -- python3 -m app.inbox
```

- Only the maker of the realm uses it, with `--realm`.
  A task that a task runs with no realm named serves no name, so no task takes a name that the tasks beside it call.
- The realm binds `/NAME` to `./NAME` from the start until the task has ended or a stop of it is accepted, and can lend it to the realms below it.
- With `--local`, the realm gets no bind of a name of `--serve`: a call reaches one by the local path `./NAME`, from a bind.
  A name that the realm still holds with nothing that serves it is a bind to `./NAME`, and reaches the task.
- The task binds `/run/sealab/serve/NAME.sock`, as a task of a daemon does (see "A daemon").
  A call before it binds answers `unavailable`.
- The start is refused with `already_exists` when `NAME` is taken, as for `daemon new`; with `--local`, only a name that a daemon or another task of the realm serves is taken.
- When the task has ended, or when a stop of it is accepted, the name goes, but for a name that a realm directly below holds: that name stays, as one that nothing serves.
- `realm show` gives the source of the name as `task ID`, and `task show` gives the names in the line `serve`, and writes a local name as `./NAME`.
  `task list` has no column for them: the table is wide already, and `realm show` says which task serves each name.
- A daemon differs from such a task in one thing: the Linker starts it again, and so it keeps its names between its tasks.

## A daemon

A task starts once, runs once and ends once, and nothing starts it again.
A daemon is a standing order to run a task: it starts a task, and when that task has ended, it starts the next.
It is the way to keep a program running across its own end, a restart of the Linker and a reboot.

```
bin/sealab daemon new live --realm team base -- python3 -m app.live
bin/sealab daemon list --realm team
bin/sealab daemon show live --realm team
bin/sealab daemon stop live --realm team
bin/sealab daemon start live --realm team
bin/sealab daemon remove live --realm team
bin/sealab daemon new refresh --realm team --cron '0 3 1 * *' base -- python3 -m app.refresh
bin/sealab daemon new inbox --realm team --serve inbox --serve admin base -- python3 -m app.inbox
```

- A daemon is in a realm, which is always named, and holds what that realm holds: its names, volumes, images, networks, devices, environment, working directory and limits.
  `--network WORD` of `daemon new` gives each task of the daemon that network, and each `--device WORD` a device.
  It has no names and no limits of its own.
  `--env` and `--workdir` of `daemon new` are those of `task run`, and they win over the realm's.
  A name is unique among the daemons of one realm, and has the form of a realm's name.
  No verb changes a daemon: a daemon with another command is removed and made again.
- Each start is a task as any other, with its own id, trace, output and end.
  Every command of `task` works on it by its id, and `task show` names its daemon.
  A task that it runs with no realm named ends with it.
- The next task starts when the last has ended, however it ended: status 0, a failure, `task stop` of it, a stop from outside of sealab, and `lost` are one case.
  The Linker never starts a task while the Runner may still hold a task of the daemon as running: one that is starting, one below another task of the daemon, one whose stop has not landed, and one whose removal has not landed.
  One case is not covered: a crash of the Linker while it removes a task that still runs.
  The next Linker goes on with the removal, and can start the next task before it lands.
- The wait before the next start is 1 second.
  It doubles after each run, to at most 60 seconds, and is 1 second again after a run of 60 seconds or more.
  The first start after a start of the Linker has no wait.
  A start that fails, as with an image that is gone, counts as a run that failed.
- `--cron EXPR` gives a daemon a schedule, as cron does, and the rules of the wait above do not apply to it.
  Every time is UTC: the expression is read in UTC, and `next_at` and the other times that the daemon shows are UTC, whatever the time zone of the host.
  `EXPR` has five fields, in this order: minute (0 to 59), hour (0 to 23), day of the month (1 to 31), month (1 to 12) and day of the week (0 to 6, where 0 is Sunday; 7 is refused).
  A field takes numbers, `*`, lists with `,`, ranges with `-`, and steps with `/` after `*` or a range.
  It takes no names of months or days, no `@` forms and no sixth field.
  When neither day field begins with `*`, a time matches when either day field matches.
  A day field that begins with `*`, as `*/2`, restricts the day with the other day field: both must match.
  An expression that matches no day, as `0 0 31 4 *`, is refused with `invalid_argument`, and so is every other bad expression, with a message that names the field.
  An expression whose matches are years apart, as `0 0 */31 2 0` (1 February that is a Sunday, which comes next after 2043 in 2054), is valid: the next time is found however far it is.
  `Parse` refuses each expression that has no match, so this case does not arise; as a guard, a daemon whose schedule has no next time starts no task and shows no `next_at`.
  `0 3 1 * *` is 03:00 UTC on the first of each month.
  `daemon new` starts no task: the first task starts at the first time that matches after the daemon is made.
  The daemon starts a task at each minute that matches.
  A time that comes while a task runs starts no second task: when the task ends, the daemon starts one task at once, however many times passed during the run.
  The end of a task, a failure included, moves no time, and no wait of 1 to 60 seconds follows it.
  A start that fails, as with an image that is gone, runs no task and serves no time: the daemon tries again after the wait of 1 to 60 seconds, until a start passes.
  `daemon start` of a stopped daemon ends the stop and starts a task now, and the daemon then waits for the next matching time; `daemon start` of a daemon that is not stopped changes nothing.
  The record keeps the expression and the time from which the next matching time counts: the time that the daemon was made, then the time of each start that passed.
  After a restart of the Linker or a reboot, a daemon that is not stopped and missed a time starts one task at once, and one that missed none waits for its next time.
  A daemon with `--cron` does not start a task at once after a reboot, as a daemon without it does.
  A daemon that is stopped misses no time: `daemon start` ends the stop, and times that passed during the stop give no start.
- `--serve NAME` makes the daemon a server, and may be given more than once.
  The daemon's realm binds `/NAME` to `./NAME`, and can lend it to the realms below it.
  Each task of the daemon binds a unix socket at `/run/sealab/serve/NAME.sock`, with mode 0666, for each name.
  A `NAME` is a service name, and appears once.
  It is none of the five names that are read as a path of the system's, such as `sealab.task` (see `docs/realm-contract.md`, "The system's paths").
  Without `--local`, `daemon new` refuses, with `already_exists`, a name that the maker of the realm bound, a name that a bind of the realm is below, an inward name of the realm that has a target, and a name that another daemon or a task of the realm serves; with `--local`, it refuses only the last of these.
  `--serve` with `--cron` is refused, by the command line and by the Linker.
  Without `--local`, the names count toward the 128 binds of the realm, with the binds that its maker made.
  The directory `/run/sealab/serve` is the task's own: the Linker makes it empty before the start, and it goes when the task ends.
  A task that outlives a restart of sealab keeps its socket.
  `daemon show` gives the names in `serve`, `daemon list` gives them in the column `SERVE`, and `sealab top` gives them in the key `i`.
  A terminal can cut the column (see `command-line.md`, "What a command prints").
  `daemon remove` keeps a name that a realm directly below the daemon's realm holds, as a name that nothing serves, and a call of it answers `unavailable`; any other name goes with the daemon.
  A `daemon new` of the same name then serves it again, and so does a `task run --serve`.
- `--local` goes with `--serve`, and keeps the names local: the realm gets no bind of them.
  A name that the realm still holds with nothing that serves it is a bind to `./NAME`, and reaches the daemon.
  A call reaches one by the local path `./NAME`, from a bind: in the realm above, `sealab realm bind --bind /PATH=./REALM/NAME` binds it.
  `daemon show` and `daemon list` write each as `./NAME`.
- The state of a daemon is `running`, `waiting` with the time of its next start, or `stopped`.
  A daemon with `--cron` gives its expression in `cron` of the JSON, and `daemon show`, `daemon list` and `sealab top` show it.
  While the daemon waits, `next_at` is its next matching time, or the time of the next try after a start that failed, or the present time when a time was missed or a start is due now.
  `daemon show` and `daemon list` give beside it the number of starts and how the last run ended.
  `daemon show` and `daemon list` give in `image` the full name that the next start uses: the one that the word leads to in the images of the realm now, so a `realm bind` that gives the word another image changes it.
  `image` is empty when the realm no longer holds the word, and a start then fails.
  They give the task too while it is starting or runs, or while its stop has not landed, also when the state is `stopped`.
  `daemon show` also gives the memory and the processor time of the daemon with all its runs: to the Runner, a daemon is a realm with no limit of its own, and the figures are those of its slice.
- `daemon stop` is final until `daemon start`.
  It records the stop first, ends the task that runs, and stops a daemon that waits.
  A task that runs below a stopped daemon, as after a crash between the record and the stop, is stopped by the Linker, which tries again until the stop has landed.
  `daemon start` starts a task with no wait.
  A stop of a daemon that is stopped and a start of a daemon that is not change nothing, and they are no error.
- `daemon remove` stops the task of the daemon and removes it with its ended tasks.
  `realm remove` removes the daemons of the realm too.
  A change of a realm that is refused while a task runs is refused while a daemon in it, or in a realm below it, is not stopped, and the message names the daemon.
- A realm holds at most 64 ended tasks of each daemon, apart from the tasks of every other daemon and of the realm itself.
- `realm show`, the tree of `task list` and `sealab top` show each daemon as a row with its state, and its tasks under it; in `top` a daemon whose task runs has one row, with the use of that task, and the tasks that the task ran under it.
  A daemon always has its row: `realm show` omits only the ended tasks, and `top` hides only the ended tasks.
  In `top`, a daemon that waits after a run that failed has the color of a failure.
  In `top`, a name that starts with `&` is of a daemon, the key `i` gives its schedule, and the columns `NET`, `DEV` and `IMAGE` hold the words of its network, its devices and its image.
  The filter finds a daemon by the word `daemon`, one with a schedule also by `cron`, and a daemon whose task runs also by the id of that task.
  In `top`, the cell of the state of a daemon is `run` while its task runs, and the line holds the use of that task; it is `stop` while it is stopped, the time to its next start while it waits (`45s`, `12m`, `3h`, `13d`), and `never` when it has no next time.
  The time is red after a run that failed.
  The key `i` says in the line of status the state in full, the time of the next start, the schedule, the last state and exit status, and the id of the running task.
  The Enter key, `o`, `t`, `p`, `u` and a double click on the line of a daemon open the view of its live task, or of its task that started last when none is live, also when `top` hides the ended tasks or the line is folded.
  A daemon with no task in the list opens nothing, and the line of status says `this daemon has no task to open`.
- The caller is the maker of the daemon's realm, as for a task that is run in a named realm.
  The endpoints are those of `/sys/task`, and no service of its own and no name to bind exist for them.
  Every other caller gets `not_found`.
- The path of a task that a daemon started has the daemon's id before its own: `/REALM/DAEMON/TASK`.
  The telemetry service keeps and reads a path by its prefix, so a reader in the realm sees the calls of such a task under `DAEMON/TASK`.
  No other service of this repository reads the shape of a path: the others write it in a log line.

A daemon is no service.
A service is an API that a realm can call, by a name that it holds, and a daemon is a task that the Linker starts again: no realm calls the daemon itself.
A daemon with `--serve` serves names, and a call of such a name reaches the socket of the daemon's task.

A daemon does not cover a program that hangs: a task that runs and does nothing is a running task, and the daemon starts nothing while it runs.
It sends no message to a person when its tasks fail.
A person or an agent that supervises a realm reads `daemon list` and `daemon show`, and `task output` of the last task, and acts on them.

## A reboot

A realm's record is on the disk, and it is what is true: the Runner's slice of the realm follows it.
A realm ends only by `sealab realm remove`, or with the realm that it is below.
A daemon persists with its realm, and a task does not.

- **At a start of the Linker,** each recorded realm that the Runner does not list is made again in the Runner, from the top down, with its id, its name and its limits, and then restored with its names.
  The Linker logs "realm made again" for each.
  So after a reboot every realm comes back, with its names, its attributes, its images, its volumes, the volumes that it owns, its environment and its working directory, and with no task.
- **A daemon** is made again in the Runner as a realm is, below its realm, and keeps its stop.
  A daemon that is not stopped starts one task at once, with no wait, when the Linker starts and finds no task of it that runs: after a reboot, or when its task ended while the Linker was away.
  A daemon with a schedule starts one task at once only when it missed a time ("A daemon").
  A task of it that still runs is kept, and no other starts, unless the daemon's own directory holds a directory `serve` (`docs/realm-contract.md`, "The socket").
- **A task that the Runner no longer holds** ends, and stays: its record says that it ended, and nothing starts it again.
  `task show` gives the state `stopped` and the reason `lost`; `task list` shows `stopped` with status `-`.
  `task wait` prints `task ID stopped` and exits 1, and `task output` returns no bytes, with or without `--follow`: its unit, and what it printed, are gone.
  `sealab task remove` clears it, as any task that ended.
  This holds also for a task that ended before the reboot.
- **An error of the Runner or of systemd** retires no realm.
  A realm whose make failed is restored with its record, and a `Spawn` in it makes it again.
  A Runner that answers `invalid_argument` says that the realm cannot exist: at a start the realm is held (see below), and while the Linker runs it goes.
- **A realm whose slice stopped while the Linker runs,** as at `systemctl --user stop sealab-realm.slice`, is made again by the next `Spawn` in it, which then starts its task, and by the next check of the Runner's list.
  A realm whose slice stayed loaded and inactive, held by the unit of a task that failed, takes a start again, and systemd starts its slice with the limits that it had.
  The Linker cannot tell a reboot from a slice that stopped, and does not try.
- **A removal that a restart or a reboot cut short** is finished by the next Linker, from the intent to remove in the record: the realm is not made again, and its records go when the Runner's `Remove` of it lands, which removes the volumes that those realms own, also when systemd no longer holds them.
- **A `New` that a crash cut short** before the Linker wrote the record again without the intent to remove made no realm: the record of a new realm holds the intent until the Runner made the realm, so the next start removes the record and what the Runner made of it.
  A crash after that write and before the answer leaves the realm, whose maker did not get its id: `sealab realm list` shows it by its name.
- **A start removes only what a record states the removal of.**
  A record that does not parse, a record whose realm above has no record, a realm whose names no longer pass the checks of `New`, a realm that the Runner says cannot exist, and a realm or a task whose record and the Runner differ on its parent are each held, with everything below it by the records.
  The Linker serves none of them, stops and removes nothing of them, keeps their records and logs `held` with the reason; the next start holds them again, and the operator decides.
  A realm or a task that the Runner holds and no record names is removed at a start that holds no record.
  A start that holds a record removes nothing that no record names, and logs "a record is held, so the start removes nothing that no record names": the records between a held realm and a realm above it may be gone, and then the Runner's removal of the realm above would take the volumes that the held realm owns.
  That line names in `strays` each realm and each task that the start would have removed, by its path of ids, the top-most first and at most 10, and counts the others in `rest`; it names no volume.
  No new realm or task gets the id of a realm that a record names above it and that has no record.
  To retire a held realm, the operator stops the Linker, removes the record of the realm and of everything below it by the records, `ID.json` in the state directory, and starts the Linker.
  A start that then holds nothing removes in the Runner each realm that no record names, and the volumes that those realms own.
  A held realm whose slice is gone, as after a reboot, leaves each volume that it owns, `sealab-rvol-ID-NAME` with each `.` of NAME written as `-`, which the operator removes with `podman volume rm`.
- **The record of the root,** `root-realm.json`, holds the names that the root binds (see `docs/reference/services.md`, "A name that the root binds") and its words of images, networks and devices (see `docs/reference/realms.md`, "The words of the root").
  One that does not parse or does not pass the checks is held: the root binds no name and holds no word, and a `realm bind` of the root answers `internal`.
  Each realm that takes a word of the root is held then, with what is below it, and every other realm restores.
  To retire it, the operator stops the Linker, removes the file or writes it right, and starts the Linker.
  A realm that takes a word restores only from a start at which the root holds the word.
- **An error of I/O at a start,** as of a record that cannot be read or of a realm directory that cannot be made again, fails the start and removes nothing, and systemd starts the Linker again.
- **A sync of the state directory that fails** after the write of a record fails no call: the Linker logs "a record is written and the state directory did not sync; a crash of the host can bring back the record before it", with the realm's id, and goes on, and the removal of a record logs "a realm record cannot be removed".
  When the host then loses power before a later sync of the directory, the next start can find the record before it, and acts as that record says: this is a known limit.
  So the realm of a `New` that answered can be removed, with the volumes that it owns; a `Bind` that answered can be undone, and the realm comes back as the record before the `Bind` says; a realm whose `Remove` began can come back without a volume that the Runner removed, so that a `Spawn` that needs the volume answers `unavailable`; and a task that ended can end again as `lost`, with a later time of its end.
  A loss of power before the next successful directory sync can also undo that `Bind`.
  Every record is in the one state directory, so the next sync of it that passes ends this limit.

`demo/ectoslavia.sh` shows it, as the one demo of epoch Ectoslavia.
The realm `ecto` has volumes and an environment (see `docs/reference/volumes.md`, "Volumes" and `docs/reference/realms.md`, "A realm's environment"), and the realm `ecto/low` below it has the volumes read-only.
A task runs in each, the host reboots in simulation, and the demo checks that both realms are back as they were, that the realm `ecto/kid`, removed before the reboot, is not, that no task runs, and that a new task in each realm reads what a task wrote before.
The simulated reboot stops the Linker, the Runner and `sealab-realm.slice`, empties `$XDG_RUNTIME_DIR/sealab/realms`, and starts the Runner and the Linker again.
It stops every realm of the host, so the demo refuses to start, and to reboot, when a realm exists that is not its own.
As `demo/demo.sh` does, it says before each step what it is about to do and why, and it pauses between the steps: `PAUSE` is the seconds of a pause, by default 3.
It takes about 15 seconds with `PAUSE=0`, and about 75 seconds with the pauses.

```
sh demo/ectoslavia.sh
PAUSE=0 sh demo/ectoslavia.sh
```

It needs `jq`, `git`, `podman`, `systemctl`, the images `localhost/sealab-base:dev` and `localhost/sealab-work:dev`, which the root holds under the words `base` and `work`, and a bare repository of sealab at `$XDG_STATE_HOME/sealab/repo/sealab.git`, or below `~/.local/state` when `XDG_STATE_HOME` is not set, which the operator makes, as with `git clone --bare CHECKOUT PATH`.
`SEALAB` names the `sealab` binary, as for `demo/demo.sh`.
It leaves no realm, no `.volume` file and no volume, also after a failure or an interrupt, and it then starts the Runner and the Linker if it stopped them.

The demo simulates a reboot and does not reboot the host.
