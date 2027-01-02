# The command line

`sealab --help` lists the verbs by noun, and `sealab NOUN --help` lists the verbs for one noun.
`sealab NOUN VERB --help` describes one command, including examples and every option.
`sealab help NOUN [VERB]` prints the same help for a noun or a command.
`sealab help version` prints help for `sealab version`, and `sealab skill --help` prints help for the guide.
Place flags after the noun and verb, either before or after the verb's arguments.
`-NAME` is equivalent to `--NAME`.
`-r`, `-f`, `-d`, `-l`, and `-i` are short for `--realm`, `--follow`, `--detach`, `--label`, and `--stdin`.
Short flag letters do not combine.
`sealab skill` gives agents the rules for working in a realm.
`sealab top` and the `sealab view` verbs fill a terminal with a view, and `docs/reference/views.md` describes each view.

## From an empty host to a removed realm

The host runs the Runner and the Linker, and the root binds `/main.anthropic` to a daemon that serves it (see `docs/reference/install.md`, "Install").
IDs differ on each run.
The images are those that `install.md` builds, and the root has their words (see `install.md`, "The words of the images").
The lists below are untruncated, as when piped; a narrower terminal truncates them (see "What a command prints").
The `task list` output below omits the daemon that serves `/main.anthropic` and its task.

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

$ sealab realm new daftpunk --bind /s/messages=/main.anthropic --bind /sys/service \
    --bind /sys/task --image base --image agent
realm   daftpunk
id      8azi3trx
limits  memory 2G, processes 512, cpus -, live -

SERVICE       PROTOCOL                      SOURCE
/s/messages   anthropic.com/messages/v1     /main.anthropic
/sys/service  sealab.olix0r.net/service/v1  /sys/service
/sys/task     sealab.olix0r.net/task/v1     /sys/task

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
This realm holds /s/messages, /sys/service and /sys/task.

