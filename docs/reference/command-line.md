# The command line

`sealab --help` lists the verbs by noun, `sealab NOUN --help` lists the verbs of one noun, and `sealab NOUN VERB --help` describes one command, with examples and each option.
`sealab help NOUN [VERB]` prints the same, `sealab help version` prints the help of `sealab version`, and `sealab skill --help` prints the help of the guide.
A flag stands after the noun and the verb, before or after the arguments of the verb, and `-NAME` is `--NAME`.
`-r`, `-f`, `-d`, `-l` and `-i` are short for `--realm`, `--follow`, `--detach`, `--label` and `--stdin`, and letters do not combine.
`sealab skill` gives agents the rules for working in a realm.
`sealab top` and the verbs of `sealab view` fill a terminal with a view, and `docs/reference/views.md` describes each.

## From an empty host to a removed realm

The host runs the Runner and the Linker, and the root binds `/main.anthropic` to a daemon that serves it (see `docs/reference/install.md`, "Install").
The ids differ each time.
The images are those that `install.md` builds, and the root holds their words (see `install.md`, "The words of the images").
The lists are whole, as a pipe gets them; a narrower terminal cuts them (see "What a command prints").
The `task list` below leaves out the daemon that serves `/main.anthropic`, and its task.

```
$ sealab service list
SERVICE               PROTOCOL                        ENDPOINTS
/main.anthropic       anthropic.com/messages/v1       Messages
/sys/realm            sealab.olix0r.net/realm/v1      New, List, Show, Explain, Bind, Remove
/sys/service          sealab.olix0r.net/service/v1    List, Describe
/sys/task             sealab.olix0r.net/task/v1       Run, Spawn, List, Show, Wait, Output, Stop, Remove, NewDaemon, ListDaemons, ShowDaemon, StopDaemon, StartDaemon, RemoveDaemon
/sys/telemetry/read   sealab.olix0r.net/telemetry/v1  Usage, Trace, Calls, Follow
/sys/telemetry/write  opentelemetry.io/otlp/v1        Traces, Metrics, Logs
/sys/version          sealab.olix0r.net/version/v1    Get
/sys/volume           sealab.olix0r.net/volume/v1     New, List, Show, Remove
/telemetry/read       sealab.olix0r.net/telemetry/v1  Usage, Trace, Calls, Follow
/telemetry/write      opentelemetry.io/otlp/v1        Traces, Metrics, Logs

$ sealab realm new daftpunk --bind /model/anthropic=/main.anthropic --bind /sys/service \
    --bind /sys/task --image base --image agent
realm   daftpunk
id      8azi3trx
limits  memory 2G, processes 512, cpus -, live -

SERVICE           PROTOCOL                      SOURCE
/model/anthropic  anthropic.com/messages/v1     /main.anthropic
/sys/service      sealab.olix0r.net/service/v1  /sys/service
/sys/task         sealab.olix0r.net/task/v1     /sys/task

IMAGE  SOURCE
agent  localhost/sealab-agent:dev
base   localhost/sealab-base:dev

$ sealab task run --realm daftpunk base -- sh -c 'echo hello'
hello

$ sealab task run --detach --realm daftpunk --label agent agent -- claude 'List what this realm holds.'
6f9yphxl

$ sealab task list
TASK        LABEL  REALM     IMAGE  STATE    STATUS  TIME  LOG
6f9yphxl    agent  daftpunk  agent  running  -       12s   Bash: sealab realm show
  yvqc8zyk  -      daftpunk  base   exited   0       2s    -
zpy8zeqn    -      daftpunk  base   exited   0       0s    -

$ sealab task wait --realm daftpunk agent
task 6f9yphxl exited, exit 0

$ sealab task output --realm daftpunk agent
This realm holds /model/anthropic, /sys/service and /sys/task.

$ sealab realm remove daftpunk
realm daftpunk removed
```

