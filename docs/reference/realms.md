# Realms

A realm is a closed set of resources for work.
It combines services, images, networks, devices, volumes, limits, and tethers.
A maker lends services, images, networks, devices, and volumes by name, and lends a tether by its path or a path prefix.
A realm below gets only what the realm above has (or, for a volume, owns).
The *maker* of a realm is the host, and any task in a realm above it that has `/sys/realm` (see `docs/reference/tasks.md`, "Realms and tasks").
A limit is shared: it applies to all tasks in the realm and in every realm below it together.
For the rules, see the opening and "Lending by name" in `docs/realm-contract.md`.

## A realm's services

A realm reaches a service only through a bind that it has.
A *bind* leads from a path in the realm (its left side) to a right side, along with everything below it.
A *set* is a path that has more paths below it, such as `/sys`, or a realm.
A realm gets binds from its maker and also has binds of its own:

- A *served name*: the bind `/NAME=./NAME` for a name that a daemon or task in the realm serves.
  A daemon is a standing order to run a task (see `docs/reference/tasks.md`, "A daemon" and "A task that serves a name").
- An *inward bind*: a bind that leads down to a name served in the realm or in a realm below, or to a realm below.

The maker binds a path in the new realm to a path that the maker has:

```
bin/sealab realm new daftpunk --bind /s/messages=/main.anthropic --bind /sys/task \
    --image base
bin/sealab realm bind daftpunk --bind /search=/team.search
bin/sealab realm show daftpunk
```

`bin/sealab` is the binary built in `docs/reference/install.md`, "Install".
`/main.anthropic` is a name that the root binds to a daemon, and `/team.search` stands for any path that the maker has.
`--bind LEFT=RIGHT` binds the realm's path `LEFT` to the maker's path `RIGHT`, and `--bind PATH` binds `PATH` under itself.
`RIGHT` is either a path (such as `/s`) or a local path (such as `./svc/bsky`).
A local path leads down by realm names to a name that a daemon or task serves, or to a realm (which is a set).
A local path does not read any bind: `./c` does not lead through a bind of `c`, and returns `invalid_argument` with a message that names the bind and, when one exists, the path to use instead (see `docs/realm-contract.md`, "A realm's services").
A side written as a bare name, without a leading `/` or `./`, is refused; the error gives the path to write (`/a` for `a`, and on the right `./r/s` for `r/s`).
Thus `--bind /bsky=./svc/bsky` lends every name below `svc/bsky`, now and later, while `--bind /bsky/read=./svc/bsky/read` lends one name.
Among a realm's binds, the longest left side that matches a path wins.
Only a set accepts a longer bind below it.
A right side can continue below a server: `--bind /cider=/peers/apple/cider` gives `/cider` the paths below `cider` on the server of `/peers/apple` (see `docs/reference/services.md`, "A name that the root binds").
A realm's own bind cannot be above or below another bind of the realm: a call that creates such a pair returns `already_exists`.
`realm bind` updates binds in a realm that the caller made: it binds an existing left side to the new right side, and adds a left side that the realm does not yet have.
An inward bind behaves differently: without `--exact`, `realm bind` only adds an inward bind and returns `already_exists` if the realm already has that path, even for the same right side.
A running task reaches a new service on its next ask.
An *ask* is a client's request to the Linker for a connection to a path.
A client can reuse one connection for later calls, and those calls reach the same server.
When no realm is named, `realm bind` acts on the caller's own realm and accepts only `--bind /PATH=./REALM/.../NAME2` and `--exact` (see `docs/realm-contract.md`, "A change of a realm").
`realm bind OUTER --bind /PATH=./REALM/.../NAME2` gives `OUTER` an inward bind without running a task inside `OUTER`, resolving the local path in `OUTER`.
If the maker of `OUTER` bound `/PATH` to a local path, the new path is read from the maker instead.
This lets one command bind a name from any depth:

```
bin/sealab realm bind --bind /bsky/read=./svc/bsky/read/api
```

Here, a daemon in `svc/bsky/read` serves `api`.
None of the intermediate realms need a bind, and `realm show` on those realms does not list the bind.
On the host, `realm bind` with no realm named acts on the root (see `docs/reference/services.md`, "A name that the root binds"), and also accepts `--image`, `--network`, `--device`, and `--tether` (see "The words of the root" and "A realm's tethers").
With `--exact` and no realm named, every inward bind that such a command created and that this one omits is removed.
In a realm, that call is refused if a realm below has the bind, or has a path above it that no other bind keeps.
A call that moves or removes a bind is taken also when a path in a realm below then leads to neither a server nor a set: that path answers `unavailable`.
On the host, `--exact` also removes every root word and tether path that the command omits.
Without `--exact`, `realm bind` never removes a bind; use `realm unbind` to remove one (see "One thing taken away").
`realm show` lists each left side, its protocol (or `-` when it states none), and the maker's path that it leads to under `SOURCE`.
It marks any service that does not answer.
A bind that leads to a set, such as `/telemetry`, shows `-` under `SOURCE`; `--json` gives its right side in `given`.
`realm show NAME` also prints `-` for the name of a server that did not answer.
For a bind that continues below a server, when the caller can read the right-side path, `PROTOCOL` shows `no description of PATH` if the server gives neither a description nor a set there.
`realm show NAME...` prints several realms one after another, separated by a blank line.
For a path that does not lead to a service in the realm `sys`, `SOURCE` shows `daemon NAME`, `task ID`, a path, or `nothing serves it now`, and the protocol is what the server states.
A local path, such as `./REALM/.../NAME`, starts at the realm that `realm show` displays and indicates an inward bind of that realm.
A path with a leading `/`, such as `/REALM/.../NAME`, starts at the root: a realm above has the name and lends it down.
Inside a task, a path with a leading `/` starts at the task's own realm.
`realm show NAME --json` marks each of the realm's own binds with `own`.
For the complete rules, see "A realm's services" in `docs/realm-contract.md`.

`sealab realm explain PATH` prints each bind that a path follows, from the realm up, and shows what the path leads to.
With `--realm NAME`, the path belongs to a realm that you made.
The output goes only as far as your own names: at a bind of your maker, it prints `above` and does not name any realm above you.
For a local path that hits a bind, it names that bind and states that a local path does not read binds.

```
bin/sealab realm explain /s/messages --realm daftpunk
```

When a task in `daftpunk` asks for `/s/messages`, the Linker hands its connection to `main.anthropic` under that name, so the service sees its own name.
The task cannot ask for `/main.anthropic`: it does not have that path, so the Linker answers `not_found`.
A realm below it, `daftpunk/helper`, can bind a path from `daftpunk` (such as `--bind /s/messages`) and reach `main.anthropic` through both binds.
The Linker checks each bind when creating it, and rechecks binds for a realm below whenever the realm above changes or a restart restores the realm.
At each ask, the Linker resolves the path one step per realm on the way up.
A bind that leads to nothing answers `unavailable`, and a path that matches no bind answers `not_found`.
A change of a realm can break a bind of a realm below it: such a bind leads to no server and no set, or is below a server.
`sealab service list` in that realm does not list it, and `sealab realm show NAME` and `sealab realm explain PATH --realm NAME` show it to the maker.

