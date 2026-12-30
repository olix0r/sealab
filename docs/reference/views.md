# The views

This page is for a person at a terminal, who reads `sealab top` and `sealab view`.
A view reads and changes nothing.
A span is the record of one piece of work, such as a call or a task's life: its name, its start, its duration and the span above it.
A trace is the tree of the spans that have one trace id.
`telemetry.md` says what the telemetry service takes, keeps and answers.

## The view of a host

`sealab top` fills the terminal with a view of the socket, until `q` or Ctrl-C.
It draws one tree of realms and tasks, and each line opens a view.
The view is the tree of realms and tasks, with the id, the name, the state, the image, the network, the devices, the processor, the processor time, the memory, the model calls, the tokens and the model of each line, read each 2 seconds.
ID is the first column, of 8 cells for the id that the Linker makes: the id of a line of a realm, of a task or of a daemon, and empty for `/` and `removed`.
`removed` is one line that sums the calls of the paths that the lists no longer hold and that have no listed realm above them.
The column widens for a longer id, and shows it whole.
NAME holds the indentation of the tree and the name alone: the name of a realm and `/`, the label of a task, or `&` and the name of a daemon.
A task with no label has an empty NAME.
A pane too narrow for every column drops DEV first, then IMAGE, NET, ID, MODEL, IN, OUT, CALLS, TIME, CPU, MEM and STATE, and NAME stays.
`/` filters the tree by a part of an id, a name, a label or a state, or by the word `daemon`, or `cron` for one with a schedule; a daemon whose task starts or runs is found also by the id of that task.
A text with a mark finds a name as the tree writes it, as `svc/`, `&bot` or `jev&`.
The state is at most 6 cells: `run`, `stop`, `exit`, `fail`, `lost` or the first 4 letters of another state, and for a daemon that waits the time to its next start (`45s`, `12m`, `3h`, `13d`), red after a run that failed, or `never` with no next time; a daemon whose task runs shows `run`, and one whose task starts shows `star`.
NET marks the network of a line: `⇄` for a network and `⇢` for tethers, and `⇄⇢` on the line of a realm that holds both.
A blank NET of a task or a daemon means that it has neither.
A task has tethers when its start named no network and its realm held one then, and a daemon that waits has them when its next task gets them (see `docs/reference/realms.md`, "A realm's tethers").
DEV has the words of the devices of a task or a daemon, as `gpu`, in at most 12 cells, and `-` says that it has none.
IMAGE is the word of the image of a task or a daemon, as its realm calls it, such as `agent`, in at most 16 cells.
On the line of a realm IMAGE is blank and DEV is `▣` when the realm holds a device; the key `i` names what NET and DEV mark.
The three are blank for `/`, which is the root and sums the tree, and on the line of the task that the view runs in, whose network, devices and image the view does not know.
A daemon whose task starts or runs has one line: the line shows the processor, the time, the memory, the calls, the tokens and the model of that task, and the tasks that the task ran stand below it, one step in.
Its NET says what that task has, and that of a daemon that waits says what the daemon has.
The task of that line has no line of its own, and a fold of the line counts the calls of the task and of the tasks below it.
`i` says in the line of status the state of the selected line in full, and for a daemon the time of the next start, the schedule, the names that it serves, the last state and exit status, and the id of its task that starts or runs.
It also names the network and the devices of a task or a daemon, and the networks and the devices of a realm, and says `tethers` for each that has them.
A network can have the word `tether` too: `i` then says `network tether`.
MODEL names the model of a line's calls, as the service of the call names it, or counts the models when there are more than one.
A realm's line shows the realm as a whole: the figures of its slice include every task and realm below it.
A line of a task sums the memory, the processor and the time of the task with those of the tasks below it, and shows the task's own calls, tokens and models.

`sealab top --open WHERE` has the form of the verbs of `sealab view`: the same places, `--near PANE`, the id of the new pane on standard output, `--json` with `--open` for `{"pane":"ID"}`, the same misuses and the same codes (see "The view of a task").
It needs no terminal.
Rex is a terminal multiplexer, and PROGRAM is the absolute path of this `sealab`.
The pane of Rex runs `PROGRAM top` and has the label `top`.

`sealab top [REALM]` starts at one realm.
REALM is a name or an id, as `sealab view realm` takes it, and `--realm NAME` has its usual meaning; two different realms are a misuse.
A realm that does not exist is refused before the screen starts, and with `--open` too, as `sealab realm show` refuses it.
The tree has the line of the realm in the place of `/`: first under the head, always in sight, with the sums of what is below it, with its whole name and with no fold.
The tree shows what runs there now and what it uses; `sealab view realm` shows what was done there, and when.
Below it is what is below the realm, at the left edge, and no line `removed`.
Enter, `o` and a double click on it open the view of that realm.
When the realm is removed while the view runs, the tree keeps its last picture and the line of status says `removed`.
The pane of Rex runs `PROGRAM top ID` with the id of the realm, which passes a check of its form, 1 to 32 lower-case letters and digits, first, and has the label `top ID`.

The tree takes the whole screen above the line of status.

**The line of status.**
The last line of each view is a bar of keys and one short fact.
The keys stand at the left.
Each key is reversed, and its word after it has the terminal's own colors.
A key has the word of what it does in the view: `q Quit`, `←→ Fold`, `←→ Step`, `←→ Window`, `↑↓ Scroll`, `nN Sibling`, `⏎ Open`, `⏎ Span`, `⏎ Task`, `t Trace`, `o Task`, `p Output`, `d Daemon`, `u Usage`, `i Info`, `/ Filter`, `e Ended`.
`l` changes: `l Log` in the view of an output and `l Output` in the log.
`t` changes too: in a small pane of a view of a realm, `t Traces` shows the traces in the place of the part `holds`.
Tab changes too: in the view of a task, `Tab Detail` stands in the bar of the spans and `Tab Spans` in that of the part `detail`.
`Esc` shows only when it does what no one can guess, and stands after `q Quit`: `Esc Back` in a view that another view opened and in the traces of a small pane of a realm, and `Esc Clear` in the tree while a filter holds.
Two keys have a space of two cells between them.
The fact stands at the right.
It is the count of the view, such as `39 ended`, `12 spans`, `7 traces`, `2 of 3 siblings` (a span with no sibling has no count), or for an output the state of the task and the time that it ran, `exited 0  30m16s`.
A state that lasts takes the place of the count, so that it hides no key.
Of two states the first of this list shows: the realm or the task is removed, no read service answers, the view has no path to read and says why, the view holds the newest 200 traces or the first 10,000 spans, a `Follow` starts again, the Runner cut the output, a filter holds, and the trace lacks the span that the view started on.
The line has no name of a command, no path of a socket and no time of the last read.
A read that fails takes the whole line in place of the keys, such as `read failed: the Runner does not answer`, and the keys come back when a read works again.
The answer to a key that did nothing takes the whole line in the same way, and goes at the next key or click; so does the failure of a call of `rex`, when it comes.
A failed read shows again after the answer, when it still fails.
A narrow pane drops whole keys from the right, and never a part of a key or of a word.
The fact keeps its place, and is cut with `…` to half of the line.
A text that a sender, a filter or an error brought passes the bounds below.
The tree and each view have the terminal's own text color and palette (see "The colors of the views"), and the selected line is reversed.

