# A bridge

A bridge joins a realm on one host to a realm on another host.
A task on one host can then call a service on the other by a path, just as it calls any service.
The bridge is the program `sealab-bridge`, which runs as a daemon in a realm on each host.
The two programs maintain one link between them over iroh.
Each program has a secret key and specifies the other's public key.
It accepts and dials only that key.
The bridge speaks `sealab.olix0r.net/connect/v1` (`docs/reference/connect.md`): on the borrowing host, it is a server, and on the lending host, it is a client of the Linker ("The protocol connect/v1").
Both hosts need versions of `sealab-bridge` and sealab that speak this protocol.
Versions up to v0.1.0-rc.4 do not speak it.
The lending host decides what the other host can reach by the binds in its bridge's realm, and by nothing else.

The source is in `bridge/`, and `docs/reference/building.md` ("The bridge") explains how to build it.

## Join two hosts

This example joins the hosts `apple` and `us`.
On `apple`, `us` is also the realm that lends to the host `us`.
In "Read each other's version", `us` is also a name that `apple` serves.
`apple` lends its service `cider`, and a task on `us` calls `/peers/apple/cider/Press`.
`apple` accepts connections on UDP port 47842, and `us` dials that port.
Each host has a volume `bridge`, which contains the static binary `sealab-bridge` and stores the key file.
The binary runs in the image `base`.

`bridge/try.sh` runs these commands between two realms on one host, standing in for the two hosts, and prints `PASS`.
The script takes one argument, and the realm that runs it needs two tethers; see the top of the script for details.
The script lends a directory from a volume in its realm, and does not create a volume.

### The volume

On each host, create the volume `bridge` in the root:

```
sealab volume new bridge
```

The first task that mounts the volume owns its files.
That first task copies the static binary into the volume ("The peer realms and the keys").
The bridge runs as the same user as that task, so it can create its key file in the volume.
A host directory, with `--dir`, does not work as `mkdir` creates it: the image `base` runs as a different user from the host user, and that user cannot write to the directory.
Because the volume contains the secret key, lend it only to the bridge's realm.

### The tethers

On `apple`, bind a tether in the root that accepts datagrams from `us` on the UDP port:

```
sealab realm bind --tether /net/bridge='in udp 47842 from ADDRESS-OF-US'
```

On `us`, bind a tether in the root that sends datagrams to `apple`'s port:

```
sealab realm bind --tether /net/bridge='out udp to ADDRESS-OF-APPLE:47842'
```

Each address is an IP address, and `ADDRESS-OF-US` is the address that `apple` sees.
A `from` clause with a single address rejects a peer whose address changes: specify a prefix instead, or use `from public`.
Each tether lets its task send to or receive from only that one place (`docs/reference/realms.md`, "A realm's tethers").
A host that does not create tethers, such as one without `nft`, gives its bridge a network (`docs/reference/realms.md`, "Networks of the host").
Any firewall on `apple` must allow UDP port 47842 from `us`.
NixOS enables a firewall by default; this option opens the port:

```
networking.firewall.allowedUDPPorts = [ 47842 ];
```

An `in` rule reserves its port for one task, so a second task with that tether fails to start while the bridge runs.
Give the tether to a single realm that runs only the bridge daemon.

### The peer realms and the keys

Create one realm on each host for the other host.
On `apple`, the realm `us` contains only what `apple` lends:

```
sealab realm new us --bind /cider=/cider --image base --tether /net/bridge --volume bridge:bridge
sealab task run -i --realm us base -- sh -c 'cat > /vol/bridge/sealab-bridge && chmod 755 /vol/bridge/sealab-bridge' < sealab-bridge
sealab task run --realm us base -- /vol/bridge/sealab-bridge key --key /vol/bridge/apple.key
```

The realm binds each lent service at the path the other host uses below the bridge: `/peers/apple/cider` on `us` corresponds to `/cider` in this realm.

On `us`, create the realm `peers` for the bridge:

```
sealab realm new peers --image base --tether /net/bridge --volume bridge:bridge
sealab task run -i --realm peers base -- sh -c 'cat > /vol/bridge/sealab-bridge && chmod 755 /vol/bridge/sealab-bridge' < sealab-bridge
sealab task run --realm peers base -- /vol/bridge/sealab-bridge key --key /vol/bridge/us.key
```