A source that the maker does not have returns `not_found`, the same error as a path that does not exist; the command line names the source and lists what the maker has.
To supply a missing source in `PARENT/NAME`, bind that path in `PARENT` from a path that its maker has.
The system's services are `/sys/realm`, `/sys/service`, `/sys/task`, `/sys/version`, and `/sys/volume`, and the telemetry service is at `/sys/telemetry/write` and `/sys/telemetry/read`.
A realm binds them like any other path: under the same path, under another path such as `/t=/sys/task`, or through the set with `--bind /sys` (see `docs/realm-contract.md`, "The system's paths").
The prefix and the spelling of a name give it no meaning: `sealab.task` is a name like any other (`docs/realm-contract.md`, "A record from before").
`/sys/version` reports only the build and platform of the Linker and the Runner, and whether the Runner has a path for `sealab-tether` (see `docs/realm-contract.md`, "The system's services").
You can bind the volume service only together with the realm service: any `New` or `Bind` call whose binds lead to the volume service without the realm service returns `invalid_argument`, regardless of the paths used.
A `Bind` or `unbind` change to a realm can leave a realm below with the volume service but not the realm service: that realm makes volumes for itself, and lends them to no realm.
A realm can have at most 128 binds in total, counting binds from its maker, inward binds, and binds for names served by its daemons and tasks.

A description names a service by the path that the realm has (`docs/realm-contract.md`, "What a realm can learn about names").

A task inspects its own services with `sealab realm show`, which reads `/sys/service/List`; it requires `/sys/service`, not `/sys/realm` or `/sys/task`.
The list has no entry for a broken bind, so `sealab realm show` with no NAME does not print it in a task.
A realm without `/sys/service` still reaches its services, but its tasks cannot list them.
A maker inspects the services of a realm that it made with `sealab realm show NAME`.
Neither command ever reveals a root name that the caller does not already have under that name.

For a realm directly below your own, `sealab realm show NAME --json` includes a `given` member on each entry in `services`, `images`, `networks`, `devices`, `tethers`, and `volumes`, showing what the maker gave in a form accepted by `New` and `Bind`.
For which entries omit `given`, see "What the maker gave" in `docs/realm-contract.md`.

What a left side is bound to changes only on `realm bind`, which binds it to a new right side when no task is running in the realm or any realm below it, or at any time if the path still ends where it did (see "A change of a realm").
What a root name leads to is decided at each ask: it resolves to whichever server its bind reaches at that time.

## The words of the root

The root has words that lead to host images, networks, and devices.
A realm directly below the root takes words from the root, just as a realm further down takes words from the realm above it.
The operator defines root words on the host by running `realm bind` with no realm named:

```
bin/sealab realm bind --image base=localhost/sealab-base:dev \
    --device gpu=nvidia.com/gpu=0
bin/sealab realm show
```

"The words of the images" in `docs/reference/install.md` gives the root the images that it builds, and the examples across these documents use those words.
On the host, `realm show` with no realm named prints the root: each word with its source, each path, its tethers, and the volumes that the host offers.
A name that the root binds has a source of the form `./REALM/.../NAME`, such as `./sys` for `/sys`.

- The allowed sources are described in "A realm's images", "Networks of the host", and "A realm's devices".
- The root can have at most 64 image words, 16 network words, and 16 device words.
- A realm directly below the root cannot take a host source directly: `realm new team --image work=localhost/sealab-work:dev` is refused, and the message gives either the command the operator must run first or the root word that already leads to that source.
- You can add a word at any time.
- `realm bind` with no realm named also gives the root its tethers, using `--tether PATH=TEXT` (see "A realm's tethers").
- You can give a word a new source with `realm bind` and no realm named, and every realm that has the word gets the new source.
  The command is refused if a task is running in a realm at any depth that reaches the word's target through that word, and the message names a blocking task.
  A waiting daemon does not block the command.
- A bind of an image word reads the image of its name, also when the name is the same, and each task of the word runs that build until the next bind of the word.
  So after you build or pull an image, bind its word again, as in `sealab realm bind --image dev=localhost/sealab-dev:dev`.
  A bind of the same name changes no realm's words, so no running task blocks it.
  The bind is refused when the host does not have the image or the image has no layer, and the word keeps its old image.
  A restart of the Linker or of a daemon uses the image of the last bind.
- The Runner gives each image of a word of the root the name `localhost/sealab-bound:ID` of its own, so `podman image prune` and `podman untag` of your names leave it.
  It takes that name away when no word leads to the image; for a full image name that a realm's record held from before the root had words, it does so at the next start of the Linker after no realm holds that name.
  `podman image prune --all` and `podman rmi --force` can still remove it; a task of the word then does not start until the word is bound again.
- `--exact` with no realm named acts on everything the root has: every name, word, and tether path that the command omits is removed.
  For example, `realm bind --exact --bind /PATH=./REALM/.../NAME2` also removes every word and every tether.
  The command is refused without changing anything if any realm has a word that the command omits, or if a realm's tether bind would match nothing.

## A realm's images

An image is not a service, so an image word and a service name can have the same spelling.
A maker gives images with `--image WORD[=SOURCE]` on `realm new` and `realm bind`, which call `/sys/realm/New` and `/sys/realm/Bind` with the member `images`:

```
bin/sealab realm new dev \
    --bind /s/messages=/main.anthropic --bind /sys/task --bind /sys/realm \
    --image agent
bin/sealab realm bind dev --image base
```

`--image WORD` is short for `--image WORD=WORD`.
A task in the realm runs the image by its word: `sealab task run --realm dev agent -- claude 'the task'`, or from inside the realm, `sealab task run agent -- claude 'the task'`.
`task run` accepts only a word from the realm's images: a full image name returns `invalid_argument`, and the message lists the realm's images.
A realm with no images cannot start a new task.
`WORD` has the form of one part of a realm name, so a word contains no `/` and is never a full name.
A realm can have at most 64 images.

`SOURCE` takes one of two forms:

- For the root, a full name such as `localhost/sealab-agent:dev` (see "The words of the root").
  The Linker checks the form of the name during `Bind`, and the Runner reads the image (see "The words of the root").
  A full name has the form `host[:port]/path[:tag][@sha256:DIGEST]`, where the host is `localhost` or contains a dot, so `alpine:latest` returns `invalid_argument`.
  The host does not pull images when starting a task: the operator must load or pull each image first, such as with `podman pull`.
  A bind of a name that the host does not have returns `invalid_argument`.
- For a realm (whether made by the host or by a task), a word that its immediate parent has.
  The immediate parent of a realm directly below the root is the root.
  A task in `dev` runs `realm new build --image helper=agent`, and from the host the command is `realm new dev/build --image helper=agent`.
  A full name is refused with `invalid_argument`, and a word that the parent lacks is refused with `not_found`.

