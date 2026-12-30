# Realms

A realm is a closed set of resources for work.
It combines services, images, networks, devices, volumes, limits and tethers.
A maker lends services, images, networks, devices and volumes by name, and a tether by its path or a prefix of it, and a realm below gets only what the realm above holds, or, for a volume, owns.
The *maker* of a realm is the host, and each task of a realm above it that holds `/sys/realm` (see `docs/reference/tasks.md`, "Realms and tasks").
A limit is shared: it binds all the tasks of a realm and all the realms below it together.
`docs/realm-contract.md`, the opening and "Lending by name", give the rules.

## A realm's services

A realm reaches a service only through a bind that it holds.
A *bind* leads from a path of the realm, its left side, to a right side, with everything below it.
A *set* is a path that has more paths below it, such as `/sys`, or a realm.
The maker of a realm gives binds, and a realm also has binds of its own:

- A *served name*: the bind `/NAME=./NAME` of a name that a daemon or a task of the realm serves.
  A daemon is a standing order to run a task (see `docs/reference/tasks.md`, "A daemon" and "A task that serves a name").
- An *inward bind*: a bind that leads down, to a name that is served in the realm or in a realm below, or to a realm below.

The maker binds a path of the new realm to a path that the maker holds:

```
bin/sealab realm new daftpunk --bind /model/anthropic=/main.anthropic --bind /sys/task \
    --image base
bin/sealab realm bind daftpunk --bind /search=/team.search
bin/sealab realm show daftpunk
```

`bin/sealab` is the binary that `docs/reference/install.md`, "Install", builds.
`/main.anthropic` is a name that the root binds to a daemon, and `/team.search` stands for any path that the maker holds.
`--bind LEFT=RIGHT` binds the realm's path `LEFT` to the maker's path `RIGHT`, and `--bind PATH` binds `PATH` under itself.
`RIGHT` is a path, such as `/model`, or a local path, such as `./svc/bsky`, which leads down by the names of realms to a name that a daemon or a task serves, or to a realm, which is a set.
A local path reads no bind: `./c` does not lead through a bind of `c`, and gets `invalid_argument` with a message that names the bind, and the path to give in its place when there is one (see `docs/realm-contract.md`, "A realm's services").
A side that is a name, with no `/` or `./` first, is refused, and the error gives the path to write: `/a` for `a`, and on the right `./r/s` for `r/s`.
So `--bind /bsky=./svc/bsky` lends each name below `svc/bsky`, now and later, and `--bind /bsky/read=./svc/bsky/read` lends one.
Of the binds of a realm, the longest left side that matches a path wins.
Only a set takes a longer bind below it.
A right side can go on below a server: `--bind /cider=/peers/apple/cider` gives `/cider` the paths of the server of `/peers/apple` below `cider` (see `docs/reference/services.md`, "A name that the root binds").
A realm's own bind is not above or below another bind of the realm: a call that would give such a pair gets `already_exists`.
`realm bind` sets binds in a realm that the caller made: it binds a left side that the realm holds to the new right side, and adds one that it does not hold.
An inward bind is different: without `--exact`, `realm bind` only adds it, and answers `already_exists` when the realm holds its path, also for the same right side.
A task that runs in a realm reaches a new service at its next ask.
An *ask* is a client's request to the Linker for a connection to a path.
A client can use one connection for later calls, and they then reach the same server.
`realm bind` with no realm named acts on the caller's own realm, and takes only `--bind /PATH=./REALM/.../NAME2` and `--exact` (see `docs/realm-contract.md`, "A change of a realm").
`realm bind OUTER --bind /PATH=./REALM/.../NAME2` gives the realm `OUTER` such a bind, with the path read in `OUTER`, and with no task in `OUTER`.
When the maker of `OUTER` bound `/PATH` to a local path, the new path is read from the maker.
So one command takes a name from any depth:

```
bin/sealab realm bind --bind /bsky/read=./svc/bsky/read/api
```