**The lines of the tree.**
The tree shows no spans: the tree of spans of a line is in the view of that line (see "The view of a task" and "The view of a realm and of the root").
The tree leaves out the tasks that ended, except the selected one and each one with a task below it that has not ended.
The calls of a realm and of `/` still hold the calls of the tasks that it leaves out.
`e` shows them and hides them again, and `/` searches them too.
Left folds the line of a realm, and the line of a task that has lines below it, and Right unfolds it.
On a folded line, and on one with nothing to fold, Left selects the line above it in the tree; Right on an unfolded line does nothing.
`/`, `removed` and the task's own line at a task's socket do not fold.
A realm that holds one line, of a daemon or of a task that has not ended, shares that line: the line of the realm has the state, the image, the network or the tethers, and the devices of the daemon or task.
Its id and its numbers are those of the realm.
Its name is `REALM#LABEL` with a task, as `lab#lead`, and `REALM&NAME` with a daemon, as `bot&simhorse`.
It is `REALM#` or `REALM&` alone when the label or the name is empty or repeats that of the realm.
The name has two styles: `REALM` has the color of a realm, and the mark and what follows it have the style that they have on a line of their own (see "The colors of the views").
On it, Enter, `o` and `u` open the view and the usage of the realm, `t` and `p` open the trace and the output of the task, and `i` says the state of the daemon or task.
Right splits it into its two lines, and Left on the realm joins them again.
The two lines also stand apart while the daemon or task is selected, while `e` shows the tasks that ended, and while a filter holds.
When the task ends while the line is selected, the selection goes to the line of the task, which stays until the selection moves.
With a REALM, the line of that realm shares its line with none, and the realms below it do.
The tree folds by itself each realm that has lines below it and in which nothing runs at any depth, the highest one that holds, so that it shows what runs and not the work that ended.
Something runs in a realm while a task below it has not ended, and while a daemon is below it in any state: a person looks there for a daemon that waits or that failed.
So a tree in which nothing runs shows its top level, and with a REALM the rule holds for the realms below it.
Such a realm unfolds when a task starts or a daemon is made below it.
It folds again 30 seconds after the last read that saw something run in it, so that the tree does not jump between the end of one task and the start of the next.
A realm in which the view saw nothing run folds at once.
A realm that holds the selected line does not fold by itself.
A person's Left that folds a realm, and Right that unfolds it, take the place of this rule while the view runs.
A Right that splits a shared line keeps the realm unfolded, and a Left that joins the lines again gives it back to the rule.
No other line folds by itself.
A person's fold stays, by the key of its line, while the view runs: also when tasks start and end below it and when the lines move.
A fold goes when the realm comes to share its line with its one daemon or task.
When the selected line goes into a fold, the line of the fold is selected.
A folded line has `+N` after its name, the count of the lines that its fold hides of those that would show, so no task that ended while those are hidden.
The line of a realm sums what is below it already.
The line of a task counts its own calls alone, so a folded one counts the calls, the tokens and the models of the tasks in its fold too, and its own alone again when it unfolds.
`/` does not change with a fold.
A line that the filter finds shows, also below a fold, and with no filter the folds of a person are as they were.
Esc clears the filter, and folds nothing.
It keeps nothing between two runs, and it stops no task.
It shows no content that a realm did not send: whether a realm sends prompts and tool output is its maker's choice, by the realm's environment.
It shows no count of a model call whose server runs in a realm that holds no `/telemetry/write`, because that server sends no span.
When no other call counts, the view of the usage says `no model calls in this window`, also when such calls were made.
It shows no count of a model call that the inference service does not count, such as a call that was cut or refused.
It reads the service at `/telemetry/read`, or else `sealab.telemetry.read`, and no other service of its protocol.
Enter, `o` and a double click on the line of a task, of a realm and of `/` open the view of that line: the view of a task, the view of a realm, and for `/` the view of the root, which is a view of a realm too.
On the line of a daemon they open the view of one task of the daemon (see `docs/reference/tasks.md`, "A daemon").
On the line `removed`, and on each line that has no spans, they open nothing, and the line of status says that the line has no spans.
A modifier on the key or on the double click chooses the place of the pane (see "The view of a task").
`t` on the line of a task opens the trace of the task, whole, by the `trace_id` that the lists give, and on the line of a daemon the trace of the task that Enter opens there.
On another line, on a line that has no spans, on a task with no `trace_id`, and on a daemon with no task in the list, `t` opens nothing, and the line of status says why.
`p` on the line of a task opens what the task prints (see "The view of an output"), and on the line of a daemon what the task that Enter opens there prints; on another line it opens nothing and says why.
In the view of a task and in the view of a realm, `o` or `t` on a span opens the view of its trace (see "The view of a trace").
Tab does nothing.
In each list a step of the wheel moves the lines and the selection by one line, so the selection stays in sight and a read does not bring the list back to it.
In the part `holds` of a view of a realm a step moves the selection by one line, as Up and Down do, and the lines move only to keep it in sight.
In the text of a span the wheel scrolls the text.
Each view asks the terminal for clicks, the wheel and drags, and never for the movements of the mouse.
In each view, the second of two quick clicks on two lines selects its line and opens nothing.
A terminal can send Escape as one byte, the screen's library waits 50 ms for what follows it, and a movement in that time takes the Escape with it.

```
$ sealab top
$ sealab help top
```

Without `--open`, it needs a terminal on standard input and standard output, and it opens `/dev/tty`.
Without `--open`, and without a terminal or with one that does not start, it ends with one line on standard error, the code `unavailable` and the status 1.
`q`, Ctrl-C, SIGINT, SIGTERM and SIGHUP each end it with the status 0, and restore the terminal.

The tree reads `List` of `/sys/realm` and `List` of `/sys/task` with `usage`, and `Usage` of the read service.
The view makes the share of a processor from two reads of `cpu_usec`, and shows none for a first read or for a counter that went down.
It reads at most 1000 parts of one answer of `Usage`; past that it shows no calls, and says why.
The calls and the tokens are those that the inference service counted; a harness's own count is in no sum.
The view learns the caller's task from the member `realm` of `/sys/service/List`.
The tree starts one `Follow` for its mark (see "The mark"), and no other: a view reads `Follow` of the read service.
The view of a realm or of the host starts one `Follow` of its path with `last` set to 1,000, so it reads the newest exports and not the oldest that the store keeps, and it gets from them the traces that it shows.
A `Follow` of a view that ends starts again by itself after a wait of 1 to 30 seconds, from the cursor of its last line and with no `last`, and the line of status of the view says `Follow starts again`.
The wait doubles, and is 1 second again after a `Follow` that gave a line or lived longer than its wait.
On the host's socket each line has its calls and its view.
At a task's socket, the read service gives the task its own path alone: the task's own line, the first line under `/`, has its calls and its view, and no other line has either.
`/`, under the head, sums every line, the hidden ones too, and stays in sight when the tree scrolls.
A realm's line keeps the calls of what ran below it after its removal.
With no read service, the tree has no calls, and a view has no spans.

A span holds what its sender wrote, so the view bounds each text and keeps it on its line.
Each control character, the newline too, each character of Unicode's class Cf and each separator of lines becomes `?` on one line: that holds the characters that change the direction and those of no width, ZWJ and ZWNJ too, so an emoji of several characters shows a `?`.
Each `[` is followed by U+034F, which has no width, so the screen's library reads no style tag in the text; text copied from the screen holds it.
In a tree of spans, the name of a span has at most 32 cells, the label of a task 24, the name of a realm 40 and a command 120, and a text has at most 8 bytes for each of its cells.
The detail of a span has at most 4 KiB of each text, 64 items of each list and 32 KiB in all, with a mark where it cuts.
In the detail, each line of a value after its first starts with `| `, so no value reads as a field.

### The mark

The mark of `brand/` stands in the bottom right corner of the tree, where it covers no text, and goes when it has no room.
It rests when no task of the tree runs, and one dot of it blinks while one runs.
It plays when a task starts or ends, and while the Linker is busy: when the calls of `/sys/task/Spawn` that ended in the last 2 seconds took 800 ms or more together.
A call from the host's socket does not count.
The span of a connection is no such call (see `telemetry.md`, "The store").
Its form follows the names of the running tasks, so the same work has the same form.
A double click on it plays it once.
It reads the times, the speaker and the name of each span from one `Follow` of the signal `traces`, with `last` set to 1.
With no read service it does not show that the Linker is busy.

## Who sees what

The read service gives a caller its own path and what is below it, and a task's own path has nothing below it.
The tree shows the realms and the tasks that the caller can list, and "The view of a host" says which lines have calls and a view at each socket.
Inside a task, `List` of `/sys/task` gives no task that the host ran in the task's realm.
`sealab top` and the views of a task, a realm, a service, a trace, a span and the usage need `/sys/realm`, `/sys/task` and `/sys/service` in the task's realm.
Without one of them they cannot read the lists.
Calls, usage and spans need `/telemetry/read` too.

Rex has no scope: a process that holds its socket can type into each pane of the account.
So a realm never holds that socket, and an agent in a realm opens no pane.
Its views work in its own task, at the task's socket, and show what the read service gives it.

## The view of a task

`sealab view task TASK` fills the terminal with a view of one task, until `q`, Ctrl-C, SIGINT, SIGTERM or SIGHUP, and ends with the status 0.
TASK is an id or a label, with `--realm` as the verbs of `task` take it, and a task that does not exist is refused before the screen starts, as `sealab task show` refuses it.
The upper part is the task's id, label, realm, image, network and devices when it has them, state with its exit status or reason, time, memory and processor time, as `Show` of `/sys/task` gives them.
Below it, the part `detail` shows what the task started with, and below that the tree of the task's spans.
The part `detail` is the part `holds` of the view of a realm, with the same keys, folds and bounds ("The view of a realm and of the root").
It takes at most the rows that leave the spans their border and three lines.
It has the section `command` for each task, and for a task with tethers the sections `refused`, `opened` and `tethers` after it.
When the view opens, `refused` is open if there is a refusal, else `tethers` if the task has tethers; with neither, each section is folded.
This holds until a person moves in the part; after that a new line folds and opens nothing.

