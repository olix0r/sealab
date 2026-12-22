# A terminal view of a host

`sealab top` is a terminal view of the host's realms, tasks and telemetry: a command of `sealab` itself, in `internal/top`.
It is built, whole, and this note says what it is.
This note says what an operator sees and does, what the view reads, what it does not do, and what is open.
`docs/reference/telemetry.md`, "The view of a host", says how to run it.

## What an operator gets

1. **One screen shows the host as it is now.**
   The screen is the tree of realms, with the tasks of each realm below it, and a task that a task ran with no realm named below that task.
   It takes the whole screen above the line of status.
   Each line has the id, the name, the state, in at most 6 cells, the image, the network, the devices, the processor as a share of one core, the time, the memory, the model calls, the tokens in and out, and the model.
   A pane too narrow for every column drops whole columns, in this order of what stays: the name, the state, the memory, the processor, the time, the calls, the tokens out, the tokens in, the model, the id, the image, the network, the devices.
   The cell of a state is `run`, `stop`, `exit`, `fail`, `lost` or the first 4 letters of another state, and for a daemon that waits the time to its next start (`45s`, `12m`, `3h`, `13d`), or `never` with none; a daemon whose task runs shows `run`.
   A name that ends in `/` is of a realm, and one that starts with `&` is of a daemon.
   The network and the devices are their words, and for a realm `⇄` and `▣` when it holds one; the key `i` names them.
   A daemon whose task runs has one line: the line shows the processor, the time, the memory, the calls, the tokens and the model of that task, and the tasks that the task ran stand below it, one step in.
   The key `i` says in the line of status what the line shows in short: for a daemon the state in full, the time of the next start, the schedule, the last state and exit status, and the id of its running task.
   A realm with one daemon or one running task is one line, `REALM#LABEL` with a task and `REALM&NAME` with a daemon, which Right splits in two.
   A realm's line sums what is below it, and the first line under the head, `/`, sums the tree.
   A task's line counts its own calls, and a folded one counts those of the tasks in its fold too.
   With a REALM, `sealab top REALM` shows the line of that realm in the place of `/`, and what is below it.
   By default the tree hides the tasks that ended, except one that has a task below it that did not end, and the selected one.
   The key `e` shows them again.
   The calls of a path that the lists no longer hold count for the deepest listed realm above it.
   Only calls with no listed realm above them are one line, `removed`.
2. **A line opens a view that shows what it does.**
   Enter, `o` and a double click on a task, a realm or `/` open its view, in a new pane of Rex or in place of the tree: `sealab view task`, `sealab view realm REALM`, or for `/` `sealab view realm`.
   Each of those views draws the tree of spans of "The view of a trace", from another start: a task shows the spans of its path, and a realm or the host one line for each trace at or below its path.
   `docs/reference/telemetry.md` says what each view has besides.
3. **A span shows its detail.**
   The view of a span has the span's ids, times, kind and status, and its attributes, events and links as the export holds them.
   For a tool call of Claude Code, the attributes hold the tool, and its input and output when the realm's maker turned that content on.
4. **The keyboard does everything, and the mouse selects and opens.**
   In the tree, the arrows and `j`/`k` move, Left folds the line of a realm or of a task that has lines below it and Right unfolds it, Enter and `o` open the view of the selected line, `i` says its state in the line of status, Escape clears the filter, `/` filters the tree by a part of an id, a name or a label, `e` shows or hides the tasks that ended, and `q` or Ctrl-C ends.
   A click selects a line, and a double click on the selected line opens its view.
   In a view, Right unfolds a line, Left folds it, Enter and a double click on a span open the view of that span, `o` opens its trace, and Escape goes back.
5. **It reads the host and changes nothing on it.**
   In Rex, it opens panes.
   A stop or a removal of a task stays with the other commands of `sealab`.

The view is far smaller than `k9s`: one tree of realms and tasks, one tree of spans for each view, no command mode, no editing, no plugins.
It is a command of the one binary, so a host and an image hold it with no further program.
It needs a terminal on standard input and standard output: without one, it ends with one line and the status 1, and prints no table.

## What it reads

- **The tree.** `List` of `sealab.realm` and `List` of `sealab.task`, each 2 seconds.
- **The processor and the memory of a task.** `List` of `sealab.task` with `usage` true gives `memory_bytes` and `cpu_usec` of each running task (`docs/realm-contract.md`).
  The Runner reads them from systemd for that call.
  The view makes a rate from two reads of `cpu_usec`, and shows none for a first read or a counter that went down.
- **The model calls.** `Usage` of the read service gives the calls and the tokens by path, as the inference service counted them on the Linker's spans; a harness's own count is in no sum.
  The view reads at most 1000 parts of one answer; past that it shows no calls and says why.
- **The busy Linker.** The tree starts one `Follow` of the signal `traces` with `last` 1, for its mark, and reads the times, the speaker and the name of each export, and counts no call to `sealab.telemetry.write`.
  It starts again after a wait, as the next item says.
