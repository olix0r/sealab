# Views that open each other: the design

This note proposes the noun `view`: one command for each view of the telemetry, the realms and the tasks.
A person, a program and a click in another view all open a view by the same command line.
Inside Rex, a view opens another in a new pane.
`sealab view task`, `sealab view realm`, `sealab view trace`, `--open`, and the tree of `sealab top` are built: `docs/reference/telemetry.md`, "The view of a host" and the three sections after it, says what they do.
The rest is proposed.
`top-view.md` says more of the tree and of the stream.

## What must be so

1. **A person opens as many views as the work needs, side by side.**
   A double click on a task in one pane opens that task in another pane, and the first pane stays as it is.
2. **A program opens the same views with the same commands.**
   An agent on the host makes a display of three tasks and their tokens, and needs no mechanism that a person does not have.
3. **The command line explains itself.**
   A reader of `sealab view --help` knows each view, its argument, and what its lines open.
4. **Without Rex, nothing misbehaves.**
   Each view works in any terminal, one at a time.
5. **A view reads and changes nothing,** as `sealab top` does.

## The commands

| Command | What it draws | What a line opens |
| --- | --- | --- |
| `sealab top` | the realms and the tasks, with what each uses | the view of the task, of the realm, or for `TOTAL` of the host |
| `sealab view task TASK` | the state of one task, and the stream of its spans | the detail of the span, in this pane |
| `sealab view realm [REALM]` | the same for a realm and what is below it, or for the host | the detail of the span, in this pane |
| `sealab view trace TRACE` | the spans of one trace, as a tree with their times ("The view of a trace") | the detail of the span, in this pane; `o` on a task: `view task` |
| `sealab view output TASK` | what the task prints, as it prints it | nothing |
| `sealab view usage [REALM]` | the calls and the tokens, by model | nothing |

`TASK` and `REALM` are an id or a name, as the other nouns take them, and `--realm` has its usual meaning.

Each view has one form of command and three outputs:

- **By default** it draws in this terminal, until `q` or Ctrl-C.
- **`--open right|below|tab`** draws it in a new pane of Rex, prints the id of that pane, and ends.
- **`--json`** prints its rows as they are now, one JSON object to a line, and ends. It needs no terminal.
  With `--open`, it prints one object with the new pane's id, and no rows.
  The three views that are built take it with `--open` alone.

One table in the code holds each view: its name, its argument, its help, its rows and what a line opens.
The help, the keys, the click and the guide read that table.
A test opens the target of each kind of line through the command line's own parser, so a click cannot name a command that does not exist.

## The keys

- In the tree, Enter, `o` and a double click open the view of the line. In Rex that is a new pane. Elsewhere it takes the place of the tree, and Escape goes back.
- In a stream, Enter and a double click show the detail of the span in this pane. Left and Right go to the span before and after it, and Escape goes back to the stream.
- In a stream, `o` on a span opens the trace at that span.

A span has a detail and a trace, because they show different things.
The detail shows what one span did, and the trace shows who started it and where the time went.

## The view of a trace

A trace of a team, as the view draws it when it opens, from a trace of 744 spans:

```
sealab.task/Spawn                   0.2s |█                                 |
  sealab.task driver-earlyanswer 1951.2s |██████████████████████████████████| +105
    sealab.task worker           1076.5s |███████████████████               | +283
    sealab.task reviewer          445.8s |                   ████████       | +156
    sealab.task repair             70.8s |                           █      | +30
    sealab.task reviewer2         296.9s |                            █████ | +160
```

- **It opens folded, and a fold never hides a task.** A folded line has the tasks that started below it directly below it, so the first picture is the tasks. The label names a task, and the number at the end of a line counts the spans that its fold hides.
- **Right unfolds a line, and Left folds it.** An unfolded task shows its turns, its model calls and its tools, each with its own number.
- **The bar is the time of the span within the trace.** A pane too narrow for the bar drops it, and keeps the duration.
- **Enter and a double click show the detail of the span,** as in a stream. `o` on a task opens the view of that task.
- **`o` on a span of a stream opens its trace** with that span selected and the lines above it unfolded. `sealab view trace TRACE` opens the same view with no span selected.
- **A tool's line names the tool,** by the attribute `gen_ai.tool.name` of OpenTelemetry's conventions.
- **A span with an error has a mark,** and a folded line has it too when a span below it has one.

The shape and the times come from `Trace`, which gives no attributes.
The name of the tool and the detail come from the exports, by `Follow` of the path of a task, when a line of that task unfolds.
The view never follows the path of a realm for this: that stream holds every task, and the store can hold gigabytes. A task's own path has one or two megabytes, and took 10 ms.
When the store no longer holds an export, its span stays in the tree, and its detail says that the attributes are gone.