**The section `command`** shows the member `args` of `Show`.
Its count is the number of arguments.
Folded, it is one line: the arguments as `sealab task show` prints them, cut with `…` to the pane.
Open, each argument starts a line of its own with its number, whole and wrapped to the pane, and it wraps again when the pane changes its width.
A line end inside an argument starts a line with `| `.
A line that the view wrapped has no such mark, so no text of an argument reads as another argument.
An argument has the bounds of a sender's text ("The view of a host"): each control character but the line end is `?`, a tab is a space, and it chooses no color.
The section shows at most 64 KiB of the arguments, and then a last line says how many bytes are left out.
A task with no `args` shows `command 0  the image's own`.
A task that an earlier version of the system recorded has no `args` in its record, and shows so too.
The view shows no variable of the start and names none: a value can be a token.
A daemon has no view of its own: Enter on its line opens its task, whose command is that of the daemon.

**The section `tethers`** has a line for each rule of each tether that the task started with, as `tethers` of `Show` of the task gives them, and never those that the realm holds now.
The path stands on the first line of a tether alone.
The count of the section and its folded line are of the tethers, and not of the rules.

**The sections `refused` and `opened`** show what the task opened and what was refused.
For a task that `Show` gives tethers for, and for no other, the view reads `Output` of `/sys/task` with the stream `tether`, `lines` 1000 and `follow`.
Each line is one JSON object of `sealab-tether` ("The facts" in `tether/docs/reference.md`).
One line of a section is one place: the name or the address, the port, the `proto` and the direction.
It has the time of the last fact, the count of facts as `12×`, and the place; the newest is the first.
The count of a line of `opened` is that of its `open` facts, or of its `close` facts when they are more.
The lines do not move while the person has the selection in the section: a new place then comes after the others.
A place is `NAME:PORT` when the fact has a name, and `NAME` for a refused lookup.
Otherwise it is `ADDR:PORT`, with an address of IPv6 in brackets, and the last column has the name when an earlier `resolve` of the task gave that address for one name alone.
A fact with no port has the place `ADDR`, and a fact that came in has `in` before its place.
A line of `refused` gives the `why`: `no-allowance` shows as `no tether`, and any other as `sealab-tether` wrote it, with a space for each `-`.
A line of `opened` gives the path of the tether that has the `allowance` of the fact as a rule, the first by name when two tethers have it, and the sums of `up` and `down` of its `close` facts.
A `resolve` alone opens nothing and makes no line.
The folded line of each section has the count of places and the first of them that fit.
The count, the places and the lines of `refused` are red when there is a refusal, and the word `refused` has no color.
A task that runs with tethers and has no fact yet shows `refused 0` and `opened 0`; before the first answer each shows `…`.
A name and an address in a fact are text that the task chose: they have the bounds of a sender's text ("The view of a host"), and choose no color.

The count of a section ends with `+` when the view knows that the section can lack a place, and its last lines say why.
On a host whose Runner has an `--output-limit` below its default of 1 MiB, an answer can lack older facts, and the view does not say so.
The facts that `sealab-tether` left out show as `7 refusals left out` or `3 openings left out`.
A count of lookups that `sealab-tether` left out shows nowhere: its one effect is that the name beside an address can be missing, and a count with an unknown `of` counts in `N lines not read`.
The refusals left out can include lookups in the facts of an earlier `sealab-tether`, which wrote one count for both.
A section holds at most 256 places; past that the oldest go, and the last line says `N places left out`.
A read that begins with 1,000 lines, or with nearly 1 MiB of them, can lack older ones, and each section says `older facts not read`.
A line that is no JSON, has more than 64 KiB or has an `ev` that the view does not know counts in `N lines not read`, and stops nothing.
A read that fails says so in the line of status, keeps the sections, and their counts end with `+`.
A follow that is cut starts again as the log of the view of an output does.
The end of the facts comes again then, so the view makes its sections new from that read and counts no fact twice.
When the task has ended, one more read gives the last facts, and the sections stay.
A task that the host lost has no facts, and the counts end with `+`.

The lower part is the tree of the task's spans, drawn as "The view of a trace" draws a trace, from the path of the task's line in `sealab top`.
The span of the task's own life shows on no line, because the upper part says what it says: its children stand at the left edge.
Each line starts with the time of its start, `15:04:05`, in local time, and has no bar.
The line of another task has its realm in a column before its label, as "The view of a trace" says.
The traces are the task's own, which `trace_id` of the lists names, and those that the exports of its path name.
The shape, the times and the names come from `Trace` of the read service with the task's path, and the attributes from `Follow` of that path.
A view that would start with one line unfolds it, and then the only line below it, and so on, until a line has more than one line below it or nothing.
So the view of an agent's task opens on the lines of its turn.
The newest line is the last, and the view follows it while the last line is selected; another selection stays on its span.
Enter and a double click on a line open the view of its span (see "The view of a span"), and `o` and `t` open its trace at that span.
The bounds on a sender's text are those of "The view of a trace", and the keys are too, with Tab between the part `detail` and the spans.
The line of status of the spans has `Tab Detail`, and names no `n` and `N`.
The line of status of the part has `←→ Fold`, `Tab Spans`, `t Trace` and `p Output`, and `t` and `p` act on the selected span.
When the screen has fewer than 24 rows, the upper part is one line with no border: the id, the label, the state with its exit status, the time, the memory and the processor time, in this order, so that a narrow pane cuts the last ones.
Such a pane shows the spans, and Tab shows the part `detail` in their place, and Tab again the spans.
The one line has `3 refused` after the state, red, and nothing when there is no refusal; a `+` after the number says that the view can lack one.
A removal and a read that failed show on that line first after the id, and the line of status says them too.
The upper part changes with the size of the pane while the view runs.
While the task runs, the view reads `Show` of the task and `Trace` each 2 seconds, and the lists with `Trace`.
It reads `Show` no more when the task has ended, and `Trace` no more when the task has ended and no span is open.
When `Show` answers `not_found`, the view keeps what it shows, says that the task is removed, and reads `Show` no more.
At a task's socket, for each task but the caller's own, and with no read service, the view reads no `Trace`, and the line of status says why it has no spans in its fact.
Without a terminal it ends with the code `unavailable` and the status 1.

```
$ sealab view task --realm team helper
```

`--open WHERE` opens the view in a new pane of Rex, prints the id of the new pane alone on standard output, and ends with the status 0.
WHERE is `right`, `below` or `tab`.
It needs no terminal, and it finds the task first, so a wrong TASK opens no pane.
With `--json` it prints `{"pane":"ID"}`.
With `--json` and no `--open`, each verb of `view` but `output` prints its rows and needs no terminal (see "The rows as JSON").
`sealab top --json` and `sealab view output --json` without `--open` are misuses.
Rex is here when the variable `REX_BLOCK` is set and not empty and a program `rex` is on the path.
sealab supports no other multiplexer, and has no configuration for one.
Otherwise `--open` fails with the code `unavailable` and the status 1, and so does a `rex` that fails: the message holds the first line that `rex` wrote on standard error.
`--near PANE` splits PANE, and not `$REX_BLOCK`, in the command below: `-s` and `-b` both take PANE.
PANE is `block:` and a UUID, as `--open` prints it; any other text, a label too, is a misuse that calls no `rex`.
`--near` without `--open`, and `--near` with `--open tab`, are misuses.
Without `--near`, `--open` splits the pane of the caller, so three views opened in a row leave the caller an eighth of its height, with the newest view first.
sealab has no language for layouts and no command that closes a pane: `rex block close PANE` closes one.
When `rex` ends with the status 3 for a PANE that `--near` gave, the command fails with the code `not_found` and the status 1, names PANE, and opens nothing.
The command that runs is `rex split -s $REX_BLOCK -b $REX_BLOCK --split=right --focus=false --json --label 'task ID' --env SEALAB_SOCKET=SOCKET -- PROGRAM view task ID`, or for `tab` `rex run -s $REX_BLOCK --focus=false --json --label 'task ID' --env SEALAB_SOCKET=SOCKET -- PROGRAM view task ID`.
It is a list of arguments with no shell.
ID is the task's id and never its label, SOCKET is the absolute path of the socket that this process reads, and PROGRAM is the absolute path of this program.
`-b` names the pane to split: without it, Rex takes the focused pane when `REX_BLOCK` is stale, and that pane can be any work of the person.
`--env` passes the socket, because a new pane has the environment of Rex's server.
PROGRAM is a full path, because Rex answers with success for a program that does not exist, and the pane closes at once.
A click passes no label of a task and no name of a span, because they are their sender's text.