`realm bind --image` adds an image, or binds a word that the realm already has to a new source.
A task already running in the realm can use a new word on its next Run or Spawn.
Without `--exact`, `realm bind` does not remove any image; use `realm unbind --image` to remove one (see "One thing taken away").
`realm bind` requires at least one option (see "A change of a realm").
Binding the same word to the same source changes nothing in a realm below the root (for a word of the root, see "The words of the root"), and binding a word to a different source that leads to the same full name is accepted while tasks are running.
A source with the wrong form returns `invalid_argument`, and a word missing from the immediate parent returns `not_found`.

`sealab realm show` prints the realm's images in a separate table with the columns `IMAGE` and `SOURCE` (including inside a realm, where `SOURCE` is the full name that the word leads to).
`/sys/service/List` returns them in the member `images`.
`task list` prints a task's word, and `task show` prints `WORD=FULL NAME`.
Both commands print only the full name when the task's record has no `word`.
The JSON output of each command gives the full name in `image` and includes `word` when the task's record has one.
The realm's record keeps each image as its maker gave it, and a restart or reboot resolves the sources again (see `docs/reference/tasks.md`, "A reboot").

## A realm's devices

A realm has devices by words, just as it has networks, and a task gets a device only when started with that word.
A maker gives devices with `--device WORD[=SOURCE]` on `realm new` and `realm bind`, in the member `devices`:

```
bin/sealab realm bind --device gpu=nvidia.com/gpu=0
bin/sealab realm new gpu-dev --image base --device gpu
bin/sealab task run --realm gpu-dev --device gpu base -- ls /dev
```

For the root, the source is either a CDI name (`VENDOR/CLASS=NAME`), which requires a CDI specification for the device on the host (`nvidia-ctk cdi generate`), or the path `/dev/kvm`.
Any other path, such as `/dev/sda`, returns `invalid_argument`.
A realm takes a word from the realm above or from the root, and `--device WORD` is short for `--device WORD=WORD`.
To give a task more than one device, pass one `--device` flag for each.

A task with `/dev/kvm` gets the account's own group and every additional group of the account, not only `kvm`.
For what this exposes and what starting such a task requires, see "A realm's devices" in `docs/realm-contract.md`.

A task with a device other than `/dev/kvm` does not have a read-only container root, because starting with a CDI device fails on a read-only root.
Anything the task writes there is stored on the host's disk, does not count against any realm limit, and is removed with the container.
No limit bounds GPU memory: two tasks sharing a GPU can take all of its memory from each other.
For the rules, see "A realm's devices" in `docs/realm-contract.md`.

`realm show`, `task show`, `daemon show`, and `daemon list` display devices in the same way as networks (under `DEVICES` for a task), and pressing `i` in `sealab top` lists the devices for the selected line.

## A realm's tethers

A realm uses *tethers* for network access.
A tether is a path with a text of one or more *rules*, such as `out tls to api.example.com:443`.
A task started without a network gets the realm's tethers, and can reach only what those tethers allow.

| The realm's tethers | The start names a network | The task has |
|---|---|---|
| none | no | no network |
| none | yes | that network |
| one or more | no | the realm's tethers |
| one or more | yes | that network, and not the tethers |

This applies to `task run`, `daemon new`, and any task started from inside another task.
`sealab realm show` lists a realm's tethers under `TETHER`, and `sealab task show` lists the tethers a task started with.
`sealab task output --tether TASK` lists what a task with tethers opened and what was refused.

The root defines the text of each tether.
A `;` separates rules, and a trailing `;` after the last rule is allowed.
Whitespace, including line breaks, is allowed before and after each rule:

```
sealab realm bind --tether /net/cloudflared='
  out udp to region1.v2.argotunnel.com:7844;
  out udp to region2.v2.argotunnel.com:7844;
  out tls to 1.1.1.1:853;
'
```

The root stores each tether text in one canonical form, with `; ` between rules, so whitespace differences do not count as a change.
Reordering rules or adding a rule counts as a change, just like editing the text, and is refused while a task is running in any realm that has the tether.
A realm lends and takes each tether whole, so split a tether if you need to lend part of it separately.
Each realm below takes tethers from the realm above by path (either whole or by prefix) and can rename them:

```
sealab realm bind --tether /providers/anthropic='out tls to api.anthropic.com:443' --tether /providers/openai='out tls to api.openai.com:443'
sealab realm new models --tether /providers
sealab realm new models/claude --tether /llm=/providers/anthropic
```

`models` has both paths.
`models/claude` has `/llm`, with the text of `/providers/anthropic`.
`--tether NAME` is short for `--tether NAME=NAME`.
A prefix also includes tethers added below it later, so `models` automatically gains any tether that the root adds below `/providers`.
`sealab realm show` prints tethers in a table with the columns `TETHER` and `TEXT`, plus `GIVEN` for a realm directly below your own.
The table shows one line per rule, printing the path and `GIVEN` only on the first line of each tether.
A realm can have at most 64 rules across its tethers.
For the rules, see "A realm's tethers" in `docs/realm-contract.md`.

Three consequences follow from the table:

- A realm that has a prefix only to lend it down also gives every tether below that prefix to its own tasks.
  In the example above, a task in `models` reaches both providers.
- A realm that also has a network word gives its tasks another way out, because any task started in the realm can name that word ("Networks of the host").
  To make tethers the only network path, do not lend the realm any network word.
- An `in` rule claims a host port for a single task.
  If a second task in the realm starts while the first is running, the second task fails and its log names the port.
  Put a tether with an `in` rule in a realm that runs a single daemon.

A host needs the program `sealab-tether` to use tethers (see `docs/reference/install.md`, "Tethers").
The root runs `sealab-tether` to check the rules in every text that `Bind` adds or changes, so a `Bind` that adds or changes tethers is refused on a host without `sealab-tether`.
A `Bind` that only removes tethers is still accepted there.

The text of an `in` rule ends with its source after `from`:

- `from host` matches a peer running on the host itself.
- `from PREFIX` matches every address in the prefix except the host's own addresses.
  A private address is allowed only by its prefix.
- `from public` matches every globally reachable address.
  It does not include any private network address.

An `in` rule claims its port on every address of the host.
The host's firewall still decides which packets arrive.
Because the source of a UDP datagram can be forged, the program in the task must authenticate its peer.

### Tethers from the root to a task

This example runs on a host with `sealab-tether` and the base image from `docs/reference/install.md`, "Install":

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

The task prints `example.com reached` and `example.org not reached`.
The `--tether` output lists both names, and `task show` prints `/web` under `TETHER`.
The tether remains in the root; run `realm unbind --tether /providers/example` to remove it (see "One thing taken away").

### A tether of more rules than one

