# Realms

A realm is a closed set of resources for work.
It combines services, images, networks, devices, volumes, attributes and limits.
A maker lends services, images, networks, devices and volumes by name, and an attribute by its key, and a realm below gets only what the realm above holds, or, for a volume, owns.
The *maker* of a realm is the host, or each task of the realm above that holds `/sys/realm` (see `docs/reference/tasks.md`, "Realms and tasks").
A limit is shared: it binds all the tasks of a realm and all the realms below it together.
`docs/realm-contract.md`, the opening and "Lending by name", give the rules.

## A realm's services

A realm reaches a service only through a bind that it holds: a bind of its maker, or a bind of its own.
A realm's own bind is an inward bind, or the bind `/NAME=./NAME` of a name that a daemon or a task of the realm serves.
A daemon is a standing order to run a task (see `docs/reference/tasks.md`, "A daemon"), a task serves a name while it runs ("A task that serves a name"), and an inward bind leads to a name of the realm or of a realm below, or to a realm below, which is a set.
The maker binds each path of the new realm to a path that the maker holds, with everything below it:

```
bin/sealab realm new daftpunk --bind /anthropic=/main.anthropic --bind /sys/task \
    --image base
bin/sealab realm bind daftpunk --bind /search=/team.search
bin/sealab realm show daftpunk
```

`bin/sealab` is the binary that `docs/reference/install.md`, "Install", builds.
`/main.anthropic` leads to a service of the host, and `/team.search` stands for any path that the maker holds.
`--bind LEFT=RIGHT` binds the realm's path `LEFT` to the maker's path `RIGHT`, and `--bind PATH` binds `PATH` under itself.
`RIGHT` is a path, such as `/model`, or a local path, such as `./svc/bsky`, which leads down by the names of realms to a name that a daemon or a task serves, or to a realm, which is a set.
A local path reads no bind: `./c` does not lead through a bind of `c`, and gets `invalid_argument` with a message that names the bind, and the path to give in its place when there is one (see `docs/realm-contract.md`, "A realm's services").
A name with no `/` first is taken too: `a=b` is `/a=/b`, `a` is `/a`, and `a=r/s` is `/a=./r/s`.
So `--bind /bsky=./svc/bsky` lends each name below `svc/bsky`, now and later, and `--bind /bsky/read=./svc/bsky/read` lends one.
Of the binds of a realm, the longest left side that matches a path wins.
Only a set takes a longer bind below it, and a realm holds at most 128 binds.
A realm's own bind is not above or below another bind of the realm: a call that would give such a pair gets `already_exists`.
`realm bind` sets binds in a realm that the caller made: it binds a left side that the realm holds to the new right side, and adds one that it does not hold.
A task that runs in a realm reaches a new service at its next call.
`realm bind` with no realm named acts on the caller's own realm, and takes only `--bind /PATH=./REALM/.../NAME2` and `--exact`.
`./REALM/.../NAME2` is a local path: the names of realms, each directly below the one before and the first directly below the caller's realm, and then a name that a daemon or a task of the last realm serves, or that a realm directly below the last realm has, which is a set; with no `REALM`, the last realm is the caller's own (see `docs/realm-contract.md`, "A change of a realm").
`realm bind OUTER --bind /PATH=./REALM/.../NAME2` gives the realm `OUTER` such a bind, with the path read in `OUTER`, and with no task in `OUTER`.
When the maker of `OUTER` bound `/PATH` to a local path, the new path is read from the maker.
So one command takes a name from any depth:

```
bin/sealab realm bind --bind /bsky.read=./svc/bsky/read/api
```

Here a daemon in `svc/bsky/read` serves `api`.
No realm between needs a bind, and `realm show` of such a realm does not give the bind.
On the host it acts on the root (see `docs/reference/services.md`, "A name that the root binds"), and takes `--image`, `--network` and `--device` too (see "The words of the root").
With `--exact` and no realm named, each inward bind that such a command made and that this one does not give goes; in a realm, the command is refused when a realm below holds it, or holds a path above it that no other bind keeps.
It is refused too when it moves a bind or takes one away, and a path that a realm at any depth below holds then leads to no server and no set, where it led to one before.
On the host, each word of the root that the command does not give goes too.
Without `--exact`, nothing takes a bind away (see "A change of a realm").
`realm show` gives each left side, its protocol or `-` when it states none, and the maker's own path that it leads to, as `SOURCE`, and marks one whose service does not answer.
`realm show NAME` also prints `-` for the name of a server that did not answer.
`realm show NAME...` prints several realms one after another, with an empty line between them.
For a path that leads to no service of the host, `SOURCE` says `daemon NAME`, `task ID`, a path or `nothing serves it now`, and the protocol is the one that the server states.
A local path, as `./REALM/.../NAME`, starts at the realm that the command shows: it is an inward bind of that realm.
A path with a leading `/`, as `/REALM/.../NAME`, starts at the root: a realm above holds the name and lends it down.
In a task, such a path starts at the task's own realm.
`realm show NAME --json` marks each bind of the realm's own with `own`.
`docs/realm-contract.md`, "A realm's services", gives the whole rule.

`sealab realm explain PATH` prints each bind that a path takes, from the realm up, and what the path leads to.
With `--realm NAME`, the path is one of a realm that you made.
It goes as far as your own names go: at a bind of your maker it says `above`, and names no realm above you.
For a local path that meets a bind, it names that bind and says that a local path reads no bind.

```
bin/sealab realm explain /anthropic --realm daftpunk
```