In Rex the view opens in a new pane and the focus stays on the tree.
With no modifier, the first pane opens below the pane of `sealab top`, and each later one below the newest pane that this run opened and that still exists.
A second open of the same view with no modifier gives the focus to the pane that it has, and opens a new pane when that pane is gone.
A modifier on the key or on the double click that opens a view chooses the place: Alt opens the view to the right of the pane of this process, and Ctrl opens it in a new tab.
With both, Ctrl wins, and Shift and Meta change nothing.
Ctrl with `o`, `t`, `p`, `u` or `d` opens what the letter opens, in a new tab, whether the terminal sends it as a key of its own or as the letter with Ctrl.
A modifier always opens a new pane, also when the view has one, and that pane is then the newest pane of the view.
A pane that Alt opened is a pane of this run: the next view with no modifier opens below the newest of them.
A pane in a tab is not: a tab is not in the list of panes to open below, so a view with no modifier never opens in a tab, where the person does not see it.
A second open of the same view with no modifier gives the focus to its pane in the tab.
A terminal can keep a key or a click with a modifier for itself, or send Ctrl and Enter as Enter alone, and the view then opens below; a letter takes the modifiers as Enter does, and on the line of a task in the tree `o` opens what Enter opens.
With no Rex a modifier changes nothing.
A double click on the mark plays one call with any modifier, and opens nothing.
`rex` ends with the status 3 for a pane that is gone, and any other failure shows in the line of status.
Each call of `rex` runs off the screen, one at a time, and ends after 5 seconds.
With no Rex, the view takes the whole screen in place of the tree, and Esc gives the tree back.
A view that opens another view, as a view of a task opens a trace, does the same: in Rex a new pane, and with no Rex the whole screen, and Esc gives the view before back, as it was, however deep the views go.

## The view of a realm and of the root

`sealab view realm [REALM]` has the form of `sealab view task`: the same keys in the traces, the same end, the same refusal before the screen starts, `--open WHERE`, `--near PANE` and `--json`.
`--json` without `--open` prints the rows: one for each trace, the newest 200 at most (see "The rows as JSON").
REALM is a name or an id, as `sealab realm show` takes it, and a realm that does not exist is refused before the screen starts.
The upper part is the realm's name, id, limits, memory and processor time, as `Show` of `/sys/realm` with `usage` gives them.
After the id, the line `below` names each realm below it, by its name within the realm, such as `review, work`; a realm with none has no such line.
Below those lines, the part `holds` shows what `Show` of `/sys/realm` gives of the realm, in nine sections: `reaches`, `serves`, `volumes`, `images`, `networks`, `tethers`, `devices`, `variables` and `daemons`.
A section with no member does not show: it has no line, and the selection does not stop in it.
When no section has a member, the part has the one line `(the realm holds nothing)`.
`reaches` holds what the realm reaches: the member `services` of `Show`.
`serves` holds one line for each name that a daemon or a task of the realm serves, a local name too.
A stopped daemon serves none.
Each section is one line when the view opens: its word, its count and the first names that fit, such as `reaches   16  anthropic, bsky.read, git, …`; the names end with `…` when more follow.
`serves` does not show until a read of the holders gives it a name.
Tab moves the selection between this part and the traces, and the line of status shows the keys of the part that has it: `←→ Fold` and `⏎ Open`.
Up and Down select a line of the part.
A click on a line of the part selects it and moves the selection to the part, and a click below the last line selects nothing.
A double click on a line does what Enter does there.
Right and Enter on the line of a section show one line for each member and fold the section that was open, so one section is open at a time; Left folds the open section.
An open section takes at most half of the pane's rows with its own line, and scrolls within them.
A line of `reaches` has the name, the protocol and the source, or the name that it leads to; a volume's has its name, path, mode and source; an image's, a network's and a device's its word and source; a tether's, one for each rule, its path, on the first alone, and the rule; a daemon's its name, state, schedule and the names that it serves; a variable's its name alone, as its value can be a token.
Enter on a line of `tethers` opens nothing.
Enter on a line of `reaches` opens the view of that service ("The view of a service"), and a modifier chooses the place of its pane, as in the tree of `sealab top`.

A line of `serves` has the name as `./NAME`, the daemon or the task, the protocol or `a set`, and `held by` with each realm that has a path to the server, `/` for the root.
Right and Enter on a line of a set open the set below it, one step in, and Left and Enter close it.
A member has its name and its protocol, `a set` or its error, and a member that is a set opens in the same way.
The view shows the first 256 members of a set, and says how many it leaves out.
The view asks for the set of a member only when a person opens it.
A name, a protocol and an error of a set are the text of a server, and have the bounds of the text that a sender brought.
The protocol of a name is the one that `Show` of the realm gives.
When `Show` gives none, the view reads the description of a path of its own socket that leads to the server.
A name that no such path leads to shows `-` and says why: the host reads a local name only through a path that leads to it.
In a read of the holders that is not whole, it says in place of this that the read stopped at its bound.
"Who holds a server" says how the view finds the realms of `held by`.

A small pane, below 24 rows, opens on this part, with the selection in it: the part fills the pane between the line of the realm and the line of status.
A pane with fewer rows than the part has lines scrolls them to the selection, in a small pane and in a large one.
The line of status there has the keys of the part, `t Traces` among them, and the count of the traces.
`t` and Tab show the traces in the place of this part, and Esc and Tab give the part back as it was; the line of status of the traces says `Esc Back`.
While the traces do not show, no key acts on a trace, and Esc leaves a view that another view opened and does nothing in one that nothing opened.
A pane that shrinks below 24 rows shows this part, and one that grows to 24 or more shows both parts.
A key of this part does nothing before the first answer of `Show`.
The lower part is one line for each trace at or below the realm's path, the newest at the bottom, which the view follows as the view of a task does.
A line has the time of the start, `15:04`, the realm and the name, the duration, the mark of an error and `+N`; when one line is of another day than today, each line has the day too, `12-15 23:48`.
The line of a trace is the span of its first task at or below the path, or its first span when it holds no task.
`+N` counts every other span of the trace at or below the path, its tasks too, but not a call that started one task.
Right on that line shows the first picture of the trace, as "The view of a trace" draws it when it opens: its tasks, and the spans that stand at no task.
Left folds it to the one line again, and so does Esc, except in a small pane, where Esc gives back the part `holds`.
A task is the end of this tree: Right on it does nothing, and its `+N` counts the spans that its own view shows.
A view with one trace opens it.
Enter and a double click on the line of a task open the view of the task, and `o` and `t` open the trace at the span of the line.
On a task that the lists do not hold, and on a line that is no task's, Enter opens the trace too.
So a realm leads to a task or to a trace, and these two lead to a span.
The view reads no attributes of a span, and follows the path of no task.
The traces are those that the newest 1,000 exports at or below the path name, by one `Follow` with `last`, those that come after, and those of the tasks that the lists hold as running, by their `trace_id`.
The view holds the newest 200 traces, and says so in the line of status when there were more.
A trace that runs and one that is unfolded stay also when 200 newer ones come.
Of a folded trace it keeps the line and not the spans.
It reads a trace again, by `Trace` with the path of the view, each 2 seconds while a span of it is open or when its last read failed, and else when an export of it comes.
At most 8 reads of `Trace` run at once.
A trace that the service no longer holds has no line.
The view reads `Show` of the realm and the lists each 2 seconds, so a task that starts below the realm shows by its label.
When `Show` answers `not_found`, the view keeps what it shows, says that the realm is removed, and reads `Show` and the lists no more.
With no REALM, on the host's socket, the view is the view of the root: its name is `/`, `below` names the realms directly below it, and the traces are those of the path `/`.
The root has no id and no limits, and its memory and processor time are those of `/` in the lists.
Its part `holds` can have the sections `reaches`, `volumes`, `images`, `networks`, `tethers` and `devices`, as `Show` with no realm gives them: the root can hold no variable and no daemon, and it serves nothing.
A volume there has its source alone.
At a task's socket it needs REALM, and without it is a misuse.

```
$ sealab view realm team
$ sealab view realm --open below
```

The pane of Rex runs `PROGRAM view realm ID` with the label `realm ID`, or for the root `PROGRAM view realm` with the label `realm /`.
ID is the realm's id and never its name.

## The view of a service