Here the agent ran a task of its own, `yvqc8zyk`, which the list shows below it; what an agent does, and what it prints, depends on its model.
Inside a realm, the same commands act in the realm that the caller is in, with no `--realm`.
There, `sealab realm show` gives the realm's name, the task's own id, the limits that bind it, its images, its networks, its devices, its tethers, its volumes, the volumes that it owns, and each name that the realm holds, with its protocol, or `-` when it states none, or `does not answer` when its service does not.
On the host, `sealab realm show` with no NAME prints the root: its words of images, networks and devices with their sources, its tethers, its names, and the volumes that the host offers.
A task starts in its own `--workdir`, when it has one.
Without one, a task starts in its realm's working directory, when the realm's maker gave it one with `sealab realm new NAME --workdir PATH` (see `docs/reference/realms.md`, "A realm's working directory"), and otherwise in the image's own.
`sealab skill` prints the core of the guide to work in a realm, for an agent, `sealab skill task`, `sealab skill realm`, `sealab skill agent`, `sealab skill team` and `sealab skill view` print its topics, `sealab skill upgrade` prints the steps of an upgrade, with the entries of `CHANGES.md` that are newer than the Linker that runs, `sealab skill upgrade -` prints them with the entries that the list on its standard input lacks, `sealab skill changes` prints all of `CHANGES.md`, and `sealab skill setup` writes the skill that points to the guide (see `docs/reference/agents.md`, "The guide and the skill").
`skill` is no noun, and takes no `--json` and no `--realm`.

## Setting a host up

`sealab host install` sets sealab up for the user who runs it, from files that are already on the host: the binary, `sealab-tether` beside it, and the image archives of its version.
`sealab host install --help` describes the files that it owns and what it refuses.
`--dry-run` makes the same checks, prints each step and changes nothing.
Before the first change, it names each file `sealab-svc-*.container` of yours in the directory of Quadlet: a unit of the host serves no name, so the names that such a unit serves answer no more, and the command leaves the file as is.
The same command of another version updates the install, or takes it back, and puts the old units back when the new version does not answer.
`sealab host uninstall` stops and removes the units that `sealab host install` wrote, and prints what it leaves.
`sealab host uninstall --help` says what it refuses.
The two act on the host, so they take no `--realm`.

## A call of an endpoint

In these examples, `daftpunk` stands for a realm that you made, and `example.Service` below for a service with an endpoint that has no schemas.
`service call` takes its input as `KEY=VALUE` pairs or as a whole JSON body:

```
sealab service call /sys/realm/Show realm=daftpunk
sealab service call /sys/realm/Show '{"realm":"daftpunk"}'
sealab service call /sys/realm/Show @body.json
echo '{"realm":"daftpunk"}' | sealab service call /sys/realm/Show -
```

`body.json`, and `request.json` below, stand for files that you wrote.

`KEY=VALUE` pairs are typed by the endpoint's input schema: `KEY=a KEY=b` for a list, and `KEY.NAME=VALUE` for an object of strings, such as `bind./model/anthropic=/main.anthropic`.
An argument that starts with `{` or `@`, or is a lone `-`, is a whole JSON body, and a body cannot be mixed with pairs.
`SERVICE` is a path with `/` between its parts, which starts with `/`, such as `/sys/task` or `/anthropic`, or a name, which is the path of that one part.
The last part of `/sys/task/List` is the endpoint.
`describe` takes a path for the service whole when the path has a description or is a set, or when its parent is no service.
`call` reads the service's description first, to learn the endpoint's input.
When `sealab service call` checks `KEY=VALUE` pairs, it names an unknown member, a missing required member, or a member whose value has the wrong type, and prints the command's usage in text mode.
`sealab service describe SERVICE/ENDPOINT` gives the endpoint's input.
`call` indents its answer with two spaces on a terminal and prints one line otherwise, and an answer ends with a newline.
For an endpoint with schemas, it refuses a body from a file or standard input, or an answer, above 16 MiB.
With `--json`, `list`, `describe` and `call` print the socket's answer as it came, for `jq`.
On the host, `--realm NAME` answers for a realm that the caller made: `service list --realm` lists the realm's names, `describe --realm` shows what a name leads to, and `call --realm` finds what the name leads to in that realm at the moment of the call, and calls that as the caller.
A path can lead to no name of the root, such as one that leads to an inward name: `list --realm` and `describe --realm` read its description from the server, and `call --realm` refuses it, and says to run the command in a task of the realm.
A path that leads to a name that the root binds is called as that name.
A call with `--realm` of `/sys/realm`, `/sys/task` or `/sys/volume` is refused: each answers about its caller.
Call `/sys/realm`, `/sys/task` and `/sys/volume` without `--realm` and give the input that the endpoint describes, with the member `realm` where it has one.

The programs of sealab call a service of the system by its path, such as `/sys/task`, when the description of the path gives the protocol of the service, and by its name of before, such as `sealab.task`, when it gives another protocol or `not_found` (`docs/realm-contract.md`, "Requests").
`service describe` of a path that is a set prints each entry directly below it, with its protocol, or `a set`.

