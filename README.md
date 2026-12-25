# rasta

A default-deny network for a rootless container, with allowances that add up.

`rfcs/0001-a-default-deny-network.md` states the problem and what an answer must hold.
`rfcs/0002-the-island.md` gives the mechanism.
`rfcs/0003-allowances.md` gives the language of allowances.

## Build

- `cargo build --release` gives `target/release/rasta`. The host must then hold `ip` and `nft`; podman is the host's in each case.
- `nix build` gives the same program with Nix's own `ip` and `nft` on its path.
- `tests/host/` holds the tests that need podman and an island; `cargo test` runs the others.

## What is built

Slices 1 to 5 of RFC 0002, "The order of building", and the profile of slice 6: the island, the facts of its table's refusals, four processes that confine themselves, UDP out, the claim of a port, and the task's seccomp profile.
It enforces each form of the language: `out tcp`, `out tls` and `out udp`, to a name and to a place, and `in tcp` and `in udp`. It answers DNS.
It reads and compares the whole language.

```
rasta check [--allow A]...
rasta within [--set A]... [--of B]...
rasta ranges
rasta run [--allow A]... [--facts FILE] [--nameserver ADDR]... [--no-confine] -- podman run ARG...
```

- One option holds a set: allowances with a comma or a newline between them. An empty text is the empty set. A text outside the two forms gives one line on standard error and exit 2. The line names the allowance, and the text that works when `rasta` knows it.
- `check` prints the normal text of the set on one line, with `, ` between the allowances.
- `within` exits 0 when set A is within set B. It exits 1 when not, and names the first allowance of A that is within none of B.
- `ranges` prints the list of ranges that `public` leaves out.
- `run` runs one container in an island, and exits with podman's status. It exits 2 for a command or a set that it refuses, and 3 when the start fails, when a port of an `in` allowance is in use, or when a process of rasta ends.

## What `run` does with the command

- It refuses a command that names a network. It refuses `--privileged`, and `--cap-add` of `NET_ADMIN`, `NET_RAW`, `SYS_ADMIN` or `ALL`: each reaches the island. It refuses `-d`, `--detach`, `--restart`, `--pod`, `--pid=host`, `--cidfile`, and `--userns` and the id maps in a form that changes who owns what.
- It reads each word after `podman run`, since it cannot tell where podman's options end. A word of the task's own command that equals one of these is refused too: write such a command inside `sh -c`.
- It adds `--network`, `--dns`, `--add-host`, `--rm`, `--cidfile` and `--cap-drop=NET_ADMIN,NET_RAW,SYS_ADMIN`.
- It adds `--security-opt=seccomp=FILE` with the task's seccomp profile, unless the command names a profile. It refuses `--security-opt seccomp=unconfined`, and `--seccomp-policy` with another value than `default`: see "The task's seccomp profile".
- It needs `XDG_RUNTIME_DIR`, as rootless podman does. It binds the island to a file below `$XDG_RUNTIME_DIR/rasta/`, passes that path to podman, and removes the file at the end.
- The container ends with `rasta`. On `SIGTERM` or `SIGINT`, when podman ends, and when a process of rasta ends, it removes the container by its id with `podman rm --force`. It then exits with 128 plus the number of the signal, with podman's status, or with 3.
- TCP and UDP to port 53 open under no allowance. The gate answers DNS over UDP. DNS over TCP is not built.
- A task has at most 4,096 openings at one time: connections out, connections in, and UDP flows. Each process raises its soft limit of open descriptors to the hard limit. A hard limit below 8,512 lowers the bound, and the opener says so at its start.
- At the bound, a connection is reset, and a new flow replaces the flow that rests longest. A connection also replaces a resting flow when one exists.
- The mover has two threads for each connection and one for each flow, each with a stack of 64 KiB. 4,096 connections need 8,192 threads of the mover, and 4,096 flows need 4,096. The opener and the gate have one thread for an opening while it starts, and none after. The host's user needs room for these threads (`ulimit -u`, and `TasksMax` of its slice).

## The task's seccomp profile

The island holds IP traffic alone. A socket of another family passes beside it: two containers with no network exchange bytes over `AF_VSOCK` under podman's default profile.