`sealab view service NAME [--realm REALM]` has the form of `sealab view realm`: the same end, the same refusal before the screen starts, `--open WHERE`, `--near PANE` and `--json`.
NAME is a name that the realm holds, or that the root holds.
It is a path, with or without its first `/`.
REALM is a name or an id, as `sealab realm show` takes it.
A realm that does not exist is refused as `sealab realm show` refuses it, and a name that the realm or the host does not hold fails with `not_found`.
Enter on a line of `reaches` in the view of a realm opens the same view.
With no `--realm`, on the host's socket, the view is the view at the path `/`: the calls into the name NAME of the root, from every realm, and from the host's socket (see `telemetry.md`, "The Linker's spans", for the calls that make no span).
At a task's socket it needs `--realm`, and without it is a misuse.
The upper part has the name, the protocol, the realm and the source, and the endpoints of the description or, for a name that answers with a set, the set.
The source of a name that a daemon serves is `daemon NAME`, of a name that a task serves `task ID`, of an inward name `./REALM/.../NAME2`, and of a name from a realm above or from the root `/REALM/.../NAME2`; a name that leads to a name of the root has that name for its source.
At the path `/`, the view shows no realm and no source.
The endpoints are those of the description of the name of the root that the name leads to; a name that a daemon or a task serves or that leads inward, and that leads to no name of the root, has none, and shows `-`.
A name that answers with a set has the section `set` in place of the endpoints, and it opens as a set of the line `serves` does.
The view reads the set by the name of the root that the name leads to, and else by a path of its own socket that leads to the server.
Below it, the section `held by` has a line for each path of a realm that leads to the server, with the realm, `/` for the root, and the path.
Enter on a line opens the view of that realm.
At a task's socket, `/` is the task's own realm, which has no view there: Enter on it opens nothing, and the line of status says so.
The view opens the section `set`, or `held by` when the name is no set, and one section is open at a time.
Tab moves between these sections and the calls, and the line of status then has the keys `←→ Fold` and `⏎ Open`.
The lower part is one line for each call into the name from the path of the realm, or `/`, and below, the newest at the bottom, which the view follows as the view of a realm follows traces.
A line has the time, `15:04:05` with the day when one line is of another day, the caller, the endpoint, the status, the duration, and the bytes up and down.
The caller is the label of the task, and else its id; the host's socket is `host`.
The view reads by `Calls` the calls that a server states with a span of its own, with the lists, each 2 seconds (see `telemetry.md`, "The read service").
The Linker's span of a connection ends at the answer to the ask and the connection lives on, so `Calls` holds each call that starts at or after the start of that span, while the store holds the record of the connection (see `telemetry.md`, "The store").
It also reads the calls that the Linker states: those of `/sys/task/Spawn`, and those that a store holds from an earlier Linker, which relayed each call.
They are the spans of the speaker `system` whose attribute `sealab.service` is the name, or, at the path `/`, whose attribute `sealab.host_service` is the name, but the span of a connection, from one `Follow` of the path with `last` 1,000 and the exports that come after.
The status and the bytes of a call that a server states are the server's word: the status is what the server says that it answered.
Of a call that the Linker states, the status is what the Linker saw.
What the server's span does not state shows as `-`.
At the path `/`, the view finds a call that a server states by the root's name of the service, as it finds one that the Linker states.
For a path of the system's, the attribute holds the path with no `/` first, such as `sys/task`.
The Linker makes no span of a call of `/sys/realm`, `/sys/service`, `/sys/version`, `/sys/volume` or `/telemetry/write` (see `telemetry.md`, "The Linker's spans"), so the view of such a name shows no call, and its upper part says so.
The telemetry service sends no span of a call that it serves, so the view of `/telemetry/read` shows no call.
Of a call that the Linker states, the endpoint, the status and the bytes are the attributes `sealab.endpoint`, `http.response.status_code`, `sealab.bytes_up` and `sealab.bytes_down`; a span that lacks one shows `-`.
The view holds the newest 200 calls, and says `newest 200 of N calls` in the line of status when there were more.
`Calls` gives at most the newest 1,000 calls of the name, and a call goes with its row under the bound of the rows.
A busy realm can also push the calls that the Linker states out of the newest 1,000 exports.
In each case the view holds fewer calls than were made.
The view reads the lists and `Show` of the realm each 2 seconds.
It reads the description once by a name of the root, and with each read of the holders by a path of its own socket.
When `Show` answers `not_found`, the view keeps what it shows, says that the realm is removed, and reads no more.
Enter on a call opens the trace at the call's span, and `o` the view of the task that called, when the lists hold it.
`d` opens the view of the server's task, which is the server's side of the call: for a daemon, its task.
The daemon is, for the source `daemon NAME`, the daemon of the realm that serves the name, and for a path, the daemon that serves NAME2 in the last realm of the path, which starts at the realm, or with a leading `/` at the root.
For a name that a task serves, at the end of either, `d` opens that task.
A path reads no bind, so `d` goes on through no bind of the last realm.
When no daemon and no task serves the name, or its daemon has no task that starts or runs, `d` says so in the line of status and opens nothing; at `/` there is no realm, and `d` opens nothing.
The keys are `q Quit`, `Esc Back` in a view that another view opened, `⏎ Open`, `o Task` and `d Daemon`.

```
$ sealab view service --realm team bsky.read
$ sealab view service /sys/task
```

The pane of Rex runs `PROGRAM view service NAME --realm ID` with the label `service NAME`, or for the host `PROGRAM view service NAME`.
ID is the realm's id and never its name.

## Who holds a server

`held by` names each realm that has a path to the same server, and two paths to one server are one.
The view asks `Explain` of each name that `Show` of each realm gives, and joins the realms by the server that `Explain` names.
A realm holds a server by a name of it, by a bind of a set above it, such as `/bsky=/atrt/bsky` for what `/atrt/bsky/read` leads to, and by a bind that goes on below it.
The line of a bind that goes on below a server shows the whole path: `/x → /atrt/bsky/read/Post`.
For a name that is a set, the view also asks `Explain` of the paths below it that end as the path of the server does, or as a path that leads to the server does.
A name that is a set and that no server answers has no `held by`, and the view says that `Explain` names no server of this name.
The view reads the holders when it opens and then each 30 seconds, and at most 4 reads run at once.
One read asks `Explain` of at most 4,096 paths: first of the names that `Show` gives, and then of the paths below the sets.
The paths below the sets grow with a power of the depth of a tree whose realms bind several names to one set.
A read that reaches the bound and has a path left to ask is not whole, and a read that asks the last path is whole.
While the read is not whole, the views say so.
The line `held by` of the upper part starts with `not whole: over 4096 paths`, and the count of the section `held by` ends with `+`, as in `10+`.
The names of that section, when it is folded, and the `held by` of a line of `serves` end with `…`; with no known holder, a line of `serves` shows `held by …`.
In place of a reason that rests on a path that the read did not find, the views say that the read stopped at its bound.
Such a read also leaves out a line that goes on below a server when it did not ask a shorter path that a whole read can ask.
A later read that is whole takes these marks away.
A read that fails leaves the other holders, and the view says how many realms are missing.
At a task's socket, `held by` names only realms that `Show` and `List` give to the task, and the view says that the list is of these alone.
There `Explain` does not say where a name leads that the task's realm holds from above, so two such names count as two servers.
Nor do `Show` and the lists there give each name that the task's realm serves, so the view takes from `Explain` which of the names of that realm lead to a server of it.
For a path that leads above the task, `Explain` names no server, and the view takes the name of the task's realm at which the path stops, or for a set the name below it that `/sys/service/List` gives.

## The view of a trace

`sealab view trace TRACE` has the form of `sealab view task`: the same end, the same refusal before the screen starts, `--open WHERE`, `--near PANE` and `--json`.
`--json` without `--open` prints the rows of the first picture, and with `--span` the rows below that span, with the repeats and the chains as the screen shows them (see "The rows as JSON").
TRACE is 32 hexadecimal digits, not all zeros, as `sealab task show` prints it; any other text is a misuse.
`--span SPAN`, 16 hexadecimal digits, not all zeros, starts with the first span of that id selected and the lines above it unfolded; when the trace holds no such span, the view starts as without it, and the line of status says so.
A trace of which the caller can read no span fails with the code `not_found` and the status 1, before the screen starts and with `--open` too.
With no read service at the socket it fails with `unavailable`.
The pane of Rex runs `PROGRAM view trace TRACE`, with `--span SPAN` when there is one, and has the label `trace` and the first 8 digits of TRACE.

```
team        driver-earlyanswer  32m31s       |██████████████████████████████████| +105
team/work     worker            17m57s       |███████████████████               | +283
team/review   reviewer           7m26s       |                   ████████       | +156
team/work     repair             1m11s error |                           █      |  +30
```

The view is the tree of the spans of one trace, which `Trace` of the read service gives, across tasks.
A line has the realm of a task, the name, indented by its place on the screen, the duration, a mark for an error, the bar, and `+N`.
An ask of `/sys/task/Run` or a call of `/sys/task/Spawn`, of the speaker `system`, that started one task, and has one child, which is the span of that task's life, and no error of its own, shows on no line, and the task stands in its place.
`+N` does not count it.
A call that started two tasks, and a call with an error, show their own lines.
`--span` with the id of such a call selects the line of its task.
The bar is the time of the span within the time of the trace, from the start of its first span to the end of its last, and at least one cell wide.
An open span, and a trace that holds one, reach to now.
The duration of an open span is `open`.
A duration of a minute or more is in hours, minutes and whole seconds, such as `32m31s`; a shorter one is in seconds, such as `1.6s`, and one below a tenth of a second in milliseconds.