A trace grows while its tasks run.
The view reads `Trace` again each 2 seconds while a task of it is open, and a task that runs has a bar up to now.
A span arrives when it ends, so a tool can arrive before the turn that holds it.
Such a span stands below its task until its parent comes.

## How a view opens a pane

`sealab` runs the program `rex`. There is no configuration, and no other multiplexer is supported.
Rex is present when `REX_BLOCK` is set and `rex` is on the path.

```
rex split -s $REX_BLOCK -b $REX_BLOCK --split=below --focus=false --json \
    --label 'task 6f9yphxl' --env SEALAB_SOCKET=/run/user/1007/sealab/linker/linker.sock \
    -- /usr/local/bin/sealab view task 6f9yphxl
```

- **It is a list of arguments, and no shell reads it.**
- **A click passes ids alone.** A label and a span's name are their sender's text, and neither goes into a command or into the label of a pane.
- **It names the pane to split.** Without `-b`, Rex takes the focused pane when `REX_BLOCK` is stale, and that pane can be any work of the person.
- **It passes the socket.** A new pane has the environment of Rex's server, and not that of the pane that opened it.
- **It names its own program by the full path.** Rex answers with success when the program does not exist, and the pane closes at once.
- **The first view opens below the tree, and each later one below the last that is still there.** The tree is wider than it is deep, and each view keeps the whole width.
- **A view remembers the panes that it opened.** A second open of the same line gives that pane the focus, or opens a new one when the pane is gone. It knows nothing of the panes that another view opened.
- **A call of `rex` has 5 seconds.** A failure is one line at the foot of the view, and the view goes on.

`--open` uses the same code.
With no Rex, it fails with the code `unavailable` and the status 1.

## How a program drives views

- **It opens them** with `sealab view ... --open`, or with `rex split -b PANE -- sealab view ...` when it wants its own layout. sealab has no language for layouts: Rex has one.
- **It reads the same rows** with `--json`.
- **It moves a view that runs** with `rex send-key`, as a person would. A view has no other way to be steered, and listens on no socket.

## The guide

`sealab skill view` is a new topic: the views, `--open`, and two displays to copy.
`sealab skill` names the topic only when Rex is present, so an agent in a realm reads no word of it, and the core keeps its size there.

## Who can do this

Rex has no scope: a process that holds its socket can type into each pane of the account.
So a realm never holds that socket, and an agent in a realm opens no pane.
Its own views work in its own task, at the task's socket, and show what the read service gives it.

## What it costs

- `sealab top` reads the lists and `Usage` each 2 seconds, and starts no `Follow`.
- `view realm` reads the lists and `Show` of the realm each 2 seconds, for the labels of new tasks, and one `Follow`.
- `view task` reads the lists once, to find the task's path, and then `Show` of that one task each 2 seconds and one `Follow`.
- A view of a task that ends, or that is removed, keeps its rows, says so, and stops its reads of `Show`.
- Ten views are ten streams of `Follow`. No test has measured them.

## What comes next

1. `--json` of the rows, and `sealab skill view`.
2. `view usage` and `view output`.

## What was tried

On 2026-12-15, on the host, with Rex 1.0.2-snapshot.3210, in sessions made for the trial:

- A split from a program took 35 to 44 ms, and kept an argument with spaces, quotes, `$` and brackets as it was. A variable given by `--env` reached the program.
- An anchor that is gone, and a focus of a pane that is gone, each failed with the status 3. A pane closed when its program ended.
- In the built `sealab top`, a double click on each of three tasks opened three panes, and the tree kept the focus.
  A second double click on the first task gave its pane the focus. Two quick clicks on two lines opened nothing.
  After `q` in a pane, a double click on its task opened a new one.
- `rex send-key` moved the view, and `--open` gave a pane for `right`, `below` and `tab`.

The clicks were the bytes of a mouse, written to the terminal, and no hand on the Rex app made them.
Not tried: a Rex server that does not answer, and the fall to the focused pane, which Rex's documents state.

- A trace of a team of five agents, 837 spans, opened as six lines. `o` on a span of a stream opened its trace in a new pane, with that span selected and in sight.
  With no Rex, a stream, its trace and a task's view opened in place of each other, and Escape gave each back as it was.

## Open

- **The height of the views.** Each new view takes half of the newest one. In a window of 50 rows the third view has about 6 rows. Do the views share the height, or does a later one open in a tab?
- **An agent in a realm that asks for a view.** A service of the host could take a view's name and an id, and never a command. Does an agent in a realm need to show a person something?
- **A restart of Rex.** The panes come back without their programs. Rex has an escape sequence by which a program says how to start it again. Does a view send it?
