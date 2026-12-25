# rasta: reference

This document states what the program does, part by part, for a person who runs it with care or changes it.
`README.md` gives the first run. The RFCs in `rfcs/` give the problem, the mechanism and the language.
A task is the container that `rasta run` runs, and the island is its network namespace.

## The commands

It enforces each form of the language: `out tcp`, `out tls` and `out udp`, to a name and to a place, and `in tcp` and `in udp`. It answers DNS.
It reads and compares the whole language.

```
rasta check [--allow A]...
rasta within [--set A]... [--of B]...
rasta ranges
rasta up [--allow A]... [--facts FILE] --at PATH
rasta run [--allow A]... [--facts FILE] [--nameserver ADDR]... [--no-confine] -- podman run ARG...
```

- One option holds a set: allowances with a comma or a newline between them. An empty text is the empty set. A text outside the two forms gives one line on standard error and exit 2. The line names the allowance, and the text that works when `rasta` knows it.
- `check` prints the normal text of the set on one line, with `, ` between the allowances.
- `within` exits 0 when set A is within set B. It exits 1 when not, and names the first allowance of A that is within none of B.
- `ranges` prints the list of ranges that `public` leaves out.
- `up` makes an island and holds it: see "What `up` does".
- `run` runs one container in an island, and exits with podman's status. It exits 2 for a command or a set that it refuses, and 3 when the start fails, when a port of an `in` allowance is in use, or when a process of rasta ends.

## What `up` does

`rasta up` makes one island, binds it to the file `PATH`, and stays in the foreground for the life of the island.
It starts no container and no container runtime.
A supervisor starts it, gives `PATH` to a container as its network namespace, and ends the container when `rasta up` ends.

- It runs as root of a user namespace that is not the host's first one: `podman unshare rasta up …` puts it there. In any other case it exits with 2 and one line that says so. The identity map of the whole range in `/proc/self/uid_map` counts as the host's.
- `--allow` gives a set of allowances, and several add up. With none, the island opens nothing. `--facts FILE` names the file of the facts: see "The facts".
- `--at PATH` names the file of the island. The path is absolute, and its directory exists. The mount at `PATH` stands in the mount namespace of `rasta up`, which is podman's own under `podman unshare`. The host shows an empty file there.
- When `PATH` exists, `rasta up` replaces a mount of a network namespace, or an empty regular file of its own user. It refuses anything else with exit 3, also a symbolic link, and leaves it as it is.
- Two `rasta up` that live at one time need two paths. The second takes the first one's island from `PATH`, and nothing reports it: that is the caller's fault.
- It claims the ports of the set first, and then starts its four processes. A start that fails exits with 3 and a line on standard error, and leaves no `PATH`, no claimed port and no process. The last words of a process that fails stand before that line.
- When each process is confined and the island is bound, it sends `READY=1` to the socket that `NOTIFY_SOCKET` names, when that is set, and then writes the line `ready` to standard output. `NOTIFY_SOCKET` is an absolute path, or an abstract name after `@`. A message or a line that does not pass is a failed start. Standard output gets no other line.
- `SIGTERM`, `SIGINT`, `SIGQUIT` and `SIGHUP` end it with status 0, during the start too, and also when its caller ignores the signal. It ends its processes, frees the ports and removes `PATH`. A signal to its whole process group does the same: its four processes hold these signals back, and `rasta up` ends them.
- When one of its processes ends by itself, it ends the others in the same way, and exits with 3 and a line that names the process.
- It watches no parent. `podman unshare` passes no signal on, so a supervisor signals the process `rasta up` itself.
- After a `SIGKILL` of `rasta up`, the kernel kills the four processes, and the claimed ports are free. The container has no way out then. The file `PATH` stays, and a later `rasta up` with the same `PATH` replaces it.

## What `run` does with the command