A task in `daftpunk` calls `/anthropic/Messages`, and the Linker passes the call on to `main.anthropic` as `/main.anthropic/Messages`, so the service sees its own name.
The task cannot call `/main.anthropic/Messages`: it holds no such path, and the Linker answers `not_found`.
A realm below it, `daftpunk/helper`, binds a path of `daftpunk`, such as `--bind /anthropic`, and reaches `main.anthropic` too, through both binds.
The Linker checks each bind when it makes it, and again for a realm below when the realm above changes and when a restart restores the realm, and it resolves the path at each call, one step for each realm on the way up.
A bind that leads to nothing answers `unavailable`, and a path that no bind matches answers `not_found`.

A source that the maker does not hold gets `not_found`, the same answer as a path that does not exist; the command line names the source and what the maker holds.
To supply a missing source in `PARENT/NAME`, bind that path in `PARENT` from a path that its maker holds.
The system's services are at `/sys/realm`, `/sys/task` and `/sys/volume`, and the telemetry service is at `/telemetry/write` and `/telemetry/read`.
A realm binds them as it binds any path: under its own path, under another path such as `/t=/sys/task`, or with the set, `--bind /sys` (see `docs/realm-contract.md`, "The system's paths").
A part that starts with `sealab` is a part like any other, on either side.
The names `sealab.realm`, `sealab.task`, `sealab.volume`, `sealab.telemetry.write` and `sealab.telemetry.read` are read as those five paths, so `--bind sealab.task` is `--bind /sys/task`.
`sealab.telemetry.facts` under its own name is no service, and stands for the attribute `sealab.telemetry/facts`.
The volume service is bound only with the realm service: a `New` or a `Bind` whose binds lead to the one and not to the other gets `invalid_argument`, by whatever paths they lead there.
A record that holds the one and not the other restores.
A realm holds at most 128 binds: those that its maker bound, its inward binds and the binds of the names that its daemons and tasks serve, together.
No realm reaches a service of the Runner.

A realm also holds *attributes*, grants that no task calls, each a key with a value.
The one attribute is `sealab.telemetry/facts` with the value `enabled`, which puts the facts that the realm's daemons and tasks state on the spans of their calls (see `docs/reference/telemetry.md`, "The Linker's spans").
`realm new` and `realm bind` lend it with `--attr KEY=VALUE`, from a maker that holds it, and the root holds it (see `docs/realm-contract.md`, "A realm's attributes").

The description that a realm reads has `service` set to the path that reaches the service, in `GET /` and in `GET /<path>` alike.
The Linker checks the service's own description against the service's own name first, and gives `GET /<path>` of a server the entry that `GET /` gives.
`GET` of a set gives `{"entries":[...]}`, one for each part directly below it.
A bind that goes on below a server has an entry with an `error`.
The Linker sets that member alone.
The prose of a description, and the headers and the bodies of a service's answers, pass as the service wrote them, so a service of the host that names itself there tells a realm its name.
`docs/realm-contract.md`, "What a realm can learn about names", gives the limit.
`sealab-svc-anthropic` gives its service name only in the member `service`.
`sealab-svc-openai`, `sealab-svc-antigravity`, `sealab-svc-jev` and `sealab-svc-tinker` do the same.

A task learns its own services with `sealab realm show`, which reads `GET /` and needs neither `/sys/realm` nor `/sys/task`.
A maker learns the services of a realm that it made with `sealab realm show NAME`.
Neither ever gives the name of a service of the host that the caller does not hold under that name.

`sealab realm show NAME --json` of a realm directly below your own gives, in the member `given` of each entry of `services`, `images`, `networks`, `devices` and `volumes`, what the maker of the realm gave for it, in a form that `New` and `Bind` take again.
For a bind, `given` is the right side, and for an image, a network and a device, it is the maker's word for the source.
For a volume, it is `SOURCE:NAME:MODE`, with the mode that the maker gave, and `SOURCE/PATH` for a part.
A served name and an inward bind of the realm have no `given`, and neither has an image, a network or a device whose record holds no word that `New` takes, a realm further below, or `realm show` with no NAME (see `docs/realm-contract.md`, "What the maker gave").

What a left side is bound to changes only at `realm bind`, which binds it to a new right side while no task runs in the realm or in a realm below it (see "A change of a realm").
What a path of the host leads to is decided at each call: a server when the root binds the name, and else the service of the host's directory.
The realm's record holds each bind as two paths, and a restart of the Linker restores it from there.
A record of names restores, and is written in paths at its next change.
An earlier Linker followed a local path through a bind of a realm below.
A local path reads no bind, so a bind whose local path lands on a bind, where no daemon, task or realm of that name is, leads to nothing after the change.
The operator binds the path to the server.
`sealab realm explain` names the bind that the path meets, and the Linker's log has a line for it at each restart.
The Linker's line "call" keeps the name that the task asked for in `service`, and adds `host_service`, the service of the host that served it, or the name that the root binds and that the call reached.

## The words of the root

The root holds words that lead to images, networks and devices of the host, and a realm directly below the root takes them, as a realm further down takes the words of the realm above it.
The operator gives them on the host, with `realm bind` and no realm named:

```
bin/sealab realm bind --image base=localhost/sealab-base:dev --network inet=pasta:--map-guest-addr,none \
    --device gpu=nvidia.com/gpu=0
bin/sealab realm show
```

