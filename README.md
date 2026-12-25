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

Slices 1 and 3 of RFC 0002, "The order of building": the island, and four processes that confine themselves.
It enforces `out tcp` and `out tls`, to a name and to a place, and answers DNS.
It reads and compares the whole language.

```
rasta check [--allow A]...
rasta within [--set A]... [--of B]...
rasta ranges
rasta run [--allow A]... [--facts FILE] [--nameserver ADDR]... [--no-confine] -- podman run ARG...
```

- One option holds one allowance. A text outside the two forms gives one line on standard error and exit 2. The line names the allowance, and the text that works when `rasta` knows it.
- `check` prints the normal text of each allowance, one on each line.
- `within` exits 0 when set A is within set B. It exits 1 when not, and names the first allowance of A that is within none of B.
- `ranges` prints the list of ranges that `public` leaves out.
- `run` runs one container in an island, and exits with podman's status. It exits 2 for a command or a set that it refuses, and 3 when the start fails or a process of rasta ends.

## What `run` does with the command

- It refuses a command that names a network. It refuses `--privileged`, and `--cap-add` of `NET_ADMIN`, `NET_RAW`, `SYS_ADMIN` or `ALL`: each reaches the island. It refuses `-d`, `--detach`, `--restart`, `--pod`, `--pid=host`, `--cidfile`, and `--userns` and the id maps in a form that changes who owns what.
- It reads each word after `podman run`, since it cannot tell where podman's options end. A word of the task's own command that equals one of these is refused too: write such a command inside `sh -c`.
- It adds `--network`, `--dns`, `--add-host`, `--rm`, `--cidfile` and `--cap-drop=NET_ADMIN,NET_RAW,SYS_ADMIN`.
- It needs `XDG_RUNTIME_DIR`, as rootless podman does. It binds the island to a file below `$XDG_RUNTIME_DIR/rasta/`, passes that path to podman, and removes the file at the end.
- The container ends with `rasta`. On `SIGTERM` or `SIGINT`, when podman ends, and when a process of rasta ends, it removes the container by its id with `podman rm --force`. It then exits with 128 plus the number of the signal, with podman's status, or with 3.
- TCP and UDP to port 53 open under no allowance. The gate answers DNS over UDP. DNS over TCP is not built.
- A task has at most 4,096 openings at one time. Each process raises its soft limit of open descriptors to the hard limit. A hard limit below 8,512 lowers the bound, and the opener says so at its start.

## The facts

- With `--facts FILE`, the facts go to the file, one line of JSON each, and the container's standard error passes as it is.
- Without it, the facts go to the standard error of `rasta`, and the container's standard error passes through a pipe of `rasta`. A line of the container that starts with `{` gets one space before it, so no line of the container starts as a fact starts.
- Refusals have a rate: 50 at once, then 10 each second. A fact `"ev":"refuse","why":"left-out","count":N` counts those that the rate left out. Openings and closes have no rate.

## The processes

`rasta run` starts four processes, each as this binary again.

| Process | Does | Holds after its confinement |
|---|---|---|
| gate | takes what the island's kernel hands over; reads a ClientHello and DNS questions | `CAP_NET_ADMIN` in the island; sockets of the island alone |
| opener | decides each opening and connects it; writes the facts | TCP to the ports of the set and to port 53; no socket of an opening |
| mover | copies the bytes of each opening | the pairs of sockets that the opener passes; it makes no socket and names no address |
| resolver | asks the host's nameservers | for each question, one socket to a nameserver, which the opener made |

Each process confines itself after its setup and before it reads its first input:

- no new privileges, no dump, and no capability but the gate's;
- Landlock, ABI 6 or later: no file opens, no signal and no abstract unix socket leaves the process, and TCP connects to the stated ports alone;
- a seccomp allow list. Each other call kills the process, and the kernel logs the kill: look for `type=SECCOMP` in the audit log, or for `audit:` in `dmesg`, with the number of the call.

A step that fails ends the process and the run, with the step and the kernel's error.
A kernel with no Landlock, or with an ABI below 6, runs no task.
`--no-confine` skips the confinement, for debugging alone.

The feature `misbehave` builds a binary whose processes attempt, on purpose, what a captured process would: see `src/misbehave.rs`.
No release build has the feature.

A task reaches the host's loopback under `out tcp to host:PORT`. It dials `host.rasta.internal`, `10.255.255.1` or `[fd00:7261::1]`.

The host must hold `podman`, `ip` and `nft`.

## Tests

- `cargo test` runs everything that needs no island. It starts the opener, the mover and the resolver as confined processes, and runs the gate's code under the gate's filter. It needs a kernel with seccomp and Landlock ABI 6.
- `cargo test --features misbehave` adds the attempts of a captured opener, mover and resolver.
- `tests/host/slice1.sh RASTA IMAGE` runs on a host with podman. It holds steps 1, 2 and 3 of "Done" in RFC 0001.
- `tests/host/slice3.sh RASTA RASTA_MISBEHAVE IMAGE` runs `slice1.sh`, and holds step 8: the mover, the confinement of each process, and the build that misbehaves. `RASTA_MISBEHAVE` is a binary of `cargo build --release --features misbehave`, from a target directory of its own.
