# The command line

The help has three levels.
`sealab --help` lists the verbs by noun, the three skill commands, `sealab top`, the common options and where they apply, and the name of the guide; `sealab` alone and `sealab help` print the same.
`sealab NOUN --help` gives one line for each verb of the noun, the common options that at least one of its verbs takes, and a line that points to the help of a verb for the rest.
`sealab NOUN VERB --help` gives one line, a description, examples, a usage, and one row for each option of that command.
The top help, the help of each noun and its verbs, and the help of `sealab skill` all fit in 80 columns.
A noun alone prints the help of the noun, and `sealab help NOUN [VERB]` prints what `--help` prints at that level.
`sealab help` takes no `skill`: `sealab skill --help` prints its help.
A flag stands after the noun and the verb, before or after the arguments of the verb, and `-NAME` is `--NAME`.
`-r`, `-f`, `-d` and `-l` are short for `--realm`, `--follow`, `--detach` and `--label`, and letters do not combine.
Verb help describes the command and its output.
`sealab skill` gives agents the rules for working in a realm.
`sealab top [REALM]` fills a terminal with the tree of the host's realms and tasks, or of one realm and what is below it, and `sealab view task`, `sealab view realm`, `sealab view service`, `sealab view trace`, `sealab view span`, `sealab view output` and `sealab view usage` fill it with a view of one task, of one realm or of the root, of the calls into one service, of one trace, of one span, of what one task prints, or of what the model calls of a realm spent; `--open` opens the view in a pane of Rex (see `docs/reference/views.md`, "The view of a host", "The view of a task", "The view of a realm and of the root", "The view of a service", "The view of a trace", "The view of a span", "The view of an output" and "The view of the usage").
`sealab top` and each verb of `view` take `--open WHERE`, `--near PANE` and `--json` alike.
With `--open`, `--json` prints `{"pane":"ID"}`; `sealab top --json` and `sealab view output --json` without `--open` are misuses, and `sealab view trace`, `view task`, `view realm`, `view service`, `view span` and `view usage` with `--json` and no `--open` print the rows of the view as one JSON object and need no terminal (see `docs/reference/views.md`, "The rows as JSON").
`--near PANE` splits the pane PANE, an id as `--open` prints it, in place of the pane of the caller, with `--open right` or `--open below`.
`sealab top`, `sealab view task`, `sealab view realm`, `sealab view service`, `sealab view trace`, `sealab view span`, `sealab view output` and `sealab view usage` fail without `--open` and without `--json` with the code `unavailable` and the status 1 when they have no terminal.

## From an empty host to a removed realm

The host runs the Runner and the Linker, and serves one service of the host, `main.anthropic` (see `docs/reference/install.md`, "Install" and `docs/reference/services.md`, "A service of the host, from start to end").
The ids differ each time.
The images are those that `install.md` builds, and the root holds their words (see `install.md`, "The words of the images").
The lists are whole, as a pipe gets them; a narrower terminal cuts them (see "What a command prints").

```
$ sealab service list
SERVICE          PROTOCOL                     ENDPOINTS
/main.anthropic  anthropic.com/messages/v1    Messages
/sealab.realm    sealab.olix0r.net/realm/v1   New, List, Show, Explain, Bind, Remove
/sealab.task     sealab.olix0r.net/task/v1    Run, Spawn, List, Show, Wait, Output, Stop, Remove, NewDaemon, ListDaemons, ShowDaemon, StopDaemon, StartDaemon, RemoveDaemon
/sealab.volume   sealab.olix0r.net/volume/v1  New, List, Show, Remove

$ sealab realm new daftpunk --bind /anthropic=/main.anthropic --bind /sealab.task \
    --image base --image agent
realm   daftpunk
id      8azi3trx
limits  memory 2G, processes 512, cpus -

SERVICE       PROTOCOL                   SOURCE
/anthropic    anthropic.com/messages/v1  /main.anthropic
/sealab.task  sealab.olix0r.net/task/v1  /sealab.task

IMAGE   SOURCE
agent  localhost/sealab-agent:dev
base   localhost/sealab-base:dev

$ sealab task run --realm daftpunk base -- sh -c 'echo hello'
hello

$ sealab task run --detach --realm daftpunk --label agent agent -- claude 'List what this realm holds.'
6f9yphxl

$ sealab task list
TASK        LABEL  REALM     IMAGE   STATE    STATUS  TIME  LOG
6f9yphxl    agent  daftpunk  agent   running  -       12s   Bash: sealab realm show
  yvqc8zyk  -      daftpunk  base    exited   0       2s    -
zpy8zeqn    -      daftpunk  base    exited   0       0s    -

$ sealab task wait --realm daftpunk agent
task 6f9yphxl exited, exit 0

$ sealab task output --realm daftpunk agent
This realm holds anthropic and sealab.task.

$ sealab realm remove daftpunk
realm daftpunk removed
```