An endpoint without schemas carries another format, which its description names.
`service describe SERVICE/ENDPOINT` shows it with its description.
`service call` sends its body as it is, whole as an argument, from a file or from standard input, or sends no body, and copies the answer to standard output as it arrives:

```
sealab service call example.Service/Raw '{"text":"hi"}'
sealab service call example.Service/Raw @request.json > answer
sealab service call example.Service/Raw - < request.json
sealab service call example.Service/Raw
```

It sends `Content-Type: application/json` with an argument or a file that is one JSON value, as with `@FILE` or `- < FILE`.
It sends no `Content-Type` with any other body, or with a stream, such as a pipe.
It does not look at a stream before it sends it.
Neither the body nor the answer has a limit, and the command holds neither, except that its look at a file holds one string, one number or one run of white space of the file at a time.
An answer other than 200 is copied too, and the command exits with status 1.
Its line on standard error names the status, with the code that the table of `docs/realm-contract.md`, "Errors", gives that status: `invalid_argument` for 400, `not_found` for 404, `already_exists` for 409, and `unavailable` for 503 and for 429.
Any other status has `internal`.
An answer other than 200 in the shape of an error (`docs/realm-contract.md`, "Errors") is not copied: the command prints it on standard error, whether the Linker or the service wrote it.

## Which build a binary is

`sealab version` prints which build the binary is:

```
version   v0.1.0
commit    8989caff1564c6b4666563ea44671b4d95adaafe
date      2026-12-26T19:17:46Z
platform  linux/amd64
built by  go
```

The date is that of the commit, in UTC.
A version, commit or date that the build does not hold is `unknown`.
`platform` is the operating system and the architecture of the binary.
`built by` says what made the binary, and not how it reached the host: `nix` for a build of Nix, `release` for a program of a release of sealab, and `go` for each other build, such as that of an image that you build from a checkout.
A later sealab can have more words: treat a word that you do not know as unknown.
When the tree of the build had changes that no commit holds, the line of the commit ends with ` with changes`.
`sealab version --json` prints one object with the members `version`, `commit`, `date`, `modified`, `platform` and `built_by`.
A version, commit or date that the build does not hold is absent, and `modified` is `false` when the build does not know.
The command calls no service, so it works on a host where nothing of sealab runs, and in a task with no service.
It takes no other flag and no argument.
`sealab service call /sys/version/Get` prints the same members for the Linker that runs, and for its Runner (`docs/realm-contract.md`, "The system's services").

What each value is depends on the build:

- `go build` in a checkout of git: Go stamps the binary.
  On a commit with the tag `v0.1.0`, the version is `v0.1.0`.
  After that commit, or with no tag, it is a pseudo-version of Go, such as `v0.1.1-0.20261226200923-9b7feb3904da` or `v0.0.0-20261226191746-8989caff1564`.
  A prerelease has a tag such as `v0.1.0-rc.1`, and a pseudo-version after it is such as `v0.1.0-rc.1.0.20261226200923-9b7feb3904da`.
  With changes in the tree, the version ends with `+dirty`.
  The commit and the date are those of the checked-out commit.
- `go build` in a jj workspace that is not colocated, or in an unpacked archive: Go finds no VCS, and the version, the commit and the date are `unknown`.
- A release (`release/build`, [releasing.md](releasing.md)) is a `go build` in a checkout of git, so Go gives the version, the commit and the date.
  The linker sets `built by` to `release`.
- `go install MODULE@VERSION`: the version is the one that Go resolves `VERSION` to, and the commit and the date are `unknown`.
- A build of Nix has no `.git`, so the linker sets the values (`nix/packages.nix`).
  It also sets `built by` to `nix`, with the flake and with `default.nix`.
  The version comes from `CHANGES.md` (`nix/version.nix`), because a flake knows no tag.
  With no heading of a version there, it is `0-unstable-2026-12-26`, with the day of the flake's tree.
  When the newest heading is `## v0.1.0, DATE` and no entry stands above it, a commit has the version `v0.1.0`.
  With changes in the tree, or with an entry above that heading, it is `v0.1.0-unstable-2026-12-26`.
  The heading of a prerelease, `## v0.1.0-rc.1, DATE`, names a version in the same way: `v0.1.0-rc.1`.
  With the flake, the commit and the date are those of the flake's tree.
  With `default.nix`, the version has no day: `0-unstable`, or `v0.1.0-unstable` with such a heading, which never names the release alone, and the commit and the date are `unknown`.

## What a command prints