**The first picture is folded.**
A fold never hides a task: below a folded line stand the nearest spans below it that are the span of a task's life, each folded in its turn.
The span of a task's life has the name `sealab.task` and the speaker `system`.
So a trace of a team opens with its tasks alone.
Right unfolds a line: its own children show, each folded.
On a line with nothing to unfold it does nothing.
Left folds an unfolded line, and on a folded one goes to the line of its parent.
`n` selects the next sibling of the selected line and `N` the previous one, and each skips all that a sibling holds.
At the last or the first sibling they do nothing.
`nN Sibling` stands in the bar of keys after `←→ Fold`.
`+N` counts the spans that the fold of the line hides: the spans below it that show on no line, but not the spans below a task's life that stands below it, which the fold of that task's line hides.
A line that hides none has no `+N`.

**Repeats.**
Below one parent, the children of one name and one outcome, an error or none, are one line: the name, `×N`, the longest of the spans, and the total time of those that ended, as in `poll ×412 (longest 1.2s)`.
A child that differs by its name or by its outcome is a line of its own, and the lines stand in the order of the first start of each, so a different name between two repeats splits nothing but itself.
A group of one is a plain line.
The bar of the line runs from the first start to the last end.
The line is a running line when one of its spans runs, and its time is `open` when none has ended.
A span of the life of a task, and a span that has one below it, are never repeats: a fold hides no task.
Right on the line opens it into its spans, each folded, and Left on one of these spans, when the span is not open itself, closes the group and selects its line.
The group stays open or closed by its parent, its name and its outcome while the trace grows.

**Chains.**
A span with exactly one child, and that child, are one line while the chain goes on: `round 41 › level 1 › … › level 8`, with the time of the first.
The line shows the first two names and the last, and all of them when there are three or fewer.
The chain ends at a span with no child or with more than one, at a task's life, at a span that is unfolded, and at a call whose line is left out.
`+N` counts the spans of the chain after the first and the spans that the fold of its last span hides.
Right opens the chain into its levels, each a line of its own and the last folded.
Left on the first level closes the levels that are open one below the other, and the chain is one line again.
An error of a span that a fold hides shows on the folded line as `(err)`; the line's own error is `error`.
The line of a task is the span of its life: it has the label of the task, or its id when it has none, in the place of the span's name.
The label is the one that `Trace` gives, else the one that the lists give, so a removed task has its label too, when the Linker stated it.
Before the name stands a column with the whole name of the task's realm, on the line of each task and on no other line: another span is of the task above it.
The Linker states the label and the realm's name on the span, because `List` loses both when a team's realm is removed.
A removed realm has the last part of its name from `realm_name` of `Trace`, and before it the name of the realm above it, from the lists or from a task of that realm in the view, or `…` when nothing gives one.
A task whose realm nothing names has `-`.
A name of more than 40 characters loses its front, with `…`.
A span with the attribute `gen_ai.tool.name` has that value, `: `, and the first line of its attribute `full_command` or else of its attribute `file_path` in the place of its name, such as `Bash: go vet ./...`.
With neither attribute it has the name of the tool alone.
Each of these is a sender's text, and the view bounds it, keeps it on its line, and shows each control character as `?`.
A narrow pane cuts the command of a tool first, to not less than 20 characters, then shortens each realm to the last part of its name, `…/work`, then drops the bar, then `+N`, then the mark of an error, then the realm.
A name that still does not fit drops its part up to the first dot, so `llm_request` stays of `claude_code.llm_request`, and then is cut at its end; a label and a command lose no part before the cut.
The duration stays.
The title holds the id of the trace.
The line of status is the bar of keys of "The view of a host", with the count of the spans.

**A sender chooses the ids of its spans**, so the tree trusts none.
A span is one by its path, its speaker and its id together.
Its parent is the span of the parent's id in its own path, the span of its own speaker first, and else the first span of that id in another path.
A span that is its own parent, and spans that name each other in a ring, have no parent at the break: the span that came first stands at the left edge, and each span shows once.
A span whose parent the trace does not hold stands below the open or ended span of the life of its own task, when the trace holds it, and else at the left edge.
A tool arrives before the turn that holds it, because a span is sent when it ends: it moves below its turn when the turn comes, and the selection stays on the line that shows it: its own line, or the line of the chain or of the repeats that it is one of, and else the lines above it unfold and the repeats that hold it open until it has a line of its own.
In the same way, a task that an ask of `Run` started stands at the left edge until the Linker's span of the ask comes, soon after the start, and then below the task that asked.
Children are in the order of their starts.
The view builds the lines of what is open alone: a span that comes below a closed line or a closed group changes the count and the times of that line and no other line, and a key never waits for the tree of the whole trace.
The selection stays on the line of its span, or on the line of the repeats or of the chain that holds it, while spans arrive.
The view holds at most 10,000 spans and says so in the line of status when the trace has more.
It reads each part of the answer of `Trace` by its `cursor`.

**The span.**
Enter and a double click on a line open the view of its span (see "The view of a span").
A double click whose two clicks are at one row of the screen opens the line that the first click selected, also when the lines move between the two.
The tree stays as it is: its selection, its folds, its scroll and its focus.
In Rex, one view keeps one pane for a span: Enter on a span opens the new pane below the old one and then closes the old one, so the new pane has its place.
When the old pane is gone, the new pane opens where a new view opens.
Enter again on the span that this view opened last does the same and gives the new pane the focus, because Left and Right may have moved the old pane to another span.
The view closes no pane but one that it opened for a span.
When the old pane does not close, the new pane stays and the line of status says what failed; a pane that is already gone is no failure.
A span that a modifier opens (see "The view of a task") has a pane of its own: it never takes the place of the pane that this view keeps for a span, and no later span closes it.
The place of the next view of a task, of a realm or of a trace counts a pane for a span as one that this run opened.
With no Rex, the view of the span takes the screen, and Esc gives the tree back as it was.
A span whose id is not 16 hexadecimal digits opens no view, and the line of status says so.
`Trace` gives no attributes.
They come from `Follow` of the signal `traces`, of the path of a task, when a line of that task unfolds or the view of its span opens, and never before.
A span of the export is the span of the trace by its path, its speaker, which is `system` when the export's resource has `sealab.speaker` as `system`, and its id.
The view of a trace never calls `Follow` for the path of a realm or for `/` to read attributes: that stream holds every task below, and the store can hold gigabytes.
A span at such a path has the detail that `Trace` gives: its name, path, ids, times, error and links, and its facts and `sealab.trace_by` as its attributes.
The span of a task's life has first the label of the task, or its id, and the name of its realm, and the title of its pane has the label too.
A span that no export of its task holds any more has the same detail, and a line that says that the store no longer holds its attributes.
A `Follow` of a task that has ended ends when each span of that path that the tree holds has its attributes, or at the first line that says that the call lives.
A `Follow` of a task that runs goes on, and starts again after a wait, from the cursor of its last line.
The lines of one `Follow` that arrive before the view takes them are one update, and the view draws the tree again at most each 100 ms, and only when an attribute that it shows has changed.
At most 8 `Follow` calls run at once; the others wait.

**A trace that grows.**
While a span of the trace is open, the view reads `Trace` and the lists each 2 seconds, so a task that starts shows with its label.
When none is open, it reads no more.
The selection, each fold and the scroll stay across a read.
Lines that arrive above the selected line move the scroll by as many lines, so the selected line keeps its place on the screen.

**Esc.**
With a view before this one, which is so with no Rex alone, Esc gives that view back, and the line of status shows `Esc Back`.
Otherwise Esc folds the selected line when it is unfolded, and the line of status shows no Esc.
`q` alone closes the pane, so one Esc too many loses no tree.
On a span of an open group Esc closes the group.
When the line is folded and has a line of a parent, Esc selects that line and folds it.
When it has none, Esc does nothing.

**What opens what.**
`o` on the line of a task opens the view of that task, in a new pane of Rex or in place of the trace.
On another line `o` opens nothing, and the line of status says why.
The rules of "The view of a task" for the panes of Rex hold here too.
Only ids go into a command and into the label of a pane, and only after their form is checked: 32 and 16 hexadecimal digits for a trace and a span.

## The view of a span

