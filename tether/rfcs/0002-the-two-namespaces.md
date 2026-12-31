# RFC 0002: the two namespaces

The program that this RFC names `rasta` has the name `sealab-tether` now.

Status: `sealab-tether` is built, and this RFC describes its design.
`docs/reference.md` says what the program does.
"The order of building" is the plan from before the build, and "Size" gives the estimate beside what was built.
The points under "Open questions" are open.

This RFC gives the mechanism for RFC 0001.
RFC 0003 gives the language of allowances.
"Tried" marks what a first trial showed, or a run of the program as built by the scripts of `tests/host/`, each on one host.
The first trial ran on Linux 7.0, rootless podman 5.7, crun 1.21 and nftables, in one network namespace, which held the task, the gate and the table.
The scripts run the program in the two namespaces of this RFC, under rootless podman.
"Tried with a stand-in" marks what a second trial showed in the two namespaces of this RFC, with a transparent listener and a transparent dial in place of the gate, and `runsc` release-20261226.0 beside crun.
"Not tried" marks a step that the design needs and no trial has shown.
"Open questions" says what the runs of the scripts showed.

## Summary

- The task's network namespace holds one end of a veth pair, an address and a default route, and nothing else.
  The other end is in a second network namespace, which holds the table and the gate, and which has no interface to the outside.
  Nothing leaves that second namespace but through a process that holds a socket on each side.
- The task is not in the namespace of the table, so no capability of the task reaches the table.
- The kernel of the second namespace ends each TCP connection and each UDP datagram that the task sends outward, and hands it, with its destination, to a process of ours (tried with a stand-in, for TCP over IPv4).
- A process on the host's network decides each opening by the allowances and opens it. It reads no stream, and it looks at no payload.
- A third process moves the bytes over sockets that it was given. It can open nothing.
- rasta has no user-mode network stack, no tun device and no `pasta`.

## Terms

- **the task's namespace**: the network namespace that the container joins. It is the file at `PATH`.
- **the tether's namespace**: the network namespace of the gate, with the table. No file names it, and it lives as long as the gate.
- **the pair**: the veth pair that joins the two.
- **gate**: the process in the tether's namespace. It takes what the kernel hands over, and reads the first bytes of a connection and the task's DNS questions.
- **opener**: the process on the host's network that holds the allowances, decides, and opens each socket of the host.
- **mover**: the process that copies bytes between a socket of the tether's namespace and a socket of the host.
- **resolver**: the process that asks the host's nameserver and reads its answers.
- **request**: a message of fixed form from the gate to the opener.
- **name map**: the opener's memory of which addresses it resolved for which name, for the life of the task.

RFC 0001 says "the piece" for the whole of this; here it is four processes and their parent.

## The layout

1. `rasta up` makes the task's namespace, and the gate makes the tether's namespace. Both belong to podman's user namespace (tried with a stand-in, under `podman unshare`).
2. The gate makes the pair in the tether's namespace and moves one end into the task's namespace (tried with a stand-in).
3. The tether's end, `task0`, has the addresses that stand for the host, `10.255.255.1` and `fd00:7261::1`.
   The task's end, `eth0`, has `10.255.255.2` and `fd00:7261::2`, and the task's default route of each family that the host routes leads to the tether's end.
   Each end also has the link-local address of IPv6 that the kernel gives it.
4. The table is in the tether's namespace, and it acts on packets that arrive on the pair, or on any other interface but `lo`, in the hook `prerouting`.
   It hands each outward connection of the task to the gate's transparent listener by `tproxy`, and a mark with a rule leads the packet to local delivery (tried with a stand-in, for TCP over IPv4: the listener's own address on the accepted socket is the address that the task dialed).
5. The tether's namespace does not forward: forwarding is off, and a chain drops and counts each packet that would pass through.
   It has no interface but `lo` and its end of the pair, and no default route, so no packet leaves it but to the task.
6. The tether's namespace sets `net.ipv4.conf.all.src_valid_mark` to 0 for itself and for its end of the pair, and reads that the kernel holds 0.
   With 1, which one host has as its default, the kernel looks up the source of a marked packet in the table of the mark, finds a local route, and drops the packet as a martian (tried with a stand-in).
   IPv6 has no such check of the source, and no such setting.