A tunnel to Cloudflare needs to reach more than one destination, and none of those destinations is lent separately.
So one tether contains all of the rules.
This example runs on a host with `sealab-tether` and the base image from `docs/reference/install.md`, "Install":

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

This example runs on a host with `sealab-tether` and the base image from `docs/reference/install.md`, "Install".
The daemon serves TCP port 8080 to addresses in `192.168.1.0/24`:

```
bin/sealab realm bind --image base=localhost/sealab-base:dev
bin/sealab realm bind --tether /serve/web='in tcp 8080 from 192.168.1.0/24'
bin/sealab realm new served --image base --tether /web=/serve/web
bin/sealab daemon new web --realm served base -- python3 -m http.server 8080
bin/sealab daemon show web --realm served
```

`sealab realm remove served` stops the daemon and removes the realm.
The tether `/serve/web` remains in the root, as in the previous example.

## Networks of the host

Tethers are the way to give a task network access ("A realm's tethers").
Use `--network` on hosts that cannot use tethers (such as a host without `nft`) or when tasks need to reach each other over a podman network, which tether rules cannot express.
A task started with a network uses that network instead of the realm's tethers.
Therefore, a realm that has both a network and a tether is not restricted to its tethers by default, because any task started in it can name the network word.

A realm has networks by words, just as it has images, and a task gets one of them when started with that word.
A task started without a network word gets the realm's tethers, or no network if the realm has no tethers.
A maker gives networks with `--network WORD[=SOURCE]` on `realm new` and `realm bind`, in the member `networks`:

```
bin/sealab realm bind --network inet=pasta:--map-guest-addr,none
bin/sealab realm new net-dev --image base --network inet
bin/sealab task run --realm net-dev --network inet base -- python3 -c 'import socket; print(socket.gethostbyname("example.com"))'
```

`--network WORD` is short for `--network WORD=WORD`, where the source is a word from the realm above or from the root.
For the root, the source is one of two kinds:

- `pasta` gives each task a network of its own.
  It accepts comma-separated options after a colon: `--map-guest-addr,none`, `--no-map-gw`, `-4`, `-T,PORT`, `-u,PORT`, and `-U,PORT`.

  `--map-guest-addr,none` blocks access to the host address 169.254.1.2.
  `-T,PORT` lets the task reach that single TCP port on the host's loopback via PORT on the task's own loopback (for example, `pasta:-T,22` for port 22).
  Do not pass `-T,PORT` a port that a task's proxy listens on (`docs/reference/agents.md`, "The proxy"), because `pasta` and the proxy would both claim that TCP port in the task's container.
  `-U,PORT` lets the task reach one UDP port on the host's loopback in the same way.
  `-u,PORT` forwards UDP port PORT on every address of the host to the task, so any machine that reaches the host on that port reaches the task.
  If two tasks start from a source with `-u,PORT`, both run, and which task receives a given datagram is undefined.
  Because a task with that word can take traffic meant for another task, lend such a word only to a realm that runs a single task with it.
- The name of a host podman network created by the operator with `podman network create`.
  Every task on that network can reach every other task on it, regardless of which realms they are in.
  On a network created with `--internal`, tasks cannot reach anything outside the network.

Any other source, such as `host`, `none`, or `container:NAME`, returns `invalid_argument`.

No network source isolates the host, and none grants access to the internet only: a task on `pasta` can reach host addresses such as a VPN interface.
The traffic does not pass through the Linker, and the Linker does not log it.
A realm with both a network and `/sys/task` can run any of its images on that network: the word says what a task is for, and does not restrict any task in the realm.
For the rules and what a task can reach, see "A realm's networks" in `docs/realm-contract.md`.

Starting a task with a network waits until the host has a default route, and the task stays in the `starting` state until then.

`sealab realm show` prints the realm's networks in a table with the columns `NETWORK` and `SOURCE`, and its task table then includes a `NETWORK` column.
A task with a network or tethers gets the host's certificate authorities, unless the host provides none (`docs/reference/images.md`, "The certificates of the host").

`task show`, `daemon show`, and `daemon list` print the word of a task's network, and `sealab top` marks a task with a network in the `NET` column and displays the word when you press `i`.

## A realm's environment

A realm has an environment: variables that every task in the realm receives.
A maker sets them at `realm new` with `--env KEY=VALUE` (repeated as needed), which calls `/sys/realm/New` with the member `env`:

Create the volume `main.gocache` on the host first with `sealab volume new main.gocache`, unless the host already offers it.

```
bin/sealab realm new go-dev --volume main.gocache:gocache --env GOCACHE=/vol/gocache \
    --image work
```

A key follows the same rule as a task's `--env`: letters, digits, and `_`, not starting with a digit.
A value cannot contain a NUL byte.
A realm can have at most 64 variables, totaling at most 32768 bytes across their names and values.
A `New` call over either limit is refused after checking the realm's name and bind count, and before checking any key, service name, or volume.
Every task in the realm gets each variable, including a task that another task in the realm runs without `--realm`; if both set the same key, the task's own `--env` wins.
Realm variables override the image's variables, just as a task's `--env` does.
A realm below inherits none of them: its maker sets its environment explicitly, just as it gives volumes.
Anyone who runs a task in a realm trusts the realm's maker: a variable such as `LD_PRELOAD` or `PATH` changes what the task's program does, and a maker that cannot run a task itself can still set one.
`realm bind --env KEY=VALUE` sets a variable and leaves the others; with `--exact`, the realm keeps only the variables from that call.
The realm's record stores the environment so that it persists across restarts and reboots, and `sealab realm show NAME` prints it in its own table with the columns `VARIABLE` and `VALUE`.
`/sys/service/List` does not include the environment: a task reads its own environment directly.
Environment values are not secrets: other processes of the host user can read them, and the realm's record stores them.
sealab sets `TRACEPARENT` in each task to the trace of the ask or call that started the task (`docs/realm-contract.md`, "What the Linker does").
A maker that puts a trace context in `TRACEPARENT` chooses the trace for every task in the realm.
When the Runner uses `--sealab-image`, sealab also sets `PATH` and `PYTHONPATH`, prepending a sealab directory ahead of the value from the task, realm, or image (`docs/reference/images.md`, "The mount and the variables").
A task with a network or tethers also gets `SSL_CERT_FILE` and `GIT_SSL_CAINFO`, unless the image, realm, or task sets them (`docs/reference/images.md`, "The certificates of the host").
`sealab` and the `sealab` Python module send `TRACEPARENT` from their environment on every ask, keeping a traced program's calls in its trace.
`sealab task show` prints the trace id on the `trace` line.
`git-remote-sealab`, `sealab-proxy`, `sealab top`, and `sealab view` also send `TRACEPARENT` on every connection they ask for.
podman sets `container` and `HOSTNAME`, and both a realm's variables and a task's `--env` override them.

## A realm's working directory

A realm can have a working directory where its tasks start when they do not specify one.
A maker sets it at `realm new` with `--workdir PATH`, which calls `/sys/realm/New` with the member `workdir`:

Create the volume `main.src` on the host first with `sealab volume new main.src`, unless the host already offers it.
The second command creates the directory `ws` in the volume.

```
bin/sealab realm new src-dev --volume main.src:src --workdir /vol/src/ws \
    --image base
bin/sealab task run --realm src-dev --workdir /vol/src base -- mkdir -p ws
```

A task in the realm starts in that working directory when it specifies no `--workdir`, including a task that another task in the realm runs without `--realm`.
A task's own `--workdir` (the `workdir` member of `/sys/task/Spawn`) wins, and applies only to that task: a task it runs without `--realm` does not inherit it.
A realm below inherits no working directory: its maker sets one explicitly, just as it sets the environment.
In a realm with no working directory, a task started without `--workdir` starts in the image's own working directory, such as `/work` for `localhost/sealab-base:dev`.
`realm bind --workdir PATH` replaces the working directory, and `realm bind` without `--workdir` leaves it unchanged; with `--exact`, the realm has the path from that call, or none.
The realm's record stores the working directory, so a task started without `--workdir` after a realm restore still starts in it, and `sealab realm show NAME` prints it on the `workdir` line.
`/sys/service/List` does not include the working directory, just as it omits the environment: a task started without `--workdir` simply starts in it.

The path must be absolute and clean, at most 1024 bytes long, and not below `/tmp`, `/var/tmp`, `/run`, or `/dev`.
It does not need to be in a volume.
sealab never creates a working directory:

- If the directory is missing from the image's root, the task fails when starting with status 126, and standard error prints `Error: workdir "PATH" does not exist on container ID`.
- If a path in a volume is missing or contains a symbolic link, the call returns `invalid_argument` and no task starts.
- If the path contains a symbolic link from the image (such as `/var/run`), the call returns `invalid_argument` and no task starts.

podman creates a missing `WORKDIR` of the image, including inside a writable volume.
Starting a task checks the `WORKDIR` first (`docs/reference/volumes.md`, "An image makes nothing on the host").

A working directory is not a security boundary: a task can change to any directory that it can reach.

## A change of a realm

`realm bind` changes a realm in place using the same options as `realm new`:

```
bin/sealab realm new work-a --bind /sys/task --image base
bin/sealab realm bind work-a --cpus 12
bin/sealab realm bind work-a --exact --bind /sys/task --image base --cpus 12
bin/sealab realm remove work-a
```

Each option updates what it names, and everything else stays as it is.
`realm bind NAME... OPTIONS` applies the same change to each realm in order, making a separate call for each realm.
It is not atomic: if a later realm fails, earlier realms that succeeded keep their changes.
`--exact` takes only one NAME, because it removes everything the options omit.
With `--exact`, the realm matches what `realm new` would create with those same options and defaults, and anything omitted is removed.
An inward bind stays while its path leads to a realm or to a name served by its last realm, or while a realm directly below has it.
The realm keeps its id, its name, its place, the volumes it owns, the realms below it, and its task records.
`realm unbind` removes specific items without stating anything else (see "One thing taken away").
A realm below follows what a name now leads to, because its record stores the source's name and a restart resolves it again.
A task gets `permission_denied` for each change that the lock of a realm with a secret refuses, also when no task runs (`docs/realm-contract.md`, "A secret on a task").
A call that only adds binds, images, networks, devices, or tethers that the realm does not have is accepted at any time.
A call that changes nothing is not an error, except for an inward bind that the realm already has: without `--exact`, that returns `already_exists`.
Adding a bind above or below an existing bind in the realm is an exception, because it changes where a path leads.
That call is refused while a task is running in the realm, or in a realm below that reaches the path.
A call that gives a bind a different source whose path ends at the same server or the same set in the same realm is also accepted at any time.
For example, `realm bind team --bind /s/git=/git/team` moves `/s/git` from `/git.team` while tasks run, when both root names lead to the same daemon.
Rebinding a path in that way is refused while a task is running if a realm above has a longer bind below either the old source or the new source, because that bind routes some paths elsewhere.
A call that gives a word another source leading to the same host image, network, or device is also accepted at any time.
So is a call that gives a tether path another source with the same text.
Changing `--live` is also accepted at any time.
Any other `realm bind` call is refused with `invalid_argument` while a task is running or starting in the realm or in any realm below it, and the message names one such task or its daemon (see `docs/reference/tasks.md`, "A daemon").
Realms below follow the change: the Linker resolves their binds, images, networks, devices, tethers, and volumes again through the realm above, and refuses any change that leaves a realm below with a bind, image, network, device, or volume leading nowhere, with a tether bind matching no path, or with more than 64 tether rules.
The error message names that realm.
For the complete rules, see "A change of a realm" in `docs/realm-contract.md`.

## One thing taken away

`realm unbind` removes what its options name, and nothing else.
The names in these commands are examples: supply names that the realm or the root actually has.

```
bin/sealab realm unbind svc --tether /llm
bin/sealab realm unbind svc --image old --image older
bin/sealab realm unbind --tether /net/example/udp1
```

Each option takes only a key, with no `=SOURCE`: `--bind`, `--image`, `--network`, `--device`, or `--tether`.
`--bind` and `--tether` take the left side of a bind, as shown by `realm show`.
With no NAME, `realm unbind` acts on the caller's own realm (where it removes only inward names), or on the root when run on the host.
With multiple NAMEs, each realm is updated in its own call, just as with `realm bind`.

A call removes everything it names or nothing, and refuses any key that the realm does not have.
It is refused while something uses what it would remove: a word named by a daemon or running task, a tether used by a running task, or a bind while something running can reach it.
`unbind` also refuses a served name, which disappears with its daemon or task: remove the daemon, or stop the task.
With a NAME, `realm unbind` removes an inward bind as it removes a bind of the maker, also when its path still leads to a served name or a realm.
An inward bind with an empty target stays while a daemon or task of that realm serves its name.
With no NAME, removing a name is accepted while tasks are running.
Removing a bind takes effect on the next ask: any open connection stays open until one end closes it.
If unbinding would cause a realm below to lose something it has, the call is refused and the message says what to unbind there first; however, a root name can be unbound even while a realm has it.
A realm below that reaches the removed path through a shorter bind of the realm between them does not stop the call: its bind is then broken, and `realm show NAME` marks it.
Unbinding cannot remove what a held realm, daemon, or task has: retire it first (see `docs/reference/tasks.md`, "A reboot").
Therefore, unbind from the deepest realm upward, and on the host unbind from the root last.

When removing a longer bind uncovers a shorter bind, the output reports where the path now leads.
It also names each daemon whose next task will have fewer tethers or a tether with different text.
No call removes a single rule from a tether; run `realm bind --tether` with the new text instead.

A system older than this `sealab` does not support `unbind`: the command reports this and changes nothing.
For the exact rules, see "A removal from a realm" in `docs/realm-contract.md`.

## A realm's inside as a text