`sealab-bridge key` creates the key file with mode 0600 if it is missing, and prints the public key.
Each operator shares their public key with the other.
The public key is not secret.

### The two daemons

On `apple`, the bridge asks the Linker through its own task socket for each peer connection:

```
sealab daemon new bridge --realm us base -- \
  /vol/bridge/sealab-bridge --key /vol/bridge/apple.key --peer KEY-OF-US \
  --connect /run/sealab/sealab.sock --port 47842
```

On `us`, the bridge serves the name `apple` and dials out, and the root binds the bridge's realm:

```
sealab daemon new apple --realm peers --serve apple --local base -- \
  /vol/bridge/sealab-bridge --key /vol/bridge/us.key --peer KEY-OF-APPLE \
  --serve /run/sealab/serve/apple.sock --peer-addr ADDRESS-OF-APPLE:47842
sealab realm bind --bind /peers=./peers
```

`ADDRESS-OF-APPLE` is an IP address because the bridge does not resolve hostnames.
With `--local`, the realm `peers` does not receive a bind for `apple`, so only `/peers/apple` in the root leads to the bridge.
The root can lend `/peers`, a single peer's path (`/peers/apple`), or a path below a peer to a realm, just as it lends any path.

On the borrowing host, you can bind a short name for a borrowed path:

```
sealab realm bind --bind /cider=./peers/apple/cider
```

You can also lend one borrowed service to a realm without lending the others:

```
sealab realm new press --bind /cider=/peers/apple/cider --image base
```

### The first call

On the host `us`, or in a task within a realm that has `/peers`:

```
sealab service call /peers/apple/cider/Press '{"apples": 3}'
```

The connection reaches the daemon `apple` and crosses the link.
The bridge on `apple` asks its Linker for `/cider` as the task of the daemon `bridge`, and the `Press` call goes over that connection.

A harness reaches a lent model either through a bind for the model or through its path below the peer.
Specify the path in the proxy's environment variable (`docs/reference/agents.md`, "The proxy") using `--env` on the realm or the task:

```
sealab realm new borrow --bind /s/messages=/peers/apple/s/messages --image agent --env SEALAB_PROXY_ANTHROPIC_SERVICE=/s/messages
sealab task run --realm borrow agent -- claude -p 'TASK'
```

Here `apple` lends a service with the protocol `anthropic.com/messages/v1` as `/s/messages`.

### Read each other's version

This walkthrough does not need a login or a model.
Each side lends `/sys/version` to its peer's realm and reads the other host's version.
"Join two hosts" serves one direction, so recreate both daemons with both `--serve` and `--connect`.

On `apple`, the bridge also serves the name `us`, which the root binds below `/peers`:

```
sealab daemon remove bridge --realm us
sealab daemon new bridge --realm us --serve us --local base -- \
  /vol/bridge/sealab-bridge --key /vol/bridge/apple.key --peer KEY-OF-US \
  --connect /run/sealab/sealab.sock --serve /run/sealab/serve/us.sock --port 47842
sealab realm bind --bind /peers/us=./us/us
sealab realm bind us --bind /version=/sys/version
```

In `./us/us`, the first `us` is the realm, and the second is the served name.

On `us`, the bridge also connects to its own task socket so `apple` can call what the realm `peers` has:

```
sealab daemon remove apple --realm peers
sealab daemon new apple --realm peers --serve apple --local base -- \
  /vol/bridge/sealab-bridge --key /vol/bridge/us.key --peer KEY-OF-APPLE \
  --serve /run/sealab/serve/apple.sock --connect /run/sealab/sealab.sock \
  --peer-addr ADDRESS-OF-APPLE:47842
sealab realm bind peers --bind /version=/sys/version
```

On `us`, read the version of `apple`:

```
sealab service call /peers/apple/version/Get
```

On `apple`, read the version of `us`:

```
sealab service call /peers/us/version/Get
```

Each command prints one object containing build information for the other host's Linker (`version`, `commit`, `date`, `modified`, `platform`, and `built_by`), `runner` with those same fields for its Runner, and `tethers`.
The response tells the other host which build is running here, and therefore which faults from older builds it may have.
A maker who does not want that lends nothing.