7. `rasta up` binds the task's namespace to `PATH`.
   The supervisor's `podman run --network=ns:PATH` joins it (tried with a stand-in, with crun, and with `runsc` and no network flag).
8. The gate holds the task's namespace as a descriptor until the pair stands, and no longer.

Under `runsc` with no network flag, a task uses gVisor's own network stack: that stack owns the task's end of the pair, and the host's kernel gets the frames that it made, and no socket call of the task (tried with a stand-in, for TCP over IPv4).
sealab's Runner gives `runsc` the flag `network=host` for a task with a tether, so such a task uses the network stack of the host's kernel in the task's namespace.

## The processes

| Process | Where | Holds | Reads | Its capture gives |
|---|---|---|---|---|
| gate | the tether's namespace; `CAP_NET_ADMIN` and no other capability; no file; seccomp | the sockets of the tether's namespace; one socket to the opener | a ClientHello; DNS questions; the headers of a packet that the table refused | requests to the opener, which the allowances bound; the table; packets to the task |
| opener | the host's network; no capability; no file; seccomp; Landlock | the allowances; the name map; one netlink socket for the host's routes | requests; the resolver's lists of addresses | every opening that its confinement leaves: see "The wall behind" |
| mover | as the opener; seccomp refuses every call that makes a socket or takes an address | connected sockets, in pairs | nothing: it copies payload and inspects none | the bytes of this task's own openings |
| resolver | as the mover | for each question, one socket to the nameserver, which the opener made | DNS answers | a false address for a name; any question to the host's nameserver |
| `rasta` | the parent of the four | the claimed ports until the opener has them | the allowances; its arguments; the last words of its four processes, with a bound | it reads no traffic of a task |

- A socket passes from the gate to the opener, and from the opener to the mover, and never back. No socket of the host enters the task's side: a task that holds a socket of the host reconnects it anywhere (RFC 0001, "Prior art").
- Both namespaces belong to podman's user namespace, as a container's own network namespace does. A container's root with no capability then holds none over either (tried, for one namespace).
- A capability of the container counts over the task's namespace, and over the tether's too, since both belong to one user namespace. The task is in the task's namespace alone, and holds no descriptor of the tether's. The table of a network namespace changes through a netlink socket of that namespace alone, so it is not in the container's reach. The interfaces of the tether's namespace are in the reach of a container with `NET_ADMIN`, and their addresses and routes come and go with them.
- One way leads from the task's namespace into the tether's: the kernel gives each end of a pair a number for the namespace of the other end, and rtnetlink makes, shows and removes an interface in a namespace that such a number names. It is believed, and not tried, that a container with `NET_ADMIN` can so put an interface of its own into the tether's namespace. The table therefore acts on what arrives on each interface but `lo`, and not on the pair by its name: a packet from such an interface meets the same rules. The supervisor takes `NET_ADMIN` from the container, and `SYS_ADMIN`, which enters a namespace by a descriptor.
- A network namespace in a user namespace of its own, below podman's, is a hole: the container's root owns that user namespace, and holds every capability over the network namespace, whatever capabilities the container has (tried).
- The gate's `CAP_NET_ADMIN` is in podman's user namespace. After its start the gate holds no descriptor of another namespace, and its seccomp filter refuses `setns`, so it acts on the tether's namespace alone.
- rasta does not see the container. What the container must be for these walls to hold stands in "What the container must be".
- Each task has its own two namespaces and its own processes (R10). They run as one uid today, so each one's seccomp filter refuses the calls that signal or trace another process.
- Each process starts with an empty environment, and the gate alone gets `PATH`.
  No process holds a descriptor of the caller but the file of the facts and the claimed sockets, which the opener holds.
  The standard error of each process is a pipe that `rasta` copies, line by line and with a bound.
- `rasta` runs as a plain user of the host, never as the host's root: the walls above rest on podman's user namespace.
- A task's limit of open descriptors is set below rasta's own. The kernel counts descriptors in flight for each uid, so a task that holds many in flight could otherwise stop the passing of sockets between the processes. Tasks of one user add up. A task that fills its limit also stops the start of a new container of that user, because the runtime passes a descriptor under the new container's limit; rootless podman has this with any network. Only a uid for each task closes both.
- Every process is Rust. The parsers of a ClientHello, of a DNS question, of a DNS answer and of a packet header hold no `unsafe` (R8).