`docs/reference/install.md`, "The words of the images", gives the root the images that it builds, and the examples of each document take those words.
`realm show` with no realm named prints the root on the host: each word with its source, each path, its attributes, and the volumes that the host offers.
A name that the root binds has the source `./REALM/.../NAME`, and a name of the host itself has `-`.

- The sources are those of "A realm's images", "A realm's networks" and "A realm's devices".
- The root holds at most 64 words of images, and at most 16 of networks and 16 of devices.
- A realm directly below the root takes no source of the host: `realm new team --image work=localhost/sealab-work:dev` is refused, and the message gives the command that the operator runs first, or the word of the root that leads to the source already.
- A word is added at any time.
- A word gets a new source with the same command, and each realm that holds the word has the new source.
  The command is refused while a task runs, or a daemon is not stopped, in a realm at any depth that holds what the word leads to through it, and the message names one.
- `--exact` with no realm named acts on all that the root holds: each name and each word that the command does not give goes.
  So `realm bind --exact --bind /PATH=./REALM/.../NAME2` also takes every word.
  The command is refused, and nothing changes, when a realm holds a word that it does not give.

A realm from before the root held words keeps its sources of the host, and works as before.
To move it to the words of the root, give the root the words, and then give the realm each word:

```
bin/sealab realm bind team --image base=base
```

When the word leads to the same source as before, the command changes nothing for a task, and it is taken while tasks and daemons run.
A Linker from before the root held words holds each realm that takes a word of the root, with its record.

## A realm's images

An image is no service, and a word and a service name may be spelled alike.
A maker gives them with `--image WORD[=SOURCE]`, at `realm new` and at `realm bind`, which call `/sys/realm/New` and `/sys/realm/Bind` with the member `images`:

```
bin/sealab realm new dev \
    --bind anthropic=main.anthropic --bind /sys/task --bind /sys/realm \
    --image agent
bin/sealab realm bind dev --image base
```

`--image WORD` is short for `--image WORD=WORD`.
A task of the realm runs the image by its word: `sealab task run --realm dev agent -- claude 'the task'`, or inside the realm, `sealab task run agent -- claude 'the task'`.
`task run` takes only a word of the realm's images: a full name gets `invalid_argument`, and the message names the realm's images.
A realm with no images cannot start a new task.
A task already running there can continue across a Linker restart.
`WORD` has the form of one part of a realm's name, so a word holds no `/` and is never a full name.
A realm has at most 64 images.

`SOURCE` is one of two:

- A full name, for the root, such as `localhost/sealab-agent:dev` (see "The words of the root").
  The Linker checks the form of the name at the `Bind`.
  A full name has the form `host[:port]/path[:tag][@sha256:DIGEST]`, where the host is `localhost` or holds a dot, so `alpine:latest` gets `invalid_argument`.
  The host pulls no image at a start: the operator loads or pulls each image first, as with `podman pull`.
  If the image is missing when podman starts the task, the task fails and `Wait` reports its status.
- A word held by its immediate parent, for a realm, whether the host or a task makes it. The immediate parent of a realm directly below the root is the root.
  A task of `dev` makes `realm new build --image helper=agent`, and from the host it is `realm new dev/build --image helper=agent`.
  A full name there is refused with `invalid_argument`, and a word that the parent lacks with `not_found`.

`realm bind --image` adds an image, or binds a word that the realm holds to a new source.
A task already running in the realm can use a new word on its next Run or Spawn.
The caller still chooses the image on every Run and Spawn.
Without `--exact`, it takes no image away.
`realm bind` needs at least one option (see "A change of a realm").
The same word from the same source changes nothing, and a word that leads to the same full name by another source is taken while tasks run.
A source of the wrong form returns `invalid_argument`, and a word missing from the immediate parent returns `not_found`.

`sealab realm show` prints the realm's images in a table of their own, with the columns `IMAGE` and `SOURCE`, also inside a realm, where `SOURCE` is the full name that the word leads to.
`GET /` of a task gives them in the member `images`.
`task list` prints the word of a task, and `task show` prints `WORD=FULL NAME`.
Both commands print the full name alone when the task's record has no `word`.
The JSON of each command gives the full name in `image` and includes `word` when the task's record holds one.
The realm's record holds each image as its maker gave it, and a restart and a reboot resolve the sources again (see `docs/reference/tasks.md`, "A reboot").

## A realm's networks

A realm has networks by words, as it has images, and a task of it has no network unless its start gives a word.
A maker gives them with `--network WORD[=SOURCE]`, at `realm new` and at `realm bind`, in the member `networks`:

```
bin/sealab realm bind --network inet=pasta:--map-guest-addr,none
bin/sealab realm new dev --image base --network inet
bin/sealab task run --realm dev --network inet base -- python3 -c 'import socket; print(socket.gethostbyname("example.com"))'
```

`--network WORD` is short for `--network WORD=WORD`: the source is a word of the realm above, or of the root.
For the root, the source is one of these:

- `pasta` gives each task a network of its own.
  It takes options after a colon, joined by commas: `--map-guest-addr,none`, `--no-map-gw`, `-4`, `-T,PORT`, `-u,PORT` and `-U,PORT`.
  `--map-guest-addr,none` closes the address 169.254.1.2 of the host.
  `-T,PORT` lets the task reach that one TCP port of the host's loopback, as `pasta:-T,22` does for port 22.
  Give `-T,PORT` no port at which the proxy of a task listens (`docs/reference/agents.md`, "The proxy"): `pasta` and the proxy would both take that TCP port in the task's container.
  `-U,PORT` lets the task reach one UDP port of the host's loopback.
  `-u,PORT` opens UDP port PORT of the host, on each of its addresses, to the task: every machine that reaches the host on that port reaches the task.
  Two tasks that start with one source that has `-u,PORT` both run, and which of them gets a datagram is not defined.
  A task that holds the word can so take the traffic of another task that has it: lend such a word to a realm that runs one task with it.