Here a daemon in `svc/bsky/read` serves `api`.
No realm between needs a bind, and `realm show` of such a realm does not give the bind.
On the host it acts on the root (see `docs/reference/services.md`, "A name that the root binds"), and takes `--image`, `--network`, `--device` and `--tether` too (see "The words of the root" and "A realm's tethers").
With `--exact` and no realm named, each inward bind that such a command made and that this one does not give goes; in a realm, the command is refused when a realm below holds it, or holds a path above it that no other bind keeps.
It is refused too when it moves a bind or takes one away, and a path that a realm at any depth below holds then leads to no server and no set, where it led to one before.
On the host, each word of the root and each path of its tethers that the command does not give goes too.
Without `--exact`, `realm bind` takes no bind away; `realm unbind` takes one (see "One thing taken away").
`realm show` gives each left side, its protocol or `-` when it states none, and as `SOURCE` the maker's own path that it leads to.
It marks a service that does not answer.
A bind that leads to a set, such as `/telemetry`, has `-` as its `SOURCE`; `--json` gives its right side in `given`.
`realm show NAME` also prints `-` for the name of a server that did not answer.
For a bind that goes on below a server, when the right side is a path that the caller can read, `PROTOCOL` says `no description of PATH` when the server gives neither a description nor a set there.
`realm show NAME...` prints several realms one after another, with an empty line between them.
For a path that leads to no service of the realm `sys`, `SOURCE` says `daemon NAME`, `task ID`, a path or `nothing serves it now`, and the protocol is the one that the server states.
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
bin/sealab realm explain /model/anthropic --realm daftpunk
```

A task in `daftpunk` asks for `/model/anthropic`, and the Linker hands its connection to `main.anthropic` under that name, so the service sees its own name.
The task cannot ask for `/main.anthropic`: it holds no such path, and the Linker answers `not_found`.
A realm below it, `daftpunk/helper`, binds a path of `daftpunk`, such as `--bind /model/anthropic`, and reaches `main.anthropic` too, through both binds.
The Linker checks each bind when it makes it, and again for a realm below when the realm above changes and when a restart restores the realm, and it resolves the path at each ask, one step for each realm on the way up.
A bind that leads to nothing answers `unavailable`, and a path that no bind matches answers `not_found`.

A source that the maker does not hold gets `not_found`, the same answer as a path that does not exist; the command line names the source and what the maker holds.
To supply a missing source in `PARENT/NAME`, bind that path in `PARENT` from a path that its maker holds.
The system's services are at `/sys/realm`, `/sys/service`, `/sys/task`, `/sys/version` and `/sys/volume`, and the telemetry service is at `/telemetry/write` and `/telemetry/read`.
A realm binds them as it binds any path: under its own path, under another path such as `/t=/sys/task`, or with the set, `--bind /sys` (see `docs/realm-contract.md`, "The system's paths").
The names `sealab.realm`, `sealab.task`, `sealab.volume`, `sealab.telemetry.write` and `sealab.telemetry.read` are read as five of those paths, so `--bind /sealab.task` is `--bind /sys/task`.
`/sys/version` and `/sys/service` have no such name.
`/sys/version` says which build the Linker and the Runner are, with the platform of each, and whether the Runner has a path for `sealab-tether`, and nothing else (see `docs/realm-contract.md`, "The system's services").
The volume service is bound only with the realm service: a `New` or a `Bind` whose binds lead to the one and not to the other gets `invalid_argument`, by whatever paths they lead there.
A change of a realm, by `Bind` or by `unbind`, that would give a realm below it the volume service without the realm service gets `invalid_argument` too.
A realm holds at most 128 binds: those that its maker bound, its inward binds and the binds of the names that its daemons and tasks serve, together.

A description names a service by the path that the realm holds (`docs/realm-contract.md`, "What a realm can learn about names").

A task learns its own services with `sealab realm show`, which reads `/sys/service/List`: it needs `/sys/service`, and neither `/sys/realm` nor `/sys/task`.
A realm that lacks `/sys/service` reaches its services all the same, and its tasks read no list of them.
A maker learns the services of a realm that it made with `sealab realm show NAME`.
Neither ever gives a name of the root that the caller does not hold under that name.

`sealab realm show NAME --json` of a realm directly below your own gives, in the member `given` of each entry of `services`, `images`, `networks`, `devices`, `tethers` and `volumes`, what the maker of the realm gave for it, in a form that `New` and `Bind` take again.
`docs/realm-contract.md`, "What the maker gave", says which entries have none.

What a left side is bound to changes only at `realm bind`, which binds it to a new right side while no task runs in the realm or in a realm below it, or at any time when the path ends where it did (see "A change of a realm").
What a name of the root leads to is decided at each ask: the server that its bind reaches then.

## The words of the root

The root holds words that lead to images, networks and devices of the host, and a realm directly below the root takes them, as a realm further down takes the words of the realm above it.
The operator gives them on the host, with `realm bind` and no realm named:

```
bin/sealab realm bind --image base=localhost/sealab-base:dev \
    --device gpu=nvidia.com/gpu=0
bin/sealab realm show
```

`docs/reference/install.md`, "The words of the images", gives the root the images that it builds, and the examples of each document take those words.
`realm show` with no realm named prints the root on the host: each word with its source, each path, its tethers, and the volumes that the host offers.
A name that the root binds has the source `./REALM/.../NAME`, such as `./sys` for `/sys`.

- The sources are those of "A realm's images", "Networks of the host" and "A realm's devices".
- The root holds at most 64 words of images, and at most 16 of networks and 16 of devices.
- A realm directly below the root takes no source of the host: `realm new team --image work=localhost/sealab-work:dev` is refused, and the message gives the command that the operator runs first, or the word of the root that leads to the source already.
- A word is added at any time.
- The same command gives the root its tethers, with `--tether PATH=TEXT` (see "A realm's tethers").
- A word gets a new source with the same command, and each realm that holds the word has the new source.
  The command is refused while a task runs in a realm at any depth that holds what the word leads to through it, and the message names one.
  A daemon that waits refuses nothing.
- `--exact` with no realm named acts on all that the root holds: each name, each word and each path of the tethers that the command does not give goes.
  So `realm bind --exact --bind /PATH=./REALM/.../NAME2` also takes every word and every tether.
  The command is refused, and nothing changes, when a realm holds a word that it does not give, or when a bind of a realm's tethers would give nothing.

## A realm's images

An image is no service, and a word and a service name may be spelled alike.
A maker gives them with `--image WORD[=SOURCE]`, at `realm new` and at `realm bind`, which call `/sys/realm/New` and `/sys/realm/Bind` with the member `images`:

```
bin/sealab realm new dev \
    --bind /model/anthropic=/main.anthropic --bind /sys/task --bind /sys/realm \
    --image agent