### The tokens of a borrowed model

The server on `apple` records each call and its tokens in `apple`'s telemetry.
It sends its span to `/s/telemetry` in its own realm.
The telemetry service counts the call for the caller on the connection reaching the server, which is the `bridge` daemon's task.

`us` records the connection to the bridge, not individual calls: its Linker records the caller and the start of the connection (`docs/reference/connect.md`, "Records").
As a result, the totals on `us` do not include tokens from a borrowed model.

### Run work on another host

In this example, the two hosts join as in "Join two hosts", except that the borrowing host's bridge serves the name `far` instead of `apple`.
The lending realm has `/sys/realm` and `/sys/task`:

```
sealab realm bind us --bind /sys/realm=/sys/realm --bind /sys/task=/sys/task
```

The borrowing realm binds `/sys/realm` and `/sys/task` below the peer:

```
sealab realm new work --bind /sys/realm=/peers/far/sys/realm --bind /sys/task=/peers/far/sys/task --image base
```

The command line then works in `work`: a task in `work` runs `sealab realm new` and `sealab task run`, and those commands act on the lending host.

Whoever has the peer's key can then run programs on the lending host within that realm.
Give that realm only the images, volumes, and limits that the other host may use.

A task started directly in the realm `us` on `apple` gets the bridge's tether and fails while the bridge uses the port.
So the other host runs each task with `--realm` in a realm that it creates below the realm `us`.

When the link drops, the connection for an attached `sealab task run` ends.
The lending host's tether then sends the task SIGTERM, followed by SIGKILL 10 seconds later (`docs/reference/connect.md`, "A task's connection").
A detached task keeps running.

## See what a bridge lends

The view of a bridge's realm shows both sides of the link (`docs/reference/views.md`, "The view of a realm and of the root").
After completing "Join two hosts", run these commands on `us` for the realm `peers` and on `apple` for the realm `us`:

```
sealab view realm peers
sealab view realm us
```

`reaches` lists what the realm has, which is the most that a program in that realm can lend.
`serves` lists what the realm's daemons serve.
On `us`, it shows `./apple`, which opens as the set of what `apple` lends, and `held by` lists the realms on `us` that have a path to it.
Opening the set on `us` requires `/sys/service` in the realm `us` on `apple`, which "Join two hosts" does not bind.
"What `sealab service list` shows" gives the command to bind it.
Without that bind, the set does not open.

`reaches` is a bound, not a record of use: whoever has the key can call everything listed there.
A bridge without `--connect` lends none of it.
On `apple`, the bridge has `--connect`, so the host `us` can call everything listed under `reaches` in the realm `us`.

## The image of a bridge

The image `localhost/sealab-bridge:dev` contains one file, the static binary `/sealab-bridge`, which is its entry point.
When the root binds this image to a word, you do not need a task to copy the binary into the volume, and the task or daemon command is simply the program's flags.

`images/bridge/Containerfile` builds the image from a directory containing the binary, and the flake's `bridge-image` package builds it as well (`docs/reference/building.md`, "A build with Nix").
Bind a word for it in the root:

```
sealab realm bind --image bridge-image=localhost/sealab-bridge:dev
```

A Nix installation declares the word in its description, as it does for any image (`docs/reference/install.md`, "Install with Nix"), and loads the image when you switch:

```
services.sealab.images.bridge-image = sealab.packages.${pkgs.stdenv.hostPlatform.system}.bridge-image;
```

No module starts a bridge or specifies a relay.

The commands match those in "Join two hosts", with two changes.
Each `realm new` uses `--image bridge-image` instead of `--image base`, and no task copies the binary.
Each task or daemon command uses `bridge-image --` instead of `base -- /vol/bridge/sealab-bridge`.

The program runs as user 1000 in its container, as a `base` task does, rather than as the root user: it accepts datagrams from any sender.

`nix/nixos-test.nix` joins its two machines using this image over host networks (`docs/reference/realms.md`, "Networks of the host"): a task on one machine calls a service on the other.

## What the far side sees

A service on `apple` sees one caller for every call from the other host: the task of the daemon `bridge` in the realm `us`.
The `CONNECT` message for each connection also includes the caller's path on `us` as its `label`.
Because whoever has the key for `us` supplies that path, it grants nothing, and no server bases permissions on it.
The work that those calls perform counts against the limits of the realm `us`.