- It refuses to run as root of the host: when `/proc/self/uid_map` is the identity map of the whole range. Run it as a plain user, with rootless podman.
- It refuses a command that names a network. It refuses `--privileged`. It refuses `-d`, `--detach`, `--restart`, `--pod`, `--cidfile`, and `--userns` and the id maps in a form that changes who owns what.
- It refuses each `--pid` but `private`: in a foreign pid namespace, the container's root signals processes of the host's user.
- `--cap-add` takes the capabilities of podman's default set, and no other: `CHOWN`, `DAC_OVERRIDE`, `FOWNER`, `FSETID`, `KILL`, `NET_BIND_SERVICE`, `SETFCAP`, `SETGID`, `SETPCAP`, `SETUID`, `SYS_CHROOT`. `NET_ADMIN`, `NET_RAW`, `SYS_ADMIN` and `ALL` reach the island.
- It refuses `--ulimit nofile` and `--ulimit host`: the task's limit of open descriptors is rasta's own choice.
- It reads each word after `podman run`, since it cannot tell where podman's options end. A word of the task's own command that equals one of these is refused too: write such a command inside `sh -c`.
- It adds `--network`, `--dns`, `--add-host`, `--rm`, `--cidfile`, `--cap-drop=NET_ADMIN,NET_RAW,SYS_ADMIN`, `--pid=private` and `--ulimit nofile=N:N`.
- N is the lower of 65,536 and a quarter of rasta's own hard limit of open descriptors. The kernel counts the descriptors that wait in unix sockets for each user, and refuses a pass of a socket above the sender's limit. With N, one task alone stops no pass between the processes of rasta. Tasks of one user add up: when the descriptors that they hold in flight pass rasta's own limit, no opening and no lookup of that user's tasks passes. Only a uid for each task closes that.
- What rasta holds: a task that runs keeps its openings and lookups while another task of the same user holds descriptors in flight up to N. Each process of rasta passes its sockets under rasta's own limit, which is at least four times N.
- What rasta does not hold: the start of a container beside such a task. The runtime passes a descriptor to the new container under that container's limit of open descriptors. Each task has the limit N, and the host's user already holds N in flight, so the start fails: `crun: sendmsg: Too many references`. This is a property of rootless podman with one user, with or without rasta, and rasta does not repair it. A task that runs before the other fills is not touched.
- It adds `--security-opt=seccomp=FILE` with the task's seccomp profile, in each run and before each word of the command. It refuses `--security-opt seccomp=unconfined`, a `--security-opt seccomp=` with no name, and `--seccomp-policy` with another value than `default`: see "The task's seccomp profile".
- It needs `XDG_RUNTIME_DIR`, as rootless podman does. It binds the island to a file below `$XDG_RUNTIME_DIR/rasta/`, passes that path to podman, and removes the file at the end.
- The container ends with `rasta`. On `SIGTERM`, `SIGINT`, `SIGHUP` or `SIGQUIT`, when podman ends, and when a process of rasta ends, it removes the container by its id with `podman rm --force --time 2`. A first process that ignores `SIGTERM` lives 2 seconds more, and is then killed. The removal runs in a process group of its own, so a second signal from the terminal does not reach it. When a removal at a signal or at the end of a process of rasta fails, `rasta` tries once more. `rasta` then exits with 128 plus the number of the signal, with podman's status, or with 3.
- `rasta run` is two processes: the one that the caller starts, and the same program again under `podman unshare`, as root of podman's user namespace. The first passes these four signals to the second and waits for it. It exits when the container, the claimed ports and the island's file are gone. When `podman unshare` ends before the second, such as at a signal to the whole process group, the first waits until the second is gone, for 3 seconds at most. After that it removes the container itself, and the second may hold the claimed ports for a moment more. A `SIGKILL` of the first passes nothing: the second then ends the run by itself, within a second, and the first no longer waits for it.
- When the second is gone without its cleanup, such as after a `SIGKILL`, or does not end in those 3 seconds, the first ends the run: it removes the container by its id, the island's file and the profile's file. The four processes and the claimed ports go with the second. A `SIGKILL` of both leaves the container and the files.
- The run ends when the process that started `rasta` ends: the second process watches the first and the parent of the first. So a supervisor that dies leaves no container.
- A closed terminal sends `SIGHUP`, and the run ends. It ends under `nohup` too, when the shell that started it ends with the terminal. A run that `setsid` starts from a shell goes on: it has no terminal, and the process that started it is gone before the watch begins (tried).
- TCP and UDP to port 53 open under no allowance. The gate answers DNS over UDP. DNS over TCP is not built.
- A task has at most 4,096 openings at one time: connections out, connections in, and UDP flows. Each process raises its soft limit of open descriptors to the hard limit. A hard limit below 8,512 lowers the bound, and the opener says so at its start.
- Peers hold at most half of that bound, over all `in` allowances: 2,048 connections and flows. The other half is for the task alone. The task may hold the whole bound, and each new peer is then refused.
- At the bound, a new connection or flow of the task replaces the flow of the task that rests longest, and is refused when there is none. It never replaces a flow of a peer.
- At the bound of peers, or at the whole bound, a new flow of a peer replaces the flow of a peer that rests longest, and is refused when there is none. It never replaces a flow of the task. A connection of a peer replaces nothing: it is reset. Each refusal is a fact with the `why` `full`. An idle connection of a peer has no limit of time, so admitted peers can keep other peers out.
- The mover has two threads for each connection and one for each flow, each with a stack of 64 KiB. 4,096 connections need 8,192 threads of the mover, and 4,096 flows need 4,096. The opener has one thread for an opening while it starts, and none after. A thread of the opener or the mover stays 2 seconds for the next connection, and then ends. The host's user needs room for these threads (`ulimit -u`, and `TasksMax` of its slice).
- The gate's listener holds 4,096 connections that wait for the gate's `accept`. The accepted socket passes to the opener with the gate's first record of the connection. The opener reads no byte of it, and closes it with a refusal. The gate keeps its own descriptor of the socket for the look at a ClientHello and for the alert of a refusal, and closes it at the opener's word.