Here the agent ran a task of its own, `yvqc8zyk`, which the list shows below it; what an agent does, and what it prints, depends on its model.
Inside a realm, the same commands act in the realm that the caller is in, with no `--realm`.
There, `sealab realm show` gives the realm's name, the task's own id, the limits that bind it, its images, its networks, its devices, its volumes, the volumes that it owns, its attributes, and each name that the realm holds, with its protocol, or `-` when it states none, or `does not answer` when its service does not.
On the host, `sealab realm show` with no NAME prints the root: its words of images, networks and devices with their sources, its names, its attributes, and the volumes that the host offers.
A task starts in its own `--workdir`, when it has one.
Without one, a task starts in its realm's working directory, when the realm's maker gave it one with `sealab realm new NAME --workdir PATH` (see `docs/reference/realms.md`, "A realm's working directory"), and otherwise in the image's own.
`sealab skill` prints the core of the guide to work in a realm, for an agent, `sealab skill task`, `sealab skill realm`, `sealab skill agent`, `sealab skill team` and `sealab skill view` print its topics, and `sealab skill setup` writes the skill that points to it (see `docs/reference/agents.md`, "The guide and the skill").
`sealab skill setup` writes `skills/sealab/SKILL.md` below `$CLAUDE_CONFIG_DIR` and below `$CODEX_HOME`, for each one that is set, and below `~/.claude` alone when neither is set.
The core, which `sealab skill` alone prints, has at most 420 words, 40 lines and 2,400 bytes.
The topic `task` has at most 500 words, `realm` at most 530, `agent` at most 462, `team` at most 540, and `view` at most 320.
With Rex here, the core names the topic `view` and keeps the same bounds.
No guide text repeats ten words of a help.
`skill` is no noun, and takes no `--json` and no `--realm`.

## A call of an endpoint

In these examples, `daftpunk` stands for a realm that you made, and `example.Service` below for a service with an endpoint that has no schemas.
`service call` takes its input as `KEY=VALUE` pairs or as a whole JSON body:

```
bin/sealab service call sealab.realm/Show realm=daftpunk
bin/sealab service call sealab.realm/Show '{"realm":"daftpunk"}'
bin/sealab service call sealab.realm/Show @body.json
echo '{"realm":"daftpunk"}' | bin/sealab service call sealab.realm/Show -
```

