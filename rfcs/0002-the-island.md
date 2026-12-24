# RFC 0002: the island

This RFC gives a design for RFC 0001.
Nothing in it is built.
"Tried" marks what a trial on one host showed: Linux 7.0, rootless podman 5.7, crun 1.21, nftables.

## Summary

- The task's network namespace has no interface to the outside. Nothing leaves it but through a process that holds a socket on each side.
- The kernel of that namespace ends every TCP connection and every UDP datagram of the task, and hands each one, with its destination, to a process of ours (tried).
- A process on the host's network decides each opening by the allowances, opens it, and moves the bytes. It inspects none of them.
- rasta parses no packet. It has no user-mode network stack, no tun device and no `pasta`.

## Terms

- **island**: the task's network namespace. It holds `lo` and a dummy interface, and no interface to the outside.
- **gate**: the piece in the island. It takes what the kernel hands over, and reads the first bytes of a connection and the task's DNS questions.
- **opener**: the piece on the host's network. It holds the allowances and every socket of the host.
- **resolver**: the piece that asks the host's nameserver and reads its answers.

## The pieces

| Piece | Where | Holds | Reads | Its capture gives |
|---|---|---|---|---|
| gate | the island; a user namespace of this task alone; `CAP_NET_ADMIN` there | the island's sockets; one socket to the opener | a ClientHello; DNS questions; the addresses of a first datagram | requests to the opener, which the allowances bound; the island's own tables |
| opener | the host's network; no capability; an empty root; seccomp; Landlock | the allowances; each socket of the host for this task; the island sockets that the gate passes | records of fixed form from the gate and the resolver | sockets of the host, within "The wall behind" |
| resolver | as the opener, with no call that makes a socket | one connected socket for each nameserver | DNS answers | false addresses for a name |

- A socket passes from the gate to the opener, and never back. No socket of the host enters the island's side: a socket of the host in a task's reach reconnects anywhere (tried).
- The island belongs to a user namespace of its own, below podman's. The gate's capability covers one island and no other task (tried: podman joins such a namespace).
- Each task has its own island and its own three pieces (R10).
- Every piece is Rust. The parsers of a ClientHello, of a DNS question and of a DNS answer hold no `unsafe` (R8).

## The start

1. `rasta` parses the allowances. A text that fails, or a set that is not within the set that a supervisor names, ends the start.
2. It binds each port of the host that an `in` allowance claims, with no reuse option. A port in use ends the start, so two tasks never share a claim.
3. It makes the island in a new user namespace, with `lo`, a dummy interface, a default route for each family that the host routes, and one nftables table.
4. It makes the gate's sockets in the island: a transparent TCP listener for each family, a transparent UDP socket, and a listener for DNS.
5. It starts the resolver, the opener and the gate. Each confines itself and then reports.
6. It starts podman with `--network=ns:PATH`, or prints the path for a supervisor.

When a piece ends, the rest end, and the task has no network.
No failure opens a path, because the island has no way out.

## TCP

1. A program calls `connect`.
2. A chain of the table resets at once a connection to a port, or to a class of address, that no allowance can match.
3. The kernel hands every other connection to the gate's listener by `tproxy`, with no address translation. The accepted socket's own address is the destination (tried, both families).
4. The gate sends the opener the record `tcp ADDRESS:PORT`. Where an allowance needs it, the gate first looks at the ClientHello without consuming it and adds the server name.
5. The opener decides. It refuses loopback and each address of the host, whatever the record says, unless an allowance says `host`. It asks the kernel which addresses are the host's at that moment.
6. On a yes, the gate passes the accepted socket, and the opener connects a socket of the host and copies bytes each way. An end or a reset of one side becomes the same on the other.

A program reads its peer's true address, because the island's kernel answered as that address (tried).

| Refusal | What the program sees |
|---|---|
| a port or a class of address outside every allowance | `connect` fails at once with "connection refused" |
| a name outside every allowance | the lookup fails at once |
| a ClientHello with a server name that no allowance names | a TLS alert, then the close |
| any other refusal, and a far host that is down | `connect` succeeds, then a reset |