## What `sealab service list` shows

`sealab service list` displays a bridge's name as `a set`, and running `sealab service describe` on that name lists what the other host lends.
Running `sealab service describe` on a path below that name returns that path's description or its set.
The Linker on `us` requests `GET /` from the bridge, and the bridge on `apple` builds the set from `/sys/service` in its realm.
The lending bridge's realm must therefore have `/sys/service`, or the other host does not receive a set:

```
sealab realm bind us --bind /sys/service=/sys/service
```

Whoever has the key for `us` can then call `/sys/service` in the realm `us`, which reports what the realm has and its limits.
The Linker on `us` reports each entry's `service` as the caller's own path ("A set from a server" in `docs/realm-contract.md`).

A name that `apple` lends can be any path part, such as one containing a `-`: the set on `us` includes it, and calls to its path reach `apple`.
The set states what the other host claims to have, and says nothing about trust.

## What the holder of the peer key can do

On the lending host, whoever has the key for `us` can call any path that the realm `us` has, as often as that realm's limits allow.
The bridge checks only the form of a connection's path and grants nothing based on the path: the realm is the boundary.
Give that realm only what the other host may use, and never bind `/sys/realm` or `/sys/task` unless you intend to lend them.
A path that the realm does not have returns `not_found`.

On the borrowing host, whoever has the key for `apple` can answer any call to `/peers/apple` with any response.
A bridge with `--connect` lets its peer make calls on that socket; a bridge without that flag does not.

With `--relay` or `--lookup`, the peer also learns addresses of the host ("What leaves the host").
A third key cannot use any stream: the bridge closes its connection after the handshake (which proves the key) and before reading a byte from any stream.

## End a lending

On `apple`, `sealab daemon stop bridge --realm us` stops the link until you run `sealab daemon start bridge --realm us`.
`sealab realm remove us` ends the lending, removing the realm and its daemon.
On `us`, stopping the daemon `apple` or removing the realm `peers` ends the borrowing.
While the link is down, calling a path below `/peers/apple` returns `unavailable`, along with the reason from the bridge on `us`.
To lend less, stop the daemon, remove the bind, and start the daemon again:

```
sealab daemon stop bridge --realm us
sealab realm unbind us --bind /cider
sealab daemon start bridge --realm us
```

## The program

```
sealab-bridge key --key FILE
sealab-bridge --key FILE --peer KEY [--serve SOCKET] [--connect SOCKET]
              [--port PORT] [--addr IP] [--peer-addr IP:PORT]
              [--relay URL] [--lookup]
```

- `--key FILE` specifies the secret key file.
  The program creates the file with mode 0600 when it first runs, and rejects any file that the group or others can access.
  It writes the file under another name and renames it into place, so stopping at any moment leaves either the complete key or no key file.
  It rejects a file that does not contain a key, such as an empty file, with a message naming the file.
- `--peer KEY` specifies the single public key that the program accepts and dials.
- `--serve SOCKET` accepts `sealab.olix0r.net/connect/v1` deliveries ("The protocol connect/v1").
  The socket has mode 0666, as a served name requires, and the program creates it under another name and renames it into place.
- `--connect SOCKET` asks the Linker on this Unix socket for each connection from the peer's `--serve` ("The protocol connect/v1").
- `--port PORT` and `--addr IP` specify the local UDP socket.
  By default, the program binds to a system-chosen port on `0.0.0.0`.
- `--peer-addr IP:PORT` specifies where the peer accepts connections.
  A peer with an IPv6 address requires an IPv6 `--addr`, such as `::`, because the program rejects mixing IPv4 and IPv6.

The program requires at least one of `--serve` or `--connect`.
One process can use both, and one link carries traffic in both directions.
One link carries at least 256 concurrent `--serve` connections in each direction.
A `--serve` connection above that limit waits until enough other connections end or until its Linker ends the delivery, which `connect/v1` has it do after 30 seconds.
A program with `--peer-addr`, `--relay`, or `--lookup` dials its peer, and any program accepts its peer.
When both programs dial, they maintain two links, and each new stream uses the newest open link.