## The start

1. `rasta` parses the allowances. A text that fails ends the start.
   `sealab-tether up` does not compare two sets: a supervisor that lends a narrower set runs `sealab-tether within` first.
2. It binds each port of the host that an `in` allowance claims, for both families, with no `SO_REUSEPORT`. A port in use ends the start, so two tasks never share a claim. The opener sets the option on a claimed UDP socket after the bind, so that the flows of the port share it. A port below the host's `ip_unprivileged_port_start` needs a step by root, and `rasta` gives none.
3. It makes the task's namespace, and starts the resolver, the mover, the opener and the gate.
4. The gate makes the tether's namespace, the table and the pair, as "The layout" says. The table stands before the pair does.
5. The table hands over what arrives on the pair. Traffic to the task's own addresses stays in the task's namespace. The chain of the hook `forward` drops and counts each packet that would pass through.
6. The gate makes its sockets in the tether's namespace: a transparent TCP listener for each family, a transparent UDP socket for each family, and a socket of the log group. Each process confines itself and then reports.
7. `rasta` binds the task's namespace to the file that the supervisor named, and says that it is ready. The file is no path below `/proc`: a process number can pass to another process.
8. The supervisor starts the container in that network, with the gate's address as the nameserver: see "A supervisor".

When a process of rasta ends, `rasta up` ends the others and itself. The supervisor ends the task, and the task counts as failed.
No failure opens a path, because the tether's namespace has no way out, and the pair ends with the gate.

## TCP

1. A program calls `connect`.
2. The table resets at once a connection to a port that no allowance names (tried, from the hook `prerouting`). It logs the headers of the packet to the gate, under a rate, and the gate sends the destination to the opener for a fact (tried in one namespace).
3. The kernel hands every other outward connection to the gate's listener by `tproxy`, with no address translation. The accepted socket's own address is the destination (tried with a stand-in).
4. The gate sends the opener the request `tcp ADDRESS PORT`. The gate holds no allowance. When the opener answers that only a `tls` allowance can permit the opening, the gate looks at the first bytes without consuming them, and sends whether they are a ClientHello, and its server name. It reads at most 16 KiB in 10 seconds. It refuses a hello with two server names.
5. The opener decides. It refuses loopback and each address of the host, whatever the request says, unless an allowance says `host`. It asks the kernel for the route to the address at that moment, and refuses an address that the host's kernel holds, by an interface or by a local route.
6. The accepted socket passes to the opener with the request (tried: to look, and then to pass). The gate keeps a copy for the look at the hello and for a refusal, and closes it at the opener's word. On a yes, the opener connects a socket of the host, and passes both to the mover.
7. The mover copies bytes each way with plain reads and writes, with two threads for each opening, from a pool. An end or a reset of one side becomes the same on the other. It stops reading one side while the other is full.

A program reads the address that it dialled as its peer's (tried).
Under an allowance by name, the true peer may be another address of that name.

| Refusal | What the program sees |
|---|---|
| a port outside every allowance | `connect` fails at once with "connection refused" |
| a name outside every allowance | the lookup fails at once |
| a ClientHello with a server name that no allowance names | a TLS alert, then a reset |
| any other refusal, and a far host that is down | `connect` succeeds, then a reset |

A task has at most 4,096 openings at one time, and fewer where the host's limit of descriptors is lower.
Peers of `in` allowances hold at most half of them, so that peers cannot take all the places of the task's own connections.
The task may hold all of them.
At the bound, a further connection of the task replaces its UDP flow that rests longest, and is reset when there is none.
No process of rasta waits on another without a bound: a full queue drops a refusal or an answer, and never stops a reader.

## Names