`KEY=VALUE` pairs are typed by the endpoint's input schema: `KEY=a KEY=b` for a list, and `KEY.NAME=VALUE` for an object of strings, such as `bind./anthropic=/main.anthropic`.
An argument that starts with `{` or `@`, or is a lone `-`, is a whole JSON body, and a body cannot be mixed with pairs.
`SERVICE` is a path with `/` between its parts, which starts with `/`, such as `/sys/task` or `/anthropic`, or a name, which is the path of that one part.
The last part of `/sys/task/List` is the endpoint.
`describe` takes a path for the service whole when its parent is no service.
`call` reads the service's description first, to learn the endpoint's input.
When `sealab service call` checks `KEY=VALUE` pairs, it names an unknown member, a missing required member, or a member whose value has the wrong type, and prints the command's usage in text mode.
`sealab service describe SERVICE/ENDPOINT` gives the endpoint's input.
`call` indents its answer with two spaces on a terminal and prints one line otherwise, and an answer ends with a newline.
It refuses a body or an answer above 16 MiB.
With `--json`, `list`, `describe` and `call` print the socket's answer as it came, for `jq`.
On the host, `--realm NAME` answers for a realm that the caller made: `service list --realm` lists the realm's names, `describe --realm` shows what a name leads to, and `call --realm` finds what the name leads to in that realm at the moment of the call, and calls that as the caller.
A path that leads to a name that a daemon or a task serves, or that is bound inward, leads to no service of the host: `list --realm` and `describe --realm` read its description from the server, and `call --realm` refuses it, and says to run the command in a task of the realm.
A name that leads to a name that the root binds is called as one that leads to a service of the host.
A call with `--realm` of `sealab.realm`, `sealab.task` or `sealab.volume` is refused: each answers about its caller.
Call `sealab.realm`, `sealab.task` and `sealab.volume` without `--realm` and give the input that the endpoint describes, with the member `realm` where it has one.

The command line, `sealab top`, `sealab-proxy` and the module `sealab.py` find a service of the system by its path first: `/sys/realm`, `/sys/task`, `/sys/volume`, `/telemetry/write` and `/telemetry/read`.
A `GET` of the path that gives a description with the protocol that the client speaks makes the client use the path.
A `GET` that gives another protocol, or `not_found`, makes it use the name: `sealab.realm`, `sealab.task`, `sealab.volume`, `sealab.telemetry.write` or `sealab.telemetry.read`.
Any other answer is an error.
A client asks once for each service in a run, and names in its messages the form that it found.
`service describe` and `service call` call the name or the path that the command line gives.
`service describe` of a path that is a set prints each entry directly below it, with its protocol, or `a set`.

An endpoint without schemas carries another format, which its description names.
`service describe SERVICE/ENDPOINT` shows it with its description.
`service call` sends its body as it is, whole as an argument, from a file or from standard input, or sends no body, and copies the answer to standard output as it arrives:

```
bin/sealab service call example.Service/Raw '{"text":"hi"}'
bin/sealab service call example.Service/Raw @request.json > answer
bin/sealab service call example.Service/Raw - < request.json
bin/sealab service call example.Service/Raw
```

It sends `Content-Type: application/json` with an argument or a file that is one JSON value, as with `@FILE` or `- < FILE`.
It sends no `Content-Type` with any other body, or with a stream, such as a pipe.
It does not look at a stream before it sends it.
Neither the body nor the answer has a limit, and the command holds neither, except that its look at a file holds one string, one number or one run of white space of the file at a time.
An answer other than 200 is copied too, and the command exits with status 1.
An answer other than 200 in the shape of an error (`docs/realm-contract.md`, "Errors") is not copied: the command prints it on standard error, whether the Linker or the service wrote it.

## What a command prints

