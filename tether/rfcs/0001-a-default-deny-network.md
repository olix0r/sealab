# RFC 0001: a default-deny network for a rootless container

The program that this RFC names `rasta` has the name `sealab-tether` now.

Status: this is the statement of the problem.
`sealab-tether` is built to answer it, and RFC 0002 describes it.
"Setting" and "Problem" describe the time before `sealab-tether`.
Line 9 of "Done" is open: R11 states no factor, and no test compares its loads with `pasta`.

This RFC states a problem, and what an answer must hold.
It chooses no mechanism.
"Prior art" and "Assessment" say whether existing programs suffice.

## Summary

A task is a rootless container that runs code we do not trust.
Its network is a set of allowances.
Nothing passes that no allowance names, in either direction.
Allowances add up, and a narrower set derives from a wider one.
The piece that enforces the set gives the task nothing when it is wrong or captured.

## Setting

- A supervisor starts each task as one rootless podman container. The first supervisor is [sealab](https://tangled.org/olix0r.net/sealab).
- The code in a task is an agent that may follow injected text, or a program with a bad dependency.
- A task holds no capability. It shares podman's user namespace with every other task of the host's user.
- Today a task has no network, or the network that `pasta` gives it.
- A supervisor lends a network to the work below it, and the work below lends it on. Nothing may hold more than what lent it.

## Problem

1. **A network is all or nothing.** `pasta` states protocols and ports of the host. It does not state destinations. A program that needs one host and one port holds the internet.
2. **Nothing combines.** A network is one value. "HTTPS, and the traffic of an iroh endpoint" has no form, and "what my parent holds, less one part" has none.
3. **Ingress has no statement of its own.** A forwarded port is an option of the helper, apart from what the task may reach.
4. **One program is the whole wall.** `pasta` reads every frame of a task, in C, in the network namespace of the host. The kernel repeats none of its rules behind it. A fault in it gives the task the host's loopback.
5. **No network is a wall against the host.** A task behind `pasta` reaches addresses of the host such as that of a VPN interface, and no option closes them.
6. **The supervisor learns nothing.** No record says which destination a task reached, or which was refused.

## Threat model

| Actor | What it controls |
|---|---|
| The code in a task | every system call of the task; the payload, the volume and the timing of its traffic; its DNS queries. Not the packet headers, while it holds no capability. |
| A remote peer | every byte that an allowed connection returns, and every packet that an ingress allowance admits |
| The network piece, wrong | a rule that it applies falsely, with no attacker |
| The network piece, captured | all that its process holds: its sockets, its capabilities, its files |

What we protect:

- the host's loopback and the other addresses of the host;
- the traffic and the names of every other task;
- the files and the authority of the host's user;
- the statement itself: a task reaches what its allowances name, and no more.

The kernel is trusted. A fault of the kernel is outside this RFC.

## Requirements

- **R1. Default deny.** With no allowance, a task sends nothing and receives nothing, DNS included.
- **R2. Allowances add up.** A network is a set of allowances, and its meaning is their union. No allowance removes what another gives.
- **R3. A narrower set derives from a wider one.** Whoever holds a set can lend a subset. A check that one set is within another needs no knowledge of the task.
- **R4. Egress and ingress.** Each allowance has a direction. A connection that a task accepts needs an allowance as one that it opens does.
- **R5. Names.** An allowance can name a host by its domain. The task's image holds no certificate of ours, so the piece opens no TLS.
- **R6. Carriers.** A program such as an iroh endpoint gets what it needs from general allowances, named as one bundle. No allowance claims to tell one program's UDP from another's: see "Prior art", "iroh".
- **R7. The host is closed.** No allowance reaches an address of the host unless it names the host.
- **R8. Memory safety.** The code that reads bytes that a task or a peer controls is memory-safe, or runs where its capture gives nothing beyond what the task already holds.
- **R9. A wall behind the piece.** A captured piece reaches no more than the task's allowances name. The kernel, or a second process that reads no traffic, holds that wall.
- **R10. Tasks stand apart.** One task's piece holds nothing of another task.
- **R11. Speed.** A model's token stream, a clone of a repository, a download of packages and a QUIC stream are not slower than behind `pasta` by more than a stated factor. The factor is an open question.
- **R12. The task needs no change.** A program runs as it would behind `pasta`. An answer that needs proxy variables states which programs it loses.
- **R13. Facts.** The supervisor reads, for each task, each connection opened and each refused, with the name where one is known.
- **R14. Rootless.** The answer runs as the host's user. An answer that needs root once says what root sets up and why.

## Allowances, by example

RFC 0003 gives the language. These examples show what it says.

| Allowance | Meaning |
|---|---|
| `out tls to public:443` | TCP port 443 to any public address, with a TLS ClientHello; the names it needs from DNS |
| `out tls to api.example.com:443` | the same, to that name alone |
| `out tcp to 192.0.2.7:22` | one address and one port |
| `out tcp to host:22` | port 22 of the host itself |
| `out udp to 192.0.2.7:4433` | UDP to one address and one port |
| `in udp 4433 from public` | datagrams from public addresses to port 4433 of the host, which this task alone claims |
| `in tcp 8080 from 192.0.2.0/24` | connections from that prefix to port 8080 of the host, which the task accepts on its port 8080 |

The first and the sixth together are a network. The second is within the first.

## Non-goals

- Reading or changing what a connection carries. A rule by name limits where a connection ends, not what it says.
- A defence against the kernel, or against the host's user.
- Bandwidth limits and fairness between tasks.
- A replacement of the container runtime.

## Prior art

Each line rests on a reading of the program's source or on a trial on one host: Linux 7.0, systemd 259, rootless podman 5.7 and crun 1.21.
"Tried" marks a trial.

### Programs

| Program | Language | What it gives | Where it stops |
|---|---|---|---|
| `pasta` | C, 30,000 lines | a careful user-mode network; no CVE on record | no rule for destinations; the whole wall in one process |
| `pasta` + nftables in the task's namespace | — | default deny by address and port, both directions; the task cannot change the rules (tried) | no names: one address serves many domains; no wall behind `pasta`; no set that narrows |
| `slirp4netns` | C | podman's other helper | 18 CVEs in libslirp, nearly all memory errors; no rules |
| `gvisor-tap-vsock`, gVisor's `netgofer` | Go | a user-mode stack in a safe language | a fixed deny list; no allow list, no name, no ingress |
| `presto-pasta` | Rust, 3,800 lines | `pasta`'s model as a library, with a callback for each flow | one author, five months old; the callback sees no name; egress only |
| Squid or Envoy behind a unix socket | C++ | HTTPS by name, with a check of the server name | the task needs proxy variables; no UDP; no SSH; no set that narrows |
| `sandbox-runtime`, `smokescreen` | TypeScript, Go | an allow list for agent sandboxes | no check of the server name (tried): a false name passes |
| `httpjail` | Rust | rules for each request | opens TLS with its own certificate; needs root |
| `bypass4netns` | Go | native speed by a swap of sockets | it puts a socket of the host in the task, which reconnects anywhere (tried) |
| libkrun's TSI | Rust | each socket call of a guest served by the VMM | a virtual machine; no rule hook |

### Mechanisms of the kernel

| Mechanism | Without root | What it says |
|---|---|---|
| nftables in a namespace that the supervisor owns | yes | addresses, ports, both directions; a redirect of every TCP connection, and a transparent proxy of every UDP datagram, to one process (tried) |
| A namespace with no interface to the outside | yes | nothing leaves but through a process that holds a socket on each side |
| Landlock (ABI 8 on Linux 7.0) | yes | TCP connect and bind by port. No address, no UDP; an MPTCP socket passes the rule (tried) |
| seccomp notification on `connect` | yes | works for a blocking socket; breaks a socket that is registered with epoll first (tried) |
| systemd's `IPAddressDeny=` and its kin | no | nothing in a user manager (tried) |
| cgroup BPF programs | root loads and pins once | address and port of each call of a cgroup, behind any network piece. Not tried |

### iroh

- No rule on UDP can mean "iroh and no other". A path that was punched shows no handshake, and any program can forge the marks of one that does.
- An endpoint that uses a relay alone opens no UDP socket. It needs HTTPS to one named host. A relay of our own admits listed keys.
- A direct path is UDP to one address and one port, and one port in for the side that accepts.
- So an iroh endpoint needs general allowances and no rule of its own.

### How rules read

Each line states one rule: TCP out to port 443 of one address.
The wording follows each tool's own documents, and no rule here was run.

| Tool | The rule | When no rule matches | When two rules match |
|---|---|---|---|
| pf | `pass out proto tcp from any to 203.0.113.9 port 443` | pass | the last one decides, unless one says `quick` |
| ufw | `ufw allow out proto tcp to 203.0.113.9 port 443` | the default policy: at installation, deny in and allow out | the first one decides |
| nftables | `ip daddr 203.0.113.9 tcp dport 443 accept`, in a chain with `hook output` | the policy of the chain, which is accept unless it is stated | the first verdict ends the chain |
| Kubernetes NetworkPolicy | `egress:`, `to:` an `ipBlock` of `203.0.113.9/32`, `ports:` TCP 443 | allow, until a policy selects the pod for that direction; then deny | they add up |
| Deno | `--allow-net=203.0.113.9:443` | deny | they add up, and a `--deny-net` overrides |
| rasta | `out tcp to 203.0.113.9:443` | deny | they add up |

- **A direction and an end are two things.** pf, ufw and NetworkPolicy state both: `out` or `egress` says who opens, and `to` or `from` says which end the rule names. rasta reads the same way.
- **Order carries meaning in the firewalls.** A reader of pf, ufw or nftables must read the rules around one rule. NetworkPolicy has no order and no deny, and its documents call the policies additive. rasta takes that property.
- **A name is not the same thing in each.** pf and nftables take a host name in the place of an address, and nftables documents that the system's resolver turns it into one. NetworkPolicy selects pods, namespaces and address blocks. Deno takes a host name and `*.` below one, as rasta does, and holds it inside its own runtime.
- **None of these rules states TLS.** Each names a transport or none. `tls` is a word of rasta alone in this list.

## Assessment

**No existing program meets the requirements, and a replacement of `pasta` in kind is the wrong program to write.**

- **What exists covers parts.** `pasta` with nftables gives R1, R4 and R12 by address. A proxy gives R5 for HTTPS, at the cost of R12. Nothing gives R2 and R3 in a form that a supervisor can lend, and nothing gives R9.
- **The gap is not a network stack.** Two trials show that the kernel of the task's own namespace ends every TCP connection and every UDP datagram of the task and hands it, with its destination, to one process. The namespace has no interface to the outside. A user-mode TCP/IP stack, in any language, parses packets for nothing.
- **What must be written is small.** A process in the task's namespace accepts what the kernel hands it. A process on the host decides each opening by the allowances and opens it, and a third moves the bytes. None parses a packet of the task's traffic. The estimate of a stack in Rust was 5,000 to 8,000 lines. The part that faces a task's bytes is a reader of one TLS ClientHello and of DNS questions.
- **Memory safety is then cheap, and matters less than place.** The process that reads a task's first bytes holds no socket of the host. The process that opens sockets of the host reads requests of a few fields, and no traffic. The process that moves the bytes can open nothing.
- **Speed decides nothing.** Every option moves more than 1 Gbit/s, and a chain of two joined processes measured 3.9 to 4.7 GiB/s.
- **R9 rests on a process that reads no traffic.** The task cannot leave its namespace, and the kernel holds that. The process that opens sockets of the host reads no traffic, and seccomp and Landlock confine it. A wall by address behind it, held by the kernel, needs one step by root.
- **A rule by name has a hard limit.** With a resolver of ours and a check of the server name, a connection ends at a host that serves the allowed name. On a shared address, the request inside TLS can still name another site. Only opened TLS closes that, and R5 excludes it.

RFC 0002 gives the mechanism, and RFC 0003 the language of allowances.

## Done

A demonstration on one host holds each line.

1. A task with no allowance resolves no name and opens no connection.
2. A task with `out tls to public:443` fetches a page over HTTPS, and fails at once on port 22, on plain HTTP and on the host's loopback.
3. A task with `out tls to` one name reaches that name, and fails when its ClientHello names another name at the same address. What the provider serves behind the allowed name is outside the wall.
4. A task with `out tls to public:443` and a UDP allowance does both; a task with the UDP allowance alone reaches its peer and fetches no page.
5. A task with an ingress allowance accepts a connection from the stated source and from no other, and a second task that claims the same port of the host does not start.
6. A set that is not within its source is refused before any task starts.
7. The supervisor shows each opened and each refused connection of a task.
8. A process of ours that is made to misbehave on purpose reaches nothing outside its task's allowances.
9. The loads of R11 run within the stated factor.