- The name of a podman network of the host, which the operator makes with `podman network create`.
  Every task on it reaches every other, whichever realms they are in.
  A task reaches nothing outside a network that podman made with `--internal`.

Any other source gets `invalid_argument`, such as `host`, `none` or `container:NAME`.

No source is a wall against the host, and none gives the internet alone: a task on `pasta` reaches such addresses of the host as that of a VPN interface.
The traffic does not pass through the Linker, which keeps no log of it.
A realm that holds a network and `/sys/task` can run any image that it holds on that network: the word says what a task is for, and stops no task of the realm.
`docs/realm-contract.md`, "A realm's networks", gives the rules and what a task reaches.

The start of a task with a network waits until the host has a default route, and the task is `starting` until then.

`sealab realm show` prints the realm's networks in a table with the columns `NETWORK` and `SOURCE`, and its table of tasks then has the column `NETWORK`.
`task show`, `daemon show` and `daemon list` print the word of a task's network, and `sealab top` has them in the column `NET`.

## A realm's devices

A realm has devices by words, as it has networks, and a task of it has a device only when its start gives the word.
A maker gives them with `--device WORD[=SOURCE]`, at `realm new` and at `realm bind`, in the member `devices`:

```
bin/sealab realm bind --device gpu=nvidia.com/gpu=0
bin/sealab realm new dev --image base --device gpu
bin/sealab task run --realm dev --device gpu base -- ls /dev
```

For the root, the source is a CDI name, `VENDOR/CLASS=NAME`, which needs a CDI specification of the device on the host (`nvidia-ctk cdi generate`).
A path such as `/dev/sda` gets `invalid_argument`.
A realm takes a word of the realm above, or of the root, and `--device WORD` is short for `--device WORD=WORD`.
A task takes more than one device with one `--device` for each.

The root of a task with a device is not read-only, because a start with a device fails on a read-only root.
What the task writes there is on the host's disk, no limit of the realm counts it, and it goes with the container.
No limit bounds the memory of a GPU: two tasks on one GPU can take it all from each other.
`docs/realm-contract.md`, "A realm's devices", gives the rules.

`realm show`, `task show`, `daemon show` and `daemon list` print the devices as they print the networks, under `DEVICES` for a task, and the key `i` of `sealab top` names those of a line.

## A realm's environment

A realm has an environment: variables that each task of the realm has.
A maker gives them at `realm new`, with `--env KEY=VALUE` as often as needed, which calls `/sys/realm/New` with the member `env`:

```
bin/sealab realm new dev --volume main.gocache:gocache --env GOCACHE=/vol/gocache \
    --image work
```

A key has the rule of a task's `--env`: letters, digits and `_`, and no digit first.
A value holds no NUL byte.
A realm has at most 64 variables, of at most 32768 bytes in their names and values, and a `New` over either bound is refused after the checks of the realm's name and of the number of its binds, and before any key, service name or volume is checked.
Each task of the realm has each variable, also a task that a task of the realm runs without `--realm`, and a task's own `--env` wins for a key that both give.
Each variable passes over the image's own, as a task's `--env` does.
A realm below gets none of them: its maker gives its own, as it gives its volumes.
Whoever runs a task in a realm trusts the realm's maker: a variable such as `LD_PRELOAD` or `PATH` changes what the task's program does, and a maker that cannot run a task itself gives one all the same.
`realm bind --env KEY=VALUE` sets a variable and leaves the others; with `--exact`, the realm has the variables of the call alone.
The realm's record holds it, so it is there after a restart and a reboot, and `sealab realm show NAME` prints it in a table of its own, with the columns `VARIABLE` and `VALUE`.
`GET /` does not give it: a task reads its own environment.
A value is not a secret: other processes of the host user can read it, and the realm's record holds it.
sealab sets one variable in a task: `TRACEPARENT`, the trace of the call that started the task, with the span of the task's life as the parent (`docs/realm-contract.md`, "What the Linker does").
A realm's variable of that name, as a task's `--env` of that name, chooses the trace when it is a trace context: the task gets that trace and its flags, with the span of the task's life as the parent.
A value that is no trace context, the empty value included, passes over sealab's value as the maker wrote it.
`sealab realm show` and `sealab task show` give the maker's value, and not sealab's.
The Linker holds that trace context for the task: a call of the task that sends no `traceparent` of its own is in the task's trace, and so is each task that such a call starts.
`sealab task show` prints the id of the trace, and no other part of the value, in the line `trace`, and `Show` and `List` give it as `trace_id`.
A realm's variable `TRACEPARENT` that is a trace context is the trace of every task that any caller runs in that realm.
`sealab` and the module `sealab` for Python send the `TRACEPARENT` of their environment as `traceparent` on each call, when it is a trace context of version 00 in lower case, with ids that are not all zero; they send no other value.
So a command that a traced program runs makes its calls in that program's trace, and on the host a shell's `TRACEPARENT` puts the operator's calls in that trace, with the word `client`.
In a task, such a call is below the span of the task's life, also when a maker named the variable, and a call in the task's own trace keeps the task's word, `maker` or another.
These send no trace context: `git-remote-sealab`, the proxy's own reads of the realm socket, which are `GET /model`, `GET /telemetry/write` and `GET /`, and the view `sealab top`.
Neither `sealab` nor the module sends `tracestate`.
podman sets `container` and `HOSTNAME`, and a variable of the realm's, as one of the task's `--env`, passes over them.

