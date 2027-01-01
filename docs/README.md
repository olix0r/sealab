# The documents

## The reference

| Subject | File |
|---|---|
| The command line: verbs, a first session, calling an endpoint, and what commands print | [reference/command-line.md](reference/command-line.md) |
| Repository layout, building, and testing | [reference/building.md](reference/building.md) |
| Which tests a change needs | [reference/testing.md](reference/testing.md) |
| Host requirements, installing, running an agent on your files, installing with Nix, updating, and uninstalling | [reference/install.md](reference/install.md) |
| The first hour with Nix: starting without sealab and ending with your agent using sealab | [reference/nix-first-hour.md](reference/nix-first-hour.md) |
| What sealab keeps on a host, where, and with what bounds | [reference/host.md](reference/host.md) |
| Realms: names, images, networks, devices, tethers, environment, changes, limits, and a realm's contents as text | [reference/realms.md](reference/realms.md) |
| Volumes | [reference/volumes.md](reference/volumes.md) |
| Tasks: how tasks run and end, daemons, and reboots | [reference/tasks.md](reference/tasks.md) |
| Services and how to add one | [reference/services.md](reference/services.md) |
| Inference services: Anthropic, OpenAI, Antigravity, Jev, Tinker, and llama.cpp | [reference/inference.md](reference/inference.md) |
| The git service | [reference/git.md](reference/git.md) |
| The open-items list service | [reference/services.md](reference/services.md#a-list-of-open-items) |
| A bridge: joining a realm on one host to a realm on another | [reference/bridge.md](reference/bridge.md) |
| The telemetry service | [reference/telemetry.md](reference/telemetry.md) |
| Terminal views: `sealab top` and `sealab view` | [reference/views.md](reference/views.md) |
| Agents: images, the proxy, the guide, and the skill | [reference/agents.md](reference/agents.md) |
| Running a task from your own image with sealab mounted | [reference/images.md](reference/images.md) |
| The demo | [reference/demo.md](reference/demo.md) |
| Release files and how to build and check them | [reference/releasing.md](reference/releasing.md) |
| The contract between the Linker, a service, and a client | [realm-contract.md](realm-contract.md) |
| The `sealab.olix0r.net/connect/v1` protocol: an ask, the handover to a server, and the calls that follow | [reference/connect.md](reference/connect.md) |

## Words

These words have specific meanings in the documents.

| Word | Meaning | More |
|---|---|---|
| root | The host's own realm. | [realm-contract.md](realm-contract.md) |
| operator | The person who runs sealab on the host. | [agents.md](reference/agents.md) |
| realm | A closed set of services, images, networks, devices, volumes, limits, and tethers for work. | [realms.md](reference/realms.md) |
| task | A program that runs in a container inside a realm. | [tasks.md](reference/tasks.md) |
| daemon | A standing order to run a task. The Linker restarts the task. | [tasks.md](reference/tasks.md) |
| service | An API that a realm calls by a name it has. | [services.md](reference/services.md) |
| item | Something a session or an agent leaves open in a list in the items service until someone closes it. An item is a report, not an approval. | [services.md](reference/services.md#a-list-of-open-items) |
| server | A daemon or a task that serves names. | [realm-contract.md](realm-contract.md) |
| name | What a realm calls a service it has: a path, such as `/sys/task`. A bind gives a name as a path (`/s/messages`, not `s/messages`). | [realms.md](reference/realms.md) |
| bind | To give a realm a name or a word for a source. | [realms.md](reference/realms.md) |
| word | What a realm calls an image, a network, or a device. | [realms.md](reference/realms.md) |
| rule | One line in the tether language. A rule starts with `in` or `out`, such as `out tls to api.example.com:443`. | [realms.md](reference/realms.md) |
| tether | A path that a realm has, with text containing one or more network rules. The root defines the text. A task whose start does not name a network has the realm's tethers. | [realms.md](reference/realms.md) |
| volume | A directory on the host's disk that a realm has under a name. | [volumes.md](reference/volumes.md) |
| maker | The host, or a task in a realm above that has `/sys/realm`. Only the maker binds, removes, and runs in a realm. | [tasks.md](reference/tasks.md) |
| harness | The program that runs a model as an agent, such as Claude Code. | [agents.md](reference/agents.md) |
| Linker | The part of sealab that decides who reaches what and serves each task's socket. | [realm-contract.md](realm-contract.md) |
| Runner | The part of sealab that starts and stops tasks. | [host.md](reference/host.md) |
| unit | What systemd starts and stops, such as a task's transient unit. | [tasks.md](reference/tasks.md) |
| trace | The spans that have the same trace ID. | [telemetry.md](reference/telemetry.md) |
| span | The record of one piece of work, such as a call or a task's life, with its timing. | [telemetry.md](reference/telemetry.md) |

## The notes

Two notes explain reasons you need to know when changing the code:

- [notes/observability.md](notes/observability.md): why telemetry has its form.
  Read this note before you change what sealab records or who reads it.
- [notes/task-transport.md](notes/task-transport.md): why one connection carries a task in frames.
  Read this note before you change that transport.

[notes/open.md](notes/open.md) contains the points that are not settled.
[notes/call-cost.md](notes/call-cost.md) says where the time of one small call goes.
[notes/task-start.md](notes/task-start.md) says where the time of a task's start goes.

## The rules of work

- [team/README.md](team/README.md): how a team of agents makes one change to this repository in realms.
  Rules for the driver, worker, and reviewer are next to that file.

## The working record

sealab was built in epochs.
Each epoch is a short period of work with its own aims, named after a musician or a band.

- [epochs/2026-11-19-autechre.md](epochs/2026-11-19-autechre.md): Autechre, which built the Linker, the Runner, and the contract.
- [epochs/2026-11-20-burial.md](epochs/2026-11-20-burial.md): Burial, which built the tree of realms, with a systemd slice for each realm.
- [epochs/2026-11-20-cornelius.md](epochs/2026-11-20-cornelius.md): Cornelius, which ran an agent in a realm with the inference service.
- [epochs/2026-11-21-daftpunk.md](epochs/2026-11-21-daftpunk.md): Daft Punk, which made each host service a systemd unit, gave a realm its own names, and gave the command line its nouns and verbs.
- [epochs/2026-11-23-ectoslavia.md](epochs/2026-11-23-ectoslavia.md): Ectoslavia, which made a realm persist across a restart with its names, limits, volumes, and environment (see `docs/reference/tasks.md`, "A reboot").
- [epochs/2026-11-25-fasme.md](epochs/2026-11-25-fasme.md): Fasme, in which agents changed sealab's code in a tree of realms.
- [epochs/2026-11-29-guavid.md](epochs/2026-11-29-guavid.md): Guavid, which made one iteration of work visible to a person.

Each epoch document contains its plan, findings, and decisions.

The epochs are the working record, and each epoch was true at the time.
Epoch documents cite records that this tree does not contain, such as `docs/queue.md` and notes from single tries.
An epoch can also cite a section that a note no longer has.
`README.md`, the files in `docs/reference`, and the contract are the reference.
An epoch can cite a section of `README.md` that now appears in a file in `docs/reference` under the same title.