- The gate is the task's nameserver. The table sends a datagram for port 53 of any address to it. TCP to port 53 is refused, whatever the allowances say.
- The resolver asks the host's nameserver. For each question the opener makes a new socket to the nameserver and passes it to the resolver, so each question leaves from a new port. The question allows an answer of 1,232 bytes, and an answer that does not fit is a failure: rasta has no DNS over TCP.
- The opener permits a lookup by the rule of RFC 0003, "Lookups". It keeps an address that is public, and an address that a prefix of the set holds with a port other than 53, and drops every other address. It drops each address that no connection can reach: loopback, the unspecified, multicast and broadcast addresses, an address that the host holds, the addresses that stand for the host, and the form `::ffff:a.b.c.d`. An answer that says the name does not exist has no address.
- The task gets the true addresses. The opener adds them to the name map.
- Types A and AAAA pass. Every other type gets an empty answer. That takes from an honest client the configuration of Encrypted Client Hello and the hint of HTTP/3 that DNS gives.
- `tls` to a name: the server name of the ClientHello must match the allowance. The opener connects to an address that it resolved itself for that name, never to an address that only the task chose.
- `tcp` or `udp` to a name: the task's address must be in the name map for a matching name.
- `tls` to a name judges a hello with the extension of Encrypted Client Hello by its plain server name. The server can act on a name that the gate cannot read.
- The gate does not look at a second hello after a HelloRetryRequest. The connection still ends at an address of the allowed name.
- **What an allowance by name holds:** the connection ends at a public address that the host's nameserver gave for that name, on that port, and for `tls` the plain server name of its first ClientHello is that name.
- **What it does not hold:** which site behind a shared address answers. An address that serves many names lets a client reach them by other means, such as the HTTP header `Host`, and no rule sees that. Only opened TLS closes that, and RFC 0001 excludes it.

## UDP

1. The table hands each outward datagram of the task to the gate's transparent socket with its destination (tried over the pair).
2. For the first datagram of a flow, the gate makes a transparent socket of the tether's namespace, bound to the destination and connected to the task's source (tried in one namespace). A packet's lookup can race with that `connect`, and the new socket then holds a datagram of another source. So the gate gives the socket a filter that passes its peer alone, and reads what the socket holds: a datagram of another source goes the way of a first datagram. It passes that socket, the request `udp SOURCE DESTINATION`, and the datagram to the opener.
3. The opener decides. On a yes it makes a socket of the host for the flow, connected to the destination, and passes both to the mover. All flows of one local port of the task leave from one port of the host, which hole punching needs: connected sockets share the port, and the kernel gives each peer's datagrams to that peer's socket (tried). Between its bind and its connect, such a socket shares the port as an unconnected one, and the kernel may give it a datagram of any source. So the opener gives it a filter for its far end before the bind; a datagram of another source that lands there is lost, and never reaches the task.
4. A datagram from a peer that the task did not send to is dropped, unless an `in` allowance admits it.

- The task sees each peer's true address and port.
- A flow ends after 30 seconds with no datagram, or after 300 when both sides have sent. When the task is at its bound of openings, a new flow or a new connection of the task replaces the task's flow that rests longest. At the bound of the peers, a peer's new flow replaces the peer's flow that rests longest, and a peer's connection replaces nothing.
- The table answers a datagram to a port that no allowance names with an ICMP error, administratively prohibited (tried over IPv4). The task's send succeeds: the packet has left the task's namespace when the table refuses it. A socket with a fixed peer reads the error at a later call, and a socket with none does not read it.
- `tls` is TCP. UDP to port 443 is refused at once unless a `udp` allowance gives it, and a client of HTTP/3 falls back.
- No allowance reads a packet to find a protocol. An iroh endpoint gets `tls` to port 443 of its relay's name; a direct path needs `udp` to a stated peer; a path to peers that are not known before needs `udp` to every public address.

## Ingress

- An `in` allowance claims a port of the host for this task alone, on each address of the host, and names the peers that may reach it.
- TCP: the opener accepts and checks the peer's address. It closes a stranger before it reads a byte. The host's kernel has then completed the stranger's handshake, so a stranger learns that the port is open.
- For an admitted peer, the gate connects to the task from a transparent socket that is bound to the peer's true address. The connection leaves by the pair, and `tproxy` gives the task's answer back to that socket. The task's `accept` shows the true peer (tried with a stand-in, for TCP over IPv4, with crun and with gVisor's stack).
- UDP: the opener checks the source of each datagram, and the task's answer leaves from the claimed port. A source of UDP can be forged, so the check is no authentication; the task's protocol does that.
- The claim of a UDP port keeps out a second run of rasta, and each program that does not set `SO_REUSEPORT`. A program of the same user of the host that sets the option can bind the port too. TCP has no such gap.
- A peer on the host itself shows as the stand-in address of the host, with its own port. `from host` admits it; a prefix admits no address that the host holds. For UDP, `from host` holds for a datagram that arrived by the loopback interface alone: a machine on the link can forge an address of the host as its source.
- Two peers on the host with one source port would show as one peer. The second is refused while the first lives.
- For UDP, the check of the interface holds the host's addresses from the start of the run. A peer at an address that the host got later is refused, and reaches the task by the loopback address.
- Inbound openings have at most half of the task's bound, and never replace an outward one. Without that, peers could fill the bound and stop the task's own connections.
- The task listens on the address of each family that it serves. A family with no route of the host does not answer a peer of that family.
- `in` and `out` are separate. A peer that an `in` allowance admits gets answers; the task opens nothing to it without an `out` allowance.