$ sealab realm remove daftpunk
realm daftpunk removed
```

Here the agent ran its own task, `yvqc8zyk`, which `task list` shows below the agent task.
What an agent does and prints depends on its model.
Inside a realm, these commands act in the caller's realm without `--realm`.
When run in a realm, `sealab realm show` prints the realm's name, the task's own ID, the limits that apply to it, the line `sandbox` when the realm is under `sandbox`, its images, its networks, its devices, its tethers, its volumes, the volumes it owns, and each name the realm has, but for a broken bind.
For each name, `sealab realm show` prints its protocol, `-` when it does not state a protocol, or `does not answer` when its service does not respond or its bind is broken.
On the host, `sealab realm show` without a NAME prints the root: its image, network, and device words with their sources, its tethers, its names, and the volumes the host offers.
A task starts in its own `--workdir`, when set.
Otherwise, the task starts in its realm's working directory if the realm's maker gave it one with `sealab realm new NAME --workdir PATH` (see `docs/reference/realms.md`, "A realm's working directory"), or else in the image's working directory.
`sealab skill` prints the core guide for an agent working in a realm.
`sealab skill task`, `sealab skill realm`, `sealab skill agent`, `sealab skill team`, and `sealab skill view` print the guide's topics.
`sealab skill upgrade` prints the upgrade steps along with the `CHANGES.md` entries newer than the running Linker.
`sealab skill upgrade -` prints the upgrade steps along with the `CHANGES.md` entries missing from the list on standard input.
`sealab skill changes` prints all of `CHANGES.md`.
`sealab skill setup` writes the skill that points to the guide (see `docs/reference/agents.md`, "The guide and the skill").
`skill` is not a noun, and it does not accept `--json` or `--realm`.

## Setting a host up

`sealab host install` sets up sealab for the user who runs it, using files already on the host: the binary, `sealab-tether` beside the binary, and the image archives for its version.
`sealab host install --help` describes the files it owns and what it refuses.
It writes `--sealab-runsc PATH` into the Runner's unit when the `PATH` holds `runsc`, and prints whether it did: without that option, `--sandbox` of `realm new`, `realm bind` and `task run` is refused (`docs/reference/install.md`, "The sandbox").
With `--dry-run`, `sealab host install` runs the install checks and prints each step without making changes.
Before the first change, `sealab host install` names each of your `sealab-svc-*.container` files in the Quadlet directory: a host unit serves no name, so the names that such a unit serves no longer answer, and `sealab host install` leaves the file unchanged.
Running `sealab host install` from another version updates or downgrades the installation, and restores the old units if the new version does not respond.
`sealab host uninstall` stops and removes the units that `sealab host install` wrote, and prints what it leaves.
`sealab host uninstall --help` describes what it refuses.
Both commands act on the host, so neither accepts `--realm`.

## A call of an endpoint

In these examples, `daftpunk` stands for a realm that you made, and `example.Service` below stands for a service with an endpoint without schemas.
`service call` takes input as `KEY=VALUE` pairs or as a whole JSON body:

```
sealab service call /sys/realm/Show realm=daftpunk
sealab service call /sys/realm/Show '{"realm":"daftpunk"}'
sealab service call /sys/realm/Show @body.json
echo '{"realm":"daftpunk"}' | sealab service call /sys/realm/Show -
```

`body.json` and `request.json` below stand for files that you wrote.

`KEY=VALUE` pairs are typed according to the endpoint's input schema: use `KEY=a KEY=b` for a list, and `KEY.NAME=VALUE` for an object of strings, such as `bind./s/messages=/main.anthropic`.
An argument that starts with `{` or `@`, or is a lone `-`, supplies a whole JSON body; you cannot mix a whole JSON body with `KEY=VALUE` pairs.
`SERVICE` is either a path starting with `/` with `/` between its parts, such as `/sys/task` or `/s/messages`, or a name representing a one-part path.
The last part of `/sys/task/List` is the endpoint.
`describe` treats a path as the whole service when the path has a description, when the path is a set, or when its parent is not a service.
`call` reads the service's description first to learn the endpoint's input.
When `sealab service call` checks `KEY=VALUE` pairs, it reports an unknown member, a missing required member, or a member whose value has the wrong type, and prints the command's usage in text mode.
`sealab service describe SERVICE/ENDPOINT` prints the endpoint's input.
`call` indents its answer with two spaces on a terminal and prints a single line otherwise; an answer ends with a newline.
For an endpoint with schemas, `call` refuses any body from a file or standard input, and any answer, above 16 MiB.
With `--json`, `list`, `describe`, and `call` print the socket's answer unchanged, for `jq`.
On the host, `--realm NAME` operates on a realm that the caller made.
There, `service list --realm` lists the realm's names, and `describe --realm` shows what a name leads to.
There, `call --realm` finds what a name leads to in that realm at the moment of the call and calls that target as the caller.
A path might not lead to a root name, such as a path that leads to an inward name.
In that case, `list --realm` and `describe --realm` read the description from the server, while `call --realm` refuses the path and tells you to run the command in a task of that realm.
When a path leads to a name that the root binds, `call --realm` calls that name.
You cannot call `/sys/realm`, `/sys/task`, or `/sys/volume` with `--realm`, because each of these services answers about its caller.
Instead, call `/sys/realm`, `/sys/task`, and `/sys/volume` without `--realm` and pass the input that the endpoint describes, including the `realm` member where the endpoint has one.

Sealab programs call a system service by its path alone, such as `/sys/task` (`docs/realm-contract.md`, "Requests").
When given a path that is a set, `service describe` prints each entry directly below the set with its protocol, or `a set`.

An endpoint without schemas uses another format, which its description names.
`service describe SERVICE/ENDPOINT` shows that format with the endpoint's description.
`service call` sends the body as is (as a whole argument, from a file, from standard input, or with no body) and copies the answer to standard output as it arrives:

```
sealab service call example.Service/Raw '{"text":"hi"}'
sealab service call example.Service/Raw @request.json > answer
sealab service call example.Service/Raw - < request.json
sealab service call example.Service/Raw
```

`service call` sends `Content-Type: application/json` when the body is an argument or a file containing a single JSON value, as with `@FILE` or `- < FILE`.
It does not send `Content-Type` with any other body or with a stream such as a pipe.
`service call` does not inspect a stream before sending it.
Neither the body nor the answer has a limit, and `service call` does not hold either, except that inspecting a file keeps only one string, one number, or one run of white space from the file at a time.
For a non-200 status, `service call` still copies the answer to standard output and exits with status 1.
Its line on standard error names the status, with the code that the table of `docs/realm-contract.md`, "Errors", gives that status: `invalid_argument` for 400, `permission_denied` for 403, `not_found` for 404, `already_exists` for 409, and `unavailable` for 503 and for 429.
Any other status has `internal`.
However, if a non-200 answer has the shape of an error (`docs/realm-contract.md`, "Errors"), `service call` prints it to standard error instead of copying it, whether the Linker or the service wrote it.

## The address of one service

A program that takes a provider's address, and not the realm socket, gets the address from `sealab proxy` in a task:

```
sealab proxy /s/telemetry -- ./exporter
```

`sealab proxy PATH [--] COMMAND [ARG]...` serves the local address of the protocol that the service at PATH declares while COMMAND runs, and ends with COMMAND's status (`docs/reference/agents.md`, "The address of one service").
`sealab proxy --help` lists the address of each protocol.
It is not a noun, and it does not accept `--json` or `--realm`.

## Which build a binary is

`sealab version` prints which build the binary is:

```
version   v0.1.0
commit    8989caff1564c6b4666563ea44671b4d95adaafe
date      2026-12-26T19:17:46Z
platform  linux/amd64
built by  go
```

The date is the commit date, in UTC.
When the build does not include a version, commit, or date, `sealab version` prints `unknown`.
`platform` is the binary's operating system and architecture.
`built by` indicates what made the binary, not how it reached the host: `nix` for a Nix build, `release` for a sealab release binary, and `go` for any other build, such as an image that you build from a checkout.
Later versions of sealab may add more words; treat any word you do not recognize as unknown.
When the build tree had uncommitted changes, the commit line ends with ` with changes`.
`sealab version --json` prints a JSON object with the members `version`, `commit`, `date`, `modified`, `platform`, and `built_by`.
In JSON output, `sealab version --json` omits any version, commit, or date missing from the build, and sets `modified` to `false` when the build does not know.
`sealab version` does not call any service, so it works on a host where sealab is not running and in a task without any services.
`sealab version` does not accept any other flags or arguments.
`sealab service call /sys/version/Get` prints these members for the running Linker and its Runner (`docs/realm-contract.md`, "The system's services").

Each value depends on the build:

- `go build` in a git checkout: Go stamps the binary.
  On a commit tagged `v0.1.0`, the version is `v0.1.0`.
  After that commit, or without a tag, the version is a Go pseudo-version, such as `v0.1.1-0.20261226200923-9b7feb3904da` or `v0.0.0-20261226191746-8989caff1564`.
  A prerelease uses a tag such as `v0.1.0-rc.1`, and a pseudo-version after that tag looks like `v0.1.0-rc.1.0.20261226200923-9b7feb3904da`.
  With changes in the tree, the version ends with `+dirty`.
  The commit and date come from the checked-out commit.
- `go build` in a non-colocated jj workspace or in an unpacked archive: Go does not find a version control system (VCS), so the version, commit, and date are `unknown`.
- A release (`release/build`, [releasing.md](releasing.md)) runs `go build` in a git checkout, so Go sets the version, commit, and date.
  The linker sets `built by` to `release`.
- `go install MODULE@VERSION`: the version is whatever Go resolves `VERSION` to, and the commit and date are `unknown`.
- A Nix build has no `.git`, so the linker sets these values (`nix/packages.nix`).
  The linker sets `built by` to `nix` for both the flake and `default.nix`.

  Because a flake does not see tags, the version comes from `CHANGES.md` (`nix/version.nix`).
  When the newest heading is `## v0.1.0, DATE` with no entry above it, a commit gets the version `v0.1.0`.
  A prerelease heading, `## v0.1.0-rc.1, DATE`, works identically and produces `v0.1.0-rc.1`.
  With changes in the tree, or with an entry above the `## v0.1.0, DATE` heading, the version is `v0.1.0-unstable-2026-12-26`.
  Without a version heading in `CHANGES.md`, the version is `0-unstable-2026-12-26`, using the day of the flake's tree.

  With the flake, the commit and date come from the flake's tree.
  With `default.nix`, the commit and date are `unknown`, and the version omits the day: `0-unstable`, or `v0.1.0-unstable` when a version heading is present (never the bare release version).

## What a command prints

- In text mode, list commands print tables with header rows, while `realm show`, `task show`, `daemon show`, and `daemon new` print keys and values.
  An empty list prints only its header row.
  The realm, task, and volume commands, along with `service list`, do not add a prose heading or a next-command hint to a successful result.
  `realm show NAME`, and `realm show` inside a task, include `owns A, B` among their first lines when the realm owns volumes.
  `task stop`, `task remove`, `daemon stop`, `daemon start`, `daemon remove`, `realm remove`, and `volume remove` each print one short status line.
  `realm remove NAME...` prints one status line for each NAME.
  `skill remove` prints one status message for each path it handles successfully, with the path printed verbatim.

  `task run` prints the task's output and log, plus an end line when the task did not exit 0, and does not print an ID otherwise.
  `task run --detach` prints only the new ID.
  `task list` reads the last lines of each row's log for at most 64 rows, prioritizing running rows first.
  `task list` writes to standard error how many rows it left without a line and how many reads failed.
  Combining `task list --follow` with `--json` is a misuse.
  `task list` and `realm show` display each daemon as a row before its tasks, while `daemon list` lists only the daemons, showing the names each serves in the `SERVE` column.

  On the host, when a name does not lead to a service in the `sys` realm, `realm show NAME` sets `SOURCE` to `daemon NAME`, `task ID`, `./REALM/.../NAME` from that realm, `/REALM/.../NAME` from the root, or `nothing serves it now`.
  For that name, `realm show NAME` also prints the protocol stated by its server, just as for any other name.
  For a name served by a server, `PROTOCOL` in `realm show` and `service list`, and the `protocol PROTOCOL` line in `service describe`, show the protocol from the server's description, as for any other name.
  On the host, `service list --realm` and `service describe --realm` read the description of a name served by a server.
  `service call --realm` refuses that name and tells you to run the command in a task of that realm.
  On the host, `service list --realm` shows a name that is a set as `a set`, and `service describe --realm` lists a set and reads any server below it.
  However, on the host, `describe` and `call` with `--realm` refuse a system service below a set that the realm gets from the realm above, and tell you to run the command in a task of that realm.
  In a task, `service list --realm` shows a name of a realm below that a server serves as `not read` with its source, and `service describe --realm` refuses that name.
- On a terminal, `service list`, `realm list`, `daemon list`, `volume list`, and the tables in `realm show` truncate cells to fit the width given by `COLUMNS`, or else reported by the terminal.
  The command truncates name-list columns (`ENDPOINTS`, `HOLDS`, `SERVE`, `DEVICES`, `REALMS`) first, at name boundaries, showing how many names it omits: `New, List, +3`, or only `+5`.
  Next, it truncates single-value columns (`PROTOCOL`, `SOURCE`, `PATH`, `VALUE`, `DIRECTORY`, and `IMAGE` when it is not the first column) at the end with `…`.
  No column becomes narrower than its header.
  The first column stays whole, and so does every column not listed above, so a narrow terminal can still receive a wider line.
  Off a terminal, when the width is unknown, or with `--json`, these cells stay whole.
  `task list` truncates only `LOG`, as [tasks.md](tasks.md) describes.
- `realm show`, `realm bind`, `realm unbind`, and `realm remove` accept multiple NAME arguments, making a separate call for each realm.
  A duplicate NAME counts only once, and using `--realm` with more than one NAME is a misuse.
  `realm bind --exact` accepts only one NAME.
  If one realm fails, the remaining realms still run; in text mode, standard error names the failed realm, and the command exits with status 1.
  When given multiple NAME arguments, `realm remove` checks each realm with `Show` first and removes nothing if any check fails.
  A single removal takes a realm and every realm below it that the command names.
- In text mode, the CLI writes errors to standard error as `sealab: CODE: MESSAGE`.
  It replaces each control character, format character, and line separator in `CODE` and `MESSAGE` with `?`.
  The CLI names the fault and the thing involved, and can add a clause giving the correction.
  The CLI can print the message from the Linker, the Runner, or a service, or its own diagnosis.
  Error codes come from `docs/realm-contract.md`, "Errors", plus two command-line codes: `deadline_exceeded` when `task wait --for` times out, and `canceled` when an interrupt ends `task run`, `task wait`, `task list`, or `task output`.
  A misuse uses the code `invalid_argument`.

  In text mode, a misuse (status 2) prints the error line, an empty line, `Usage:`, and the usage from the command's help.
  A misuse of `sealab skill` prints only the error line.

  In text mode, `sealab linker --check` writes a refusal and the reason it cannot run as `sealab: MESSAGE`, without a code.
  In text mode, when `sealab host install` or `sealab host uninstall` refuses to run, it does not include a code either.
  Instead, it writes `sealab: host VERB: the checks failed, and nothing changed:` (where VERB is `install` or `uninstall`), followed by the lines for each problem, with the first line of each problem starting with `- `.
- The exit status is 0 on success, 1 when a call fails, 2 for a command-line misuse, and 141 when standard output closes early.
  `realm apply FILE` and `realm apply --check` exit with status 3 when the text and the realm differ.
  An interrupt ends `task run`, `task wait`, `task list`, and `task output` with status 130.
  An interrupt ends `sealab top`, `sealab view task`, `sealab view realm`, `sealab view service`, `sealab view trace`, `sealab view span`, `sealab view output`, and `sealab view usage` with status 0, and any other noun command with status 1.
  `task wait` and `task run` exit with the task's own exit status when the task ended (see `docs/reference/tasks.md`, "A task's end").
  `task wait --output` matches the exit status of `task wait`, except that a truncated result changes status 0 to 1.
  When the Runner truncates standard output, `task output` reports this on standard error and exits with status 1, with or without `--follow` or `--json`.
- With `--json`, when a single call answers, standard output contains the service's answer unchanged and standard error stays empty (except for `task output`, described below).
  On error, the CLI writes a single JSON object to standard output containing only two members: `{"code":...,"message":...}`.
  In JSON mode, a misuse prints only the object with the `code` and `message` members.
  Two misuses print the text line instead: a misuse of `sealab skill`, and a command whose first word is `--json` with no other `--json` after it.
- With or without `--follow`, `task output --json` copies each task stream to its own destination and does not print a JSON object.
  If the final Show fails, the command writes the JSON error to standard output after any bytes already copied.
  If a destination pipe closes during the copy, the command exits with status 141 without writing an error object.
  For other copy errors, the command writes a JSON error to standard output after the task bytes if it can still write there.
- When a command makes multiple calls, `--json` prints its own object:
  - In a task, `realm show` without `NAME` or `--realm` prints an object in the shape of `/sys/realm/Show`, built from `/sys/service/List`.
    This form requires only `/sys/service` and no other system service.
    It omits `source` for an inward bind (which `sealab service call /sys/realm/Show` includes) and adds `server` to a name served by a task.
    On the host, this form prints the `/sys/realm/Show` answer for the root.
  - `realm list --realm NAME` includes the named realm and all realms below it, while `realm list --realm ID` includes only the realm with that ID.
  - With multiple NAME arguments, `realm show`, `realm bind`, `realm unbind`, and `realm remove` print `{"realms":[...]}`, with one element for each NAME in order.
    Each element is either the endpoint's answer for that realm or `{"name":NAME,"error":{"code":...,"message":...}}`.
    Each `remove` element also includes the `name` member.
    For a realm removed along with a realm above it, the element's counts are 0.
  - `service list --realm NAME` prints `{"services":[...]}`, with each entry formatted as `/sys/service/List` in that realm would return it, under the realm's own path.
  - `task run --detach --json` prints the `Spawn` answer unchanged, byte for byte.
  - `host install --json` prints `{"dry_run":...,"steps":[...]}`, with each step matching text mode.
    `host uninstall --json` prints those two members plus `left` for what the command leaves.

The command line looks for its socket first in `$SEALAB_SOCKET`, next at `/run/sealab/sealab.sock` when it exists (a task's socket), and finally at `$XDG_RUNTIME_DIR/sealab/linker/linker.sock` (the host's socket).
All `realm` verbs except `apply`, along with the `task`, `daemon`, and `volume` verbs, map directly to system services: `sealab realm new` calls `/sys/realm/New`, `sealab task run` calls `/sys/task/Run`, `sealab task run --detach` calls `/sys/task/Spawn`, `sealab daemon new` calls `/sys/task/NewDaemon`, and `sealab volume new` calls `/sys/volume/New` (see `docs/realm-contract.md`, "The system's services").
`sealab realm apply` makes multiple calls to bring a realm's inside to a text, write that inside as a text, or compare a text with it (see `docs/reference/realms.md`, "A realm's inside as a text").
`sealab realm apply` does not accept `--realm`.
`service` is the generic layer: it does not know any specific service and renders whatever a socket describes.

`sealab runner` and `sealab linker` run the system's own parts in their units (see `docs/reference/install.md`, "Install").
`sealab linker --check` does not start anything; it reports whether the Linker can start (see `docs/reference/host.md`, "The records of the Linker").
When invoked as `sealab-proxy`, the binary acts as the proxy of a program that needs a provider's address (see `docs/reference/agents.md`, "The proxy").
`sealab --help` and the `sealab skill` guide do not name the runner commands or `sealab-proxy`, except in the upgrade steps and `CHANGES.md` entries that the guide prints.