bin/sealab realm bind dev --image base
```

`--image WORD` is short for `--image WORD=WORD`.
A task of the realm runs the image by its word: `sealab task run --realm dev agent -- claude 'the task'`, or inside the realm, `sealab task run agent -- claude 'the task'`.
`task run` takes only a word of the realm's images: a full name gets `invalid_argument`, and the message names the realm's images.
A realm with no images cannot start a new task.
`WORD` has the form of one part of a realm's name, so a word holds no `/` and is never a full name.
A realm has at most 64 images.

`SOURCE` is one of two:

- A full name, for the root, such as `localhost/sealab-agent:dev` (see "The words of the root").
  The Linker checks the form of the name at the `Bind`.
  A full name has the form `host[:port]/path[:tag][@sha256:DIGEST]`, where the host is `localhost` or holds a dot, so `alpine:latest` gets `invalid_argument`.
  The host pulls no image at a start: the operator loads or pulls each image first, as with `podman pull`.
  If the image is missing when podman starts the task, the task fails and `Wait` reports its status.
  On a host that mounts the image `sealab`, the start of a task of a missing image gets `invalid_argument` in place of that.
- A word held by its immediate parent, for a realm, whether the host or a task makes it. The immediate parent of a realm directly below the root is the root.
  A task of `dev` makes `realm new build --image helper=agent`, and from the host it is `realm new dev/build --image helper=agent`.
  A full name there is refused with `invalid_argument`, and a word that the parent lacks with `not_found`.

`realm bind --image` adds an image, or binds a word that the realm holds to a new source.
A task already running in the realm can use a new word on its next Run or Spawn.
Without `--exact`, it takes no image away; `realm unbind --image` takes one (see "One thing taken away").
`realm bind` needs at least one option (see "A change of a realm").
The same word from the same source changes nothing, and a word that leads to the same full name by another source is taken while tasks run.
A source of the wrong form returns `invalid_argument`, and a word missing from the immediate parent returns `not_found`.

`sealab realm show` prints the realm's images in a table of their own, with the columns `IMAGE` and `SOURCE`, also inside a realm, where `SOURCE` is the full name that the word leads to.
`/sys/service/List` gives them in the member `images`.
`task list` prints the word of a task, and `task show` prints `WORD=FULL NAME`.
Both commands print the full name alone when the task's record has no `word`.
The JSON of each command gives the full name in `image` and includes `word` when the task's record holds one.
The realm's record holds each image as its maker gave it, and a restart and a reboot resolve the sources again (see `docs/reference/tasks.md`, "A reboot").

## A realm's devices

A realm has devices by words, as it has networks, and a task of it has a device only when its start gives the word.
A maker gives them with `--device WORD[=SOURCE]`, at `realm new` and at `realm bind`, in the member `devices`:

```
bin/sealab realm bind --device gpu=nvidia.com/gpu=0
bin/sealab realm new gpu-dev --image base --device gpu
bin/sealab task run --realm gpu-dev --device gpu base -- ls /dev
```

For the root, the source is a CDI name, `VENDOR/CLASS=NAME`, which needs a CDI specification of the device on the host (`nvidia-ctk cdi generate`), or the path `/dev/kvm`.
Every other path, such as `/dev/sda`, gets `invalid_argument`.
A realm takes a word of the realm above, or of the root, and `--device WORD` is short for `--device WORD=WORD`.
A task takes more than one device with one `--device` for each.

A task with `/dev/kvm` has each further group of the account, and the account's own group, and not `kvm` alone.
`docs/realm-contract.md`, "A realm's devices", says what that opens and what the start needs.

The root of a task with a device other than `/dev/kvm` is not read-only, because a start with a CDI device fails on a read-only root.
What the task writes there is on the host's disk, no limit of the realm counts it, and it goes with the container.
No limit bounds the memory of a GPU: two tasks on one GPU can take it all from each other.
`docs/realm-contract.md`, "A realm's devices", gives the rules.

`realm show`, `task show`, `daemon show` and `daemon list` print the devices as they print the networks, under `DEVICES` for a task, and the key `i` of `sealab top` names those of a line.

## A realm's tethers

A realm holds *tethers* for the network.
A tether is a path with a text of one or more *rules*, such as `out tls to api.example.com:443`.
A task of the realm whose start names no network has the realm's tethers, and reaches what they lead to and nothing else.

| The realm's tethers | The start names a network | The task has |
|---|---|---|
| none | no | no network |
| none | yes | that network |
| one or more | no | the realm's tethers |
| one or more | yes | that network, and not the tethers |

This holds for `task run`, `daemon new` and each start in a task.
`sealab realm show` lists under `TETHER` what a realm holds, and `sealab task show` what a task started with.
`sealab task output --tether TASK` lists what a task with tethers opened and what was refused.

The root states the text of each tether.
A `;` stands between two rules, and one can stand after the last.
White space, a line end among it, is free before and after each rule:

```
sealab realm bind --tether /net/cloudflared='
  out udp to region1.v2.argotunnel.com:7844;
  out udp to region2.v2.argotunnel.com:7844;
  out tls to 1.1.1.1:853;