## A supervisor

rasta makes the two namespaces and holds their walls.
`rasta up` starts no container and knows no container runtime: that is the work of the supervisor, such as sealab.
For a supervisor that starts the container itself, `rasta up` is the whole of the interface.
The program can also take the place of `conmon`, and then it starts the runtime: see `docs/reference.md`, "What the seat does". sealab uses it so.
The host tests have a script of their own, `tests/host/run.sh`, that starts podman.

```
podman unshare sealab-tether up --allow 'out tls to api.example.com:443' --facts FILE --at PATH
podman run --network=ns:PATH --dns=10.255.255.1 … IMAGE
```

### What `rasta up` does

1. **It runs in the user namespace that owns the container.** The supervisor puts it there, by `podman unshare` for rootless podman. As root of the host it refuses to start.
2. **It takes** a set of allowances, a place for facts, and `PATH`, a file name that the supervisor chooses. It takes no option of a container.
3. **It claims the ports, makes the task's namespace, starts its four processes, and binds the task's namespace to `PATH`.** A failure of any step is an exit with a status that is not 0 and its cause on standard error, and no namespace of this start stands at `PATH`.
4. **It says that it is ready** when each process is confined: one line on standard output, and `READY=1` to `NOTIFY_SOCKET` when that is set. The supervisor starts no container before that.
5. **It stays in the foreground** for the life of the two namespaces. It makes no process that outlives it.
6. **It ends** by a signal to its own process, since `podman unshare` passes none on: at `SIGTERM`, `SIGINT`, `SIGQUIT` or `SIGHUP` with status 0, or when one of its processes ends. It then ends the others, frees the ports and removes `PATH`. A process that ends by itself gives a status that is not 0.
7. **One `PATH` has one living `rasta up`.** It holds a lock on `PATH.lock`, and a second one with the same `PATH` is refused and changes nothing. After a `SIGKILL` both files can stay, and the lock is free: a later `rasta up` replaces them.

### What each failure does

| What ends | What follows |
|---|---|
| `rasta up` | the container has no way out: the tether's namespace ends with the gate, and the pair with it. The supervisor ends the task, and it counts as failed |
| the container | the supervisor ends `rasta up` |
| the supervisor | its own service manager ends both. rasta watches no parent |

### What the container must be

The table is in the tether's namespace, which the container is not in.
Each row closes a way beside the two namespaces, or a way into the tether's.
rasta cannot see the container, so the supervisor holds these, and a test of the supervisor holds each.

| The container | Why |
|---|---|
| joins `PATH`, and has no other network | another interface is a way past the gate |
| is in the user namespace of `rasta up` | podman starts no container on `PATH` in another one (tried with `--userns=keep-id` and `nomap`). Here a capability counts over both namespaces, so the next row stays |
| lacks `NET_ADMIN`, `NET_RAW` and `SYS_ADMIN`, holds no capability outside the runtime's default set, and gains none: `no-new-privileges` | `SYS_ADMIN` enters a namespace. With `NET_ADMIN` and `NET_RAW` a task changes its own addresses and routes and writes any source address; the table drops a packet whose source is not the task's address, and none of that reaches the table (tried over IPv4, by `tests/host/namespaces.sh`). It is believed, and not tried, that with `NET_ADMIN` a task can also make and remove an interface in the tether's namespace: see "The processes". No other capability has a known use here, and none is needed |
| is not privileged | `podman run --privileged` takes the seccomp profile away and gives the devices of the host, also when each capability is dropped (tried) |
| ends when its `rasta up` ends, is removed, and never starts again | a container that starts again joins the namespace that then stands at `PATH`, which can have other allowances |
| gets no socket, device or directory of the host but those that the supervisor means to give | each passes beside the two namespaces, and rasta sees nothing of it |
| has an IPC namespace of its own, stated and not left to a default | shared memory and message queues reach the others in the namespace |
| has a process namespace of its own, stated and not left to a default | its root has the uid of rasta's processes, and could signal them |
| has a seccomp profile that does what "What the two namespaces do not hold" says | other socket families and the keyring pass beside the two namespaces |
| has at most a quarter of rasta's hard limit of open descriptors | descriptors in flight count for each user, and a task could stop rasta's passing of sockets |
| has `10.255.255.1` as its nameserver, and no search domain of the host | the gate answers there, and the domains name the host's network |
| has a hosts file that is not a copy of the host's | the copy tells the names and addresses of the host's network. The opener refuses those addresses, whatever the file says |