- In text mode, the list commands print tables with header rows, and `realm show`, `task show`, `daemon show` and `daemon new` print keys and values.
  `volume show` and `volume new` print the line `volume NAME`, the line `owner NAME` when the volume has an owner other than the caller's realm, the line `directory DIR` when the volume is made of a directory of the host, an empty line, and a table with the header `REALM NAME MODE PART`.
  `volume list` prints a table with the header `VOLUME OWNER REALMS`, and `-` under `OWNER` for a volume that the caller's own realm owns and for a volume that the host offers.
  The table has the column `DIRECTORY` too when a volume of the list is made of a directory of the host, with `-` for each other volume. Only the host reads a directory.
  `realm show NAME`, and `realm show` in a task, print the line `owns A, B` among their first lines when the realm owns volumes.
  `task stop`, `task remove`, `daemon stop`, `daemon start`, `daemon remove`, `realm remove` and `volume remove` each print one short status line.
  `realm remove NAME...` prints one such line for each NAME.
  `skill remove` prints one status message for each path it handles successfully, with the path printed verbatim.
  `task run --detach` prints the new id alone.
  `task run` prints the task's output and log, and the end line of a task that did not exit 0, and no id otherwise.
  The realm, task and volume commands and `service list` add no prose heading or next-command hint to a successful result.
  A list with no row prints its header row alone.
  `task list` reads the last line of the log of each row, for at most 64 rows, the rows that run first, and writes on standard error how many rows it left without a line and how many reads failed.
  `task list --follow` with `--json` is a misuse.
  `task list` and `realm show` draw each daemon as a row before its tasks, and `daemon list` gives the daemons alone, with the names that each serves in the column `SERVE`.
  On the host, `realm show NAME` gives a name that leads to no service of the host a `SOURCE` of `daemon NAME`, `task ID`, `./REALM/.../NAME` from that realm, `/REALM/.../NAME` from the root, or `nothing serves it now`, and the protocol that its server states, as for any name.
  `PROTOCOL` of `realm show` and `service list`, and the line `protocol PROTOCOL` of `service describe`, give the protocol that a description states for a name that a server serves, as for any other name.
  On the host, `service list --realm` and `service describe --realm` read the description of such a name.
  On the host, `service list --realm` shows a name that is a set as `a set`, and `service describe --realm` lists a set and reads a server below it, but `describe` and `call` refuse a service of the host below a set that the realm holds from the realm above, and say to run the command in a task of the realm.
  `service call --realm` refuses it, and says to run the command in a task of the realm.
  In a task, `service list --realm` shows such a name of a realm below as `not read` with its source, and `service describe --realm` refuses it.
- On a terminal, `service list`, `realm list`, `daemon list`, `volume list` and the tables of `realm show` cut cells so that a line fits the width, which is `COLUMNS` or else what the terminal reports.
  A list of names (`ENDPOINTS`, `HOLDS`, `SERVE`, `DEVICES`, `REALMS`) is cut first, at a name, and says how many names it leaves out: `New, List, +3`, or `+5` alone.
  Then a single value (`PROTOCOL`, `SOURCE`, `PATH`, `VALUE`, `DIRECTORY`, and `IMAGE` after the first column) is cut at its end with `…`.
  No column is narrower than its header, the first column stays whole, and so does each other column, so a narrow terminal can still get a wider line.
  Off a terminal, with a width that is not known, and with `--json`, these cells are whole.
  `task list` cuts `LOG` alone, as [tasks.md](tasks.md) says.
- `realm show`, `realm bind` and `realm remove` take several NAMEs, and each realm is a call of its own.
  A NAME given twice counts once, and `--realm` beside more than one NAME is a misuse.
  A failure of one realm does not stop the others: in text mode, standard error names the realm, and the status is 1 at the end.
  `realm remove` with several NAMEs first checks each with `Show`, and removes nothing when a check fails.
  One removal takes a realm and each realm below it that the command names.
- In text mode, the CLI writes `sealab: CODE: MESSAGE` to standard error.
  In text mode, a misuse (status 2) prints the error line, an empty line, `Usage:`, and the usage from the command's help.
  A misuse of `sealab skill` prints only the error line.
  The CLI names the fault and the thing, and can add a clause that gives the correction.
  The CLI can print the message from the Linker, the Runner or a service, or supply its own diagnosis.
  The codes are those of `docs/realm-contract.md`, "Errors", and two of the command line's own: `deadline_exceeded` when `task wait --for` passes, and `canceled` when an interrupt ends `task run`, `task wait`, `task list` or `task output`.
  A misuse has the code `invalid_argument`.
- The exit status is 0 when the command is done, 1 when a call failed, 2 for a misuse of the command line, and 141 when standard output closed early.
  `realm apply FILE` and `realm apply --check` exit 3 when the text and the realm differ.
  An interrupt ends `task run`, `task wait`, `task list` and `task output` with 130, `sealab top`, `sealab view task`, `sealab view realm`, `sealab view service`, `sealab view trace`, `sealab view span`, `sealab view output` and `sealab view usage` with 0, and another command of a noun with 1.
  `task wait` and `task run` exit with the task's own exit status when it ended (see `docs/reference/tasks.md`, "A task's end").
  `task wait --output` exits as `task wait` does, except that a cut result turns the status 0 into 1.
  When the Runner cuts standard output, `task output` reports the cut on standard error and exits 1, with or without `--follow` or `--json`.