'
```

The root keeps the text in one form, with `; ` between two rules, so other white space is no change.
Another order of the rules is a change, and so is an added rule: each is refused while a task runs in a realm that holds the tether, as a changed text is.
A realm lends and takes a tether whole, so split a tether when a part of it is lent alone.
Each realm below takes tethers by the paths of the realm above, whole or by a prefix, and can rename them:

```
sealab realm bind --tether /providers/anthropic='out tls to api.anthropic.com:443' --tether /providers/openai='out tls to api.openai.com:443'
sealab realm new models --tether /providers
sealab realm new models/claude --tether /llm=/providers/anthropic
```

`models` holds both paths.
`models/claude` holds `/llm`, with the text of `/providers/anthropic`.
`--tether NAME` is short for `--tether NAME=NAME`.
A prefix also gives what is added below it later, so `models` gains each tether that the root adds below `/providers`.
`sealab realm show` prints the tethers in a table with the columns `TETHER` and `TEXT`, and `GIVEN` for a realm directly below your own.
The table has one line for each rule, with the path and `GIVEN` on the first line of a tether alone.
A realm holds at most 64 rules in its tethers.
`docs/realm-contract.md`, "A realm's tethers", gives the rules.

Three things follow from the table:

- A realm that holds a prefix only to lend it on gives each tether below it to its own tasks too.
  Above, a task of `models` reaches both providers.
- A realm that holds a network word too has a way beside its tethers: each start in it can name the word ("Networks of the host").
  To make the tethers the only way out, lend the realm no network word.
- An `in` rule claims a port of the host for one task.
  A second task of the realm that starts while the first runs fails, and its log names the port.
  Such a tether belongs in a realm of one daemon.

A host needs the program `sealab-tether` for tethers (see `docs/reference/install.md`, "Tethers").
The root has `sealab-tether` check the rules of each text that a `Bind` adds or changes, so a `Bind` that does either is refused on a host without it.
A `Bind` that only removes tethers is taken there.

The text of an `in` rule ends in its source, after `from`:

- `from host` is a peer that runs on the host itself.
- `from PREFIX` is each address in the prefix but the host's own.
  A private address is admitted by its prefix and by nothing else.
- `from public` is each globally reachable address.
  It holds no address of a private network.

An `in` rule claims its port on each address of the host.
The host's firewall still decides which packets arrive.
The source of a UDP datagram can be forged, so the program in the task must authenticate its peer.

### Tethers from the root to a task

This example runs on a host with `sealab-tether` and the base image of `docs/reference/install.md`, "Install":

```
bin/sealab realm bind --image base=localhost/sealab-base:dev
bin/sealab realm bind --tether /providers/example='out tcp to example.com:80'
bin/sealab realm new lab --image base --tether /providers
bin/sealab realm new lab/web --image base --tether /web=/providers/example
bin/sealab task run --detach --realm lab/web --label reach base -- sh -c 'for n in example.com example.org; do curl -s -o /dev/null --max-time 15 http://$n/ && echo "$n reached" || echo "$n not reached"; done'
bin/sealab task wait --output --realm lab/web reach
bin/sealab task output --tether --realm lab/web reach
bin/sealab task show --realm lab/web reach
bin/sealab realm remove lab
```

The task says `example.com reached` and `example.org not reached`.
The output with `--tether` lists both names, and `task show` prints `/web` under `TETHER`.
The tether stays in the root: `realm unbind --tether /providers/example` takes it away (see "One thing taken away").

### A tether of more rules than one

A tunnel to Cloudflare needs more than one place, and no part of that need is lent alone.
So one tether holds the rules.
This example runs on a host with `sealab-tether` and the base image of `docs/reference/install.md`, "Install":

```
bin/sealab realm bind --image base=localhost/sealab-base:dev
bin/sealab realm bind --tether /net/cloudflared='out udp to region1.v2.argotunnel.com:7844; out udp to region2.v2.argotunnel.com:7844; out tls to 1.1.1.1:853'
bin/sealab realm new tunnel --image base --tether /net/cloudflared
bin/sealab task run --detach --realm tunnel --label held base -- true
bin/sealab task show --realm tunnel held
bin/sealab realm remove tunnel
```

`task show` prints `/net/cloudflared` once under `TETHER`, with one line for each rule.

### A daemon that serves a port to a prefix

This example runs on a host with `sealab-tether` and the base image of `docs/reference/install.md`, "Install".
The daemon serves TCP port 8080 to the addresses of `192.168.1.0/24`:

```
bin/sealab realm bind --image base=localhost/sealab-base:dev
bin/sealab realm bind --tether /serve/web='in tcp 8080 from 192.168.1.0/24'
bin/sealab realm new served --image base --tether /web=/serve/web
bin/sealab daemon new web --realm served base -- python3 -m http.server 8080
bin/sealab daemon show web --realm served
```

`sealab realm remove served` stops the daemon and removes the realm.
The tether `/serve/web` stays in the root, as in the example above.

## Networks of the host

Tethers are the way to give a task a network ("A realm's tethers").
`--network` is for a host that makes no tether, such as one that lacks `nft`, and for tasks that reach each other on a podman network, which no rule of a tether does.
A start that names a network has that network, and leaves the realm's tethers aside.
So a realm that holds a network and a tether is not closed by default: each start in it can name the word.

A realm has networks by words, as it has images, and a task of it has one of them when its start gives the word.
A task whose start gives none has the realm's tethers, and has no network when the realm holds none.
A maker gives them with `--network WORD[=SOURCE]`, at `realm new` and at `realm bind`, in the member `networks`:

```
bin/sealab realm bind --network inet=pasta:--map-guest-addr,none
bin/sealab realm new net-dev --image base --network inet
bin/sealab task run --realm net-dev --network inet base -- python3 -c 'import socket; print(socket.gethostbyname("example.com"))'
```

`--network WORD` is short for `--network WORD=WORD`: the source is a word of the realm above, or of the root.
For the root, the source is one of these:

- `pasta` gives each task a network of its own.
  It takes options after a colon, joined by commas: `--map-guest-addr,none`, `--no-map-gw`, `-4`, `-T,PORT`, `-u,PORT` and `-U,PORT`.
  `--map-guest-addr,none` closes the address 169.254.1.2 of the host.
  `-T,PORT` lets the task reach that one TCP port of the host's loopback, as `pasta:-T,22` does for port 22: the task's own loopback, at PORT, leads to it.
  Give `-T,PORT` no port at which the proxy of a task listens (`docs/reference/agents.md`, "The proxy"): `pasta` and the proxy would both take that TCP port in the task's container.
  `-U,PORT` lets the task reach one UDP port of the host's loopback in the same way.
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
A task with a network or with tethers has the host's certificate authorities, unless the host gives none (`docs/reference/images.md`, "The certificates of the host").

`task show`, `daemon show` and `daemon list` print the word of a task's network, and `sealab top` marks a task with a network in the column `NET` and gives the word at the key `i`.

## A realm's environment

A realm has an environment: variables that each task of the realm has.
A maker gives them at `realm new`, with `--env KEY=VALUE` as often as needed, which calls `/sys/realm/New` with the member `env`:

Make the volume `main.gocache` on the host first, with `sealab volume new main.gocache`, unless the host offers it.

```
bin/sealab realm new go-dev --volume main.gocache:gocache --env GOCACHE=/vol/gocache \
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
`/sys/service/List` does not give it: a task reads its own environment.
A value is not a secret: other processes of the host user can read it, and the realm's record holds it.
sealab sets `TRACEPARENT` in a task: the trace of the ask or the call that started the task (`docs/realm-contract.md`, "What the Linker does").
A maker that gives a trace context in that variable chooses the trace of each task of the realm.
With the Runner's flag `--sealab-image`, sealab also sets `PATH` and `PYTHONPATH`: each starts with a directory of sealab, before the value of the task, the realm or the image (`docs/reference/images.md`, "The mount and the variables").
With that flag, a task with a network or with tethers also gets `SSL_CERT_FILE` and `GIT_SSL_CAINFO`, unless the image, the realm or the task sets them (`docs/reference/images.md`, "The certificates of the host").
`sealab` and the module `sealab` for Python send the `TRACEPARENT` of their environment on each ask, so the calls of a traced program are in its trace.
`sealab task show` prints the id of the trace in the line `trace`.
`git-remote-sealab`, `sealab-proxy`, `sealab top` and `sealab view` send it too, on each connection that they ask for.
podman sets `container` and `HOSTNAME`, and a variable of the realm's, as one of the task's `--env`, passes over them.

