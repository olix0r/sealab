# The sandbox: tasks under gVisor

This note is a design.
Nothing of it is built.
`docs/realm-contract.md` and the references hold the rule after the build, and this note then goes.

## The outcome

An operator or an agent runs code that nobody trusts in a realm whose tasks do not call the host's kernel directly.
A task of today is a rootless container that shares the kernel of the host (`README.md`, "What sealab does not do").
Under `sandbox`, each system call of a task goes to gVisor's kernel, a program of the host, and the host's kernel sees only the calls of that program.

## The rule

- A realm and a task have the member `sandbox`, true or absent.
  `realm new`, `realm bind` and `task run` take `--sandbox`.
  The way a task runs today is the default, and it does not have a name.
- `sandbox` of a realm binds each task in the realm and below it, as a limit does.
  A realm below a realm under `sandbox` is under `sandbox`, whatever its own member says.
- A task of a realm that is not under `sandbox` runs under `sandbox` when its start says so.
- A daemon does not have the member: its tasks follow its realm.
- A `Bind` that changes `sandbox` follows the rule of any other change: it is refused while a task runs or starts in the realm or below it (`docs/realm-contract.md`, "A change of a realm").
- The runtime under `sandbox` is gVisor's `runsc`.
  sealab owns each flag of it, and no operator and no agent sets one.
- sealab has these two ways to run a task, and an operator cannot add one, so the contract states what each does.

The precedent is the mode of a volume: read-only in the realm above is read-only below (`docs/realm-contract.md`, "A realm's volumes").

## A host with no `runsc`

- The Runner has the path of `runsc` as it has the path of `sealab-tether`, and it tells the Linker whether it has one.
- On a host with none, `New` and `Bind` refuse `sandbox` with `unavailable`, and so do `Run` and `Spawn`, as a tether is refused on a host with no `sealab-tether`.
  The message says what the operator installs.
- Before each start under `sandbox`, the host checks that it can run `runsc`.
  A start that cannot fails with a reason.
- No start falls back to the default.

## What a task learns

- `sealab realm show` says that a realm is under `sandbox`.
- The realm in the answer of `/sys/service/List`, and `Show` and `List` of `/sys/realm`, have the member `sandbox`.
- The guide of an agent, `sealab skill`, names what differs under `sandbox`.

## What `sandbox` does not do

A realm that needs one of these does not take `sandbox`.

- A file lock does not cross between two tasks on one volume, and not between a task under `sandbox` and one that is not.
  The wall of gVisor is around each task, not around the realm.
  A database that two such tasks share, such as SQLite, is not safe.
- `/dev/kvm` does not open.
- A task receives a descriptor over a unix socket, and cannot send one: the send gets `EINVAL`.
- A task with a tether uses the network stack of the host's kernel, in the namespace of the tether.
  A tether's network does not work with gVisor's own network stack.
  A task with no tether uses gVisor's own, also a task with the network `pasta`, which reached a server of the internet in a try.
  So `sandbox` is one thing with one name, and the contract says plainly that a realm with a tether has the host's network stack.
  A tether that works with gVisor's network stack would end the difference, and is work on `sealab-tether`.
- A task reads the kernel release `4.19.0-gvisor`, and not the release of the host.

A record lock on `/dev/null` is refused under `sandbox`, so that signal between two realms closes (`open.md`, "The kernel that tasks share").

## What it costs

These numbers are of one host: rootless podman 5.7.0, crun 1.21, `runsc` release-20261226.0, 4 processors for each run.
Most measures ran once, while other work ran on the host.

| Measure | Default | `sandbox` |
| --- | --- | --- |
| Start of a task | 0.11 s | 0.14 s |
| Idle memory of a task's unit | 18 MiB | 28 MiB |
| Cold `go build ./...` of sealab | 15.0 s | 15.9 s |
| A small `go test` run | 10.7 s | 15.9 s |
| One million bare read and write pairs | 0.8 s | 5.3 s |
| Round trip of 1 KiB on a unix socket, one end in a task | 12 to 18 µs | 40 to 73 µs |
| The same, both ends in tasks | about 17 µs | about 150 µs |
| Stream on a unix socket | 3.5 to 6 GiB/s | 0.5 to 1.3 GiB/s |
| Claude in the agent image: writes, builds and runs a Go program | 7.2 to 8.9 s | 8.9 to 9.6 s |
| The same: processor time | 6.9 s | 10.3 s |
| The same: memory peak of the unit | 320 MiB | 360 MiB |

Work that computes costs almost nothing more.
Work that is dense in system calls or in calls of services costs 4 to 9 times more for each call.
A call of a model takes seconds, so an agent does not notice it.

## What the build changes in a start

A copy of the Runner's start ran tasks under `runsc`, with `sealab-tether` in the monitor's seat and the socket of a live task.
The output, the log, the exit status, `sealab realm show`, a call of `/sys/service/List` and a model call through `/s/messages` worked.
The seccomp profile, the dropped capabilities and the read-only root are accepted.
A start under `sandbox` differs in these points:

- `--runtime` with the path of `runsc`, and the flag `ignore-cgroups`.
  `runsc` then does not make a cgroup, and its processes stay in the unit of the task, so the limits of the realm bind them.
  No cgroup of the task alone exists, so the memory and the processor time of a task count the sandbox too.
- The flag `host-uds=open`, or the task cannot connect to its socket.
  A task that listens on a socket of the host needs `host-uds=all`.
- The flag `network=host` for a task with a tether.
- A bind in place of the image mount at `/run/sealab-bin`.
  podman gives an image mount as a mount of the type `overlay`, and `runsc` does not make it, so the task does not find `sealab-proxy`.

## Not tried

- A GPU, or any CDI device.
  Proposed: a start under `sandbox` that names a device is refused until one is tried.
- A task that serves a name, and a daemon, through the Linker.
- A task with a named network of podman, in place of a tether.
- An attached task with input.
- The error codes that the contract states for a refused system call ("The socket").
- A part of a volume, which the Runner mounts by a descriptor.
- A second host, a second version of `runsc`, and aarch64.