- In text mode, the list commands print tables with header rows, and `realm show`, `task show`, `daemon show` and `daemon new` print keys and values.
  `realm show NAME`, and `realm show` in a task, print the line `owns A, B` among their first lines when the realm owns volumes.
  `task stop`, `task remove`, `daemon stop`, `daemon start`, `daemon remove`, `realm remove` and `volume remove` each print one short status line.
  `realm remove NAME...` prints one such line for each NAME.
  `skill remove` prints one status message for each path it handles successfully, with the path printed verbatim.
  `task run --detach` prints the new id alone.
  `task run` prints the task's output and log, and the end line of a task that did not exit 0, and no id otherwise.
  The realm, task and volume commands and `service list` add no prose heading or next-command hint to a successful result.
  A list with no row prints its header row alone.
  `task list` reads the last lines of the log of each row, for at most 64 rows, the rows that run first, and writes on standard error how many rows it left without a line and how many reads failed.
  `task list --follow` with `--json` is a misuse.
  `task list` and `realm show` draw each daemon as a row before its tasks, and `daemon list` gives the daemons alone, with the names that each serves in the column `SERVE`.
  On the host, `realm show NAME` gives a name that leads to no service of the realm `sys` a `SOURCE` of `daemon NAME`, `task ID`, `./REALM/.../NAME` from that realm, `/REALM/.../NAME` from the root, or `nothing serves it now`, and the protocol that its server states, as for any name.
  `PROTOCOL` of `realm show` and `service list`, and the line `protocol PROTOCOL` of `service describe`, give the protocol that a description states for a name that a server serves, as for any other name.
  On the host, `service list --realm` and `service describe --realm` read the description of such a name.
  On the host, `service list --realm` shows a name that is a set as `a set`, and `service describe --realm` lists a set and reads a server below it, but `describe` and `call` refuse a service of the system below a set that the realm holds from the realm above, and say to run the command in a task of the realm.
  `service call --realm` refuses it, and says to run the command in a task of the realm.
  In a task, `service list --realm` shows such a name of a realm below as `not read` with its source, and `service describe --realm` refuses it.
- On a terminal, `service list`, `realm list`, `daemon list`, `volume list` and the tables of `realm show` cut cells so that a line fits the width, which is `COLUMNS` or else what the terminal reports.
  A list of names (`ENDPOINTS`, `HOLDS`, `SERVE`, `DEVICES`, `REALMS`) is cut first, at a name, and says how many names it leaves out: `New, List, +3`, or `+5` alone.
  Then a single value (`PROTOCOL`, `SOURCE`, `PATH`, `VALUE`, `DIRECTORY`, and `IMAGE` after the first column) is cut at its end with `…`.
  No column is narrower than its header, the first column stays whole, and so does each other column, so a narrow terminal can still get a wider line.
  Off a terminal, with a width that is not known, and with `--json`, these cells are whole.
  `task list` cuts `LOG` alone, as [tasks.md](tasks.md) says.
- `realm show`, `realm bind`, `realm unbind` and `realm remove` take several NAMEs, and each realm is a call of its own.
  A NAME given twice counts once, and `--realm` beside more than one NAME is a misuse.
  `realm bind --exact` takes one NAME.
  A failure of one realm does not stop the others: in text mode, standard error names the realm, and the status is 1 at the end.
  `realm remove` with several NAMEs first checks each with `Show`, and removes nothing when a check fails.
  One removal takes a realm and each realm below it that the command names.
- In text mode, the CLI writes `sealab: CODE: MESSAGE` to standard error, but `sealab linker --check` writes a refusal, and why it cannot run, as `sealab: MESSAGE`, with no code.
  It puts `?` in the place of each control character, format character and separator of lines in `CODE` and `MESSAGE`.
  In text mode, a misuse (status 2) prints the error line, an empty line, `Usage:`, and the usage from the command's help.
  A misuse of `sealab skill` prints only the error line.
  The CLI names the fault and the thing, and can add a clause that gives the correction.
  The CLI can print the message from the Linker, the Runner or a service, or supply its own diagnosis.
  The codes are those of `docs/realm-contract.md`, "Errors", and two of the command line's own: `deadline_exceeded` when `task wait --for` passes, and `canceled` when an interrupt ends `task run`, `task wait`, `task list` or `task output`.
  A misuse has the code `invalid_argument`.
  In text mode, a refusal of `sealab host install` or `sealab host uninstall` has no code either.
  It is the line `sealab: host VERB: the checks failed, and nothing changed:`, where VERB is `install` or `uninstall`, and then the lines of each problem, the first of which starts with `- `.