## A realm's working directory

A realm may have a working directory, in which a task of the realm starts when it gives none.
A maker gives it at `realm new`, with `--workdir PATH`, which calls `/sys/realm/New` with the member `workdir`:

Make the volume `main.src` on the host first, with `sealab volume new main.src`, unless the host offers it.
The last command makes the directory `ws` in the volume.

```
bin/sealab realm new src-dev --volume main.src:src --workdir /vol/src/ws \
    --image base
bin/sealab task run --realm src-dev --workdir /vol/src base -- mkdir -p ws
```

A task of the realm starts in it when it gives no `--workdir`, also a task that a task of the realm runs without `--realm`.
A task's own `--workdir`, the member `workdir` of `/sys/task/Spawn`, wins, and it is the task's alone: a task that it runs without `--realm` does not get it.
A realm below gets none: its maker gives its own, as it gives its environment.
In a realm with none, a task that gives no `--workdir` starts in the image's own working directory, such as `/work` for `localhost/sealab-base:dev`.
`realm bind --workdir PATH` replaces the working directory, and a `realm bind` without `--workdir` leaves it; with `--exact`, the realm has the path of the call, or none.
The realm's record holds it, so a task that starts after a restore of the realm, and gives no `--workdir`, starts in it, and `sealab realm show NAME` prints it on the line `workdir`.
`/sys/service/List` does not give it, as it gives none of the environment: a task that gives no `--workdir` starts in it.

A path is absolute and clean, of at most 1024 bytes, and not below `/tmp`, `/var/tmp`, `/run` or `/dev`. It need not be in a volume.
sealab makes no working directory:

- One that is missing on the image's root fails the task at its start, with status 126, and its standard error says `Error: workdir "PATH" does not exist on container ID`.
- One in a volume that is missing, or that has a link on its path, gets `invalid_argument`, and no task starts.
- One with a link of the image on its path, such as `/var/run`, gets `invalid_argument`, and no task starts.

podman makes a missing `WORKDIR` of the image, also in a volume that the task writes.
A start checks the `WORKDIR` first (`docs/reference/volumes.md`, "An image makes nothing on the host").

A working directory is no wall: a task can change to any directory that it can reach.

## A change of a realm

`realm bind` changes a realm in place, with the options of `realm new`:

```
bin/sealab realm new work-a --bind /sys/task --image base
bin/sealab realm bind work-a --cpus 12
bin/sealab realm bind work-a --exact --bind /sys/task --image base --cpus 12
bin/sealab realm remove work-a
```