- With `--json`, standard output holds what the service answered, unchanged, where one call answers, and standard error stays empty; `task output` is the exception, below.
  An error is one JSON object on standard output: `{"code":...,"message":...}`.
  The object has these two members alone.
  In JSON mode, a misuse prints only the object with the two members `code` and `message`, except a misuse of `sealab skill` and a flag before the noun, which print the text line.
- With or without `--follow`, `task output --json` copies each task stream to its own destination, and prints no object.
  If the final Show fails, the command writes the JSON error on standard output after any bytes already copied.
  If a destination pipe closes during the copy, the command exits 141 without an error object.
  For other copy errors, the command writes a JSON error after the task bytes on standard output when it can still write there.
- Where a command makes several calls, `--json` prints one object of its own:
  - In a task, `realm show` with neither `NAME` nor `--realm` prints an object in the form of the answer of `sealab.realm/Show`, built from `GET /` of the task's socket, which needs none of the system's services.
    It has no `source` of an inward bind, which `sealab service call sealab.realm/Show` gives, and it adds `server` to a name that a task serves.
    On the host, it prints the answer of `sealab.realm/Show` about the root.
  - `realm apply FILE --json` prints `{"changes":[...],"differences":[...]}`, `realm apply --check --json` prints `{"differences":[...]}`, and `realm apply --print` prints its text with or without `--json`.
  - `realm list --realm NAME` keeps the realm of that name and the realms below it, and `realm list --realm ID` keeps the realm of that id alone.
  - `realm show`, `realm bind` and `realm remove` with several NAMEs print `{"realms":[...]}`, with one element for each NAME in order.
    An element is the answer of the endpoint for that realm, or `{"name":NAME,"error":{"code":...,"message":...}}`.
    An element of `remove` has the member `name` too.
    For a realm that goes with the removal of one above it, the counts of the element are 0.
  - `service list --realm NAME` prints `{"services":[...]}`, each entry as `GET /` of that realm would give it, under the realm's own path.
  - `task run --detach --json` prints the answer of `Spawn` as it came, byte for byte.
  - `host unit --json` prints `{"name":...,"file":...,"unit":...}`, where `file` is the name of the unit's file.
  - `view trace`, `view task` and `view realm` without `--open` print `{"spans":[...]}`, `view service` prints `{"service":NAME,"calls":[...]}`, `view span` prints `{"span":{...}}`, and `view usage` prints `{"usage":{...}}` (see `docs/reference/views.md`, "The rows as JSON").

The command line finds its socket in `$SEALAB_SOCKET`, then at `/run/sealab/sealab.sock` when that exists, which is a task's own, and then at `$XDG_RUNTIME_DIR/sealab/linker/linker.sock`, which is the host's.
The verbs of `realm` but `apply`, and of `task`, `daemon` and `volume`, are a plain mapping of the system's services: `sealab realm new` calls `sealab.realm/New`, `sealab task run` calls `sealab.task/Run`, `sealab task run --detach` calls `sealab.task/Spawn`, `sealab daemon new` calls `sealab.task/NewDaemon`, and `sealab volume new` calls `sealab.volume/New` (see `docs/realm-contract.md`, "The system's services").
`sealab realm apply` makes several calls: it brings a realm's inside to a text, writes that inside as a text, or compares one with it (see `docs/reference/realms.md`, "A realm's inside as a text").
It takes no `--realm`.
`realm apply --replace FILE` also removes and makes again each stated daemon that is not stopped and that differs from the text or blocks a change; `--print` and `--check` take no `--replace`.
`service` is the generic layer: it knows no service, and renders what a socket describes.

The commands `sealab runner` and `sealab linker` run the system's own parts in their units (see `docs/reference/install.md`, "Install").
The binary under the name `sealab-proxy` is the entry wrapper of an image (see `docs/reference/agents.md`, "The proxy").
`sealab --help` and the guide of `sealab skill` name neither the runner commands nor `sealab-proxy`.