- The exit status is 0 when the command is done, 1 when a call failed, 2 for a misuse of the command line, and 141 when standard output closed early.
  `realm apply FILE` and `realm apply --check` exit 3 when the text and the realm differ.
  An interrupt ends `task run`, `task wait`, `task list` and `task output` with 130, `sealab top`, `sealab view task`, `sealab view realm`, `sealab view service`, `sealab view trace`, `sealab view span`, `sealab view output` and `sealab view usage` with 0, and another command of a noun with 1.
  `task wait` and `task run` exit with the task's own exit status when it ended (see `docs/reference/tasks.md`, "A task's end").
  `task wait --output` exits as `task wait` does, except that a cut result turns the status 0 into 1.
  When the Runner cuts standard output, `task output` reports the cut on standard error and exits 1, with or without `--follow` or `--json`.
- With `--json`, standard output holds what the service answered, unchanged, where one call answers, and standard error stays empty; `task output` is the exception, below.
  An error is one JSON object on standard output: `{"code":...,"message":...}`.
  The object has these two members alone.
  In JSON mode, a misuse prints only the object with the two members `code` and `message`, except a misuse of `sealab skill`, and a `--json` that is the first word with no other `--json` after it, which print the text line.
- With or without `--follow`, `task output --json` copies each task stream to its own destination, and prints no object.
  If the final Show fails, the command writes the JSON error on standard output after any bytes already copied.
  If a destination pipe closes during the copy, the command exits 141 without an error object.
  For other copy errors, the command writes a JSON error after the task bytes on standard output when it can still write there.
- Where a command makes several calls, `--json` prints one object of its own:
  - In a task, `realm show` with neither `NAME` nor `--realm` prints an object in the form of the answer of `/sys/realm/Show`, built from `/sys/service/List`, which needs `/sys/service` and none of the system's other services.
    It has no `source` of an inward bind, which `sealab service call /sys/realm/Show` gives, and it adds `server` to a name that a task serves.
    On the host, it prints the answer of `/sys/realm/Show` about the root.
  - `realm list --realm NAME` keeps the realm of that name and the realms below it, and `realm list --realm ID` keeps the realm of that id alone.
  - `realm show`, `realm bind`, `realm unbind` and `realm remove` with several NAMEs print `{"realms":[...]}`, with one element for each NAME in order.
    An element is the answer of the endpoint for that realm, or `{"name":NAME,"error":{"code":...,"message":...}}`.
    An element of `remove` has the member `name` too.
    For a realm that goes with the removal of one above it, the counts of the element are 0.
  - `service list --realm NAME` prints `{"services":[...]}`, each entry as `/sys/service/List` of that realm would give it, under the realm's own path.
  - `task run --detach --json` prints the answer of `Spawn` as it came, byte for byte.
  - `host install --json` prints `{"dry_run":...,"steps":[...]}`, with each step as the text mode prints it.
    `host uninstall --json` prints these two members and `left`, what the command leaves.

The command line finds its socket in `$SEALAB_SOCKET`, then at `/run/sealab/sealab.sock` when that exists, which is a task's own, and then at `$XDG_RUNTIME_DIR/sealab/linker/linker.sock`, which is the host's.
The verbs of `realm` but `apply`, and of `task`, `daemon` and `volume`, are a plain mapping of the system's services: `sealab realm new` calls `/sys/realm/New`, `sealab task run` calls `/sys/task/Run`, `sealab task run --detach` calls `/sys/task/Spawn`, `sealab daemon new` calls `/sys/task/NewDaemon`, and `sealab volume new` calls `/sys/volume/New` (see `docs/realm-contract.md`, "The system's services").
`sealab realm apply` makes several calls: it brings a realm's inside to a text, writes that inside as a text, or compares one with it (see `docs/reference/realms.md`, "A realm's inside as a text").
It takes no `--realm`.
`service` is the generic layer: it knows no service, and renders what a socket describes.

The commands `sealab runner` and `sealab linker` run the system's own parts in their units (see `docs/reference/install.md`, "Install").
`sealab linker --check` starts nothing: it says whether the Linker can start (see `docs/reference/host.md`, "The records of the Linker").
The binary under the name `sealab-proxy` is the entry wrapper of an image (see `docs/reference/agents.md`, "The proxy").
`sealab --help` and the guide of `sealab skill` name neither the runner commands nor `sealab-proxy`, but for the steps of an upgrade and the entries of `CHANGES.md` that the guide prints.