- `rasta run` writes a profile to `$XDG_RUNTIME_DIR/rasta/seccomp-PID.json`, with the architecture of the host, gives it to podman, and removes the file at the end. It has a profile for x86_64 and for aarch64. On another machine the start ends with one line and exit 3.
- Under the profile, `socket` and `socketpair` succeed for `AF_UNIX`, `AF_INET`, `AF_INET6` and `AF_NETLINK`, and fail with `EAFNOSUPPORT` for each other family. `unshare` and `clone` with `CLONE_NEWUSER` fail with `EPERM`. `clone3`, `socketcall` and the three calls of `io_uring` fail with `ENOSYS`. A thread that makes a 32-bit call ends.
- The profile is podman's default for a container with no capability, with those changes. A call that the default permits under a capability fails with `EPERM`, also when the command adds the capability: `chroot` fails, though podman gives `CAP_SYS_CHROOT` to each container.
- A command that names a profile, with `--security-opt seccomp=FILE`, keeps it, and `rasta` adds none. Such a profile must hold what the island does not:
  - each `socket` and each `socketpair` of another family than the four fails, also a family above the highest that the profile names;
  - `socketcall` fails, and the profile permits no 32-bit architecture, where a filter cannot read the family of a socket;
  - `io_uring_setup`, `io_uring_enter` and `io_uring_register` fail: a ring makes a socket with no check of seccomp;
  - `unshare` and `clone` with `CLONE_NEWUSER` fail, and `clone3` fails, since a filter cannot read its flags.
- `rasta` does not read a profile of the command. It refuses `seccomp=unconfined`, which is no filter. It refuses `--seccomp-policy=image`, under which the image names the profile, and the task made the image.
- `src/task-seccomp.json` is derived from `seccomp.json` of containers/common, which has the Apache License 2.0. `NOTICE` states the origin and the changes, and `LICENSE-APACHE` holds the license.

## UDP

- A flow is the datagrams between one port of the task and one address and port outside. The opener decides a flow at its first datagram, as it decides a connection: `out udp` to a name, to `public`, to `host` or to a prefix.
- All flows of one port of the task leave from one port of the host. The port is free again when its last flow ends.
- A flow ends 30 seconds after its last datagram, or 300 seconds when both sides have sent.
- The island lets a UDP port pass when an `out udp` allowance names it, and rejects each other port at once. UDP to port 443 needs an `out udp` allowance of its own: `out tls` gives none.
- A datagram has at most 65,535 bytes. The gate keeps no datagram of a refused flow, and asks the opener again after 5 seconds.
- No wall behind holds UDP: Landlock says nothing of it. A captured opener sends a datagram anywhere.

## Ingress

- `rasta run` binds each port of an `in` allowance before it starts anything else: on `0.0.0.0` and on `[::]`, for TCP or for UDP. A port in use ends the run with exit 3 and a line that names the port. A second task that claims the port does not start.
- The opener accepts each peer and checks its address against the set. It resets a stranger at once. For an admitted peer, the gate connects to the task at the same port, from the peer's own address and port: the task sees who calls.
- A peer on the host shows as `10.255.255.1` or `fd00:7261::1`. Only `from host` admits it: a prefix that holds an address of the host admits no peer of the host.
- The task listens on `0.0.0.0`, or on `[::]` for peers with an IPv6 address. A task that does not listen resets the peer.
- For `in udp`, each peer is a flow, with the limits of a flow. Answers leave the host from the claimed port. A datagram of the task's own from the claimed port, to a peer that `out udp` permits, leaves from the claimed port too.
- The claimed UDP socket and the sockets of its flows share the port by `SO_REUSEPORT`, which the opener sets after the bind. A program of the same user of the host that sets the option can bind the port too. A second `rasta run` does not set it, and fails.

## The facts

