# RFC 0004: a network namespace for the task alone

Status: a proposal.
Nothing of it is built.
RFC 0002 gives the mechanism of today, and this RFC changes one part of it: where the task is.
RFC 0001 and RFC 0003 do not change.

"Tried" marks what a trial on one host showed: Linux 7.0, rootless podman 5.7.0, crun 1.21, `runsc` release-20261226.0, nftables.
The trial used a stand-in for the gate, a transparent listener and a transparent dial, and no process of `sealab-tether`.
"Not tried" marks a step that the design needs and no trial has shown.

## Summary

- Today the task and the gate share one network namespace, and that namespace also holds the table.
- This RFC gives the task a network namespace of its own, joined to the tether's namespace by a veth pair.
  The task's namespace holds one end of the pair, an address and a default route, and nothing else.
  The tether's namespace holds the other end, the table and the gate's sockets.
- The task is then not in the namespace of the table, whatever capability it holds.
- A task under gVisor then uses gVisor's own network stack.
  Today it must use the network stack of the host's kernel.
- The interface of `sealab-tether up` does not change: it binds one namespace to `PATH`, and the container joins it.
  The allowances, the facts, the four processes and their confinement do not change.

## Terms

- **the task's namespace**: the network namespace that the container joins. It is the file at `PATH`.
- **the tether's namespace**: the network namespace of the gate, with the table. No file names it, and it lives as long as the gate.
- **the pair**: the veth pair that joins the two.

RFC 0002 calls the one namespace of today "the island".
This RFC does not use that word, because two namespaces now stand where the island stood, and the word says neither.
The build of this RFC takes the word out of the documents, the messages and the code of `sealab-tether`, and the two terms above take its place.
Before the build, "the island" of another document is the one namespace that holds the task and the gate.

## Why

**The table is in the task's namespace.**
RFC 0002 says: "The island is a wall only for a container that cannot change it."
The supervisor therefore must take `NET_ADMIN`, `NET_RAW` and `SYS_ADMIN` from the container, and the wall rests on that.
With a namespace for the task alone, the wall no longer rests on it: no capability in the task's namespace reaches the table of another namespace.

**gVisor's network stack cannot use the namespace of today.**
`runsc` gives a task a network stack of its own, which takes each interface of the namespace and reads and writes frames on it.
The namespace of today has `lo` and a dummy interface.
gVisor's stack sends the task's packets into the dummy interface, which discards them, and no rule of the table sees them (tried: each request times out, and an inbound peer is reset).
So a task under gVisor with a tether runs with `network=host` of `runsc` (tried: outbound and inbound work).
gVisor then makes the task's TCP and UDP socket calls on the host's kernel.
With a pair, gVisor's stack owns the task's end, and the host's kernel gets packets that gVisor made, and no socket call of the task.

## The layout

1. `sealab-tether up` makes both namespaces in podman's user namespace, as it makes the one of today (tried, under `podman unshare`).
2. It makes the pair in the tether's namespace and moves one end into the task's namespace (tried).
3. The tether's end has the addresses that stand for the host, `10.255.255.1` and `fd00:7261::1`.
   The task's end has `10.255.255.2` and `fd00:7261::2`, and the task's default route of each family leads to the tether's end.
   So the nameserver, `host.sealab.internal` and the task's own address keep their values.
4. The table is in the tether's namespace, and it acts on packets that arrive on the pair.
   It hands each outward connection of the task to the gate's transparent listener by `tproxy`, and a mark with a rule leads the packet to local delivery (tried for TCP over IPv4: the listener's own address on the accepted socket is the address that the task dialed).
5. The tether's namespace does not forward: forwarding is off, and a chain drops and counts each packet that would pass through.
   It has no interface but `lo` and its end of the pair, so no packet leaves it.
6. The tether's namespace sets `net.ipv4.conf.all.src_valid_mark` to 0 for itself.
   With 1, which one host has as its default, the kernel looks up the source of a marked packet in the table of the mark, finds a local route, and drops the packet as a martian (tried).
7. `sealab-tether up` binds the task's namespace to `PATH`.
   The supervisor's `podman run --network=ns:PATH` does not change (tried with crun; tried with `runsc` and no network flag).