The inside of a realm consists of the volumes it owns, its inward binds, and the realms directly below it along with their daemons.
`sealab realm apply` brings a realm's inside to match a text, exports it as a text, or compares it against a text.
It reads `/sys/service/List`, `/sys/realm/List`, and `/sys/realm/Show`, so the realm must have `/sys/service` and `/sys/realm`.
`--print` and `--check` change nothing.
The command acts on the realm of the task that runs it, and does not accept `--realm`.
The host has no text for its root, so running the command on the host is a misuse.
To run it from above, run it in a task inside the realm:

```
bin/sealab realm new blog --bind /sys/service --bind /sys/realm --bind /sys/task --image base
bin/sealab task run --realm blog base -- sealab realm apply --print > blog.json
bin/sealab task run -i --realm blog base -- sealab realm apply --check - < blog.json
bin/sealab task run -i --realm blog base -- sealab realm apply - < blog.json
bin/sealab task run -i --realm blog base -- sealab realm apply --replace - < blog.json
```

A text is a single JSON object:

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

- `protocol` is the protocol of `/sys/realm`, and every text must include it.
- `volumes` lists the names of the volumes that the realm owns.
- `bind` maps each inward bind of the realm to its local path (`./REALM/.../NAME`).
  A side written as a bare name, without a leading `/` or `./`, is refused, and the error gives the path to write.
- `realms` maps the name of each realm directly below to the members of `New` (other than `name`) and to `daemons`.
  `daemons` maps each daemon name to the members of `NewDaemon` (other than `name` and `realm`).
  A realm's `bind` contains what its maker lends, in a form accepted by `New`.
  A right side such as `r/s`, with neither `/` nor `./` first, is refused, and the error gives the path `./r/s`.

A text does not describe the realm itself: the realm's own names, limits, and daemons belong in the text of the realm above.
It also does not describe the volumes owned by a realm directly below, its inward names, or any realms below it.
Those belong in that lower realm's own text, printed by a task running inside it.
A realm has no attributes, so `apply` and `--check` refuse any text whose realm contains the `attrs` member from an older sealab, and change nothing.

`sealab realm apply --print` writes the live inside as a sorted text, so two prints of the same inside produce identical bytes.
It prints the same text with `--json`.
It writes what the maker gave (see `docs/realm-contract.md`, "What the maker gave").
For a stated realm, it writes `bind` as a sorted list of names when every name is lent under itself, and as an object when any name is renamed.
It writes a `rw` mount as `SOURCE:NAME`, and a `ro` mount as `SOURCE:NAME:ro`.
An inward name with an empty target that no live daemon or task in the realm serves is excluded from the text (see `docs/realm-contract.md`, "A daemon").
`--print` reports it on standard error, and the exit status remains 0.
A name that is not an inward name and is served only by a stopped daemon in the realm is also excluded from the text, and `--print` does not report it.
A name served by a task is excluded from the text as well, and `--print` does not report it.
Any image, network, or device for which `Show` returns no word, and any daemon with no word for its image, is omitted and reported on standard error with exit status 1.
A stopped daemon is included in the text and reported on standard error.
A stated realm's `tethers` member includes each bind from its maker once, keeping prefixes as prefixes.
The text includes the value of each variable.

`sealab realm apply --check FILE` compares the text of `FILE` (or standard input for `-`) with the live inside, and writes each difference on one line:

```
volume cache: missing
inward /find: differs: text "./search/nothing", realm "./search/find"
realm other: not stated
env search DATA_DIR: differs
processes_max search: differs: text 128, realm 64
cron search/nightly: differs: text "0 5 * * *", realm "0 3 * * *"
daemon search/tick: not stated
```

Each line gives the kind, place, and name, followed by `missing` (present only in the text), `differs`, or `not stated` (present only in the realm).
`-` stands for a value that one side omits.
A line for a variable names its key and omits its value.
The kinds `volume`, `inward`, `realm`, and `daemon` represent whole objects.
The remaining kinds represent members of a realm or daemon: `bind`, `image`, `network`, `device`, `tether`, `mount` (a volume that a realm takes), `env`, `workdir`, `memory_max`, `processes_max`, `cpu_max`, `live_max`, `sandbox`, `args`, `devices`, `serve`, `local`, `secrets`, and `cron`.
A realm or daemon present on only one side appears as a single line.
Lines appear in a fixed order: volumes, inward names, and realms, with each realm listing its members and then its daemons, each group sorted by name.
A mount without an explicit mode defaults to `rw`, a schedule is compared with a single space between its fields, and the order of `devices`, `serve` and `secrets` does not matter.
A stopped daemon is not reported as a difference.
Any realm, daemon, volume, or inward name that the text omits is reported as a difference.

With `--json`, `--check` prints a single object: `{"differences":[...]}`.
Each entry has `kind` and `status`, plus `name`, `realm`, `daemon`, `text`, and `live` where applicable.

The exit status of `--check` is 0 when the text and the realm agree, 3 when anything differs, 2 for a command-line misuse, and 1 on an error.

`--check` does not validate tether sources, because it calls no `Bind`.
Putting tether text where a path belongs, such as `out tls to api.example.com:443`, is reported as a difference rather than refused.
Applying that text reports it as a tether that the realm does not have, and writes nothing.
Because apply runs in a task's realm, none of its `Bind` calls gives the root a tether text, so the Runner checks none.

`sealab realm apply FILE` updates the live inside to match the text in `FILE` (or standard input for `-`).
Before its first write, it checks that the realm has every right-side path, image, network, device, tether, and volume that the text gives to a stated realm, or that the text creates it as a top-level volume or inward name.
It also checks that the realm has `/sys/volume` if creating a volume, and `/sys/task` if creating a daemon or (with `--replace`) replacing one.
For this check, `--replace` assumes it may replace every stated daemon that is not stopped and either differs from the text or belongs to a realm needing a `Bind`.
If any required resource or service is missing, apply names each missing item with its place in the text, changes nothing, and exits 1.
The realm counts as having a path when it has that path, has a path below it, or has a bind above it that is a set.
A path below an inward name created by the text is left for the Linker to resolve.
The realm counts as having a tether source when one of its tether paths equals that source or lies below it.

Apply then makes these calls, once each, in order (for `--replace`, see below):

1. `/sys/volume/New` for each volume that the realm does not yet own.
2. `New` for each missing stated realm, and `Bind` for each existing one whose members differ.
3. `NewDaemon` for each missing stated daemon.
4. `Bind` for each inward name of the realm that is missing or has a different path, one call per name.
5. `Bind` for each stated realm that takes a name created in step 4.

This order lets two realms serve names to each other: step 2 creates each realm without the name, and step 5 adds the name.
Without `--replace`, apply does not create a new non-`cron` daemon in a realm that has a name whose source step 5 will change, because the daemon's task would block that change; apply reports this, and the next apply creates the daemon.
A daemon with `cron` waits, so apply creates it.
As long as that step 5 change has not succeeded, apply still does not create the non-`cron` daemon.
Therefore, plain apply never creates a source that depends on that daemon.
`--replace` creates the daemon.
If the daemon's task has started by step 5 of the first run, step 5 is refused, and a second run takes the daemon down, changes the source, and creates the daemon again.