- **The traces of a view.**
  The view of a realm or of the host has one `Follow` of its path, with `last` 1000 at its start, that names the traces to show.
  The view of a task has one `Follow` of its path, for the attributes and for the traces that its exports name.
  A `Follow` that ends starts again after a wait, from the cursor of its last line: the wait doubles from 1 second to 30, and is 1 second again after a `Follow` that gave a line or lived longer than its wait.
- **The trace.** `Trace` of the read service and the lists, each 2 seconds while a span of the trace is open, and `Follow` of the path of a task, at most 8 at once, when a line of that task unfolds or the view of one of its spans opens.
- **Where the caller is.** The member `realm` of `GET /` of the socket, which names the caller's task on a task's socket.

## The mark

The mark of `brand/` stands in the corner of the tree and says what the host does: it rests in a form that follows the running tasks, blinks while a task runs, and plays the Game of Life while the Linker is busy or the tasks change.
`docs/reference/telemetry.md`, "The view of a host", says when and how.

- **The wall has its own characters.**
  A character of braille has one color, and a dot of the wall that shares a character with a green dot of the chamber would turn green with it.
  So the wall's dots are always the color of the text, and the chamber's last row and last column share their characters with the wall: their cells live in the game and do not show.
- **The seeds are a fixed list.**
  A seed chosen at random could settle to another pattern, or to none, and the mark would never rest.
  Each seed of the list settles to the pulsar, and a test holds that.
- **The form follows the names, not the ids.**
  A task's id is new each time, so a form from ids would be a new form for the same work, and the mark would say nothing that a reader could learn.
  The names of the realms and the label are what the operator chose, so the same work has the same form on another day, in another process, and in any order of the list.
  The search for a form is bounded because it runs on the application's goroutine; a work that it finds no form for keeps the pulsar.
- **The calls of `/` do not count.**
  The host's own programs make them, and this view makes them with its own reads: if they counted, the mark would play for the view's own sake.
- **A call counts when it ends.**
  A span reaches the read service when it ends, so the view cannot know a call that is under way.

## Who sees what

The read service gives a caller its own path and what is below it, and a task's own path has nothing below it.
So the tree at the host's socket shows the host: each line has its calls and a view with its spans.
At a task's socket, the tree shows the realms and the tasks that the task can list, with no calls and no spans, and the task itself on its first line, at `/`, with its own calls and a view with its spans.
Inside a task, `List` of `sealab.task` gives no task that the host ran in the task's realm.
A realm that binds no read service shows the tree with no calls, and a view with no spans.

## What it shows of a sender's text

A span, a name and a label hold what their sender wrote, so the view bounds each and keeps it on its line.

- A tree of spans keeps what `Trace` gives of each span, and bounds each text of a sender when it draws a line; the detail of a span is made once, when its export comes.
  A name has 32 cells, a label and a realm 24, a command 120, and a cell at most 8 bytes for each of its cells.
  The detail of a span has at most 4 KiB of each value, 64 items of each list, and 32 KiB in all, with a mark where it cuts.
- Each control character, the newline too, each character of Unicode's class Cf, and each separator of lines becomes `?` in a cell, a title, the line of state and the status.
  Cf holds the characters that change the direction and those of no width, and also ZWJ and ZWNJ: so an emoji of several characters, and a word of a script that needs a joiner, show a `?`.
- In the detail, each line of a value after its first starts with `| `, so no value reads as a field.
- Each `[` in a cell, a title, the line of state and the status is followed by U+034F, COMBINING GRAPHEME JOINER, which has no width: then the screen's library reads no style tag in the text.
  Text copied from the screen holds that character, so a span's name pasted from the view does not match the name that the span holds.

## What it does not do

- It shows no content that a realm did not send. Whether a realm sends prompts and tool output is its maker's choice, by the realm's environment.
- It keeps nothing between two runs.
- It shows no log of a task: `sealab task output --follow` does that.
- It gives a removed realm no line, but for the realm that `sealab top REALM` starts at, whose last picture stays while the line of status says that the realm is removed. The calls of a removed path count for the realm above it, or are one line, `removed`, when no listed realm is above it.
- It stops no task.
- It shows no count of a model call that the inference service does not count, such as a call that was cut or refused.
  `observability.md`, "The count of a model call", says how the service counts a call.

## Open

- **A table for a pipe.** The view prints nothing without a terminal. Does a script need a table of the tree as an option?
- **A realm that binds `sealab.task` and no `sealab.realm`.** Each read fails there, and the tree is empty. Does the view show the tasks with no realms?
- **ZWJ and ZWNJ.** Does the view keep them inside a word or an emoji, and replace them elsewhere?
- **The mouse wheel, and a real terminal.** The tests run on tcell's simulation screen; no test holds the wheel, or what a terminal draws for U+034F.