Each option sets what it names, and the rest stays.
`realm bind NAME... OPTIONS` makes the same change to each realm in order, each with a call of its own.
It is not one act: a realm that takes the change keeps it when a later one fails.
`--exact` takes one NAME, because it takes away what the options do not name.
`--exact` makes the realm what `realm new` with the same options makes, with its defaults, and what the options do not name goes.
An inward bind stays while its path leads to a name that its last realm serves or to a realm, or while a realm directly below holds it.
The realm keeps its id, its name, its place, the volumes that it owns, the realms below it and the records of its tasks.
`realm unbind` takes one thing away, and states nothing else (see "One thing taken away").
A realm below follows what a name leads to now, because a record holds the source's name and a restart resolves it again.
A call that only adds binds, images, networks, devices and tethers that the realm does not hold is taken at any time, and a call that changes nothing is no error, but for an inward bind that the realm holds: without `--exact`, it gets `already_exists`.
A bind above or below another bind of the realm is an exception: it changes where a path leads.
It is refused while a task runs in the realm, or in a realm below that reaches the path.
A call that gives a bind another source by which its path ends at the same server, or the same set, of the same realm is taken at any time too.
`realm bind team --bind /git=/git/team` moves `/git` from `/git.team` so, when both names of the root lead to one daemon.
Such a call is refused while a task runs when a realm above holds a longer bind below the old source or the new one, because that bind leads some paths elsewhere.
A call that gives a word another source that leads to the same image, network or device of the host is taken at any time too.
So is a call that gives a path of a tether another source with the same text.
A change of `--live` is taken at any time too.
Any other call of `realm bind` is refused with `invalid_argument` while a task runs or starts in the realm or in a realm below it, and the message names one such task, or the daemon that it is a task of (see `docs/reference/tasks.md`, "A daemon").
A realm below follows: the Linker resolves its binds, images, networks, devices, tethers and volumes again through the realm above, and refuses a change that leaves one with a bind, an image, a network, a device or a volume that leads nowhere, with a bind of its tethers that gives no path or more than 64 rules of tethers.
The message names that realm.
`docs/realm-contract.md`, "A change of a realm", gives the whole rule.

## One thing taken away

`realm unbind` takes away what its options name, and nothing else.
The names in these commands are examples: give names that the realm or the root holds.

```
bin/sealab realm unbind svc --tether /llm
bin/sealab realm unbind svc --image old --image older
bin/sealab realm unbind --tether /net/example/udp1
```

Each option names a key alone, with no `=SOURCE`: `--bind`, `--image`, `--network`, `--device` or `--tether`.
`--bind` and `--tether` take the left side of a bind, as `realm show` gives it.
With no NAME it acts on the caller's own realm, where it takes only inward names, or on the host on the root.
With several NAMEs, each realm is a call of its own, as for `realm bind`.

A call takes all that it names or nothing, and it refuses a key that the realm does not hold.
It is refused while something uses what it takes: a word that a daemon or a running task names, a tether that a running task has, and a bind while something runs that reaches it.
`unbind` also refuses a served name, which goes with its daemon or its task: remove the daemon, or stop the task.
With a NAME, it also refuses an inward bind whose path still leads to a served name or to a realm.
To take such a bind away, run `realm unbind` with no NAME in a task of that realm that holds `/sys/realm`.
With no NAME, the removal of a name is taken while tasks run.
A removal acts on the next ask: a connection that is open stays until one end closes it.
A realm below that would lose what it holds refuses it, and the message says what to unbind there first; but a name of the root goes also while a realm holds it.
No unbind reaches a held realm, daemon or task: to take away what it holds, retire it first (see `docs/reference/tasks.md`, "A reboot").
So a removal goes from the deepest realm up, and on the host the root is last.

The answer says where a path leads now when a longer bind goes and a shorter one gives it.
It names each daemon whose next task has fewer tethers, or a tether with another text.
No call takes one rule out of a tether: `realm bind --tether` with the new text does that.

A system that is older than this `sealab` has no `unbind`: the command says so, and nothing changes.
`docs/realm-contract.md`, "A removal from a realm", holds the exact rules.

## A realm's inside as a text

The inside of a realm is the volumes that it owns, its inward binds, and the realms directly below it with their daemons.
`sealab realm apply` brings that inside to a text, writes it as one text, and compares a text with it.
It reads `/sys/service/List`, `/sys/realm/List` and `/sys/realm/Show`, so it needs a realm that holds `/sys/service` and `/sys/realm`.
`--print` and `--check` change nothing.
It acts on the realm of the task that runs it, and takes no `--realm`.
The host has no text for its root, so the command there is a misuse.
From above, run it in a task of the realm:

```
bin/sealab realm new blog --bind /sys/service --bind /sys/realm --bind /sys/task --image base
bin/sealab task run --realm blog base -- sealab realm apply --print > blog.json
bin/sealab task run -i --realm blog base -- sealab realm apply --check - < blog.json
bin/sealab task run -i --realm blog base -- sealab realm apply - < blog.json
bin/sealab task run -i --realm blog base -- sealab realm apply --replace - < blog.json
```

A text is one JSON object:

```json
{
  "protocol": "sealab.olix0r.net/realm/v1",
  "volumes": ["index"],
  "bind": {"/find": "./search/find"},
  "realms": {
    "search": {
      "bind": ["/posts/read"],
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
  A side that is a name, with no `/` or `./` first, is refused, and the error gives the path to write.
- `realms` maps the name of each realm directly below to the members of `New` other than `name`, and to `daemons`.
  `daemons` maps the name of each daemon to the members of `NewDaemon` other than `name` and `realm`.
  Its `bind` holds what its maker lends, in a form that `New` takes.
  A right side such as `r/s`, with neither `/` nor `./` first, is refused, and the error gives the path `./r/s`.

A text says nothing of the realm itself, whose names, limits and own daemons belong to the text of the realm above.
It says nothing of the volumes that a realm directly below owns, of its inward names, or of the realms below it.
These are in the text of that realm, which a task of that realm prints.
A realm has no attributes, so `apply` and `--check` refuse a text whose realm has the member `attrs` of an older sealab, and change nothing.

`sealab realm apply --print` writes the live inside as a text, sorted, so that two prints of one inside are the same bytes.
It prints the same text with `--json`.
It writes what the maker gave (see `docs/realm-contract.md`, "What the maker gave").
It writes the `bind` of a stated realm as a list of names, sorted, when each name is lent under itself, and as an object when any is not.
It writes a mount of mode `rw` as `SOURCE:NAME`, and one of mode `ro` as `SOURCE:NAME:ro`.
An inward name with the empty target that no live daemon or task of the realm serves is no part of the text (see `docs/realm-contract.md`, "A daemon").
`--print` names it on standard error, and the exit status stays 0.
A name that only a stopped daemon of the realm serves, and that is no inward name, is no part of the text either, and `--print` does not name it.
A name that a task serves is no part of the text, and `--print` does not name it either.
An image, a network or a device for which `Show` gives no word, and a daemon with no word for its image, are left out and named on standard error, and the exit status is 1.
A daemon that is stopped is in the text and is named on standard error.
The member `tethers` of a stated realm holds each bind of its maker once, so a prefix stays a prefix.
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
The others are the members of a realm or of a daemon: `bind`, `image`, `network`, `device`, `tether`, `mount` (a volume that a realm takes), `env`, `workdir`, `memory_max`, `processes_max`, `cpu_max`, `live_max`, `args`, `devices`, `serve`, `local` and `cron`.
A realm or a daemon that only one side has is one line.
The lines come in a fixed order: the volumes, the inward names and the realms, and in a realm its members and then its daemons, each group by name.
A mount with no mode is `rw`, a schedule is compared with one space between its fields, and the order of `devices` and of `serve` says nothing.
A stopped daemon is no difference.
A realm, a daemon, a volume and an inward name that the text does not state are differences.

With `--json`, `--check` prints one object, `{"differences":[...]}`.
Each entry has `kind` and `status`, and, where they apply, `name`, `realm`, `daemon`, `text` and `live`.

The exit status of `--check` is 0 when the text and the realm agree, 3 when anything differs, 2 for a misuse of the command line, and 1 on an error.

`--check` judges no source of a tether, because it calls no `Bind`.
The text of a tether where a path belongs, such as `out tls to api.example.com:443`, is a difference and no refusal.
An apply of that text names it as a tether that the realm does not hold, and writes nothing.
An apply acts in the realm of a task, so no `Bind` of it gives the root a text, and the Runner checks none.

`sealab realm apply FILE` brings the live inside to the text of `FILE`, or of standard input for `-`.
Before its first write, it checks that the realm holds each path of a right side, image, network, device, tether and volume that the text gives to a stated realm, or that the text makes it, as a volume or an inward name at the top.
It also checks that the realm holds `/sys/volume` to make a volume, and `/sys/task` to make a daemon or, with `--replace`, to replace one.
For this check, `--replace` may replace each stated daemon that is not stopped and that differs, or whose realm needs a `Bind`.
It names each one that is missing, with its place in the text, changes nothing, and exits 1.
The realm holds a path when it holds the path or a path below it, or holds a bind above it that is a set.
A path below an inward name that the text makes is for the Linker to find.
The realm holds the source of a tether when a path of one of its tethers is that source or is below it.

It then makes these calls, once each, in this order (with `--replace`, see below):

1. `/sys/volume/New` for each volume that the realm does not own.
2. `New` for each stated realm that is missing, and `Bind` for each one whose members differ.
3. `NewDaemon` for each stated daemon that is missing.
4. `Bind` for each inward name of the realm that is missing or has another path, one call for each.
5. `Bind` for each stated realm that takes a name that step 4 made.

So two realms can serve names to each other: step 2 makes each without the name, and step 5 adds it.
Without `--replace`, apply makes no new daemon without `cron` in a realm that holds a name whose source step 5 is to change, because its task would block that change; it says so, and the next apply makes the daemon.
A daemon with `cron` waits, so apply makes it.
While that change does not pass, apply does not make the daemon.
So plain apply never makes a source that needs that daemon.
`--replace` makes the daemon.
Step 5 of the first run is refused when the task of the daemon has started by then, and a second run takes the daemon down, changes the source and makes the daemon again.

A stated realm is exact: a bind, a word, a volume, a variable, the working directory or a limit that the text omits goes.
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
Without `--replace`, it also names each daemon whose task starts or runs and each task that runs in that realm; for `--replace`, see "Replacing daemons".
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
- When the Linker refuses the `Bind` of a stated realm in step 2 as `invalid_argument`, apply removes each stated daemon of that realm whose task starts or runs, and each that waits and differs from the text.
  It then makes the same `Bind` again, and makes the daemons from the text.
  A daemon that waits and agrees with the text blocks nothing, and apply leaves it.

In a realm whose `New` or `Bind` stays refused, apply replaces no daemon, also none that differs.
So a name that a stated daemon serves without `local`, and that the text now lends to its realm, is refused as `already_exists`: remove the daemon first.
A realm that needs both is taken down once, and apply removes each daemon at most once in a run.
So the `Bind` of step 5 takes no daemon down: when it is refused, apply reports it, and a second `apply --replace` finishes the change.
A removal ends the daemon's task and removes the daemon's ended tasks and what they printed (see `docs/realm-contract.md`, "A daemon").
A daemon that is stopped is not removed, made or started.
The names that a daemon serves, the inward names that lead to them and the realms that hold them stay, and a call in between answers `unavailable`.
A daemon with `cron` keeps its schedule, and its replacement starts no task; a time that passes between the removal and the making starts none.

Apply removes nothing for a refused `Bind` in these cases, and names what hinders:

- A task runs in the realm that no stated daemon of the realm started, the task of a daemon that the text does not state starts or runs there, or a realm below holds such work.
- `Show` gives no word for the image of a daemon that apply would remove.

Apply cannot tell a `Bind` that work blocks from one that is wrong in another way, such as a `processes_max` below 64, because the Linker refuses both as `invalid_argument`.
In a realm where the task of a stated daemon starts or runs, and no other work does, such a `Bind` takes daemons down, is refused again, and each comes back.

When the `Bind` or the `NewDaemon` of the text is refused after a removal, apply makes the daemon again by the definition that `Show` gave right before the removal, names it on standard error, and counts no change.
When that is refused too, apply says that the daemon is gone, and the next apply makes it when the Linker takes its definition in the text.
When `RemoveDaemon` answers that the stop has not landed (`done: false`), apply makes no `Bind` in that realm, and makes the daemons that it removed by their old definitions.
When a call gets no answer, the message names each daemon that apply removed and did not make again.
Each replaced daemon is one change, such as `daemon search/server: replaced`.

Apply takes no lock.
It reads again right before each `Bind` with `exact`, and a change that another caller makes between that read and the `Bind` can be lost.
With `--replace`, a `Bind` that follows removals is the one that was read before them, and apply reads the daemons of a realm again right before it removes one.
A daemon that another stops between apply's read of it and its removal is removed, and its new daemon is not stopped.
So let one caller at a time apply a text to a realm.

A wrong text is refused before the first call, with the place in the text.
Such are an unknown member, a wrong type, a member given twice, an unknown `protocol`, a mount in the `volumes` at the top, a bare volume name in the `volumes` of a realm, a side of a bind that is a name, with neither `/` nor `./` first, a name in the `volumes` at the top that no volume can have, and a name in an `env` that no variable has.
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
A realm directly below the root that names no `--memory` has a limit of 2 GiB, and one that names no `--processes` has a limit of 512.
A realm with a memory limit has no swap.
A realm `PARENT/NAME`, and a realm made inside a realm, has no limit of its own unless its maker names one: the limit of the realm above binds it.
What a realm below uses counts against each limit above it, so where possible give it lower limits with `--memory` and `--processes` that leave room for other tasks under each ancestor's limits.
A limit above a limit of a realm above has no effect, because the lower one binds.
`--live N` bounds the live realms and tasks in the realm and below it, so that one realm cannot take each place of the host's cap (see `docs/reference/host.md`, "The caps of the Linker").
Each realm below counts, and each daemon, each task that is starting or running, each start in flight, and what a removal or a stop holds until it lands; the realm itself and an ended task that stays do not.
No realm gets a default bound, and the least bound on the path binds.
A new realm, daemon or task that would pass it is refused with `unavailable`.
A bound below what lives now stops nothing.

A task's `/tmp`, `/var/tmp` and `/dev/shm` are each a tmpfs.
Their files are memory, so every byte there counts against the limit.
`/dev/shm` holds at most 64000 KiB.
`--memory` takes a whole number of bytes with an optional `K`, `M`, `G` or `T`, in powers of 1024, and no more than 1 PiB.
`--cpus N` bounds the CPU time of every task in the realm and below it, together, to N cores, such as `4` or `0.5`; the least is 0.01 and the greatest is 1000.
No realm gets a default bound: a realm that names no `--cpus` has none of its own, and a task in a realm with none above it has no bound on CPU.
The least bound on the path binds, and each task's container gets that bound, so a program in the task reads it in its own `cpu.max`.
The bound is a quota, so it holds also while the host is idle, and it needs that the host gives the user the controller `cpu`.
Go since 1.25, the JVM since JDK 10 and Rust's standard library read the quota of their cgroup.
`nproc`, `make -j$(nproc)` and Python's count of cores do not, so a maker tells them by a variable such as `OMP_NUM_THREADS`.
sealab pins no cores: a set of cores divides the host for good and needs the controller `cpuset`, which a host may not give the user.
A unit of the system is in no realm, and no bound of a realm holds it.
`realm bind` takes the same limits, and sets each one that the call gives; it cannot clear one, but `--exact` gives the defaults of `realm new`.
The Linker sets a changed `--memory`, `--processes` or `--cpus` on the realm's slice, and a task that starts after the change has it.
It checks a changed `--live` at the next start.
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
