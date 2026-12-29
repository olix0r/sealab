# A bridge

A bridge joins a realm of one host to a realm of another host, so that a task of one host calls a service of the other by a path, as it calls any service.
It is the program `sealab-bridge`, which runs as a daemon of a realm on each host, and the two programs hold one link between them, over iroh.
Each program holds a secret key and names the public key of the other: it admits and dials that key alone.
It copies bytes between a unix socket and a stream of the link.
It reads HTTP only for a connection of `--serve` ("The protocol connect/v1").
The host that lends decides what the other host reaches by the binds of the realm of its bridge, and by nothing else.

The source is in `bridge/`, and `docs/reference/building.md`, "The bridge", says how to build it.

## Join two hosts

The example joins the hosts `apple` and `us`.
`apple` lends its service `cider`, and a task of `us` calls `/peers/apple/cider/Press`.
`apple` accepts on the UDP port 47842, and `us` dials it.
Each host has a volume `bridge`, which holds the static binary `sealab-bridge` and gets the key file.
The binary runs in the image `base`.

`bridge/try.sh` runs these commands between two realms of one host, which stand for the two hosts, and prints `PASS`.
It lends a directory of a volume that its realm holds, and makes no volume.

### The volume

On each host, the root makes the volume `bridge`:

```
sealab volume new bridge
```

The first task that mounts the volume owns its files.
That task is the one that copies the static binary into it ("The peer realms and the keys"), and the bridge runs as the same user, so it can make its key file there.
A directory of the host, with `--dir`, does not serve here as `mkdir` makes it: the image `base` runs as a user that is not the host's, and that user cannot write there.
The volume holds the secret key, so lend it to the realm of the bridge alone.

### The tethers

On `apple`, the root gets a tether that admits datagrams from `us` on the UDP port:

```
sealab realm bind --tether /net/bridge='in udp 47842 from ADDRESS-OF-US'
```

On `us`, the root gets a tether that sends to the port of `apple`:

```
sealab realm bind --tether /net/bridge='out udp to ADDRESS-OF-APPLE:47842'
```

Each address is an IP address, and `ADDRESS-OF-US` is the one that `apple` sees.
A `from` with one address refuses a peer whose address changes: give a prefix then, or `from public`.
Each tether lets its task reach or hear that one place, and no other (`docs/reference/realms.md`, "A realm's tethers").
A host that makes no tether, such as one that lacks `nft`, gives its bridge a network (`docs/reference/realms.md`, "Networks of the host").
A firewall of `apple` must admit the UDP port 47842 from `us`.
NixOS has a firewall by default, and this option opens the port:

```
networking.firewall.allowedUDPPorts = [ 47842 ];
```

An `in` rule claims its port for one task: a second task that has the tether fails to start while the bridge runs.
So give the tether to one realm, which runs the daemon of the bridge alone.

### The peer realms and the keys

Each host makes one realm for the other host.
On `apple`, the realm `us` holds what `apple` lends, and nothing else:

```
sealab realm new us --bind /apple/cider=/cider --image base --tether /net/bridge --volume bridge:bridge
sealab task run -i --realm us base -- sh -c 'cat > /vol/bridge/sealab-bridge && chmod 755 /vol/bridge/sealab-bridge' < sealab-bridge
sealab task run --realm us base -- /vol/bridge/sealab-bridge key --key /vol/bridge/apple.key
```

The Linker of `apple` receives each call under the name that the bridge serves on `us`, which is `apple` here.
So the realm binds each service that it lends under that prefix: `/apple/cider`.

On `us`, the realm `peers` holds the bridge:

```
sealab realm new peers --image base --tether /net/bridge --volume bridge:bridge
sealab task run -i --realm peers base -- sh -c 'cat > /vol/bridge/sealab-bridge && chmod 755 /vol/bridge/sealab-bridge' < sealab-bridge
sealab task run --realm peers base -- /vol/bridge/sealab-bridge key --key /vol/bridge/us.key
```

`sealab-bridge key` makes the key file, with mode 0600, when it is missing, and prints the public key.
Each operator gives the public key to the other.
The public key is no secret.

### The two daemons

On `apple`, the bridge connects each stream of the peer to the socket of its own task:

```
sealab daemon new bridge --realm us base -- \
  /vol/bridge/sealab-bridge --key /vol/bridge/apple.key --peer KEY-OF-US \
  --connect /run/sealab/sealab.sock --port 47842
```

On `us`, the bridge serves the name `apple` and dials, and the root binds the realm of the bridge:

```
sealab daemon new apple --realm peers --serve apple --local base -- \
  /vol/bridge/sealab-bridge --key /vol/bridge/us.key --peer KEY-OF-APPLE \
  --listen /run/sealab/serve/apple.sock --peer-addr ADDRESS-OF-APPLE:47842
sealab realm bind --bind /peers=./peers
```

`ADDRESS-OF-APPLE` is an IP address: the bridge resolves no name.
With `--local`, the realm `peers` gets no bind of `apple`, so only the path `/peers/apple` of the root leads to the bridge.
The root lends `/peers`, the path of one peer, `/peers/apple`, or a path below a peer, to a realm as it lends any path.

The borrowing host binds a short name for a path that it borrows:

```
sealab realm bind --bind /cider=./peers/apple/cider
```

It also lends one borrowed service to a realm without the others:

```
sealab realm new press --bind /cider=/peers/apple/cider --image base
```

### The first call

In a task that holds `/peers`:

```
sealab service call /peers/apple/cider/Press '{"apples": 3}'
```

The call reaches the daemon `apple`, crosses the link, and arrives at the Linker of `apple` as a call of `/apple/cider/Press` by the task of the daemon `bridge`.

A harness reaches a model that a peer lends by a bind of the model, or by its path below the peer.
The variable of the proxy names the path (`docs/reference/agents.md`, "The proxy"), in the `--env` of the realm or of the task:

```
sealab realm new borrow --bind /model/anthropic=/peers/apple/model --image agent --env SEALAB_PROXY_ANTHROPIC_SERVICE=/model/anthropic
sealab task run --realm borrow agent -- claude -p 'TASK'
```

Here `apple` lends a service of the protocol `anthropic.com/messages/v1` as `/apple/model`.

### Read each other's version

This walk needs no login and no model.
Each side lends `/sys/version` to the realm of its peer, and reads the version of the other host.
"Join two hosts" serves one direction, so make the two daemons again, each with both `--listen` and `--connect`.

On `apple`, the bridge also serves the name `us`, which the root binds below `/peers`:

```
sealab daemon remove bridge --realm us
sealab daemon new bridge --realm us --serve us --local base -- \
  /vol/bridge/sealab-bridge --key /vol/bridge/apple.key --peer KEY-OF-US \
  --connect /run/sealab/sealab.sock --listen /run/sealab/serve/us.sock --port 47842
sealab realm bind --bind /peers/us=./us/us
sealab realm bind us --bind /apple/version=/sys/version
```

On `us`, the bridge also connects to the socket of its own task, so `apple` can call what the realm `peers` holds:

```
sealab daemon remove apple --realm peers
sealab daemon new apple --realm peers --serve apple --local base -- \
  /vol/bridge/sealab-bridge --key /vol/bridge/us.key --peer KEY-OF-APPLE \
  --listen /run/sealab/serve/apple.sock --connect /run/sealab/sealab.sock \
  --peer-addr ADDRESS-OF-APPLE:47842
sealab realm bind peers --bind /us/version=/sys/version
```

Then `us` reads the version of `apple`:

```
sealab service call /peers/apple/version/Get
```

And `apple` reads the version of `us`:

```
sealab service call /peers/us/version/Get
```

Each prints one object with the build of the Linker of the other host: `version`, `commit`, `date`, `modified`, `platform` and `built_by`, then `runner` with the same of its Runner, and `tethers`.
The answer tells the other host which build runs here, and so which faults of older builds it may have.
A maker who does not want that lends nothing.

### The tokens of a borrowed model

The Linker of `apple` puts the tokens of a call on its own span, and gives the same facts to its caller, the bridge (`docs/realm-contract.md`, "What the Linker does").
The bridge copies them to `us`.
It needs no telemetry service on `apple`: with none, `apple` makes no span and still passes the facts.
The same holds when a daemon or a task serves the lent model on `apple`.
The Linker of `us` reads the facts of its bridge, as of every server that a caller reaches by a bind.
The holder of the key of `apple` then states the numbers and the model of each call that it answers, true or not.
So whoever binds a name of a peer trusts the peer with the cost of those calls.
The numbers of the telemetry of `apple` do not depend on the peer.