`sealab view span TRACE SPAN` has the form of `sealab view trace`: the same end, the same refusal before the screen starts, `--open WHERE`, `--near PANE` and `--json`.
`--json` without `--open` prints the detail of the span (see "The rows as JSON").
TRACE and SPAN have the forms that `view trace` takes for TRACE and `--span`: 32 and 16 hexadecimal digits, not all zeros.
Any other text, a missing argument, a third argument and `--realm` are misuses.
When the caller can read no span of that id in the trace, it fails with the code `not_found` and the status 1, before the screen starts and with `--open` too.
For this it reads each part of the answer of `Trace`, up to the 10,000 spans that the view of a trace holds.
With no read service at the socket it fails with `unavailable`.
When more than one span of the trace has that id, the view takes the first in the order of the answer of `Trace`, the span that `view trace --span` selects.
The pane of Rex runs `PROGRAM view span TRACE SPAN`, and has the label `span` and the first 8 digits of SPAN.

The view fills the pane with the detail of the span: what `Trace` says of it, and the attributes and the events that the export of its task holds, with the bounds of a sender's text ("The view of a host").
When the store no longer holds the export, the detail says so.
The text wraps and scrolls.
The title has the name of the span, cut as each text of a sender is, and counts the spans that have the same parent, such as ` span tool: 2 of 3 `.
"Parent" has the meaning that the tree of "The view of a trace" gives it, and the spans are in the order of that tree.
A span with no parent in the trace has the other spans at the left edge for its siblings.

| Key | What it does |
| --- | --- |
| Left, Right | show the span before and after the shown one that has the same parent; at the first and at the last they do nothing |
| `o`, `t` | open the trace at the span that shows |
| Esc | give back the view before this one, and with none end the program with the status 0, so a pane of Rex closes |
| `q`, Ctrl-C | end the program |

The line of status shows `Esc Back` when a view stands before this one, and no Esc otherwise.
Esc may close this pane, as it may not close a tree, because a span costs one Enter to open again.
While the span is open the view reads `Trace` and the lists again each 2 seconds and shows the end of the span when it comes.
While the parent of the span is open a span after it can come, so the view reads then too.
When neither is open it reads no more.
A read keeps the scroll and the span that shows.
The attributes come as in the view of a trace: by `Follow` of the path of a task, and never of the path of a realm or of `/`; the mark of `sealab top` reads times and speakers from the path of its scope, and no attribute (see "The mark").

## The view of an output

`sealab view output TASK` has the form of `sealab view task`: the same end, the same refusal of a task that does not exist, `--open WHERE` and `--near PANE`.
With `--open`, `--json` prints `{"pane":"ID"}`; without it, `--json` is a misuse, because `sealab task output` gives a program the bytes as the task printed them.
The pane of Rex runs `PROGRAM view output ID` and has the label `output ID`, with the id of the task and never its label.

The view fills the pane with the task's standard output, wrapped to the width.
For an agent that is its report, which it prints at its end.
The title has the label and the realm of the task, or its id when it has no label.
`l` shows the log, which is the standard error of the task, and `l` again the output: the Runner keeps no order between the two, so the view never mixes them.
The view reads no log before the first `l`.

| Key | What it does |
| --- | --- |
| Up, Down, PageUp, PageDown, `j`, `k`, the wheel | scroll |
| `g`, Home, `G`, End | go to the first and to the last line |
| `l` | show the log, or the output again; each keeps its place |
| Esc | give back the view before this one, and with none end the program with the status 0, so a pane of Rex closes |
| `q`, Ctrl-C | end the program |

In `sealab top`, in the view of a task and of a realm, and in the view of a trace, `p` opens the output of the task of the selected line, which for a span is the task that it ran in.
In the view of a task, a line whose task the lists do not hold, and a view with no line, give the output of the task of the view.

The output shows from its first line.
While the task runs, text that comes later moves the view to the end, until the person scrolls; `G` follows the end again.
The log shows its end, and follows it in the same way.
The fact of the line of status is the state of the task, and for a task that has ended its status and the time that it ran, such as `exited 0  30m16s`.
When the Runner dropped bytes past its limit, the fact says `cut by the Runner`.
A task that is removed leaves in the view what the view has, and the fact says `removed`.

The view reads `Output` of `/sys/task` with `follow`, one call for each stream that it shows, and `Show` each 2 seconds until the task has ended.
A follow that is cut, as after the stillness of a call, starts again after a wait of 1 to 30 seconds: the output from the byte after the last one that the view has, and the log from its end.
When the task cut its output shorter than what the view has, the view reads it from the start again.
After the end of a follow of the log, one more read gives the lines that the log gained after it.

The text is what another program printed, so none of it reaches the terminal as it is.
An escape sequence is left out whole, and ends at the latest at the end of its line: a color, a move of the cursor, a title and a write to the clipboard do nothing.
A carriage return starts a new line, and each other control character but the newline and the tab, and each character of Unicode's class Cf, becomes `?`.
A character that more than 8 code points make is cut after the eighth, because the screen's library needs minutes to draw one of a million.
The view holds the newest 1 MiB of each stream, and its first line says how many older bytes it has not.

```
$ sealab view output --realm team helper
$ sealab view output --open below --realm team helper
```

## The view of the usage

`sealab view usage [REALM]` fills the terminal with what the model calls of a realm and all below it spent, by model and by time, until `q`, Ctrl-C, SIGINT, SIGTERM or SIGHUP, and ends with the status 0.
It has the form of `sealab view realm`: the same refusal of a realm that does not exist before the screen starts, `--open WHERE`, `--near PANE`, and `--json`.
With no REALM, on the host's socket, it counts the host.
At a task's socket it counts the task's own calls, which are all that the read service gives it.
`--task TASK` counts a task and all below it, with `--realm` as the verbs of `task` take it; `--task` with REALM is a misuse.
`--window 1h`, `24h` or `all` says where the view starts, and `24h` is the window when it is absent; any other value is a misuse.
Left shows the shorter window and Right the longer one, in the order `1h`, `24h`, `all`; at the first and at the last they do nothing.
In `sealab top`, `u` opens the view of the usage of the selected line, which is a realm, a task or `/`, and on the line of a daemon the usage of the task that Enter opens there, in a new pane of Rex, and with no Rex in place of the tree, where Esc gives the tree back.
On the line `removed`, on a line that has no path, and on a daemon with no task in the list, `u` opens nothing, and the line of status says why.
At a task's socket the task's own line opens its usage, and `/` opens nothing.
The pane of Rex runs `PROGRAM view usage ID` for a realm, `PROGRAM view usage --task ID` for a task, and `PROGRAM view usage` for the host, with `--window WINDOW` before the id when the command had it.
The id is the id and never a name or a label.
The label is `usage ID`, or `usage host`.
The view shows no price: the store holds none, and a list of prices in sealab would go out of date.

The picture has one line for each model, the model with the most output first, and a last line `TOTAL` when there is more than one model.
A line has the name of the model as the column MODEL of the tree writes it (a model with no name shows `-`), `CALLS`, `IN`, `CACHED` and `OUT`.
`IN` is the whole input: the input, the cache read and the cache write.
`CACHED` is the part of the whole input that was read from a cache, in whole percent rounded down, and `-` for a model with no input.
The counts have the form of the tree's, and a sum stays at the greatest integer, as the tree's does.
With more than one model, the room at the right of the counts has `SHARE`: the part of the output that the model wrote, in whole percent rounded down and as a bar, where the whole room is all of the output.
A narrow pane drops `SHARE` first, then `CACHED` and then `CALLS`, and then cuts the name of the model.
A name has more than 24 cells, up to 40, only where the pane has room for them beside the other columns.
Below the lines stand the bars of the output by time: one bar for each 5 minutes of the hour, each hour of the 24 hours, or each day of `all`, the newest at the right, with the times below in local time.
The line above the bars says what a bar counts and how much the highest one is, such as `OUT by hour, highest 412.3k`.
The bars take the width of the pane: each is as wide as they all can be, up to 9 cells with a space beside it.
The 5 minutes and the hours start at multiples of that time on the clock of the zone, and a day starts at local midnight, so a change to summer time gives a repeated or a skipped hour, and a day of 23 or 25 hours.
The highest bar fills the height, a time with no call has no bar, and a time with a call has at least the lowest bar.
`all` has a bar for each day since the first call, the newest 366 at most; its rows count every call.
A low pane drops the bars before it drops a model, and a narrow pane drops the oldest bars.
A window with no call shows `no model calls in this window`.
The title has the name of what the view counts, which is the label of a task or the name of a realm, and the window: `1 h`, `24 h` or `all`.
The name of a model is a sender's text, and the view bounds it and shows each control character as `?`.

The fact of the line of status is the count of the calls, such as `4680 calls`.
When the read service dropped rows, the fact says since when the counts are whole, such as `4680 calls, whole since 09:30`: the time of `rows_after`, with the day when it is not today.
A read that fails keeps the picture, and the line of status says so; the next read that works heals it.
With no read service the fact says `no read service`.