- With `--facts FILE`, the facts go to the file, one line of JSON each, and the container's standard error passes as it is.
- Without it, `rasta` writes no fact. The container's standard error is its own in each case.
- A fact has `ev` (`open`, `close`, `refuse`), `dir` (`out`, `in`) and `proto` (`tcp`, `tls`, `udp`). An `open` names the allowance that permits it. A `close` counts the bytes each way.
- A packet that the island's table refuses gives a `refuse` with `"by":"table"`: `{"t":…,"ev":"refuse","dir":"out","proto":"tcp","addr":"1.1.1.1","port":22,"why":"no-allowance","by":"table"}`. Its `proto` is `tcp`, `udp` or `other`. A fact with `other` has no `port`: a ping, another protocol, or a packet whose port stands behind its first 64 bytes. A packet of the kernel's own gives no fact.
- The island gives a ping socket to a process of group 0, as podman's default does in a container's own network. The table refuses the echo request, so a ping fails with "operation not permitted" and leaves a fact.
- The table logs 200 refused packets at once, and 100 more in each second. It rejects each packet over that, and counts none. The rate of refusals below holds for what the table logs.
- A `refuse` has a `why`. Beside those of a decision: `full` (the bound), `peer-address` (a peer whose address the island cannot take), `no-socket` (no socket for the flow or for the peer), `no-flow` (a datagram at a port of the task's flows from a stranger).
- Refusals have a rate: 50 at once, then 10 each second. A fact `"ev":"refuse","why":"left-out","count":N` counts those that the rate left out. Openings and closes have no rate.

## The processes

`rasta run` starts four processes, each as this binary again.

| Process | Does | Holds after its confinement |
|---|---|---|
| gate | takes what the island's kernel hands over; reads a ClientHello, DNS questions, and the headers of each packet that the table refused | `CAP_NET_ADMIN` in the island; sockets of the island alone; the socket of the table's log |
| opener | decides each opening and connects it; accepts the peers of a claimed port; writes the facts | TCP to the ports of the set and to port 53, and no TCP bind; the claimed sockets; no socket of an opening that moves |
| mover | copies the bytes of each connection and the datagrams of each flow | the pairs of sockets that the opener passes; it makes no socket and names no address |
| resolver | asks the host's nameservers | for each question, one socket to a nameserver, which the opener made |

Each process confines itself after its setup and before it reads its first input:

- no new privileges, no dump, and no capability but the gate's;
- Landlock, ABI 6 or later: no file opens, no signal and no abstract unix socket leaves the process, and TCP connects to the stated ports alone;
- a seccomp allow list. Each other call kills the process, and the kernel logs the kill: look for `type=SECCOMP` in the audit log, or for `audit:` in `dmesg`, with the number of the call.

The gate reads the log of the island's table from a socket of `NETLINK_NETFILTER`, which it opens before its confinement. Its seccomp list permits no socket of netlink after that.
A captured gate can write to the held socket. It holds `CAP_NET_ADMIN` in the island, so it can change the island's table: it can end the refusals, the hand-over, and the last chain's drop, and it reaches the kernel's code for netfilter over netlink.
The island has no interface to the outside, so no packet leaves by that. A captured gate could already drop or answer each packet of the task.

A step that fails ends the process and the run, with the step and the kernel's error.
A kernel with no Landlock, or with an ABI below 6, runs no task.
`--no-confine` skips the confinement, for debugging alone.

The feature `misbehave` builds a binary whose processes attempt, on purpose, what a captured process would: see `src/misbehave.rs`.
No release build has the feature.

A task reaches the host's loopback under `out tcp to host:PORT` or `out udp to host:PORT`. It dials `host.rasta.internal`, `10.255.255.1` or `[fd00:7261::1]`.

The host must hold `podman`, `ip` and `nft`.

## Tests

- `cargo test` runs everything that needs no island. It starts the opener, the mover and the resolver as confined processes, and runs the gate's code under the gate's filter. It needs a kernel with seccomp and Landlock ABI 6.
- `cargo test --features misbehave` adds the attempts of a captured opener, mover and resolver.
- `tests/host/slice1.sh RASTA IMAGE` runs on a host with podman. It holds steps 1, 2 and 3 of "Done" in RFC 0001.
- `tests/host/slice3.sh RASTA RASTA_MISBEHAVE IMAGE` runs `slice1.sh`, and holds step 8: the mover, the confinement of each process, and the build that misbehaves. `RASTA_MISBEHAVE` is a binary of `cargo build --release --features misbehave`, from a target directory of its own.
- `tests/host/slice26.sh RASTA IMAGE` runs alone, and holds step 7 and the profile: one fact for a refused TCP port, a refused UDP port and a ping; the rate of the facts under 1,000 refused connections; and, in a task, the socket families, `unshare(CLONE_NEWUSER)`, `io_uring_setup` and a fetch.
- `tests/host/slice45.sh RASTA IMAGE [RASTA_MISBEHAVE]` runs `slice1.sh`, or `slice3.sh` with the third argument, and holds steps 4 and 5: UDP out, the claim of a port, peers from the host, and 500 flows beside 200 inbound connections.