When the two ends of a bridge are on one host, the Linker makes two spans of each call of the borrowed model, and each holds the facts.
One span is at the path of the task that calls the borrowed model, and one is at the path of the task of the lending bridge.
Each realm that holds both of these tasks, in it or below it, counts the call twice.
The root holds every task, so the sums of the whole host hold the call twice.
On one host, bind the model to the borrowing realm and use no bridge.
Where a bridge must stay, put the lending bridge in a realm directly below the root that holds no borrower: then only the sums of the whole host hold the call twice.

### Run work on another host

Here the two hosts join as in "Join two hosts", and the bridge of the borrowing host serves the name `far` in the place of `apple`.
The lending realm binds `/far/sys/realm=/sys/realm` and `/far/sys/task=/sys/task`:

```
sealab realm bind us --bind /far/sys/realm=/sys/realm --bind /far/sys/task=/sys/task
```

The borrowing realm binds `/sys/realm` and `/sys/task` below the peer:

```
sealab realm new work --bind /sys/realm=/peers/far/sys/realm --bind /sys/task=/peers/far/sys/task --image base
```

The command line then works there: a task of `work` runs `sealab realm new` and `sealab task run`, and they act on the lending host.

Whoever holds the key of the peer then runs programs on this host, within that realm.
Give that realm the images, volumes and limits that the other host may use, and no more.

A task that starts in `us` itself gets the tether of the bridge, and fails while the bridge holds the port.
So the other host runs each task with `--realm`, in a realm that it makes below `us`.

When the link drops, an attached `sealab task run` ends with `unavailable`, and the lending Linker stops its task.
A detached task runs on.

## See what a bridge lends

The view of the realm of a bridge shows the two sides of the link (`docs/reference/views.md`, "The view of a realm and of the root").
After "Join two hosts", run it on `us` for the realm `peers`, and on `apple` for the realm `us`:

```
sealab view realm peers
sealab view realm us
```

`reaches` names what the realm holds, which is the most that a program in it can lend.
`serves` names what its daemons serve: on `us`, `./apple`, which opens as the set of what `apple` lends, and `held by` names the realms of `us` that have a path to it.

`reaches` is a bound and not a record of use: the holder of the key may call all of it.
A bridge with no `--connect` lends none of it.
On `apple`, the bridge has `--connect`, so the host `us` may call all that the `reaches` of the realm `us` names.

## The image of a bridge

The image `localhost/sealab-bridge:dev` holds one file, the static binary `/sealab-bridge`, which is its entry point.
With that image under a word of the root, no task copies the binary into the volume, and the command of a task or of a daemon is the flags of the program.

`images/bridge/Containerfile` builds the image from a directory that holds the binary, and the package `bridge-image` of the flake builds it too (`docs/reference/building.md`, "A build with Nix").
The root gets a word for it:

```
sealab realm bind --image bridge-image=localhost/sealab-bridge:dev
```

An install with Nix states the word in its description, as it states any image (`docs/reference/install.md`, "Install with Nix"), and loads the image at the switch:

```
services.sealab.images.bridge-image = sealab.packages.${pkgs.stdenv.hostPlatform.system}.bridge-image;
```

No module starts a bridge, and none names a relay.

The commands are those of "Join two hosts", with two changes.
Each `realm new` has `--image bridge-image` in the place of `--image base`, and no task copies the binary.
Each command of a task or of a daemon has `bridge-image --` in the place of `base -- /vol/bridge/sealab-bridge`.

The program runs as the user 1000 of its container, as a task of `base` does, and not as the root: it takes datagrams from any sender.

`nix/nixos-test.nix` joins its two machines with this image, over networks of the hosts (`docs/reference/realms.md`, "Networks of the host"): a task of one machine calls a service of the other.

## What the far side sees

A service of `apple` sees one caller for every call of the other host: the task of the daemon `bridge` in the realm `us`.
Its `Sealab-Realm` names that realm, that daemon and that task, by ids.
It does not learn which task of `us` made the call.
The calls count against the limits of the realm `us`, and against the Linker's bounds on the calls of one realm.

