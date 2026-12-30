# Two execution policies for tasks: `host` and `sandbox`

This note is a design.
Nothing of it is built.
`docs/realm-contract.md` and the references hold the rule after the build, and this note then goes.

## The outcome

An operator or an agent runs code that nobody trusts in a realm whose tasks do not call the host's kernel directly.
A task of today is a rootless container that shares the kernel of the host (`README.md`, "What sealab does not do").
Under `sandbox`, each system call of a task goes to gVisor's kernel, a program of the host, and the host's kernel sees only the calls of that program.

## The rule

- sealab ships two policies with a fixed relation: `host`, the runtime of today, and `sandbox`, gVisor's `runsc`.
- The root has `host`, and `host` is the default.
- A realm with `host` gives a realm below `host` or `sandbox`.
  A realm with `sandbox` gives `sandbox` alone.
- A task in a realm with `host` runs under either.
  A task in a realm with `sandbox` runs under `sandbox`.
- An install with no `runsc` rejects the policy `sandbox`.
  No start falls back to `host`.
- sealab owns each flag of `runsc`.
  No operator and no agent sets one.

The precedent is the mode of a volume: read-only in the realm above is read-only below (`docs/realm-contract.md`, "A realm's volumes").
An operator cannot add a policy, so the contract can state what each one does.

## What `sandbox` does not do

A realm that needs one of these takes `host`.

- A file lock does not cross between two tasks on one volume, and not between a `sandbox` task and a `host` task.
  The wall of gVisor is around each task, not around the realm.
  A database that two such tasks share, such as SQLite, is not safe.
- `/dev/kvm` does not open.
- A task receives a descriptor over a unix socket, and cannot send one: the send gets `EINVAL`.
- A task with a tether uses the network stack of the host's kernel, in the namespace of the tether.
  A tether's network does not work with gVisor's own network stack.
- A task reads the kernel release `4.19.0-gvisor`, and not the release of the host.

A record lock on `/dev/null` is refused under `sandbox`, so that signal between two realms closes (`open.md`, "The kernel that tasks share").

## What it costs

These numbers are of one host: rootless podman 5.7.0, crun 1.21, `runsc` release-20261226.0, 4 processors for each run.
Most measures ran once, while other work ran on the host.

| Measure | `host` | `sandbox` |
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

## What the build changes

A copy of the Runner's start ran tasks under `runsc`, with `sealab-tether` in the monitor's seat and the socket of a live task.
The output, the log, the exit status, `sealab realm show`, a call of `/sys/service/List` and a model call through `/s/messages` worked.
The seccomp profile, the dropped capabilities and the read-only root are accepted.
The start needs these changes:

- `--runtime runsc`, with the flag `ignore-cgroups`.
  `runsc` then does not make a cgroup, and its processes stay in the unit of the task, so the limits of the realm bind them.
  No cgroup of the task alone exists, so the memory and the processor time of a task count the sandbox too.
- The flag `host-uds=open`, or the task cannot connect to its socket.
  A task that listens on a socket of the host needs `host-uds=all`.
- The flag `network=host` for a task with a tether.
- A bind in place of the image mount at `/run/sealab-bin`.
  podman gives an image mount as a mount of the type `overlay`, and `runsc` does not make it, so the task does not find `sealab-proxy`.

## Not tried

- A GPU, or any CDI device.
  Proposed: a `sandbox` start that names a device is refused until one is tried.
- A task that serves a name, and a daemon, through the Linker.
- A task with a network word, in place of a tether.
- An attached task with input.
- The error codes that the contract states for a refused system call ("The socket").
- A part of a volume, which the Runner mounts by a descriptor.
- A second host, a second version of `runsc`, and aarch64.

## Open

**1. What are the names?**
Recommended: one word, `sandbox`.
A realm and a task have the member `sandbox`, and `realm new`, `realm bind` and `task run` take `--sandbox`.
The default does not have a name.
The trade-off: `host` already means the machine in every document, and "policy" is a new noun; one word avoids both.
A third, stricter policy would then need a value for the member, and a list of two names is ready for it today.

**2. Where is `sandbox` rejected on an install with no `runsc`?**
Recommended: at both places.
`New` and `Bind` refuse `sandbox`, so the caller learns it when it makes the realm.
A start under `sandbox` also fails with a reason, because `runsc` can go after the realm is made.
The trade-off: the Linker does not see the host's files, so the Runner must look and the Linker must ask it; that is one more question between the two.
A reject at the start alone does not need that question, and an agent then makes a realm that never runs a task.

**3. Does a task learn its policy?**
Recommended: yes.
`sealab realm show` and the list of `/sys/service` say that the realm is under `sandbox`, and the guide of an agent names what differs.
The trade-off: one more line in the view that an agent reads first.
Without it, an agent meets `EINVAL`, or a lock that holds nothing, and cannot learn why.

**4. Is a third, stricter policy wanted?**
Recommended: no.
One policy `sandbox` uses gVisor's own network stack for a task with no tether and no network, and the host's for a task with one.
The trade-off: the strength of `sandbox` then depends on what the realm holds, and the contract must say so.
A third name would state it in the model, for one flag of difference.
A tether that works with gVisor's network stack would end the difference, and is work on `sealab-tether`, not a policy.