## The task's seccomp profile

The island holds IP traffic alone. A socket of another family passes beside it: two containers with no network exchange bytes over `AF_VSOCK` under podman's default profile.

- `rasta run` writes a profile to `$XDG_RUNTIME_DIR/rasta/seccomp-PID.json`, gives it to podman, and removes the file at the end. The profile serves x86_64 and aarch64, and podman takes the architecture of its host alone from it. On another machine the start ends with one line and exit 3.
- Under the profile, `socket` and `socketpair` succeed for `AF_UNIX`, `AF_INET`, `AF_INET6` and `AF_NETLINK`, and fail with `EAFNOSUPPORT` for each other family. A socket of `AF_INET` or `AF_INET6` has protocol 0, 1 (ICMP), 6 (TCP), 17 (UDP) or 58 (ICMPv6): each other protocol, such as SCTP or MPTCP, fails with `EPROTONOSUPPORT`. `unshare` and `clone` with `CLONE_NEWUSER` fail with `EPERM`. `keyctl` fails with `EPERM`: the containers of one user of the host share that user's keyring, and exchange bytes through it. `add_key` and `request_key` fail with `ENOSYS`. `clone3`, `socketcall` and the three calls of `io_uring` fail with `ENOSYS`. A thread that makes a 32-bit call ends.
- The profile is podman's default for a container with no capability, with those changes. A call that the default permits under a capability fails with `EPERM`, also when the command adds the capability: `chroot` fails, though podman gives `CAP_SYS_CHROOT` to each container.
- `rasta`'s option stands first among podman's options in each run. Of two profiles among its options, podman takes the last. So a command that names a profile among podman's options, with `--security-opt seccomp=FILE`, gets its own profile, and nothing reports it.
- A word behind the image is the task's argument, and podman takes no profile from it: `podman run IMAGE tool --security-opt seccomp=x` runs under `rasta`'s profile.
- A profile of the command must hold what the island does not:
  - each `socket` and each `socketpair` of another family than the four fails, also a family above the highest that the profile names;
  - `socketcall` fails, and the profile permits no 32-bit architecture, where a filter cannot read the family of a socket;
  - `io_uring_setup`, `io_uring_enter` and `io_uring_register` fail: a ring makes a socket with no check of seccomp;
  - `unshare` and `clone` with `CLONE_NEWUSER` fail, and `clone3` fails, since a filter cannot read its flags.