A stated realm is exact: any bind, word, volume, variable, working directory, limit, or `sandbox` omitted by the text is removed.
In that case, `Bind` passes `exact` and sends back each inward name of that realm with its path.
An inward name with an empty target cannot be sent back, and is removed if no daemon or task in the realm serves it and no realm directly below has it.
A `Bind` that removes nothing does not pass `exact`.
Inward names of the caller's realm that the text omits remain untouched.
No call removes a realm, a volume, or an inward name with a target, and no call stops or starts a task or daemon on its own.
Without `--replace`, no call removes or replaces a daemon.

Apply prints one line for each change it made (such as `realm search: made`), followed by any remaining differences in the same format as `--check`.
With `--json`, it prints a single object: `{"changes":[...],"differences":[...]}`.
The exit status is 0 when no differences remain, 3 when differences remain, 2 for a misuse, and 1 on an error.
A second apply of a matching text does not make any write calls.

If the Linker refuses a call, apply reports on standard error what the call was for along with the Linker's message, and continues with the remaining calls.
After a refused change to a stated realm, apply creates no new daemon in that realm.
Without `--replace`, after a refused change to a stated realm, apply also names every daemon whose task is starting or running and every task running in that realm (for `--replace`, see "Replacing daemons").
Because `Bind` reads a local path from the realm it changes whereas a text reads it from the realm of the text, apply can give a stated realm a new local path only in the `New` call that creates the realm.
For an existing realm, apply names the path, skips `Bind` for that realm, and tells you to remove the realm and apply the text again.
A path that leads nowhere yet causes only its own `Bind` to be refused; apply the text again after the text below creates the name.
If a call gets no answer, apply ends with exit status 1 and reports what was made before the failure.
Without `--replace`, apply does not change any daemon: it reports each stated daemon that differs, and mentions `--replace` if the daemon is not stopped.
It also reports any stated daemon that is stopped or waiting after a failed run; neither changes the exit status.
No output line from apply contains the value of a variable.

### Replacing daemons

`sealab realm apply --replace FILE` adds two behaviors, each using `/sys/task/RemoveDaemon` followed by `NewDaemon`.
`--print` and `--check` do not accept `--replace`.

- When a stated daemon differs from the text, apply removes it and recreates it from the text.
  Other work running in the realm or below it does not block this.
- When the Linker refuses a stated realm's `Bind` in step 2 with `invalid_argument`, apply removes every stated daemon in that realm whose task is starting or running, and every waiting stated daemon that differs from the text.
  Apply then retries the same `Bind` and recreates the daemons from the text.
  A waiting daemon that already matches the text blocks nothing, so apply leaves it untouched.

In a realm whose `New` or `Bind` remains refused, apply does not replace any daemon, even one that differs.
Therefore, if a stated daemon serves a name without `local` and the text now lends that name to its realm, the call is refused with `already_exists`; remove the daemon first.
A realm that needs both a `Bind` and daemon replacements is taken down once, and apply removes each daemon at most once per run.
As a result, the step 5 `Bind` never takes a daemon down: if step 5 is refused, apply reports it, and a second `apply --replace` finishes the change.
Removing a daemon ends its running task and deletes its ended tasks along with their output (see `docs/realm-contract.md`, "A daemon").
A stopped daemon is never removed, recreated, or started.
The names that a daemon serves, the inward names leading to them, and the realms that have them all stay intact, and any call in between answers `unavailable`.
A daemon with `cron` keeps its schedule, and replacing it does not start a task; any scheduled time that passes between removing and recreating it does not start a task.

Apply removes nothing for a refused `Bind` in any of these cases, and reports what is blocking it:

- A task is running in the realm that no stated daemon of the realm started, a task of an unstated daemon is starting or running there, or a realm below has any running or starting task or daemon.
- `Show` returns no word for the image of a daemon that apply would remove.
- A daemon that apply would remove has a secret, because only the host can make it again.

Apply does not replace a daemon that has a secret, and it cannot make one, because apply runs in a task.

Apply cannot distinguish a `Bind` blocked by running work from one that is invalid for another reason (such as `processes_max` below 64), because the Linker refuses both with `invalid_argument`.
In a realm where a stated daemon's task is starting or running and no other work is running, such a `Bind` takes those daemons down, is refused again, and then restores each daemon.

If the `Bind` or the text's `NewDaemon` is refused after removing daemons, apply recreates each removed daemon from the definition that `Show` returned just before removal, reports it on standard error, and counts no change.
If recreating the old daemon is refused too, apply reports that the daemon is gone, and the next apply will create it once the Linker accepts its definition in the text.
If `RemoveDaemon` reports that stopping the daemon has not landed (`done: false`), apply skips `Bind` for that realm and recreates the daemons it removed using their old definitions.
If a call gets no answer, the error message names every daemon that apply removed and did not recreate.
Each replaced daemon counts as one change, such as `daemon search/server: replaced`.

Apply does not acquire a lock.
It re-reads the realm just before each `Bind` with `exact`, so a change made by another caller between that read and the `Bind` can be lost.
With `--replace`, a `Bind` retried after removing daemons uses the definition read before those removals, and apply re-reads a realm's daemons just before removing one.
If another caller stops a daemon between apply's read and its removal, apply still removes it, and the replacement daemon is not stopped.
Therefore, allow only one caller at a time to apply a text to a realm.

An invalid text is refused before the first call, with the location in the text.
Errors caught here include an unknown member, a wrong type, a duplicate member, an unknown `protocol`, a mount in top-level `volumes`, a bare volume name in a realm's `volumes`, a side of a bind written as a bare name (with neither `/` nor `./` first), an invalid volume name in top-level `volumes`, and an invalid variable name in `env`.
When a name in `env` is invalid, the refusal omits the name because it can contain a value.
A text over 1 MiB is refused.
The command reads only JSON: it refuses any text whose first non-whitespace byte is not `{`.

## Names, labels, limits and depth

A realm name is required: each part begins with a lowercase letter, followed by lowercase letters, digits, or `-`, up to 63 bytes, and a realm below another is written `PARENT/NAME`.
A task label has the form of a single part.
`realm new` accepts these limits:

```
bin/sealab realm new work-a --memory 256M --processes 256 --cpus 4 --bind /sys/task
```

