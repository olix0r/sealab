# A realm's work, seen: the design

This note says how `sealab task list` shows the work of a realm: one row for each task, with its time and the last line of its log.
It is built as "The proposal" and the answers of "Open" say. The epoch's demo does not use it yet.
It serves two outcomes of the epoch: the second half of "A task says what it does now", and "To look at a realm is to see its work".

## The problem

A realm is what a person looks at, and the person asks: what happens in it?
`sealab task list` answers with one row for each task at and below a realm: its id, label, realm, image, state and status.

1. **A row says that a task runs, and not what it does.**
   A team of four agents shows `running` four times for 20 minutes.
   Each agent says its steps in its log, and `sealab task output --follow` shows them for one task.
   No command shows them for the tasks of a realm together.
2. **A row says a status, and not an outcome.**
   A review that answers PASS and one that answers REPAIR both show `exited 0`.
   A person reads each task's result to learn which.
3. **A row has no time.**
   Nothing says how long a task has run, or how long ago it ended.
   A task that works and a task that hangs look the same.
4. **Nothing follows the tree as it changes.**
   A person runs the list again. An agent above waits on one task at a time.

## Desired outcomes

1. **To look at a realm is to see its work.**
   One command gives one row for each task at and below the realm, with its state, its time, and one line of what it does now or how it ended.
2. **A person watches the work change** with that one command, and opens a transcript only for the task that needs it.
3. **An agent above reads the same rows** by the same command, and decides from them: wait, read a result, or stop a task.

The outcomes do not say where the line is joined to the row, or how a watch learns of a change.
Both are solutions, and "The proposal" chooses.

## Constraints

- **Closed.** A caller sees the tasks at and below its realm, as `sealab task list` gives them today, and no other.
- **Coherent.** No new primitive where the existing ones suffice.
  What a task does now is its log. A task gets no second way to speak of itself, and no model writes a summary.
- **No new reserved name.**
- **A person and an agent act in the same way,** and the guide tells an agent how.
- **The host level stays systemd and podman:** no process that keeps a view, and no store of events beside the journal and the Runner's records.
  The rule is about control state: what a realm holds, and the state of a task.
  A sink of telemetry is outside it (`docs/notes/observability.md`, "Constraints").
- **Bounded.** A view costs in proportion to its rows, and a view that leaves rows or lines out says so.
- **Outside this work:** approval of a single step, steering of a running task, tracing, and a graphical view.

## Done

- On a real host a person starts a team and sees, with one command, each agent's step while it works and each agent's outcome after, and opens no transcript.
- An agent that has the guide alone tells from the rows which task works and how each ended, and says so in its report.
- The epoch's demo uses the command for its step "watch the tree". This point is not built.

## The proposal

### The line is the last line of the task's log

One rule serves a running task and an ended one.

- For a running agent it is the step in hand, such as `Bash: go test ./...`.
- For an ended Claude agent it is the start of its final message, because the image writes each message of text to the log too. A review whose answer starts with PASS shows PASS.
- For a plain program it is what the program wrote last to standard error. A silent task has no line.

The cost on one host, in a realm with six tasks:

| Act | Time |
|---|---|
| `sealab task list` of the six | 4 ms |
| One read of a task's last log line, through sealab | 20 to 35 ms |
| Six such reads, one after another | 130 ms |
| Six such reads at once | 30 ms |

Each read starts one `journalctl` unit of systemd on the host, and asks for the last line alone, with the member `lines` of `sealab.task/Output`: a list of one task whose log is above 1 MiB took 0.01 to 0.02 s.

### The CLI joins the line to the row

`sealab task list` asks for the rows, as today, and then reads the last line of each row's log with the call that `sealab task output` uses.
The contract gets no new member, and each read is checked as any read of a log.

The other way is a member in the answer of `sealab.task/List`, which the Runner fills.
It is one call for the caller, and it puts the cost and the bound into the Runner.
The CLI goes first: it adds nothing to the contract, and it shows by use what a row needs before a service states it.

The command reads lines for a bounded number of rows, and says how many rows it left without a line.

### A row has the task's time

A running task shows how long it has run, and an ended task how long it ran.
systemd holds the start of a task's unit while the unit exists (`ActiveEnterTimestamp`).
The Linker writes the start into the task's record, beside the end that the record holds, so that the time outlasts the unit. The Runner keeps no record of a task.
What a task used, its CPU time and its memory, is outside this work.

### A watch repeats the list

`sealab task list --follow` prints the rows again at an interval until no task of the realm runs, as `--follow` of `sealab task output` goes on until the task ends.
It asks nothing new of a service.
The Runner keeps a bounded log of each task's start and end (`internal/runner/events.go`), which `Wait` reads. A watch that reads it would learn of a change at once, and it would need a new endpoint. It stays out until the interval proves too slow.

### The columns

`TASK LABEL REALM IMAGE STATE STATUS` gain two: `TIME`, and `LOG` as the last column. On a terminal the line is cut to the width that is left; off a terminal it keeps up to 200 runes, for an agent and a pipe.
`sealab realm list` and `sealab realm show` keep their counts: the list of tasks is the view.

## Open

Each point has an answer, which the build follows.

- **Whether the service gives the line,** and not the CLI. The CLI gives it first. `--json` stays as the service answers, with the time and without the line.
- **Whether `sealab task list` reads the lines always.** It does, in its table.
- **What a watch prints.** One behavior, on a terminal or not: the table once, and then one row for each task whose state or line changed, until no task runs. It appends and redraws nothing, as `sealab task output --follow` does.
  When a cell of a row is wider than its column, the watch widens the column and prints the header again before the row, so that each row stands in line.
- **The bound.** A list reads the lines of at most 64 rows, the running tasks first, and says on standard error how many rows it left without one. A watch asks again each 2 seconds.

Not settled:

- **A Codex agent's last line.** Its log is a transcript, and nobody read what its last line says.
- **An outcome that is no first line.** A review shows PASS only when its answer starts with it. That is a rule of the brief, and sealab does not check it.
- **A line that the journal dropped.** The journal has one rate limit for all tasks of the host's user (`docs/notes/task-transport.md`, "The log of a task"). A row then shows an older line, and nothing says so.
- **What the line shows to whom.** It holds an agent's command, and every caller above the task reads it, as it reads the log today.