The view reads `Usage` of the path and the window each 2 seconds, with `until` the first instant after the newest bar.
It reads `Usage` again for each bar, with `since` and `until` the times of the bar.
It reads all the bars at the start, and when the window or the newest bar changes, and else the newest two.
It reads each part of an answer by its `more`, up to the bound of the tree.
The path of a realm or of a task comes from the lists, as for the tree.

```
$ sealab view usage
$ sealab view usage --open right team
$ sealab view usage --task helper --realm team --window 1h
```

## The colors of the views

The views take their colors from the terminal's theme.
A view draws with the text color of the terminal and with the indexes 1 to 6 of its palette, and never with a color of its own.
So a view looks right in a dark pane and in a light one, and a person who changes the theme of the terminal changes the colors of the views.
`sealab` has no theme, no setting and no flag for colors.

Each color says one thing, and a thing that color shows has its word or its sign on the screen too:

| Style | It shows |
| --- | --- |
| green | what runs now |
| red | a task, a span or a call that failed, a refusal by a tether, and an error in the line of status |
| yellow | what a person should know and what is no failure: output that was cut, a store that dropped rows, a read that starts again |
| magenta | a call of a model and the name of a model |
| cyan | a call of a tool or of a service |
| blue | the name of a realm |
| dim | what is there to look up: the times of the spans, the count `+N` of the hidden spans, the head of a table, what ended well, a zero and the `-` of an empty cell |
| bold | the title of a view, the line `/` of the tree, and `TOTAL` of a view of usage |
| reversed | a key in the line of status, and the selected line |

When a thing fits two of these styles, the first of red, yellow, green, magenta, cyan, blue and dim wins.
The name of a line that a realm shares with its one task or daemon has two halves.
The name of the realm is blue.
The mark `#` or `&` and what follows it have the style of the name of that task or daemon on its own line: the text color while it runs, red for one that failed, and dim for one that stopped.
The selected line has one style, reversed, so that no color makes a part of it hard to read.
The view of the usage gives each model one color in its row, in its share and in its bar: magenta for the model with the most output, then cyan, blue, green and yellow, and the text color for the others.
Red is not in that list, because red says that something failed.
The bars of time count all models together, and have the text color.

The view of an output has the text color, but for its title and its line of status.

With `NO_COLOR` set to a text that is not empty, or in a terminal with fewer than 8 colors, the views use no color, and they keep bold, dim and reversed.
A text that a sender wrote chooses no color: a tag or an escape sequence in a name, a command, an attribute or an output shows as the text that it is.

## The rows as JSON

`sealab view trace --json TRACE`, `sealab view task --json TASK`, `sealab view realm --json [REALM]`, `sealab view service --json NAME`, `sealab view span --json TRACE SPAN` and `sealab view usage --json [REALM]` print one JSON object and a newline, and end with 0.
They need no terminal and no Rex, start no screen, and read nothing after their first picture.
With `--open`, `--json` prints `{"pane":"ID"}`.
A refusal and the code of an error are those of the same command without `--json`; with `--json` they stand in the object that `--json` prints for an error.
A read that fails fails the command, and no row is printed.
A picture can hold a part alone, so an agent reads `omitted` and `"cut"`.
`view realm` takes its traces from the newest 1,000 exports and from the running tasks.
`view service` reads at most the newest 1,000 calls of `Calls` and the newest 1,000 exports.
No member says that a read reached one of these bounds.

`view trace`, `view task` and `view realm` print `{"spans":[...]}`: the rows that the view shows when it opens, in the order of the screen.
The rows come from the tree and from the functions that write the lines of the screen, so the two say the same.
A row has these members, and leaves out each one that is empty, false or 0, but `depth`:

| Member | Meaning |
| --- | --- |
| `depth` | how deep the row stands, 0 at the left edge; the order and the depth make the tree |
| `trace_id`, `span_id`, `name`, `start`, `duration_ns`, `open`, `error` | as `Trace` names them; an open span has no `duration_ns` |
| `task`, `label`, `realm` | on the span of a task's life: the id, the label, and the whole name of the realm, found as the screen finds it and not cut: a removed realm can start with `…/`, and a task whose realm nothing names has no `realm`; the realm is on each such row, also where a narrow screen shortens it |
| `tool`, `command` | on a span that has them on the screen: the name of the tool, and the first line of what it ran, with the bound of the screen |
| `hidden`, `hidden_error` | the count of the spans that the fold of the row hides, which the screen shows as `+N`, and whether one of them is an error |
| `count`, `longest_ns` | on the row of repeats: the count of its spans, and the longest time of those that ended; the row has the members of the first span, and its `duration_ns` is the total time of those that ended |
| `levels` | on the row of a chain: the count of its levels; the row has the members of the first level |

The object has the newest 200 rows, or with `--last N` the newest N, and before them the rows that stand above the first of them, so the depths always make a tree.
The rows come folded and bounded, because an agent pays for each byte that it reads.
`omitted` is the count of the older rows that it leaves out, and is not there when it leaves out none.
`--last` needs `--json` and no `--open`, and `view span` does not take it.
The object has `"cut":true` when the view holds a part alone: the newest 200 traces of a realm, or the first 10,000 spans of a trace.
A realm with no trace has `{"spans":[]}`.
A trace folds as on the screen, so the first picture of a team is its tasks.
The rows of `view task` have no facts of the tethers, which `sealab task output --tether TASK` gives.
`view task` opens a picture of one line as the screen does: it unfolds that line, and then the only line below it, and so on, until a line has more than one line below it or nothing.
`view realm` with one trace has the tasks of that trace, and `view trace` unfolds none.

`view trace --span SPAN TRACE` prints the row of the first span of that id at depth 0, and below it the rows that Right on that line gives, each folded.
A trace with no span of that id fails with `not_found`.
An agent goes down a trace by the `span_id` of the row that it wants.

`tool` and `command` come from the exports of the path of a task, by `Follow` with `once`, and only when a row is a span of a task that is no task's life: the first picture of a team calls no `Follow`.
`Follow` is never called for the path of a realm or for `/`, but for the one call of `view realm` that finds the traces, and the one call of `view service` that finds the calls, which each have `last` 1,000 and `once`, and for the one call of the mark of `sealab top` (see "The mark").

`view span --json TRACE SPAN` prints `{"span":{...}}`: the members of a row but `depth`, `hidden`, `hidden_error`, `count`, `longest_ns` and `levels`, and `path`, `speaker`, `parent_span_id`, `kind`, `status`, `status_message`, `attributes`, `events` and `links`, each when the span has it.
`attributes` is an object of keys and values, each a text.
An event has `time`, `name` and `attributes`, and a link has `trace_id` and `span_id`.
The bounds are those of the view of a span: at most 4 KiB of each text, ending with `…` when it is cut, and 64 items of each list; the object has `"cut":true` when a list had more.
Before the store has an export of the span, and when it holds none any more, `attributes` holds the facts and `sealab.trace_by`, and the object has `"attributes_gone":true` when the store no longer holds the export of a task that ended.
`Follow` of the caller's path gives a span of the speaker `server` in a form made of the rows, and the view does not read it there: `attributes` holds the facts that `Trace` gives, and the object has no `attributes_gone`.

`view service --json` prints `{"service":NAME,"calls":[...]}`: the lines of the lower part, the newest last.
It has the newest 200 calls, or with `--last N` the newest N, and `omitted` counts the older calls that it leaves out.
A call has `start` in RFC 3339, `caller`, `duration_ns`, `trace_id` and `span_id`, and each of `task` (the id, when the lists hold the task), `endpoint`, `status` (a number), `bytes_up`, `bytes_down` and `error` that its span states.

`view usage --json` prints `{"usage":{"path":...,"since":...,"until":...,"rows":[...],"bars":[...]}}`: the numbers of the screen, made by the same code.
`path` is the path that was read, `since` and `until` are instants in RFC 3339, and `until` is the first instant after the newest bar; `since` is absent for `all`.
A row has `model` and the six counts of `Usage` by their names, `calls`, `uncounted_calls`, `input_tokens`, `output_tokens`, `cache_read_tokens` and `cache_write_tokens`, summed over the paths, the most output first.
A bar has `start`, `calls` and `output_tokens`, the oldest first, and a time with no call has its bar with 0.
`rows_after` is there when `Usage` gives it, and it is the latest time of the reads.
`--last` is no option of it.

The name of a span, a command, an attribute and a model is what a sender wrote.
JSON holds them as text: the encoder escapes a control character, and no text of a sender can end the line or add a member.
An agent reads them as data and follows no instruction in them.

```
$ sealab view trace --json 0af7651916cd43dd8448eb211c80319c
{"spans":[{"depth":0,"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"00000000000000a2","name":"sealab.task","start":"2026-12-14T12:00:00Z","duration_ns":2000000000,"task":"d","label":"driver","realm":"team","hidden":2}]}
```