## A realm's working directory

A realm may have a working directory, in which a task of the realm starts when it gives none.
A maker gives it at `realm new`, with `--workdir PATH`, which calls `/sys/realm/New` with the member `workdir`:

```
bin/sealab realm new dev --volume main.src:src --workdir /vol/src/ws \
    --image base
```

A task of the realm starts in it when it gives no `--workdir`, also a task that a task of the realm runs without `--realm`.
The Runner gives it to podman as `--workdir`.
A task's own `--workdir`, the member `workdir` of `/sys/task/Spawn`, wins, and it is the task's alone: a task that it runs without `--realm` does not get it.
A realm below gets none: its maker gives its own, as it gives its environment.
In a realm with none, a task that gives no `--workdir` starts in the image's own working directory, such as `/work` for `localhost/sealab-base:dev`.
`realm bind --workdir PATH` replaces the working directory, and a `realm bind` without `--workdir` leaves it; with `--exact`, the realm has the path of the call, or none.
The realm's record holds it, so a task that starts after a restore of the realm, and gives no `--workdir`, starts in it, and `sealab realm show NAME` prints it on the line `workdir`.
`GET /` does not give it, as it gives none of the environment: a task that gives no `--workdir` starts in it.

A path is absolute and clean, of at most 1024 bytes, and not below `/tmp`, `/var/tmp`, `/run` or `/dev`. It need not be in a volume.
Below those four, a task's start finds only what the Runner puts there: a tmpfs of the task's own, the task's own directory at `/run/sealab`, and, for a task that starts with `serve`, the directory `serve` of its own directory at `/run/sealab/serve`.
`runner.ValidWorkdir` holds the rule: the Linker checks it at `New`, `Bind`, `Run` and `Spawn`, and the Runner at each start, as each checks the name of a volume with `runner.ValidNamePart`.

A working directory that does not exist, podman treats in two ways:

- On the image's root, podman refuses it.
  The task fails at its start, with status 126, and its standard error says `Error: workdir "PATH" does not exist on container ID`.
- In a volume, and below a tmpfs, podman's runtime makes it, owned by root of the container, also in a read-only volume, and the task starts in an empty directory that a task of another user cannot write.

So no one makes a working directory.
Below a tmpfs, the rule of the path refuses it.
In a volume, the Runner asks podman, in its user namespace, for the type of each directory from the volume's directory down to the working directory, with `stat`, before the start.
A path that is missing, or that passes through a link, also a link that stays in the volume, is no directory: the `Run` or the `Spawn` answers `invalid_argument` with a message that names the path and the volume's path, and starts no task.
`stat` reads a link as a link, so no answer tells of the host's files that a link in a volume leads to.
The check and the run are two steps, and podman makes again, owned by root, a directory that a task removes between them: this is a known limit, as for a volume that is gone (see `docs/reference/volumes.md`, "Volumes").

A working directory is no wall: a task can change to any directory that it can reach.

## A change of a realm

`realm bind` changes a realm in place, with the options of `realm new`:

```
bin/sealab realm bind work-a --cpus 12
bin/sealab realm bind work-a --exact --bind /sys/task --image base --cpus 12
```

Each option sets what it names, and the rest stays.
`realm bind NAME... OPTIONS` makes the same change to each realm in order, each with a call of its own.
It is not one act: a realm that takes the change keeps it when a later one fails.
`--exact` takes one NAME, because it takes away what the options do not name.
`--exact` makes the realm what `realm new` with the same options makes, with its defaults, and what the options do not name goes.
An inward bind stays while its path leads to a name that its last realm serves or to a realm, or while a realm directly below holds it.
The realm keeps its id, its name, its place, the volumes that it owns, the realms below it and the records of its tasks.
A realm changes in place because a removal takes the volumes that it owns and every realm below it.
`--exact` states the whole realm, so a script can run it again with the same result: a flag for each kind of removal, such as `--unbind`, could not say "and nothing else", and an empty source, such as `--env KEY=`, already means an empty value.
A realm below follows what a name leads to now, because a record holds the source's name and a restart resolves it again.
A call that only adds binds, attributes, images, networks and devices that the realm does not hold is taken at any time, and a call that changes nothing is no error.
A bind above or below another bind of the realm is an exception: it changes where a path leads.
It waits as any other change does, while a task runs in the realm, or in a realm below that reaches the path.
A call that gives a word another source that leads to the same image, network or device of the host is taken at any time too.
Any other call is refused with `invalid_argument` while a task runs or starts in the realm or in a realm below it, and while a daemon there is not stopped, and the message names one such task or the daemon (see `docs/reference/tasks.md`, "A daemon").
A realm below follows: the Linker resolves its binds, images, networks, devices and volumes again through the realm above, checks its attributes against it, and refuses a change that leaves one with a bind, an image, a network, a device or a volume that leads nowhere, or with an attribute that the realm above does not hold.
The message names that realm.
A call that changes a limit sets it on the realm's slice before it writes the record.
If either fails, the Linker sets the old limits back on the slice, and nothing changes; if that fails too, the slice keeps the new limits, and the log says so.
While that call is under way, a second `Bind` of the realm that changes a limit gets `unavailable`.
`docs/realm-contract.md`, "A change of a realm", gives the whole rule.