8. For an admitted peer, the gate connects to the task from a transparent socket that is bound to the peer's true address, as today.
   The connection leaves by the pair, and a rule gives the task's answer back to that socket.
   The task's `accept` shows the true peer (tried for TCP over IPv4, with crun and with gVisor's stack).

## What changes for a task

- **A refused UDP datagram.** Today the send fails at once with "operation not permitted", because the table acts where the task sends.
  With a pair, the send succeeds, and the tether's namespace can only answer with an ICMP error, which a connected socket reads at its next call and an unconnected one does not read at all (not tried).
- **A refused TCP port.** The table still answers with a reset, so `connect` fails at once with "connection refused" (not tried from this side of the pair).
- **`ping` and each protocol but TCP and UDP.** Today each fails at the send. With a pair the packet leaves the task and the table drops it.
- Each other line of RFC 0002, "What programs lose", holds as it is.

## What changes for a supervisor

- Nothing of the command line of `sealab-tether up`, and nothing of the seat.
- The rows of RFC 0002, "What the container must be", stay until a task that misbehaves is tried.
  The row for `NET_ADMIN`, `NET_RAW` and `SYS_ADMIN` then says less: such a task changes its own addresses and routes and forges a source, and none of that reaches the table.
  What a forged source does to the gate, and to the facts, is not tried.
- For a task under `sandbox`, sealab's Runner gives `runsc` no network flag, and the sentence of the contract that a realm with a tether has the host's network stack goes.

## What the host's kernel sees

| Task | Today | With this RFC |
| --- | --- | --- |
| Under crun | the task's own socket calls, in the namespace of the table | the task's own socket calls, in a namespace with one interface |
| Under gVisor | TCP and UDP socket calls that gVisor makes for the task | frames that gVisor's stack made, read and written by gVisor on one packet socket |

For both, the kernel of the tether's namespace still ends each connection of the task at the gate, so its IP and TCP input code reads what the task sends.

## What it costs

- A change of the part of `sealab-tether` that makes the namespace and the table, and of each test and document of it.
  The gate, the opener, the mover and the resolver keep their work.
- One more hop for each packet, the pair. The cost is not measured.
- One more namespace and one more interface for each task with a tether.

## Not tried

- The real gate, table and facts in this layout.
- UDP, DNS and IPv6.
- The reset of a refused port and the log of a refused packet, from the input path.
- A task with `NET_ADMIN` or `NET_RAW` in its own namespace, and a build that misbehaves on purpose.
- The throughput and the processor time against the layout of today, for crun and for gVisor.
- The bounds of RFC 0002 and of `docs/reference.md`, "The bounds of an island".
- A second host and aarch64.

## Open questions

- **One layout or two?**
  Proposed: one, for every task with a tether, so that the wall of the table does not depend on the runtime and no code has two ways.
  The cost is the changed refusal of a UDP datagram for every task, also one that never runs under gVisor.
- **How does a refused UDP datagram show?**
  An ICMP error from the table, or a drop with a fact alone.
  Proposed: an ICMP error, administratively prohibited, with the fact, so that a connected socket learns of the refusal.
- **Does the row for the three capabilities of the container go?**
  Only a trial with a task that holds them can say.
  Proposed: the row stays in this step, and the build adds that trial as a test.
- **One tether's namespace for a realm?**
  In this RFC each task has its own tether's namespace and its own four processes, as today.
  The layout also permits one tether's namespace for all tasks of a realm, with one pair for each task, which the layout of today does not: tasks that join one namespace share its loopback and its ports.
  A realm's tasks already run in one set of allowances, so the table would not differ between them.
  It would cost answers to these: which task an `in` allowance leads to, how a fact names its task, who starts and ends processes that outlive a task, and whether two tasks of a realm reach each other.
  A fault of the tether would then end the network of each task of the realm, and not of one.
  Proposed: not in this RFC; the task's side is the same in both, so a later step can take it.
- **A third form: no kernel stack on the task's side.**
  `runsc` has an experimental option that gives the sandbox's frames to a program over a unix socket.
  The gate would then need a TCP/IP stack of its own, which RFC 0002 chose not to have.
  Proposed: not now.
