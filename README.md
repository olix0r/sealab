<picture>
  <source media="(prefers-color-scheme: dark) and (prefers-reduced-motion: reduce)" srcset="brand/out/lockup/lockup-dark.svg">
  <source media="(prefers-color-scheme: dark)" srcset="brand/out/film/lockup-dark.png">
  <source media="(prefers-reduced-motion: reduce)" srcset="brand/out/lockup/lockup-light.svg">
  <img alt="Sealab: systemd environments for agents" src="brand/out/film/lockup-light.png" width="660">
</picture>

# sealab

**S**ystemd **E**nvironments for **A**gents: a lab for running agents on Linux, each with only the services, images, networks, devices, volumes, and limits that you choose.

Each environment is a *realm*.
A program that runs in a realm is a *task*.
Each task runs in a container that has no network access, or uses a network that you give the realm.
A realm can also have [*tethers*](docs/reference/install.md#tethers), which give its tasks a network that reaches only what you specify, such as TLS to `example.com` on port 443.
A task reaches its realm's services through one Unix socket, and sealab puts no credential in the container, unless the host gives the task a secret with `--secret`.

```console
$ sealab realm new reef --bind /s/messages=/svc/anthropic --bind /sys/service --image agent --memory 2G --cpus 2
realm   reef
id      rn2ceetx
limits  memory 2G, processes 512, cpus 2, live -

SERVICE       PROTOCOL                      SOURCE
/s/messages   anthropic.com/messages/v1     /svc/anthropic
/sys/service  sealab.olix0r.net/service/v1  /sys/service

IMAGE  SOURCE
agent  localhost/sealab-agent:dev

$ sealab task run --realm reef agent -- claude 'What can you reach from here? Try https://example.com. Answer in two short lines.' 2>/dev/null
I can reach only the Anthropic model service and the realm's service list; this realm (`reef`) has no networks or tethers.
https://example.com failed: `curl: (6) Could not resolve host: example.com`.

$ sealab realm remove reef
realm reef removed
```

The agent talks only to its model.
Without `2>/dev/null`, your terminal also shows each step the agent takes.
`--bind /s/messages=/svc/anthropic` lends the `/svc/anthropic` service to the realm.
A daemon in another realm serves that service and keeps the API key, so the agent never sees the key.
By convention, a realm has a model at `/s/NAME`, where NAME is `messages` for Claude Code, `responses` for Codex, and `antigravity` for the Antigravity CLI ([agents.md](docs/reference/agents.md#the-proxy)).
The *root* is the host's own realm, and the *operator* is the person who runs sealab on the host.
The operator gave the root a short name for the agent image, the *word* `agent`, and `reef` gets the image by that word.
[An agent with a model](docs/reference/install.md#an-agent-with-a-model) shows how to create the service and word used in this example.
The program after `--` (`claude` in this example) is the *harness*, which runs a model as an agent.

## Realms inside realms

An agent whose realm has the `/sys/realm` and `/sys/task` services can create its own realms and run tasks in them.
The agent can lend only what its realm has: a realm below has the same services, images, networks, devices, and volumes, or fewer.
Limits are shared: a realm's limit applies to everything in that realm and every realm below it combined.

As a result, an agent can give a helper a read-only view of its files, half of its memory, and no model.
The agent does not need anyone's permission to do so.

## Why systemd

systemd already starts programs, limits them, and cleans up after them.
sealab adds names and boundaries and leaves the rest where it is.

- A realm is a systemd slice, and a realm below it is a slice inside that slice.
- A task is a transient unit under that slice that runs a rootless podman container.
  Its standard error goes to a log file on the host, and sealab keeps its standard output as its result.
- A service is a program in a realm that serves a name.
  For example, a service can be a *daemon* (a standing order to run a task).
  You bind the service's name in a realm that needs it.

Four units of sealab run outside every realm: the Linker, the Runner, telemetry, and the service of podman that the Runner starts and ends.
You install and update the first three together.
The *Linker* decides who can reach what: it serves each task's socket, has no network access, and cannot start programs itself.
The *Runner* starts and stops tasks, and tasks cannot reach it.
*Telemetry* stores what the Linker and tasks send to it and answers readers.

## What sealab does not do

- **It does not protect you from code on the host.**
  sealab trusts everything that runs as your user.
  Run untrusted code in a task.
  Do not rely on a tether yet to confine untrusted code, because no one outside the project has reviewed the security of [sealab-tether](tether/README.md#experimental).
- **It does not promise that code cannot break out.**
  A task runs in a rootless container that shares the host kernel.
  Code that exploits a flaw in the kernel or podman can escape its container and do anything your user can do, or more.
  With `--sandbox`, the tasks of a realm run under gVisor's `runsc`, and do not call the host's kernel directly; sealab still does not promise that code cannot break out (`docs/reference/realms.md`, "A realm under sandbox").
- **It does not limit what a service does.**
  An agent with a service that can post to the internet can post to the internet.
- **It does not divide a task.**
  Every process in a task can use the task's socket.
  To give a tool less access, run it in a realm that has less.
- **It does not keep tasks across a reboot.**
  Realms and volumes persist, but tasks do not.
  A *daemon* (a standing order to run a task) starts a new task after a reboot.
- **It does not choose a host for you.**
  Each host runs its own instance of sealab.
  Over a [bridge](docs/reference/bridge.md), a task on one host can call services that another host lends it.
  Those services can include the right to run tasks on the other host.
- **It does not stop two cooperating tasks from signaling each other.**
  Tasks share a single kernel, so [ways to pass a few bytes](docs/realm-contract.md#the-socket) remain, even between two realms that have nothing in common.

sealab is young, and its interfaces change without notice.

## What is included

- **Models:** Services for Anthropic, OpenAI, Antigravity, TypeSafe's Jev, Thinking Machines' Tinker, and a local llama.cpp.
  Each provider's credentials stay on the host.
- **Agents:** An image with the Claude Code, Codex, and Antigravity CLI harnesses, and an image with Go, git, and jj for working on code.
- **git:** A service that lets a realm fetch, while limiting pushes to the refs that you allow.
- **Open items:** A service that tracks what a session or an agent leaves open until someone closes it.
- **Telemetry:** A service that receives OpenTelemetry data from tasks, along with `sealab top` to show what each realm and task uses.
- **A bridge:** A Rust program that joins a realm on one host to a realm on another, using one key per side.
  It does not use a relay unless you specify one.

Run only what you want.
The core does not need any of these.

## Try it

To install a release, follow [Install Sealab](site/install.md); the steps below build sealab from source.
Choose one method or the other: `sealab host install` rejects the unit files that the steps below copy.

You need Linux 6.12 or later with systemd, git, and rootless podman with Quadlet (the part of podman that generates systemd units from files) and a range of subordinate IDs (sub-ids) for your user.
You also need the Go version listed in `go.mod` or later, as well as Rust 1.87 or later with Cargo and a linker (`cc`) to build `sealab-tether`, which writes each task's log.
The telemetry service embeds SQLite, so building it requires a C compiler and the static C library.
The builds require network access.

```sh
git clone https://tangled.org/olix0r.net/sealab
cd sealab

loginctl enable-linger        # keeps your units running after you log out

CGO_ENABLED=0 go build -o bin/sealab ./cmd/sealab
cp images/sealab/sealab.py images/sealab/sealab-agy-login bin/
podman build -t localhost/sealab:dev -f images/sealab/Containerfile bin
podman build -t localhost/sealab-base-lower:dev --target lower -f images/base/Containerfile bin
podman build -t localhost/sealab-base:dev -f images/base/Containerfile bin
cargo install --locked --path tether     # puts sealab-tether in ~/.cargo/bin
CGO_ENABLED=1 go build -tags 'sqlite_omit_load_extension netgo osusergo' \
    -ldflags '-linkmode external -extldflags -static' \
    -o bin/sealab-svc-telemetry ./cmd/sealab-svc-telemetry
podman build -t localhost/sealab-svc-telemetry:dev -f images/svc-telemetry/Containerfile bin

mkdir -p ~/.config/containers/systemd
cp units/sealab-runner.container units/sealab-linker.container units/sealab-telemetry.container ~/.config/containers/systemd/
systemctl --user daemon-reload
systemctl --user start sealab-telemetry sealab-runner sealab-linker

bin/sealab realm bind --image base=localhost/sealab-base:dev
bin/sealab realm new first --image base
bin/sealab task run --realm first base -- echo hello      # prints hello
bin/sealab realm remove first
```

Next, [run an agent with a model](docs/reference/install.md#an-agent-with-a-model), and then run [an agent that works on your files](docs/reference/install.md#an-agent-that-works-on-your-files).

## Read more

- [How sealab works](site/how/README.md): the design, with sessions.
- [The reference](docs/README.md): how to install, run, and extend sealab.
- [The changes](CHANGES.md): what an update requires from the operator and what is new.
  `sealab skill changes` prints these changes, and `sealab skill upgrade` gives the upgrade steps.
- [The realm contract](docs/realm-contract.md): the exact rules for anyone writing a service or client.
- [A bridge](docs/reference/bridge.md): how to join a realm on one host to a realm on another.
  The bridge program is in `bridge/`, a Rust package that [builds separately from the Go code](docs/reference/building.md#the-bridge).
- [sealab-tether](tether/README.md): the program that writes each task's log and sets up the network for a task with tethers.
  It is in `tether/`, a Rust package that [builds separately from the Go code](docs/reference/building.md#sealab-tether).
- [The demo](docs/reference/demo.md): a tour of services, realms, tasks, and limits that does not require a key.
  It requires `sealab-tether` and the images from [An agent with a model](docs/reference/install.md#an-agent-with-a-model).

## Authorship and license

Claude models wrote the code and text in this repository, and Codex models reviewed part of it.
Ver directed the work and made the decisions.
The software is in the public domain under the [Unlicense](UNLICENSE).
`tether/examples/podman/seccomp.json` is derived from a file under the Apache License 2.0, as described in `tether/NOTICE`.
The modules listed in `go.mod` and what the images install keep their own licenses.
