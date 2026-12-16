# A bound on CPU for a realm

This note says how a realm gets a bound on CPU, `sealab realm new --cpus`, and why the bound is a quota on the slice and on each task's container.
The quota is built, with no default. The weight is not built: it is a proposal.
"What the host showed" is tried by hand on one host.

## The problem

- A host has a limited number of cores, and one team's tests, the Linker's above all, can take all of them for minutes. The host of the tries has 16.
- The same host runs simbot (a bot that answers on Bluesky, and the second project that sealab hosts), the server of its model, the services, and the operator's shell.
- A realm has a bound on memory and a bound on processes. It has none on CPU.

## Desired outcomes

1. A maker says how much CPU a realm may take, as it says how much memory.
2. The bound holds for the realm's tasks and for every realm below it, together. A realm below never takes more than the realm above.
3. A program in a task can learn its bound, so that it starts as many threads as it has cores, and not as many as the host has.
4. A realm without a bound works as it does today.
5. Later: when realms contend, the mainline of work goes first.

## Constraints

- **No new mechanism.** A realm is a slice of systemd already, and the host gives the user the controller `cpu`. A bound is one property of that slice.
- **One new word,** beside `--memory` and `--processes`.
- **The Runner sets a slice's limits when it makes the slice, and again at `sealab realm bind`** (`docs/notes/realm-rebind.md`, "The model"). A bound on CPU is set the same way.

## The model

1. **`sealab realm new --cpus N`** bounds the realm to N cores. N is a number above 0, and it can have a fraction: `--cpus 4`, `--cpus 0.5`.
   The contract's member is `cpu_max`, in thousandths of one core, so that the contract holds no fraction, as `memory_max` is in bytes.
   The least bound is 0.01, a hundredth of one core: the kernel takes no smaller quota, and a task with one fails at its start.
2. **The slice holds the bound.** The Runner gives the realm's slice the property `CPUQuota`. The slices of the realms below are inside it, so the kernel holds them all to the sum.
3. **Each task holds it too.** The Runner starts a task's container with podman's `--cpus`, with the least bound of the realm and of the realms above it.
   The slice alone is not enough: a program reads the bound of its own container, and a task whose container has none sees every core of the host.
4. **A realm below can ask for any bound,** as it can for memory. The bound that binds it is the least of its own and of those above.
   `sealab realm show` gives a realm's bound as its maker gave it, and for the caller's own realm the bound that binds, as it does for memory.
5. **No bound is the default,** at every level. The operator gives the top realm of a line of work a bound, and each realm below inherits it.
6. **`sealab task show` does not change.**

## What the host showed

Tried on one host, with busy loops in transient slices of the user, and with a task of a scratch realm.

- **A quota holds.** Eight loops took 8.03 cores without a bound and 1.99 cores with `CPUQuota=200%`.
- **A quota on a slice holds the slices below it.** Two slices of eight loops each, below a slice with `CPUQuota=400%`, took 4.00 cores together.
- **A weight shares under contention, and does nothing without it.** Two slices of 16 loops each, with the weights 100 and 20, took 12.1 and 3.9 cores. With 8 loops each, and so with no contention, each took its 8.
- **A task does not see the quota of its realm's slice.** In a realm whose slice had `CPUQuota=400%`, a Go program in a task found 16 for `GOMAXPROCS`, and its own `cpu.max` said `max`.
- **A task sees the bound of its container.** With podman's `--cpus 4` the same program found 4, and with `--cpus 0.5` it found 2. `nproc` said 16 in each case.
- **The same holds in the Runner's form of a start,** a unit with `--cgroups=split`: `--cpus 0.5` gave the container the `cpu.max` `50000 100000`. `--cpus 0.005` failed at the start.

## A quota or a weight

They answer two different needs, and each is one property of the slice.

| | Quota (`--cpus`) | Weight |
| --- | --- | --- |
| What it says | at most N cores, always | a share, when others want the CPU |
| The host is idle | the realm is still held to N | the realm takes what is free |
| The rest of the host | always has the other cores | can be starved to a small share, never to none |
| A program can read it | yes, by its container | no |

The quota is built first: it is what keeps the host from being taken whole, and a program can plan by it.
The weight is the answer to "the mainline goes first", and is a second change of the same form.

## What others do for the count of cores

A bound on CPU time and the count of cores that a program finds are two things in Linux, and no container runtime joins them.

- **The kernel does not hide cores for a quota.** `nproc`, and `sched_getaffinity` below it, give the cores that a process may run on. A quota bounds time, and not cores, so they give every core. The maintainer of cgroups refused a change that would bound what `/proc/cpuinfo` shows: a cgroup limits, and does not masquerade, and a program that wants its bound reads its own cgroup.
- **Runtimes read their own cgroup.** Go does since 1.25, the JVM since JDK 10, and Rust's standard library. Each reads the quota of the cgroup that it is in, which is why the bound must be on the task's container and not on the realm's slice alone. Python's count of cores, `make -j$(nproc)` and the shell do not read it.
- **A set of cores in place of a quota.** Docker's and podman's `--cpuset-cpus`, and Kubernetes for a pod that asks for whole cores, pin a container to named cores, and then every program counts right. It divides the host for good, and it needs the controller `cpuset`, which a host may not give the user: on the host of the tries, podman refused `--cpuset-cpus`.
- **A false `/proc`.** LXCFS mounts files over `/proc/cpuinfo` and others that show a count made from the quota. It needs a daemon of the host, and `nproc` does not read those files.
- **A variable.** `nproc` gives the value of `OMP_NUM_THREADS` when it is set; tried here, it gave 4 on 16 cores. `GOMAXPROCS` and `MAKEFLAGS` are the same kind. A maker who knows the bound can give such a variable to a realm today.

The design stays with the quota on the container. A program that counts by `nproc` is the maker's to tell, by a variable.

## What changes

- **In sealab:** one flag of `sealab realm new` and one member of `New` and of `Show` of `sealab.realm`; the Runner sets one property of a slice and gives one argument to podman; the help, the guide where it names the bounds of a realm, and the contract.
- **On the host:** the operator gives the top realm of a line of work a bound, so every realm below it leaves cores to the rest. One host gives its realm `sealab` 12 of its 16 cores.
- **Not in this change:** the operator's own run of the whole suite, outside a realm. It yields by `nice` and has no bound.

## Open

- **The time of the tests under a bound.** One run each, in a realm, of the whole suite with the race detector from an empty cache: about 130 seconds with no bound and about 160 seconds with four cores, for about 940 and 380 seconds of CPU, on one host. The bounded run passed; the other had one failed test. Two runs say little about tests that wait for a time.
- **A default for a realm directly below the root.** Memory has one, 2 GiB. No default is built for CPU, because a default would slow work that runs today.
- **What `nproc` says.** It gives 16 under a quota ("What others do for the count of cores"). Whether sealab sets a variable such as `OMP_NUM_THREADS` for a task of a bounded realm is open; none is built.
- **A service of the host.** A unit of a service is not in a realm, and gets no bound by this change.