## Names

- The gate is the island's nameserver. The table sends a DNS packet for any server to it.
- The opener answers a question only for a name that an allowance needs. The resolver asks the host's nameserver, and the opener drops each address that is not public.
- The task gets the true addresses. The opener records name to addresses for the life of the task.
- `tls` to a name: the server name of the ClientHello must match the allowance. The opener connects to an address that it resolved itself for that name, never to an address that only the task chose.
- `tcp` or `udp` to a name: the task's address must be in the opener's record for a matching name.
- Records of type HTTPS and SVCB get an empty answer, so an honest client gets no configuration for Encrypted Client Hello and no hint of HTTP/3.
- **What a rule by name holds:** the connection ends at a public address that the host's nameserver gave for that name, on that port, and for `tls` its ClientHello names it.
- **What it does not hold:** which site behind a shared address answers. A request inside TLS can name another site of the same provider. Only opened TLS closes that, and RFC 0001 excludes it.

## UDP

1. The table marks each datagram of the task, and the kernel hands it to the gate's transparent socket with its destination (tried for IPv4).
2. For the first datagram of a flow, the gate makes a transparent socket of the island, bound to the destination and connected to the task's source, and passes it to the opener with the record `udp SOURCE DESTINATION`.
3. The opener decides, and keeps one socket of the host for each local port of the task. It copies datagrams between the two, and drops a datagram from a peer that the task did not send to, unless an `in` allowance admits it.

- The task sees each peer's true address and port.
- One local port of the task keeps one port of the host for all its peers, which hole punching needs.
- `https` means TCP. UDP to port 443 is refused at once, and a client falls back.
- No allowance reads a packet to find a protocol. An iroh endpoint gets `out https to` its relay's name, or `out udp to` a stated peer and `in udp` for the side that accepts.

## Ingress

- `in tcp 8080 from 192.0.2.0/24` claims port 8080 of the host for this task alone.
- TCP: the opener accepts, checks the peer's address, and resets a stranger before it reads a byte. For an admitted peer, the gate connects to the task from a transparent socket bound to the peer's true address, so the task's `accept` shows the true peer. If that fails its trial, the task sees the island's own address, never loopback, and the fact holds the peer.
- UDP: the opener checks the source of each datagram, and the task's answer leaves from the claimed port.
- `in` and `out` are separate. A peer that an `in` allowance admits gets answers; the task opens nothing to it without an `out` allowance.

## Allowances

```
set       = allowance *( (";" / newline) allowance )
allowance = "out" "https" [ "to" name *( "," name ) ]
          / "out" ( "tcp" / "udp" / "tls" ) "to" dest ":" ports
          / "in"  ( "tcp" / "udp" ) port [ "at" port ] [ "from" source ]
dest      = "public" / prefix / name / "*." name / "host" [ "@" address ]
source    = "any" / "host" / prefix
ports     = port [ "-" port ] / "*"
```

- `tls` is TCP whose first bytes are a ClientHello. `https` is `tls` to port 443, to `public` when no name is given.
- `public` is each address outside a fixed table of loopback, private, link-local, shared, multicast and reserved ranges, and of IPv6 forms that hold an IPv4 address. The table is part of the grammar.
- **Only `host` leads to the host** (R7). Alone it is the host's loopback, and `host@ADDRESS` is another address of the host. A prefix or `public` never matches an address that the host holds.
- **Union** is the two texts, one after the other (R2).
- **Within** reads the two texts alone (R3). Each allowance of A must be within one allowance of B: the same direction; `https` within `tls` within `tcp`; a range of ports within a range; a prefix within a prefix, or within `public` when it meets no range of the table; a name within itself, within a `*.` name above it, or within `public`; `host` within the same `host`.
- The check is sound and not complete. It refuses a range that only two ranges of B cover together.
- The grammar names no program. A bundle such as "iroh by its relay" is a set that a supervisor names.

## A supervisor