## A realm's inside as a text

The inside of a realm is the volumes that it owns, its inward binds, and the realms directly below it with their daemons.
`sealab realm apply` brings that inside to a text, writes it as one text, and compares a text with it.
It reads `GET /`, `/sys/realm/List` and `/sys/realm/Show`, so it needs a realm that holds `/sys/realm`.
`--print` and `--check` change nothing.
It acts on the realm of the task that runs it, and takes no `--realm`.
The host has no text for its root, so the command there is a misuse.
From above, run it in a task of the realm:

```
bin/sealab task run --realm blog base -- sealab realm apply --print > blog.json
bin/sealab task run --realm blog base -- sealab realm apply --check - < blog.json
bin/sealab task run --realm blog base -- sealab realm apply - < blog.json
bin/sealab task run --realm blog base -- sealab realm apply --replace - < blog.json
```

A text is one JSON object:

```json
{
  "protocol": "sealab.olix0r.net/realm/v1",
  "volumes": ["index"],
  "bind": {"/find": "./search/find"},
  "realms": {
    "search": {
      "bind": ["/posts.read"],
      "images": {"base": "base"},
      "volumes": ["code:code:ro", "index:index"],
      "env": {"DATA_DIR": "/vol/index"},
      "workdir": "/vol/code",
      "processes_max": 64,
      "daemons": {"server": {"image": "base", "args": ["python3", "lookup.py"], "serve": ["find"]}}
    }
  }
}
```

- `protocol` is the protocol of `/sys/realm`, and a text must have it.
- `volumes` lists the names of the volumes that the realm owns.
- `bind` maps each inward bind of the realm to its local path, `./REALM/.../NAME`.
  The command also reads the form with no `./` and no `/` first on the left.
- `realms` maps the name of each realm directly below to the members of `New` other than `name`, and to `daemons`.
  `daemons` maps the name of each daemon to the members of `NewDaemon` other than `name` and `realm`.
  Its `bind` holds what its maker lends, in a form that `New` takes.
  A right side such as `r/s`, with neither `/` nor `./` first, is refused: it reads as an inward name, which is in the text of that realm.
  A `bind` of `sealab.telemetry.facts` states the attribute `sealab.telemetry/facts`.

A text says nothing of the realm itself, whose names, limits and own daemons belong to the text of the realm above.
It says nothing of the volumes that a realm directly below owns, of its inward names, or of the realms below it.
These are in the text of that realm, which a task of that realm prints.

`sealab realm apply --print` writes the live inside as a text, sorted, so that two prints of one inside are the same bytes.
It writes what the maker gave (see `docs/realm-contract.md`, "What the maker gave").
It writes the `bind` of a stated realm as a list of names, sorted, when each name is lent under itself, and as an object when any is not.
It writes a mount of mode `rw` as `SOURCE:NAME`, and one of mode `ro` as `SOURCE:NAME:ro`.
An inward name with the empty target that no live daemon or task of the realm serves is no part of the text (see `docs/realm-contract.md`, "A daemon").
`--print` names it on standard error, and the exit status stays 0.
A name that only a stopped daemon of the realm serves, and that is no inward name, is no part of the text either, and `--print` does not name it.
A name that a task serves is no part of the text, and `--print` does not name it either.
An image, a network or a device for which `Show` gives no word, and a daemon with no word for its image, are left out and named on standard error, and the exit status is 1.
A daemon that is stopped is in the text and is named on standard error.
The text holds the value of each variable.

`sealab realm apply --check FILE` compares the text of `FILE`, or of standard input for `-`, with the live inside, and writes each difference on one line:

```
volume cache: missing
inward /find: differs: text "./search/nothing", realm "./search/find"
realm other: not stated
env search DATA_DIR: differs
processes_max search: differs: text 128, realm 64
cron search/nightly: differs: text "0 5 * * *", realm "0 3 * * *"
daemon search/tick: not stated
```

A line gives the kind, the place and the name, and then `missing` when only the text has it, `differs`, or `not stated` when only the realm has it.
`-` stands for what one side does not say.
A line about a variable names its key, and shows no value.
The kinds `volume`, `inward`, `realm` and `daemon` are whole objects.
The others are the members of a realm or of a daemon: `bind`, `attr`, `image`, `network`, `device`, `mount` (a volume that a realm takes), `env`, `workdir`, `memory_max`, `processes_max`, `cpu_max`, `args`, `devices`, `serve`, `local` and `cron`.
A realm or a daemon that only one side has is one line.
The lines come in a fixed order: the volumes, the inward names and the realms, and in a realm its members and then its daemons, each group by name.
A mount with no mode is `rw`, a schedule is compared with one space between its fields, and the order of `devices` and of `serve` says nothing.
A stopped daemon is no difference.
A realm, a daemon, a volume and an inward name that the text does not state are differences.

With `--json`, `--check` prints one object, `{"differences":[...]}`.
Each entry has `kind` and `status`, and, where they apply, `name`, `realm`, `daemon`, `text` and `live`.

The exit status of `--check` is 0 when the text and the realm agree, 3 when anything differs, 2 for a misuse of the command line, and 1 on an error.