## What `sealab service list` shows

`sealab service list` shows the name of a bridge as `a set`, and `sealab service describe` of the name lists what the other host lends.
`sealab service describe` of a path below the name gives that path's description, or its set.
The Linker of `us` asks the bridge with `GET /apple`, and `apple` answers with the listing of a set, because `/apple` is the set of the names that it lends.
The Linker of `us` states the `service` of each entry of that listing as the caller's own path ("A set from a server" in `docs/realm-contract.md`).

A name that `apple` lends directly below `/apple` can be any part of a path, such as one with a `-`: the listing of `us` has it, and a call of its path reaches `apple`.
The listing states what the other host says that it holds, and nothing about trust.

## What the holder of the peer key can do

On the host that lends, the holder of the key of `us` calls each path that the realm `us` holds, as often as that realm's limits allow.
The bridge checks only the form of the path of a connection of `--serve`, and grants nothing by a path: the realm is the wall.
So give that realm only what the other host may use, and never `/sys/realm` or `/sys/task` unless those are the lending.
A path that the realm does not hold answers `not_found`.

On the host that borrows, the holder of the key of `apple` answers each call of `/peers/apple`, with any answer.
A bridge with `--connect` gives its peer the calls of that socket, and a bridge without it gives none.

With `--relay` or `--lookup`, the peer also learns addresses of the host ("What leaves the host").
A third key gets no stream: the bridge closes its connection after the handshake, which proves the key, and before it reads a byte of a stream.

## End a lending

On `apple`, `sealab daemon stop bridge --realm us` ends the link until `sealab daemon start bridge --realm us`.
`sealab realm remove us` ends the lending, with the realm and its daemon.
On `us`, the same commands for the daemon `apple` and the realm `peers` end the borrowing.
While the link is down, a call of a path below `/peers/apple` answers `unavailable`, with the reason that the bridge of `us` gives.
To lend less, remove the realm and make it again with fewer binds.

## The program

```
sealab-bridge key --key FILE
sealab-bridge --key FILE --peer KEY [--listen SOCKET] [--serve SOCKET]
              [--connect SOCKET] [--port PORT] [--addr IP]
              [--peer-addr IP:PORT] [--relay URL] [--lookup]
```

- `--key FILE` names the secret key.
  The program makes the file at its first start, with mode 0600, and refuses a file that the group or others can use.
  It writes the file under another name and renames it into place, so a stop at any moment leaves the whole key or no key file.
  It refuses a file that holds no key, such as an empty file, with a message that names the file.
- `--peer KEY` names the one public key that the program admits and dials.
- `--listen SOCKET` listens on the unix socket and copies each connection to a new stream.
  The socket has mode 0666, which a served name needs (`docs/realm-contract.md`, "A call into a served name"), and the program makes it under another name and renames it into place.
- `--serve SOCKET` takes the deliveries of `sealab.olix0r.net/connect/v1` ("The protocol connect/v1").
- `--connect SOCKET` copies each stream of the peer's `--listen` to a new connection of the unix socket.
  For a connection of the peer's `--serve`, it asks the Linker at the socket for the rest of the name ("The protocol connect/v1").
- `--port PORT` and `--addr IP` name the local UDP socket.
  The default is a port that the system picks, on `0.0.0.0`.
- `--peer-addr IP:PORT` names where the peer accepts.
  A peer with an IPv6 address needs an IPv6 `--addr`, such as `::`, because the program refuses a mix of the two.

The program needs at least one of `--listen`, `--serve` and `--connect`.
One process may take all three, and one link carries both directions.
One link carries at least 256 calls of `--listen` or connections of `--serve` at once in each direction, and 256 is the number of calls that the Linker lets into one served name at once.
A call of `--listen` above the limit of the link waits, with no answer, until enough others end.
A connection of `--serve` above the limit waits until enough others end or its Linker ends the delivery, which `connect/v1` has it do after 30 seconds.
A program with `--peer-addr`, `--relay` or `--lookup` dials, and any program accepts its peer.
When both programs dial, they hold two connections, and a new call goes to the newest connection that is open.

