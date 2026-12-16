# A terminal view of a host

`sealab top` is a terminal view of the host's realms, tasks and telemetry: a command of `sealab` itself, in `internal/top`.
It is built, whole, and this note says what it is.
This note says what an operator sees and does, what the view reads, what it does not do, and what is open.
`docs/reference/telemetry.md`, "The view of a host", says how to run it.

## What an operator gets

1. **One screen shows the host as it is now.**
   The screen is the tree of realms, with the tasks of each realm below it, and a task that a task ran with no realm named below that task.
   It takes the whole screen above the line of status.
   Each line has the state, the processor as a share of one core, the time, the memory, the model calls, the tokens in and out, and the model.
   A pane too narrow for every column drops whole columns, in this order of what stays: the name, the state, the memory, the processor, the time, the calls, the tokens out, the tokens in, the model.
   A realm's line sums what is below it, and the first line under the head, `TOTAL`, sums the tree.
   By default the tree hides the tasks that ended, except one that has a task below it that did not end, and the selected one.
   The key `e` shows them again.
   The calls of a path that the lists no longer hold count for the deepest listed realm above it.
   Only calls with no listed realm above them are one line, `removed`.
2. **A line opens a view that shows what it does.**
   Enter, `o` and a double click on a task, a realm or `TOTAL` open its view, in a new pane of Rex or in place of the tree: `sealab view task`, `sealab view realm REALM`, or for `TOTAL` `sealab view realm`.
   What this note says of the stream and of the detail is true of each of the views of a task, of a realm and of the host, and `docs/reference/telemetry.md` says what each view has besides.
   The stream is the spans of the line's path and the paths below it, as they come, the newest last: so a realm shows the stream of every task below it.
   A line of the stream has the time, the duration or `open`, a mark for an error, the name, and last the place of a span below the selected line: the task or realm at the end of its path, by its label when it has one.
   A narrow terminal cuts the last column that it shows, so the name and the place go first.
   The stream starts with the newest 1000 exports of the path's traces that the read service keeps, and holds the last 1000 lines.
   A gap, where the service no longer keeps exports, is one line, `older exports are gone`.
3. **A span shows its detail.**
   The detail has the span's ids, times, kind and status, and its attributes, events and links as the export holds them.
   For a tool call of Claude Code, the attributes hold the tool, and its input and output when the realm's maker turned that content on.
4. **The keyboard does everything, and the mouse selects and opens.**
   In the tree, the arrows and `j`/`k` move, Enter and `o` open the view of the selected line, Escape clears the filter, `/` filters the tree by a part of a name, `e` shows or hides the tasks that ended, and `q` or Ctrl-C ends.
   A click selects a line, and a double click on the selected line opens its view.
   In a view, Enter and a double click on a span show its detail, Left and Right show the span before and after it, and Escape goes back.
5. **It reads the host and changes nothing on it.**
   In Rex, it opens panes.
   A stop or a removal of a task stays with the other commands of `sealab`.

The view is far smaller than `k9s`: one tree, four views, one detail, no command mode, no editing, no plugins.
It is a command of the one binary, so a host and an image hold it with no further program.
It needs a terminal on standard input and standard output: without one, it ends with one line and the status 1, and prints no table.

## What it reads

- **The tree.** `List` of `sealab.realm` and `List` of `sealab.task`, each 2 seconds.
- **The processor and the memory of a task.** `List` of `sealab.task` with `usage` true gives `memory_bytes` and `cpu_usec` of each running task (`docs/realm-contract.md`).
  The Runner reads them from systemd for that call.
  The view makes a rate from two reads of `cpu_usec`, and shows none for a first read or a counter that went down.
- **The model calls.** `Usage` of the read service gives the calls and the tokens by path, as the inference service counted them on the Linker's spans; a harness's own count is in no sum.
  The view reads at most 1000 parts of one answer; past that it shows no calls and says why.
- **The stream and the detail.** One `Follow` of the read service for the path of a view of a task, of a realm or of the host, with `last` 1000 at its start.
  The tree starts none.
  A `Follow` that ends starts again after a wait, from the cursor of its last line: the wait doubles from 1 second to 30, and is 1 second again after a `Follow` that gave a line or lived longer than its wait.
- **The trace.** `Trace` of the read service and the lists, each 2 seconds while a span of the trace is open, and `Follow` of the path of a task, at most 8 at once, when a line of that task unfolds or the detail of one of its spans opens.
- **Where the caller is.** The member `realm` of `GET /` of the socket, which names the caller's task on a task's socket.

## Who sees what

The read service gives a caller its own path and what is below it, and a task's own path has nothing below it.
So the tree at the host's socket shows the host: each line has its calls and a view with its stream.
At a task's socket, the tree shows the realms and the tasks that the task can list, with no calls and no stream, and the task itself on its first line, at `/`, with its own calls and a view with its spans.
Inside a task, `List` of `sealab.task` gives no task that the host ran in the task's realm.
A realm that binds no read service shows the tree with no calls, and a view with no stream.

## What it shows of a sender's text

A span, a name and a label hold what their sender wrote, so the view bounds each and keeps it on its line.

- A line of the stream keeps its cells and the text of its detail, made once when the line arrives, and no other part of its span.
  A name has 32 cells, a place 24, and a cell at most 8 bytes for each of its cells.
  The detail has at most 4 KiB of each value, 64 items of each list, and 32 KiB in all, with a mark where it cuts.
- Each control character, the newline too, each character of Unicode's class Cf, and each separator of lines becomes `?` in a cell, a title, the line of state and the status.
  Cf holds the characters that change the direction and those of no width, and also ZWJ and ZWNJ: so an emoji of several characters, and a word of a script that needs a joiner, show a `?`.
- In the detail, each line of a value after its first starts with `| `, so no value reads as a field.
- Each `[` in a cell, a title, the line of state and the status is followed by U+034F, COMBINING GRAPHEME JOINER, which has no width: then the screen's library reads no style tag in the text.
  Text copied from the screen holds that character, so a span's name pasted from the view does not match the name that the span holds.

## What it does not do

- It shows no content that a realm did not send. Whether a realm sends prompts and tool output is its maker's choice, by the realm's environment.
- It keeps nothing between two runs.
- It shows no log of a task: `sealab task output --follow` does that.
- It gives a removed realm no line. The calls of a removed path count for the realm above it, or are one line, `removed`, when no listed realm is above it.
- It stops no task.
- It shows no count of a model call that the inference service does not count, such as a call that was cut or refused.
  `observability.md`, "The count of a model call", says how the service counts a call.

## Open

- **A table for a pipe.** The view prints nothing without a terminal. Does a script need a table of the tree as an option?
- **A realm that binds `sealab.task` and no `sealab.realm`.** Each read fails there, and the tree is empty. Does the view show the tasks with no realms?
- **ZWJ and ZWNJ.** Does the view keep them inside a word or an emoji, and replace them elsewhere?
- **The mouse wheel, and a real terminal.** The tests run on tcell's simulation screen; no test holds the wheel, or what a terminal draws for U+034F.