The name `host.sealab.internal` for the stand-in address of the host is the supervisor's to give, in the container's hosts file.
The older name `host.rasta.internal` still works.

### For sealab

- **One unit for a task.** `sealab-tether` takes the place of `conmon` in the unit of the task, and starts `sealab-tether up` as its child.
  The network is in that unit, so its CPU and memory count against the realm.
- **sealab holds the table.** It drops each capability, permits no gain of one, gives a seccomp profile that refuses `keyctl`, and joins podman's user namespace.
  It also states the nameserver, the search domain, the hosts file, the limit of open descriptors, and the namespaces of processes and IPC. What it mounts, such as the socket of a realm, is its own way out of a task, and stands under its own rules.
- **The root states the allowances.** A realm passes them on by name, and a task whose start names no network runs in the sum of its realm's allowances. No caller gives a path.
- **No opening is a call of sealab.** A restart of its services ends no connection.

### The other commands

- `sealab-tether check` reads an allowance and prints it in its one form, or says what is wrong.
- `sealab-tether within` compares two sets and exits 0 or 1, for a supervisor that lets one party narrow the set of another.
- `sealab-tether ranges` prints what `public` leaves out.

### What is tried

A network namespace that a process under `podman unshare` binds to a file below `$XDG_RUNTIME_DIR` serves a container that a plain `podman run` starts later, also when no process holds the namespace. The mount lives in podman's own mount namespace, and the host's does not show it.

Two units of systemd hold the namespaces of a task and its container: `Type=notify` with `NotifyAccess=all` for `podman unshare rasta up`, and `BindsTo=` and `After=` of that unit for `podman run`. The container finds its network at its first request. A stop of the unit of `rasta up` first stops the container, and then `rasta up`. `podman unshare` ends with status 1 at a stop, so the unit counts as failed unless it says that 1 is a success.

## What the two namespaces do not hold

The two namespaces hold IP traffic alone.
A socket of another family passes beside it: two containers with no network exchange bytes over `AF_VSOCK` under podman 5.7's default profile (tried).

- The task's seccomp profile must refuse each socket family but `AF_UNIX`, `AF_INET`, `AF_INET6` and `AF_NETLINK`, and must refuse `io_uring`, which makes sockets beside the filter.
- It must refuse `keyctl`: the user keyring belongs to a uid and a user namespace, which the containers of one user share, and a name in it carries bytes from one container to another (tried).
- For the two IP families it should permit the protocols of TCP, UDP and ICMP alone, and so keep SMC, MPTCP and SCTP out.
- It should refuse a new user namespace. A task that makes one holds every capability over a network namespace of its own; that opens no path, and it opens much kernel code.
- Some ways between two containers of one kernel stay open, and no profile closes them at no cost to plain programs. One is tried: rootless podman binds the host's device nodes, such as `/dev/null`, into each container, and a record lock on such a node is seen in each. A filter cannot tell which file a descriptor names, and a ban on locks breaks programs. So the two namespaces and the profile hold one container; they do not hold two containers that work together.
- sealab's profile for a task does these, and so does `examples/podman/seccomp.json`. rasta gives no container a profile and sees none: the supervisor holds this.

## Facts