- A program that asks for MPTCP first falls back to TCP under `EPROTONOSUPPORT`: Go 1.27 does (tried).
- crun keeps each filter that it compiles, below `$XDG_RUNTIME_DIR/crun`, and the key of that cache leaves out the errno of a rule (crun 1.21, tried). A profile that differs from an earlier one in an errno alone fails its calls with the earlier errno. The calls that fail are the same.
- `rasta` does not read a profile of the command. It refuses `seccomp=unconfined`, which is no filter, and a profile with an empty name. It reads each word after `podman run` for these two, also a word behind the image. It refuses `--seccomp-policy=image`, under which the image names the profile, and the task made the image.
- `examples/podman/seccomp.json` is derived from `seccomp.json` of containers/common, which has the Apache License 2.0. `NOTICE` states the origin and the changes, and `LICENSE-APACHE` holds the license.

## UDP

- A flow is the datagrams between one port of the task and one address and port outside. The opener decides a flow at its first datagram, as it decides a connection: `out udp` to a name, to `public`, to `host` or to a prefix.
- All flows of one port of the task leave from one port of the host. The port is free again when its last flow ends.
- A flow ends 30 seconds after its last datagram, or 300 seconds when both sides have sent.
- The island lets a UDP port pass when an `out udp` allowance names it, and rejects each other port at once. UDP to port 443 needs an `out udp` allowance of its own: `out tls` gives none.
- The opener asks for the route to the far end of each living flow again, every 2 seconds. A flow whose far end became an address of the host ends, with an `error` in its `close`. A flow that a `host` allowance gives stays.
- A datagram has at most 65,535 bytes. The gate keeps no datagram of a refused flow, and asks the opener again after 5 seconds.
- The island's socket of a flow takes the datagrams of its one peer: the gate connects it, and attaches a filter of the kernel that passes the peer's source address and port alone. Before the connect ends, the kernel may give the socket a datagram of another source. The gate reads out what the new socket holds, at most 1,024 datagrams: one of another source starts a flow of its own, and one of the peer follows the first datagram of the flow.
- The host's socket of a flow takes the datagrams of its one far end too. The opener attaches the same kind of filter before it binds the socket, and then connects it. Between the bind and the connect, the kernel may give the socket a datagram of another source, and the filter drops it. Such a datagram is lost. On a port of the task's own flows it is a stranger's, which the opener drops in each case, and its `refuse` fact is lost with it. On a claimed port it can be the first datagram of a new peer, which must send again.
- No wall behind holds UDP: Landlock says nothing of it. A captured opener sends a datagram anywhere.

## Ingress

- `rasta run` binds each port of an `in` allowance before it starts anything else: on `0.0.0.0` and on `[::]`, for TCP or for UDP. A port in use ends the run with exit 3 and a line that names the port. A second task that claims the port does not start.
- The opener accepts each peer and checks its address against the set. It resets a stranger at once. For an admitted peer, the gate connects to the task at the same port, from the peer's own address and port: the task sees who calls.
- A peer on the host shows as `10.255.255.1` or `fd00:7261::1`. Only `from host` admits it: a prefix that holds an address of the host admits no peer of the host.
- For UDP, `from host` admits a datagram only when it arrived by the loopback interface, as each datagram of the host to itself does, also to an outside address of the host. Another machine can write an address of the host as its source. The kernel drops such a datagram at the claimed port, and no fact says so. The filter behind this holds the addresses that the host has at the start of the run, 256 of each family at most. A peer on the host with an address that the host got later is refused, with the `why` `late-address`: it reaches the task at `127.0.0.1` or `::1`. An address that the host has lost since the start admits no peer from outside.
- Two UDP peers on the host with one source port, such as `127.0.0.1:6000` and `127.0.0.2:6000`, would show as one. The opener refuses the second while the flow of the first lives.
- The task listens on `0.0.0.0`, or on `[::]` for peers with an IPv6 address. A task that does not listen resets the peer.
- For `in udp`, each peer is a flow, with the limits of a flow. Answers leave the host from the claimed port. A datagram of the task's own from the claimed port, to a peer that `out udp` permits, leaves from the claimed port too.
- The claimed UDP socket and the sockets of its flows share the port by `SO_REUSEPORT`, which the opener sets after the bind. A program of the same user of the host that sets the option can bind the port too. A second `rasta run` does not set it, and fails.