A link ends after 5 seconds with nothing from the peer, and each end sends a keep-alive each second.
A program that dials waits 1 second after a link ends or a dial fails, and dials again.
It doubles the wait each time, to at most 30 seconds, until a link stays up for 30 seconds.
With no link, a caller of `--listen` gets at once an answer of HTTP with the status 503 and the sealab error `unavailable`, which states the reason.
This is the one place where `--listen` writes HTTP.
With no link, a delivery of `--serve` gets the refusal `unavailable` with the reason.
A call in flight fails when its link ends.

The log has one line for a link that comes up, with its path, `direct` with the address or `relay` with the URL; one line for a link that goes down, with the reason; and one line for the first refused key.
After that line, the refused keys have at most one line each minute, which names one key and counts the other refusals since the last such line.
It has no line for a call.
A failure that repeats, such as a dial that fails, has one line until the failure changes.
A line holds a space in place of each control character, so a reason that the peer gives starts no line of its own.

### The protocol connect/v1

No Linker of this version of sealab speaks `sealab.olix0r.net/connect/v1`, so no join of two hosts uses `--serve` yet.

On the host that borrows, `--serve SOCKET` makes the program a server of the protocol.
It binds the socket, of the type `SOCK_SEQPACKET`, with mode 0666, and takes one delivery for each connection of a client.
It sends the rest of the name, the caller, the trace and the client's bytes to the peer, and answers with what the peer answers.

On the host that lends, `--connect SOCKET` also takes these connections.
The program asks the Linker at the socket for the rest of the name, so the lending realm binds each service with no prefix for the peer: `/cider`, not `/apple/cider`.
The ask carries the trace, and the caller of the other host in `Sealab-Caller-Label`, which grants nothing.
For an empty rest, and for a rest that names a set, the program reads the set from `/sys/service` of its realm and answers `GET /` with it.
A realm that does not hold `/sys/service` gives no set.

The link carries one stream for each connection.
With `--listen`, a stream holds the bytes of the connection and nothing else.
With `--serve`, the stream starts with the byte 1, then the rest, the caller, the trace and the bytes that the Linker had read, and the peer's answer comes before the server's bytes.
The peer tells the two apart by that first byte, which starts no request of HTTP.

### What leaves the host

With neither `--relay` nor `--lookup`, the program uses no relay, no lookup service, no port mapping and no DNS.
The program owns its UDP socket, and sends through it to two kinds of address alone: the address of `--peer-addr`, and an address that a datagram came from.
So it answers a third key that calls it until the handshake has proven the key, and it sends nothing to an address that a key names.
It tells the peer no address of the host.

With `--relay` or `--lookup`, iroh owns the UDP socket, so that it finds a direct path beside the relay.
iroh has no setting that stops two more things.
Each end tells the other the addresses of its UDP socket: with the default `--addr`, each IPv4 address of an interface of the task with the port, and in a task those are addresses of the host.
Each end then sends UDP probes to the addresses that the other end named.
The accepting end may tell these addresses to a third key too, and may send UDP probes to addresses that the third key names, between the end of the handshake and the close.
`--addr IP` binds the socket to one address, and the program then names that address alone.
When that address is the one that the peer already sends to, the peer learns nothing new and probes nothing else.

- `--relay URL` uses the relay at the URL, which both ends name.
  The relay learns both public keys and the addresses of both hosts, and carries the link while no direct path stands.
- `--lookup` publishes the public key with the URL of the relay of `--relay` and the addresses of the UDP socket to the lookup service of n0, the makers of iroh, and asks it for the addresses of the peer.

With either option, the program resolves names with the DNS of its task and with no other resolver.
The tether of the bridge then needs a rule for each place that the option uses, and `sealab task output --tether TASK` names each refusal.

### What a sender with no key can do

Whoever reaches the UDP port sends datagrams to it, and needs no key for that.
A key that is not the peer's gets no stream, and its refusals write at most one line each minute to the log.

With neither `--relay` nor `--lookup`, iroh keeps a record for each address that a datagram came from, and frees none while the program runs.
iroh gives the program no call that frees a record, and none that bounds their number.
So a sender that forges its source addresses grows the memory of the program, by about 230 bytes for each address.
The bound is the memory limit of the realm of the bridge, which is 2 GiB for a realm directly below the root that names no `--memory` (`docs/reference/realms.md`, "Names, labels, limits and depth").
At that limit the kernel can kill the program, and the daemon then starts it again, with no record.