The opener writes one line of JSON for each decision and for each refusal that the table reports, on a descriptor that it got at its start (R13).
The descriptor is never the container's own output, where a task could write a false fact.
Refusals have a rate, one for the refusals of peers and one for those of the task, and lookups have a rate of their own; a fact counts those that each leaves out. So have the open and the close of a UDP flow, which cost one datagram: one rate for the flows of peers and one for the flows of the task, so that peers take no fact of the task. Above its rate, the facts count the flows of a task and do not name them; an allowance that names its destinations keeps the record whole. A TCP opening has none: each costs a true connection.
The table has a rate of its own for what it reports, and counts nothing above it: of a burst of refusals, the facts show the first ones.
A refusal by the table carries `"by":"table"`. Its `proto` is `tcp`, `udp` or `other`, and `other` has no port.
Without a descriptor for facts, rasta writes none.

```
{"t":"…","ev":"open","dir":"out","proto":"tls","addr":"203.0.113.9","port":443,"name":"api.example.com","allowance":"out tls to api.example.com:443"}
```

`ev` is `open`, `refuse`, `close`, `resolve`, `refuse-name`, or `left-out` with a count of the facts that a rate left out.
A `close` adds the bytes each way and the time.
A `refuse` adds why, and a refusal that the table made says so.
The table cannot tell a packet of a process from a packet of the task's kernel: a packet that arrives on the pair names no sender. So it drops, with no fact, what a kernel sends by itself: an ICMP error, and a packet whose source is not the task's address.

## The wall behind

- **The tether's namespace** is the wall around one task, and the kernel holds it. It has no interface but `lo` and its end of the pair, no default route, and no forwarding. A packet that would pass through meets the drop of the chain of the hook `forward`. A task with `NET_ADMIN` changes its own namespace, and the interfaces of the tether's, whose addresses and routes come and go with them: it does not change the table, and it opens no way out (not tried).
- **A captured gate** asks the opener for openings, and gets what the allowances give. It holds `CAP_NET_ADMIN` over the tether's namespace, which has a route to the task and no other: it changes the table, and reaches the task alone. One thing is the gate's word alone: the server name of a ClientHello. A captured gate turns an allowance by name for `tls` into an allowance for every name at that name's addresses.
- **A captured resolver** turns an allowance by name into an allowance for any public address on that port. The opener still refuses the host and every address that is not public. It can also carry data out in questions to the host's nameserver.
- **A captured mover** holds connected sockets of this task's own openings, and can make or redirect none.
- **The opener is the wall** that R9 asks for. It reads no stream. It carries the first datagram of a UDP flow, and each datagram at a claimed port before its flow has sockets, without a look at a byte. Its inputs are a request of at most 64 bytes with a name of at most 253 more or with one datagram, and a list of addresses from the resolver.
- **A captured opener** is bounded by its own confinement alone: seccomp limits it to TCP and UDP sockets of IPv4 and IPv6, Landlock limits its TCP connections to the ports of the allowances, and no file opens. It holds the descriptor for facts, and a netlink socket that lists the host's routes, links and neighbours. It still reaches any address on those ports, and any UDP address. It binds any UDP port of the host and no TCP port, and it accepts on the claimed listeners. A set with every port takes the bound of Landlock away.
- One step by root narrows that: a table of the host that matches the opener's own uid and rejects every address of the host, but the nameserver and what `host` allowances name. It needs a uid for the opener that no other process has. This RFC does not require it.

## What programs lose

- `ping`, `traceroute`, and every protocol but TCP and UDP. The packet leaves the task, the table drops it with a fact, and no answer comes.
- The difference between a host that refuses and a host that is down: both give a reset after the connection. So a client that tries the next address when `connect` fails does not, and a probe of a port such as `nc -z` reports it open.
- HTTP/3 under `tls`; Encrypted Client Hello by DNS; a resolver that recurses from the root; `dig @SERVER`, which gets the host's nameserver's answer; DNS record types other than A and AAAA.
- A name whose addresses are private, without an allowance for their prefix.
- Multicast and broadcast.
- A program's own TCP options, keep-alive, `TCP_INFO` and ECN end at the kernel of the tether's namespace. An ICMP error of a far host for UDP does not come back; the table's own error for a refused datagram does.

Kept, against a proxy: git over SSH, a program that ignores proxy variables, and UDP.

## Size

The estimate was about 5,000 lines of Rust, and as many of tests.
The program as built is more than twice that.
The host must hold `ip` and `nft`.
`unsafe` stands in one module of system calls, and in no parser.