A link ends after 5 seconds without traffic from the peer, and each end sends a keep-alive every second.
A dialing program waits 1 second after a link ends or a dial fails before dialing again.
It doubles the wait each time, up to 30 seconds, until a link stays up for 30 seconds.
When there is no link, a `--serve` delivery immediately receives an `unavailable` refusal with the reason, and the Linker passes that refusal to the client.
Any open connection fails when its link ends.

The program logs one line when a link comes up, showing its path (`direct` with the address, or `relay` with the URL).
It also logs one line with the reason when a link goes down, and one line for the first refused key.
After that first refusal, refused keys produce at most one log line per minute, naming one key and counting the other refusals since the previous refusal line.
The log does not record individual calls.
The program logs a line when a peer stream does not start with the byte 1, and resets that stream.
A repeating failure, such as a failed dial attempt, produces only one log line until the failure changes.
The program replaces each control character in a log line with a space, so a reason sent by the peer cannot start a new line.

### The protocol connect/v1

On the borrowing host, `--serve SOCKET` runs the program as a server for the protocol.
It binds a `SOCK_SEQPACKET` socket with mode 0666 and accepts one delivery for each client connection.
It sends the rest of the name, the caller, the trace, and the client's bytes to the peer, and returns the peer's response.

On the lending host, `--connect SOCKET` handles these connections.
The program asks the Linker on that socket for the rest of the name, so the lending realm binds each service without a peer prefix: `/cider`, not `/apple/cider`.
The ask carries the trace, and sends the other host's caller in `Sealab-Caller-Label`, which grants nothing.
When the rest is empty or names a set, the program reads the set from `/sys/service` in its realm and returns it in response to `GET /`.
A realm without `/sys/service` does not return a set.

The link carries one stream for each connection.
The stream starts with the byte 1, followed by the rest, the caller, the trace, and the bytes that the Linker had read; the peer's response comes before the server's bytes.
A program resets any stream that starts with another byte, so a later stream format can differ.

### What leaves the host

Without `--relay` or `--lookup`, the program does not use a relay, a lookup service, port mapping, or the Domain Name System (DNS).
The program owns its UDP socket and sends datagrams to only two kinds of addresses: the `--peer-addr` address, and any address from which it received a datagram.
It therefore replies to a third key that contacts it until the handshake proves that key, and it never sends anything to an address that a key reports.
The program does not tell the peer any of the host's addresses.

With `--relay` or `--lookup`, iroh owns the UDP socket so it can find a direct path alongside the relay.
iroh has no setting to prevent two additional behaviors.
Each end sends the other its UDP socket addresses: with the default `--addr`, this includes every IPv4 address on the task's interfaces along with the port, and in a task those are host addresses.
Each end then sends UDP probes to the addresses that the other end reported.
The accepting end may also send these addresses to a third key, and may send UDP probes to addresses that the third key reports, between the end of the handshake and closing the connection.
`--addr IP` binds the socket to one address, so the program reports only that address.
When that address is the one the peer already sends to, the peer learns nothing new and does not probe any other address.

- `--relay URL` uses the relay at that URL, which both ends specify.
  The relay learns both public keys and both hosts' addresses, and carries the link when there is no direct path.
- `--lookup` publishes the public key along with the `--relay` URL and the UDP socket addresses to the lookup service of n0 (the creators of iroh), and queries that service for the peer's addresses.

With either option, the program resolves hostnames using only its task's DNS resolver.
The bridge's tether then needs a rule for each destination that the option uses, and `sealab task output --tether TASK` lists each refusal.

### What a sender with no key can do

Anyone who can reach the UDP port can send datagrams to it without a key.
A key other than the peer's cannot use a stream, and its refusals write at most one line per minute to the log.

Without `--relay` or `--lookup`, iroh keeps a record for each source address that sends a datagram, and never frees those records while the program runs.
iroh does not provide a call to free a record or to limit the number of records.
A sender that forges its source addresses therefore increases the program's memory usage by about 230 bytes per address.
This growth is bounded by the bridge realm's memory limit, which defaults to 2 GiB for a realm directly below the root when `--memory` is not set (`docs/reference/realms.md`, "Names, labels, limits and depth").
At that limit, the kernel can kill the program, and the daemon then starts it again with no records.