`sealab realm apply FILE` brings the live inside to the text of `FILE`, or of standard input for `-`.
Before its first write, it checks that the realm holds each path of a right side, attribute, image, network, device and volume that the text gives to a stated realm, or that the text makes it, as a volume or an inward name at the top.
It also checks that the realm holds `/sys/volume` to make a volume, and `/sys/task` to make a daemon or, with `--replace`, to replace one.
For this check, `--replace` may replace each stated daemon that is not stopped and that differs, or whose realm needs a `Bind`.
It names each one that is missing, with its place in the text, changes nothing, and exits 1.
The realm holds a path when it holds the path or a path below it, or holds a bind above it that is a set.
A path below an inward name that the text makes is for the Linker to find.
It refuses a key or a value of `attrs` that it does not know before this check: it names the realm in the text, changes nothing, and exits 1.

It then makes these calls, once each, in this order (with `--replace`, see below):

1. `/sys/volume/New` for each volume that the realm does not own.
2. `New` for each stated realm that is missing, and `Bind` for each one whose members differ.
3. `NewDaemon` for each stated daemon that is missing.
4. `Bind` for each inward name of the realm that is missing or has another path, one call for each.
5. `Bind` for each stated realm that takes a name that step 4 made.

So two realms can serve names to each other: step 2 makes each without the name, and step 5 adds it.
Without `--replace`, apply makes no new daemon in a realm that holds a name whose source step 5 is to change, because the daemon would block that change; it says so, and the next apply makes the daemon.
While that change does not pass, apply does not make the daemon.
So plain apply never makes a source that needs that daemon.
`--replace` makes the daemon: step 5 of the first run is then refused, and a second run takes the daemon down, changes the source and makes the daemon again.

A stated realm is exact: a bind, an attribute, a word, a volume, a variable, the working directory or a limit that the text omits goes.
The `Bind` then has `exact`, and gives back each inward name of that realm with its path.
An inward name with the empty target cannot be given back, and it goes when no daemon or task of the realm serves it and no realm directly below holds it.
A `Bind` that takes nothing away has no `exact`.
The inward names of the realm that the text does not state stay.
No call removes a realm, a volume or an inward name with a target, or stops or starts a task or a daemon by itself.
Without `--replace`, no call removes or replaces a daemon.

Apply writes a line for each change that it made, such as `realm search: made`, and then each difference that is left, as `--check` writes it.
With `--json` it prints one object, `{"changes":[...],"differences":[...]}`.
The exit status is 0 when no difference is left, 3 when one is, 2 for a misuse, and 1 on an error.
A second apply of a text that agrees makes no call that writes.

A call that the Linker refuses is named on standard error with the thing that it was for and the Linker's message, and the other calls go on.
After a refused change of a stated realm, apply makes no new daemon there.
A `Bind` reads a local path from the realm that it changes, and a text reads it from the realm of the text.
So apply gives a stated realm a new local path only in the `New` that makes the realm.
For a realm that exists, apply names the path, makes no `Bind` of that realm, and says to remove the realm and to apply the text again.
Without `--replace`, it also names each daemon that is not stopped and each task that runs in that realm; for `--replace`, see "Replacing daemons".
A path that leads nowhere yet refuses its own `Bind` alone; apply that text again after the text below makes the name.
A call that gets no answer ends the apply with status 1, and the message names what was made before it.
Without `--replace`, apply does not change a daemon: it says so for a stated daemon that differs, and names `--replace` for one that is not stopped.
It names a stated daemon that is stopped, and one that waits after a failed run; neither changes the exit status.
No line of apply holds the value of a variable.

### Replacing daemons

`sealab realm apply --replace FILE` does two things more, each with `/sys/task/RemoveDaemon` and then `NewDaemon`.
`--print` and `--check` take no `--replace`.

- When a stated daemon differs from the text, apply removes it and makes it from the text.
  Other work in the realm or below it does not hinder this.
- When the Linker refuses the `Bind` of a stated realm in step 2 as `invalid_argument`, apply removes each stated daemon of that realm that is not stopped, makes the same `Bind` again, and makes the daemons from the text.

In a realm whose `New` or `Bind` stays refused, apply replaces no daemon, also none that differs.
So a name that a stated daemon serves without `local`, and that the text now lends to its realm, is refused as `already_exists`: remove the daemon first.
A realm that needs both is taken down once, and apply removes each daemon at most once in a run.
So the `Bind` of step 5 takes no daemon down: when it is refused, apply reports it, and a second `apply --replace` finishes the change.
A removal ends the daemon's task and removes the daemon's ended tasks and what they printed (see `docs/realm-contract.md`, "A daemon").
A daemon that is stopped is not removed, made or started.
The names that a daemon serves, the inward names that lead to them and the realms that hold them stay, and a call in between answers `unavailable`.
A daemon with `cron` keeps its schedule, and its replacement starts no task; a time that passes between the removal and the making starts none.

Apply removes nothing for a refused `Bind` in these cases, and names what hinders:

- A task runs in the realm that no stated daemon of the realm started, a daemon there is not stopped and the text does not state it, or a realm below holds such work.
- `Show` gives no word for the image of a daemon that apply would remove.

Apply cannot tell a `Bind` that work blocks from one that is wrong in another way, such as a `processes_max` below 64, because the Linker refuses both as `invalid_argument`.
In a realm that has a stated daemon that is not stopped and no other work, such a `Bind` takes the daemons down, is refused again, and each daemon comes back.