## The order of building

| Slice | Holds | Step of "Done" in RFC 0001 |
|---|---|---|
| 1 | the namespace, the gate, the opener and the resolver, unconfined; the language and `within`; `tcp` and `tls`, by address and by name; DNS; facts of the opener | 1, 2, 3, 6 |
| 2 | facts of the table's refusals | 7 |
| 3 | the mover as its own process; confinement of each process; a build that misbehaves on purpose | 8 |
| 4 | UDP | 4 |
| 5 | ingress and the claim of a port | 5 |
| 6 | the task's seccomp profile; the loads of R11 | 8, 9 |
| 7 | `rasta up`; the host tests and the walk through it | each |
| 8 | the tether in sealab | |

No task runs code that is not ours behind rasta before slice 3.

## Open questions

- **The step by root.** Is the opener, as the process that reads no traffic, wall enough for R9? Or do we want the table of the host by root as well?
- **The factor of R11.** A proposal: 1.25 in time and 2 in CPU against `pasta`, on each load.
- **A refusal that only the opener can decide** shows as a reset after the connection. The kernel can hold the first packet until the opener answers, at the price of more packet reading in the gate. That repairs a refusal by address, and not a refusal by server name. Is the reset good enough?
- **A uid for each process.** It keeps a captured process from the files and the processes of the host's user. Whether the gate keeps its capability under a sub-uid is not tried.
- **The program in the two namespaces.** One host has run the scripts of `tests/host/` on the program as built. They showed `tls` openings, lookups, UDP flows, peers of each protocol, the reset of a refused port, the log of a refused packet from the hook `prerouting`, and the build that misbehaves on purpose. On that host, `tests/host/first.sh`, which shows each kind of flow once over both families, passes all 25 of its checks in each of three runs. `slice45.sh` passes in each of three runs. `namespaces.sh`, `slice26.sh`, `slice7.sh`, the walk and `cost.sh` pass. `up.sh` fails one check, as it does with one network namespace: the script's reader container does not start, so its two checks of `READY=1` do not run. It is believed, and not tried, that the cause is the image's user 1000, which cannot make its socket in the `notify` directory of the host's user. Both builds of `cargo test`, the Nix build, the five machine tests of the flake, and the Go tests of the Runner and the Linker with this tether pass. A second host and aarch64 are not tried.
- **One layout or two?** Every task with a tether has the two namespaces, under any runtime, so that the wall of the table does not depend on the runtime and no code has two ways. The cost is the refusal of a UDP datagram by an ICMP error for every task, also one that never runs under gVisor. Is one layout right?
- **How does a refused UDP datagram show?** The table answers with an ICMP error, administratively prohibited, with the fact, so that a socket with a fixed peer learns of the refusal. The other form is a drop with the fact alone.
- **Does the row for the three capabilities of the container go?** The row of "What the container must be" stays. `tests/host/namespaces.sh` starts a task that holds `NET_ADMIN` and `NET_RAW`; it passes on one host. It does not try an interface that the task puts into the tether's namespace.
- **The cost of the pair.** One more hop for each packet, and one more namespace and one more interface for each task. `tests/host/cost.sh` measures a stream and 2,000 short connections. It ran twice with each layout on one host. The two namespaces gave 2410 and 4635 MiB/s, and 159 and 168 µs for a connection. One namespace gave 2913 and 3929 MiB/s, and 165 and 173 µs. The difference is within the noise of the measure.
- **One tether's namespace for a realm?** Each task has its own tether's namespace and its own four processes. The layout also permits one tether's namespace for all tasks of a realm, with one pair for each task. A realm's tasks run in one set of allowances, so the table would not differ between them. It would cost answers to these: which task an `in` allowance leads to, how a fact names its task, who starts and ends processes that outlive a task, and whether two tasks of a realm reach each other. A fault of the tether would then end the network of each task of the realm, and not of one. The task's side is the same in both.
- **No kernel stack on the task's side.** `runsc` has an experimental option that gives the sandbox's frames to a program over a unix socket. The gate would then need a TCP/IP stack of its own, which this RFC chose not to have.
- **The Runner's flag for a task under `sandbox`.** With the pair, sealab's Runner can give `runsc` no network flag, and the sentence of sealab's contract that a realm with a tether has the host's network stack can go. Neither is done.
