<picture>
  <source media="(prefers-color-scheme: dark) and (prefers-reduced-motion: reduce)" srcset="brand/out/lockup/lockup-dark.svg">
  <source media="(prefers-color-scheme: dark)" srcset="brand/out/film/lockup-dark.png">
  <source media="(prefers-reduced-motion: reduce)" srcset="brand/out/lockup/lockup-light.svg">
  <img alt="Sealab: systemd environments for agents" src="brand/out/film/lockup-light.png" width="660">
</picture>

# sealab

**S**ystemd **E**nvironments for **A**gents: a lab for running agents on Linux, each with the services, images, networks, devices, volumes and limits that you choose, and no others.

An environment is called a *realm*.
A program that runs in one is a *task*, in a container with no network, or with one that you gave the realm.
A realm can also hold [*tethers*](docs/reference/install.md#tethers), which give its tasks a network that reaches only what you name, such as TLS to `example.com` on port 443.
A task reaches the services of its realm through one unix socket, and sealab puts no credential in the container.

```console
$ sealab realm new reef --bind /model/anthropic=/anthropic --bind /sys/service --image agent --memory 2G --cpus 2
realm   reef
id      rn2ceetx
limits  memory 2G, processes 512, cpus 2, live -

SERVICE           PROTOCOL                      SOURCE
/model/anthropic  anthropic.com/messages/v1     /anthropic
/sys/service      sealab.olix0r.net/service/v1  /sys/service

IMAGE  SOURCE
agent  localhost/sealab-agent:dev

$ sealab task run --realm reef agent -- claude 'What can you reach from here? Try https://example.com. Answer in two short lines.' 2>/dev/null
I can reach only the Anthropic model service and the realm's service list; this realm (`reef`) has no networks or tethers.
https://example.com failed: `curl: (6) Could not resolve host: example.com`.

$ sealab realm remove reef
realm reef removed
```

The agent talks to its model, and to nothing else.
Without `2>/dev/null`, a terminal also shows each step of the agent.
`--bind /model/anthropic=/anthropic` lends the realm the service `/anthropic`.
A daemon in another realm serves it and holds the API key, so the agent never sees it.
By convention, a realm holds a model at `/model/KIND`, where KIND is `anthropic` for Claude Code, `openai` for Codex and `antigravity` for the Antigravity CLI ([agents.md](docs/reference/agents.md#the-proxy)).
The *root* is the realm of the host itself, and the *operator* is the person who runs sealab there.
The operator gave the root a short name for the image of the agents, the *word* `agent`, and `reef` takes the image by that word.
[An agent with a model](docs/reference/install.md#an-agent-with-a-model) makes the service and the word that this example uses.
The program after `--`, here `claude`, is the *harness*: the program that runs a model as an agent.

## Realms inside realms

An agent whose realm holds the services `/sys/realm` and `/sys/task` can make realms of its own, and run tasks in them.
It can lend only what it has: a realm below holds the same services, images, networks, devices and volumes, or fewer.
Limits are shared: the limit of a realm binds everything in it and below it together.

So an agent can give a helper a read-only view of its files, half of its memory and no model, and needs nobody's permission to do it.

## Why systemd

systemd already starts programs, limits them and cleans up after them.
sealab adds names and boundaries, and leaves the rest where it is.

- A realm is a slice, and a realm below it is a slice inside that slice.
- A task is a transient unit below that slice, which runs a rootless podman container. Its standard error is its log, in a file of the host, and its standard output is kept as its result.
- A service is a program in a realm that serves a name, such as a *daemon*: a standing order to run a task. You bind the name in a realm that needs it.

Three units of sealab's own run outside every realm, and you install and update them together.
The *Linker* decides who reaches what: it serves the socket of each task, and it has no network and cannot start a program itself.
The *Runner* starts and stops the tasks, and no task can reach it.
*Telemetry* keeps what the Linker and the tasks send it, and answers its readers.

## What sealab does not do

- **It does not protect you from code on the host.** Everything that runs as your user is trusted. Untrusted code belongs in a task.
  Do not rely on a tether yet to hold code that you do not trust: no person outside the project has reviewed the security of [sealab-tether](tether/README.md#experimental).
- **It does not promise that nothing breaks out.** A task is a rootless container, and it shares the kernel of the host. Code that finds a fault in the kernel or in podman can leave its container, and then it can do what your user can, or more.
- **It does not limit what a service does.** An agent with a service that can post to the internet can post to the internet.
- **It does not divide a task.** Every process in a task can use the task's socket. To give a tool less, run it in a realm that holds less.
- **It does not keep tasks over a reboot.** Realms and volumes come back, and tasks do not. A *daemon*, a standing order to run a task, starts a new task after a reboot.
- **It does not choose a host for you.** Each host runs a sealab of its own. Over a [bridge](docs/reference/bridge.md), a task of one host can call the services that another host lends it, and that can include the right to run tasks there.
- **It does not stop two tasks that work together from signalling.** They share one kernel, and [ways to pass a few bytes](docs/realm-contract.md#the-socket) remain, also between two realms with nothing in common.

sealab is young, and its interfaces change without notice.

## What is included

- **Models:** services for Anthropic, OpenAI, Antigravity, TypeSafe's Jev, Thinking Machines' Tinker and a local llama.cpp. A provider's credential stays on the host.
- **Agents:** one image with the harnesses Claude Code, Codex and the Antigravity CLI, and an image with Go, git and jj for work on code.
- **git:** a service through which a realm fetches, and pushes only the refs that you allow.
- **Open items:** a service that holds what a session or an agent leaves open, until someone closes it.
- **Telemetry:** a service that takes OpenTelemetry from tasks, and `sealab top`, which shows what each realm and task uses.
- **A bridge:** a program in Rust that joins a realm of one host to a realm of another, by one key for each side. It uses no relay unless you name one.

You run only the ones that you want, and the core needs none of them.

## Try it

[Install Sealab](site/install.md) installs a release, and the steps below build sealab from source.
Take one of the two ways: `sealab host install` refuses the unit files that the steps below copy.

You need Linux 6.12 or later with systemd, git, rootless podman with Quadlet (the part of podman that makes units of systemd from files) and a range of sub-ids for your user, and the version of Go that `go.mod` names, or a later one.
You also need Rust 1.87 or later with Cargo and a linker (`cc`), for `sealab-tether`, which writes the log of each task.
The telemetry service holds SQLite, so its build needs a C compiler and the static C library.
The builds need the network.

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

Next, [run an agent with a model](docs/reference/install.md#an-agent-with-a-model), and then [an agent that works on your files](docs/reference/install.md#an-agent-that-works-on-your-files).

## Read more

- [How sealab works](site/how/README.md): the design, with sessions.
- [The reference](docs/README.md): how to install, run and extend sealab.
- [The changes](CHANGES.md): what an update asks of the operator, and what is new. `sealab skill changes` prints it, and `sealab skill upgrade` gives the steps of an upgrade.
- [The realm contract](docs/realm-contract.md): the exact rules, for a person who writes a service or a client.
- [A bridge](docs/reference/bridge.md): how to join a realm of one host to a realm of another. Its program is in `bridge/`, a Rust package that [builds apart from the Go code](docs/reference/building.md#the-bridge).
- [sealab-tether](tether/README.md): the program that writes the log of each task and makes the network of a task with tethers. It is in `tether/`, a Rust package that [builds apart from the Go code](docs/reference/building.md#sealab-tether).
- [The demo](docs/reference/demo.md): a tour of services, realms, tasks and limits, with no key. It needs `sealab-tether` and the images of [An agent with a model](docs/reference/install.md#an-agent-with-a-model).

## Authorship and license

Claude models wrote the code and the texts of this repository, and Codex models reviewed a part of it.
Ver directed the work and made its decisions.
The software is in the public domain, by the [Unlicense](UNLICENSE).
`tether/examples/podman/seccomp.json` is derived from a file under the Apache License 2.0, as `tether/NOTICE` says.
The modules that `go.mod` names, and what the images install, keep their own licenses.