A limit applies to all tasks in the realm and in every realm below it together, and the minimum for `--processes` is 64.
A realm directly below the root defaults to 2 GiB if `--memory` is omitted, and to 512 if `--processes` is omitted.
A realm with a memory limit has no swap.
A realm named `PARENT/NAME`, or any realm created inside another realm, has no limit of its own unless its maker sets one; the limit of the realm above applies to it.
Everything a lower realm uses counts against every limit above it, so give lower realms smaller `--memory` and `--processes` limits where possible to leave room for other tasks under each ancestor's limits.
Setting a limit higher than an ancestor's limit has no effect, because the lower limit applies.
`--live N` limits the number of live realms and tasks in the realm and below it, preventing one realm from exhausting the host's cap (see `docs/reference/host.md`, "The caps of the Linker").
This count includes every realm below, every daemon, every starting or running task, every task start in flight, and every item kept while removing or stopping until it finishes; the realm itself and ended tasks that remain do not count.
No realm has a default `--live` limit, and the lowest limit along the path applies.
Any new realm, daemon, or task that would exceed the limit is refused with `unavailable`.
Lowering `--live` below the current live count does not stop anything.

A task's `/tmp`, `/var/tmp`, and `/dev/shm` are each backed by tmpfs.
Because their files reside in memory, every byte written there counts against the memory limit.
`/dev/shm` is limited to 64000 KiB.
`--memory` takes an integer number of bytes with an optional `K`, `M`, `G`, or `T` suffix (in powers of 1024), up to 1 PiB.
`--cpus N` limits the combined CPU time of all tasks in the realm and below it to N cores (such as `4` or `0.5`), from a minimum of 0.01 to a maximum of 1000.
No realm has a default CPU limit: a realm that omits `--cpus` has none of its own, and a task in a realm with no CPU limit above it has no CPU limit.
The lowest CPU limit along the path applies, and each task's container receives that limit so programs inside the task can read it from their own `cpu.max`, except in a task under `sandbox`, which the limit binds but which cannot read it there.
This limit is a quota, so it applies even while the host is idle, and it requires the host to grant the user the `cpu` controller.
Go 1.25 and later, the JVM since JDK 10, and Rust's standard library read their control group (cgroup) quota automatically.
`nproc`, `make -j$(nproc)`, and Python's core count do not, so a maker should inform them with an environment variable such as `OMP_NUM_THREADS`.
sealab does not pin CPU cores: pinning cores partitions the host permanently and requires the `cpuset` controller, which a host may not grant to the user.
System units do not belong to any realm, so no realm limit applies to them.
`realm bind` accepts the same limits and updates each one given; it cannot clear a limit, though `--exact` restores the defaults of `realm new`.
The Linker applies a changed `--memory`, `--processes`, or `--cpus` limit to the realm's slice, and any task that starts after the change gets the new limit.
The Linker enforces a changed `--live` limit at the next start.
A task cannot have a limit of its own: its realm's limits apply to it, so run a task that needs a tighter limit in a realm with that limit.
For example, a task in a realm with `--memory 4G` has a 4 GiB limit, and every task has a memory limit above it because every realm directly below the root has one.
If the kernel cannot reclaim enough memory to keep a realm within its limit, it may kill a process in the realm or below it.
If the kernel kills a task's program, the task fails, most often with exit status 137.
Sometimes the kernel also kills another process in the realm, such as the podman process watching the task, causing the task to fail with no exit status.
A task can be at most 16 levels below the root.
No realm can be deeper than 15 levels.
A task at depth 16 cannot run another task without `--realm`, and a task in a realm at depth 15 cannot create a realm.
A realm at any depth can have any path.
Any call that would place a realm or task deeper is refused with `invalid_argument`, as is a daemon whose tasks would exceed that depth.
A realm that a task creates is always one level below the task's own realm, regardless of how deep the task is below that realm: chaining tasks without `--realm` increases task depth, not the depth of realms those tasks create.
`bin/sealab service describe --json /sys/realm/New` prints the input and output schemas, examples, and common errors; for the depth rule, see "The system's services" in `docs/realm-contract.md`.

## A realm under sandbox

`realm new` and `realm bind` take `--sandbox`:

```
bin/sealab realm new scratch --sandbox --image base
bin/sealab task run --realm scratch base -- uname -r
```

Each task in a realm with `--sandbox`, and in each realm below it, runs under `runsc`, the runtime of gVisor.
Each system call of the task goes to gVisor's kernel, a program of the host, and the task does not call the host's kernel directly.
A realm below cannot leave `sandbox`: its own `--sandbox` changes nothing while a realm above has it.
`sealab task run --sandbox` runs one task in this way in a realm that is not under `sandbox` (`docs/reference/tasks.md`, "Realms and tasks").
The way a task runs without `--sandbox` has no name, and it is the default.
A daemon takes no `--sandbox`: its tasks follow its realm.

`sealab realm show` prints the line `sandbox` for a realm that is under it, by itself or by a realm above, and `--json` gives the member `sandbox`.
`realm bind --sandbox` puts a realm under `sandbox`, and `realm bind --exact` without `--sandbox` takes the realm's own member away.
A change of it is refused while a task runs or starts in the realm or below it.
A text of `realm apply` has the member `sandbox`, and `--print` writes it.
The member of a text is the realm's own member, also in a realm that is itself under `sandbox`.
There `--print` writes it for a realm below that has its own, `--check` reports a difference of it, and `apply` changes a realm that differs in it alone.
`sealab realm show NAME --json` of a realm directly below your own gives `sandbox_given` when the realm has its own member.

The host needs `runsc` (`docs/reference/install.md`, "The sandbox").
Without it, `--sandbox` is refused with `unavailable`.

Under `sandbox`:

- The limit on processes that binds a start is at least 128, because gVisor's threads count in it.
  `--sandbox` with a lower limit is refused with `invalid_argument`.
  A task that needs many threads, or a host with many processors, needs a higher limit (`--processes`).
- A file lock does not cross between two tasks on one volume, and not between a task under `sandbox` and one that is not.
  A database that two such tasks share, such as SQLite, is not safe.
- A task has no device: a start that names one is refused, and `/dev/kvm` does not open.
- A task receives a descriptor over a unix socket, and cannot send one.
- A task uses gVisor's own network stack, with a tether, with a network word, and with neither.
  With neither, it has a loopback interface, `lo`, and no other interface.
  Under `sandbox`, a UDP datagram that a tether refuses gets no answer and no error, and the tether writes its fact.
  The tether bounds the rate of these facts (`tether/docs/reference.md`, "The facts").
  Without `sandbox`, the send of such a datagram succeeds too, and a socket with a fixed peer reads the tether's ICMP error at a later call, when the tether sends one (`tether/docs/reference.md`, "UDP").
- A task has no UDP segmentation offload: a `sendmsg` that asks for `UDP_SEGMENT` gets `EINVAL`, and `getsockopt` of it gets `ENOPROTOOPT`.
  curl's HTTP/3, whose default post-quantum ClientHello takes two packets, fails in this way, and works with a ClientHello of one packet (`--curves X25519`); cloudflared's QUIC library sent through a tether without this error.
- A task reads the kernel release `4.19.0-gvisor`.
- Work that is dense in system calls is slower, and a task's memory and processor time count the processes of the sandbox too.

`docs/realm-contract.md`, "A realm under `sandbox`", states the rule.