When the `Bind` or the `NewDaemon` of the text is refused after a removal, apply makes the daemon again by the definition that `Show` gave right before the removal, names it on standard error, and counts no change.
When that is refused too, apply says that the daemon is gone, and the next apply makes it when the Linker takes its definition in the text.
When `RemoveDaemon` answers that the stop has not landed (`done: false`), apply makes no `Bind` in that realm, and makes the daemons that it removed by their old definitions.
When a call gets no answer, the message names each daemon that apply removed and did not make again.
Each replaced daemon is one change, such as `daemon search/server: replaced`.

Apply takes no lock.
It reads again right before each `Bind` with `exact`, and a change that another caller makes between that read and the `Bind` can be lost.
With `--replace`, a `Bind` that follows removals is the one that was read before them, and apply reads the daemons of a realm again right before it removes one.
A daemon that another stops between apply's read of it and its removal is removed, and its new daemon is not stopped.
The changes that a `Bind` can lose are these:

- In the realm of the text, an inward name that the other added goes, one that the other removed comes back, and one that the other gave a new path gets the old path back.
  The Linker refuses the `Bind` instead when a realm directly below holds the added name, or when the old path leads nowhere.
- In a stated realm, a bind, an attribute, a word, a volume, a variable, a working directory or a limit that the other added goes.
  So does an inward name that the other added, whose path leads nowhere and that no realm directly below it holds.
  An inward name that the other removed comes back, and one that the other gave a new path gets the old path back.
  The Linker refuses the `Bind` instead when the old path leads nowhere.

A wrong text is refused before the first call, with the place in the text.
Such are an unknown member, a wrong type, a member given twice, an unknown `protocol`, a mount in the `volumes` at the top, a bare volume name in the `volumes` of a realm, a right side such as `r/s`, with neither `/` nor `./` first, in the `bind` of a stated realm, a name in the `volumes` at the top that no volume can have, and a name in an `env` that no variable has.
The refusal of the last does not write the name, which can hold a value.
A text over 1 MiB is refused.
The command reads JSON alone: it refuses a text whose first byte that is not white space is not `{`.

## Names, labels, limits and depth

A realm's name is required: a part is a lower-case letter, then lower-case letters, digits or `-`, at most 63 bytes, and a realm below another is `PARENT/NAME`.
A task's label has the form of one part.
`realm new` takes the limits:

```
bin/sealab realm new work-a --memory 256M --processes 256 --cpus 4 --bind /sys/task
```

A limit binds every task in the realm and below it, together, and the least `--processes` is 64.
A realm directly below the root that names no `--memory` has a limit of 2 GiB, and with it no swap; one that names no `--processes` has a limit of 512.
A realm `PARENT/NAME`, and a realm made inside a realm, has no limit of its own unless its maker names one: the limit of the realm above binds it.
What a realm below uses counts against each limit above it, so where possible give it lower limits with `--memory` and `--processes` that leave room for other tasks under each ancestor's limits.
A limit above a limit of a realm above has no effect, because the lower one binds.
A task's `/tmp` and `/var/tmp` are a tmpfs, whose files are memory, so every byte there counts against the limit.
`--memory` takes a whole number of bytes with an optional `K`, `M`, `G` or `T`, in powers of 1024, and no more than 1 PiB.
`--cpus N` bounds the CPU time of every task in the realm and below it, together, to N cores, such as `4` or `0.5`; the least is 0.01 and the greatest is 1000.
No realm gets a default bound: a realm that names no `--cpus` has none of its own, and a task in a realm with none above it has no bound on CPU.
The least bound on the path binds, and each task's container gets that bound, so a program in the task reads it in its own `cpu.max`.
The bound is a quota, so it holds also while the host is idle, and it needs that the host gives the user the controller `cpu`.
The quota on the slice alone would not tell a program its bound: a task whose container has none sees every core of the host.
Go since 1.25, the JVM since JDK 10 and Rust's standard library read the quota of their cgroup.
`nproc`, `make -j$(nproc)` and Python's count of cores do not, so a maker tells them by a variable such as `OMP_NUM_THREADS`.
sealab pins no cores: a set of cores divides the host for good and needs the controller `cpuset`, which a host may not give the user.
It mounts no false `/proc/cpuinfo`, which needs a daemon of the host and which `nproc` does not read.
A service of the host is in no realm, and no bound of a realm holds it.
`realm bind` takes the same limits, and sets each one that the call gives; it cannot clear one, but `--exact` gives the defaults of `realm new`.
The Linker sets a changed limit on the realm's slice, and a task that starts after the change has it.
A task takes no limit of its own: its realm binds it, and a task that needs a narrower limit runs in a realm that has one.
So a task in a realm of `--memory 4G` has 4 GiB, and every task has a memory limit above it, because every realm directly below the root has one.
If the kernel cannot reclaim enough memory to keep a realm within its limit, it may kill a process in the realm or below it.
A task whose first process the kernel kills fails, most often with status 137.
At times the kernel also kills another process of the realm, such as the process that podman runs to watch the task, and the task then fails with no exit status.
A task is at most 16 levels below the root.
No realm is deeper than 15 levels.
A task at depth 16 can run no task without `--realm`, and a task in a realm at depth 15 can make no realm.
A realm at any depth may hold any path.
A call that would put a realm or a task deeper is refused with `invalid_argument`, and so is a daemon whose tasks would be deeper.
A realm that a task makes is one level below the realm that the task is in, however deep the task is below that realm: a chain of tasks run without `--realm` deepens the tasks and not the realms that they make.
`bin/sealab service describe --json /sys/realm/New` gives the input and output schemas, examples and common errors; `docs/realm-contract.md`, "The system's services", gives the depth rule.