- Alone: `rasta run --allow 'out https to api.example.com' --facts FILE -- podman run IMAGE`.
- `rasta up` takes the set and a descriptor for the facts, and prints the island's path. `rasta within A B` exits 0 or 1.
- For sealab, a network word of the root takes a source `rasta:SET`. A maker lends a word as it is, or lends a narrower set of a word that it holds; the Linker runs the check before any task starts. A task takes a list of words, and its set is their union.
- The Runner makes the island and gives podman its path. No caller gives a path, and `ns:` stays refused as a source.
- No opening is a call of the supervisor. The traffic passes beside sealab's Linker, as it does today, and a restart of the Linker ends no connection.
- The pieces run in the task's own unit, so their CPU counts against the task.

## Facts

The opener writes one line of JSON for each decision, on a descriptor that it got at its start (R13).

```
{"t":"…","ev":"open","dir":"out","proto":"tls","addr":"203.0.113.9","port":443,"name":"api.example.com","rule":"out https to api.example.com"}
```

`ev` is `open`, `refuse`, `close`, `resolve` or `refuse-name`. A `close` adds the bytes each way and the time. A `refuse` adds why.

## The wall behind

- **The island** is the wall around the task: the kernel holds it, and a packet that misses every rule dies at the dummy interface (tried: the counter of packets that would leave stays at zero).
- **A captured gate** asks the opener for openings, and gets what the allowances give. One thing is the gate's word alone: the server name of a ClientHello.
- **A captured resolver** moves a name to another public address. The opener still refuses the host and every address that is not public.
- **A captured opener** is what R9 lacks. With no root, seccomp limits it to TCP and UDP sockets of IPv4 and IPv6, Landlock limits its TCP connections to the ports of the allowances, and the empty root gives it no file. It still reaches the host's own addresses on those ports, and any UDP address.
- The opener's inputs are small on purpose: a record of at most 64 bytes with a name of at most 253, the resolver's list of addresses, and payload that it copies and never inspects.
- One step by root closes the gap: a table of the host that matches the pieces' own uid and rejects every address of the host. This RFC does not require it.

## What programs lose

- `ping`, `traceroute`, and every protocol but TCP and UDP.
- The difference between a host that refuses and a host that is down: both give a reset after the connection.
- HTTP/3 under `https`; Encrypted Client Hello; a resolver that recurses from the root; `dig @SERVER`, which gets the host's nameserver's answer.
- Multicast and broadcast.
- A program's own TCP options and keep-alive end at the island's kernel.

Kept, against a proxy: git over SSH, a program that ignores proxy variables, and UDP.

## Size

About 4,600 lines of Rust, and as many of tests: an estimate.
The host must hold `ip` and `nft`.
`unsafe` stands in one module of system calls, and in no parser.

## The order of building

| Slice | Holds | Step of "Done" in RFC 0001 |
|---|---|---|
| 1 | the island, the gate, the opener and the resolver, unconfined; `tcp`, `tls` and `https` by address and by `public`; DNS | 1, 2 |
| 2 | names: the ClientHello, the record of names, the alert; facts | 3, 7 |
| 3 | `within`; the source `rasta:` in a supervisor | 6 |
| 4 | confinement of each piece; a build that misbehaves on purpose | 8 |
| 5 | UDP | 4 |
| 6 | ingress and the claim of a port | 5 |
| 7 | the loads of R11 | 9 |

## Open questions

- **The step by root.** Is one table of the host, set once by root, acceptable for the wall by address behind the opener? Without it, R9 holds against a captured gate and resolver, and not against a captured opener.
- **The factor of R11.** A proposal: 1.25 in time and 2 in CPU against `pasta`, on each load.
- **A refusal that needs a name** shows as a reset after the connection. The kernel can hold the first packet until the opener answers, at the price of a reader of packet headers in the island. Is the reset good enough?
- **The pieces' uids.** A sub-uid for each piece keeps a captured piece from the files and the processes of the host's user. Whether a piece keeps the capability it needs under a sub-uid is not tried.
- **A change of a set while a task runs.** A narrower set needs a new start today.