## The facts

- With `--facts FILE`, the facts go to the file, one line of JSON each, and the container's standard error passes as it is.
- Without it, `rasta` writes no fact. The container's standard error is its own in each case.
- An `open`, a `close` and a `refuse` have `dir` (`out`, `in`) and `proto` (`tcp`, `tls`, `udp`). An `open` names the allowance that permits it. A `close` counts the bytes each way.
- A packet that the island's table refuses gives a `refuse` with `"by":"table"`: `{"t":…,"ev":"refuse","dir":"out","proto":"tcp","addr":"1.1.1.1","port":22,"why":"no-allowance","by":"table"}`. Its `proto` is `tcp`, `udp` or `other`. A fact with `other` has no `port`: a ping, another protocol, or a packet whose port stands behind its first 64 bytes. A packet of the kernel's own gives no fact.
- The island gives a ping socket to a process of group 0, as podman's default does in a container's own network. The table refuses the echo request, so a ping fails with "operation not permitted" and leaves a fact.
- The table logs 200 refused packets at once, and 100 more in each second. It rejects each packet over that, and counts none. The rate of refusals below holds for what the table logs.
- A `refuse` has a `why`. Beside those of a decision: `full` (the bound), `peer-address` (a peer whose address the island cannot take), `no-socket` (no socket for the flow or for the peer), `no-flow` (a datagram at a port of the task's flows from a stranger), `peer-taken` (a UDP peer on the host with the source port of another whose flow lives), `late-address` (a UDP peer on the host with an address that the host got after the start of the run).
- A fact has `ev`: `open`, `close`, `refuse`, `resolve` (a lookup that the opener answered) `refuse-name` (a lookup that it refused) or `left-out` (a count of the facts of UDP flows that a rate left out).
- Refusals and lookups have one rate together: 50 at once, then 10 each second. A fact `"ev":"refuse","why":"left-out","count":N` counts those that the rate left out. A task makes each of them with one packet.
- The `open` and the `close` of a UDP flow have a rate of their own for each `dir`: 100 at once, then 20 each second, for `in` and for `out`. A flow costs one datagram, and an outside peer sends that under any source. Peers take nothing from the rate of the task's own flows. A fact `"ev":"left-out","dir":"in","proto":"udp","count":N` counts the opens and closes of that `dir` that the rate left out, so an `open` may stand without its `close`, and a `close` without its `open`. The `open` and the `close` of a TCP connection have no rate: each costs a real connection.
- Above the rate, the facts count the flows of a task and do not name them. Under a wide allowance, such as `out udp to public:1-65535`, a task empties the rate with cheap flows, and no fact then names the destination of its next flow. An allowance that names its destinations keeps the record whole: each flow that the facts count goes to one of the destinations that the set names.
- `rasta` sets no bound on the size of the file: the supervisor owns the file.

## The processes

`rasta run` starts four processes, each as this binary again.

| Process | Does | Holds after its confinement |
|---|---|---|
| gate | takes what the island's kernel hands over; reads a ClientHello, DNS questions, and the headers of each packet that the table refused | `CAP_NET_ADMIN` in the island; sockets of the island alone; the socket of the table's log |
| opener | decides each opening and connects it; accepts the peers of a claimed port; writes the facts | TCP to the ports of the set, and no TCP bind; the claimed sockets; no socket of an opening that moves |
| mover | copies the bytes of each connection and the datagrams of each flow | the pairs of sockets that the opener passes; it makes no socket and names no address |
| resolver | asks the host's nameservers | for each question, one socket to a nameserver, which the opener made |

Each process confines itself after its setup and before it reads its first input:

- no new privileges, no dump, and no capability but the gate's;
- Landlock, ABI 6 or later: no file opens, no signal and no abstract unix socket leaves the process, and TCP connects to the stated ports alone;
- a seccomp allow list. Each other call kills the process, and the kernel logs the kill: look for `type=SECCOMP` in the audit log, or for `audit:` in `dmesg`, with the number of the call.

Each process starts with an empty environment. The gate alone gets `PATH`, for `ip` and `nft`.
Standard input and standard output of each process are `/dev/null`, and standard error is a pipe to `rasta`.
`rasta` copies each line of that pipe to its own standard error, with `rasta NAME: ` before it and each byte outside printable ASCII as `\xNN`. It copies at most 512 bytes of a line and 100 lines of a process, and writes how many it left out.
No process holds a descriptor of the caller but the file of `--facts` and the claimed sockets, which the opener holds.

The descriptors that a process holds after its confinement, by kind:

| Process | Kinds | What they are |
|---|---|---|
| gate | `null`, `pipe`, `unix`, `netlink`, `tcp`, `udp` | the socket of records to the opener; the socket of the table's log; the island's two TCP listeners and two UDP sockets; the accepted socket of a connection, until the opener's word; the socket of a flow or of a peer, until it passes |
| opener | `null`, `pipe`, `unix`, `netlink`, `file`, `tcp`, `udp` | the sockets of records to the gate, the mover and the resolver; the netlink socket of routes; the file of `--facts`; the claimed sockets; one UDP socket for each port of the task's flows; the sockets of an opening, until they pass to the mover |
| mover | `null`, `pipe`, `unix`, `tcp`, `udp` | the socket of records to the opener; the two sockets of each connection and of each flow |
| resolver | `null`, `pipe`, `unix`, `udp` | the socket of records to the opener; the socket of a question, until its answer |

`null` is `/dev/null`: descriptors 0 and 1, and the opener's place for facts without `--facts`. `pipe` is descriptor 2 alone. `tests/host/slice3.sh` lists each descriptor of each process, and fails on a kind that this table does not name.

The filter of a process permits `socket` for TCP and UDP of IPv4 and IPv6 alone, in the gate and the opener; the mover and the resolver make no socket.
It permits `setsockopt` for these options alone:

| Process | Options |
|---|---|
| gate | `SO_REUSEADDR`, `IP_TRANSPARENT`, `IPV6_TRANSPARENT`, `SO_ATTACH_FILTER`, `SO_RCVTIMEO`, `SO_SNDTIMEO`, `TCP_NODELAY`, `SO_LINGER` |
| opener | `SO_REUSEPORT`, `IPV6_V6ONLY`, `SO_ATTACH_FILTER`, `SO_SNDTIMEO`, `SO_RCVTIMEO`, `SO_OOBINLINE`, `TCP_NODELAY`, `TCP_USER_TIMEOUT`, `SO_LINGER` |
| mover | `SO_LINGER` |
| resolver | `SO_RCVTIMEO` |

It permits a send with the flags that the process uses, and with no other: `MSG_NOSIGNAL`, with `MSG_DONTWAIT` in the opener and the mover, and no flag in the gate's `sendto`. So no send connects a socket with `MSG_FASTOPEN`.
The gate's filter has one `fcntl`: a second descriptor of an accepted socket, which passes to the opener.

The gate reads the log of the island's table from a socket of `NETLINK_NETFILTER`, which it opens before its confinement. Its seccomp list permits no socket of netlink after that.
A captured gate can write to the held socket. It holds `CAP_NET_ADMIN` in the island, so it can change the island's table: it can end the refusals, the hand-over, and the last chain's drop, and it reaches the kernel's code for netfilter over netlink.
The island has no interface to the outside, so no packet leaves by that. A captured gate could already drop or answer each packet of the task.

A step that fails ends the process and the run, with the step and the kernel's error.
A kernel with no Landlock, or with an ABI below 6, runs no task.
`--no-confine` skips the confinement, for debugging alone.

The feature `misbehave` builds a binary whose processes attempt, on purpose, what a captured process would: see `src/misbehave.rs`.
No release build has the feature.

The opener asks the host's kernel for its route to each address, with the protocol and the port of the opening, over one netlink socket that it holds from its start. It asks for routes alone. The kernel also lists the host's links, addresses, neighbours and rules on such a socket, and a captured opener reads them.

A task reaches the host's loopback under `out tcp to host:PORT` or `out udp to host:PORT`. It dials `host.rasta.internal`, `10.255.255.1` or `[fd00:7261::1]`.

The host must hold `podman`, `ip` and `nft`.

## Tests

- `cargo test` runs everything that needs no island. It starts the opener, the mover and the resolver as confined processes, and runs the gate's code under the gate's filter. It needs a kernel with seccomp and Landlock ABI 6.
- `cargo test --features misbehave` adds the attempts of a captured opener, mover and resolver.
- `cargo test --release --test confined the_cost -- --ignored --nocapture` measures 2,000 short connections through the confined opener and mover.
- The scripts below `tests/host/` run on a host with podman. `tests/host/run.sh` starts each of their containers: it starts `rasta up`, waits for `ready`, runs podman with what the container must be, and ends both. It is for these scripts and the walk alone, and checks no option of its caller.
- `tests/host/up.sh RASTA IMAGE` holds `rasta up` itself: a `PATH` that it refuses; the end at each of the four signals, at a signal to its process group, and at the kill of each of its processes, with no `PATH`, no claimed port and no process left; a port in use; `READY=1` at both kinds of socket; the first connection of a container that starts after `ready`; and a `SIGKILL` under a container that lives on, which then has no way out.
- `tests/host/slice1.sh RASTA IMAGE` holds steps 1, 2 and 3 of "Done" in RFC 0001.
- `tests/host/slice3.sh RASTA RASTA_MISBEHAVE IMAGE` runs `slice1.sh`, and holds step 8: the mover, the confinement and the descriptors of each process, and the build that misbehaves. `RASTA_MISBEHAVE` is a binary of `cargo build --release --features misbehave`, from a target directory of its own.
- `tests/host/slice26.sh RASTA IMAGE` runs alone, and holds step 7 and the profile: one fact for a refused TCP port, a refused UDP port and a ping; the rate of the facts under 1,000 refused connections; and, in a task, the socket families, `unshare(CLONE_NEWUSER)`, `io_uring_setup` and a fetch.
- `tests/host/slice45.sh RASTA IMAGE [RASTA_MISBEHAVE]` runs `slice1.sh`, or `slice3.sh` with the third argument, and holds steps 4 and 5: UDP out, the claim of a port, peers from the host, and 500 flows beside 200 inbound connections. It also makes 2,000 connections one after the other, starts a task that then fetches a page and resolves a name beside one that holds descriptors in flight up to its limit, and notes whether a third container starts beside the full one.
- `tests/host/slice7.sh RASTA IMAGE` runs alone, and holds what the others leave out: a stranger that floods a claimed UDP port while flows start; `keyctl` and the protocols of a socket; the size of the facts of 3,000 flows; the fact of a flow of the task after 300 flows of peers; the bound of peers; the host at its own outside addresses, and two host peers with one source port.

## The walk

`demo/walk.sh RASTA IMAGE [STEP...]` walks lines 1 to 8 of "Done" in RFC 0001 on a host with rootless podman.
IMAGE holds `sh`, `curl` and `python3`.
The script shows each command before it runs it, and says after it whether the outcome is the one that the line states.
Step 8 needs `RASTA_MISBEHAVE`, a build with the feature `misbehave`.
